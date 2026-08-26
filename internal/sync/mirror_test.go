package sync

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/L3DigitalNet/remote-execution/internal/exec"
)

// recorder captures what Converge asked the mirror to remove.
type recorder struct {
	roots [][]string
	calls int
	err   error
}

func (r *recorder) remove(_ context.Context, _ string, rels []string) error {
	r.calls++
	r.roots = append(r.roots, slices.Clone(rels))
	return r.err
}

// stuckSyncer is a scripted syncer whose LocalRoot is a real directory, because
// stuck detection is decided by lstat of the itemized paths: the fake rsync
// report and the real local filesystem together are the whole input.
func stuckSyncer(t *testing.T, f *fakeRunner, rm *recorder) *Syncer {
	t.Helper()
	local := t.TempDir()
	writeFile(t, filepath.Join(local, "stuck.txt"), "unchanging\n")
	s := &Syncer{
		Host:           "worker",
		LocalRoot:      local,
		RemoteWorktree: "/srv/rexec/ws/repo",
		MaxPasses:      3,
		Stderr:         os.Stderr,
		Run:            f.run,
	}
	if rm != nil {
		s.RemoveRemote = rm.remove
	}
	return s
}

// Issue #9's shape: rsync itemizes the same path on consecutive passes while
// the local file underneath it never moves. That is the mirror failing to
// accept the file, not the source churning, so recovery removes the worker's
// copy and the transfer then converges.
func TestConvergeRecoversFromAStuckMirrorPath(t *testing.T) {
	t.Parallel()

	stuck := pass{stdout: ">f.st...... stuck.txt\n"}
	f := &fakeRunner{passes: []pass{{}, stuck, stuck, stuck, {}}}
	rm := &recorder{}
	got, err := stuckSyncer(t, f, rm).Converge(t.Context())
	if err != nil {
		t.Fatalf("Converge: %v", err)
	}
	if rm.calls != 1 {
		t.Fatalf("recovery calls = %d, want exactly one per Converge", rm.calls)
	}
	if want := []string{"stuck.txt"}; !slices.Equal(rm.roots[0], want) {
		t.Errorf("removed %q, want %q", rm.roots[0], want)
	}
	// The pass that triggered recovery is refunded, so the developer's budget
	// still buys three real convergence attempts: initial + two stuck passes +
	// the re-transfer + the clean pass.
	if got != 5 {
		t.Errorf("passes = %d, want 5", got)
	}
}

// A path that keeps being itemized while the local file *does* change is
// ordinary churn, so the mirror hook must never see it.
func TestConvergeDoesNotRecoverFromLocalChurn(t *testing.T) {
	t.Parallel()

	f := &fakeRunner{passes: []pass{
		{},
		{stdout: ">f.st...... churn.txt\n"},
		{stdout: ">f.st...... churn.txt\n"},
		{stdout: ">f.st...... churn.txt\n"},
	}}
	rm := &recorder{}
	s := stuckSyncer(t, f, rm)
	churn := filepath.Join(s.LocalRoot, "churn.txt")
	writeFile(t, churn, "1")
	n := 0
	s.Run = func(ctx context.Context, c exec.Cmd) (string, int, error) {
		n++
		writeFile(t, churn, strings.Repeat("x", n))
		return f.run(ctx, c)
	}

	_, err := s.Converge(t.Context())
	if !errors.Is(err, ErrUnstableTree) {
		t.Fatalf("Converge error = %v, want ErrUnstableTree", err)
	}
	if errors.Is(err, ErrMirrorDiverged) {
		t.Error("local churn must not be reported as mirror divergence")
	}
	if rm.calls != 0 {
		t.Errorf("recovery ran for local churn: %q", rm.roots)
	}
}

