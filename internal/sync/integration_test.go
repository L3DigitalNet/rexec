package sync

import (
	"context"
	"errors"
	"os"
	osexec "os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/L3DigitalNet/rexec/internal/config"
	"github.com/L3DigitalNet/rexec/internal/exec"
)

// The integration tests below drive the real system rsync between two temporary
// directories, with Host empty so no ssh (and no localhost login) is involved.
// They exist because the unit tests can only prove that rexec builds the argv it
// intended; only rsync itself can prove that argv actually mirrors deletions,
// honours the exclude order, and keeps .git out of the remote worktree
// (AC-02, AC-03, AC-15).

func requireRsync(t *testing.T) {
	t.Helper()
	if _, err := osexec.LookPath(DefaultRsyncPath); err != nil {
		t.Skipf("rsync not available: %v", err)
	}
}

// localSyncer wires a Syncer between two real directories with no remote host.
func localSyncer(t *testing.T, local, remote string) *Syncer {
	t.Helper()
	// Exclude assembly discovers nested worktrees and is fail-closed, so the
	// source of a transfer must be a real repository — which is what rexec
	// always synchronizes anyway.
	initRepoAt(t, local)
	excludes, err := BuildExcludes(local, []string{"config-excluded/"})
	if err != nil {
		t.Fatalf("BuildExcludes: %v", err)
	}
	return &Syncer{
		LocalRoot:      local,
		RemoteWorktree: remote,
		Excludes:       excludes,
		MaxPasses:      3,
		Stderr:         os.Stderr,
	}
}

func mustExist(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); err != nil {
		t.Errorf("expected %s to exist: %v", path, err)
	}
}

func mustNotExist(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("expected %s to be absent, stat err = %v", path, err)
	}
}

func TestPreviewMatchesLocalMirror(t *testing.T) {
	local, home := gitFixture(t)
	git(t, home, local, "worktree", "add", "--quiet", "-b", "sibling", "nested")
	files := []string{"keep.txt", "nested/other", "cache", ".env", "node_modules/module"}
	for _, file := range files {
		writeFile(t, filepath.Join(local, file), "sample")
	}
	cfg := config.RootDefaults()
	cfg.Remote.Host = ""
	cfg.Sync.Exclude = []string{".env"}
	cfg.Sync.Preserve = []string{"cache"}
	mirror := t.TempDir()
	s, err := NewRoot(cfg, local, mirror, nil)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(mirror, "worker-only"), "sample")
	out, err := s.Preview(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	mustExist(t, filepath.Join(mirror, "worker-only"))
	mustNotExist(t, filepath.Join(mirror, "keep.txt"))

	if _, err := s.Converge(t.Context()); err != nil {
		t.Fatal(err)
	}
	mustNotExist(t, filepath.Join(mirror, "worker-only"))
	for _, file := range files {
		_, err := os.Stat(filepath.Join(mirror, file))
		if seen := slices.Contains(strings.Split(out, "\n"), file); seen != (err == nil) || seen != (file == "keep.txt") {
			t.Errorf("%s: previewed=%t, mirror stat=%v", file, seen, err)
		}
	}
}

func TestIntegrationMirrorsTreeAndHonoursExcludes(t *testing.T) {
	t.Parallel()
	requireRsync(t)

	local, remote := tempRepo(t), t.TempDir()
	writeFile(t, filepath.Join(local, "src", "main.go"), "package main\n")
	writeFile(t, filepath.Join(local, "untracked.txt"), "untracked\n")  // AC-01
	writeFile(t, filepath.Join(local, "build", "generated.o"), "obj\n") // §9.3: kept
	writeFile(t, filepath.Join(local, "target", "artifact.bin"), "bin\n")
	writeFile(t, filepath.Join(local, ".git", "config"), "[core]\n") // AC-03
	writeFile(t, filepath.Join(local, "__pycache__", "m.pyc"), "x\n")
	writeFile(t, filepath.Join(local, ".venv", "pyvenv.cfg"), "x\n")
	writeFile(t, filepath.Join(local, "config-excluded", "x.txt"), "x\n")
	writeFile(t, filepath.Join(local, ".env"), "SECRET=hunter2\n") // AC-15
	writeFile(t, filepath.Join(local, "secrets", "key.pem"), "key\n")
	writeFile(t, filepath.Join(local, IgnoreFileName), "# secrets\n.env\nsecrets/\n")

	passes, err := localSyncer(t, local, remote).Converge(t.Context())
	if err != nil {
		t.Fatalf("Converge: %v", err)
	}
	if passes != 2 {
		t.Errorf("passes = %d, want 2 for a quiescent tree", passes)
	}

	mustExist(t, filepath.Join(remote, "src", "main.go"))
	mustExist(t, filepath.Join(remote, "untracked.txt"))
	mustExist(t, filepath.Join(remote, "build", "generated.o"))
	mustExist(t, filepath.Join(remote, "target", "artifact.bin"))
	// .rexecignore itself synchronizes (spec §9.4).
	mustExist(t, filepath.Join(remote, IgnoreFileName))

	mustNotExist(t, filepath.Join(remote, ".git"))
	mustNotExist(t, filepath.Join(remote, "__pycache__"))
	mustNotExist(t, filepath.Join(remote, ".venv"))
	mustNotExist(t, filepath.Join(remote, "config-excluded"))
	mustNotExist(t, filepath.Join(remote, ".env"))
	mustNotExist(t, filepath.Join(remote, "secrets"))
}

