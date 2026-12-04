package remote

import (
	"context"
	"os"
	"os/exec"
	"slices"
	"strconv"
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
		`rexec_remove_tree "$target"`,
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

// EnsureContainedDirs is the pre-transfer half of the Git-context containment
// proof (2026-08-31 Codex review, finding 5). `mkdir -p` succeeds on an
// existing symlink to a directory, so the escape it excludes is invisible to
// any check that only looks at the final path's type.
//
// The real shell is required: the defect is in what `mkdir -p` accepts, which
// only the shell can demonstrate.
func TestEnsureContainedDirsRefusesASymlinkedComponent(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no POSIX shell available")
	}

	for name, plant := range map[string]func(t *testing.T, root, external string){
		"the first component": func(t *testing.T, root, external string) {
			t.Helper()
			if err := os.Symlink(external, root+"/.git"); err != nil {
				t.Fatal(err)
			}
		},
		"a deeper component": func(t *testing.T, root, external string) {
			t.Helper()
			if err := os.MkdirAll(root+"/.git", 0o750); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(external, root+"/.git/objects"); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			root, external := t.TempDir(), t.TempDir()
			victim := external + "/must-survive"
			if err := os.WriteFile(victim, []byte("sentinel"), 0o600); err != nil {
				t.Fatal(err)
			}
			plant(t, root, external)

			err := testClient(shRunner{}).EnsureContainedDirs(context.Background(), root,
				root+"/.git", root+"/.git/objects")
			if KindOf(err) != RemoteExit {
				t.Fatalf("err = %v (kind %v), want a remote refusal", err, KindOf(err))
			}
			if got, readErr := os.ReadFile(victim); readErr != nil || string(got) != "sentinel" { // #nosec G304 -- inside the test sandbox.
				t.Fatalf("outside victim changed: content %q, err %v", got, readErr)
			}
		})
	}
}

// The ordinary path still creates what it is asked for, parents before
// children, and is idempotent across invocations: the Git context is
// materialized on every run.
func TestEnsureContainedDirsCreatesAndIsIdempotent(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no POSIX shell available")
	}
	root := t.TempDir()
	c := testClient(shRunner{})
	for range 2 {
		if err := c.EnsureContainedDirs(context.Background(), root, root+"/.git", root+"/.git/objects"); err != nil {
			t.Fatalf("EnsureContainedDirs() = %v", err)
		}
	}
	for _, dir := range []string{root + "/.git", root + "/.git/objects"} {
		if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
			t.Errorf("%q: info %v, err %v", dir, info, err)
		}
	}
	if err := c.EnsureContainedDirs(context.Background(), root, t.TempDir()+"/elsewhere"); err == nil {
		t.Error("EnsureContainedDirs accepted a directory outside its containment root")
	}
}

// A removal root that is itself a symlink is the escape the shared prelude
// legitimizes by resolving it: `realpath` answers with the link's target, and
// every named child is then "inside" that target (2026-08-31 Codex review,
// finding 5). The contained variant refuses instead.
func TestRemoveManyUnderContainedRootRefusesASymlinkedRoot(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no POSIX shell available")
	}
	if _, err := exec.LookPath("realpath"); err != nil {
		t.Skip("no realpath available")
	}

	base, external := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(external+"/objects", 0o750); err != nil {
		t.Fatal(err)
	}
	victim := external + "/objects/must-survive"
	if err := os.WriteFile(victim, []byte("sentinel"), 0o600); err != nil {
		t.Fatal(err)
	}
	root := base + "/.git"
	if err := os.Symlink(external, root); err != nil {
		t.Fatal(err)
	}

	c := testClient(shRunner{})
	if err := c.RemoveManyUnderContainedRoot(context.Background(), root, []string{"objects"}); KindOf(err) != RemoteExit {
		t.Fatalf("err = %v (kind %v), want a remote refusal", err, KindOf(err))
	}
	if got, readErr := os.ReadFile(victim); readErr != nil || string(got) != "sentinel" { // #nosec G304 -- inside the test sandbox.
		t.Fatalf("outside victim changed: content %q, err %v", got, readErr)
	}

	// A symlinked component *inside* an honest root is covered by the released
	// per-target containment check, which this variant keeps.
	real := base + "/real"
	if err := os.MkdirAll(real, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(external, real+"/objects"); err != nil {
		t.Fatal(err)
	}
	if err := c.RemoveManyUnderContainedRoot(context.Background(), real, []string{"objects/must-survive"}); KindOf(err) != RemoteExit {
		t.Fatalf("err = %v (kind %v), want a remote refusal", err, KindOf(err))
	}
	if got, readErr := os.ReadFile(victim); readErr != nil || string(got) != "sentinel" { // #nosec G304 -- inside the test sandbox.
		t.Fatalf("outside victim changed: content %q, err %v", got, readErr)
	}

	// The honest case still removes, and a missing root is still clean.
	if err := os.MkdirAll(real+"/pack", 0o750); err != nil {
		t.Fatal(err)
	}
	if err := c.RemoveManyUnderContainedRoot(context.Background(), real, []string{"pack"}); err != nil {
		t.Fatalf("RemoveManyUnderContainedRoot() = %v", err)
	}
	if _, err := os.Stat(real + "/pack"); !os.IsNotExist(err) {
		t.Errorf("pack survived removal: %v", err)
	}
	if err := c.RemoveManyUnderContainedRoot(context.Background(), base+"/never-created", []string{"pack"}); err != nil {
		t.Fatalf("missing root = %v, want idempotent success", err)
	}
}

