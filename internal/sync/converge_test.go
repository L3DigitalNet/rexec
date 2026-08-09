package sync

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/L3DigitalNet/remote-execution/internal/exec"
)

// pass scripts one rsync invocation for fakeRunner.
type pass struct {
	stdout string
	code   int
	err    error
}

// fakeRunner replays a scripted sequence of rsync results and records the argv
// of every invocation, so tests can assert both the convergence decisions and
// the arguments those decisions were made with.
type fakeRunner struct {
	passes []pass
	calls  [][]string
}

func (f *fakeRunner) run(_ context.Context, c exec.Cmd) (string, int, error) {
	f.calls = append(f.calls, slices.Clone(c.Argv))
	if len(f.calls) > len(f.passes) {
		return "", 0, errors.New("fakeRunner: unexpected extra rsync invocation")
	}
	p := f.passes[len(f.calls)-1]
	return p.stdout, p.code, p.err
}

func newSyncer(f *fakeRunner, maxPasses int) *Syncer {
	return &Syncer{
		Host:           "worker",
		LocalRoot:      "/repo",
		RemoteWorktree: "/wt",
		Excludes:       []string{".git/"},
		MaxPasses:      maxPasses,
		Stderr:         os.Stderr,
		Run:            f.run,
	}
}

func TestConvergeStableAfterOnePass(t *testing.T) {
	t.Parallel()

	f := &fakeRunner{passes: []pass{{}, {}}}
	got, err := newSyncer(f, 3).Converge(t.Context())
	if err != nil {
		t.Fatalf("Converge: %v", err)
	}
	if got != 2 {
		t.Errorf("passes = %d, want 2 (initial + one clean itemize pass)", got)
	}

	// The initial pass must not be itemized; every later one must be.
	if slices.Contains(f.calls[0], "--itemize-changes") {
		t.Errorf("initial pass must not itemize: %q", f.calls[0])
	}
	if !slices.Contains(f.calls[1], "--itemize-changes") {
		t.Errorf("convergence pass must itemize: %q", f.calls[1])
	}
}

// AC-16: a file that changes during the first pass but then settles must still
// lead to execution, after a subsequent no-change pass.
func TestConvergeStabilizesAfterChurn(t *testing.T) {
	t.Parallel()

	f := &fakeRunner{passes: []pass{
		{},
		{stdout: ">f.st...... src/main.go\n"},
		{stdout: "*deleting   src/old.go\n>f+++++++++ src/new.go\n"},
		{},
	}}
	got, err := newSyncer(f, 3).Converge(t.Context())
	if err != nil {
		t.Fatalf("Converge: %v", err)
	}
	if got != 4 {
		t.Errorf("passes = %d, want 4", got)
	}
}

// AC-17: continuous churn must fail with the spec's message and must not be
// reported as a transport failure.
func TestConvergeUnstableTree(t *testing.T) {
	t.Parallel()

	f := &fakeRunner{passes: []pass{
		{},
		{stdout: ">f.st...... a\n"},
		{stdout: ">f.st...... b\n"},
		{stdout: ">f.st...... c\n"},
	}}
	got, err := newSyncer(f, 3).Converge(t.Context())
	if !errors.Is(err, ErrUnstableTree) {
		t.Fatalf("Converge error = %v, want ErrUnstableTree", err)
	}
	if got != 4 {
		t.Errorf("passes = %d, want 4 (initial + MaxPasses)", got)
	}
	const wantMsg = "local source tree changed continuously during synchronization; remote execution was not started"
	if err.Error() != wantMsg {
		t.Errorf("error text = %q, want %q", err.Error(), wantMsg)
	}
	if _, ok := ExitCode(err); ok {
		t.Error("instability must not be reported as an rsync exit failure")
	}
}