// AC-02: a locally deleted file disappears from the mirror on the next sync.
func TestIntegrationPropagatesDeletions(t *testing.T) {
	t.Parallel()
	requireRsync(t)

	local, remote := tempRepo(t), t.TempDir()
	writeFile(t, filepath.Join(local, "keep.txt"), "keep\n")
	writeFile(t, filepath.Join(local, "gone", "doomed.txt"), "bye\n")

	s := localSyncer(t, local, remote)
	if _, err := s.Converge(t.Context()); err != nil {
		t.Fatalf("first Converge: %v", err)
	}
	mustExist(t, filepath.Join(remote, "gone", "doomed.txt"))

	if err := os.RemoveAll(filepath.Join(local, "gone")); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if _, err := s.Converge(t.Context()); err != nil {
		t.Fatalf("second Converge: %v", err)
	}

	mustNotExist(t, filepath.Join(remote, "gone"))
	mustExist(t, filepath.Join(remote, "keep.txt"))
}

// A stray file created directly in the mirror is also removed, which is what
// keeps the remote a mirror of local authority (D1) rather than a union.
func TestIntegrationRemovesRemoteOnlyFiles(t *testing.T) {
	t.Parallel()
	requireRsync(t)

	local, remote := tempRepo(t), t.TempDir()
	writeFile(t, filepath.Join(local, "a.txt"), "a\n")
	writeFile(t, filepath.Join(remote, "stray.txt"), "stray\n")

	if _, err := localSyncer(t, local, remote).Converge(t.Context()); err != nil {
		t.Fatalf("Converge: %v", err)
	}
	mustNotExist(t, filepath.Join(remote, "stray.txt"))
}

func TestIntegrationPreservesSymlinksAndExecutableBits(t *testing.T) {
	t.Parallel()
	requireRsync(t)

	local, remote := tempRepo(t), t.TempDir()
	writeFile(t, filepath.Join(local, "run.sh"), "#!/bin/sh\n")
	if err := os.Chmod(filepath.Join(local, "run.sh"), 0o700); err != nil { // #nosec G302 -- test script needs the exec bit to verify executable-bit preservation.
		t.Fatalf("chmod: %v", err)
	}
	if err := os.Symlink("run.sh", filepath.Join(local, "link.sh")); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	if _, err := localSyncer(t, local, remote).Converge(t.Context()); err != nil {
		t.Fatalf("Converge: %v", err)
	}

	info, err := os.Stat(filepath.Join(remote, "run.sh"))
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if info.Mode().Perm()&0o100 == 0 {
		t.Errorf("executable bit lost: mode = %v", info.Mode())
	}
	link, err := os.Lstat(filepath.Join(remote, "link.sh"))
	if err != nil {
		t.Fatalf("lstat: %v", err)
	}
	if link.Mode()&os.ModeSymlink == 0 {
		t.Errorf("symlink not preserved: mode = %v", link.Mode())
	}
}

