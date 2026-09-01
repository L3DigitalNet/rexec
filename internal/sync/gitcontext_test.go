package sync

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	osexec "os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/L3DigitalNet/remote-execution/internal/config"
	"github.com/L3DigitalNet/remote-execution/internal/exec"
	"github.com/L3DigitalNet/remote-execution/internal/workspace"
)

// These tests drive the real system rsync and the real system git between
// temporary directories, with Host empty so no ssh is involved. Only the two
// real binaries can prove the properties that matter: that the allow-list
// actually withholds the local config and hooks, that a mirror pass does not
// destroy the materialized context, and that `git log --follow` resolves a
// rename through objects that arrived over rsync rather than through a clone.

func requireGit(t *testing.T) {
	t.Helper()
	if _, err := osexec.LookPath("git"); err != nil {
		t.Skipf("git not available: %v", err)
	}
}

// gitEnv isolates every git invocation in these tests from the developer's own
// Git installation. The global and system configuration are replaced rather
// than merely overridden, because a global core.hooksPath or commit-blocking
// hook on the machine running the suite would otherwise decide whether the
// fixture can be built at all.
func gitEnv(home string) []string {
	return append(os.Environ(),
		"HOME="+home,
		"GIT_CONFIG_GLOBAL="+filepath.Join(home, "gitconfig"),
		"GIT_CONFIG_SYSTEM="+os.DevNull,
		"GIT_AUTHOR_NAME=rexec test",
		"GIT_AUTHOR_EMAIL=test@example.invalid",
		"GIT_COMMITTER_NAME=rexec test",
		"GIT_COMMITTER_EMAIL=test@example.invalid",
	)
}

func git(t *testing.T, home, dir string, args ...string) string {
	t.Helper()
	cmd := osexec.Command("git", args...) // #nosec G204 -- arguments are test literals.
	cmd.Dir = dir
	cmd.Env = gitEnv(home)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s in %s: %v\n%s", strings.Join(args, " "), dir, err, out)
	}
	return strings.TrimSpace(string(out))
}

// gitFixture builds a repository whose history exercises every capability the
// opt-in promises: a rename (so `log --follow` has something to follow), a
// staged addition (so the index carries state HEAD does not), an unstaged
// modification (so the working tree differs from HEAD exactly as it does
// locally), a credential-bearing config and an executable hook.
//
// It returns the repository root and the private HOME the fixture was built
// with; callers reuse the same HOME so that reads of the materialized context
// are isolated too.
func gitFixture(t *testing.T) (root, home string) {
	t.Helper()
	requireGit(t)
	requireRsync(t)

	base := t.TempDir()
	root, home = filepath.Join(base, "repo"), filepath.Join(base, "home")
	for _, dir := range []string{root, home} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatalf("create %s: %v", dir, err)
		}
	}

	git(t, home, root, "init", "--quiet", "--initial-branch=main", ".")
	git(t, home, root, "config", "credential.helper", "store --file=/tmp/rexec-test-credential-secret")
	git(t, home, root, "config", "remote.origin.url", "https://user:HOOKANDCONFIGSECRET@example.invalid/x.git")
	writeFile(t, filepath.Join(root, ".git", "hooks", "pre-commit"), "#!/bin/sh\n# HOOKANDCONFIGSECRET\n")

	writeFile(t, filepath.Join(root, "before.txt"), "one\n")
	git(t, home, root, "add", "before.txt")
	git(t, home, root, "commit", "--quiet", "-m", "one")
	git(t, home, root, "mv", "before.txt", "after.txt")
	git(t, home, root, "commit", "--quiet", "-m", "rename")

	writeFile(t, filepath.Join(root, "staged.txt"), "staged\n")
	git(t, home, root, "add", "staged.txt")
	writeFile(t, filepath.Join(root, "after.txt"), "one\nunstaged\n")
	return root, home
}

// materialize runs the mirror transfer and then the Git-context transfer into
// remote, exactly as the run lifecycle does, and writes the generated config
// the way cmd/rexec does over ssh.
func materialize(t *testing.T, local, remote string, gc GitContext) {
	t.Helper()

	excludes, err := BuildRootExcludes(local, config.SyncPolicy{GitContext: true})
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
	if err := s.PushGitContext(t.Context(), gc, ""); err != nil {
		t.Fatalf("PushGitContext: %v", err)
	}
	writeFile(t, filepath.Join(s.GitContextDest(), "config"), RemoteGitConfig(gc.ObjectFormat))
}

// AC (issue #6): with the opt-in enabled, the three Git reads a verification
// gate depends on succeed on the mirror and agree with the local repository at
// the synchronized revision.
func TestIntegrationGitContextMakesHistoryReadable(t *testing.T) {
	local, home := gitFixture(t)
	remote := t.TempDir()

	gc, err := DiscoverGitContext(t.Context(), local)
	if err != nil {
		t.Fatalf("DiscoverGitContext: %v", err)
	}
	if gc.GitDir != filepath.Join(local, ".git") || gc.CommonDir != gc.GitDir {
		t.Errorf("ordinary checkout: gitdir %q, commondir %q, want both %q", gc.GitDir, gc.CommonDir, filepath.Join(local, ".git"))
	}
	materialize(t, local, remote, gc)

	if got := git(t, home, remote, "rev-parse", "HEAD"); got != gc.Head {
		t.Errorf("remote HEAD = %q, want %q", got, gc.Head)
	}
	// The index is what carries staged state; the working tree carries the
	// unstaged edit. Both must be visible, which is the definition of
	// consistency the opt-in documents.
	wantFiles := []string{"after.txt", "staged.txt"}
	if got := strings.Fields(git(t, home, remote, "ls-files")); !slices.Equal(got, wantFiles) {
		t.Errorf("remote ls-files = %q, want %q", got, wantFiles)
	}
	log := git(t, home, remote, "log", "--follow", "--format=%s", "--", "after.txt")
	if got := strings.Fields(log); !slices.Equal(got, []string{"rename", "one"}) {
		t.Errorf("remote log --follow = %q, want the rename traced back to the original commit", log)
	}
	if got := git(t, home, remote, "rev-parse", "--show-prefix"); got != "" {
		t.Errorf("remote --show-prefix = %q, want empty: Git must discover the materialized context, not an enclosing repository", got)
	}
}

// Sanitization: the allow-list is what decides disclosure, so the two files
// that carry credentials and executable code must be absent from the worker's
// copy, and their contents must appear nowhere under it.
func TestIntegrationGitContextWithholdsConfigAndHooks(t *testing.T) {
	local, _ := gitFixture(t)
	remote := t.TempDir()

	gc, err := DiscoverGitContext(t.Context(), local)
	if err != nil {
		t.Fatalf("DiscoverGitContext: %v", err)
	}
	// Deliberately not calling materialize: the generated config is written
	// separately in production, so what PushGitContext alone leaves behind is
	// what this test must inspect.
	excludes, err := BuildRootExcludes(local, config.SyncPolicy{GitContext: true})
	if err != nil {
		t.Fatalf("BuildRootExcludes: %v", err)
	}
	s := &Syncer{LocalRoot: local, RemoteWorktree: remote, Excludes: excludes, Stderr: os.Stderr}
	if err := s.PushGitContext(t.Context(), gc, ""); err != nil {
		t.Fatalf("PushGitContext: %v", err)
	}

	dest := s.GitContextDest()
	mustNotExist(t, filepath.Join(dest, "config"))
	mustNotExist(t, filepath.Join(dest, "hooks"))
	mustNotExist(t, filepath.Join(dest, "logs"))
	mustExist(t, filepath.Join(dest, "HEAD"))
	mustExist(t, filepath.Join(dest, "index"))
	mustExist(t, filepath.Join(dest, "objects"))

	if found := grepTree(t, remote, "HOOKANDCONFIGSECRET"); len(found) > 0 {
		t.Errorf("local Git config or hook content reached the worker copy at %v", found)
	}
}

