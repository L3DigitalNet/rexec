package main

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/L3DigitalNet/rexec/internal/remote"
	"github.com/L3DigitalNet/rexec/internal/worker"
)

// Bug 024: every worker removal path deleted with a bare `rm -rf`, and `rm -rf`
// run by the owner cannot unlink an entry inside a directory that lacks the
// owner write bit. Ordinary test runs leave exactly such trees behind -- Go's
// module cache publishes every directory 0555, and a bats fixture left
// `dr-xr-xr-x .../home/.retired` -- so on the worker the removals failed
// for good: a scratch namespace lost its `.owner` marker to a partial delete
// and the collision fence then refused it on every later run, and a
// `.reclaim-*` grave sat on a read-only module cache for three weeks.
//
// The fixtures below are shaped after those two trees rather than after an
// arbitrary permission pattern, and they also carry a symlink to an external
// read-only directory: the repair must restore the write bit inside the tree
// it is deleting and nowhere else, so the external directory's mode is
// asserted unchanged after every removal.

// requireReadOnlyTreeTooling skips where the fixture cannot mean anything: a
// privileged deleter ignores the owner write bit, so the pre-fix failure could
// not even be reproduced as root.
func requireReadOnlyTreeTooling(t *testing.T) {
	t.Helper()
	requireCustodyTooling(t)
	requireUnprivileged(t)
	if _, err := exec.LookPath("chmod"); err != nil {
		t.Skipf("chmod not on PATH: %v", err)
	}
}

// stageReadOnlyTree builds the two live shapes under dir and returns the
// external directory the planted symlink points at. The directories are made
// read-only deepest first, because a parent that is already 0555 refuses the
// chmod of nothing but would refuse creating the children.
func stageReadOnlyTree(t *testing.T, dir string) string {
	t.Helper()
	module := filepath.Join(dir, "go", "pkg", "mod", "example.com", "m@v1.0.0", "internal")
	retired := filepath.Join(dir, "home", ".retired", "profile")
	for _, d := range []string{module, retired} {
		if err := os.MkdirAll(d, 0o750); err != nil {
			t.Fatalf("stage %s: %v", d, err)
		}
		if err := os.WriteFile(filepath.Join(d, "file"), []byte("x"), 0o600); err != nil {
			t.Fatalf("stage a file in %s: %v", d, err)
		}
	}
	external := filepath.Join(t.TempDir(), "external")
	if err := os.MkdirAll(filepath.Join(external, "keep"), 0o750); err != nil {
		t.Fatalf("stage the external directory: %v", err)
	}
	if err := os.Symlink(external, filepath.Join(dir, "go", "pkg", "mod", "link-out")); err != nil {
		t.Fatalf("plant the outbound symlink: %v", err)
	}
	restoreWritableOnCleanup(t, dir)
	restoreWritableOnCleanup(t, external)
	for _, d := range []string{
		module, filepath.Dir(module), filepath.Dir(filepath.Dir(module)),
		filepath.Join(dir, "go", "pkg", "mod"),
		retired, filepath.Dir(retired),
		filepath.Join(external, "keep"), external,
	} {
		if err := os.Chmod(d, 0o555); err != nil { // #nosec G302 -- the read-only directory mode IS the fixture.
			t.Fatalf("make %s read-only: %v", d, err)
		}
	}
	return external
}

// restoreWritableOnCleanup lets t.TempDir's own RemoveAll succeed when the code
// under test failed to delete a read-only fixture, so a red case reports its
// assertion instead of an unrelated cleanup error.
func restoreWritableOnCleanup(t *testing.T, dir string) {
	t.Helper()
	t.Cleanup(func() {
		_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err == nil && d.IsDir() {
				_ = os.Chmod(p, 0o700) // #nosec G302 G122 -- test cleanup of the test's own fixture; nothing else writes it.
			}
			return nil
		})
	})
}

// assertExternalUntouched is the containment half of every case: the repair
// pass must not have followed the planted link out of the tree.
func assertExternalUntouched(t *testing.T, external string) {
	t.Helper()
	for _, d := range []string{external, filepath.Join(external, "keep")} {
		info, err := os.Stat(d)
		if err != nil {
			t.Errorf("the external directory %s did not survive: %v", d, err)
			continue
		}
		if got := info.Mode().Perm(); got != 0o555 {
			t.Errorf("the removal changed the mode of %s outside its tree: %o, want 555", d, got)
		}
	}
}

