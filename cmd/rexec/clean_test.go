package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/L3DigitalNet/rexec/internal/remote"
	"github.com/L3DigitalNet/rexec/internal/safety"
	"github.com/L3DigitalNet/rexec/internal/worker"
)

func TestCleanAllJSONRemovedAndAbsent(t *testing.T) {
	for _, present := range []bool{true, false} {
		t.Run(strconv.FormatBool(present), func(t *testing.T) {
			p := newInproc(t)
			p.rootConfig(t, "")
			w := installFakeWorker(t)
			workerDirs(t, w)
			workspace := filepath.Dir(worktreeFor(w, t))
			if present {
				if err := os.MkdirAll(workspace, 0o750); err != nil {
					t.Fatal(err)
				}
			}
			if code := run([]string{"clean", "--all", "--json"}); code != 0 {
				t.Fatalf("exit = %d, want 0", code)
			}
			stdout, _ := p.output()
			var got struct{ Schema, Host, Workspace, Outcome, Reason string }
			if err := json.Unmarshal([]byte(stdout), &got); err != nil {
				t.Fatalf("stdout = %q, want one JSON object: %v", stdout, err)
			}
			want := outcomeAbsent
			if present {
				want = outcomeRemoved
			}
			if got.Schema != "rexec-clean-v1" || got.Workspace != filepath.Base(workspace) || got.Outcome != want || got.Host == "" || got.Reason != "" {
				t.Errorf("JSON = %+v, want schema, full workspace identity, host, outcome %q", got, want)
			}
		})
	}
}

func TestCleanAllJSONRetainedWhileInUse(t *testing.T) {
	exclusionFlock(t)
	p := newInproc(t)
	p.rootConfig(t, "")
	w := installFakeWorker(t)
	workerDirs(t, w)
	f := newCleanFixture(t, w)
	release := holdShared(t, stageExclusionObject(t, f.workspace))
	defer release()
	if code := run([]string{"clean", "--all", "--json"}); code != 0 {
		t.Fatalf("exit = %d, want 0", code)
	}
	stdout, _ := p.output()
	var got cleanOutcome
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatalf("stdout = %q, want JSON: %v", stdout, err)
	}
	if got.Outcome != "retained" || got.Reason != "in_use" {
		t.Errorf("outcome = %+v, want retained/in_use", got)
	}
	mustExist(t, f.workspace, "active workspace removed")
}

func TestCleanAllJSONFailureHasNoSuccessObject(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "")
	w := installFakeWorker(t)
	workerDirs(t, w)
	f := newCleanFixture(t, w)
	name := filepath.Base(f.workspace)
	compact, err := w.layout.ScratchWorkspacePath(name)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(compact, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(compact, worker.ScratchOwnerFileName), []byte("another-workspace\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := run([]string{"clean", "--all", "--json"}); code != statusWorkerUnavailable {
		t.Fatalf("exit = %d, want %d", code, statusWorkerUnavailable)
	}
	stdout, _ := p.output()
	if stdout != "" {
		t.Errorf("stdout = %q, want no success object", stdout)
	}
	mustExist(t, f.workspace, "scratch owner mismatch removed workspace")
}

// Which entries of the workspaces root each clean variant leaves behind
// (issue #13). The worker's workspaces root grew to hundreds of empty
// directories because nothing pinned the end state of `--all`: a variant that
// removed only the workspace's contents would still pass every assertion in
// manage_test.go, which checks what survives inside the workspace rather than
// whether the workspace directory itself is gone.
//
// The neighbouring workspace in each case is the blast-radius control: cleanup
// is scoped to one workspace, so no variant may reach a directory that belongs
// to another client workspace under the same root.

// cleanFixture is one prepared workspace on the fake worker: the mirror, one
// mutable sibling standing in for project state created by a remote command,
// and an unrelated neighbouring workspace.
type cleanFixture struct {
	workspace string
	worktree  string
	sibling   string
	neighbour string
}