// AC-16 end to end: a real write landing between the initial pass and the first
// convergence pass forces an extra pass, and execution proceeds once it settles.
func TestIntegrationConvergesAfterMidSyncWrite(t *testing.T) {
	t.Parallel()
	requireRsync(t)

	local, remote := tempRepo(t), t.TempDir()
	writeFile(t, filepath.Join(local, "a.txt"), "a\n")

	s := localSyncer(t, local, remote)
	perturbed := false
	s.Run = func(ctx context.Context, c exec.Cmd) (string, int, error) {
		out, code, err := exec.Output(ctx, c)
		if !perturbed {
			perturbed = true
			writeFile(t, filepath.Join(local, "b.txt"), "written mid-sync\n")
		}
		return out, code, err
	}

	passes, err := s.Converge(t.Context())
	if err != nil {
		t.Fatalf("Converge: %v", err)
	}
	if passes != 3 {
		t.Errorf("passes = %d, want 3 (initial, changed, clean)", passes)
	}
	mustExist(t, filepath.Join(remote, "b.txt"))
}

// AC-17 end to end: a tree that never settles fails before execution.
func TestIntegrationUnstableTreeFails(t *testing.T) {
	t.Parallel()
	requireRsync(t)

	local, remote := tempRepo(t), t.TempDir()
	writeFile(t, filepath.Join(local, "a.txt"), "a\n")

	s := localSyncer(t, local, remote)
	n := 0
	s.Run = func(ctx context.Context, c exec.Cmd) (string, int, error) {
		out, code, err := exec.Output(ctx, c)
		n++
		// The churn must change the file's *size*, not just its contents: see
		// Converge's note on rsync's quick check, which ignores sub-second mtime
		// differences and so would not see a same-size rewrite within a second.
		writeFile(t, filepath.Join(local, "churn.txt"), strings.Repeat("churn\n", n))
		return out, code, err
	}

	if _, err := s.Converge(t.Context()); !errors.Is(err, ErrUnstableTree) {
		t.Fatalf("Converge error = %v, want ErrUnstableTree", err)
	}
}