// grepTree returns every file under root whose bytes contain needle. It reads
// whole files rather than shelling out so the assertion does not depend on
// which grep the test host ships, and it walks through an os.Root so a symlink
// planted in the tree cannot redirect the read outside it.
func grepTree(t *testing.T, root, needle string) []string {
	t.Helper()

	dir, err := os.OpenRoot(root)
	if err != nil {
		t.Fatalf("open %s: %v", root, err)
	}
	defer func() { _ = dir.Close() }()

	var found []string
	err = fs.WalkDir(dir.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, readErr := fs.ReadFile(dir.FS(), name)
		if readErr != nil {
			return readErr
		}
		if strings.Contains(string(data), needle) {
			found = append(found, name)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	return found
}

// Issue #2: a `git worktree` checkout must gain the same context. Its HEAD and
// index live in a per-worktree Git directory while objects and refs live in the
// main checkout's, so taking everything from one source would materialize the
// wrong branch and the wrong staged state.
func TestIntegrationGitContextCoversWorktreeCheckouts(t *testing.T) {
	main, home := gitFixture(t)
	base := t.TempDir()
	checkout := filepath.Join(base, "wt")
	git(t, home, main, "worktree", "add", "--quiet", "-b", "feature", checkout)
	writeFile(t, filepath.Join(checkout, "worktree-only.txt"), "wt\n")
	git(t, home, checkout, "add", "worktree-only.txt")

	gc, err := DiscoverGitContext(t.Context(), checkout)
	if err != nil {
		t.Fatalf("DiscoverGitContext: %v", err)
	}
	if gc.GitDir == gc.CommonDir {
		t.Fatalf("worktree checkout resolved gitdir == commondir (%q); the fixture is not a real worktree", gc.GitDir)
	}
	if gc.CommonDir != filepath.Join(main, ".git") {
		t.Errorf("commondir = %q, want the main checkout's %q", gc.CommonDir, filepath.Join(main, ".git"))
	}

	remote := t.TempDir()
	materialize(t, checkout, remote, gc)

	if got := git(t, home, remote, "rev-parse", "HEAD"); got != gc.Head {
		t.Errorf("remote HEAD = %q, want the worktree's %q", got, gc.Head)
	}
	if got := git(t, home, remote, "rev-parse", "--abbrev-ref", "HEAD"); got != "feature" {
		t.Errorf("remote branch = %q, want the worktree's own branch", got)
	}
	if got := git(t, home, remote, "ls-files"); !strings.Contains(got, "worktree-only.txt") {
		t.Errorf("remote ls-files = %q, want the worktree's staged addition", got)
	}
	log := git(t, home, remote, "log", "--follow", "--format=%s", "--", "after.txt")
	if got := strings.Fields(log); !slices.Equal(got, []string{"rename", "one"}) {
		t.Errorf("remote log --follow = %q, want the shared history from the common directory", log)
	}
}

// The mirror's own transfer must not destroy the context. This is the exact
// interaction the slash-less [MandatoryExclude] exists for: in a worktree
// checkout the local `.git` is a pointer *file*, which `.git/` does not match,
// so under the narrower rule rsync would replace the materialized directory with
// that file on every pass and leave a repository nothing can open.
func TestIntegrationMirrorPassPreservesTheGitContext(t *testing.T) {
	main, home := gitFixture(t)
	base := t.TempDir()
	checkout := filepath.Join(base, "wt")
	git(t, home, main, "worktree", "add", "--quiet", "-b", "feature", checkout)

	gc, err := DiscoverGitContext(t.Context(), checkout)
	if err != nil {
		t.Fatalf("DiscoverGitContext: %v", err)
	}
	remote := t.TempDir()
	materialize(t, checkout, remote, gc)

	// A second full mirror pass, after the context is in place, is the case
	// that regresses.
	excludes, err := BuildRootExcludes(checkout, config.SyncPolicy{GitContext: true})
	if err != nil {
		t.Fatalf("BuildRootExcludes: %v", err)
	}
	s := &Syncer{
		LocalRoot:      checkout,
		RemoteWorktree: remote,
		Excludes:       excludes,
		MaxPasses:      3,
		Stderr:         os.Stderr,
	}
	if _, err := s.Converge(t.Context()); err != nil {
		t.Fatalf("second Converge: %v", err)
	}

	info, err := os.Stat(filepath.Join(remote, GitContextDirName))
	if err != nil || !info.IsDir() {
		t.Fatalf("after a second mirror pass, %s is not a directory (err %v)", GitContextDirName, err)
	}
	if got := git(t, home, remote, "rev-parse", "HEAD"); got != gc.Head {
		t.Errorf("remote HEAD after a second mirror pass = %q, want %q", got, gc.Head)
	}
}

// Issue #8: with the opt-in absent — the default — no Git metadata reaches the
// mirror in either checkout shape.
//
// The worktree case is the regression. Its local `.git` is a pointer file
// holding `gitdir: <absolute local path>`, which the old directory-only `.git/`
// rule did not match, so rsync transferred it: a local filesystem path
// disclosed to the worker and an inert artifact left behind. The ordinary case
// is here as the control, because the fix widened a mandatory rule and the
// obvious way to get this wrong is to start withholding tracked content.
func TestIntegrationDefaultSyncSendsNoGitMetadata(t *testing.T) {
	main, home := gitFixture(t)
	base := t.TempDir()
	worktree := filepath.Join(base, "wt")
	git(t, home, main, "worktree", "add", "--quiet", "-b", "feature", worktree)

	for name, checkout := range map[string]string{"ordinary checkout": main, "worktree checkout": worktree} {
		t.Run(name, func(t *testing.T) {
			remote := t.TempDir()
			excludes, err := BuildRootExcludes(checkout, config.SyncPolicy{})
			if err != nil {
				t.Fatalf("BuildRootExcludes: %v", err)
			}
			s := &Syncer{
				LocalRoot:      checkout,
				RemoteWorktree: remote,
				Excludes:       excludes,
				MaxPasses:      3,
				Stderr:         os.Stderr,
			}
			if _, err := s.Converge(t.Context()); err != nil {
				t.Fatalf("Converge: %v", err)
			}

			// Lstat, not Stat: the artifact under test is a regular file in the
			// worktree case and a directory in the ordinary one, and Stat on a
			// dangling pointer would answer for neither.
			if info, err := os.Lstat(filepath.Join(remote, GitContextDirName)); err == nil {
				t.Errorf("the mirror carries %s (mode %s); no Git metadata may be synchronized by default",
					GitContextDirName, info.Mode())
			}
			// The pointer file's whole payload is an absolute path to the local
			// gitdir, so the main checkout's path appearing anywhere under the
			// mirror means it leaked even if the file itself was renamed away.
			if found := grepTree(t, remote, main); len(found) > 0 {
				t.Errorf("a local filesystem path reached the mirror at %v", found)
			}
			// The control: withholding metadata must not withhold tracked content.
			mustExist(t, filepath.Join(remote, "after.txt"))
		})
	}
}

// Disposability: whatever a worker-side Git command writes into the context is
// gone after the next materialization, so a remote mutation can never
// accumulate or be mistaken for local state.
func TestIntegrationGitContextIsRebuiltEachTime(t *testing.T) {
	local, _ := gitFixture(t)
	remote := t.TempDir()

	gc, err := DiscoverGitContext(t.Context(), local)
	if err != nil {
		t.Fatalf("DiscoverGitContext: %v", err)
	}
	materialize(t, local, remote, gc)

	stray := filepath.Join(remote, GitContextDirName, "ORIG_HEAD")
	writeFile(t, stray, "0000000000000000000000000000000000000000\n")
	materialize(t, local, remote, gc)
	mustNotExist(t, stray)
}

// An object store that borrows objects through alternates cannot be
// materialized: the borrowed path does not exist on the worker, so the context
// would resolve HEAD and then fail on the first history read. It fails closed
// at discovery instead.
func TestDiscoverGitContextRejectsAlternates(t *testing.T) {
	local, _ := gitFixture(t)
	writeFile(t, filepath.Join(local, ".git", "objects", "info", "alternates"), "/nonexistent/objects\n")

	if _, err := DiscoverGitContext(t.Context(), local); err == nil {
		t.Fatal("DiscoverGitContext accepted a repository backed by alternates")
	}
}

// The exclusion list must not vary with the opt-in. It once did — the enabled
// path appended its own slash-less `.git` while the default path kept `.git/` —
// and that divergence is what let a worktree checkout's pointer file reach the
// mirror by default (issue #8). One rule for both states is what makes the two
// unable to drift apart again.
func TestBuildRootExcludesDoesNotVaryWithGitContext(t *testing.T) {
	t.Parallel()

	repo := tempRepo(t)
	off, err := BuildRootExcludes(repo, config.SyncPolicy{Exclude: []string{"reports/"}})
	if err != nil {
		t.Fatalf("BuildRootExcludes: %v", err)
	}
	on, err := BuildRootExcludes(repo, config.SyncPolicy{Exclude: []string{"reports/"}, GitContext: true})
	if err != nil {
		t.Fatalf("BuildRootExcludes: %v", err)
	}

	want := append(MandatoryExcludes(), DefaultExcludes()...)
	want = append(want, "reports/")
	for name, got := range map[string][]string{"opt-in absent": off, "opt-in enabled": on} {
		if !slices.Equal(got, want) {
			t.Errorf("BuildRootExcludes(%s)\n got %q\nwant %q", name, got, want)
		}
		// Spelled out rather than derived, because the whole defect was the
		// trailing slash: a list rebuilt from the same constant would agree with
		// itself however that constant is spelled.
		if !slices.Contains(got, ".git") {
			t.Errorf("BuildRootExcludes(%s) = %q, want the slash-less %q rule that covers a pointer file", name, got, ".git")
		}
	}
}

// The generated config must declare the object format, because a SHA-256
// repository is unreadable without the matching extension.
func TestRemoteGitConfigDeclaresTheObjectFormat(t *testing.T) {
	t.Parallel()

	sha1 := RemoteGitConfig("sha1")
	if strings.Contains(sha1, "sha256") || !strings.Contains(sha1, "repositoryformatversion = 0") {
		t.Errorf("sha1 config = %q", sha1)
	}
	sha256 := RemoteGitConfig("sha256")
	if !strings.Contains(sha256, "objectformat = sha256") || !strings.Contains(sha256, "repositoryformatversion = 1") {
		t.Errorf("sha256 config = %q", sha256)
	}
	for _, cfg := range []string{sha1, sha256} {
		if strings.Contains(cfg, "credential") || strings.Contains(cfg, "url") || strings.Contains(cfg, "hooksPath") {
			t.Errorf("generated config carries local state: %q", cfg)
		}
	}
}

// The destination guard is a fail-closed assertion, because pass one hands
// --delete-excluded to rsync: an unusable mirror root would aim that deletion
// at whatever directory the transfer happened to start in.
func TestPushGitContextRefusesAnUnusableMirrorRoot(t *testing.T) {
	t.Parallel()

	for name, root := range map[string]string{
		"empty":    "",
		"relative": "worktree",
		"unclean":  "/srv/rexec/../worktree",
		"root":     "/",
	} {
		t.Run(name, func(t *testing.T) {
			// RsyncPath names a binary that does not exist, so a guard that
			// failed to fire would surface as a start failure rather than as a
			// silent pass.
			s := &Syncer{RemoteWorktree: root, RsyncPath: "rexec-rsync-must-never-run"}
			if err := s.PushGitContext(t.Context(), GitContext{CommonDir: t.TempDir(), GitDir: t.TempDir()}, ""); err == nil {
				t.Fatalf("PushGitContext accepted mirror root %q", root)
			}
		})
	}
}

// gitContextPass scripts one rsync invocation for gitContextRunner, including
// what that invocation writes to standard error.
type gitContextPass struct {
	code   int
	stderr string
}

// gitContextRunner replays scripted rsync results for PushGitContext. It is
// separate from converge_test.go's fakeRunner because these cases turn on what
// rsync wrote to standard error, which the convergence tests never inspect.
type gitContextRunner struct {
	passes []gitContextPass
	calls  int
}

func (r *gitContextRunner) run(_ context.Context, c exec.Cmd) (string, int, error) {
	r.calls++
	if r.calls > len(r.passes) {
		return "", 0, fmt.Errorf("gitContextRunner: unexpected rsync invocation %d", r.calls)
	}
	p := r.passes[r.calls-1]
	if p.stderr != "" && c.Stderr != nil {
		if _, err := io.WriteString(c.Stderr, p.stderr); err != nil {
			return "", 0, err
		}
	}
	return "", p.code, nil
}

func gitContextSyncer(r *gitContextRunner) *Syncer {
	return &Syncer{
		Host:           "worker",
		RemoteWorktree: "/wt",
		Stderr:         io.Discard,
		Run:            r.run,
	}
}

// Regression (2026-08-26 fleet usage review, Finding 2): a ref deleted by an
// ordinary concurrent Git operation makes the refs pass exit 24, which used to
// fail the whole transfer and abort an unrelated remote gate.
func TestPushGitContextAbsorbsVanishedRefs(t *testing.T) {
	t.Parallel()

	const vanished = "file has vanished: \"/repo/.git/refs/heads/topic\"\n"
	// Five scripted results: the object pass's detection and transfer, then the
	// mutable-metadata pass churning, its single retry, and the state pass.
	r := &gitContextRunner{passes: []gitContextPass{{}, {}, {code: 24, stderr: vanished}, {}, {}}}
	if err := gitContextSyncer(r).PushGitContext(t.Context(), GitContext{CommonDir: "/repo/.git", GitDir: "/repo/.git"}, ""); err != nil {
		t.Fatalf("PushGitContext: %v", err)
	}
	if r.calls != 5 {
		t.Errorf("rsync invocations = %d, want 5 (object detection and transfer, metadata pass, its retry, state pass)", r.calls)
	}
}

// Churn that outlasts the retry is still not a failure: the vanished ref does
// not exist locally either, so the materialized context is not wrong about it.
func TestPushGitContextAbsorbsRepeatedVanishedRefs(t *testing.T) {
	t.Parallel()

	r := &gitContextRunner{passes: []gitContextPass{{}, {}, {code: 24}, {code: 24}, {}}}
	if err := gitContextSyncer(r).PushGitContext(t.Context(), GitContext{CommonDir: "/repo/.git", GitDir: "/repo/.git"}, ""); err != nil {
		t.Fatalf("PushGitContext: %v", err)
	}
	if r.calls != 5 {
		t.Errorf("rsync invocations = %d, want 5 (object detection and transfer, metadata pass, its retry, state pass)", r.calls)
	}
}

func TestPushGitContextReportsRealFailures(t *testing.T) {
	t.Parallel()

	r := &gitContextRunner{passes: []gitContextPass{{
		code:   23,
		stderr: "rsync: [sender] send_files failed to open \"/repo/.git/objects/ab/cd\": Permission denied (13)\n",
	}}}
	err := gitContextSyncer(r).PushGitContext(t.Context(), GitContext{CommonDir: "/repo/.git", GitDir: "/repo/.git"}, "")
	if err == nil {
		t.Fatal("PushGitContext accepted exit 23")
	}
	if code, ok := ExitCode(err); !ok || code != 23 {
		t.Errorf("ExitCode = (%d, %v), want (23, true): callers classify on the wrapped *RsyncError", code, ok)
	}
	if !strings.Contains(err.Error(), "Permission denied") {
		t.Errorf("error %q does not quote rsync's own diagnostic", err)
	}
	if r.calls != 1 {
		t.Errorf("rsync invocations = %d, want 1: a non-24 failure is not retried", r.calls)
	}
}

// The vanished-file line is what a genuine failure must surface, and it must
// precede the argv so a `tail -n` of rexec output does not lose it.
func TestPushGitContextErrorQuotesTheVanishedLineBeforeArgv(t *testing.T) {
	t.Parallel()

	const vanished = "file has vanished: \"/repo/.git/refs/heads/topic\""
	r := &gitContextRunner{passes: []gitContextPass{{code: 12, stderr: vanished + "\nrsync: connection unexpectedly closed\n"}}}
	err := gitContextSyncer(r).PushGitContext(t.Context(), GitContext{CommonDir: "/repo/.git", GitDir: "/repo/.git"}, "")
	if err == nil {
		t.Fatal("PushGitContext accepted exit 12")
	}
	msg := err.Error()
	if !strings.Contains(msg, vanished) {
		t.Fatalf("error %q does not quote the vanished-file line", msg)
	}
	if strings.Index(msg, vanished) > strings.Index(msg, " -- ") {
		t.Errorf("error %q places the diagnostic after the argv", msg)
	}
}

// PV-T2-001: one repository reached through a symlinked path and through its
// real path must discover one common directory, and therefore one Git-context
// reference. filepath.Clean alone leaves the symlinked spelling intact, which
// gives the same repository two references on the worker and shares nothing
// (FR-029, D-004).
func TestGitContextCanonicalizesSymlinkedRepositoryPaths(t *testing.T) {
	local, _ := gitFixture(t)

	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(local, link); err != nil {
		t.Fatalf("symlink %s -> %s: %v", link, local, err)
	}

	real, err := DiscoverGitContext(t.Context(), local)
	if err != nil {
		t.Fatalf("DiscoverGitContext(real): %v", err)
	}
	linked, err := DiscoverGitContext(t.Context(), link)
	if err != nil {
		t.Fatalf("DiscoverGitContext(symlinked): %v", err)
	}

	if real.CommonDir != linked.CommonDir {
		t.Errorf("CommonDir differs by spelling: real %q, symlinked %q", real.CommonDir, linked.CommonDir)
	}
	if real.GitDir != linked.GitDir {
		t.Errorf("GitDir differs by spelling: real %q, symlinked %q", real.GitDir, linked.GitDir)
	}
	if a, b := workspace.ReferenceID("client-a", real.CommonDir), workspace.ReferenceID("client-a", linked.CommonDir); a != b {
		t.Errorf("reference identity differs by spelling: %q vs %q", a, b)
	}
	if resolved, err := filepath.EvalSymlinks(real.CommonDir); err != nil || resolved != real.CommonDir {
		t.Errorf("CommonDir %q is not symlink-free (EvalSymlinks = %q, err %v)", real.CommonDir, resolved, err)
	}
}

// gitContextRecorder scripts rsync results while recording every argv and every
// removal, in invocation order, so a test can assert on the *sequence* of
// passes rather than only on their contents. Ordering is what several FR-029
// properties reduce to: the reference must be materialized before the workspace
// links against it, and each object pass must detect, then unlink, then
// transfer.
type gitContextRecorder struct {
	stdout map[int]string // 1-based invocation index -> itemized output
	codes  map[int]int    // 1-based invocation index -> exit status
	calls  [][]string
	events []string // "rsync <dest>" and "remove <root>: <paths>", in order
	removals
}

type removals struct {
	roots []string
	paths [][]string
	fail  error
}

func (r *gitContextRecorder) run(_ context.Context, c exec.Cmd) (string, int, error) {
	r.calls = append(r.calls, c.Argv)
	r.events = append(r.events, "rsync "+c.Argv[len(c.Argv)-1])
	n := len(r.calls)
	return r.stdout[n], r.codes[n], nil
}

func (r *gitContextRecorder) remove(_ context.Context, root string, rels []string) error {
	if r.fail != nil {
		return r.fail
	}
	r.roots = append(r.roots, root)
	r.paths = append(r.paths, rels)
	r.events = append(r.events, "remove "+root+": "+strings.Join(rels, ","))
	return nil
}

func (r *gitContextRecorder) syncer() *Syncer {
	return &Syncer{
		Host:           "worker",
		RemoteWorktree: "/wt",
		Stderr:         io.Discard,
		Run:            r.run,
		RemoveRemote:   r.remove,
		RsyncPath:      "rsync",
	}
}

func newGitContextRecorder() *gitContextRecorder {
	return &gitContextRecorder{stdout: map[int]string{}, codes: map[int]int{}}
}

const (
	testCommonDir = "/repo/.git"
	testReference = "/ws/git-context-8a1f05dddf7b/context"
)

func argvHas(argv []string, want string) bool { return slices.Contains(argv, want) }

// PV-T3-001, PV-T3-005, PV-T3-006, PV-T3-008: the pass structure, the link
// argument, the comparator split between the object passes and the released
// passes, and the guard against in-place write semantics.
func TestGitContextArgsLinkTheWorkspaceAgainstTheReference(t *testing.T) {
	t.Parallel()

	r := newGitContextRecorder()
	if err := r.syncer().PushGitContext(t.Context(),
		GitContext{CommonDir: testCommonDir, GitDir: testCommonDir}, testReference); err != nil {
		t.Fatalf("PushGitContext: %v", err)
	}

	// Reference detection and transfer, the workspace's `objects` pre-removal,
	// the workspace detection and transfer, then the two released passes.
	want := []string{
		"rsync worker:" + testReference + "/objects/",
		"rsync worker:" + testReference + "/objects/",
		"remove /wt/.git: objects",
		"rsync worker:/wt/.git/objects/",
		"rsync worker:/wt/.git/objects/",
		"rsync worker:/wt/.git/",
		"rsync worker:/wt/.git/",
	}
	if !slices.Equal(r.events, want) {
		t.Fatalf("pass sequence =\n%s\nwant\n%s", strings.Join(r.events, "\n"), strings.Join(want, "\n"))
	}

	linked := r.calls[3]
	if !argvHas(linked, "--link-dest="+testReference+"/objects") {
		t.Errorf("workspace object pass %v carries no --link-dest at the reference's objects directory", linked)
	}
	if argvHas(r.calls[2], "--link-dest="+testReference+"/objects") {
		t.Error("the detection pass carries --link-dest; it must compare against the destination, not the reference")
	}
	for _, i := range []int{0, 1} {
		if argvHas(r.calls[i], "--link-dest="+testReference+"/objects") {
			t.Errorf("reference pass %d links against itself: %v", i, r.calls[i])
		}
	}

	// The comparator split: content comparison and no `-t` on the object
	// passes, the released mode flags and no --checksum on the passes that
	// carry mutable metadata and per-checkout state.
	for _, i := range []int{0, 1, 2, 3} {
		if !argvHas(r.calls[i], "--checksum") {
			t.Errorf("object pass %d does not compare content: %v", i, r.calls[i])
		}
		if !argvHas(r.calls[i], gitContextObjectModeFlags) || argvHas(r.calls[i], modeFlags) {
			t.Errorf("object pass %d does not carry %q without -t: %v", i, gitContextObjectModeFlags, r.calls[i])
		}
	}
	for _, i := range []int{4, 5} {
		if argvHas(r.calls[i], "--checksum") {
			t.Errorf("released pass %d gained --checksum: %v", i, r.calls[i])
		}
		if !argvHas(r.calls[i], modeFlags) {
			t.Errorf("released pass %d lost the released mode flags: %v", i, r.calls[i])
		}
		for _, arg := range r.calls[i] {
			if strings.HasPrefix(arg, "--link-dest") {
				t.Errorf("released pass %d links a mutable file: %v", i, r.calls[i])
			}
		}
	}

	// D-007: the shared-object tolerance depends on rsync writing a temporary
	// file and renaming it, so a reader sees a whole file or none.
	for _, argv := range r.calls {
		for _, forbidden := range []string{"--inplace", "--append", "--append-verify"} {
			if argvHas(argv, forbidden) {
				t.Errorf("argv %v carries %s, which rewrites a shared inode in place", argv, forbidden)
			}
		}
	}
}

// PV-T3-008: nothing but the object store is ever addressed to the reference,
// and the released allow-list still governs what the workspace context holds.
func TestGitContextObjectsOnlyReachTheReference(t *testing.T) {
	t.Parallel()

	r := newGitContextRecorder()
	if err := r.syncer().PushGitContext(t.Context(),
		GitContext{CommonDir: testCommonDir, GitDir: "/repo/.git/worktrees/leg"}, testReference); err != nil {
		t.Fatalf("PushGitContext: %v", err)
	}
	for i, argv := range r.calls {
		source, dest := argv[len(argv)-2], argv[len(argv)-1]
		if !strings.Contains(dest, testReference) {
			continue
		}
		if source != testCommonDir+"/objects/" {
			t.Errorf("pass %d addresses the reference from %q, not the object store", i, source)
		}
		if dest != "worker:"+testReference+"/objects/" {
			t.Errorf("pass %d writes %q inside the reference, which holds objects and nothing else", i, dest)
		}
	}
	// The metadata pass keeps the allow-list and its deletion authority, with
	// the object store protected from it rather than excluded from protection.
	metadata := r.calls[4]
	for _, want := range []string{"--delete", "--delete-excluded", "--filter=P /objects/***",
		"--include=/refs/***", "--include=/packed-refs", "--include=/shallow", "--exclude=*"} {
		if !argvHas(metadata, want) {
			t.Errorf("metadata pass %v is missing %q", metadata, want)
		}
	}
	if argvHas(metadata, "--include=/objects/***") {
		t.Error("the metadata pass still carries the object store; objects must move only in the object pass")
	}
}

// PV-T3-003, PV-T3-004: a reference failure is silent and withdraws exactly two
// things — the link argument and the D-005 pre-removal — leaving the object
// pass's content-and-mode detection and repair in force.
func TestGitContextDegradesSilentlyWithoutTheReference(t *testing.T) {
	t.Parallel()

	linkedRun := newGitContextRecorder()
	if err := linkedRun.syncer().PushGitContext(t.Context(),
		GitContext{CommonDir: testCommonDir, GitDir: testCommonDir}, testReference); err != nil {
		t.Fatalf("linked PushGitContext: %v", err)
	}

	for name, degraded := range map[string]*gitContextRecorder{
		"no reference supplied": newGitContextRecorder(),
		"reference pass failed": func() *gitContextRecorder {
			r := newGitContextRecorder()
			r.codes[2] = 23
			return r
		}(),
		"pre-removal failed": func() *gitContextRecorder {
			r := newGitContextRecorder()
			r.fail = errors.New("worker refused the removal")
			return r
		}(),
	} {
		t.Run(name, func(t *testing.T) {
			reference := testReference
			if name == "no reference supplied" {
				reference = ""
			}
			if err := degraded.syncer().PushGitContext(t.Context(),
				GitContext{CommonDir: testCommonDir, GitDir: testCommonDir}, reference); err != nil {
				t.Fatalf("PushGitContext returned %v; a reference failure must never reach the caller", err)
			}
			// Only the workspace's own passes are compared: the reference's
			// passes are what may legitimately be missing or failed.
			workspacePasses := degraded.calls[len(degraded.calls)-4:]
			linked := linkedRun.calls[2:]
			for i := range workspacePasses {
				got, want := workspacePasses[i], linked[i]
				want = slices.DeleteFunc(slices.Clone(want), func(arg string) bool {
					return strings.HasPrefix(arg, "--link-dest=")
				})
				if !slices.Equal(got, want) {
					t.Errorf("degraded workspace pass %d =\n%v\nwant (linked argv minus --link-dest)\n%v", i, got, want)
				}
			}
			for _, event := range degraded.events {
				if event == "remove /wt/.git: objects" {
					t.Error("the D-005 pre-removal ran without a usable reference; that forces a full re-transfer")
				}
			}
		})
	}
}

// PV-T3-007: the repair is detect, then unlink exactly the entries whose
// content or mode differs, then transfer — in the reference and in the
// workspace alike, and never by adjusting an existing entry in place.
func TestGitContextRepairUnlinksMismatchingEntries(t *testing.T) {
	t.Parallel()

	// One content difference (`c`), one permission difference (`p`), one entry
	// that only differs in modification time, and one that does not exist at
	// the destination yet. Only the first two may be unlinked: a mtime-only
	// difference is deliberately not a repair trigger, and a missing entry has
	// nothing to unlink.
	const itemized = `>f.st...... pack/damaged.pack
>f...p..... pack/unreadable.pack
>f..t...... pack/touched.pack
>f+++++++++ pack/new.pack
*deleting   pack/gone.pack
`
	r := newGitContextRecorder()
	r.stdout[1] = itemized
	r.stdout[3] = itemized
	if err := r.syncer().PushGitContext(t.Context(),
		GitContext{CommonDir: testCommonDir, GitDir: testCommonDir}, testReference); err != nil {
		t.Fatalf("PushGitContext: %v", err)
	}

	want := []string{
		"rsync worker:" + testReference + "/objects/",
		"remove " + testReference + "/objects: pack/damaged.pack,pack/unreadable.pack",
		"rsync worker:" + testReference + "/objects/",
		"remove /wt/.git: objects",
		"rsync worker:/wt/.git/objects/",
		"remove /wt/.git/objects: pack/damaged.pack,pack/unreadable.pack",
		"rsync worker:/wt/.git/objects/",
		"rsync worker:/wt/.git/",
		"rsync worker:/wt/.git/",
	}
	if !slices.Equal(r.events, want) {
		t.Fatalf("repair sequence =\n%s\nwant\n%s", strings.Join(r.events, "\n"), strings.Join(want, "\n"))
	}
}

// PV-T3-007: the unlink may name only paths inside the object pass's own
// destination, whatever an itemized line claims.
func TestGitContextRepairRefusesAPathOutsideTheObjectStore(t *testing.T) {
	t.Parallel()

	r := newGitContextRecorder()
	r.stdout[1] = ">f.st...... ../../../etc/shadow\n"
	err := r.syncer().PushGitContext(t.Context(),
		GitContext{CommonDir: testCommonDir, GitDir: testCommonDir}, "")
	if err == nil {
		t.Fatal("PushGitContext accepted a repair path outside the object store")
	}
	if len(r.roots) != 0 {
		t.Errorf("removal was issued for %v; containment must be proven before the round trip", r.paths)
	}
}

func TestGitContextRepairPathsSelectsContentAndModeDifferences(t *testing.T) {
	t.Parallel()

	got := gitContextRepairPaths(`>f.st...... a/content
>f...p..... b/mode
>fcstp..... c/both
>f..t...... d/time-only
>f.....og.. e/ownership-only
>f+++++++++ f/new
cd+++++++++ g/dir
*deleting   h/gone
`)
	want := []string{"a/content", "b/mode", "c/both"}
	if !slices.Equal(got, want) {
		t.Fatalf("gitContextRepairPaths = %v, want %v", got, want)
	}
}

// The linked pass against the real rsync: an object materialized into the
// reference must arrive in the workspace as a hardlink to it, and the context
// must still be complete. The unit tests above pin the argv; only the system
// rsync can prove that the argv actually shares an inode.
func TestIntegrationGitContextSharesObjectsWithTheReference(t *testing.T) {
	local, _ := gitFixture(t)
	base := t.TempDir()
	remote := filepath.Join(base, "worktree")
	reference := filepath.Join(base, "git-context-ref", "context")
	for _, dir := range []string{remote, reference} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatalf("create %s: %v", dir, err)
		}
	}

	gc, err := DiscoverGitContext(t.Context(), local)
	if err != nil {
		t.Fatalf("DiscoverGitContext: %v", err)
	}
	s := &Syncer{LocalRoot: local, RemoteWorktree: remote, Stderr: os.Stderr}
	if err := s.PushGitContext(t.Context(), gc, reference); err != nil {
		t.Fatalf("PushGitContext: %v", err)
	}

	var shared, checked int
	objects := filepath.Join(s.GitContextDest(), "objects")
	if err := filepath.WalkDir(objects, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		checked++
		rel, err := filepath.Rel(objects, p)
		if err != nil {
			return err
		}
		if sameFile(t, p, filepath.Join(reference, "objects", rel)) {
			shared++
		}
		return nil
	}); err != nil {
		t.Fatalf("walk %s: %v", objects, err)
	}
	if checked == 0 {
		t.Fatal("no object files were materialized")
	}
	if shared != checked {
		t.Errorf("%d of %d object files share an inode with the reference", shared, checked)
	}

	// Refs are mutable and must stay private: a shared ref would export one
	// workspace's `git update-ref` to every sibling of the repository.
	head := filepath.Join(s.GitContextDest(), "refs", "heads", "main")
	if sameFile(t, head, filepath.Join(reference, "refs", "heads", "main")) {
		t.Error("refs/heads/main is shared with the reference")
	}
	mustNotExist(t, filepath.Join(reference, "refs"))
	mustNotExist(t, filepath.Join(reference, "HEAD"))
	mustExist(t, filepath.Join(s.GitContextDest(), "HEAD"))
	mustExist(t, filepath.Join(s.GitContextDest(), "refs", "heads", "main"))
}