func newCleanFixture(t *testing.T, w *fakeWorker) cleanFixture {
	t.Helper()
	worktree := worktreeFor(w, t)
	workspace := filepath.Dir(worktree)
	f := cleanFixture{
		workspace: workspace,
		worktree:  worktree,
		sibling:   filepath.Join(workspace, "python-env"),
		neighbour: filepath.Join(w.layout.Workspaces, "other-repo-0123456789ab"),
	}
	for _, dir := range []string{f.worktree, f.sibling, filepath.Join(f.neighbour, worktreeDirName)} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatalf("create %s: %v", dir, err)
		}
	}
	return f
}

func mustExist(t *testing.T, path, why string) {
	t.Helper()
	if _, err := os.Stat(path); err != nil {
		t.Errorf("%s: %s (stat error: %v)", why, path, err)
	}
}

func mustBeGone(t *testing.T, path, why string) {
	t.Helper()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("%s: %s survived (stat error: %v)", why, path, err)
	}
}

// The end state issue #13 asks for: nothing named for this workspace is left
// under the workspaces root, not even the now-empty directory.
func TestCleanAllRemovesTheWorkspaceDirectoryItself(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "")
	w := installFakeWorker(t)
	workerDirs(t, w)
	f := newCleanFixture(t, w)

	if code := run([]string{"clean", "--all"}); code != 0 {
		stdout, stderr := p.output()
		t.Fatalf("exit status = %d, want 0\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}

	mustBeGone(t, f.workspace, "clean --all left the workspace directory behind")
	mustExist(t, w.layout.Workspaces, "clean --all removed the workspaces root itself")
	mustExist(t, f.neighbour, "clean --all reached another workspace")
	for _, kept := range []string{w.layout.Tools, w.layout.Receipts, w.layout.Cache} {
		mustExist(t, kept, "clean --all removed shared worker state")
	}
}

// The narrower variants are unchanged by issue #13: both keep the workspace
// directory, because the next run reuses it and only `--all` claims to leave
// nothing behind.
func TestCleanDefaultAndCacheKeepTheWorkspaceDirectory(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string

		// wantWorktree and wantSibling describe the two halves of a workspace:
		// the mirror, and the mutable state a remote command created beside
		// it. Exactly one half survives each of these variants.
		wantWorktree bool
		wantSibling  bool
	}{
		{name: "default", args: []string{"clean"}, wantSibling: true},
		{name: "cache", args: []string{"clean", "--cache"}, wantWorktree: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newInproc(t)
			p.rootConfig(t, "")
			w := installFakeWorker(t)
			workerDirs(t, w)
			f := newCleanFixture(t, w)

			if code := run(tc.args); code != 0 {
				stdout, stderr := p.output()
				t.Fatalf("exit status = %d, want 0\nstdout: %s\nstderr: %s", code, stdout, stderr)
			}

			mustExist(t, f.workspace, "the workspace directory must survive "+tc.name+" clean")
			mustExist(t, f.neighbour, tc.name+" clean reached another workspace")
			if tc.wantWorktree {
				mustExist(t, f.worktree, "the mirror must survive "+tc.name+" clean")
			} else {
				mustBeGone(t, f.worktree, "the mirror must not survive "+tc.name+" clean")
			}
			if tc.wantSibling {
				mustExist(t, f.sibling, "mutable state beside the mirror must survive "+tc.name+" clean")
			} else {
				mustBeGone(t, f.sibling, "mutable state beside the mirror must not survive "+tc.name+" clean")
			}
		})
	}
}

