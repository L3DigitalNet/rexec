package main

// Progress reports only approved aggregate fields. Callers must pause before
// command output; a generic writer cannot be interrupted, so lifecycle methods
// may wait for stderr while numeric observations never wait for output.
import (
	"context"
	"fmt"
	"io"
	"sync"
	"time"
)

const progressInterval = 5 * time.Second

type progressTimer struct {
	ticks <-chan time.Time
	stop  func()
}

type progressReporter struct {
	lifecycle         sync.Mutex
	output            sync.Mutex
	mu                sync.Mutex
	dst               io.Writer
	canceled          <-chan struct{}
	now               func() time.Time
	timer             func() progressTimer
	stop              chan struct{}
	joined            chan struct{}
	closed            bool
	disabled          bool
	active            bool
	name              string
	pass              uint64
	bytes             uint64
	previous          uint64
	phaseOnlyMode     bool
	hasBytes          bool
	capabilityNoticed bool
	started           time.Time
	advanced          time.Time
}

func newProgressReporter(ctx context.Context, dst io.Writer, enabled bool) *progressReporter {
	if !enabled || dst == nil {
		return nil
	}
	return newProgressReporterWithClock(ctx, dst, time.Now, func() progressTimer {
		ticker := time.NewTicker(progressInterval)
		return progressTimer{ticks: ticker.C, stop: ticker.Stop}
	})
}

func newProgressReporterWithClock(ctx context.Context, dst io.Writer, now func() time.Time, timer func() progressTimer) *progressReporter {
	return &progressReporter{dst: dst, canceled: ctx.Done(), now: now, timer: timer}
}

func validProgressPhase(name string) bool {
	switch name {
	case "compatibility", "tool-convergence", "workspace-lock", "worker-exclusion", "mirror-preparation", "mirror-transfer", "mirror-verification", "mirror-recovery", "git-context-preparation", "git-context-transfer", "git-context-proof", "artifact-pull":
		return true
	default:
		return false
	}
}

// phase starts a fresh aggregate scope, including after pause for artifact pull.
// Unknown labels are ignored rather than copied into diagnostic output.
func (p *progressReporter) phase(name string) {
	if p == nil || !validProgressPhase(name) {
		return
	}
	p.lifecycle.Lock()
	defer p.lifecycle.Unlock()
	if p.closed {
		return
	}
	p.stopTimer()
	p.finish()
	p.mu.Lock()
	if p.disabled {
		p.mu.Unlock()
		return
	}
	now := p.now()
	p.active, p.name = true, name
	p.pass++
	p.bytes, p.previous, p.phaseOnlyMode, p.hasBytes = 0, 0, false, false
	p.started, p.advanced = now, now
	p.mu.Unlock()
	p.emit("start", now)
	p.startTimer()
}

// observeBytes accepts the cumulative processed byte count for the current pass.
// Repeated or lower counts cannot imply new transfer progress.
func (p *progressReporter) observeBytes(bytes uint64) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.active || p.disabled || p.phaseOnlyMode {
		return
	}
	p.hasBytes = true
	if bytes > p.bytes {
		p.bytes, p.advanced = bytes, p.now()
	}
}

func (p *progressReporter) phaseOnly() {
	if p == nil {
		return
	}
	p.lifecycle.Lock()
	defer p.lifecycle.Unlock()
	p.mu.Lock()
	notice := p.active && !p.capabilityNoticed && !p.disabled
	if p.active {
		p.phaseOnlyMode = true
	}
	if notice {
		p.capabilityNoticed = true
	}
	p.mu.Unlock()
	if notice {
		p.emit("capability", p.now())
	}
}

// pause joins the timer before the boundary: command execution may start after
// this event, but the reporter cannot prove that the command actually started.
func (p *progressReporter) pause() {
	if p == nil {
		return
	}
	p.lifecycle.Lock()
	defer p.lifecycle.Unlock()
	if p.closed {
		return
	}
	p.stopTimer()
	p.finish()
	p.write("rexec: progress event=boundary phase=command-execution-starting may_start=true\n")
}

func (p *progressReporter) close() {
	if p == nil {
		return
	}
	p.lifecycle.Lock()
	defer p.lifecycle.Unlock()
	if p.closed {
		return
	}
	p.closed = true
	p.stopTimer()
	p.finish()
}

func (p *progressReporter) startTimer() {
	p.mu.Lock()
	disabled := p.disabled
	p.mu.Unlock()
	if disabled {
		return
	}
	timer := p.timer()
	p.stop, p.joined = make(chan struct{}), make(chan struct{})
	stop, joined := p.stop, p.joined
	go func() {
		defer close(joined)
		defer timer.stop()
		for {
			select {
			case <-stop:
				return
			case <-p.canceled:
				return
			case now := <-timer.ticks:
				// Prefer shutdown when a tick and cancellation become ready together.
				select {
				case <-stop:
					return
				case <-p.canceled:
					return
				default:
				}
				p.emit("update", now)
				p.mu.Lock()
				disabled := p.disabled
				p.mu.Unlock()
				if disabled {
					return
				}
			}
		}
	}()
}

func (p *progressReporter) stopTimer() {
	if p.stop == nil {
		return
	}
	close(p.stop)
	<-p.joined
	p.stop, p.joined = nil, nil
}

func (p *progressReporter) finish() {
	p.emit("final", p.now())
	p.mu.Lock()
	p.active = false
	p.mu.Unlock()
}

func (p *progressReporter) emit(event string, now time.Time) {
	p.mu.Lock()
	if !p.active || p.disabled {
		p.mu.Unlock()
		return
	}
	processed, since, status := fmt.Sprintf("%d", p.bytes), max(time.Duration(0), now.Sub(p.advanced)).Round(time.Second).String(), "no-new-transfer-progress-observed"
	if !p.hasBytes || p.phaseOnlyMode {
		processed, since = "unknown", "unknown"
		if p.phaseOnlyMode {
			status = "transfer-progress-unavailable"
		}
	} else if p.bytes > p.previous {
		status = "transfer-progress-observed"
	}
	p.previous = p.bytes
	line := fmt.Sprintf("rexec: progress event=%s phase=%s pass=%d elapsed=%s processed_bytes=%s since_progress=%s status=%s\n", event, p.name, p.pass, max(time.Duration(0), now.Sub(p.started)).Round(time.Second), processed, since, status)
	p.mu.Unlock()
	p.write(line)
}

func (p *progressReporter) write(line string) {
	p.output.Lock()
	defer p.output.Unlock()
	p.mu.Lock()
	disabled := p.disabled
	p.mu.Unlock()
	if disabled {
		return
	}
	if n, err := io.WriteString(p.dst, line); err != nil || n != len(line) {
		// Diagnostics are optional: sink failure disables them without changing the
		// execution result. No retry queue can grow behind a slow or failing sink.
		p.mu.Lock()
		p.disabled = true
		p.mu.Unlock()
	}
}