// sameFile reports whether both paths name one inode; a missing path is
// reported as unshared rather than as a failure, since several callers assert
// exactly that.
func sameFile(t *testing.T, a, b string) bool {
	t.Helper()
	ai, err := os.Stat(a)
	if err != nil {
		return false
	}
	bi, err := os.Stat(b)
	if err != nil {
		return false
	}
	return os.SameFile(ai, bi)
}

// Real rsync itemization for a mode-only difference is an *attribute-only*
// record: update type `.`, no data sent, `p` among the flags. The released
// parser accepted only the transferring update types, so every readable mode
// drift was dropped from the repair list and left to the applying pass's `-p`
// to fix with a chmod on a possibly shared inode (2026-08-31 Codex review,
// finding 3).
//
// The lines below are the shapes rsync actually emits, including the ones that
// must still be rejected: an attribute-only record that differs in modification
// time, ownership or extended attributes is not a repair trigger, because those
// are not comparison inputs and rebinding the entry for them would churn every
// shared object on every materialization (PV-T4-009).
func TestGitContextRepairPathsAcceptsAttributeOnlyModeRecords(t *testing.T) {
	t.Parallel()

	got := gitContextRepairPaths(`.f...p..... a/mode-only
.f..t...... b/time-only
.f.....og.. c/ownership-only
.f........x d/xattr-only
.f..tp..... e/mode-and-time
.d...p..... f/directory
>f...p..... g/transferred-mode
`)
	want := []string{"a/mode-only", "e/mode-and-time", "g/transferred-mode"}
	if !slices.Equal(got, want) {
		t.Fatalf("gitContextRepairPaths = %v, want %v", got, want)
	}
}