// Removing the workspace directory itself moves the removal one level closer to
// the workspaces root, so the containment boundary the clean loop calls is
// pinned here at exactly the arguments that loop passes: the worker-reported
// workspaces root, and a target that must resolve strictly below it. A root-
// equal target is the case that matters most — an unset workspace identifier
// would produce it, and `rm -rf` on the root would take every workspace with it.
func TestCleanRemovalRefusesTargetsOutsideTheReportedWorkspacesRoot(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "")
	w := installFakeWorker(t)
	workerDirs(t, w)
	f := newCleanFixture(t, w)

	rc, err := newRunContext()
	if err != nil {
		t.Fatalf("newRunContext: %v", err)
	}
	for _, target := range []string{
		w.layout.Workspaces,
		filepath.Dir(w.layout.Workspaces),
		filepath.Join(w.layout.Workspaces, "..", filepath.Base(w.layout.Receipts)),
		"",
	} {
		err := rc.client.RemoveUnderRoot(context.Background(), w.layout.Workspaces, target)
		if !errors.Is(err, safety.ErrEscapesRoot) && !errors.Is(err, safety.ErrEmptyPath) {
			t.Errorf("RemoveUnderRoot(%q) = %v, want a containment refusal", target, err)
		}
	}
	if got := p.sshCommands(t); strings.Contains(got, "rm -rf") {
		t.Errorf("a refused removal reached the transport: %s", got)
	}
	mustExist(t, w.layout.Receipts, "a refused removal destroyed shared worker state")
	mustExist(t, f.workspace, "a refused removal destroyed the workspace")
}

// M5: `clean --cache` enumerates the workspace's children remotely and removes
// each one by name, so the enumeration protocol decides which directory is
// deleted. The old line-oriented, TrimSpace-ing parser collapsed " victim " onto
// "victim" — removing the wrong directory twice and leaving the padded one — and
// dropped names carrying a newline. Every one of these names is legal on the
// worker's filesystem, and each must be removed as itself.
func TestCleanCacheRemovesEntriesWithHostileNames(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "")
	w := installFakeWorker(t)
	workerDirs(t, w)
	f := newCleanFixture(t, w)

	hostile := []string{" victim ", "victim", ".venv"}
	// A name carrying a control byte is deliberately NOT removed: internal/remote
	// refuses a removal path containing a newline outright, so the only two
	// options are "leave it" and "aim the removal somewhere else", and leaving it
	// is the recoverable one.
	const unremovable = "line\nbreak"
	for _, name := range append(hostile, unremovable) {
		if err := os.MkdirAll(filepath.Join(f.workspace, name), 0o750); err != nil {
			t.Fatalf("create %q: %v", name, err)
		}
	}

	if code := run([]string{"clean", "--cache"}); code != 0 {
		stdout, stderr := p.output()
		t.Fatalf("exit status = %d, want 0\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}

	for _, name := range hostile {
		mustBeGone(t, filepath.Join(f.workspace, name), "clean --cache left "+strconv.Quote(name)+" behind")
	}
	mustExist(t, filepath.Join(f.workspace, unremovable),
		"clean --cache removed a name the transport refuses to address")
	mustExist(t, f.worktree, "clean --cache removed the mirror")
	mustExist(t, f.neighbour, "clean --cache reached another workspace")
}

// ---- FR-031 T7: the clean span, and what `--cache` withholds ----

// spanProbingRemoveScript shadows `rm` for the duration of one test and probes
// the exclusion object exclusively before delegating to the real binary.
//
// Every worker-side removal a clean performs runs `rm -rf -- <target>` through
// PATH from internal/remote's containment script, so shadowing `rm` is what
// puts an independent exclusive probe inside the removal itself — the moment a
// concurrent `reclaim` would have to lose. The real binary's path arrives in an
// environment variable resolved before the shim is installed, or this shim
// would re-exec itself.
const spanProbingRemoveScript = `#!/bin/sh
set -u
if "$REXEC_TEST_FLOCK" -n -x "$REXEC_TEST_EXCLUSION_OBJECT" -c true >/dev/null 2>&1; then
	printf 'acquired remove\n' >> "$REXEC_TEST_PROBE_LOG"
else
	printf 'excluded remove\n' >> "$REXEC_TEST_PROBE_LOG"
fi
exec "$REXEC_TEST_REAL_RM" "$@"
`

// PV-T7-001, the `clean` half: every clean variant other than `--all` holds the
// protected span across its whole worker-side work (FR-031 **Protected span**).
//
// `--all` is deliberately absent: it is an exclusive holder, not a span
// participant, and T8 owns its custody.
func TestCleanVariantsHoldTheExclusionSpanWhileWorking(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
	}{
		{name: "default", args: []string{"clean"}},
		{name: "cache", args: []string{"clean", "--cache"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			flockBin := exclusionFlock(t)
			realRM, err := exec.LookPath("rm")
			if err != nil {
				t.Skipf("a real rm is required to shadow the removal: %v", err)
			}
			p := newInproc(t)
			p.rootConfig(t, "")
			w := installFakeWorker(t)
			workerDirs(t, w)
			f := newCleanFixture(t, w)
			object := stageExclusionObject(t, f.workspace)

			probeLog := filepath.Join(t.TempDir(), "probe.log")
			t.Setenv("REXEC_TEST_FLOCK", flockBin)
			t.Setenv("REXEC_TEST_EXCLUSION_OBJECT", object)
			t.Setenv("REXEC_TEST_PROBE_LOG", probeLog)
			t.Setenv("REXEC_TEST_REAL_RM", realRM)
			p.script(t, "rm", spanProbingRemoveScript)

			if code := run(tc.args); code != 0 {
				stdout, stderr := p.output()
				t.Fatalf("exit status = %d, want 0\nstdout: %s\nstderr: %s", code, stdout, stderr)
			}

			probes := readLog(t, probeLog)
			if strings.Contains(probes, "acquired") {
				t.Errorf("an exclusive probe succeeded during the clean span: %q", probes)
			}
			if !strings.Contains(probes, "excluded remove") {
				t.Errorf("probe log %q never recorded a removal; the span was never probed", probes)
			}
			// The span must already be held when the first worker-side step
			// that reads or writes the workspace runs, not only by the time the
			// removals start, so the holder has to be the earlier command.
			commands := p.sshCommands(t)
			holder := strings.Index(commands, "rexec-exclusion-holder")
			removal := strings.Index(commands, "rexec-remove")
			if holder < 0 {
				t.Fatalf("%s clean started no exclusion holder: %s", tc.name, commands)
			}
			if removal < 0 || holder > removal {
				t.Errorf("%s clean removed before acquiring the span: %s", tc.name, commands)
			}
			if !probeExclusive(t, flockBin, object) {
				t.Errorf("the exclusion object is still held after the %s clean ended", tc.name)
			}
		})
	}
}