// When recovery cannot be performed at all — a hosted worker whose caller wired
// no hook — the diagnosis must still be the mirror's, not the tree's, and it
// must tell the reader how to fix it.
func TestConvergeReportsMirrorDivergenceWithoutARemover(t *testing.T) {
	t.Parallel()

	stuck := pass{stdout: ">f.st...... stuck.txt\n"}
	f := &fakeRunner{passes: []pass{{}, stuck, stuck, stuck}}
	_, err := stuckSyncer(t, f, nil).Converge(t.Context())
	if !errors.Is(err, ErrMirrorDiverged) {
		t.Fatalf("Converge error = %v, want ErrMirrorDiverged", err)
	}
	if errors.Is(err, ErrUnstableTree) {
		t.Error("mirror divergence must not also match ErrUnstableTree")
	}
	var me *MirrorError
	if !errors.As(err, &me) {
		t.Fatalf("Converge error = %v, want *MirrorError", err)
	}
	if !slices.Contains(me.Paths, "stuck.txt") {
		t.Errorf("Paths = %q, want the stuck path", me.Paths)
	}
	for _, want := range []string{"stuck.txt", "did not change locally", "rexec clean"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("message = %q, want it to contain %q", err.Error(), want)
		}
	}
}

// A failed removal is terminal: the one repair rexec has did not work, so the
// message names the paths and the underlying failure rather than spending the
// rest of the budget on passes that cannot succeed.
func TestConvergeReportsAFailedRecovery(t *testing.T) {
	t.Parallel()

	stuck := pass{stdout: ">f.st...... stuck.txt\n"}
	f := &fakeRunner{passes: []pass{{}, stuck, stuck}}
	rm := &recorder{err: errors.New("ssh exited 255")}
	_, err := stuckSyncer(t, f, rm).Converge(t.Context())
	if !errors.Is(err, ErrMirrorDiverged) {
		t.Fatalf("Converge error = %v, want ErrMirrorDiverged", err)
	}
	for _, want := range []string{"stuck.txt", "ssh exited 255", "rexec clean"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("message = %q, want it to contain %q", err.Error(), want)
		}
	}
}

// Issue #10 in scripted form: the refusal line is not a change, so it can never
// exhaust the pass budget, but it is a repair target. rsync reports it with
// exit status 0 and no itemized entry, so recovery has to run even though the
// pass looks quiescent.
func TestConvergeRecoversFromAnUndeletableDirectory(t *testing.T) {
	t.Parallel()

	f := &fakeRunner{passes: []pass{
		{},
		{stdout: "cannot delete non-empty directory: pkg\n"},
		{},
	}}
	rm := &recorder{}
	got, err := stuckSyncer(t, f, rm).Converge(t.Context())
	if err != nil {
		t.Fatalf("Converge: %v", err)
	}
	if rm.calls != 1 || !slices.Equal(rm.roots[0], []string{"pkg"}) {
		t.Fatalf("removed %q in %d calls, want one call with [pkg]", rm.roots, rm.calls)
	}
	if got != 3 {
		t.Errorf("passes = %d, want 3 (initial, refusal, clean)", got)
	}
}

// The mirror's own Git context and record directory are never removal targets,
// even if a report somehow names them: with [sync] git_context enabled the
// worker's .git is a materialized directory the remote gates read.
func TestRemovableTargetsRefusesProtectedPaths(t *testing.T) {
	t.Parallel()

	got := removableTargets([]string{
		".git", ".git/objects", ".rexec", ".rexec/history.jsonl",
		".", "", "/etc/passwd", "../escape", "pkg/", "pkg", ".gitignore",
	})
	want := []string{"pkg", ".gitignore"}
	if !slices.Equal(got, want) {
		t.Errorf("removableTargets = %q, want %q", got, want)
	}
}

// Spaces are path bytes all the way through the filter: " dir" and "dir " are
// three distinct mirror entries alongside "dir", and none of them may collapse
// into another on its way to `rm -rf`.
func TestRemovableTargetsPreservesSurroundingSpaces(t *testing.T) {
	t.Parallel()

	got := removableTargets([]string{" dir", "dir ", "dir", "a  b/"})
	want := []string{" dir", "dir ", "dir", "a  b"}
	if !slices.Equal(got, want) {
		t.Errorf("removableTargets = %q, want %q", got, want)
	}
}

