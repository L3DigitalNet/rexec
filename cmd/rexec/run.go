package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"strconv"
	"time"

	"github.com/L3DigitalNet/remote-execution/internal/config"
	"github.com/L3DigitalNet/remote-execution/internal/exec"
	"github.com/L3DigitalNet/remote-execution/internal/lock"
	"github.com/L3DigitalNet/remote-execution/internal/parallel"
	"github.com/L3DigitalNet/remote-execution/internal/remote"
	"github.com/L3DigitalNet/remote-execution/internal/runlog"
	"github.com/L3DigitalNet/remote-execution/internal/sync"
)

// commandArgv is the argv the caller asked for, before any parallelism
// rewriting. Shell mode is expressed as an explicit `sh -c` argv so that both
// execution paths carry one representation (spec §11.5).
func commandArgv(inv invocation) []string {
	if inv.opts.shellSet {
		return shellArgv(inv.opts.shell)
	}
	return inv.argv
}

// cmdRun implements the default execution pipeline: preflight, lock,
// synchronize, detect, transform, execute, pull (spec §5).
//
// The returned int is rexec's exit status; a non-nil error is the diagnostic to
// print alongside it. The remote command's own status is returned with a nil
// error however non-zero it is, because a failing test run is a result and not
// a rexec failure (spec §18.5).
func cmdRun(ctx context.Context, inv invocation) (int, error) {
	a, err := newApp()
	if err != nil {
		if a != nil {
			rec := newRunRecorder(a, inv, commandArgv(inv))
			rec.enterPhase("configuration")
			rec.finish(remote.ExitClientFailure, err)
			rec.close()
		}
		return remote.ExitClientFailure, err
	}

	argv := commandArgv(inv)

	rec := newRunRecorder(a, inv, argv)
	defer rec.close()
	// Restated after the recorder attaches, so diagnostics.log opens with the run's
	// identity even though workspace discovery necessarily preceded it.
	slog.Debug("run", "host", a.cfg.Host, "workspace_id", a.id, "repo_root", a.ws.Root, "argv", argv)

	code, err := runPipeline(ctx, a, inv, argv, rec)
	rec.finish(code, err)
	return code, err
}

// runPipeline is cmdRun's body, separated so that every exit path passes through
// the recorder exactly once.
func runPipeline(ctx context.Context, a *app, inv invocation, argv []string, rec *runRecorder) (int, error) {
	// --local bypasses ssh, synchronization and locking entirely (spec §11.1.1)
	// and therefore must not consult the remote host for anything.
	if inv.opts.local {
		rec.setMode(runlog.ModeLocal)
		return runLocal(ctx, argv, a.cwd, rec)
	}

	rec.enterPhase("preflight")
	preflightStart := time.Now()
	preflightErr := a.client.Preflight(ctx)
	rec.observePreflight(time.Since(preflightStart))
	if preflightErr != nil {
		// internal/remote reports every preflight failure as RemoteUnavailable,
		// including one caused by the caller pressing Ctrl-C mid-probe. Treating
		// that as an offline host would print a misleading fallback diagnostic
		// and then start a local command on an already-cancelled context, which
		// dies immediately (spec §27.13).
		if cancelErr := cancellationError(ctx.Err(), a.cfg.Host, "preflight"); cancelErr != nil {
			return remote.ExitClientFailure, cancelErr
		}
		return handleUnavailable(ctx, a, inv, argv, preflightErr, rec)
	}

	return runRemote(ctx, a, inv, argv, rec)
}

// handleUnavailable applies the guarded fallback policy of spec §18.1: fail
// under --remote-only or when fallback is disabled, otherwise print the
// diagnostic and run the original command locally.
func handleUnavailable(ctx context.Context, a *app, inv invocation, argv []string, cause error, rec *runRecorder) (int, error) {
	switch {
	case inv.opts.remoteOnly:
		return remote.ExitRemoteUnavailable, fmt.Errorf("%s is unavailable and --remote-only was requested: %w", a.cfg.Host, cause)
	case !a.cfg.FallbackToLocal:
		return remote.ExitRemoteUnavailable, fmt.Errorf("%s is unavailable and local fallback is disabled (fallback_to_local = false): %w", a.cfg.Host, cause)
	}
	slog.Info("remote preflight failed", "host", a.cfg.Host, "error", cause)
	// The wording is fixed by spec §18.1 and asserted by AC-11.
	fmt.Fprintf(os.Stderr, "rexec: %s unavailable; running locally\n", a.cfg.Host)
	rec.setMode(runlog.ModeLocalFallback)
	rec.observeFallback("remote-unavailable")
	return runLocal(ctx, argv, a.cwd, rec)
}