// PV-T3-007 (2026-08-31 Codex review, finding 3): the applying object pass
// cannot write to a destination entry that already exists, so a mode change
// landing after the detection dry run — and therefore absent from the repair
// list — still reaches no inode.
//
// `--ignore-existing` is the structural guarantee; the unlink is only the
// repair mechanism. The detection pass must never carry it, because that pass
// exists precisely to report on entries that do exist.
func TestGitContextApplyingObjectPassSkipsExistingEntries(t *testing.T) {
	t.Parallel()

	r := newGitContextRecorder()
	if err := r.syncer().PushGitContext(t.Context(),
		GitContext{CommonDir: testCommonDir, GitDir: testCommonDir}, testReference); err != nil {
		t.Fatalf("PushGitContext: %v", err)
	}
	// Calls 0 and 2 are the reference and workspace detections; 1 and 3 are the
	// two applying object passes; 4 and 5 are the released metadata and state
	// passes, which own mutable per-workspace files and must keep converging.
	for _, i := range []int{1, 3} {
		if !argvHas(r.calls[i], "--ignore-existing") {
			t.Errorf("applying object pass %d may still write an existing entry: %v", i, r.calls[i])
		}
	}
	for _, i := range []int{0, 2, 4, 5} {
		if argvHas(r.calls[i], "--ignore-existing") {
			t.Errorf("pass %d carries --ignore-existing: %v", i, r.calls[i])
		}
	}
}

