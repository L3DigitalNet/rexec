package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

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