// runRemote carries out an invocation once the host has passed preflight.
func runRemote(ctx context.Context, a *app, inv invocation, argv []string, rec *runRecorder) (int, error) {
	rec.enterPhase("lock")
	lockFile, err := a.lockPath()
	if err != nil {
		return remote.ExitClientFailure, err
	}
	// The lock spans synchronization, execution and artifact retrieval, so no
	// second invocation can move the mirror underneath a running command
	// (spec §12.1).
	wait := a.cfg.LockWait && !inv.opts.noWait
	lockStart := time.Now()
	held, err := lock.Acquire(ctx, lockFile, wait)
	rec.observeLockWait(time.Since(lockStart))
	if err != nil {
		if errors.Is(err, lock.ErrBusy) {
			return remote.ExitClientFailure, fmt.Errorf("workspace %s is busy: another rexec invocation holds %s", a.id, lockFile)
		}
		return remote.ExitClientFailure, err
	}
	releaseLock := func() {
		if err := held.Release(); err != nil {
			slog.Warn("releasing workspace lock", "path", lockFile, "error", err)
		}
	}
	defer releaseLock()

	rec.enterPhase("remote-layout")
	paths, err := a.paths(ctx)
	if err != nil {
		return classify(err), err
	}
	if err := a.client.EnsureDirs(ctx, paths.Worktree, paths.CacheDir); err != nil {
		return classify(err), err
	}

	syncer, err := sync.New(a.cfg, a.ws.Root, paths.Worktree)
	if err != nil {
		return remote.ExitClientFailure, err
	}
	syncer.ResolveRemotePath = a.client.ResolveUnderRoot
	syncer.Stderr = os.Stderr
	rec.enterPhase("sync")
	syncStart := time.Now()
	passes, err := syncer.Converge(ctx)
	rec.observeSync(passes, time.Since(syncStart))
	if err != nil {
		slog.Info("synchronization failed", "passes", passes, "error", err)
		if cancelErr := cancellationError(ctx.Err(), a.cfg.Host, "synchronization"); cancelErr != nil {
			return remote.ExitClientFailure, cancelErr
		}
		if !inv.opts.remoteOnly && a.cfg.FallbackToLocal && syncFailureAllowsFallback(err) {
			// The mirror is no longer being touched, so holding the workspace
			// lock for the local command's whole duration would block an
			// unrelated `rexec sync` or `rexec clean` for no reason. Release is
			// safe to call twice, so the deferred release stays in place.
			releaseLock()
			fmt.Fprintf(os.Stderr, "rexec: %s unavailable; running locally\n", a.cfg.Host)
			rec.setMode(runlog.ModeLocalFallback)
			rec.observeFallback("sync-transport-unavailable")
			return runLocal(ctx, argv, a.cwd, rec)
		}
		return syncExitCode(err), fmt.Errorf("synchronization failed after %d pass(es): %w", passes, err)
	}
	slog.Info("synchronized", "passes", passes, "worktree", paths.Worktree)

	rec.enterPhase("cpu-detect")
	detected, jobs := effectiveJobs(ctx, a, inv)
	final, injected := transform(ctx, a, inv, argv, jobs, paths)
	rec.observeParallel(detected, jobs, injected)
	rec.observeCommand(final)

	env := buildEnv(a.cfg, paths, jobs, inv.opts.env)
	slog.Info("executing remotely", "host", a.cfg.Host, "dir", paths.WorkDir, "argv", final, "jobs", jobs)

	rec.enterPhase("execute")
	execStart := time.Now()
	code, runErr := a.client.Run(ctx, remote.Command{
		Dir:    paths.WorkDir,
		Env:    env,
		Argv:   final,
		Stdin:  os.Stdin,
		Stdout: os.Stdout,
		Stderr: os.Stderr,
	})
	rec.observeExec(time.Since(execStart))
	if runErr != nil {
		// Completion is unknown after a transport failure, so artifacts are not
		// pulled: a partially written output copied back would look authoritative
		// (spec §18.6).
		if remote.KindOf(runErr) == remote.TransportAfterStart {
			rec.observeRemoteUncertain()
		}
		return classify(runErr), runErr
	}
	rec.observeCommandResult(code, "started")
	if code == exitCommandNotFound {
		reportMissingTool(a.cfg, final)
	}

	return pullArtifacts(ctx, syncer, a, inv, code, rec)
}

