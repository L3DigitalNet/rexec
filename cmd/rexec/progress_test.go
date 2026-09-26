package main

// Manual ticks make cadence and shutdown proofs independent of wall-clock
// scheduling. The only real-time deadlines guard against deadlocked tests.
import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"
)

type progressSink struct {
	mu      sync.Mutex
	lines   []string
	written chan struct{}
	block   <-chan struct{}
	entered chan struct{}
	err     error
}

func (s *progressSink) Write(data []byte) (int, error) {
	if s.entered != nil {
		select {
		case s.entered <- struct{}{}:
		default:
		}
	}
	if s.block != nil {
		<-s.block
	}
	s.mu.Lock()
	s.lines = append(s.lines, string(data))
	s.mu.Unlock()
	if s.written != nil {
		s.written <- struct{}{}
	}
	if s.err != nil {
		return 0, s.err
	}
	return len(data), nil
}

func (s *progressSink) output() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Join(s.lines, "")
}

func progressWait(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("progress operation did not finish within 3s")
	}
}

func progressFixture(t *testing.T, ctx context.Context, sink io.Writer) (*progressReporter, chan time.Time) {
	t.Helper()
	ticks := make(chan time.Time)
	origin := time.Unix(0, 0)
	p := newProgressReporterWithClock(ctx, sink, func() time.Time { return origin }, func() progressTimer {
		return progressTimer{ticks: ticks, stop: func() {}}
	})
	t.Cleanup(p.close)
	return p, ticks
}

func TestProgressCoalescesAndBoundsCadence(t *testing.T) {
	sink := &progressSink{written: make(chan struct{}, 1)}
	p, ticks := progressFixture(t, context.Background(), sink)
	p.phase("mirror-transfer")
	progressWait(t, sink.written)
	for i := uint64(1); i <= 10000; i++ {
		p.observeBytes(i)
	}
	if got := strings.Count(sink.output(), "\n"); got != 1 {
		t.Fatalf("10000 observations: got %d lines, want 1", got)
	}
	ticks <- time.Unix(5, 0)
	progressWait(t, sink.written)
	ticks <- time.Unix(10, 0)
	progressWait(t, sink.written)
	p.close()
	progressWait(t, sink.written)
	got := sink.output()
	for _, want := range []string{"processed_bytes=10000", "elapsed=5s", "since_progress=10s status=no-new-transfer-progress-observed", "event=final"} {
		if !strings.Contains(got, want) {
			t.Errorf("output got %q, want substring %q", got, want)
		}
	}
	if got := strings.Count(got, "\n"); got != 4 {
		t.Fatalf("cadence output got %d lines, want 4", got)
	}
}

func TestProgressPrivacyAndPhaseOnly(t *testing.T) {
	sink := &progressSink{}
	p, _ := progressFixture(t, context.Background(), sink)
	p.phase("private/path PASSWORD=secret --argument")
	if got := sink.output(); got != "" {
		t.Fatalf("invalid phase output got %q, want empty", got)
	}
	p.phase("mirror-transfer")
	p.observeBytes(20)
	p.phaseOnly()
	p.observeBytes(999)
	p.close()
	got := sink.output()
	if !strings.Contains(got, "processed_bytes=unknown since_progress=unknown") {
		t.Fatalf("phase-only output got %q, want unknown metrics", got)
	}
	for _, forbidden := range []string{"private", "PASSWORD", "secret", "--argument", "999", "%", "rate=", "total="} {
		if strings.Contains(got, forbidden) {
			t.Errorf("output got %q, contains forbidden %q", got, forbidden)
		}
	}
	if strings.Count(got, "event=start") != 1 {
		t.Fatalf("phaseOnly restarted phase: %q", got)
	}
}

func TestProgressPauseAndRestart(t *testing.T) {
	sink := &progressSink{}
	p, ticks := progressFixture(t, context.Background(), sink)
	p.phase("mirror-transfer")
	p.observeBytes(40)
	p.pause()
	boundary := sink.output()
	if !strings.HasSuffix(boundary, "phase=command-execution-starting may_start=true\n") {
		t.Fatalf("pause output got %q, want boundary last", boundary)
	}
	select {
	case ticks <- time.Unix(10, 0):
		t.Fatal("paused timer still receives ticks")
	default:
	}
	p.observeBytes(90)
	if got := sink.output(); got != boundary {
		t.Fatalf("paused output got %q, want %q", got, boundary)
	}
	p.phase("artifact-pull")
	p.close()
	final := sink.output()
	p.close()
	p.phase("mirror-recovery")
	if got := sink.output(); got != final {
		t.Fatalf("closed reporter wrote output: got %q, want %q", got, final)
	}
	if !strings.Contains(final, "phase=artifact-pull pass=2 elapsed=0s processed_bytes=unknown") {
		t.Fatalf("restart output got %q, want reset counters and next pass", final)
	}
}