// Paths containing spaces survive argument construction; -s keeps them off any
// remote shell command line and rsync receives them as single arguments.
func TestIntegrationPathsWithSpaces(t *testing.T) {
	t.Parallel()
	requireRsync(t)

	base := t.TempDir()
	local := filepath.Join(base, "my repo")
	remote := filepath.Join(base, "work trees", "abc def")
	if err := os.MkdirAll(remote, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	writeFile(t, filepath.Join(local, "a file.txt"), "spaces\n")
	writeFile(t, filepath.Join(local, "a dir", "nested file.txt"), "more\n")

	if _, err := localSyncer(t, local, remote).Converge(t.Context()); err != nil {
		t.Fatalf("Converge: %v", err)
	}
	mustExist(t, filepath.Join(remote, "a file.txt"))
	mustExist(t, filepath.Join(remote, "a dir", "nested file.txt"))
}

// AC-14: declared artifacts come back, as files and as directories, and a
// repeated pull is idempotent rather than nesting dist/dist.
func TestIntegrationPullFilesAndDirectories(t *testing.T) {
	t.Parallel()
	requireRsync(t)

	local, remote := tempRepo(t), t.TempDir()
	writeFile(t, filepath.Join(remote, "dist", "pkg.whl"), "wheel\n")
	writeFile(t, filepath.Join(remote, "dist", "sub", "extra.txt"), "extra\n")
	writeFile(t, filepath.Join(remote, "reports", "coverage.xml"), "<coverage/>\n")
	writeFile(t, filepath.Join(remote, "out dir", "art.bin"), "bin\n")

	s := localSyncer(t, local, remote)
	paths := []string{"dist/", "reports/coverage.xml", "out dir"}
	for range 2 { // twice: the second pull must not nest or fail
		if err := s.Pull(t.Context(), paths, ""); err != nil {
			t.Fatalf("Pull: %v", err)
		}
	}

	mustExist(t, filepath.Join(local, "dist", "pkg.whl"))
	mustExist(t, filepath.Join(local, "dist", "sub", "extra.txt"))
	mustExist(t, filepath.Join(local, "reports", "coverage.xml"))
	mustExist(t, filepath.Join(local, "out dir", "art.bin"))
	mustNotExist(t, filepath.Join(local, "dist", "dist"))
}

// A pull adds without removing: the local tree stays authoritative.
func TestIntegrationPullDoesNotDeleteLocalFiles(t *testing.T) {
	t.Parallel()
	requireRsync(t)

	local, remote := tempRepo(t), t.TempDir()
	writeFile(t, filepath.Join(remote, "dist", "pkg.whl"), "wheel\n")
	writeFile(t, filepath.Join(local, "dist", "local-only.txt"), "mine\n")

	if err := localSyncer(t, local, remote).Pull(t.Context(), []string{"dist"}, ""); err != nil {
		t.Fatalf("Pull: %v", err)
	}
	mustExist(t, filepath.Join(local, "dist", "local-only.txt"))
	mustExist(t, filepath.Join(local, "dist", "pkg.whl"))
}

func TestIntegrationPullMissingArtifactFails(t *testing.T) {
	t.Parallel()
	requireRsync(t)

	local, remote := tempRepo(t), t.TempDir()
	writeFile(t, filepath.Join(remote, "present.txt"), "here\n")

	err := localSyncer(t, local, remote).Pull(t.Context(), []string{"absent.txt", "present.txt"}, "")
	if err == nil {
		t.Fatal("Pull = nil error, want failure for the missing artifact")
	}
	// The requested artifact that does exist still arrives.
	mustExist(t, filepath.Join(local, "present.txt"))
}

func TestNewAssemblesExcludesFromConfig(t *testing.T) {
	t.Parallel()

	root := tempRepo(t)
	writeFile(t, filepath.Join(root, IgnoreFileName), "scratch/\n")

	cfg := config.Defaults()
	cfg.SyncExclude = []string{"datasets/"}

	s, err := New(cfg, root, "/srv/rexec/wt")
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if s.Host != cfg.Host || s.MaxPasses != cfg.MaxSyncPasses {
		t.Errorf("New did not carry host/passes: %+v", s)
	}
	want := append(MandatoryExcludes(), DefaultExcludes()...)
	want = append(want, "datasets/", "scratch/")
	if !slices.Equal(s.Excludes, want) {
		t.Errorf("Excludes\n got %q\nwant %q", s.Excludes, want)
	}
}

func TestNewPropagatesExcludeFailure(t *testing.T) {
	t.Parallel()

	root := tempRepo(t)
	if err := os.Mkdir(filepath.Join(root, IgnoreFileName), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if _, err := New(config.Defaults(), root, "/srv/rexec/wt"); err == nil {
		t.Fatal("New = nil error, want the exclude-assembly failure")
	}
}

// The schema-1 syncer is the one the run lifecycle builds, so the properties
// that matter are proved against the real rsync through NewRoot rather than
// through a hand-assembled Syncer: both correlated record files stay local,
// `.git/` stays local, `[sync].exclude` applies, and a stale `.rexecignore`
// contributes nothing (FR-008, DR-001, DR-003).
func TestIntegrationRootSyncerWithholdsRecordsAndIgnoresLegacyIgnoreFile(t *testing.T) {
	requireRsync(t)

	local, remote := tempRepo(t), t.TempDir()
	writeFile(t, filepath.Join(local, "src", "main.go"), "package main")
	writeFile(t, filepath.Join(local, ".git", "HEAD"), "ref: refs/heads/main")
	writeFile(t, filepath.Join(local, ".rexec", "history.jsonl"), "{}")
	writeFile(t, filepath.Join(local, ".rexec", "diagnostics.log"), "debug")
	writeFile(t, filepath.Join(local, "config-excluded", "keep.txt"), "local only")
	// A repository that has not migrated still carries the file; it must not
	// influence the transfer, because configuration loading is what rejects it.
	writeFile(t, filepath.Join(local, ".rexecignore"), "src/\n")

	root := config.Root{Sync: config.SyncPolicy{Exclude: []string{"config-excluded/"}, MaxPasses: 3}}
	syncer, err := NewRoot(root, local, remote, nil)
	if err != nil {
		t.Fatalf("NewRoot: %v", err)
	}
	syncer.Stderr = os.Stderr

	if _, err := syncer.Converge(context.Background()); err != nil {
		t.Fatalf("Converge: %v", err)
	}

	mustExist(t, filepath.Join(remote, "src", "main.go"))
	mustNotExist(t, filepath.Join(remote, ".git"))
	mustNotExist(t, filepath.Join(remote, ".rexec"))
	mustNotExist(t, filepath.Join(remote, "config-excluded"))
}

// Saved dirty and untracked content is a first-class input and a local deletion
// must reach the mirror: the local checkout is authoritative, so the mirror
// tracks it in both directions (FR-008, NG-004).
func TestIntegrationRootSyncerMirrorsSavedEditsAndDeletions(t *testing.T) {
	requireRsync(t)

	local, remote := tempRepo(t), t.TempDir()
	writeFile(t, filepath.Join(local, "tracked.txt"), "v1")
	writeFile(t, filepath.Join(local, "untracked.txt"), "never committed")

	root := config.Root{Sync: config.SyncPolicy{MaxPasses: 3}}
	syncer, err := NewRoot(root, local, remote, nil)
	if err != nil {
		t.Fatalf("NewRoot: %v", err)
	}
	syncer.Stderr = os.Stderr

	if _, err := syncer.Converge(context.Background()); err != nil {
		t.Fatalf("first Converge: %v", err)
	}
	mustExist(t, filepath.Join(remote, "untracked.txt"))

	writeFile(t, filepath.Join(local, "tracked.txt"), "v2 dirty")
	if err := os.Remove(filepath.Join(local, "untracked.txt")); err != nil {
		t.Fatalf("remove local file: %v", err)
	}
	if _, err := syncer.Converge(context.Background()); err != nil {
		t.Fatalf("second Converge: %v", err)
	}

	got, err := os.ReadFile(filepath.Join(remote, "tracked.txt")) // #nosec G304 -- test sandbox path.
	if err != nil {
		t.Fatalf("read mirrored file: %v", err)
	}
	if string(got) != "v2 dirty" {
		t.Errorf("mirrored content = %q, want the saved dirty content", got)
	}
	mustNotExist(t, filepath.Join(remote, "untracked.txt"))
}

// Issue #11: a linked worktree created inside the repository is an ordinary
// directory to rsync, so before the implicit exclusion the whole sibling
// checkout was mirrored as content of the parent workspace — where it churned
// under convergence and stranded directories the mirror could not reconcile
// (fleet usage review 2026-08-26, rec 11; the stale-directory exit 22 of that
// day). Only real rsync can prove the anchored pattern actually withholds it.
func TestIntegrationNestedWorktreeIsNotMirrored(t *testing.T) {
	requireRsync(t)

	local, home := gitFixture(t)
	git(t, home, local, "worktree", "add", "--quiet", "-b", "leg-a", ".claude/worktrees/leg-a")
	// A file only the nested worktree carries: its absence remotely cannot then
	// be explained by the mandatory `.git` rule alone.
	if err := os.WriteFile(filepath.Join(local, ".claude", "worktrees", "leg-a", "leg-only.txt"), []byte("leg\n"), 0o600); err != nil {
		t.Fatalf("write nested worktree file: %v", err)
	}

	remote := t.TempDir()
	excludes, err := BuildRootExcludes(local, config.SyncPolicy{})
	if err != nil {
		t.Fatalf("BuildRootExcludes: %v", err)
	}
	s := &Syncer{
		LocalRoot:      local,
		RemoteWorktree: remote,
		Excludes:       excludes,
		MaxPasses:      3,
		Stderr:         os.Stderr,
	}
	if _, err := s.Converge(t.Context()); err != nil {
		t.Fatalf("Converge: %v", err)
	}

	mustNotExist(t, filepath.Join(remote, ".claude", "worktrees", "leg-a"))
	// The control: the exclusion is scoped to the worktree directory, not to
	// everything sharing its parent path.
	if err := os.WriteFile(filepath.Join(local, ".claude", "settings.json"), []byte("{}\n"), 0o600); err != nil {
		t.Fatalf("write sibling file: %v", err)
	}
	if _, err := s.Converge(t.Context()); err != nil {
		t.Fatalf("second Converge: %v", err)
	}
	mustExist(t, filepath.Join(remote, ".claude", "settings.json"))
	mustNotExist(t, filepath.Join(remote, ".claude", "worktrees", "leg-a"))
}

// Issue #10 against the real rsync: a directory removed locally whose only
// remaining mirror content is excluded must still be deleted from the mirror.
//
// With a plain --exclude rule the excluded cache is *protected* on the receiver,
// so `pkg` never becomes empty: rsync prints "cannot delete non-empty
// directory: pkg" on stdout and exits 0 on every pass, forever. The perishable
// modifier drops that protection inside a directory being deleted, which is why
// this converges without recovery — the hook must not be called.
func TestIntegrationDeletesOrphanDirectoryHoldingExcludedContent(t *testing.T) {
	t.Parallel()
	requireRsync(t)

	local, remote := tempRepo(t), t.TempDir()
	writeFile(t, filepath.Join(local, "keep.txt"), "keep\n")
	writeFile(t, filepath.Join(local, "pkg", "main.go"), "package pkg\n")

	s := localSyncer(t, local, remote)
	rm := &recorder{}
	s.RemoveRemote = rm.remove
	if _, err := s.Converge(t.Context()); err != nil {
		t.Fatalf("first Converge: %v", err)
	}
	mustExist(t, filepath.Join(remote, "pkg", "main.go"))

	// The cache is worker-generated: it exists only in the mirror, and it is
	// excluded, so nothing local will ever delete it.
	writeFile(t, filepath.Join(remote, "pkg", ".ruff_cache", "CACHEDIR.TAG"), "signature\n")
	if err := os.RemoveAll(filepath.Join(local, "pkg")); err != nil {
		t.Fatalf("remove local package: %v", err)
	}

	passes, err := s.Converge(t.Context())
	if err != nil {
		t.Fatalf("second Converge: %v", err)
	}
	if passes != 2 {
		t.Errorf("passes = %d, want 2: the deletion must settle immediately", passes)
	}
	mustNotExist(t, filepath.Join(remote, "pkg"))
	if rm.calls != 0 {
		t.Errorf("recovery ran (%q); the filter rule alone must delete the orphan", rm.roots)
	}
	mustExist(t, filepath.Join(remote, "keep.txt"))
}

// FR-025 against the real rsync, and the complement of the orphan test above:
// the perishable modifier that lets a *deleted* directory take its excluded
// content with it must not reach excluded content in a directory that still
// exists locally. Worker-generated caches (.ruff_cache, .venv, build output)
// are the whole point of excluding them — they live only in the mirror, so if
// convergence reaped them the next remote build would start cold on every run.
//
// The two tests pin the two halves of one rule; a fix to either that widened
// the deletion (a plain --delete-excluded, say) would pass the orphan test and
// fail this one.
func TestIntegrationKeepsExcludedContentUnderALiveDirectory(t *testing.T) {
	t.Parallel()
	requireRsync(t)

	local, remote := tempRepo(t), t.TempDir()
	writeFile(t, filepath.Join(local, "keep.txt"), "keep\n")
	writeFile(t, filepath.Join(local, "pkg", "p.go"), "package pkg\n")

	s := localSyncer(t, local, remote)
	rm := &recorder{}
	s.RemoveRemote = rm.remove
	if _, err := s.Converge(t.Context()); err != nil {
		t.Fatalf("first Converge: %v", err)
	}

	// Worker-generated and excluded: it exists only in the mirror, and `pkg`
	// itself stays present locally for the whole test.
	cache := filepath.Join(remote, "pkg", ".ruff_cache", "x")
	writeFile(t, cache, "cached\n")

	// A local edit under the same directory, so the second pass genuinely has
	// work to do there rather than being a no-op that could not have deleted
	// anything either way.
	writeFile(t, filepath.Join(local, "pkg", "p.go"), "package pkg // edited\n")
	if _, err := s.Converge(t.Context()); err != nil {
		t.Fatalf("second Converge: %v", err)
	}

	mustExist(t, cache)
	mustExist(t, filepath.Join(remote, "pkg", "p.go"))
	if rm.calls != 0 {
		t.Errorf("recovery ran (%q); nothing was orphaned", rm.roots)
	}
}

func TestIntegrationPreserveKeepsExactWorkerPathUnderAbsentLocalParent(t *testing.T) {
	t.Parallel()
	requireRsync(t)

	local, remote := tempRepo(t), t.TempDir()
	writeFile(t, filepath.Join(local, "keep.txt"), "keep\n")
	writeFile(t, filepath.Join(remote, "build", "go-verify.stamp"), "worker state\n")
	writeFile(t, filepath.Join(remote, "build", "tool-cache", "index"), "second worker state\n")
	writeFile(t, filepath.Join(remote, "build", "stale-sibling.txt"), "delete me\n")
	writeFile(t, filepath.Join(remote, "ordinary", "excluded.stamp"), "perishable\n")

	root := config.Root{Sync: config.SyncPolicy{
		Exclude:   []string{"ordinary/excluded.stamp"},
		Preserve:  []string{"build/go-verify.stamp", "build/tool-cache/index"},
		MaxPasses: 3,
	}}
	s, err := NewRoot(root, local, remote, nil)
	if err != nil {
		t.Fatalf("NewRoot: %v", err)
	}
	s.Stderr = os.Stderr
	if _, err := s.Converge(t.Context()); err != nil {
		t.Fatalf("Converge: %v", err)
	}

	mustExist(t, filepath.Join(remote, "build", "go-verify.stamp"))
	mustExist(t, filepath.Join(remote, "build", "tool-cache", "index"))
	mustNotExist(t, filepath.Join(remote, "build", "stale-sibling.txt"))
	mustNotExist(t, filepath.Join(remote, "ordinary"))
	mustExist(t, filepath.Join(remote, "keep.txt"))
}

func TestIntegrationPreserveCleanupRefusesSymlinkedAbsentAncestor(t *testing.T) {
	t.Parallel()
	requireRsync(t)

	local, remote := tempRepo(t), t.TempDir()
	external := t.TempDir()
	writeFile(t, filepath.Join(local, "keep.txt"), "keep\n")
	writeFile(t, filepath.Join(external, "go-verify.stamp"), "worker state\n")
	canary := filepath.Join(external, "must-survive.txt")
	writeFile(t, canary, "outside the mirror\n")
	if err := os.Symlink(external, filepath.Join(remote, "build")); err != nil {
		t.Fatalf("symlink preserve root: %v", err)
	}

	root := config.Root{Sync: config.SyncPolicy{
		Preserve:  []string{"build/go-verify.stamp"},
		MaxPasses: 3,
	}}
	s, err := NewRoot(root, local, remote, nil)
	if err != nil {
		t.Fatalf("NewRoot: %v", err)
	}
	s.Stderr = os.Stderr
	if _, err := s.Converge(t.Context()); err == nil {
		t.Fatal("Converge succeeded through a symlinked preserve cleanup root")
	}

	mustExist(t, canary)
	mustExist(t, filepath.Join(external, "go-verify.stamp"))
}

func TestIntegrationPreserveDeletesNonPreservedSiblingUnderLiveParent(t *testing.T) {
	t.Parallel()
	requireRsync(t)

	local, remote := tempRepo(t), t.TempDir()
	writeFile(t, filepath.Join(local, "build", "source.txt"), "source\n")
	writeFile(t, filepath.Join(local, "build", "go-verify.stamp"), "local state\n")
	writeFile(t, filepath.Join(remote, "build", "go-verify.stamp"), "worker state\n")
	writeFile(t, filepath.Join(remote, "build", "stale-sibling.txt"), "delete me\n")

	root := config.Root{Sync: config.SyncPolicy{
		Preserve:  []string{"build/go-verify.stamp"},
		MaxPasses: 3,
	}}
	s, err := NewRoot(root, local, remote, nil)
	if err != nil {
		t.Fatalf("NewRoot: %v", err)
	}
	s.Stderr = os.Stderr
	if _, err := s.Converge(t.Context()); err != nil {
		t.Fatalf("Converge: %v", err)
	}

	mustExist(t, filepath.Join(remote, "build", "go-verify.stamp"))
	mustExist(t, filepath.Join(remote, "build", "source.txt"))
	mustNotExist(t, filepath.Join(remote, "build", "stale-sibling.txt"))
	got, err := os.ReadFile(filepath.Join(remote, "build", "go-verify.stamp")) // #nosec G304 -- test sandbox path.
	if err != nil {
		t.Fatalf("read preserved worker path: %v", err)
	}
	if string(got) != "worker state\n" {
		t.Errorf("preserved content = %q, want worker bytes unchanged", got)
	}
}

// Issue #11 against the real rsync: a nested worktree copy that reached the
// mirror before the rule existed must be deleted, not preserved.
//
// The removal hook here records without removing, so the assertion is about the
// hide rule: an exclude rule would protect the stale copy on the receiver
// forever, while a hide rule withholds the worktree from the transfer and still
// lets --delete reap what is already there.
func TestIntegrationNestedWorktreeCopyIsDeletedFromTheMirror(t *testing.T) {
	local, home := gitFixture(t)
	git(t, home, local, "worktree", "add", "--quiet", "-b", "leg-h", ".claude/worktrees/leg-h")

	remote := t.TempDir()
	poison := filepath.Join(remote, ".claude", "worktrees", "leg-h", "poison.txt")
	writeFile(t, poison, "mirrored before the rule existed\n")

	excludes, err := BuildRootExcludes(local, config.SyncPolicy{})
	if err != nil {
		t.Fatalf("BuildRootExcludes: %v", err)
	}
	nested, err := NestedWorktreeExcludes(local)
	if err != nil {
		t.Fatalf("NestedWorktreeExcludes: %v", err)
	}
	rm := &recorder{}
	s := &Syncer{
		LocalRoot:       local,
		RemoteWorktree:  remote,
		Excludes:        excludes,
		NestedWorktrees: nested,
		MaxPasses:       3,
		Stderr:          os.Stderr,
		RemoveRemote:    rm.remove,
	}
	if _, err := s.Converge(t.Context()); err != nil {
		t.Fatalf("Converge: %v", err)
	}

	mustNotExist(t, poison)
	mustNotExist(t, filepath.Join(remote, ".claude", "worktrees", "leg-h"))
	// The purge still ran, and it asked for the worktree by root-relative path
	// with no anchoring slash: that is the contract the remote remover validates.
	if rm.calls != 1 || !slices.Equal(rm.roots[0], []string{".claude/worktrees/leg-h"}) {
		t.Errorf("purge = %q in %d calls, want one call naming the worktree", rm.roots, rm.calls)
	}
	// The nested worktree's own content was never sent: the mirror has the
	// parent directory and nothing below it.
	mustNotExist(t, filepath.Join(remote, ".claude", "worktrees", "leg-h", "after.txt"))
}

func TestIntegrationNestedWorktreePurgeOverridesPreserve(t *testing.T) {
	local, home := gitFixture(t)
	git(t, home, local, "worktree", "add", "--quiet", "-b", "leg-preserved", ".claude/worktrees/leg-preserved")

	remote := t.TempDir()
	poison := filepath.Join(remote, ".claude", "worktrees", "leg-preserved", "poison.txt")
	writeFile(t, poison, "must be purged\n")

	excludes, err := BuildRootExcludes(local, config.SyncPolicy{})
	if err != nil {
		t.Fatalf("BuildRootExcludes: %v", err)
	}
	nested, err := NestedWorktreeExcludes(local)
	if err != nil {
		t.Fatalf("NestedWorktreeExcludes: %v", err)
	}
	s := &Syncer{
		LocalRoot:       local,
		RemoteWorktree:  remote,
		Excludes:        excludes,
		Preserve:        []string{".claude/worktrees/leg-preserved"},
		NestedWorktrees: nested,
		MaxPasses:       3,
		Stderr:          os.Stderr,
	}
	if _, err := s.Converge(t.Context()); err != nil {
		t.Fatalf("Converge: %v", err)
	}

	mustNotExist(t, poison)
	mustNotExist(t, filepath.Join(remote, ".claude", "worktrees", "leg-preserved"))
}

// The purge is what covers the case the hide rule cannot reach: when the
// developer's own configuration excludes the worktree's parent directory, rsync
// never descends into it, so a stale copy below it is invisible to --delete.
// Local mode with no hook removes it directly, under the same containment check
// the remote path uses.
func TestIntegrationNestedWorktreePurgeReachesAnExcludedParent(t *testing.T) {
	local, home := gitFixture(t)
	git(t, home, local, "worktree", "add", "--quiet", "-b", "leg-p", ".claude/worktrees/leg-p")

	remote := t.TempDir()
	poison := filepath.Join(remote, ".claude", "worktrees", "leg-p", "poison.txt")
	writeFile(t, poison, "mirrored before the rule existed\n")
	// A sibling under the same excluded parent proves the purge is scoped to the
	// registered worktree rather than deleting the excluded subtree wholesale.
	sibling := filepath.Join(remote, ".claude", "settings.json")
	writeFile(t, sibling, "{}\n")

	excludes, err := BuildRootExcludes(local, config.SyncPolicy{Exclude: []string{".claude/"}})
	if err != nil {
		t.Fatalf("BuildRootExcludes: %v", err)
	}
	nested, err := NestedWorktreeExcludes(local)
	if err != nil {
		t.Fatalf("NestedWorktreeExcludes: %v", err)
	}
	s := &Syncer{
		LocalRoot:       local,
		RemoteWorktree:  remote,
		Excludes:        excludes,
		NestedWorktrees: nested,
		MaxPasses:       3,
		Stderr:          os.Stderr,
	}
	if _, err := s.Converge(t.Context()); err != nil {
		t.Fatalf("Converge: %v", err)
	}

	mustNotExist(t, filepath.Join(remote, ".claude", "worktrees", "leg-p"))
	mustExist(t, sibling)
}