// The refusal has to reach the caller as the mirror diagnostic, with nothing
// removed.
func TestConvergeRefusesToRepairAnOversizedDivergence(t *testing.T) {
	t.Parallel()

	var report strings.Builder
	for i := range maxRecoveryRemovals + 1 {
		fmt.Fprintf(&report, "cannot delete non-empty directory: dir/f%03d\n", i)
	}
	f := &fakeRunner{passes: []pass{{}, {stdout: report.String()}}}
	rm := &recorder{}
	_, err := stuckSyncer(t, f, rm).Converge(t.Context())
	if !errors.Is(err, ErrMirrorDiverged) {
		t.Fatalf("Converge error = %v, want ErrMirrorDiverged", err)
	}
	if rm.calls != 0 {
		t.Errorf("removal ran for an oversized divergence: %q", rm.roots)
	}
	msg := err.Error()
	if !strings.Contains(msg, "and 41 more") || !strings.Contains(msg, "rexec clean") {
		t.Errorf("message = %q, want a bounded path list and the clean advice", msg)
	}
}

func TestUndeletablePaths(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		out  string
		want []string
	}{
		{name: "empty", out: ""},
		{
			name: "cannot form",
			out:  "cannot delete non-empty directory: pkg\n",
			want: []string{"pkg"},
		},
		{
			name: "bare form",
			out:  "delete non-empty directory: .claude/worktrees/leg-a\n",
			want: []string{".claude/worktrees/leg-a"},
		},
		{
			name: "several with an itemized entry between them",
			out:  "cannot delete non-empty directory: a\n>f.st...... b\ncannot delete non-empty directory: c\n",
			want: []string{"a", "c"},
		},
		// An itemized path that merely contains the phrase must not become a
		// removal target: recovery deletes what this returns.
		{name: "itemized path containing the phrase", out: ">f+++++++++ docs/cannot delete non-empty directory: x\n"},
		{name: "no path", out: "cannot delete non-empty directory: \n"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := UndeletablePaths(tc.out); !slices.Equal(got, tc.want) {
				t.Errorf("UndeletablePaths(%q) = %q, want %q", tc.out, got, tc.want)
			}
		})
	}
}

// The counting rule is the difference between issue #10 converging and burning
// the whole budget: free-text lines are not changes.
func TestCountItemizedChangesIgnoresFreeTextLines(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		out  string
		want int
	}{
		{name: "refusal alone", out: "cannot delete non-empty directory: pkg\n", want: 0},
		{name: "bare refusal alone", out: "delete non-empty directory: pkg\n", want: 0},
		{name: "rsync diagnostic", out: "rsync: some message\n", want: 0},
		{
			name: "refusals mixed with one real change",
			out:  "cannot delete non-empty directory: pkg\n>f.st...... a\ncannot delete non-empty directory: q\n",
			want: 1,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := CountItemizedChanges(tc.out); got != tc.want {
				t.Errorf("CountItemizedChanges(%q) = %d, want %d", tc.out, got, tc.want)
			}
		})
	}
}

// Local mode with no hook removes the paths itself, under the same containment
// check the remote script applies.
func TestRemoveFromMirrorLocalMode(t *testing.T) {
	t.Parallel()

	mirror := t.TempDir()
	writeFile(t, filepath.Join(mirror, "pkg", "cache", "x"), "x")
	writeFile(t, filepath.Join(mirror, "keep.txt"), "keep")

	s := &Syncer{LocalRoot: t.TempDir(), RemoteWorktree: mirror}
	if err := s.removeFromMirror(t.Context(), []string{"pkg"}); err != nil {
		t.Fatalf("removeFromMirror: %v", err)
	}
	mustNotExist(t, filepath.Join(mirror, "pkg"))
	mustExist(t, filepath.Join(mirror, "keep.txt"))

	if err := s.removeFromMirror(t.Context(), []string{"../escape"}); err == nil {
		t.Error("removeFromMirror accepted a path outside the mirror root")
	}
}

// The exclusion list means the mirror should never hold these paths at all, but
// recovery is the one place rexec turns parsed program output into `rm -rf`, so
// the refusal is asserted end to end rather than only on the filter helper.
//
// The run must also fail. A worker that cannot delete its materialized `.git`
// is a mirror rexec cannot reconcile, and the pass carrying that refusal
// itemizes nothing, so accepting its quiescence would start the remote command
// against a Git context known to be inconsistent (FR-027).
func TestConvergeNeverAsksTheRemoverForGitOrRecordPaths(t *testing.T) {
	t.Parallel()

	f := &fakeRunner{passes: []pass{
		{},
		{stdout: "cannot delete non-empty directory: .git\ncannot delete non-empty directory: .rexec\n"},
	}}
	rm := &recorder{}
	_, err := stuckSyncer(t, f, rm).Converge(t.Context())
	if !errors.Is(err, ErrMirrorDiverged) {
		t.Fatalf("Converge error = %v, want ErrMirrorDiverged", err)
	}
	if rm.calls != 0 {
		t.Errorf("remover was asked for %q; .git and .rexec are never removal targets", rm.roots)
	}
	for _, want := range []string{".git", ".rexec", "rexec clean"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("message = %q, want it to name %q", err.Error(), want)
		}
	}
}

