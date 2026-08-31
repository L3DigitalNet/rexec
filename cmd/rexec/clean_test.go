package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/L3DigitalNet/remote-execution/internal/remote"
	"github.com/L3DigitalNet/remote-execution/internal/safety"
)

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