// PV-T3-009 (2026-08-31 Codex review, finding 4): exhausted exit-24 churn is
// accepted only for the passes that carry mutable names, and fails the object
// passes.
//
// The released code accepted a second exit 24 for every pass. For the object
// store that is unsound: a concurrent `git gc` can prune a reachable loose
// object after the retry's file list is built while its replacement pack is
// absent from that list, and the consistency proof downstream compares HEAD
// text without reading the commit object, so the incomplete store would be
// declared ready.
//
// The three subtests are the three policies, and each pins the invocation count
// so a case cannot pass by retrying a different number of times.
func TestGitContextExitTwentyFourPolicyIsPerPassType(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		passes  []gitContextPass
		calls   int
		wantErr bool
	}{
		// Object detection, then transfer, then the metadata pass, its retry,
		// and the state pass: churn that outlasts the retry on a mutable pass
		// is still not a failure.
		"metadata pass tolerates exhausted churn": {
			passes: []gitContextPass{{}, {}, {code: 24}, {code: 24}, {}},
			calls:  5,
		},
		"state pass tolerates exhausted churn": {
			passes: []gitContextPass{{}, {}, {}, {code: 24}, {code: 24}},
			calls:  5,
		},
		"object detection fails on exhausted churn": {
			passes:  []gitContextPass{{code: 24}, {code: 24}},
			calls:   2,
			wantErr: true,
		},
		"object transfer fails on exhausted churn": {
			passes:  []gitContextPass{{}, {code: 24}, {code: 24}},
			calls:   3,
			wantErr: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r := &gitContextRunner{passes: tc.passes}
			err := gitContextSyncer(r).PushGitContext(t.Context(),
				GitContext{CommonDir: testCommonDir, GitDir: testCommonDir}, "")
			switch {
			case tc.wantErr && err == nil:
				t.Fatal("PushGitContext accepted an object pass whose churn outlasted its retry")
			case tc.wantErr:
				if code, ok := ExitCode(err); !ok || code != 24 {
					t.Errorf("ExitCode = (%d, %v), want (24, true): callers classify on the wrapped *RsyncError", code, ok)
				}
			case err != nil:
				t.Fatalf("PushGitContext: %v", err)
			}
			if r.calls != tc.calls {
				t.Errorf("rsync invocations = %d, want %d", r.calls, tc.calls)
			}
		})
	}
}