// Finding 1's boundary: a mirror path whose *ancestor* is a symlink out of the
// mirror must not be followed. The lexical containment check cannot see it, so
// removal goes through os.Root and the kernel refuses the traversal.
func TestRemoveFromMirrorRefusesAnAncestorSymlinkEscape(t *testing.T) {
	t.Parallel()

	outside := t.TempDir()
	writeFile(t, filepath.Join(outside, "subdir", "precious.txt"), "not ours to delete")
	mirror := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(mirror, "link")); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	s := &Syncer{LocalRoot: t.TempDir(), RemoteWorktree: mirror}
	if err := s.removeFromMirror(t.Context(), []string{"link/subdir"}); err == nil {
		t.Error("removeFromMirror followed a symlinked ancestor out of the mirror")
	}
	mustExist(t, filepath.Join(outside, "subdir", "precious.txt"))

	// The symlink itself is inside the mirror and is removed as the link it is,
	// without touching what it points at.
	if err := s.removeFromMirror(t.Context(), []string{"link"}); err != nil {
		t.Fatalf("removeFromMirror(link): %v", err)
	}
	mustNotExist(t, filepath.Join(mirror, "link"))
	mustExist(t, filepath.Join(outside, "subdir", "precious.txt"))
}

// The nested-worktree purge runs before the first transfer, so in local mode
// the mirror may not exist yet. That is nothing to remove, not a failure.
func TestRemoveFromMirrorToleratesAnAbsentMirror(t *testing.T) {
	t.Parallel()

	s := &Syncer{LocalRoot: t.TempDir(), RemoteWorktree: filepath.Join(t.TempDir(), "worktree")}
	if err := s.removeFromMirror(t.Context(), []string{"pkg"}); err != nil {
		t.Errorf("removeFromMirror on an absent mirror: %v", err)
	}
}

// EC-015 is literal about what it counts: more than 50 *stuck* paths means no
// removal. Filtering first would have let a divergence of any size order a
// removal as long as enough of it was protected.
func TestConvergeAppliesTheBoundBeforeEligibilityFiltering(t *testing.T) {
	t.Parallel()

	var report strings.Builder
	// One removable path, the rest protected: after filtering this is a
	// one-path repair, before filtering it is a wedged mirror.
	fmt.Fprintf(&report, "cannot delete non-empty directory: pkg\n")
	for i := range maxRecoveryRemovals {
		fmt.Fprintf(&report, "cannot delete non-empty directory: .git/objects/pack/f%03d\n", i)
	}
	f := &fakeRunner{passes: []pass{{}, {stdout: report.String()}}}
	rm := &recorder{}
	_, err := stuckSyncer(t, f, rm).Converge(t.Context())
	if !errors.Is(err, ErrMirrorDiverged) {
		t.Fatalf("Converge error = %v, want ErrMirrorDiverged", err)
	}
	if rm.calls != 0 {
		t.Errorf("removal ran for %d stuck paths: %q", maxRecoveryRemovals+1, rm.roots)
	}
}