// PV-T7-003: `clean --cache` withholds the exclusion object from removal
// exactly as it withholds the mirror, and leaves that object's inode unchanged
// (FR-031 **Stability**, REQ-017).
//
// The `last-used` stamp is the control on the other side of the withholding:
// it is an ordinary workspace-root entry that `--cache` still removes, so a
// variant that withheld everything it did not recognize would fail here. The
// inode assertion is what the protocol actually rests on — an object removed
// and recreated at the same path excludes nobody, because two parties then hold
// two inodes at one path.
func TestCleanCacheWithholdsTheExclusionObject(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "")
	w := installFakeWorker(t)
	workerDirs(t, w)
	f := newCleanFixture(t, w)
	object := stageExclusionObject(t, f.workspace)
	stamp := filepath.Join(f.workspace, remote.WorkspaceStampName)
	if err := os.WriteFile(stamp, nil, 0o600); err != nil {
		t.Fatalf("stage the last-used stamp: %v", err)
	}
	before, err := os.Stat(object)
	if err != nil {
		t.Fatalf("stat the staged exclusion object: %v", err)
	}

	if code := run([]string{"clean", "--cache"}); code != 0 {
		stdout, stderr := p.output()
		t.Fatalf("exit status = %d, want 0\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}

	after, err := os.Stat(object)
	if err != nil {
		t.Fatalf("clean --cache removed the exclusion object: %v", err)
	}
	if !os.SameFile(before, after) {
		t.Error("clean --cache replaced the exclusion object's inode")
	}
	mustExist(t, f.worktree, "clean --cache removed the mirror")
	mustBeGone(t, f.sibling, "clean --cache kept mutable state beside the mirror")
	mustBeGone(t, stamp, "clean --cache kept the last-used stamp, which it does remove")
	mustExist(t, f.neighbour, "clean --cache reached another workspace")

	// Withheld from the target set, not merely surviving the removal: the
	// object must never have been named as a removal target at all.
	for line := range strings.SplitSeq(p.sshCommands(t), "\n") {
		if strings.Contains(line, "rexec-remove") && strings.Contains(line, remote.ExclusionObjectName) {
			t.Errorf("clean --cache aimed a removal at the exclusion object: %s", line)
		}
	}
}

// ---- FR-031 T8: `clean --all` as an exclusive remover ----

// holdShared takes a shared flock on the exclusion object and returns the
// release, standing in for a run or a sync whose protected span covers this
// workspace right now.
//
// A shared hold rather than an exclusive one is the case that matters: it is
// what every ordinary participant takes, and an exclusive remover must lose to
// it. The descriptor lives in this test binary, so every assertion about the
// lock is made from a separate process (see [probeExclusive]).
func holdShared(t *testing.T, object string) func() {
	t.Helper()
	f, err := os.Open(object) // #nosec G304 -- the path is the test's own staged object.
	if err != nil {
		t.Fatalf("open exclusion object: %v", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
		t.Fatalf("take the fixture's shared hold: %v", err)
	}
	var once sync.Once
	release := func() {
		once.Do(func() {
			_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
			_ = f.Close()
		})
	}
	t.Cleanup(release)
	return release
}

// custodyProbingMoveScript shadows `mv` and probes, from an independent
// process, whether the workspaces-root arbitration lock is held at the instant
// the workspace is renamed.
//
// The rename is the one instant the two custodies differ observably: the
// objectless custody must hold the root across it, and an object-bearing
// removal must never take the root at all. Probing from a shim rather than
// polling from the test is what pins the probe to that instant.
const custodyProbingMoveScript = `#!/bin/sh
set -u
if "$REXEC_TEST_FLOCK" -n -x "$REXEC_TEST_WORKSPACES_ROOT" -c true >/dev/null 2>&1; then
	printf 'root-free mv\n' >> "$REXEC_TEST_PROBE_LOG"
else
	printf 'root-held mv\n' >> "$REXEC_TEST_PROBE_LOG"
fi
for rexec_arg in "$@"; do rexec_last=$rexec_arg; done
printf 'mv-target %s\n' "$rexec_last" >> "$REXEC_TEST_PROBE_LOG"
if [ -e "$REXEC_TEST_WORKSPACE" ]; then
	printf 'workspace-present mv\n' >> "$REXEC_TEST_PROBE_LOG"
fi
exec "$REXEC_TEST_REAL_MV" "$@"
`

// custodyProbingRemoveScript shadows `rm` and records what the workspace looks
// like to a third party at the instant the condemned tree is deleted.
//
// Three facts are captured, each of which a plain in-place `rm -rf` would
// contradict: whether the exclusion object inside the condemned tree is still
// held exclusively by the remover, whether the arbitration lock has been
// released, and whether anything is still visible at the workspace's own path.
const custodyProbingRemoveScript = `#!/bin/sh
set -u
for rexec_arg in "$@"; do rexec_last=$rexec_arg; done
printf 'rm-target %s\n' "$rexec_last" >> "$REXEC_TEST_PROBE_LOG"
if "$REXEC_TEST_FLOCK" -n -x "$rexec_last/$REXEC_TEST_OBJECT_NAME" -c true >/dev/null 2>&1; then
	printf 'object-free rm\n' >> "$REXEC_TEST_PROBE_LOG"
else
	printf 'object-held rm\n' >> "$REXEC_TEST_PROBE_LOG"
fi
if "$REXEC_TEST_FLOCK" -n -x "$REXEC_TEST_WORKSPACES_ROOT" -c true >/dev/null 2>&1; then
	printf 'root-free rm\n' >> "$REXEC_TEST_PROBE_LOG"
else
	printf 'root-held rm\n' >> "$REXEC_TEST_PROBE_LOG"
fi
if [ -e "$REXEC_TEST_WORKSPACE" ]; then
	printf 'workspace-present rm %s\n' "$(ls -A "$REXEC_TEST_WORKSPACE" | tr '\n' ' ')" >> "$REXEC_TEST_PROBE_LOG"
else
	printf 'workspace-absent rm\n' >> "$REXEC_TEST_PROBE_LOG"
fi
exec "$REXEC_TEST_REAL_RM" "$@"
`

// stageCleanAllProbes installs both shims and the environment they read, and
// returns the probe log's path.
//
// The real binaries are resolved before the shims are installed, or each shim
// would re-exec itself through the harness's own bin directory.
func stageCleanAllProbes(t *testing.T, p *inproc, w *fakeWorker, workspace, flockBin string) string {
	t.Helper()
	realRM, err := exec.LookPath("rm")
	if err != nil {
		t.Skipf("a real rm is required to shadow the removal: %v", err)
	}
	realMV, err := exec.LookPath("mv")
	if err != nil {
		t.Skipf("a real mv is required to shadow the rename: %v", err)
	}
	probeLog := filepath.Join(t.TempDir(), "probe.log")
	t.Setenv("REXEC_TEST_FLOCK", flockBin)
	t.Setenv("REXEC_TEST_PROBE_LOG", probeLog)
	t.Setenv("REXEC_TEST_REAL_RM", realRM)
	t.Setenv("REXEC_TEST_REAL_MV", realMV)
	t.Setenv("REXEC_TEST_WORKSPACE", workspace)
	t.Setenv("REXEC_TEST_WORKSPACES_ROOT", w.layout.Workspaces)
	t.Setenv("REXEC_TEST_OBJECT_NAME", remote.ExclusionObjectName)
	p.script(t, "rm", custodyProbingRemoveScript)
	p.script(t, "mv", custodyProbingMoveScript)
	return probeLog
}

// graveName extracts the condemned tree's base name from a probe log line.
func graveName(t *testing.T, probes, prefix string) string {
	t.Helper()
	for line := range strings.SplitSeq(probes, "\n") {
		if after, ok := strings.CutPrefix(line, prefix); ok {
			return filepath.Base(strings.TrimSpace(after))
		}
	}
	t.Fatalf("probe log recorded no %q line: %q", prefix, probes)
	return ""
}

// PV-T8-001, the contention half: `clean --all` is an exclusive holder, so a
// workspace whose exclusion object is held shared by any other participant is
// kept and reported rather than removed (REQ-018, FR-031 **Exclusive
// holders**).
//
// Exit 0 is part of the assertion: contention is the protocol working, not a
// failure, and reporting it as one would train operators to rerun the command
// against a workspace that is legitimately busy.
func TestCleanAllExclusionKeepsAWorkspaceHeldShared(t *testing.T) {
	flockBin := exclusionFlock(t)
	p := newInproc(t)
	p.rootConfig(t, "")
	w := installFakeWorker(t)
	workerDirs(t, w)
	f := newCleanFixture(t, w)
	object := stageExclusionObject(t, f.workspace)
	release := holdShared(t, object)

	code := run([]string{"clean", "--all"})
	stdout, stderr := p.output()
	if code != 0 {
		t.Fatalf("exit status = %d, want 0\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}
	if !strings.Contains(stdout+stderr, "in use") {
		t.Errorf("contention was not reported to the operator\nstdout: %s\nstderr: %s", stdout, stderr)
	}
	mustExist(t, f.workspace, "clean --all removed a workspace held by another participant")
	mustExist(t, f.worktree, "clean --all emptied a workspace held by another participant")
	mustExist(t, object, "clean --all removed the exclusion object it failed to acquire")

	release()
	if !probeExclusive(t, flockBin, object) {
		t.Error("the exclusion object is still held after clean --all reported contention")
	}
}

// PV-T8-001, the object-bearing custody: the removal renames the workspace out
// of the identity grammar before deleting anything, keeps the object's
// descriptor across the deletion, and never takes the workspaces-root
// arbitration lock (REQ-018, `exclusive-custody-v1`).
//
// The descriptor assertion is what makes the custody indivisible: releasing at
// the rename would let a remover find the object unlocked while the deletion is
// still in flight.
func TestCleanAllExclusionRemovesUnderTheHeldObject(t *testing.T) {
	flockBin := exclusionFlock(t)
	p := newInproc(t)
	p.rootConfig(t, "")
	w := installFakeWorker(t)
	workerDirs(t, w)
	f := newCleanFixture(t, w)
	stageExclusionObject(t, f.workspace)
	probeLog := stageCleanAllProbes(t, p, w, f.workspace, flockBin)

	if code := run([]string{"clean", "--all"}); code != 0 {
		stdout, stderr := p.output()
		t.Fatalf("exit status = %d, want 0\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}

	probes := readLog(t, probeLog)
	mustBeGone(t, f.workspace, "clean --all left the workspace behind")
	mustExist(t, f.neighbour, "clean --all reached another workspace")
	if !strings.Contains(probes, "object-held rm") {
		t.Errorf("the exclusion object was not held across the deletion: %q", probes)
	}
	if !strings.Contains(probes, "root-free mv") || !strings.Contains(probes, "root-free rm") {
		t.Errorf("an object-bearing removal took the workspaces-root arbitration lock: %q", probes)
	}
	grave := graveName(t, probes, "rm-target ")
	if validWorkspaceName(grave) {
		t.Errorf("the condemned tree %q is still a selectable workspace identity", grave)
	}
	if grave == filepath.Base(f.workspace) {
		t.Errorf("clean --all deleted the workspace in place instead of renaming it: %q", probes)
	}
}

// PV-T8-001, the objectless custody: a workspace carrying no exclusion object
// is removed under the workspaces-root arbitration lock, which is held from the
// absence re-check through the rename and released there — never across the
// deletion, which would queue every unrelated bootstrap on the worker behind
// one `clean --all` (`exclusive-custody-v1`).
func TestCleanAllExclusionObjectlessTakesTheRootLock(t *testing.T) {
	flockBin := exclusionFlock(t)
	p := newInproc(t)
	p.rootConfig(t, "")
	w := installFakeWorker(t)
	workerDirs(t, w)
	f := newCleanFixture(t, w)
	probeLog := stageCleanAllProbes(t, p, w, f.workspace, flockBin)

	if code := run([]string{"clean", "--all"}); code != 0 {
		stdout, stderr := p.output()
		t.Fatalf("exit status = %d, want 0\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}

	probes := readLog(t, probeLog)
	mustBeGone(t, f.workspace, "clean --all left an objectless workspace behind")
	mustExist(t, f.neighbour, "clean --all reached another workspace")
	if !strings.Contains(probes, "root-held mv") {
		t.Errorf("the objectless custody did not hold the root across the rename: %q", probes)
	}
	if !strings.Contains(probes, "root-free rm") {
		t.Errorf("the objectless custody held the root across the deletion: %q", probes)
	}
	mustBeGone(t, filepath.Join(f.workspace, remote.ExclusionObjectName),
		"an exclusive remover created an exclusion object")
	if !probeExclusive(t, flockBin, w.layout.Workspaces) {
		t.Error("the workspaces-root arbitration lock is still held after clean --all ended")
	}
}

// PV-T8-002: no third invocation can observe a partially emptied workspace.
//
// The oracle is the deletion itself: by the time anything is deleted the
// workspace path must already be gone, so every third party sees either the
// whole workspace or nothing at that path. A plain recursive removal in place
// fails here, because the workspace is still present and shrinking while `rm`
// runs.
func TestCleanAllAtomicityHidesThePartialRemoval(t *testing.T) {
	flockBin := exclusionFlock(t)
	p := newInproc(t)
	p.rootConfig(t, "")
	w := installFakeWorker(t)
	workerDirs(t, w)
	f := newCleanFixture(t, w)
	stageExclusionObject(t, f.workspace)
	probeLog := stageCleanAllProbes(t, p, w, f.workspace, flockBin)

	if code := run([]string{"clean", "--all"}); code != 0 {
		stdout, stderr := p.output()
		t.Fatalf("exit status = %d, want 0\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}

	probes := readLog(t, probeLog)
	if strings.Contains(probes, "workspace-present rm") {
		t.Errorf("a third invocation could observe a half-emptied workspace: %q", probes)
	}
	if !strings.Contains(probes, "workspace-absent rm") {
		t.Errorf("probe log %q recorded no deletion; the removal was never observed", probes)
	}
	// The rename is the step that hides it, so the workspace must still be
	// whole when `mv` runs and gone by the time `rm` does.
	if !strings.Contains(probes, "workspace-present mv") {
		t.Errorf("the workspace was already being emptied before the rename: %q", probes)
	}
	if renamed, deleted := graveName(t, probes, "mv-target "), graveName(t, probes, "rm-target "); renamed != deleted {
		t.Errorf("the deletion removed %q rather than the renamed tree %q: %q", deleted, renamed, probes)
	}
	mustBeGone(t, f.workspace, "clean --all left the workspace behind")
	mustExist(t, w.layout.Workspaces, "clean --all removed the workspaces root itself")
}

// #17: every clean variant other than `--all` holds the same protected span a
// run and a sync hold, but the removals were made without ever observing that
// hold: a clean whose holder had died went on deleting inside a workspace
// `reclaim` was free to rename away and delete underneath it, and then exited 0.
//
// The loss is staged on the remote enumeration `--cache` performs, which sits
// between the span's acquisition and the first removal, so the drain in front of
// the removal loop is the thing under test: nothing may be removed after it, and
// the invocation must classify as ERR-012 rather than succeed. The status is the
// non-synchronization side of ERR-012's split, because no transfer is in flight.
//
// Cross-file contract with [workspaceEntriesScript]: the enumeration is the
// remote command whose argv0 is `rexec-workspace-entries`. A renamed argv0
// silently disarms this staging.
func TestCleanObservesSpanLossBeforeRemoving(t *testing.T) {
	exclusionFlock(t)
	p := newInproc(t)
	p.rootConfig(t, "")
	w := installFakeWorker(t)
	workerDirs(t, w)
	f := newCleanFixture(t, w)
	stageExclusionObject(t, f.workspace)
	stageHolderLoss(t, p)
	// The pid-recording ssh with one addition: the enumeration also kills the
	// recorded holder's tree and waits for the reap, so the loss is genuinely
	// observable by the client's non-blocking drain by the time the removals
	// would begin.
	p.script(t, "ssh", strings.Replace(holderPidSSH(),
		"esac\n",
		"esac\ncase \"$rexec_last\" in\n*rexec-workspace-entries*)\n"+killHolderShell+";;\nesac\n", 1))

	code := run([]string{"clean", "--cache"})
	stdout, stderr := p.output()

	if code != statusClientOrCancelled {
		t.Fatalf("exit status = %d, want %d (stderr %q)", code, statusClientOrCancelled, stderr)
	}
	rec := onlyRecord(t, p)
	if rec.Outcome != string(reasonExclusionLost) {
		t.Errorf("outcome = %q, want %q", rec.Outcome, reasonExclusionLost)
	}
	if strings.Contains(stdout, "removing ") {
		t.Errorf("a removal ran after the span was lost: %q", stdout)
	}
	// The sibling is exactly what `--cache` would have deleted, so its survival
	// is the observable form of "nothing further was removed".
	mustExist(t, f.sibling, "workspace state a clean removed after losing its span")
	mustExist(t, f.worktree, "the mirror a clean must never remove without --cache reaching it")
}