func TestConvergeDefaultsMaxPasses(t *testing.T) {
	t.Parallel()

	churn := pass{stdout: ">f.st...... a\n"}
	f := &fakeRunner{passes: []pass{{}, churn, churn, churn}}
	got, err := newSyncer(f, 0).Converge(t.Context())
	if !errors.Is(err, ErrUnstableTree) {
		t.Fatalf("Converge error = %v, want ErrUnstableTree", err)
	}
	if got != 1+DefaultMaxPasses {
		t.Errorf("passes = %d, want %d", got, 1+DefaultMaxPasses)
	}
}

// A partial transfer that comes with itemized changes (23) or that vanished
// files explain (24) means files moved under rsync: churn to retry, not a
// defect. Both must still converge once the tree settles.
func TestConvergeTreatsPartialTransferAsChurn(t *testing.T) {
	t.Parallel()

	churnPasses := map[int]pass{
		exitPartialTransfer: {stdout: ">f.st...... src/main.go\n", code: exitPartialTransfer},
		exitVanishedSource:  {code: exitVanishedSource},
	}
	for code, churn := range churnPasses {
		f := &fakeRunner{passes: []pass{{}, churn, {}}}
		got, err := newSyncer(f, 3).Converge(t.Context())
		if err != nil {
			t.Fatalf("exit %d: Converge: %v", code, err)
		}
		if got != 3 {
			t.Errorf("exit %d: passes = %d, want 3", code, got)
		}
	}
}

// A standing local defect (an unreadable file, say) makes rsync exit 23 on
// every pass while the tree itself never moves. That must fail as the defect it
// is, not as ErrUnstableTree, whose message would send the developer looking
// for an editor race that is not there (spec §18.2).
func TestConvergePersistentPartialTransferIsADefect(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		convergent pass
	}{
		{
			// Quiescent tree: nothing itemized, yet rsync still failed.
			name:       "no itemized changes",
			convergent: pass{code: exitPartialTransfer},
		},
		{
			// Real churn alongside a standing error: 23 outlives the budget.
			name:       "itemized changes on every pass",
			convergent: pass{stdout: ">f.st...... a\n", code: exitPartialTransfer},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := &fakeRunner{passes: []pass{
				{code: exitPartialTransfer},
				tc.convergent, tc.convergent, tc.convergent,
			}}
			_, err := newSyncer(f, 3).Converge(t.Context())
			if err == nil {
				t.Fatal("Converge = nil error, want a partial-transfer defect")
			}
			if errors.Is(err, ErrUnstableTree) {
				t.Fatalf("err = %v, want a defect rather than ErrUnstableTree", err)
			}
			code, ok := ExitCode(err)
			if !ok || code != exitPartialTransfer {
				t.Fatalf("ExitCode = (%d, %v), want (%d, true)", code, ok, exitPartialTransfer)
			}
			var re *RsyncError
			if !errors.As(err, &re) || !re.Persistent {
				t.Fatalf("err = %v, want *RsyncError with Persistent set", err)
			}
			if !strings.Contains(err.Error(), "permission") {
				t.Errorf("message = %q, want it to name a probable filesystem/permission problem", err.Error())
			}
			if strings.Contains(err.Error(), "changed continuously") {
				t.Errorf("message = %q, must not reuse the churn wording", err.Error())
			}
		})
	}
}

// Transient trouble must still converge: one pass exits 23 with itemized
// changes, the next is clean.
func TestConvergePartialTransferThatClearsConverges(t *testing.T) {
	t.Parallel()

	f := &fakeRunner{passes: []pass{
		{code: exitPartialTransfer},
		{stdout: ">f.st...... a\n", code: exitPartialTransfer},
		{},
	}}
	got, err := newSyncer(f, 3).Converge(t.Context())
	if err != nil {
		t.Fatalf("Converge: %v", err)
	}
	if got != 3 {
		t.Errorf("passes = %d, want 3", got)
	}
}

func TestConvergeInitialPartialTransferIsNotFatal(t *testing.T) {
	t.Parallel()

	f := &fakeRunner{passes: []pass{{code: exitVanishedSource}, {}}}
	if _, err := newSyncer(f, 3).Converge(t.Context()); err != nil {
		t.Fatalf("Converge: %v", err)
	}
}