// exitCommandNotFound is the POSIX shell status for an executable that could
// not be found. Spec §18.4 requires it to pass through unchanged, augmented
// with a diagnostic rather than replaced by a rexec code or a local retry.
const exitCommandNotFound = 127

// reportMissingTool augments a command-not-found status with the actionable
// part: whether the missing executable is something the configuration already
// declares, in which case `rexec setup` is the fix (spec §18.4).
func reportMissingTool(cfg config.Config, argv []string) {
	if len(argv) == 0 {
		return
	}
	name := commandBase(argv[0])
	fmt.Fprintf(os.Stderr, "rexec: %q was not found on %s (exit 127)\n", name, cfg.Host)
	if _, declared := cfg.Provision.Tools[name]; declared && cfg.Provision.Enabled {
		fmt.Fprintf(os.Stderr, "rexec: %q is a declared provisioning requirement; run `rexec setup`\n", name)
	}
}

// effectiveJobs resolves the remote job count. A failed CPU probe is not fatal:
// the run continues with automatic parallelism disabled and the reason logged
// (spec §11.9.1).
// It reports the detected count alongside the effective one, because the history
// record distinguishes "the host has 24 CPUs" from "--jobs said 4".
func effectiveJobs(ctx context.Context, a *app, inv invocation) (detected, jobs int) {
	detected, err := a.client.DetectCPUs(ctx)
	if err != nil {
		slog.Info("remote CPU detection failed; automatic parallelism disabled", "host", a.cfg.Host, "error", err)
		detected = 0
	} else {
		slog.Info("remote CPUs detected", "host", a.cfg.Host, "cpus", detected)
	}
	return detected, parallel.EffectiveJobs(detected, inv.opts.jobs, a.cfg.Execution.Jobs)
}

// transform applies command-aware parallelism, probing for pytest-xdist only
// when the command is a recognized pytest form (spec §11.9.3).
func transform(ctx context.Context, a *app, inv invocation, argv []string, jobs int, paths remotePaths) (final []string, injected bool) {
	opts := parallel.Options{AutoParallel: inv.opts.autoParallel(a.cfg.Execution.AutoParallel)}

	// Shell expressions are never rewritten: rexec does not parse shell syntax,
	// so it cannot know what command the expression will run (spec §11.5).
	if inv.opts.shellSet {
		slog.Info("parallelism", "decision", "shell mode: argv not rewritten")
		return argv, false
	}

	if opts.AutoParallel && jobs > 0 {
		if probe, ok := xdistProbeArgv(argv); ok {
			// The probe runs in the command's own environment, --env forwarding
			// included: a forwarded VIRTUAL_ENV or UV_PROJECT_ENVIRONMENT selects
			// which interpreter answers, so probing without it could report xdist
			// from an environment the command never uses. REXEC_JOBS is the one
			// deliberate omission — the probe is not the parallel work.
			opts.PytestXdistAvailable = probeXdist(ctx, a, probe, paths, buildEnv(a.cfg, paths, 0, inv.opts.env))
		}
	}

	decision := parallel.Transform(argv, jobs, opts)
	slog.Info("parallelism", "decision", decision.Reason, "injected", decision.Injected)
	return decision.Argv, decision.Injected
}

