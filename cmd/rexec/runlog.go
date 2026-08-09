package main

import (
	"log/slog"
	"os"
	"time"

	"github.com/L3DigitalNet/remote-execution/internal/runlog"
)

// runRecorder accumulates one invocation's history record and owns the
// repository-local log for the duration of the run.
//
// It is best-effort by construction: every method tolerates a nil receiver and a
// nil logger, and no failure it encounters is ever returned to the pipeline.
// Logging exists to explain a run afterwards; a run that failed because its log
// could not be written would be indefensible.
//
// The recorder is attached after workspace discovery, because the log lives at
// the repository root and nothing before discovery knows where that is. The few
// diagnostics emitted before attachment (workspace discovery itself) therefore
// reach the terminal but not last-run.log, which is why cmdRun re-states the
// run's identity immediately after attaching.
type runRecorder struct {
	logger *runlog.Logger
	file   *os.File
	rec    runlog.Record

	// restore puts the previous slog default back when the run ends, so a test
	// (or any second call to run) does not inherit a handler writing to a closed
	// file.
	restore func()
}

// newRunRecorder prepares logging for one run. It never fails: when logging is
// disabled or unavailable it returns a recorder that quietly does nothing, and
// the reason is logged at info level for -v.
func newRunRecorder(a *app, inv invocation, argv []string) *runRecorder {
	r := &runRecorder{rec: runlog.Record{
		Version:     version,
		WorkspaceID: a.id,
		Host:        a.cfg.Host,
		// A run is a remote attempt unless something diverts it; the local
		// branches below say so explicitly. Recording the attempted location
		// keeps a failed remote run distinguishable from a local one.
		Mode:      runlog.ModeRemote,
		Argv:      argv,
		RelDir:    a.ws.RelDir,
		Artifacts: inv.opts.pull,
	}}

	if !a.cfg.Logging.Enabled {
		// Nothing is created: a user who turned logging off must find no
		// .rexec directory at all.
		return r
	}

	logger, err := runlog.New(a.ws.Root, a.cfg.Logging.HistoryMaxBytes)
	if err != nil {
		slog.Info("execution log unavailable", "error", err)
		return r
	}
	r.logger = logger
	r.attachLastRun(inv)
	return r
}

// attachLastRun tees diagnostics into last-run.log at debug level while the
// terminal keeps whatever level -v selected.
//
// The file always gets debug records regardless of verbosity: its whole purpose
// is to answer "what happened on that run" after the fact, when re-running with
// -vv is no longer possible.
func (r *runRecorder) attachLastRun(inv invocation) {
	file, err := r.logger.OpenLastRun()
	if err != nil {
		slog.Info("run log unavailable", "error", err)
		return
	}
	r.file = file

	previous := slog.Default()
	r.restore = func() { slog.SetDefault(previous) }
	slog.SetDefault(slog.New(runlog.NewMultiHandler(
		newLogHandler(os.Stderr, inv.opts.logLevel()),
		newLogHandler(file, slog.LevelDebug),
	)))
}

// close releases the run log. It is safe to call on a recorder that never
// attached one.
func (r *runRecorder) close() {
	if r == nil {
		return
	}
	if r.restore != nil {
		r.restore()
		r.restore = nil
	}
	if r.file != nil {
		_ = r.file.Close()
		r.file = nil
	}
}

// setMode records where the command actually ran.
func (r *runRecorder) setMode(mode string) {
	if r == nil {
		return
	}
	r.rec.Mode = mode
	if mode == runlog.ModeLocal {
		// A --local run never selects a host, so naming one in the record would
		// suggest a remote decision that was never made.
		r.rec.Host = ""
	}
}

// observeSync records the convergence result.
func (r *runRecorder) observeSync(passes int, d time.Duration) {
	if r == nil {
		return
	}
	r.rec.SyncPasses = passes
	r.rec.SyncMS = d.Milliseconds()
}

// observeParallel records the CPU detection and job-count outcome.
func (r *runRecorder) observeParallel(detected, jobs int, injected bool) {
	if r == nil {
		return
	}
	r.rec.CPUsDetected = detected
	r.rec.JobsEffective = jobs
	r.rec.ParallelInjected = injected
}

func (r *runRecorder) observeExec(d time.Duration) {
	if r == nil {
		return
	}
	r.rec.ExecMS = d.Milliseconds()
}

func (r *runRecorder) observePull(d time.Duration) {
	if r == nil {
		return
	}
	r.rec.PullMS = d.Milliseconds()
}

// finish stamps the outcome and appends the record.
//
// It is called with the exit status rexec is about to return and the diagnostic
// that accompanies it, so the history reflects exactly what the caller saw.
func (r *runRecorder) finish(code int, err error) {
	if r == nil || r.logger == nil {
		return
	}
	r.rec.Timestamp = runlog.Now()
	r.rec.ExitCode = code
	r.rec.FailureKind = failureKind(err)
	if appendErr := r.logger.Append(r.rec); appendErr != nil {
		slog.Info("execution log not written", "error", appendErr)
	}
}