// Spec §18.2: a genuine rsync failure must surface with its exit code so the
// caller can refuse to hide a defect behind local fallback.
func TestConvergeRsyncFailure(t *testing.T) {
	t.Parallel()

	f := &fakeRunner{passes: []pass{{code: 12}}}
	got, err := newSyncer(f, 3).Converge(t.Context())
	if err == nil {
		t.Fatal("Converge = nil error, want rsync failure")
	}
	if errors.Is(err, ErrUnstableTree) {
		t.Error("transport failure must not be reported as tree instability")
	}
	code, ok := ExitCode(err)
	if !ok || code != 12 {
		t.Errorf("ExitCode = (%d, %v), want (12, true)", code, ok)
	}
	if got != 1 {
		t.Errorf("passes = %d, want 1", got)
	}
}

func TestConvergeFailureDuringConvergencePass(t *testing.T) {
	t.Parallel()

	f := &fakeRunner{passes: []pass{{}, {stdout: ">f a\n"}, {code: 11}}}
	if _, err := newSyncer(f, 3).Converge(t.Context()); err == nil {
		t.Fatal("Converge = nil error, want rsync failure")
	}
}

// A missing local rsync must be distinguishable from a command result.
func TestConvergeStartFailure(t *testing.T) {
	t.Parallel()

	startErr := &exec.StartError{Argv: []string{"rsync"}, Err: errors.New("not found")}
	f := &fakeRunner{passes: []pass{{code: exec.ExitStartFailure, err: startErr}}}
	_, err := newSyncer(f, 3).Converge(t.Context())
	if !exec.IsStartFailure(err) {
		t.Fatalf("Converge error = %v, want a start failure", err)
	}
	if _, ok := ExitCode(err); ok {
		t.Error("a never-started rsync must not be reported as an rsync exit status")
	}
}

func TestConvergeCancellation(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	cancelErr := &exec.CancelError{Argv: []string{"rsync"}, Err: ctx.Err()}
	f := &fakeRunner{passes: []pass{{code: exec.ExitUnknown, err: cancelErr}}}
	if _, err := newSyncer(f, 3).Converge(ctx); !exec.IsCancel(err) {
		t.Fatalf("Converge error = %v, want a cancellation", err)
	}
}

func TestConvergeUsesConfiguredExcludes(t *testing.T) {
	t.Parallel()

	f := &fakeRunner{passes: []pass{{}, {}}}
	s := newSyncer(f, 3)
	s.Excludes = []string{".git/", "secrets/"}
	if _, err := s.Converge(t.Context()); err != nil {
		t.Fatalf("Converge: %v", err)
	}
	for _, call := range f.calls {
		if !slices.Contains(call, "--exclude=.git/") || !slices.Contains(call, "--exclude=secrets/") {
			t.Errorf("every pass must carry the excludes: %q", call)
		}
	}
}

func TestCountItemizedChanges(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		out  string
		want int
	}{
		{name: "empty", out: "", want: 0},
		{name: "only newline", out: "\n", want: 0},
		{name: "blank lines", out: "\n \n\t\n", want: 0},
		{name: "one change", out: ">f+++++++++ a.txt\n", want: 1},
		{name: "no trailing newline", out: ">f+++++++++ a.txt", want: 1},
		{name: "deletion", out: "*deleting   old.txt\n", want: 1},
		{name: "several", out: ">f a\ncd b/\n*deleting c\n", want: 3},
		{name: "path with spaces", out: ">f+++++++++ my file.txt\n", want: 1},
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

func TestRsyncErrorMessage(t *testing.T) {
	t.Parallel()

	err := &RsyncError{Argv: []string{"rsync", "-rlptD"}, Code: 23}
	if !strings.Contains(err.Error(), "23") || !strings.Contains(err.Error(), "rsync -rlptD") {
		t.Errorf("RsyncError.Error() = %q, want exit code and argv", err.Error())
	}
}