// PV-T3-003 with finding 4's policy: an object pass churning past its retry is
// fatal for the workspace and merely a degradation for the reference, because a
// reference failure may never cost the caller an exit status, a warning or a
// byte of standard error (FR-029, D-006).
func TestGitContextReferenceObjectChurnDegradesInsteadOfFailing(t *testing.T) {
	t.Parallel()

	r := newGitContextRecorder()
	// The reference's detection pass and its single retry both churn.
	r.codes[1], r.codes[2] = 24, 24
	if err := r.syncer().PushGitContext(t.Context(),
		GitContext{CommonDir: testCommonDir, GitDir: testCommonDir}, testReference); err != nil {
		t.Fatalf("PushGitContext returned %v; a reference failure must never reach the caller", err)
	}
	for _, argv := range r.calls {
		if argvHas(argv, "--link-dest="+testReference+"/objects") {
			t.Errorf("a pass still links against the failed reference: %v", argv)
		}
	}
	for _, event := range r.events {
		if event == "remove /wt/.git: objects" {
			t.Error("the D-005 pre-removal ran after the reference pass failed")
		}
	}
}

// PV-T3-010 (2026-08-31 Codex review, finding 5): a Git-context destination
// reached through a symlink is refused, and the directory it points at is not
// touched.
//
// The disposable context is the one place a worker-side command is expected to
// have written, so `.git` and `.git/objects` are exactly the paths an attacker
// can replace with a link. Both levels are staged, because proving only the top
// one leaves the object store — the destination of the pass that carries
// `--delete` — reachable.
//
// The external directory carries a sentinel file rather than being empty: the
// failure this excludes is a recursive removal, and an empty directory could
// survive one.
func TestGitContextRefusesASymlinkedDestination(t *testing.T) {
	local, _ := gitFixture(t)
	gc, err := DiscoverGitContext(t.Context(), local)
	if err != nil {
		t.Fatalf("DiscoverGitContext: %v", err)
	}

	for name, plant := range map[string]func(t *testing.T, remote, external string){
		"the context directory itself": func(t *testing.T, remote, external string) {
			t.Helper()
			if err := os.Symlink(external, filepath.Join(remote, GitContextDirName)); err != nil {
				t.Fatalf("plant the symlink: %v", err)
			}
		},
		"the object store": func(t *testing.T, remote, external string) {
			t.Helper()
			context := filepath.Join(remote, GitContextDirName)
			if err := os.MkdirAll(context, 0o750); err != nil {
				t.Fatalf("create %s: %v", context, err)
			}
			if err := os.Symlink(external, filepath.Join(context, GitContextObjectsDirName)); err != nil {
				t.Fatalf("plant the symlink: %v", err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			base := t.TempDir()
			remote := filepath.Join(base, "worktree")
			external := filepath.Join(base, "outside")
			for _, dir := range []string{remote, filepath.Join(external, GitContextObjectsDirName)} {
				if err := os.MkdirAll(dir, 0o750); err != nil {
					t.Fatalf("create %s: %v", dir, err)
				}
			}
			sentinel := filepath.Join(external, GitContextObjectsDirName, "must-survive")
			writeFile(t, sentinel, "sentinel")
			plant(t, remote, external)

			s := &Syncer{LocalRoot: local, RemoteWorktree: remote, Stderr: io.Discard}
			if err := s.PushGitContext(t.Context(), gc, ""); err == nil {
				t.Error("PushGitContext materialized a context through a symlinked destination")
			}
			got, err := os.ReadFile(sentinel) // #nosec G304 -- inside the test sandbox.
			if err != nil || string(got) != "sentinel" {
				t.Fatalf("the external target was reached: content %q, err %v", got, err)
			}
		})
	}
}

// PV-T3-012 (2026-08-31 Codex re-review, finding 1): the containment proof is
// re-run adjacent to every pass, so a destination swapped for a symlink AFTER
// the pre-transfer proof is refused instead of transferred through.
//
// The swap is staged from the Run hook, which is the one point inside
// materialization a test can reach between two passes: the released fixtures
// could only plant a symlink before PushGitContext started, which the
// pre-transfer check already caught and which therefore proved nothing about
// the check/use interval. Staging the swap in the true window -- between this
// process's check and rsync's own traversal -- is not possible from the test
// process at all, and that syscall-scale residual is disclosed at
// [Syncer.verifyPassDest].
func TestGitContextRefusesADestinationSwappedBetweenPasses(t *testing.T) {
	local, _ := gitFixture(t)
	gc, err := DiscoverGitContext(t.Context(), local)
	if err != nil {
		t.Fatalf("DiscoverGitContext: %v", err)
	}
	base := t.TempDir()
	worktree := filepath.Join(base, "worktree")
	external := filepath.Join(base, "outside")
	if err := os.MkdirAll(external, 0o750); err != nil {
		t.Fatalf("create %s: %v", external, err)
	}
	sentinel := filepath.Join(external, "must-survive")
	writeFile(t, sentinel, "sentinel")
	if err := os.MkdirAll(worktree, 0o750); err != nil {
		t.Fatalf("create %s: %v", worktree, err)
	}
	dest := filepath.Join(worktree, GitContextDirName)

	calls := 0
	s := &Syncer{
		LocalRoot:      local,
		RemoteWorktree: worktree,
		Stderr:         io.Discard,
		Run: func(_ context.Context, _ exec.Cmd) (string, int, error) {
			calls++
			if calls == 1 {
				// The first pass has run against the proven directory; the
				// attacker's command lands now, exactly as a concurrent shared
				// holder's would.
				if err := os.RemoveAll(dest); err != nil {
					t.Fatalf("clear the proven destination: %v", err)
				}
				if err := os.Symlink(external, dest); err != nil {
					t.Fatalf("plant the symlink: %v", err)
				}
			}
			return "", 0, nil
		},
	}
	if err := s.PushGitContext(t.Context(), gc, ""); err == nil {
		t.Error("PushGitContext kept transferring into a destination swapped for a symlink mid-materialization")
	}
	if got, err := os.ReadFile(sentinel); err != nil || string(got) != "sentinel" { // #nosec G304 -- inside the test sandbox.
		t.Fatalf("the external target was reached: content %q, err %v", got, err)
	}
}

// 2026-08-31 Codex verification, F5: the host-less per-pass proof accepts and
// refuses exactly what the hosted script (verifyContainedPathScript in
// internal/remote/ops.go) accepts and refuses, so the mode a caller happens to
// run in never decides whether an escape is caught.
//
// The two cases the released walk missed are the last two here. It only ever
// lstat'd root-plus-a-component, so a RemoteWorktree replaced by a symlink was
// followed by every test it ran; and it accepted any existing component that was
// not a symlink, so a plain file at the terminal destination was handed to rsync
// as a directory.
func TestVerifyPassDestMatchesTheHostedContainmentRules(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	external := filepath.Join(base, "outside")
	if err := os.MkdirAll(filepath.Join(external, "objects"), 0o750); err != nil {
		t.Fatalf("create %s: %v", external, err)
	}

	newRoot := func(t *testing.T) string {
		t.Helper()
		root := filepath.Join(t.TempDir(), "worktree")
		if err := os.MkdirAll(filepath.Join(root, GitContextDirName), 0o750); err != nil {
			t.Fatalf("create %s: %v", root, err)
		}
		return root
	}

	cases := map[string]struct {
		stage    func(t *testing.T, root string) string
		accepted bool
	}{
		"an absent destination is accepted, because the D-005 pre-removal makes absence ordinary": {
			stage: func(_ *testing.T, root string) string {
				return filepath.Join(root, GitContextDirName, GitContextObjectsDirName)
			},
			accepted: true,
		},
		"an honest directory is accepted": {
			stage: func(t *testing.T, root string) string {
				t.Helper()
				dest := filepath.Join(root, GitContextDirName, GitContextObjectsDirName)
				if err := os.MkdirAll(dest, 0o750); err != nil {
					t.Fatalf("create %s: %v", dest, err)
				}
				return dest
			},
			accepted: true,
		},
		"a symlinked component is refused": {
			stage: func(t *testing.T, root string) string {
				t.Helper()
				dest := filepath.Join(root, GitContextDirName)
				if err := os.RemoveAll(dest); err != nil {
					t.Fatalf("clear %s: %v", dest, err)
				}
				if err := os.Symlink(external, dest); err != nil {
					t.Fatalf("plant the symlink: %v", err)
				}
				return filepath.Join(dest, GitContextObjectsDirName)
			},
		},
		"a symlinked containment root is refused": {
			stage: func(t *testing.T, root string) string {
				t.Helper()
				if err := os.RemoveAll(root); err != nil {
					t.Fatalf("clear %s: %v", root, err)
				}
				if err := os.Symlink(external, root); err != nil {
					t.Fatalf("plant the symlink: %v", err)
				}
				return filepath.Join(root, GitContextDirName)
			},
		},
		"a missing containment root is refused": {
			stage: func(t *testing.T, root string) string {
				t.Helper()
				if err := os.RemoveAll(root); err != nil {
					t.Fatalf("clear %s: %v", root, err)
				}
				return filepath.Join(root, GitContextDirName)
			},
		},
		"a non-directory terminal destination is refused": {
			stage: func(t *testing.T, root string) string {
				t.Helper()
				dest := filepath.Join(root, GitContextDirName)
				if err := os.RemoveAll(dest); err != nil {
					t.Fatalf("clear %s: %v", dest, err)
				}
				writeFile(t, dest, "not a directory")
				return dest
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := newRoot(t)
			dest := tc.stage(t, root)
			err := (&Syncer{RemoteWorktree: root}).verifyPassDest(t.Context(), root, dest)
			if tc.accepted && err != nil {
				t.Fatalf("verifyPassDest(%q) = %v, want acceptance", dest, err)
			}
			if !tc.accepted && err == nil {
				t.Fatalf("verifyPassDest(%q) accepted a destination the hosted proof refuses", dest)
			}
		})
	}
}

// 2026-08-31 Codex verification, F5: the containment ROOT is re-proved per pass
// too, so a RemoteWorktree replaced by a symlink mid-materialization stops the
// transfer instead of being followed by every component test below it.
//
// This is the root's half of TestGitContextRefusesADestinationSwappedBetweenPasses
// and is staged the same way, from the Run hook, which is the one point inside
// materialization a test can reach between two passes.
func TestGitContextRefusesAContainmentRootSwappedBetweenPasses(t *testing.T) {
	local, _ := gitFixture(t)
	gc, err := DiscoverGitContext(t.Context(), local)
	if err != nil {
		t.Fatalf("DiscoverGitContext: %v", err)
	}
	base := t.TempDir()
	worktree := filepath.Join(base, "worktree")
	external := filepath.Join(base, "outside")
	if err := os.MkdirAll(external, 0o750); err != nil {
		t.Fatalf("create %s: %v", external, err)
	}
	sentinel := filepath.Join(external, "must-survive")
	writeFile(t, sentinel, "sentinel")
	if err := os.MkdirAll(worktree, 0o750); err != nil {
		t.Fatalf("create %s: %v", worktree, err)
	}

	calls := 0
	s := &Syncer{
		LocalRoot:      local,
		RemoteWorktree: worktree,
		Stderr:         io.Discard,
		Run: func(_ context.Context, _ exec.Cmd) (string, int, error) {
			calls++
			if calls == 1 {
				if err := os.RemoveAll(worktree); err != nil {
					t.Fatalf("clear the proven root: %v", err)
				}
				if err := os.Symlink(external, worktree); err != nil {
					t.Fatalf("plant the symlink: %v", err)
				}
			}
			return "", 0, nil
		},
	}
	if err := s.PushGitContext(t.Context(), gc, ""); err == nil {
		t.Error("PushGitContext kept transferring into a mirror root swapped for a symlink mid-materialization")
	}
	if entries, err := os.ReadDir(external); err != nil || len(entries) != 1 {
		t.Fatalf("the external target was written into: entries %v, err %v", entries, err)
	}
	if got, err := os.ReadFile(sentinel); err != nil || string(got) != "sentinel" { // #nosec G304 -- inside the test sandbox.
		t.Fatalf("the external target was reached: content %q, err %v", got, err)
	}
}

// PV-T3-013 (2026-08-31 Codex re-review, finding 1, hosted half): a hosted
// materialization consults [Syncer.VerifyRemotePath] adjacent to every pass, so
// a destination swapped after the caller's pre-transfer proof is refused
// instead of transferred into.
//
// The swap is staged from the Run hook for the reason given at
// [TestGitContextRefusesADestinationSwappedBetweenPasses]: that is the one
// point inside materialization a test can reach between two passes. Here the
// "filesystem" is the hook's own answer, because a hosted Syncer never touches
// a real path -- what is under test is that the hook is asked again, and that
// its refusal stops the pass rather than being logged and stepped over.
func TestHostedGitContextRefusesADestinationSwappedBetweenPasses(t *testing.T) {
	t.Parallel()

	r := newGitContextRecorder()
	s := r.syncer()
	swapped := false
	var verified []string
	s.VerifyRemotePath = func(_ context.Context, root, target string) error {
		verified = append(verified, target)
		if swapped && strings.HasPrefix(target, "/wt/") {
			return errors.New("rexec: refusing symlinked path /wt/.git")
		}
		return nil
	}
	released := s.Run
	s.Run = func(ctx context.Context, c exec.Cmd) (string, int, error) {
		swapped = true
		return released(ctx, c)
	}

	err := s.PushGitContext(t.Context(), GitContext{CommonDir: testCommonDir, GitDir: testCommonDir}, "")
	if err == nil {
		t.Fatal("PushGitContext kept transferring into a destination the worker reported as swapped")
	}
	if !strings.Contains(err.Error(), "/wt/.git") {
		t.Errorf("error %v does not name the refused destination", err)
	}
	// The first pass ran against the proven destination and the second was
	// never spawned: without a per-pass proof all five passes would have run.
	if len(r.calls) != 1 {
		t.Errorf("rsync invocations = %d, want 1 (the detection pass, then the refusal)", len(r.calls))
	}
	if len(verified) < 2 {
		t.Errorf("verification calls = %v, want the destination re-proved after the first pass", verified)
	}
}

// FR-029/D-006 under the hosted proof: a refusal on the REFERENCE costs sharing
// and nothing else, while the same refusal on the workspace fails the
// invocation (asserted above). Sharing is an optimization, so a reference whose
// containment cannot be re-proved must degrade to a private object store
// silently -- not abort a synchronization that is otherwise correct.
func TestHostedGitContextDegradesWhenTheReferenceCannotBeReproved(t *testing.T) {
	t.Parallel()

	r := newGitContextRecorder()
	s := r.syncer()
	s.VerifyRemotePath = func(_ context.Context, root, _ string) error {
		if root == testReference {
			return errors.New("rexec: refusing symlinked path " + testReference)
		}
		return nil
	}
	if err := s.PushGitContext(t.Context(),
		GitContext{CommonDir: testCommonDir, GitDir: testCommonDir}, testReference); err != nil {
		t.Fatalf("PushGitContext: %v", err)
	}
	for _, argv := range r.calls {
		if argvHas(argv, "--link-dest="+testReference+"/objects") {
			t.Errorf("pass %v linked against a reference whose containment was refused", argv)
		}
	}
	want := []string{
		"rsync worker:/wt/.git/objects/",
		"rsync worker:/wt/.git/objects/",
		"rsync worker:/wt/.git/",
		"rsync worker:/wt/.git/",
	}
	if !slices.Equal(r.events, want) {
		t.Fatalf("pass sequence =\n%s\nwant\n%s", strings.Join(r.events, "\n"), strings.Join(want, "\n"))
	}
}

// 2026-08-31 Codex verification, third pass: the two local removal call sites
// ran after a whole rsync round trip with no adjacent containment proof, and
// the local removal opens its destination with os.OpenRoot, which follows a
// symlink in the ROOT NAME itself (Go 1.26, os/root.go). So a concurrent holder
// that swapped the mirror root -- or `.git`, or `objects` -- any time after the
// last pre-pass proof had the object-store repair, and the D-005 pre-removal,
// delete beneath its target. os.Root confines the paths BELOW the root it was
// handed; it says nothing about how that root was reached.
//
// The interval is what this pins, not the syscall-scale lstat-to-unlink
// residual disclosed at [Syncer.verifyPassDest]: an unbounded window spanning
// an rsync execution is attacker-schedulable, and the fix is to re-prove the
// chain immediately before the removal rather than only before the pass.
//
// The swap is staged from the Run hook of the detect pass, which also returns
// the itemized line naming the stale entry -- that is what routes control into
// the repair removal at all. The sentinel lives where the stale path resolves
// to AFTER the swap, so an unproved removal deletes it and a proved one cannot.
func TestGitContextRemovalRefusesAContainmentRootSwappedAfterDetection(t *testing.T) {
	local, _ := gitFixture(t)
	gc, err := DiscoverGitContext(t.Context(), local)
	if err != nil {
		t.Fatalf("DiscoverGitContext: %v", err)
	}
	base := t.TempDir()
	worktree := filepath.Join(base, "worktree")
	external := filepath.Join(base, "outside")
	// The swap target is shaped like an already-materialized context, so the
	// stale path the detect pass itemizes names a real file under it.
	externalPack := filepath.Join(external, GitContextDirName, GitContextObjectsDirName, "pack")
	if err := os.MkdirAll(externalPack, 0o750); err != nil {
		t.Fatalf("create %s: %v", externalPack, err)
	}
	sentinel := filepath.Join(externalPack, "damaged.pack")
	writeFile(t, sentinel, "sentinel")
	if err := os.MkdirAll(filepath.Join(worktree, GitContextDirName, GitContextObjectsDirName), 0o750); err != nil {
		t.Fatalf("create the mirror context: %v", err)
	}

	calls := 0
	s := &Syncer{
		LocalRoot:      local,
		RemoteWorktree: worktree,
		Stderr:         io.Discard,
		Run: func(_ context.Context, _ exec.Cmd) (string, int, error) {
			calls++
			if calls == 1 {
				if err := os.RemoveAll(worktree); err != nil {
					t.Fatalf("clear the proven root: %v", err)
				}
				if err := os.Symlink(external, worktree); err != nil {
					t.Fatalf("plant the symlink: %v", err)
				}
				return ">f.st...... pack/damaged.pack\n", 0, nil
			}
			return "", 0, nil
		},
	}
	if err := s.PushGitContext(t.Context(), gc, ""); err == nil {
		t.Error("PushGitContext kept materializing into a mirror root swapped for a symlink after detection")
	}
	if got, err := os.ReadFile(sentinel); err != nil || string(got) != "sentinel" { // #nosec G304 -- inside the test sandbox.
		t.Fatalf("the object-store repair deleted through the swapped root: content %q, err %v", got, err)
	}
}

// 2026-08-31 Codex verification, third pass (advisory): the root proof inside
// ensureLocalGitContextDest had no case of its own. Every other local
// containment case enters through verifyPassDest, so deleting that call would
// have left the suite green while a mirror root that was ALREADY a symlink when
// materialization started had the context directory and its object store
// created under the link's target -- before any pass, and therefore before any
// per-pass proof could speak.
func TestGitContextRefusesAMirrorRootThatIsAlreadyASymlink(t *testing.T) {
	local, _ := gitFixture(t)
	gc, err := DiscoverGitContext(t.Context(), local)
	if err != nil {
		t.Fatalf("DiscoverGitContext: %v", err)
	}
	base := t.TempDir()
	worktree := filepath.Join(base, "worktree")
	external := filepath.Join(base, "outside")
	if err := os.MkdirAll(external, 0o750); err != nil {
		t.Fatalf("create %s: %v", external, err)
	}
	if err := os.Symlink(external, worktree); err != nil {
		t.Fatalf("plant the symlink: %v", err)
	}

	s := &Syncer{
		LocalRoot:      local,
		RemoteWorktree: worktree,
		Stderr:         io.Discard,
		Run: func(_ context.Context, _ exec.Cmd) (string, int, error) {
			t.Error("a transfer pass ran against a mirror root that was a symlink from the start")
			return "", 0, nil
		},
	}
	if err := s.PushGitContext(t.Context(), gc, ""); err == nil {
		t.Fatal("PushGitContext materialized a Git context under a symlinked mirror root")
	}
	entries, err := os.ReadDir(external)
	if err != nil {
		t.Fatalf("read %s: %v", external, err)
	}
	if len(entries) != 0 {
		t.Fatalf("ensureLocalGitContextDest created %v beneath the symlink's target", entries)
	}
}