// stageScratchNamespace creates a compact namespace owned by name and returns
// its path.
func stageScratchNamespace(t *testing.T, scratchRoot, token, name string) string {
	t.Helper()
	ns := filepath.Join(scratchRoot, token)
	if err := os.MkdirAll(filepath.Join(ns, "deadbeef"), 0o700); err != nil {
		t.Fatalf("stage the scratch namespace: %v", err)
	}
	if err := os.WriteFile(filepath.Join(ns, worker.ScratchOwnerFileName), []byte(name+"\n"), 0o600); err != nil {
		t.Fatalf("write the scratch owner marker: %v", err)
	}
	return ns
}

func assertNoGraves(t *testing.T, dirs ...string) {
	t.Helper()
	for _, dir := range dirs {
		for _, grave := range mustGlob(t, filepath.Join(dir, ".reclaim-*")) {
			t.Errorf("a removal grave survived: %s", grave)
		}
	}
}

// The scheduled job's path end to end: a stale workspace, its scratch
// namespace and a grave an earlier run could not delete all hold read-only
// directories, and one `reclaim` run must remove every one of them.
func TestReclaimRemovesTreesHoldingReadOnlyDirectories(t *testing.T) {
	requireReadOnlyTreeTooling(t)
	for name, object := range map[string][]byte{
		"object-bearing custody": []byte(validExclusionToken + "\n"),
		"objectless custody":     nil,
	} {
		t.Run(name, func(t *testing.T) {
			root, scratchRoot := t.TempDir(), t.TempDir()
			const base, token = "ws-readonly", "0123456789"
			dir := stageExclusionWorkspace(t, root, base, object)
			externals := []string{stageReadOnlyTree(t, filepath.Join(dir, "mirror"))}
			ns := stageScratchNamespace(t, scratchRoot, token, base)
			externals = append(externals, stageReadOnlyTree(t, filepath.Join(ns, "deadbeef")))
			leftover := filepath.Join(root, ".reclaim-earlier-workspace.4242")
			externals = append(externals, stageReadOnlyTree(t, leftover))

			_, done := startShell(t, reclaimWorkspacesScript, "reclaim-test", "",
				root, scratchRoot, reclaimCutoff1h(), base, token)
			if got := reclaimOutcome(t, awaitScript(t, done, "reclaim"), base); got != outcomeRemoved {
				t.Errorf("outcome = %q, want %q", got, outcomeRemoved)
			}
			mustBeGone(t, dir, "the reclaimed workspace")
			mustBeGone(t, ns, "the reclaimed workspace's scratch namespace")
			mustBeGone(t, leftover, "a read-only grave left by an earlier run")
			assertNoGraves(t, root, scratchRoot)
			for _, external := range externals {
				assertExternalUntouched(t, external)
			}
		})
	}
}

// partialDeleteStub shadows rm with the observed failure: while flag exists,
// any rm aimed under scratchRoot deletes the target's `.owner` -- the entry the
// real rm removed first on the worker -- and then fails, exactly as rm did on the
// read-only `.retired` directories. Without the flag it is the real rm.
func partialDeleteStub(t *testing.T, scratchRoot, flag string) string {
	t.Helper()
	realRM := mustLookPath(t, "rm")
	body := "#!/bin/sh\n" +
		"if [ -e " + shellQuote(flag) + " ]; then\n" +
		"  for a in \"$@\"; do\n" +
		"    case \"$a\" in " + shellQuote(scratchRoot) + "/*) " + shellQuote(realRM) + " -f -- \"$a/" + worker.ScratchOwnerFileName + "\" ;; esac\n" +
		"  done\n" +
		"  exit 1\n" +
		"fi\n" +
		"exec " + shellQuote(realRM) + " \"$@\"\n"
	return writeStub(t, "rm", body)
}

// assertMarkerNotOrphaned is the invariant the wedge violated: a namespace
// path that still exists must still carry its identity marker, because the
// collision fence refuses an unmarked namespace forever.
func assertMarkerNotOrphaned(t *testing.T, ns, base string) {
	t.Helper()
	if _, err := os.Lstat(ns); os.IsNotExist(err) {
		return
	}
	got, err := os.ReadFile(filepath.Join(ns, worker.ScratchOwnerFileName)) // #nosec G304 -- the test's own fixture path.
	if err != nil || strings.TrimSpace(string(got)) != base {
		t.Errorf("a failed removal left %s without its identity marker (%q, %v): the collision fence would refuse it forever", ns, got, err)
	}
}