// probeXdist reports whether pytest-xdist can be imported in the environment
// the pytest command itself would use. Any failure — including a broken probe
// or a transport hiccup — is read as "unavailable", because spec §11.9.3
// requires pytest to run unchanged unless xdist is known to be present.
func probeXdist(ctx context.Context, a *app, probe []string, paths remotePaths, env map[string]string) bool {
	// Probe output is discarded rather than streamed: the caller's streams
	// belong exclusively to the requested command (spec §11.6).
	code, err := a.client.Run(ctx, remote.Command{
		Dir:    paths.WorkDir,
		Env:    env,
		Argv:   probe,
		Stdout: io.Discard,
		Stderr: io.Discard,
	})
	available := err == nil && code == 0
	slog.Info("pytest-xdist probe", "argv", probe, "available", available, "error", err)
	return available
}

// buildEnv assembles the remote environment: the effective job count, the
// configured [env] entries with their remote placeholders expanded, and finally
// the caller's --env forwarding, which wins over configuration.
//
// Nothing from the local process environment is forwarded implicitly, so a
// secret in the caller's shell never reaches the remote host (spec §11.3, §24).
func buildEnv(cfg config.Config, paths remotePaths, jobs int, forwarded []string) map[string]string {
	env := make(map[string]string, len(cfg.Env)+len(forwarded)+1)
	if jobs > 0 {
		env["REXEC_JOBS"] = strconv.Itoa(jobs)
	}
	for name, value := range cfg.Env {
		env[name] = config.ExpandRemote(value, paths.CacheDir, paths.WorkspaceState)
	}
	maps.Copy(env, envMap(forwarded))
	return env
}

// pullArtifacts retrieves the requested outputs after the command completed,
// whether it succeeded or not, and reconciles the two statuses (spec §13.2).
//
// A retrieval failure after a successful command becomes ExitArtifactFailure,
// since reporting 0 would claim outputs the caller does not have. After a failed
// command the command's own status is kept, because that is the failure the
// caller needs to see first; both conditions are reported.
func pullArtifacts(ctx context.Context, syncer *sync.Syncer, a *app, inv invocation, code int, rec *runRecorder) (int, error) {
	if len(inv.opts.pull) == 0 {
		return code, nil
	}
	slog.Info("pulling artifacts", "paths", inv.opts.pull, "dest", a.ws.Root)
	rec.enterPhase("pull")
	pullStart := time.Now()
	err := syncer.Pull(ctx, inv.opts.pull, a.ws.Root)
	rec.observePull(time.Since(pullStart))
	if err != nil {
		if code == 0 {
			return remote.ExitArtifactFailure, fmt.Errorf("the remote command succeeded but artifact retrieval failed: %w", err)
		}
		return code, fmt.Errorf("the remote command exited %d and artifact retrieval also failed: %w", code, err)
	}
	return code, nil
}

// runLocal executes the command on this workstation with the caller's own
// environment and working directory.
//
// No REXEC_JOBS is synthesized and no parallelism is injected: a fallback
// changes only where the command runs, never how much of the local machine it
// consumes (spec §11.9.5, AC-23).
func runLocal(ctx context.Context, argv []string, dir string, rec *runRecorder) (int, error) {
	rec.observeCommand(argv)
	rec.enterPhase("local-execute")
	start := time.Now()
	code, err := exec.Run(ctx, exec.Cmd{
		Argv:   argv,
		Dir:    dir,
		Stdin:  os.Stdin,
		Stdout: os.Stdout,
		Stderr: os.Stderr,
	})
	rec.observeExec(time.Since(start))
	rec.observeCommandResult(code, "not-started")
	switch {
	// A local command killed by a signal is a result, not a rexec failure:
	// there is no transport in between, so the shell's 128+N status is exactly
	// what the caller would have seen running the command directly. Only the ssh
	// child gets reclassified (spec §11.7).
	case err == nil, exec.IsSignaled(err):
		return code, nil

	// A command that never started because its executable is missing is the same
	// result a shell would report: status 127, not a rexec client failure
	// (spec §11.7.1, §18.4). Reporting 21 here would make a typo in a --local
	// command indistinguishable from rexec's own configuration faults.
	case exec.IsStartFailure(err):
		return exec.ExitStartFailure, fmt.Errorf("local execution: %w", err)

	default:
		return remote.ExitClientFailure, fmt.Errorf("local execution: %w", err)
	}
}