func TestProgressFailureDisablesSink(t *testing.T) {
	sink := &progressSink{err: errors.New("private sink failure")}
	p, _ := progressFixture(t, context.Background(), sink)
	p.phase("mirror-transfer")
	p.observeBytes(200)
	p.phase("mirror-recovery")
	p.pause()
	p.close()
	if got := strings.Count(sink.output(), "\n"); got != 1 {
		t.Fatalf("failing sink got %d writes, want 1", got)
	}
	if strings.Contains(sink.output(), "private") {
		t.Fatal("sink error leaked")
	}
}

func TestProgressSlowSinkDoesNotBlockObservations(t *testing.T) {
	release := make(chan struct{})
	sink := &progressSink{}
	p, ticks := progressFixture(t, context.Background(), sink)
	p.phase("mirror-transfer")
	sink.block = release
	sink.entered = make(chan struct{}, 1)
	ticks <- time.Unix(5, 0)
	progressWait(t, sink.entered)
	observed := make(chan struct{})
	go func() {
		for i := uint64(1); i <= 10000; i++ {
			p.observeBytes(i)
		}
		close(observed)
	}()
	progressWait(t, observed)
	paused := make(chan struct{})
	go func() { p.pause(); close(paused) }()
	select {
	case <-paused:
		t.Fatal("pause returned while sink write was blocked")
	default:
	}
	close(release)
	progressWait(t, paused)
	got := sink.output()
	if strings.Count(got, "\n") != 4 || !strings.Contains(got, "processed_bytes=10000") {
		t.Fatalf("bounded slow sink output got %q, want start/update/final/boundary and aggregate", got)
	}
}

func TestProgressCancellationJoinsTimer(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	sink := &progressSink{}
	p, _ := progressFixture(t, ctx, sink)
	p.phase("workspace-lock")
	cancel()
	progressWait(t, p.joined)
	p.close()
	if got := strings.Count(sink.output(), "\n"); got != 2 {
		t.Fatalf("cancellation output got %d lines, want start/final", got)
	}
}

func TestProgressNilSafe(t *testing.T) {
	p := newProgressReporter(context.Background(), io.Discard, false)
	if p != nil {
		t.Fatal("disabled reporter is not nil")
	}
	p.phase("mirror-transfer")
	p.observeBytes(3)
	p.phaseOnly()
	p.pause()
	p.close()
}

func TestProgressUnknownZeroAndNoAdvance(t *testing.T) {
	sink := &progressSink{written: make(chan struct{}, 1)}
	p, ticks := progressFixture(t, context.Background(), sink)
	p.phase("mirror-transfer")
	progressWait(t, sink.written)
	if got := sink.output(); !strings.Contains(got, "processed_bytes=unknown since_progress=unknown") {
		t.Fatalf("initial output got %q, want unknown metrics", got)
	}
	p.observeBytes(0)
	ticks <- time.Unix(5, 0)
	progressWait(t, sink.written)
	if got := sink.output(); !strings.Contains(got, "processed_bytes=0 since_progress=5s status=no-new-transfer-progress-observed") {
		t.Fatalf("observed zero output got %q, want known zero without advance", got)
	}
	p.observeBytes(30)
	p.observeBytes(10)
	ticks <- time.Unix(10, 0)
	progressWait(t, sink.written)
	if got := sink.output(); !strings.Contains(got, "processed_bytes=30 since_progress=10s status=transfer-progress-observed") {
		t.Fatalf("lower count output got %q, want monotonic count 30", got)
	}
	p.close()
	progressWait(t, sink.written)
}

func TestProgressCapabilityNoticeOnce(t *testing.T) {
	sink := &progressSink{}
	p, _ := progressFixture(t, context.Background(), sink)
	p.phase("mirror-transfer")
	p.phaseOnly()
	p.phaseOnly()
	p.phase("mirror-recovery")
	p.phaseOnly()
	p.close()
	got := sink.output()
	if strings.Count(got, "event=capability") != 1 || !strings.Contains(got, "status=transfer-progress-unavailable") {
		t.Fatalf("fallback output got %q, want one capability notice and unavailable status", got)
	}
}