// A partial delete must leave the removal re-attemptable. Before the fix the
// first run lost `.owner` and every later run reported `failed` forever; the
// second run below is the one that must now recover.
func TestReclaimScratchPartialDeleteStaysRetryable(t *testing.T) {
	requireReadOnlyTreeTooling(t)
	root, scratchRoot := t.TempDir(), t.TempDir()
	const base, token = "ws-partial", "0123456789"
	dir := stageExclusionWorkspace(t, root, base, []byte(validExclusionToken+"\n"))
	ns := stageScratchNamespace(t, scratchRoot, token, base)
	flag := filepath.Join(t.TempDir(), "fail")
	if err := os.WriteFile(flag, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	stub := partialDeleteStub(t, scratchRoot, flag)

	_, done := startShell(t, reclaimWorkspacesScript, "reclaim-test", stub,
		root, scratchRoot, reclaimCutoff1h(), base, token)
	if got := reclaimOutcome(t, awaitScript(t, done, "reclaim"), base); got != outcomeFailed {
		t.Fatalf("first outcome = %q, want %q while the delete fails", got, outcomeFailed)
	}
	mustExist(t, dir, "a workspace whose scratch could not be removed")
	assertMarkerNotOrphaned(t, ns, base)

	if err := os.Remove(flag); err != nil {
		t.Fatal(err)
	}
	_, done = startShell(t, reclaimWorkspacesScript, "reclaim-test", stub,
		root, scratchRoot, reclaimCutoff1h(), base, token)
	if got := reclaimOutcome(t, awaitScript(t, done, "reclaim"), base); got != outcomeRemoved {
		t.Errorf("retry outcome = %q, want %q: the failed delete wedged the workspace", got, outcomeRemoved)
	}
	mustBeGone(t, dir, "the workspace on the retry")
	mustBeGone(t, ns, "the scratch namespace on the retry")
	assertNoGraves(t, root, scratchRoot)
}

// `clean --cache` removes the same namespace through its own script and must
// hold the same two properties: a read-only tree is removed, and a partial
// delete never orphans the marker -- whatever it leaves is reclaim's to sweep.
func TestCleanScratchRemovesReadOnlyTreesAndStaysRetryable(t *testing.T) {
	requireReadOnlyTreeTooling(t)
	const base, token = "ws-clean-cache", "0123456789"

	t.Run("read-only tree", func(t *testing.T) {
		scratchRoot := t.TempDir()
		ns := stageScratchNamespace(t, scratchRoot, token, base)
		external := stageReadOnlyTree(t, filepath.Join(ns, "deadbeef"))
		_, done := startShell(t, cleanScratchScript, "rexec-clean-scratch", "", scratchRoot, token, base)
		if got := strings.TrimSpace(awaitScript(t, done, "clean --cache")); got != outcomeRemoved {
			t.Errorf("outcome = %q, want %q", got, outcomeRemoved)
		}
		mustBeGone(t, ns, "the cleaned scratch namespace")
		assertNoGraves(t, scratchRoot)
		assertExternalUntouched(t, external)
	})

	t.Run("partial delete", func(t *testing.T) {
		root, scratchRoot := t.TempDir(), t.TempDir()
		ns := stageScratchNamespace(t, scratchRoot, token, base)
		flag := filepath.Join(t.TempDir(), "fail")
		if err := os.WriteFile(flag, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		stub := partialDeleteStub(t, scratchRoot, flag)
		_, done := startShell(t, cleanScratchScript, "rexec-clean-scratch", stub, scratchRoot, token, base)
		if got := strings.TrimSpace(awaitScript(t, done, "clean --cache")); got != outcomeFailed {
			t.Fatalf("outcome = %q, want %q while the delete fails", got, outcomeFailed)
		}
		assertMarkerNotOrphaned(t, ns, base)

		if err := os.Remove(flag); err != nil {
			t.Fatal(err)
		}
		// A retried clean either finds its marked namespace or finds it already
		// renamed away; both are success to the client.
		_, done = startShell(t, cleanScratchScript, "rexec-clean-scratch", stub, scratchRoot, token, base)
		if got := strings.TrimSpace(awaitScript(t, done, "clean --cache")); got != outcomeRemoved && got != outcomeAbsent {
			t.Errorf("retry outcome = %q, want %q or %q", got, outcomeRemoved, outcomeAbsent)
		}
		// The removal script's leading sweep collects whatever the failed clean
		// left behind. It runs before, and independently of, the candidate list,
		// which is why an empty list is enough to prove it here; the client
		// itself only invokes the script when it has at least one candidate.
		_, done = startShell(t, reclaimWorkspacesScript, "reclaim-test", stub, root, scratchRoot, reclaimCutoff1h())
		awaitScript(t, done, "reclaim sweep")
		mustBeGone(t, ns, "the scratch namespace after the retry")
		assertNoGraves(t, scratchRoot)
	})
}

// `clean --all` deletes the workspace and its scratch as an exclusive holder
// through the same rename-then-delete; read-only trees in either must not keep
// it from finishing.
func TestCleanAllRemovesTreesHoldingReadOnlyDirectories(t *testing.T) {
	requireReadOnlyTreeTooling(t)
	root, scratchRoot := t.TempDir(), t.TempDir()
	const base, token = "ws-clean-all", "0123456789"
	dir := stageExclusionWorkspace(t, root, base, []byte(validExclusionToken+"\n"))
	externals := []string{stageReadOnlyTree(t, filepath.Join(dir, "mirror"))}
	ns := stageScratchNamespace(t, scratchRoot, token, base)
	externals = append(externals, stageReadOnlyTree(t, filepath.Join(ns, "deadbeef")))

	_, done := startShell(t, cleanWorkspaceScript, "rexec-clean-workspace", "", root, base, scratchRoot, token)
	if got := strings.TrimSpace(awaitScript(t, done, "clean --all")); got != outcomeRemoved {
		t.Errorf("outcome = %q, want %q", got, outcomeRemoved)
	}
	mustBeGone(t, dir, "the cleaned workspace")
	mustBeGone(t, ns, "the cleaned workspace's scratch namespace")
	assertNoGraves(t, root, scratchRoot)
	for _, external := range externals {
		assertExternalUntouched(t, external)
	}
}

// Install residue under the worker temp root is reclaimed by reclaimScript; an
// interrupted tool install is exactly where a read-only module cache lands.
func TestResidueReclaimRemovesReadOnlyTrees(t *testing.T) {
	requireReadOnlyTreeTooling(t)
	base := t.TempDir()
	temp := filepath.Join(base, "temp")
	orphan := filepath.Join(temp, "ws-orphan")
	external := stageReadOnlyTree(t, orphan)
	lock := filepath.Join(base, "lock", "rexec.lock")

	out, err := exec.Command("sh", "-c", reclaimScript, "rexec-reclaim", lock, temp, "ws-orphan").CombinedOutput() // #nosec G204 -- the script is the package's own constant over this test's fixture paths.
	if err != nil {
		t.Fatalf("residue reclaim: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "rexec-reclaimed ws-orphan") {
		t.Errorf("the residue was not reported reclaimed: %q", out)
	}
	mustBeGone(t, orphan, "read-only install residue")
	assertExternalUntouched(t, external)
}

// The run wrapper's own TMPDIR cleanup is where the live `.retired` tree
// started: a command that leaves a read-only directory in its TMPDIR must not
// leave the invocation directory behind for reclaim to trip over.
func TestRunWrapperCleanupRemovesReadOnlyScratch(t *testing.T) {
	requireReadOnlyTreeTooling(t)
	root := t.TempDir()
	dir := filepath.Join(root, "ws-run-readonly")
	triple := bootstrapObject(t, root, dir)
	object := remote.ExclusionObjectPath(dir)
	external := filepath.Join(t.TempDir(), "external")
	if err := os.MkdirAll(external, 0o750); err != nil {
		t.Fatal(err)
	}
	restoreWritableOnCleanup(t, external)
	restoreWritableOnCleanup(t, dir)
	if err := os.Chmod(external, 0o555); err != nil { // #nosec G302 -- the read-only directory mode IS the fixture.
		t.Fatal(err)
	}
	command := `mkdir -p "$TMPDIR/home/.retired/profile" && : > "$TMPDIR/home/.retired/profile/file" && ` +
		`ln -s "$1" "$TMPDIR/link-out" && chmod 555 "$TMPDIR/home/.retired/profile" "$TMPDIR/home/.retired"`

	res := runWrapper(t, runGroupLeaderScript, triple, dir, object, true, "sh", "-c", command, "readonly", external)
	if res.code != 0 || !res.provenHold() {
		t.Fatalf("wrapper status = %d, stdout %q, stderr %q", res.code, res.out, res.err)
	}
	mustBeGone(t, filepath.Join(dir, scratchDirName, "run-1"), "the invocation's read-only TMPDIR")
	mustExist(t, filepath.Join(dir, scratchDirName, worker.ScratchOwnerFileName), "the namespace marker the cleanup must keep")
	if info, err := os.Stat(external); err != nil || info.Mode().Perm() != 0o555 {
		t.Errorf("the cleanup changed the external directory it must not reach: %v, %v", info, err)
	}
}
