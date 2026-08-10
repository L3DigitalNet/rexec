package main

import (
	"context"
	"log/slog"
	"os"
	"time"

	"github.com/L3DigitalNet/remote-execution/internal/config"
	"github.com/L3DigitalNet/remote-execution/internal/remote"
	"github.com/L3DigitalNet/remote-execution/internal/runlog"
	"github.com/L3DigitalNet/remote-execution/internal/worker"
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
// reach the terminal but not diagnostics.log, which is why cmdRun re-states the
// run's identity immediately after attaching.
type runRecorder struct {
	logger  *runlog.Logger
	file    *os.File
	rec     runlog.Record
	started time.Time
	phase   string

	// restore puts the previous slog default back when the run ends, so a test
	// (or any second call to run) does not inherit a handler writing to a closed
	// file.
	restore func()
}

// newRecorder prepares logging for one target run. It never fails: when logging
// is disabled or unavailable it returns a recorder that quietly does nothing,
// and the reason is logged at info level for -v.
//
// Mode is always ModeRemote because the target release has no other execution
// location; CommandMode is what distinguishes an argv run from a `--shell` one.
func (rc *runContext) newRecorder(inv targetInvocation, argv []string) *runRecorder {
	return newRecorderIn(recorderEnv{
		repoRoot:     rc.ws.Root,
		relDir:       rc.ws.RelDir,
		workspaceID:  rc.workspaceID,
		host:         rc.root.Remote.Host,
		invocationID: rc.invocationID,
		// A configuration failure cannot report whether logging was disabled,
		// because the document that would say so is the one that failed to
		// load. The compiled default therefore owns that path, which is what
		// lets ERR-001 leave a correlated record at all.
		logging: loggingPolicyOrDefault(rc.root),
		level:   inv.opts.logLevel(),
	}, runlog.Record{
		Mode:        runlog.ModeRemote,
		CommandMode: runlogModeFor(inv),
		Argv:        runlog.SafeArgv(argv),
		Artifacts:   inv.opts.pull,
	})
}

// loggingPolicyOrDefault answers for a root configuration that may not have
// loaded.
func loggingPolicyOrDefault(root config.Root) config.LoggingPolicy {
	if root.Schema == 0 {
		return config.RootDefaults().Logging
	}
	return root.Logging
}

// logLevel maps -v/-vv onto slog levels for a target invocation. The default is
// Warn so that an ordinary run's diagnostics never compete with the executed
// command's own output.
func (o targetOptions) logLevel() slog.Level {
	switch {
	case o.veryVerbose:
		return slog.LevelDebug
	case o.verbose:
		return slog.LevelInfo
	default:
		return slog.LevelWarn
	}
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
	return newRecorderIn(recorderEnv{
		repoRoot:     a.ws.Root,
		relDir:       a.ws.RelDir,
		workspaceID:  a.id,
		host:         a.cfg.Host,
		invocationID: runlog.NewInvocationID(),
		logging: config.LoggingPolicy{
			Enabled:         a.cfg.Logging.Enabled,
			HistoryMaxBytes: a.cfg.Logging.HistoryMaxBytes,
		},
		level: inv.opts.logLevel(),
	}, runlog.Record{Mode: mode, Argv: manageArgv(inv)})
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
// run gets: the workspace is discovered once, the recorder owns diagnostics.log for
// the command's duration, and exactly one history record is appended with the
// status the caller sees.
func runRecorded(ctx context.Context, inv invocation, mode string, body func(context.Context, *app, *runRecorder) (int, error)) (int, error) {
	a, err := newApp()
	if err != nil {
		if a != nil {
			rec := newManageRecorder(a, inv, mode)
			rec.enterPhase("configuration")
			rec.finish(remote.ExitClientFailure, err)
			rec.close()
		}
		// Discovery failures have no repository root where evidence could live.
		return remote.ExitClientFailure, err
	}

	rec := newManageRecorder(a, inv, mode)
	defer rec.close()
	rec.enterPhase(mode)
	// Restated after the recorder attaches, for the same reason cmdRun does it:
	// workspace discovery necessarily precedes the log it would be written to.
	slog.Debug(mode, "host", a.cfg.Host, "workspace_id", a.id, "repo_root", a.ws.Root)

	code, err := body(ctx, a, rec)
	rec.finish(code, err)
	return code, err
}

// recorderEnv is the identity and logging policy one record needs, independent
// of which configuration surface produced it. It exists so that the legacy
// management path and the target run path share one recorder without the run
// path gaining a field through which layered configuration could arrive.
type recorderEnv struct {
	repoRoot     string
	relDir       string
	workspaceID  string
	host         string
	invocationID string
	logging      config.LoggingPolicy
	level        slog.Level
}

// newRecorderIn fills in the identity fields every record shares and attaches
// the run log when logging is enabled and usable.
//
// A missing repository root disables logging entirely rather than failing: the
// record has nowhere to live, and a run must never fail because of its log.
func newRecorderIn(env recorderEnv, rec runlog.Record) *runRecorder {
	started := time.Now()
	rec.InvocationID = env.invocationID
	rec.StartedAt = started.Format(time.RFC3339)
	rec.Version = version
	rec.WorkspaceID = env.workspaceID
	rec.Host = env.host
	rec.RelDir = env.relDir
	rec.RemoteExecution = "not-started"
	r := &runRecorder{rec: rec, started: started, phase: "initialization"}

	if !env.logging.Enabled || env.repoRoot == "" {
		// Nothing is created: a user who turned logging off must find no
		// .rexec directory at all.
		return r
	}

	// HistoryMaxBytes is the rotation bound `config show` publishes, so what a
	// caller reads there is exactly what bounds the file (DR-003).
	logger, err := runlog.New(env.repoRoot, env.logging.HistoryMaxBytes)
	if err != nil {
		slog.Info("execution log unavailable", "error", err)
		return r
	}
	r.logger = logger
	r.attachDiagnostics(env.level)
	return r
}

// attachDiagnostics tees diagnostics into diagnostics.log at debug level while the
// terminal keeps whatever level -v selected.
//
// Every persistent line carries the invocation id, so concurrent appenders can
// interleave safely without making attribution ambiguous. The persistent
// destination is wrapped in the redacting handler because diagnostics.log lives
// in a working tree: argument values, shell source and error text that may
// embed either are removed there while the terminal keeps full detail
// (NFR-004).
func (r *runRecorder) attachDiagnostics(level slog.Level) {
	file, err := r.logger.OpenDiagnostics()
	if err != nil {
		slog.Info("run log unavailable", "error", err)
		return
	}
	r.file = file

	previous := slog.Default()
	r.restore = func() { slog.SetDefault(previous) }
	persistent := runlog.NewRedactingHandler(newLogHandler(file, slog.LevelDebug)).WithAttrs(
		[]slog.Attr{slog.String("invocation_id", r.rec.InvocationID)},
	)
	slog.SetDefault(slog.New(runlog.NewMultiHandler(
		newLogHandler(os.Stderr, level),
		persistent,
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

func (r *runRecorder) enterPhase(phase string) {
	if r == nil {
		return
	}
	r.phase = phase
}

// observeSync records the convergence result.
func (r *runRecorder) observeSync(passes int, d time.Duration) {
	if r == nil {
		return
	}
	r.rec.SyncPasses = passes
	r.rec.SyncMS = d.Milliseconds()
}

func (r *runRecorder) observePreflight(d time.Duration) {
	if r != nil {
		r.rec.PreflightMS = d.Milliseconds()
	}
}

func (r *runRecorder) observeLockWait(d time.Duration) {
	if r != nil {
		r.rec.LockWaitMS = d.Milliseconds()
	}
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

func (r *runRecorder) observeCommandResult(code int, remoteExecution string) {
	if r == nil {
		return
	}
	r.rec.CommandExitCode = new(int)
	*r.rec.CommandExitCode = code
	r.rec.RemoteExecution = remoteExecution
}

func (r *runRecorder) observeRemoteUncertain() {
	if r != nil {
		r.rec.RemoteExecution = "possibly-started"
	}
}

// observeConverge records the compatibility-plus-convergence phase duration.
func (r *runRecorder) observeConverge(d time.Duration) {
	if r != nil {
		r.rec.ConvergeMS = d.Milliseconds()
	}
}

// observeTools splits the converged environment into reuse and acquisition,
// which is the observable form of the warm-path guarantee: a repeated unchanged
// invocation must report zero installs (NFR-006).
func (r *runRecorder) observeTools(result worker.Result) {
	if r == nil {
		return
	}
	for _, e := range result.Entries {
		switch e.Status {
		case worker.StatusWarm:
			r.rec.ToolsWarm++
		case worker.StatusInstalled:
			r.rec.ToolsInstalled++
		}
	}
}

// observeOutcome records the correlated classification that disambiguates the
// returned status.
func (r *runRecorder) observeOutcome(reason outcomeReason) {
	if r != nil {
		r.rec.Outcome = string(reason)
	}
}

// observePullOutcome records the artifact-retrieval classification separately,
// so a failed command plus a failed pull keeps both reasons (FR-013).
func (r *runRecorder) observePullOutcome(reason outcomeReason) {
	if r != nil {
		r.rec.PullOutcome = string(reason)
	}
}

func (r *runRecorder) observeReportedFailure(phase, kind, reason string) {
	if r == nil {
		return
	}
	r.phase = phase
	r.rec.FailureKind = kind
	r.rec.Reason = runlog.SafeReason(reason)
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
	r.rec.DurationMS = time.Since(r.started).Milliseconds()
	r.rec.ExitCode = code
	if err != nil {
		r.rec.FailureKind = failureKind(err)
	}
	if err != nil {
		r.rec.Phase = r.phase
		r.rec.Reason = runlog.SafeReason(err.Error())
		slog.Error("invocation failed", "phase", r.phase, "failure_kind", r.rec.FailureKind, "error", err)
	} else if r.rec.Reason != "" {
		r.rec.Phase = r.phase
		slog.Error("invocation failed", "phase", r.phase, "failure_kind", r.rec.FailureKind)
	} else {
		r.rec.Phase = "complete"
	}
	if appendErr := r.logger.Append(r.rec); appendErr != nil {
		slog.Info("execution log not written", "error", appendErr)
	}
}
