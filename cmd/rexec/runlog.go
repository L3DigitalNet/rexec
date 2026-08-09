package main

import (
	"context"
	"log/slog"
	"os"
	"time"

	"github.com/L3DigitalNet/remote-execution/internal/remote"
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
	file   *runlog.LockedFile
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
	return newRecorder(a, inv, runlog.Record{
		// A run is a remote attempt unless something diverts it; the local
		// branches of the pipeline say so explicitly through setMode. Recording
		// the attempted location keeps a failed remote run distinguishable from
		// a local one.
		Mode:      runlog.ModeRemote,
		Argv:      runlog.SafeArgv(argv),
		Artifacts: inv.opts.pull,
	})
}

// newManageRecorder prepares logging for one management subcommand.
//
// The management commands are logged for the same reason a run is (spec §19.2):
// "why did `rexec sync` fail on that machine last week" is answerable only from
// the diagnostics the run left behind. The record's mode names the subcommand,
// and the argv is reconstructed from the parsed invocation rather than from
// os.Args so that no flag value — an --env entry above all — can reach a file
// that lives in a working tree.
func newManageRecorder(a *app, inv invocation, mode string) *runRecorder {
	return newRecorder(a, inv, runlog.Record{Mode: mode, Argv: manageArgv(inv)})
}

// manageArgv describes a management invocation as the subcommand plus the
// switches that changed what it did. Only valueless flags appear, so the record
// carries no user-supplied string.
func manageArgv(inv invocation) []string {
	argv := []string{"rexec", inv.sub}
	if inv.action != "" {
		argv = append(argv, inv.action)
	}
	for _, f := range []struct {
		set  bool
		name string
	}{
		{inv.opts.setupCheck, "--check"},
		{inv.opts.setupUpgrade, "--upgrade"},
		{inv.opts.cleanCache, "--cache"},
		{inv.opts.cleanAll, "--all"},
		{inv.opts.noWait, "--no-wait"},
	} {
		if f.set {
			argv = append(argv, f.name)
		}
	}
	return argv
}

// runRecorded wraps a management subcommand in the same best-effort logging a
// run gets: the workspace is discovered once, the recorder owns last-run.log for
// the command's duration, and exactly one history record is appended with the
// status the caller sees.
func runRecorded(ctx context.Context, inv invocation, mode string, body func(context.Context, *app) (int, error)) (int, error) {
	a, err := newApp()
	if err != nil {
		// Discovery failed, so there is no repository root to log into; the
		// diagnostic is the caller's error return.
		return remote.ExitClientFailure, err
	}

	rec := newManageRecorder(a, inv, mode)
	defer rec.close()
	// Restated after the recorder attaches, for the same reason cmdRun does it:
	// workspace discovery necessarily precedes the log it would be written to.
	slog.Debug(mode, "host", a.cfg.Host, "workspace_id", a.id, "repo_root", a.ws.Root)

	code, err := body(ctx, a)
	rec.finish(code, err)
	return code, err
}

// newRecorder fills in the identity fields every record shares and attaches the
// run log when logging is enabled and usable.
func newRecorder(a *app, inv invocation, rec runlog.Record) *runRecorder {
	rec.Version = version
	rec.WorkspaceID = a.id
	rec.Host = a.cfg.Host
	rec.RelDir = a.ws.RelDir
	r := &runRecorder{rec: rec}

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
		runlog.NewRedactingHandler(newLogHandler(file.File, slog.LevelDebug)),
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

// observeCommand replaces the requested-command summary with the command that
// will actually execute after adapter rewriting. SafeArgv deliberately retains
// no caller-provided values.
func (r *runRecorder) observeCommand(argv []string) {
	if r == nil {
		return
	}
	r.rec.Argv = runlog.SafeArgv(argv)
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
