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

	got, ok := removableTargets([]string{
		".git", ".git/objects", ".rexec", ".rexec/history.jsonl",
		".", "", "/etc/passwd", "../escape", "pkg/", "pkg", ".gitignore",
	})
	want := []string{"pkg", ".gitignore"}
	if !ok || !slices.Equal(got, want) {
		t.Errorf("removableTargets = %q (ok %v), want %q", got, ok, want)
	}
}

// Over the bound the answer is "remove nothing", not "remove the first fifty":
// a truncated rm -rf list is a large destructive operation that still leaves
// the mirror broken (FR-026, D-012).
func TestRemovableTargetsRefusesAnOversizedList(t *testing.T) {
	t.Parallel()

	var many []string
	for i := range maxRecoveryRemovals + 1 {
		many = append(many, fmt.Sprintf("dir/f%03d", i))
	}
	got, ok := removableTargets(many)
	if ok || got != nil {
		t.Errorf("removableTargets = %q (ok %v), want no targets and a refusal", got, ok)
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
func TestConvergeNeverAsksTheRemoverForGitOrRecordPaths(t *testing.T) {
	t.Parallel()

	f := &fakeRunner{passes: []pass{
		{},
		{stdout: "cannot delete non-empty directory: .git\ncannot delete non-empty directory: .rexec\n"},
	}}
	rm := &recorder{}
	if _, err := stuckSyncer(t, f, rm).Converge(t.Context()); err != nil {
		t.Fatalf("Converge: %v", err)
	}
	if rm.calls != 0 {
		t.Errorf("remover was asked for %q; .git and .rexec are never removal targets", rm.roots)
	}
}