// Recovery removes the path rsync named, byte for byte. Trimming would send the
// `rm -rf` at a neighbouring path that is a legitimate part of the mirror, so
// the assertion runs end to end into the remover rather than on the parser.
func TestConvergeRemovesSpacedPathsExactly(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		out  string
		want string
	}{
		{name: "leading space", out: "cannot delete non-empty directory:  pkg\n", want: " pkg"},
		{name: "trailing space", out: "cannot delete non-empty directory: pkg \n", want: "pkg "},
		{name: "repeated interior spaces", out: "cannot delete non-empty directory: a  b\n", want: "a  b"},
		{name: "leading and trailing", out: "cannot delete non-empty directory:  pkg  \n", want: " pkg  "},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := &fakeRunner{passes: []pass{{}, {stdout: tc.out}, {}}}
			rm := &recorder{}
			if _, err := stuckSyncer(t, f, rm).Converge(t.Context()); err != nil {
				t.Fatalf("Converge: %v", err)
			}
			if rm.calls != 1 || !slices.Equal(rm.roots[0], []string{tc.want}) {
				t.Fatalf("removed %q in %d calls, want one call with [%q]", rm.roots, rm.calls, tc.want)
			}
		})
	}
}

// The itemized half of the same guarantee: a stuck entry for " stuck.txt" must
// never be answered by removing "stuck.txt", which is a real local file here.
func TestConvergeRemovesTheSpacedItemizedPathNotItsNeighbour(t *testing.T) {
	t.Parallel()

	// The flag field is padded to eleven characters and the twelfth byte is the
	// separator, so the thirteenth begins the path — here a space that belongs
	// to the filename.
	spaced := pass{stdout: ">f.st......  stuck.txt\n"}
	f := &fakeRunner{passes: []pass{{}, spaced, spaced, {}}}
	rm := &recorder{}
	s := stuckSyncer(t, f, rm)
	writeFile(t, filepath.Join(s.LocalRoot, " stuck.txt"), "unchanging\n")
	if _, err := s.Converge(t.Context()); err != nil {
		t.Fatalf("Converge: %v", err)
	}
	if rm.calls != 1 || !slices.Equal(rm.roots[0], []string{" stuck.txt"}) {
		t.Fatalf("removed %q in %d calls, want one call with [\" stuck.txt\"]", rm.roots, rm.calls)
	}
}

// Pass accounting (FR-027, EC-016 through EC-018, D-013).
//
// The counts below are Converge's return value, which includes the unitemized
// bulk pass. The spec numbers the ordinary passes from the first *itemized*
// one, so its "four passes" is five here: initial + three ordinary + the
// granted post-recovery pass.

// EC-016, the converging half: detection on the penultimate ordinary pass, and
// ordinary pass 3 then itemizes nothing. The grant is never spent, so the run
// ends one pass earlier than the budget-plus-grant maximum.
func TestConvergeRecoveryOnThePenultimatePassConvergesWithoutTheGrant(t *testing.T) {
	t.Parallel()

	stuck := pass{stdout: ">f.st...... stuck.txt\n"}
	f := &fakeRunner{passes: []pass{{}, stuck, stuck, {}}}
	rm := &recorder{}
	got, err := stuckSyncer(t, f, rm).Converge(t.Context())
	if err != nil {
		t.Fatalf("Converge: %v", err)
	}
	if got != 4 {
		t.Errorf("passes = %d, want 4 (initial, two stuck passes, one clean ordinary pass)", got)
	}
	if rm.calls != 1 {
		t.Errorf("recovery calls = %d, want exactly one", rm.calls)
	}
	if len(f.calls) != 4 {
		t.Errorf("rsync invocations = %d, want 4: the granted pass must not run once the tree is quiescent", len(f.calls))
	}
}

// EC-016, the failing half: a path that is re-itemized after the removal too.
// The removal is attempted exactly once whatever the later passes report, and
// the run ends after the granted pass — spec pass 4 — rather than continuing to
// spend budget it no longer has.
func TestConvergePermanentlyStuckPathFailsAfterTheExactPassCount(t *testing.T) {
	t.Parallel()

	stuck := pass{stdout: ">f.st...... stuck.txt\n"}
	f := &fakeRunner{passes: []pass{{}, stuck, stuck, stuck, stuck}}
	rm := &recorder{}
	got, err := stuckSyncer(t, f, rm).Converge(t.Context())
	if !errors.Is(err, ErrMirrorDiverged) {
		t.Fatalf("Converge error = %v, want ErrMirrorDiverged", err)
	}
	if got != 5 {
		t.Errorf("passes = %d, want 5 (initial + three ordinary + the granted pass)", got)
	}
	if rm.calls != 1 {
		t.Errorf("recovery calls = %d, want exactly one per invocation", rm.calls)
	}
	if !strings.Contains(err.Error(), "stuck.txt") {
		t.Errorf("message = %q, want it to name the stuck path", err.Error())
	}
}

