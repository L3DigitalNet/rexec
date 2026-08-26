package remote

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// The mirror repair in internal/sync removes a handful of paths between two
// rsync passes, so the cost of the repair must not scale with the size of the
// list: one connection, whatever the list.
func TestRemoveManyUnderRootUsesOneRoundTrip(t *testing.T) {
	f := &fakeRunner{responses: []response{{code: 0}}}
	err := testClient(f).RemoveManyUnderRoot(context.Background(), "/srv/rexec/ws/repo",
		[]string{"pkg", ".claude/worktrees/leg-a", "stale dir"})
	if err != nil {
		t.Fatalf("RemoveManyUnderRoot() = %v", err)
	}
	if len(f.calls) != 1 {
		t.Fatalf("ssh invocations = %d, want 1", len(f.calls))
	}
	got := f.lastRemoteCommand(t)
	for _, want := range []string{
		`realpath -e -- "$1"`,
		`realpath -m -- "$2"`,
		`"$root"/*`,
		`rm -rf -- "$target"`,
		"/srv/rexec/ws/repo/pkg",
		"/srv/rexec/ws/repo/.claude/worktrees/leg-a",
		`'/srv/rexec/ws/repo/stale dir'`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("command does not contain %q: %q", want, got)
		}
	}
}

func TestRemoveManyUnderRootWithNoTargetsMakesNoConnection(t *testing.T) {
	f := &fakeRunner{}
	if err := testClient(f).RemoveManyUnderRoot(context.Background(), "/srv/rexec", nil); err != nil {
		t.Fatalf("RemoveManyUnderRoot() = %v", err)
	}
	if len(f.calls) != 0 {
		t.Fatalf("ssh invoked for an empty list: %q", f.calls[0].Argv)
	}
}

// One bad path invalidates the whole batch before any command string exists:
// a caller must never receive success for a list that was only partly applied.
func TestRemoveManyUnderRootRejectsTheBatchOnOneBadPath(t *testing.T) {
	for _, tc := range []struct {
		name    string
		root    string
		targets []string
	}{
		{name: "escape", root: "/srv/rexec", targets: []string{"ws/ok", "../etc"}},
		{name: "root itself", root: "/srv/rexec", targets: []string{"/srv/rexec"}},
		{name: "empty", root: "/srv/rexec", targets: []string{"ws/ok", ""}},
		{name: "newline", root: "/srv/rexec", targets: []string{"ws/a\nb"}},
		{name: "unsafe root", root: "/", targets: []string{"etc"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeRunner{}
			err := testClient(f).RemoveManyUnderRoot(context.Background(), tc.root, tc.targets)
			if KindOf(err) != ClientFailure {
				t.Fatalf("err = %v (kind %v), want ClientFailure", err, KindOf(err))
			}
			if len(f.calls) != 0 {
				t.Fatalf("rm was built for a rejected batch: %q", f.calls[0].Argv)
			}
		})
	}
}

// Against a real shell: every target is removed, the root and its unnamed
// contents survive, and a target reached through a symlink out of the root is
// refused remotely even when the lexical path looked contained.
func TestRemoveManyUnderRootThroughRealShell(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no POSIX shell available")
	}
	if _, err := exec.LookPath("realpath"); err != nil {
		t.Skip("no realpath available")
	}

	root := t.TempDir()
	c := testClient(shRunner{})
	for _, dir := range []string{root + "/pkg/cache", root + "/leg a", root + "/keep"} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	// "missing" is idempotent: recovery removes what a report named, and the
	// path may already be gone by the time the removal runs.
	if err := c.RemoveManyUnderRoot(context.Background(), root, []string{"pkg", "leg a", "missing"}); err != nil {
		t.Fatalf("RemoveManyUnderRoot() = %v", err)
	}
	for _, gone := range []string{root + "/pkg", root + "/leg a"} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Errorf("%q survived removal: %v", gone, err)
		}
	}
	if _, err := os.Stat(root + "/keep"); err != nil {
		t.Errorf("unnamed sibling was removed: %v", err)
	}

	external := t.TempDir()
	victim := external + "/must-survive"
	if err := os.WriteFile(victim, []byte("sentinel"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(external, root+"/escape"); err != nil {
		t.Fatal(err)
	}
	if err := c.RemoveManyUnderRoot(context.Background(), root, []string{"keep", "escape/must-survive"}); KindOf(err) != RemoteExit {
		t.Fatalf("err = %v (kind %v), want a remote refusal", err, KindOf(err))
	}
	if got, readErr := os.ReadFile(victim); readErr != nil || string(got) != "sentinel" { // #nosec G304 -- victim is inside the test sandbox.
		t.Fatalf("outside victim changed: content %q, err %v", got, readErr)
	}
}

// A root that does not exist yet is already clean: the first synchronization of
// a new workspace purges nested worktrees before rsync has created anything.
func TestRemoveManyUnderRootMissingRootIsClean(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no POSIX shell available")
	}
	if _, err := exec.LookPath("realpath"); err != nil {
		t.Skip("no realpath available")
	}
	root := t.TempDir() + "/never-created"
	if err := testClient(shRunner{}).RemoveManyUnderRoot(context.Background(), root, []string{"pkg"}); err != nil {
		t.Fatalf("missing root = %v, want idempotent success", err)
	}
}