// The contained removal re-lstats every ancestor of the resolved target
// immediately before the rm, not once per batch (2026-08-31 Codex re-review,
// finding 1).
//
// Two things are asserted because neither is sufficient alone. Behaviorally, a
// batch whose FIRST target is honest and whose second reaches through a
// symlinked ancestor is refused with the outside target untouched, which proves
// the walk runs per target rather than only at the batch's start. Structurally,
// the walk must sit between the target's resolution and its rm: the interval
// this narrows is a swap landing mid-batch, and a test process cannot schedule
// a filesystem swap inside another process's shell loop, so the adjacency
// itself is what the second assertion pins.
func TestRemoveManyUnderContainedRootRechecksBeforeEachRemoval(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no POSIX shell available")
	}
	if _, err := exec.LookPath("realpath"); err != nil {
		t.Skip("no realpath available")
	}

	root, external := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(external+"/keep", 0o750); err != nil {
		t.Fatal(err)
	}
	victim := external + "/keep/must-survive"
	if err := os.WriteFile(victim, []byte("sentinel"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(root+"/objects/pack", 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(external, root+"/linked"); err != nil {
		t.Fatal(err)
	}

	c := testClient(shRunner{})
	err := c.RemoveManyUnderContainedRoot(context.Background(),
		root, []string{"objects/pack", "linked/keep/must-survive"})
	if KindOf(err) != RemoteExit {
		t.Fatalf("err = %v (kind %v), want a remote refusal", err, KindOf(err))
	}
	if got, readErr := os.ReadFile(victim); readErr != nil || string(got) != "sentinel" { // #nosec G304 -- inside the test sandbox.
		t.Fatalf("outside victim changed: content %q, err %v", got, readErr)
	}

	walk := strings.Index(removeManyUnderContainedRootScript, `while [ "$rest" != "${rest#*/}" ]`)
	resolve := strings.Index(removeManyUnderContainedRootScript, `target=$(realpath -m -- "$2")`)
	remove := strings.Index(removeManyUnderContainedRootScript, `rm -rf -- "$target"`)
	if walk < 0 || resolve < 0 || remove < 0 || resolve > walk || walk > remove {
		t.Errorf("the component walk is not between the resolution and the removal:\n%s", removeManyUnderContainedRootScript)
	}
}

// PV-T3-013 (2026-08-31 Codex re-review, finding 5, hosted half): the hosted
// per-pass proof accepts an absent destination and refuses a swapped one.
//
// The absent case is the one that makes this a separate method rather than a
// call to ResolveUnderRoot: the D-005 pre-removal deletes `objects` immediately
// before the pass that re-creates it, so a proof that required existence would
// fail every shared materialization.
func TestVerifyContainedPathRefusesASwapButAcceptsAnAbsentDestination(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no POSIX shell available")
	}

	root, external := t.TempDir(), t.TempDir()
	c := testClient(shRunner{})
	ctx := context.Background()

	if err := c.VerifyContainedPath(ctx, root, root+"/.git/objects"); err != nil {
		t.Fatalf("absent destination = %v, want acceptance", err)
	}
	if err := os.MkdirAll(root+"/.git/objects", 0o750); err != nil {
		t.Fatal(err)
	}
	if err := c.VerifyContainedPath(ctx, root, root+"/.git/objects"); err != nil {
		t.Fatalf("honest destination = %v, want acceptance", err)
	}

	// An intermediate component swapped for a link out of the workspace: the
	// destination itself still resolves to a directory, so only an lstat of the
	// component chain can see it.
	if err := os.RemoveAll(root + "/.git"); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(external+"/objects", 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(external, root+"/.git"); err != nil {
		t.Fatal(err)
	}
	if err := c.VerifyContainedPath(ctx, root, root+"/.git/objects"); KindOf(err) != RemoteExit {
		t.Fatalf("swapped component err = %v (kind %v), want a remote refusal", err, KindOf(err))
	}

	// A symlinked containment root is refused before any component is read, and
	// a lexically escaping target never reaches the worker at all.
	if err := c.VerifyContainedPath(ctx, root+"/.git", root+"/.git/objects"); KindOf(err) != RemoteExit {
		t.Fatalf("symlinked root err = %v (kind %v), want a remote refusal", err, KindOf(err))
	}
	if err := c.VerifyContainedPath(ctx, root, external+"/objects"); KindOf(err) != ClientFailure {
		t.Fatalf("escaping target err = %v (kind %v), want a client refusal", err, KindOf(err))
	}

	// A non-directory where a directory must be is a refusal too: rsync would
	// otherwise be pointed at a file the worker planted.
	plain := t.TempDir()
	if err := os.WriteFile(plain+"/.git", []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := c.VerifyContainedPath(ctx, plain, plain+"/.git/objects"); KindOf(err) != RemoteExit {
		t.Fatalf("non-directory component err = %v (kind %v), want a remote refusal", err, KindOf(err))
	}
	// The TERMINAL destination is held to that same rule, and it is the case the
	// host-less walk in internal/sync used to miss: existence alone is not
	// enough, because rsync pointed at a plain file where a directory must be
	// writes through whatever the worker planted there.
	if err := c.VerifyContainedPath(ctx, plain, plain+"/.git"); KindOf(err) != RemoteExit {
		t.Fatalf("non-directory terminal destination err = %v (kind %v), want a remote refusal", err, KindOf(err))
	}
}

// standaloneTerminateArgv is the D-007 standalone argv: the schema options,
// ControlMaster=no and ControlPath=none — never a user master, never the
// guard, which would make this one permitted direct connection impossible.
var standaloneTerminateArgv = argvWith(goldenSchemaArgv,
	"-o", "ControlMaster=no",
	"-o", "ControlPath=none",
	"--", "worker", goldenTerminateCmd)

// PV-T4-001 (D-007): with the master live, group termination is one more
// channel on it, carrying the ordinary bound session argv.
func TestMuxTerminateGroupUsesTheLiveMaster(t *testing.T) {
	f := newBoundFixture(t)
	f.client.Mux.Seal()

	if err := f.client.TerminateGroup(t.Context(), 4242); err != nil {
		t.Fatalf("TerminateGroup() = %v", err)
	}
	got := f.runner.recorded()
	if want := boundSessionArgv(f.dir.SocketPath, goldenTerminateCmd); len(got) != 1 || !slices.Equal(got[0], want) {
		t.Errorf("argv = %q, want exactly one multiplexed invocation %q", got, want)
	}
}

// PV-T4-001 (D-007, FR-040): with the master exited, group termination opens
// the one standalone connection FR-040 permits, and does not replace the
// master even while the binding is unsealed.
func TestMuxTerminateGroupGoesStandaloneWhenTheMasterIsGone(t *testing.T) {
	for _, sealed := range []bool{true, false} {
		t.Run("sealed="+strconv.FormatBool(sealed), func(t *testing.T) {
			f := newBoundFixture(t)
			if sealed {
				f.client.Mux.Seal()
			}
			f.kill(t)

			if err := f.client.TerminateGroup(t.Context(), 4242); err != nil {
				t.Fatalf("TerminateGroup() = %v", err)
			}
			got := f.runner.recorded()
			if len(got) != 1 || !slices.Equal(got[0], standaloneTerminateArgv) {
				t.Errorf("argv = %q, want exactly one standalone invocation %q", got, standaloneTerminateArgv)
			}
			if n := len(f.invocations(t, "master.log")); n != 1 {
				t.Errorf("master invocations = %d, want 1: termination never replaces", n)
			}
			if diags := strings.Join(f.client.Mux.TakeDiagnostics(), "\n"); !strings.Contains(diags, "standalone") {
				t.Errorf("diagnostics = %q, want the standalone connection recorded (ERR-014)", diags)
			}
		})
	}
}

// D-007: a master that dies under the multiplexed termination attempt — the
// attempt's guard turns it into exit 255 — still gets its one standalone
// connection, since termination exists precisely to reach the worker after
// transport loss.
func TestMuxTerminateGroupFallsBackWhenTheMasterDiesUnderIt(t *testing.T) {
	f := newBoundFixture(t)
	f.client.Mux.Seal()
	f.runner.onSession = func(argv []string) int {
		if slices.Contains(argv, "ProxyCommand=false") {
			f.kill(t)
			return sshTransportExit
		}
		return 0
	}

	if err := f.client.TerminateGroup(t.Context(), 4242); err != nil {
		t.Fatalf("TerminateGroup() = %v", err)
	}
	got := f.runner.recorded()
	want := [][]string{boundSessionArgv(f.dir.SocketPath, goldenTerminateCmd), standaloneTerminateArgv}
	if !slices.EqualFunc(got, want, slices.Equal[[]string]) {
		t.Errorf("argv = %q, want the multiplexed attempt then the standalone one %q", got, want)
	}
}