// EC-017: the evidence first exists on the final ordinary pass. Being late is
// not a reason to skip the removal, and the granted pass then decides alone —
// here it converges, which is the issue #10 orphan whose local counterpart is
// already gone.
func TestConvergeRecoversWhenDetectedOnTheFinalOrdinaryPass(t *testing.T) {
	t.Parallel()

	stuck := pass{stdout: ">f.st...... stuck.txt\n"}
	f := &fakeRunner{passes: []pass{
		{},
		{stdout: ">f.st...... other.txt\n"},
		stuck,
		stuck,
		{},
	}}
	rm := &recorder{}
	got, err := stuckSyncer(t, f, rm).Converge(t.Context())
	if err != nil {
		t.Fatalf("Converge: %v", err)
	}
	if got != 5 {
		t.Errorf("passes = %d, want 5 (the granted pass is the only one left after a final-pass detection)", got)
	}
	if rm.calls != 1 || !slices.Equal(rm.roots[0], []string{"stuck.txt"}) {
		t.Fatalf("removed %q in %d calls, want one call with [stuck.txt]", rm.roots, rm.calls)
	}
}

// EC-017, the other outcome: the removed path still exists locally and is
// re-sent, so the granted pass itemizes and the invocation fails. Success is
// never inferred from the exhausted budget (D-013).
func TestConvergeFailsWhenTheGrantedPassStillItemizes(t *testing.T) {
	t.Parallel()

	stuck := pass{stdout: ">f.st...... stuck.txt\n"}
	f := &fakeRunner{passes: []pass{
		{},
		{stdout: ">f.st...... other.txt\n"},
		stuck,
		stuck,
		stuck,
	}}
	rm := &recorder{}
	got, err := stuckSyncer(t, f, rm).Converge(t.Context())
	if !errors.Is(err, ErrMirrorDiverged) {
		t.Fatalf("Converge error = %v, want ErrMirrorDiverged", err)
	}
	if got != 5 {
		t.Errorf("passes = %d, want 5", got)
	}
	if rm.calls != 1 {
		t.Errorf("recovery calls = %d, want exactly one", rm.calls)
	}
}

// EC-018: at max_passes = 1 there is no ordinary pass left after detection, so
// the grant is the whole of the repair's chance to be observed. An undeletable
// path is identifiable on pass 1 because it needs no consecutive-pass evidence.
func TestConvergeRecoversAtTheMinimumPassBudget(t *testing.T) {
	t.Parallel()

	f := &fakeRunner{passes: []pass{
		{},
		{stdout: "cannot delete non-empty directory: pkg\n"},
		{},
	}}
	rm := &recorder{}
	s := stuckSyncer(t, f, rm)
	s.MaxPasses = 1
	got, err := s.Converge(t.Context())
	if err != nil {
		t.Fatalf("Converge: %v", err)
	}
	if got != 3 {
		t.Errorf("passes = %d, want 3 (initial, the refusal pass, the granted pass)", got)
	}
	if rm.calls != 1 || !slices.Equal(rm.roots[0], []string{"pkg"}) {
		t.Fatalf("removed %q in %d calls, want one call with [pkg]", rm.roots, rm.calls)
	}
}

// The other half of EC-018: a re-sent path can never be classified as stuck at
// max_passes = 1, because consecutive-pass evidence cannot exist. A repository
// that sets 1 forfeits that class of self-repair and gets the ordinary
// working-tree diagnostic instead.
func TestConvergeAtTheMinimumBudgetNeverClassifiesAResentPathAsStuck(t *testing.T) {
	t.Parallel()

	f := &fakeRunner{passes: []pass{{}, {stdout: ">f.st...... stuck.txt\n"}}}
	rm := &recorder{}
	s := stuckSyncer(t, f, rm)
	s.MaxPasses = 1
	_, err := s.Converge(t.Context())
	if !errors.Is(err, ErrUnstableTree) {
		t.Fatalf("Converge error = %v, want ErrUnstableTree", err)
	}
	if rm.calls != 0 {
		t.Errorf("recovery ran without consecutive-pass evidence: %q", rm.roots)
	}
}
