package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	osexec "os/exec"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/L3DigitalNet/rexec/internal/config"
	"github.com/L3DigitalNet/rexec/internal/lock"
	"github.com/L3DigitalNet/rexec/internal/provision"
	"github.com/L3DigitalNet/rexec/internal/remote"
	"github.com/L3DigitalNet/rexec/internal/runlog"
	"github.com/L3DigitalNet/rexec/internal/safety"
	"github.com/L3DigitalNet/rexec/internal/worker"
)

// The management surface and its privilege boundaries (SPEC-IUFN FR-003,
// FR-014 through FR-017; SPEC-8T82 FR-003, FR-011 through FR-016, IR-005,
// NFR-004, ERR-005 through ERR-007).
//
// Four ownership rules govern everything below, and each is a requirement
// rather than a style choice:
//
//  1. Only `setup` and `setup --upgrade` may change Debian packages; nothing
//     outside [setupApply] builds a privileged package command. Doctor repairs
//     damaged declared tools through the shared convergence transaction, while
//     `setup --check`, `config show` and `path` remain read-only.
//  2. The worker owns its roots. Every worker path here comes from the
//     compatibility record; the client contributes validated workspace and
//     invocation identities, rendered only as contained fixed-alphabet
//     segments. That keeps cleanup inside one workspace or its matching compact
//     scratch namespace and unable to reach shared stores or caches.
//  3. One worker-wide mutation lock serializes shared mutation. Privileged
//     package commands are wrapped by [lockedRunner] and residue reclamation
//     takes the same lock; the tool transaction in internal/worker takes it
//     from the other side. Read-only probes deliberately never take it, so a
//     diagnostic cannot queue behind an unrelated cold install (NFR-003).
//  4. Remedies are display text. They are printed and never parsed, expanded
//     or executed. No configured remedy string reaches a shell anywhere in
//     this file — the readiness probe sends only the requirement path.
//
// The mise release, the baseline commands, the owned roots and the container
// itself belong to the operator's operations procedure. Setup reports drift in
// them (through the compatibility contract, which fails closed) and never
// attempts to change them (FR-011).

// manageTargetArgv describes a management invocation as its subcommand plus the
// switches that changed what it did. Reclaim's age and workspace names are
// validated before recording, so no free-form caller text enters a working
// tree through this argv (NFR-004).
func manageTargetArgv(inv targetInvocation) []string {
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
		{inv.opts.cleanJSON, "--json"},
		{inv.opts.configForce, "--force"},
		{inv.opts.noWait, "--no-wait"},
	} {
		if f.set {
			argv = append(argv, f.name)
		}
	}
	if inv.sub == "reclaim" {
		for _, name := range inv.opts.reclaimWorkspaces {
			argv = append(argv, "--workspace", name)
		}
		argv = append(argv, "--older-than", inv.opts.reclaimOlderThan)
		if inv.opts.reclaimDryRun {
			argv = append(argv, "--dry-run")
		}
		if inv.opts.reclaimYes {
			argv = append(argv, "--yes")
		}
	}
	return argv
}

// newManageRecorder prepares the correlated record for one management
// subcommand.
//
// Management commands are recorded for the same reason a run is: "why did
// `rexec setup` fail on that machine last week" is answerable only from what
// the invocation left behind (DR-003). The argv is rebuilt from the parsed
// invocation rather than from os.Args, so no flag value can reach a file that
// lives in a working tree.
func (rc *runContext) newManageRecorder(inv targetInvocation, mode string) *runRecorder {
	return newRecorderIn(recorderEnv{
		repoRoot:     rc.ws.Root,
		relDir:       rc.ws.RelDir,
		workspaceID:  rc.workspaceID,
		host:         rc.root.Remote.Host,
		invocationID: rc.invocationID,
		logging:      loggingPolicyOrDefault(rc.root),
		level:        inv.opts.logLevel(),
	}, runlog.Record{Mode: mode, Argv: manageTargetArgv(inv)})
}

// runManaged wraps one management subcommand so that every exit path passes
// through the recorder exactly once and a configuration failure still leaves
// the correlated record ERR-001 requires.
func runManaged(
	ctx context.Context,
	inv targetInvocation,
	mode string,
	body func(context.Context, *runContext, *runRecorder) (int, error),
) (int, error) {
	rc, cfgErr := newRunContext()
	rec := rc.newManageRecorder(inv, mode)
	defer rec.close()
	if cfgErr != nil {
		rec.enterPhase(phaseConfiguration)
		code, err := rc.fail(rec, reasonClientConfig, cfgErr)
		rec.finish(code, err)
		return code, err
	}

	rec.enterPhase(mode)
	// Restated after the recorder attaches: repository discovery necessarily
	// precedes the log it would otherwise have been written to.
	slog.Debug(mode, "host", rc.root.Remote.Host, "workspace_id", rc.workspaceID, "repo_root", rc.ws.Root)

	code, err := body(ctx, rc, rec)
	rec.finish(code, err)
	return code, err
}

// workerView is the read-only worker state a management command starts from:
// the validated compatibility record plus this workspace's own contained
// paths.
type workerView struct {
	transport worker.Transport
	compat    worker.Compatibility

	// workspace is the worker-owned directory for this client workspace, and
	// the value "{remote_state}" expands to. worktree is the synchronization
	// mirror inside it.
	workspace string
	worktree  string
	// scratch is this workspace identity's compact external namespace.
	scratch string
}

// openWorker validates the worker and resolves this workspace's paths.
//
// It performs no mutation: the compatibility probe is a read-only record and
// the workspace path is computed, not created. Every management command starts
// here, so a worker this client is not released against is rejected before any
// command can act on a path it reported (FR-002, IR-004).
func (rc *runContext) openWorker(ctx context.Context) (workerView, error) {
	transport := newWorkerTransport(rc.client)
	compat, err := worker.Probe(ctx, transport, worker.RequiredBackends(rc.root.Tools))
	if err != nil {
		return workerView{}, err
	}
	workspace, err := compat.Layout.WorkspacePath(rc.workspaceID)
	if err != nil {
		return workerView{}, err
	}
	scratch, err := compat.Layout.ScratchWorkspacePath(rc.workspaceID)
	if err != nil {
		return workerView{}, err
	}
	return workerView{
		transport: transport,
		compat:    compat,
		workspace: workspace,
		worktree:  path.Join(workspace, worktreeDirName),
		scratch:   scratch,
	}, nil
}

// requirementRoots reports the three worker roots a declared requirement path
// may resolve against, so readiness probing and the clean consequence report
// resolve one declaration to exactly the same path (issue #7).
func (v workerView) requirementRoots() config.RemoteRoots {
	return config.RemoteRoots{
		Worktree:  v.worktree,
		Workspace: v.workspace,
		Cache:     v.compat.Layout.Cache,
	}
}

// converger builds the transaction driver for this invocation.
func (rc *runContext) converger(view workerView) *worker.Converger {
	return &worker.Converger{Transport: view.transport, Layout: view.compat.Layout, Params: convergeParams}
}

// toolRequest is the immutable convergence request for the declared tool set.
func (rc *runContext) toolRequest(view workerView) (worker.Request, error) {
	return worker.NewRequest(view.compat, rc.root.Tools, rc.workspaceID, rc.invocationID)
}

// holdWorkspaceLock acquires the local per-workspace lock that serializes this
// workstation's operations against one mirror (NFR-003).
//
// subcommand is what the published holder record names ("sync", "clean"), so
// `rexec status` and a queued invocation's wait notice can attribute the lock
// to the operation actually holding it. It runs no requested command, so the
// holder carries no argv and no command mode.
func (rc *runContext) holdWorkspaceLock(ctx context.Context, inv targetInvocation, rec *runRecorder, subcommand string) (func(), error) {
	lockFile, err := rc.lockPath()
	if err != nil {
		return nil, err
	}
	start := time.Now()
	holder := lock.NewHolder(rc.invocationID, subcommand, "", nil)
	held, err := lock.AcquireNotify(ctx, lockFile, rc.root.Sync.LockWait && !inv.opts.noWait, holder, func(current lock.Holder, known bool) {
		fmt.Fprintln(os.Stderr, lockWaitNotice(lockFile, current, known))
	})
	rec.observeLockWait(time.Since(start))
	if err != nil {
		if errors.Is(err, lock.ErrBusy) {
			return nil, fmt.Errorf("workspace %s is busy: another rexec invocation holds %s", rc.workspaceID, lockFile)
		}
		return nil, err
	}
	return func() {
		if releaseErr := held.Release(); releaseErr != nil {
			slog.Warn("releasing workspace lock", "path", lockFile, "error", releaseErr)
		}
	}, nil
}

// spanPaths names the two workspace paths [runContext.acquireSpan] needs for a
// management command.
//
// A management command has no requested command and therefore no working
// directory, cache or scratch path, so the remaining [runPaths] fields are
// deliberately zero: the holder is given only the workspace it covers and the
// mirror it may have to bootstrap. It lives here, private to this file, only
// because run mode derives the same two paths through [workerPaths] from a
// worker activation this side never has; the T14 consolidation pass is where
// the two derivations become one.
func spanPaths(view workerView) runPaths {
	return runPaths{workspace: view.workspace, worktree: view.worktree}
}

// control runs one fixed read-only probe and returns its standard output.
//
// The argv is always a real argument vector built from compiled script text
// plus worker-reported paths, so no value can become command syntax
// (NFR-001).
func (rc *runContext) control(ctx context.Context, op string, argv []string) (string, error) {
	var stdout, stderr strings.Builder
	code, err := rc.client.RunControl(ctx, op, remote.Command{Argv: argv, Stdout: &stdout, Stderr: &stderr})
	if err != nil {
		return "", err
	}
	if code != 0 {
		return stdout.String(), &remote.Error{
			Kind: remote.RemoteExit,
			Op:   op,
			Host: rc.root.Remote.Host,
			Err:  fmt.Errorf("%s probe exited %d: %s", op, code, strings.TrimSpace(stderr.String())),
		}
	}
	return stdout.String(), nil
}

// provisionBase is the local ssh argv up to but excluding the remote command,
// which is what internal/provision's SSHRunner appends to. It is derived from
// Client.SSHArgs so SSH option policy keeps exactly one owner (IR-004).
//
// interactive adds -t, which is what gives a remote sudo password prompt
// somewhere to appear. It is requested only when rexec's own stdin is a
// terminal: an unattended invocation keeps the plain base, and
// internal/provision then adds `sudo -n`, so a worker that would prompt fails
// immediately instead of blocking forever (FR-010).
func (rc *runContext) provisionBase(interactive bool) []string {
	argv := rc.client.SSHArgs("")
	argv = argv[:len(argv)-1]
	if !interactive {
		return argv
	}
	// After "ssh" and before the options, so -t can never be mistaken for the
	// operand of the -o pair that follows it.
	base := make([]string, 0, len(argv)+1)
	base = append(base, argv[0], "-t")
	return append(base, argv[1:]...)
}

// lockedRunner serializes privileged worker mutation behind the worker-wide
// advisory lock the tool transaction also takes (SPEC-8T82 FR-006).
//
// Only commands the provider marked privileged are wrapped. Wrapping the
// read-only probes as well would make `doctor` and `setup --check` wait for an
// unrelated cold install, which NFR-003 explicitly forbids. flock(1) opens the
// same file the transaction's `flock 9` redirection does, so the two paths
// contend for one kernel lock rather than two advisory conventions.
type lockedRunner struct {
	inner    provision.Runner
	lockPath string
}

func (r lockedRunner) Run(ctx context.Context, cmd provision.Command) (int, error) {
	if cmd.Privileged && len(cmd.Argv) > 0 {
		cmd.Argv = append([]string{"flock", "--", r.lockPath}, cmd.Argv...)
	}
	return r.inner.Run(ctx, cmd)
}

// ---- config ----

// cmdConfigTarget implements `rexec config init` and `rexec config show`. Both
// are local-only: neither contacts the worker and only `init` writes anything
// (FR-016, AW-005, AW-006).
func cmdConfigTarget(_ context.Context, inv targetInvocation) (int, error) {
	switch inv.action {
	case "init":
		return cmdConfigInitTarget(inv)
	case "show":
		return cmdConfigShow()
	default:
		return exitUsage, usagef("unknown config action %q (expected: init, show)", inv.action)
	}
}

// cmdConfigShow prints the effective schema-1 configuration.
//
// Each line names its source, which is what makes the command usable as a
// migration oracle: "did this value come from the file or from a compiled
// default" is precisely the question a migration has to answer. Nothing from a
// user-level file, a parent directory or the environment can appear, because
// LoadRoot reads only the root document (DR-001).
func cmdConfigShow() (int, error) {
	rc, err := newRunContext()
	if err != nil {
		return statusClientOrCancelled, err
	}
	fmt.Printf("# effective configuration for %s\n", rc.ws.Root)
	for _, s := range rc.root.Effective() {
		fmt.Printf("%s = %s (%s)\n", s.Key, s.Value, s.Source)
	}
	return 0, nil
}

// ---- path ----

// cmdPathTarget prints this workspace's mirror path on the worker.
//
// The path is worker-owned, so it is resolved from the compatibility record
// rather than derived locally: schema 1 removed the worker-path keys precisely
// so that no repository can claim a layout the worker does not have (IR-004).
// The probe is read-only and creates nothing (FR-016, AW-006).
func cmdPathTarget(ctx context.Context, _ targetInvocation) (int, error) {
	rc, err := newRunContext()
	if err != nil {
		return statusClientOrCancelled, err
	}
	view, err := rc.openWorker(ctx)
	if err != nil {
		return statusWorkerUnavailable, err
	}
	fmt.Println(view.worktree)
	slog.Info("workspace paths",
		"workspace_id", rc.workspaceID,
		"workspace", view.workspace,
		"worktree", view.worktree,
		"cache", view.compat.Layout.Cache,
	)
	return 0, nil
}

// ---- sync ----

// cmdSyncTarget converges the declared prerequisites and synchronizes the
// mirror without running a requested command (AW-003).
func cmdSyncTarget(ctx context.Context, inv targetInvocation) (int, error) {
	return runManaged(ctx, inv, runlog.ModeSync, func(ctx context.Context, rc *runContext, rec *runRecorder) (code int, err error) {
		// Teardown point of the multiplexing lifecycle (plan D-008, FR-038),
		// sync's counterpart of cmdRunTarget's. Deferred first so it runs
		// last: after the span release and the workspace-lock release
		// deferred below, and before runManaged's rec.finish. It rewrites the
		// named results only to add the master-exit clause; the status stays
		// the body's (ERR-014).
		defer func() { code, err = rc.closeMux(code, err) }()
		rc.progress = newProgressReporter(ctx, os.Stderr, inv.opts.verbose || inv.opts.veryVerbose)
		defer rc.progress.close()
		rc.enterPhase(rec, phaseCompatibility)
		// First worker contact (FR-038): ready before openWorker's
		// compatibility probe, exactly as run's is before worker.Probe.
		if err := rc.openMux(ctx); err != nil {
			return rc.failMux(ctx, rec, phaseCompatibility, err)
		}
		view, err := rc.openWorker(ctx)
		if err != nil {
			return rc.failWorker(ctx, rec, phaseCompatibility, err)
		}

		rc.enterPhase(rec, phaseConvergence)
		if _, err := rc.prewarmTools(ctx, view, rec); err != nil {
			return rc.failWorker(ctx, rec, phaseConvergence, err)
		}

		rc.enterPhase(rec, phaseLock)
		release, err := rc.holdWorkspaceLock(ctx, inv, rec, "sync")
		if err != nil {
			if cancelled := rc.cancellation(ctx, rec, phaseLock); cancelled != nil {
				return rc.fail(rec, reasonPreCommandCancelled, cancelled)
			}
			return rc.fail(rec, reasonClientConfig, err)
		}
		defer release()

		// A standalone sync is a client operation that uses the workspace, so
		// it holds exactly the span run mode holds and for the same reason: a
		// sync that dropped the workspace's exclusion object between its passes
		// would let `reclaim` delete the mirror it is still writing (FR-031
		// **Protected span**, plan D-015). The span therefore opens before the
		// first byte reaches the workspace and closes when this function
		// returns, after the last one.
		//
		// It precedes EnsureWorkspace because the holder performs the arbitrated
		// bootstrap itself when the object is absent; EnsureWorkspace stays
		// after it for the stamp refresh, its mkdir being idempotent by then.
		rc.enterPhase(rec, phaseLayout)
		span, err := rc.acquireSpan(ctx, view.compat.Layout.Workspaces, spanPaths(view))
		if err != nil {
			if cancelled := rc.cancellation(ctx, rec, phaseLayout); cancelled != nil {
				return rc.fail(rec, reasonPreCommandCancelled, cancelled)
			}
			return rc.fail(rec, spanFailureReason(err), err)
		}
		// Seal point (plan D-006, EC-038), as in run: the holder now rides
		// the master, so a master lost from here on is never replaced.
		rc.sealMux()
		// Released by holder-process death alone: this defer is the graceful
		// path, and a killed or disconnected client releases the same hold with
		// no cleanup step at all.
		defer span.release()

		if err := rc.client.EnsureWorkspace(ctx, view.workspace, view.worktree); err != nil {
			return rc.fail(rec, reasonWorkerUnavailable, err)
		}

		// Fail closed exactly as the run path does, so `rexec sync` and
		// `rexec run` never disagree about what belongs in the mirror.
		syncer, err := rc.newSyncer(view.worktree)
		if err != nil {
			return rc.fail(rec, reasonClientConfig, err)
		}
		logNestedWorktrees(syncer)

		rc.enterPhase(rec, phaseSync)
		start := time.Now()
		passes, err := syncer.Converge(ctx)
		rec.observeSync(passes, time.Since(start))
		if err != nil {
			if cancelled := rc.cancellation(ctx, rec, phaseSync); cancelled != nil {
				return rc.fail(rec, reasonPreCommandCancelled, cancelled)
			}
			return rc.fail(rec, reasonSyncFailure, fmt.Errorf("synchronization failed after %d pass(es): %w", passes, err))
		}
		// The same mandatory liveness observation the run path makes at this
		// boundary, and for the same reason: a standalone sync that reported
		// success after its hold was already observed lost would tell the caller
		// the mirror is ready while `reclaim` was free to delete the workspace
		// during the very transfer being reported (ERR-012, FR-031 **Protected
		// span**). A loss observed inside synchronization is the `22` side of
		// ERR-012's split, so it classifies through [exclusionLostStatus] exactly
		// as run mode's does.
		//
		// DOCUMENTED BOUND, deliberate: the observation is taken at phase
		// boundaries, not continuously through the transfer, so a holder that
		// dies mid-transfer is detected at the next boundary rather than
		// aborting rsync in flight. Only the retrieval carries an in-flight
		// watcher ([watchSpanLoss]), which is what EC-031 requires of `--pull`
		// and of nothing else; a mid-sync abort would mean cancelling a transfer
		// whose partial state the next pass reconciles anyway, and the drain
		// still guarantees the operation never REPORTS success across a loss it
		// could have seen.
		if loss := observeSpanLoss(span); loss.lost {
			return failExclusionLost(rec, phaseSync, spanLostError(phaseSync, loss))
		}
		// `rexec sync` prepares the mirror a later `rexec --` will run against,
		// so it must leave the Git context in the same state the run path
		// requires; skipping it here would make the first command after a sync
		// pay for a materialization the sync was supposed to have done.
		if rc.root.Sync.GitContext {
			rc.enterPhase(rec, phaseGitContext)
			gitContextStart := time.Now()
			err := rc.materializeGitContext(ctx, syncer, view.worktree)
			// Timed on both the success and failure paths, so a sync that
			// fails here still attributes the time it spent.
			rec.observeGitContext(time.Since(gitContextStart))
			if err != nil {
				if cancelled := rc.cancellation(ctx, rec, phaseGitContext); cancelled != nil {
					return rc.fail(rec, reasonPreCommandCancelled, cancelled)
				}
				return rc.fail(rec, reasonGitContextFailure,
					fmt.Errorf("the repository enables [sync].git_context, but the worker's Git context could not be established: %w", err))
			}
			// The materialization runs inside synchronization for ERR-012's
			// split, so a loss observed at its boundary is `22` as well.
			if loss := observeSpanLoss(span); loss.lost {
				return failExclusionLost(rec, phaseGitContext, spanLostError(phaseGitContext, loss))
			}
		}
		fmt.Printf("synchronized %s:%s in %d pass(es)\n", rc.root.Remote.Host, view.worktree, passes)
		return 0, nil
	})
}

// prewarmTools converges the complete declared environment and records the
// warm/installed split.
func (rc *runContext) prewarmTools(ctx context.Context, view workerView, rec *runRecorder) (worker.Result, error) {
	req, err := rc.toolRequest(view)
	if err != nil {
		return worker.Result{}, err
	}
	start := time.Now()
	result, err := rc.converger(view).Converge(ctx, req)
	rec.observeConverge(time.Since(start))
	rec.observeTools(result)
	return result, err
}

// ---- clean ----

// cmdCleanTarget removes selected workspace-owned state after reporting what
// the caller will have to recreate (FR-017, AW-004).
func cmdCleanTarget(ctx context.Context, inv targetInvocation) (int, error) {
	return runManaged(ctx, inv, runlog.ModeClean, func(ctx context.Context, rc *runContext, rec *runRecorder) (int, error) {
		rec.enterPhase(phaseCompatibility)
		view, err := rc.openWorker(ctx)
		if err != nil {
			return rc.failWorker(ctx, rec, phaseCompatibility, err)
		}

		rec.enterPhase(phaseLock)
		release, err := rc.holdWorkspaceLock(ctx, inv, rec, "clean")
		if err != nil {
			return rc.fail(rec, reasonClientConfig, err)
		}
		defer release()

		// Every clean variant other than `--all` uses the workspace rather than
		// removing it, so it holds the same shared span a run and a sync hold,
		// from before the remote enumeration through the last removal (FR-031
		// **Protected span**). `--all` is deliberately excluded here: it is an
		// exclusive holder under its own custody, and a shared hold taken first
		// would be a hold it then had to upgrade.
		//
		// Acquiring the span bootstraps a workspace that does not exist yet,
		// because the holder owns the arbitrated bootstrap. A clean of an
		// absent workspace therefore creates it and then removes the selected
		// targets from it, which costs a round trip and preserves the outcome;
		// skipping the span for that case instead would leave the enumeration
		// and the removals unprotected in exactly the case a concurrent
		// bootstrap is most likely.
		// Declared outside the branch because every drain below observes it:
		// `--all` takes no shared span at all, and observeSpanLoss reports a nil
		// holder as no loss, so the removals it performs under its own exclusive
		// custody are unaffected.
		var span *spanHolder
		if !inv.opts.cleanAll {
			rec.enterPhase(phaseLayout)
			acquired, spanErr := rc.acquireSpan(ctx, view.compat.Layout.Workspaces, spanPaths(view))
			if spanErr != nil {
				if cancelled := rc.cancellation(ctx, rec, phaseLayout); cancelled != nil {
					return rc.fail(rec, reasonPreCommandCancelled, cancelled)
				}
				return rc.fail(rec, spanFailureReason(spanErr), spanErr)
			}
			span = acquired
			// Released by holder-process death alone; this defer is only the
			// graceful path, and it deliberately outlives the removal loop
			// below rather than ending at the enumeration.
			defer span.release()
		}

		targets, err := rc.cleanTargets(ctx, inv, view)
		if err != nil {
			return rc.fail(rec, reasonWorkerUnavailable, err)
		}
		if !inv.opts.cleanJSON {
			reportCleanConsequences(os.Stdout, rc.root.Project, view.requirementRoots(), targets)
		}

		// `--all` removes the workspace itself, which makes it an exclusive
		// remover rather than a user of the workspace: it takes its own custody
		// on the worker instead of naming the workspace to the generic removal
		// path, so no participant can find the workspace half-emptied and no
		// live span can be deleted out from under a run (FR-031 **Exclusive
		// holders**).
		if inv.opts.cleanAll {
			return rc.removeOwnWorkspace(ctx, rec, view, inv.opts.cleanJSON)
		}

		for _, target := range targets {
			// FR-031's mandatory liveness observation, before EVERY removal
			// rather than once before the loop: each removal is a separate
			// protected operation, and ERR-012 forbids continuing to mutate the
			// workspace once the hold cannot be proven. Without it a clean whose
			// holder had died went on deleting inside a workspace `reclaim` was
			// free to remove and rename underneath it, and then reported success.
			//
			// The phase is the one the recorder is in, so a loss here classifies
			// at [exclusionLostStatus]'s non-synchronization status: no transfer
			// is in progress and nothing is left completion-unknown, because a
			// removal that did run is reported by the line printed above it.
			if loss := observeSpanLoss(span); loss.lost {
				return failExclusionLost(rec, phaseLayout, spanLostError(phaseLayout, loss))
			}
			fmt.Printf("removing %s:%s\n", rc.root.Remote.Host, target)
			// The containment root is the worker's own workspaces root, so a
			// removal can never reach the shared tool store, the receipts, the
			// shared cache or another schema generation's roots (FR-012).
			if err := rc.client.RemoveUnderRoot(ctx, view.compat.Layout.Workspaces, target); err != nil {
				return rc.fail(rec, reasonWorkerUnavailable, err)
			}
		}
		if inv.opts.cleanCache {
			if loss := observeSpanLoss(span); loss.lost {
				return failExclusionLost(rec, phaseLayout, spanLostError(phaseLayout, loss))
			}
			fmt.Printf("removing %s:%s\n", rc.root.Remote.Host, view.scratch)
			if err := rc.removeScratchNamespace(ctx, view, rc.workspaceID); err != nil {
				return rc.fail(rec, reasonWorkerUnavailable, err)
			}
		}
		// One last drain, so success is never REPORTED across a loss this client
		// could already see: the removals above are complete, but a hold lost
		// during the last of them leaves the caller believing a workspace it no
		// longer had custody of was cleaned under protection.
		if loss := observeSpanLoss(span); loss.lost {
			return failExclusionLost(rec, phaseLayout, spanLostError(phaseLayout, loss))
		}
		return 0, nil
	})
}

// cleanScratchScript is `clean --cache`'s removal of the caller's own compact
// scratch namespace. The collision fence and the rename-then-delete are
// scratchNamespaceRemoveFunctions', shared with both workspace removers, so a
// failed deletion leaves a `.reclaim-scratch-*` grave for `reclaim` to sweep
// rather than an unmarked namespace the fence would refuse forever (bug 024).
// The absence check stays here only because this script, unlike the others,
// reports absent and removed as distinct outcomes.
const cleanScratchScript = `set -u
root="$1"
token="$2"
identity="$3"
case "$token" in ??????????) ;; *) printf 'failed\n'; exit 0 ;; esac
case "$token" in *[!0-9a-f]*) printf 'failed\n'; exit 0 ;; esac
[ -d "$root" ] && [ ! -L "$root" ] || { printf 'failed\n'; exit 0; }
` + scratchNamespaceRemoveFunctions + `
target="$root/$token"
if [ ! -e "$target" ] && [ ! -L "$target" ]; then printf 'absent\n'; exit 0; fi
if rexec_remove_scratch_namespace "$root" "$token" "$identity"; then printf 'removed\n'; else printf 'failed\n'; fi`

// removeScratchNamespace removes only the compact namespace whose full owner
// marker matches identity. Its caller retains the workspace exclusion custody
// across this control operation, so scratch and workspace cleanup cannot split
// into independently authorized removals.
func (rc *runContext) removeScratchNamespace(ctx context.Context, view workerView, identity string) error {
	token := path.Base(view.scratch)
	out, err := rc.control(ctx, "clean-scratch", []string{
		"sh", "-c", cleanScratchScript, "rexec-clean-scratch", view.compat.Layout.Scratch, token, identity,
	})
	if err != nil {
		return err
	}
	switch strings.TrimSpace(out) {
	case outcomeRemoved, outcomeAbsent:
		return nil
	default:
		return fmt.Errorf("the worker could not remove compact scratch namespace %s", view.scratch)
	}
}

// cleanWorkspaceScript removes this repository's own workspace as an exclusive
// holder, under FR-031's two custodies and by the same rename-then-delete
// `reclaim` uses.
//
// Why `clean --all` is not a span participant. Every other clean variant uses
// the workspace and holds the exclusion object shared for its whole span; this
// one destroys the workspace, so a shared hold would have to be upgraded to an
// exclusive one, and POSIX offers no atomic upgrade — the window between the
// release and the re-acquisition is exactly where a run could start. It
// therefore acquires exclusively from the start and never takes a shared hold
// on the same object.
//
// The two custodies, and why their durations differ (they are the same two
// [reclaimWorkspacesScript] implements, and reading one duration onto the other
// reopens what FR-031 closes):
//
//	object-bearing — the exclusive descriptor on fd 7 is taken before anything
//	    is touched and retained from before the rename until the deletion has
//	    completed or failed. Releasing it at the rename would let another
//	    remover find the object unlocked while this removal is still in flight;
//	    the descriptor stays valid on the unlinked inode after the deletion.
//	objectless — no usable object at the path, which under FR-031 **Containment**
//	    includes an entry rejected by any of the four rejection outcomes and
//	    never opened or locked: the arbitration lock on the workspaces root
//	    DIRECTORY (fd 6, read-only, nothing created for it) is held from the
//	    final absence re-check through the rename and released there, the
//	    deletion following outside any hold. Holding the root across a deletion
//	    would queue every unrelated bootstrap on this worker behind it and buys
//	    nothing, a renamed tree being unfindable.
//
// There is deliberately NO age or stamp re-check here, and its absence is not
// an omission of one of FR-030's guards: FR-031's **Eligibility re-check** is
// satisfied for this remover by caller intent. `clean --all` removes only the
// invoking repository's own workspace (FR-016) and the invoking client holds
// that repository's client-side local lock for the whole invocation (NFR-003,
// DR-005), so it cannot be racing a bootstrap of the same workspace by another
// invocation of the same checkout, and a workspace its own owner asked to
// remove is eligible however recently it was used. A concurrent user that is
// NOT this checkout is excluded by the object itself, which is what `active`
// reports. This is the one respect in which this script legitimately differs
// from `reclaim`'s, whose eligibility is the age test.
//
// `flock -E 75` separates contention from breakage exactly as it does in
// `reclaim`: only 75 means someone holds the object, which keeps the workspace
// and still exits 0. Every other nonzero status is `failed`, so a broken worker
// can never be read as a busy one.
//
// The grave name is `.reclaim-<base>.<pid>`, the same name `reclaim` uses, for
// two reasons: it is dot-prefixed and so fails the workspace identity grammar
// ([workspaceNamePattern]), meaning no listing or removal can ever select it;
// and `reclaim`'s released unconditional `.reclaim-*` sweep is then also the
// recovery for a `clean --all` that died between the rename and the delete.
// Renaming it to anything else would leave that debris with no sweeper.
// Success is decided by `[ ! -e "$grave" ]` rather than by `rm`'s status, so a
// concurrent `reclaim` sweep that wins the race is not reported as a failure.
//
// Cross-file contract with the client half below: this script prints exactly
// one of the outcome tokens `reclaimResult` recognizes, on one line, and
// nothing else. Line framing is safe here where `reclaim` needs NUL framing,
// because no worker-supplied name is ever echoed into this stream — the only
// bytes it carries come from this fixed vocabulary.
//
// Requirements: a POSIX shell, GNU coreutils `mv` (the rename must be atomic,
// which it is because the grave is a sibling in the same directory) and util-
// linux `flock` new enough for `-E`. The embedded
// [remote.ExclusionShellFunctions] add `timeout`, `stat`, `readlink` and
// /proc/self/fd, and the embedded scratchNamespaceRemoveFunctions add `mv -T`
// plus [remote.RemoveTreeShellFunctions]' `find` and `chmod`; each states its
// own reasons, and nothing here is new to the worker baseline SPEC-8T82 fixes.
//
// The grave and the scratch namespace are deleted with rexec_remove_tree, never
// a bare `rm -rf`, so a workspace holding read-only directories (a Go module
// cache) is removed rather than failing every retry (bug 024).
//
// Descriptor contract: fd 7 is the exclusion object and fd 6 the workspaces-
// root arbitration lock, both owned by the embedded rules; run.go's wrapper
// holds the stamp on fd 9 and `reclaim` probes it on fd 8. This script takes
// no stamp lease at all.
//
// Each custody attempt runs in a SUBSHELL, which is a correctness requirement
// and not decomposition: an expiry of the open-and-verify deadline exits the
// acquiring shell by [remote.ExclusionShellFunctions]' documented contract, so
// a rejection must not be allowed to abandon the outcome report. Subshell exit
// is also what releases fds 6 and 7 on every path short of the deletion.
//
// TODO(T14, FR-031 plan): T14 consolidates this text and
// [reclaimWorkspacesScript] into one shared custody snippet. They are separate
// texts today because their eligibility rules differ and T8 must not modify
// reclaim.go; any change to a custody rule must be made in both until then.
var cleanWorkspaceScript = `set -u
root="$1"
base="$2"
scratchroot="${3:-$root}"
scratchtoken="${4:-0000000000}"
deadline='` + strconv.Itoa(int(remote.ExclusionOpenVerifyDeadline.Seconds())) + `'
object_name='` + remote.ExclusionObjectName + `'

` + remote.ExclusionShellFunctions + `
` + scratchNamespaceRemoveFunctions + `

# Exit 66 means "no usable object at the workspace path", the caller's signal to
# take the objectless custody instead. Every classified outcome is printed here
# and exits 0.
remove_locked() {
  canonical=$(rexec_exclusion_canonical "$target" "$object") || exit 66
  rexec_exclusion_open "$object" "$canonical" "$deadline" 66 || exit 66
  flock -E 75 -n -x 7
  rc=$?
  if [ "$rc" -eq 75 ]; then
    printf 'active\n'
    exit 0
  fi
  if [ "$rc" -ne 0 ]; then
    printf 'failed\n'
    exit 0
  fi
  # No token is read and none is required: this party holds the object
  # exclusively and has no successor to convince, and requiring one would leave
  # a workspace whose token a requested command destroyed unremovable.
  if ! rexec_exclusion_revalidate "$object"; then
    printf 'failed\n'
    exit 0
  fi
  remove_workspace object
  exit 0
}

# Exit 67 means the absence re-check found a usable object after all, so the
# caller discards its earlier observation and returns to the object-bearing
# path. Nothing is ever created at the object's path here.
remove_unprotected() {
  # The arbitration descriptor is opened ONCE, guarded, and retained. A
  # redirection failure on the special builtin exec kills the shell it runs in,
  # and this function already runs in a subshell whose status the caller reads as
  # a custody signal -- a bare 1 is neither 66 nor 67, so the caller stops having
  # printed no outcome at all and cannot classify the removal. command is XCU
  # 2.14's exemption from that rule and still binds fd 6 in THIS shell (a brace
  # group is not a subshell), and the 2>/dev/null is on the group because
  # redirections apply left to right and the open's own diagnostic would
  # otherwise escape ahead of it.
  #
  # Probing in a subshell and then opening fd 6 bare, which is what the released
  # form did, left the retained open unguarded: a root whose accessibility
  # changed between the two opens still killed this shell (2026-08-31 Codex
  # verification, F6). The [ -d ] test stays because it classifies a
  # non-directory root, which an open would happily accept.
  if [ ! -d "$root" ] || ! { command exec 6<"$root"; } 2>/dev/null; then
    printf 'failed\n'
    exit 0
  fi
  if ! flock -x 6; then
    printf 'failed\n'
    exit 0
  fi
  # The re-check asks the classification's question, not merely whether an entry
  # exists: an entry that fails containment is not an object this remover could
  # ever hold, so bouncing back on its mere presence would leave the workspace
  # unremovable. It runs in a subshell so a rejection -- or a deadline expiry,
  # which exits the acquiring shell -- leaves this removal's root hold intact.
  if ( rexec_exclusion_open "$object" "$(rexec_exclusion_canonical "$target" "$object")" "$deadline" 1 ) >/dev/null 2>&1; then
    exit 67
  fi
  remove_workspace root
  exit 0
}

# $1 is the custody the caller holds and decides one thing only: when the root
# arbitration lock is released. "root" releases it at the rename, because a
# renamed tree can no longer be found, opened or bootstrapped by anyone;
# "object" releases nothing here, the object hold being one indivisible custody
# that must span the deletion too.
remove_workspace() {
  if ! remove_scratch; then
    [ "$1" != root ] || exec 6<&-
    printf 'failed\n'
    return
  fi
  grave="$root/.reclaim-$base.$$"
  if mv -- "$target" "$grave"; then
    [ "$1" != root ] || exec 6<&-
    rexec_remove_tree "$grave" || :
    if [ ! -e "$grave" ]; then
      printf 'removed\n'
    else
      printf 'failed\n'
    fi
  else
    [ "$1" != root ] || exec 6<&-
    printf 'failed\n'
  fi
}

# The compact namespace is outside the workspace tree, so it must be removed
# while this remover still owns the same custody. A mismatched full-identity
# marker is a truncated-token collision and is retained, never adopted; the
# fence and the rename-then-delete are scratchNamespaceRemoveFunctions', shared
# with reclaim.
remove_scratch() {
  rexec_remove_scratch_namespace "$scratchroot" "$scratchtoken" "$base"
}

# Structural containment, as in reclaim: the root never comes from the client,
# and a base name that is not a single contained component is refused here even
# though the client validated it, so a tampered response cannot make the removal
# leave the workspaces root.
case "$base" in
  ''|.|..|*/*)
    printf 'failed\n'
    exit 0
    ;;
esac
case "$scratchtoken" in
  ??????????) ;;
  *) printf 'failed\n'; exit 0 ;;
esac
case "$scratchtoken" in *[!0-9a-f]*) printf 'failed\n'; exit 0 ;; esac
[ -d "$scratchroot" ] && [ ! -L "$scratchroot" ] || { printf 'failed\n'; exit 0; }
target="$root/$base"
if [ ! -d "$target" ]; then
  if [ ! -e "$scratchroot/$scratchtoken" ] && [ ! -L "$scratchroot/$scratchtoken" ]; then
    printf 'absent\n'
    exit 0
  fi
  if ! { command exec 6<"$root"; } 2>/dev/null || ! flock -x 6; then
    printf 'failed\n'
    exit 0
  fi
  # Re-check under the bootstrap arbiter, matching reclaimWorkspacesScript.
  # A workspace published since the first check requires its own custody.
  if [ ! -d "$target" ]; then
    if remove_scratch; then printf 'absent\n'; else printf 'failed\n'; fi
    exit 0
  fi
  exec 6<&-
fi
object="$target/$object_name"
attempt=1
while :; do
  ( remove_locked )
  rc=$?
  [ "$rc" -eq 66 ] || break
  ( remove_unprotected )
  rc=$?
  [ "$rc" -eq 67 ] || break
  # The custodies handed the workspace back and forth, so something is creating
  # and destroying the object under this removal. Give up rather than spin:
  # failed keeps the workspace and can never be read as success.
  attempt=$((attempt + 1))
  if [ "$attempt" -gt 3 ]; then
    printf 'failed\n'
    rc=0
    break
  fi
done
if [ "$rc" -ne 0 ]; then
  printf 'failed\n'
fi`

// removeOwnWorkspace runs the exclusive removal of this repository's workspace
// and turns the worker's outcome into the command's exit status.
//
// The outcome policy is the split FR-031 requires and is not a severity
// judgement: contention means the protocol worked, so the workspace is kept,
// the operator is told which workspace and why, and the command still succeeds
// — reporting it as a failure would train callers to retry against a workspace
// that is legitimately in use. Every other non-removal is a failure, because a
// workspace that was neither removed nor deliberately kept must never be read
// as reclaimed space.
//
// The base name is validated against the workspace identity grammar and the
// containment helper before any command exists, redundantly with the script's
// own guard: this is the one clean variant whose target is the workspace
// directory itself, one level from the workspaces root.
func (rc *runContext) removeOwnWorkspace(ctx context.Context, rec *runRecorder, view workerView, jsonOutput bool) (int, error) {
	root := view.compat.Layout.Workspaces
	base := path.Base(view.workspace)
	if !validWorkspaceName(base) {
		return rc.fail(rec, reasonClientConfig,
			fmt.Errorf("refusing to remove workspace %q: not a workspace identity", base))
	}
	if _, err := safety.ValidateUnderRoot(root, base); err != nil {
		return rc.fail(rec, reasonClientConfig, fmt.Errorf("refusing to remove workspace %q: %w", base, err))
	}

	if !jsonOutput {
		fmt.Printf("removing %s:%s\n", rc.root.Remote.Host, view.workspace)
	}
	scratchToken := path.Base(view.scratch)
	out, err := rc.control(ctx, "clean-workspace",
		[]string{"sh", "-c", cleanWorkspaceScript, "rexec-clean-workspace", root, base,
			view.compat.Layout.Scratch, scratchToken})
	if err != nil {
		return rc.fail(rec, reasonWorkerUnavailable, err)
	}
	switch outcome := strings.TrimSpace(out); outcome {
	case outcomeRemoved, outcomeAbsent:
		if jsonOutput {
			return rc.writeCleanOutcome(rec, outcome, "")
		}
		if outcome == outcomeAbsent {
			fmt.Printf("%s:%s was already absent\n", rc.root.Remote.Host, view.workspace)
		} else {
			fmt.Printf("removed %s:%s\n", rc.root.Remote.Host, view.workspace)
		}
		return 0, nil
	case outcomeActive:
		if jsonOutput {
			return rc.writeCleanOutcome(rec, "retained", "in_use")
		}
		fmt.Printf("%s:%s is in use on the worker and was kept; retry when that run has finished\n",
			rc.root.Remote.Host, view.workspace)
		return 0, nil
	case outcomeFailed:
		return rc.fail(rec, reasonWorkerUnavailable,
			fmt.Errorf("the worker could not remove %s", view.workspace))
	default:
		// An unrecognized token is never treated as success: a worker running a
		// drifted script would otherwise silence a removal that never happened.
		return rc.fail(rec, reasonWorkerUnavailable,
			fmt.Errorf("unrecognized worker outcome %q removing %s", outcome, view.workspace))
	}
}

// cleanOutcome is the successful clean --all machine contract. Failure paths
// emit no object, so a consumer cannot mistake an attempted removal for one.
type cleanOutcome struct {
	Schema    string `json:"schema"`
	Host      string `json:"host"`
	Workspace string `json:"workspace"`
	Outcome   string `json:"outcome"`
	Reason    string `json:"reason,omitempty"`
}

func (rc *runContext) writeCleanOutcome(rec *runRecorder, outcome, reason string) (int, error) {
	err := json.NewEncoder(os.Stdout).Encode(cleanOutcome{
		Schema: "rexec-clean-v1", Host: rc.root.Remote.Host,
		Workspace: rc.workspaceID, Outcome: outcome, Reason: reason,
	})
	if err != nil {
		return rc.fail(rec, reasonClientConfig, fmt.Errorf("write clean outcome: %w", err))
	}
	return 0, nil
}

// cleanTargets resolves which workspace paths a clean variant removes.
//
// The three variants divide workspace-owned state: the mirror alone, mutable
// project state plus its compact scratch namespace, or both whole namespaces.
// The shared caches the worker reports are deliberately absent from every
// variant — they are shared safe state that survives cleanup by requirement
// (SPEC-8T82 FR-012).
func (rc *runContext) cleanTargets(ctx context.Context, inv targetInvocation, view workerView) ([]string, error) {
	switch {
	case inv.opts.cleanAll:
		return []string{view.workspace}, nil
	case inv.opts.cleanCache:
		// "Everything but the mirror" has to be enumerated remotely: the
		// mutable dependency directories are created by the commands a
		// repository runs, so the client cannot know their names.
		entries, err := rc.workspaceEntries(ctx, view)
		if err != nil {
			return nil, err
		}
		targets := make([]string, 0, len(entries))
		for _, entry := range entries {
			// The exclusion object is withheld exactly as the mirror is, and
			// for a stronger reason: FR-031's **Stability** clause is what the
			// whole protocol rests on, because an object removed and recreated
			// at one path leaves two parties holding two inodes at that path,
			// each believing it excludes the other. Removing it here would also
			// unlink the object this very invocation's span is holding. Note
			// what is *not* withheld beside it — the `last-used` stamp is an
			// ordinary target, which is precisely why the stamp could never be
			// the lock (plan D-015).
			if entry == worktreeDirName || entry == remote.ExclusionObjectName {
				continue
			}
			targets = append(targets, path.Join(view.workspace, entry))
		}
		return targets, nil
	default:
		return []string{view.worktree}, nil
	}
}

// workspaceEntriesScript lists the immediate children of one workspace
// directory as NUL-terminated names; a missing workspace lists nothing.
//
// The framing is NUL, not a line per name, because these names are created by
// whatever commands the repository runs remotely and are echoed straight back
// into a removal list. A line protocol read with TrimSpace made " victim " and
// "victim" the same name and let a name containing a newline inject a second
// entry, so a directory could nominate a sibling it does not own for removal
// (M5). NUL is the one byte a POSIX filename cannot contain, so no name can end
// its own field or begin another.
const workspaceEntriesScript = `set -u
dir="$1"
[ -d "$dir" ] || exit 0
for entry in "$dir"/* "$dir"/.[!.]*; do
  [ -e "$entry" ] || continue
  printf '%s\0' "${entry##*/}"
done`

// safeEntryName reports whether name may be treated as one child of a
// workspace.
//
// It is deliberately laxer than reclaim's [validWorkspaceName]: a workspace
// child is an ordinary directory name a project's own tooling created, and
// dotfile names like ".venv" are exactly what `clean --cache` exists to remove,
// so a leading dot is legal here where it is not for a workspace identity. What
// it refuses is anything that could not be a single contained child: the
// traversal names, a slash, and control bytes.
//
// Cross-file contract on the control bytes: [remote.Client.RemoveUnderRoot]
// refuses any removal path containing a newline, so such an entry could never
// be removed anyway — dropping it here leaves it in place instead of failing
// the whole clean, and no caller may "fix" this by trimming or rewriting the
// name into one the transport accepts, which would aim the removal at a
// different directory.
func safeEntryName(name string) bool {
	if name == "" || name == "." || name == ".." || strings.Contains(name, "/") {
		return false
	}
	return !strings.ContainsFunc(name, func(r rune) bool { return r < 0x20 || r == 0x7f })
}

// workspaceEntries returns the workspace's children, sorted.
//
// Names are used verbatim — no trimming — because trimming invents a name the
// worker never reported and would aim a removal at the wrong directory when
// both " x " and "x" exist. A name that fails [safeEntryName] is dropped: the
// entry is left in place, which is the recoverable direction for a cleanup
// command.
func (rc *runContext) workspaceEntries(ctx context.Context, view workerView) ([]string, error) {
	out, err := rc.control(ctx, "workspace-entries",
		[]string{"sh", "-c", workspaceEntriesScript, "rexec-workspace-entries", view.workspace})
	if err != nil {
		return nil, err
	}
	var entries []string
	for name := range strings.SplitSeq(out, "\x00") {
		if !safeEntryName(name) {
			continue
		}
		entries = append(entries, name)
	}
	sort.Strings(entries)
	return entries, nil
}

// reportCleanConsequences names the declared project roots the selected removal
// will destroy, with the remedy that recreates each one.
//
// The remedy is printed exactly as declared and is never executed: cleanup that
// silently reran a project's bootstrap would be a task runner, which this
// program deliberately is not (FR-017, NG-002).
//
// Which variant destroys which requirement is derived entirely from the target
// set, never from the declaration's shape: a "{remote_state}"-rooted dependency
// root is inside the workspace, so --cache and --all reach it while the default
// mirror-only clean does not, and a "{remote_cache}"-rooted one lies outside
// every variant's targets and is therefore never reported (issue #7).
func reportCleanConsequences(w io.Writer, requirements []config.Requirement, roots config.RemoteRoots, targets []string) {
	for _, req := range requirements {
		// The readiness probe resolves the same declaration the same way, so a
		// path reported as missing and a path reported as destroyed are the
		// same path.
		resolved := req.Resolve(roots)
		if !anyContains(targets, resolved) {
			continue
		}
		if req.Remedy == "" {
			_, _ = fmt.Fprintf(w, "cleanup will require recreating %s\n", req.Path)
			continue
		}
		_, _ = fmt.Fprintf(w, "cleanup will require recreating %s — remedy: %s\n", req.Path, req.Remedy)
	}
}

// anyContains reports whether p is one of the targets or lies below one.
func anyContains(targets []string, p string) bool {
	for _, target := range targets {
		clean := path.Clean(target)
		if p == clean || strings.HasPrefix(p, clean+"/") {
			return true
		}
	}
	return false
}

// ---- storage and residue diagnostics ----

// storageReport is the worker capacity and ownership picture FR-013 requires:
// the volume totals plus a size for every ownership category, and the inactive
// install residue classified by whether its owning process is still alive.
type storageReport struct {
	totalKiB int64
	freeKiB  int64

	// sizes is keyed by the category names printed in reports; the order is
	// fixed by storageCategories so output is stable.
	sizes   map[string]int64
	residue []residueEntry
}

type residueEntry struct {
	name string
	kiB  int64

	// live reports that the process which created this directory is still
	// running. Only a proven orphan may be reclaimed (SPEC-8T82 FR-015).
	live bool
}

// storageCategories fixes the report order and pairs each name with the layout
// root that owns it.
func storageCategories(l worker.Layout) []struct{ name, dir string } {
	return []struct{ name, dir string }{
		{"workspaces", l.Workspaces},
		{"tools", l.Tools},
		{"receipts", l.Receipts},
		{"caches", l.Cache},
		{"residue", l.Temp},
	}
}

func (r storageReport) orphans() []residueEntry {
	var out []residueEntry
	for _, entry := range r.residue {
		if !entry.live {
			out = append(out, entry)
		}
	}
	return out
}

// Capacity advisory thresholds. These are compiled constants rather than
// configuration keys because schema 1 rejects any key the specification does
// not name, and a threshold is not worth a spec change: it is advisory only,
// so a worker that trips it is still `ready` with exit 0.
//
// The headroom multiple is deliberately several times the mutation floor —
// worker.MinFreeKiB is the point where shared-store work *aborts*, so a warning
// arriving at the floor arrives too late to act on. Four times the floor
// (20 GiB) leaves room for a full tool convergence plus a large mirror.
//
// The share threshold catches the opposite shape: a volume that is not yet
// short of space but whose capacity has quietly become never-reclaimed
// workspaces. Half the volume is the point where reclamation, not growth, is
// the right answer.
const (
	capacityHeadroomMultiple = 4
	capacityWorkspaceShare   = 0.5
)

// capacityWarnings returns the advisory capacity lines for this report, in
// report order, or nil when the worker is comfortable.
//
// Each line names the number that triggered it, because the operator's next
// decision is which repositories to clean, and a bare "running low" tells them
// nothing about how much they must free. The remedies are the two reclaiming
// commands: `rexec clean --all` per repository, and `rexec reclaim` for
// workspaces no repository still claims.
//
// A zero total is treated as "nothing measurable" rather than 100% full: it
// means the df probe produced no volume line, and a warning derived from an
// absent measurement would be noise.
func (r storageReport) capacityWarnings() []string {
	var out []string
	// worker.MinFreeKiB is an untyped constant, so the product needs the
	// explicit int64 that the KiB fields are measured in.
	headroom := int64(worker.MinFreeKiB * capacityHeadroomMultiple)
	if r.freeKiB < headroom {
		out = append(out, fmt.Sprintf(
			"worker capacity is low: %s free is below the %s advisory headroom (%d× the %s shared-mutation "+
				"floor); free space with `rexec clean --all` in repositories you are done with, or `rexec reclaim` "+
				"for workspaces no repository still claims",
			formatKiB(r.freeKiB), formatKiB(headroom), capacityHeadroomMultiple, formatKiB(worker.MinFreeKiB)))
	}
	if workspaces := r.sizes["workspaces"]; r.totalKiB > 0 &&
		float64(workspaces) > float64(r.totalKiB)*capacityWorkspaceShare {
		out = append(out, fmt.Sprintf(
			"workspaces hold %s of the %s volume, above the %.0f%% advisory share; free space with "+
				"`rexec clean --all` in repositories you are done with, or `rexec reclaim` for workspaces no "+
				"repository still claims",
			formatKiB(workspaces), formatKiB(r.totalKiB), capacityWorkspaceShare*100))
	}
	return out
}

func (r storageReport) liveOwned() int {
	live := 0
	for _, entry := range r.residue {
		if entry.live {
			live++
		}
	}
	return live
}

// storageScript measures the owned roots and classifies inactive residue.
//
// It is strictly read-only: nothing is created, moved or removed, which is what
// lets doctor and `setup --check` report residue without reclaiming it
// (FR-015). Ownership is decided by the PID suffix the transaction's work
// directory carries plus a signal-0 liveness test; a name without a usable PID
// suffix is reported as an orphan, because a directory nobody can be shown to
// own is exactly what reclamation exists for.
//
// Requirements: a POSIX shell plus coreutils `du` and `df`, which the
// compatibility probe has already proven present on the baseline.
const storageScript = `set -u
tools="$1"; receipts="$2"; temp="$3"; workspaces="$4"; cache="$5"
df -Pk -- "$tools" 2>/dev/null | awk 'NR==2 {printf "volume %s %s\n", $2, $4}'
measure() {
  if [ -d "$2" ]; then
    printf 'size %s %s\n' "$1" "$(du -sk -- "$2" 2>/dev/null | awk 'END {print $1+0}')"
  else
    printf 'size %s 0\n' "$1"
  fi
}
measure workspaces "$workspaces"
measure tools "$tools"
measure receipts "$receipts"
measure caches "$cache"
measure residue "$temp"
if [ -d "$temp" ]; then
  for d in "$temp"/*; do
    [ -d "$d" ] || continue
    base=${d##*/}
    pid=${base##*.}
    owner=orphan
    case "$pid" in
      ''|*[!0-9]*) ;;
      *) if kill -0 "$pid" 2>/dev/null; then owner=live; fi ;;
    esac
    printf 'residue %s %s %s\n' "$owner" "$(du -sk -- "$d" 2>/dev/null | awk 'END {print $1+0}')" "$base"
  done
fi`

func (rc *runContext) storage(ctx context.Context, l worker.Layout) (storageReport, error) {
	out, err := rc.control(ctx, "storage", []string{
		"sh", "-c", storageScript, "rexec-storage",
		l.Tools, l.Receipts, l.Temp, l.Workspaces, l.Cache,
	})
	if err != nil {
		return storageReport{}, err
	}
	report := storageReport{sizes: map[string]int64{}}
	for line := range strings.SplitSeq(out, "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		switch {
		case len(fields) == 3 && fields[0] == "volume":
			report.totalKiB = parseKiB(fields[1])
			report.freeKiB = parseKiB(fields[2])
		case len(fields) == 3 && fields[0] == "size":
			report.sizes[fields[1]] = parseKiB(fields[2])
		case len(fields) == 4 && fields[0] == "residue":
			report.residue = append(report.residue, residueEntry{
				name: fields[3],
				kiB:  parseKiB(fields[2]),
				live: fields[1] == "live",
			})
		}
	}
	sort.Slice(report.residue, func(i, j int) bool { return report.residue[i].name < report.residue[j].name })
	return report, nil
}

func parseKiB(s string) int64 {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

// formatKiB renders a KiB count in binary units. Sizes are reported in GiB once
// they reach one, because the 5 GiB capacity floor is expressed that way and a
// report that mixed decimal and binary units could not be compared with it.
func formatKiB(kiB int64) string {
	const gib = 1024 * 1024
	if kiB >= gib {
		return fmt.Sprintf("%.1f GiB", float64(kiB)/float64(gib))
	}
	return fmt.Sprintf("%.1f MiB", float64(kiB)/1024)
}

// reclaimScript removes proven-orphan residue under the worker mutation lock.
//
// Reclamation is the one place a management command deletes shared state, so
// two guards are structural rather than advisory: the lock is taken before any
// removal, and each name is refused unless it is a single path component, so
// the removal cannot leave the temporary root even if the listing that produced
// it were wrong (FR-015, NFR-001).
const reclaimScript = `set -u
lock="$1"; temp="$2"
shift 2
lockdir=${lock%/*}
[ -d "$lockdir" ] || mkdir -p -- "$lockdir" || exit 6
# The lock descriptor is opened once and retained for the whole loop, so it
# must be guarded: exec is a POSIX special builtin and a redirection failure on
# it terminates a non-interactive shell before the || exit 6 can run, which
# would hand the caller a status that is not this script's classification and
# let the shell's own diagnostic naming the lock path escape to stderr. The
# command prefix is XCU 2.14's exemption from that rule and still binds fd 9 in
# THIS shell, because a brace group is not a subshell; the redirection sits on
# the group so the open's own diagnostic is suppressed rather than racing ahead
# of it.
if ! { command exec 9>"$lock"; } 2>/dev/null; then exit 6; fi
flock 9 || exit 6
` + remote.RemoveTreeShellFunctions + `
# rexec_remove_tree, not a bare rm -rf: an interrupted tool install is exactly
# where a read-only Go module cache is left behind, and the owner's rm cannot
# delete inside it (bug 024).
for base in "$@"; do
  case "$base" in ''|.|..|*/*) continue ;; esac
  target="$temp/$base"
  [ -d "$target" ] || continue
  rexec_remove_tree "$target" && printf 'rexec-reclaimed %s\n' "$base"
done`

// reclaimResidue removes the named orphan directories and reports what went.
func (rc *runContext) reclaimResidue(ctx context.Context, l worker.Layout, orphans []residueEntry) ([]string, error) {
	if len(orphans) == 0 {
		return nil, nil
	}
	argv := make([]string, 0, len(orphans)+5)
	argv = append(argv, "sh", "-c", reclaimScript, "rexec-reclaim", l.LockPath, l.Temp)
	for _, entry := range orphans {
		argv = append(argv, entry.name)
	}
	out, err := rc.control(ctx, "rexec-reclaim", argv)
	if err != nil {
		return nil, err
	}
	var reclaimed []string
	for line := range strings.SplitSeq(out, "\n") {
		if name, ok := strings.CutPrefix(strings.TrimSpace(line), "rexec-reclaimed "); ok {
			reclaimed = append(reclaimed, name)
		}
	}
	return reclaimed, nil
}

// ---- project readiness ----

// readinessScript reports whether each requested path exists. The paths arrive
// already resolved against their worker root, so the script needs no notion of
// where a requirement was declared. Only the path is sent: a configured remedy
// never leaves this process (FR-014).
const readinessScript = `set -u
for target in "$@"; do
  if [ -e "$target" ]; then
    printf 'present %s\n' "$target"
  else
    printf 'absent %s\n' "$target"
  fi
done`

// readiness reports which declared project requirements exist on the worker,
// keyed by the path as declared.
//
// Requirements are resolved here rather than remotely because only this process
// holds both the declaration and the worker-reported roots; the answer is mapped
// back onto the declared path so callers keep reporting what the file says
// rather than an expanded worker path (issue #7).
func (rc *runContext) readiness(ctx context.Context, view workerView) (map[string]bool, error) {
	if len(rc.root.Project) == 0 {
		return nil, nil
	}
	roots := view.requirementRoots()
	resolved := make([]string, len(rc.root.Project))
	argv := make([]string, 0, len(rc.root.Project)+4)
	argv = append(argv, "sh", "-c", readinessScript, "rexec-readiness")
	for i, req := range rc.root.Project {
		resolved[i] = req.Resolve(roots)
		argv = append(argv, resolved[i])
	}
	out, err := rc.control(ctx, "readiness", argv)
	if err != nil {
		return nil, err
	}
	states := make(map[string]bool, len(rc.root.Project))
	for line := range strings.SplitSeq(out, "\n") {
		state, target, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok {
			continue
		}
		states[target] = state == "present"
	}
	present := make(map[string]bool, len(rc.root.Project))
	for i, req := range rc.root.Project {
		present[req.Path] = states[resolved[i]]
	}
	return present, nil
}

// ---- doctor ----

// checklist accumulates the doctor report and remembers whether any check
// failed, so the command's status reflects the whole run rather than its last
// line.
type checklist struct {
	out    io.Writer
	failed bool
}

// write emits one report line. A failure to write the report is not actionable
// — the report is the whole output of the command — so it is deliberately
// dropped rather than turned into a second, equally unprintable error.
func (c *checklist) write(format string, a ...any) {
	_, _ = fmt.Fprintf(c.out, format, a...)
}

func (c *checklist) ok(format string, a ...any) {
	c.write("[ok] %s\n", fmt.Sprintf(format, a...))
}

func (c *checklist) fail(format string, a ...any) {
	c.failed = true
	c.write("[fail] %s\n", fmt.Sprintf(format, a...))
}

// warn reports guidance, not unreadiness: it deliberately leaves failed alone,
// so a warned run still ends in "ready" with exit 0 (doctorVerdict reads only
// failed). Anything that must change the command's status uses fail instead.
func (c *checklist) warn(format string, a ...any) {
	c.write("[warn] %s\n", fmt.Sprintf(format, a...))
}

func (c *checklist) skip(format string, a ...any) {
	c.write("[skip] %s\n", fmt.Sprintf(format, a...))
}

// cmdDoctorTarget runs the readiness checklist and repairs damaged declared tools.
//
// It degrades rather than aborts: a failed check still lets the remaining
// independent checks run, and a check whose prerequisites are missing is
// reported as skipped, so the report always explains why the later answers are
// absent. Tool repairs start only after baseline compatibility is established.
func cmdDoctorTarget(ctx context.Context, inv targetInvocation) (int, error) {
	c := &checklist{out: os.Stdout}
	rc, cfgErr := newRunContext()
	rec := rc.newManageRecorder(inv, runlog.ModeDoctor)
	defer rec.close()
	rec.enterPhase(runlog.ModeDoctor)

	if cfgErr != nil {
		c.fail("root configuration: %v", cfgErr)
		reportInactiveUserConfig(c, rc.ws.Root)
		code, _ := doctorVerdict(c, rec)
		rec.finish(code, nil)
		return code, nil
	}

	doctorChecks(ctx, rc, c, rec)
	code, _ := doctorVerdict(c, rec)
	rec.finish(code, nil)
	return code, nil
}

// doctorVerdict prints the summary line and maps it onto a status. "not ready"
// is a report rather than a rexec failure, so it returns a nil error and the
// client/configuration status (IR-005).
func doctorVerdict(c *checklist, rec *runRecorder) (int, error) {
	if c.failed {
		c.write("\nnot ready\n")
		rec.observeReportedFailure(runlog.ModeDoctor, "client-failure", "readiness checklist reported not ready")
		return statusClientOrCancelled, nil
	}
	c.write("\nready\n")
	return 0, nil
}

func doctorChecks(ctx context.Context, rc *runContext, c *checklist, rec *runRecorder) {
	for _, tool := range []string{"git", "rsync", "ssh"} {
		if p, err := osexec.LookPath(tool); err != nil {
			c.fail("%s available locally: %v. Install %s on the client and check PATH", tool, err, tool)
		} else {
			c.ok("%s available locally (%s)", tool, p)
		}
	}
	c.ok("root configuration %s (schema %d, worker %s)",
		path.Join(rc.ws.Root, config.RootFileName), rc.root.Schema, rc.root.Remote.Host)
	reportInactiveUserConfig(c, rc.ws.Root)

	preflightStart := time.Now()
	preflightErr := rc.client.Preflight(ctx)
	rec.observePreflight(time.Since(preflightStart))
	if preflightErr != nil {
		// The tailnet suffix is diagnosis only (see doctor_reach.go): it names
		// the layer to investigate and is empty for non-connect-level
		// failures, so the check's [fail] verdict and text are unchanged.
		c.fail("worker %s reachable: %v. Check remote.host, ~/.ssh/config and noninteractive SSH access%s", rc.root.Remote.Host, preflightErr,
			tailnetNote(ctx, rc.root.Remote.Host, preflightErr))
		c.skip("remaining worker checks (no usable ssh connection to %s)", rc.root.Remote.Host)
		return
	}
	c.ok("worker %s reachable", rc.root.Remote.Host)
	// Preflight runs with BatchMode=yes, so reaching this point proves the
	// worker authenticates without a prompt.
	c.ok("noninteractive ssh (BatchMode) works")

	view, err := rc.openWorker(ctx)
	if err != nil {
		c.fail("worker baseline compatible: %v", err)
		c.skip("remaining worker checks (the baseline contract is not satisfied)")
		return
	}
	c.ok("worker baseline compatible (baseline %s, store %s, mise %s, platform %s)",
		view.compat.BaselineSchema, view.compat.StoreSchema, view.compat.MiseVersion, view.compat.Platform)
	c.ok("worker roots reported (workspaces %s, tools %s, receipts %s, caches %s, residue %s)",
		view.compat.Layout.Workspaces, view.compat.Layout.Tools, view.compat.Layout.Receipts,
		view.compat.Layout.Cache, view.compat.Layout.Temp)

	doctorStorage(ctx, rc, c, view)
	pathEntries := doctorTools(ctx, rc, c, view)
	doctorExecutables(ctx, rc, c, pathEntries)
	doctorPackages(ctx, rc, c)
	doctorProject(ctx, rc, c, view)

	// FR-015: the mirror carries no Git metadata, and a report that stayed
	// silent about it would leave a failing `git log` looking like a defect.
	// With the opt-in enabled the opposite claim is the true one, and repeating
	// the absence line would send an operator hunting a context that is present.
	if rc.root.Sync.GitContext {
		c.ok("remote git metadata is present: [sync].git_context materializes a sanitized, disposable Git "+
			"context inside the mirror on %s, so history, refs and the index are readable there; the working "+
			"tree still carries your uncommitted changes, and a worker-side write that replaces a file, "+
			"such as a commit, reset or gc, is discarded on the next sync. This repository's workspaces "+
			"share that context's object store by hardlink (never another repository's context, never your "+
			"local checkout), so an in-place modification of a shared object reaches every workspace and "+
			"the context reference; a content or mode difference is repaired, per workspace, by "+
			"re-materializing that workspace with a current client (rexec clean --all for a released "+
			"pre-v0.6.0 client), and a modification-time-only or ownership-only difference is repaired by "+
			"no materialization and clears only once every entry naming the drifted inode, including the "+
			"context reference by rexec reclaim, is removed",
			rc.root.Remote.Host)
		return
	}
	c.ok("remote git metadata is absent: only the synchronized working tree is present on %s, "+
		"so commands that read history, branches or the index fail there", rc.root.Remote.Host)
}

// reportInactiveUserConfig names a surviving v0.1 user-level configuration.
//
// It is reported as present so a migrating user can find and remove it, and as
// inactive because schema 1 reads only the root document. None of its values is
// parsed, let alone shown: reading it here would be the very authority DR-001
// removes (FR-003).
func reportInactiveUserConfig(c *checklist, repoRoot string) {
	userConfig, err := userConfigPath()
	if err != nil {
		return
	}
	info, err := os.Lstat(userConfig)
	if err != nil || info.IsDir() {
		return
	}
	c.ok("user configuration %s is present but inactive: effective configuration comes only from %s "+
		"and compiled defaults, so no value is read from it",
		userConfig, path.Join(repoRoot, config.RootFileName))
}

func doctorStorage(ctx context.Context, rc *runContext, c *checklist, view workerView) {
	report, err := rc.storage(ctx, view.compat.Layout)
	if err != nil {
		c.fail("storage on the worker tool volume: %v", err)
		return
	}
	c.ok("storage on the worker tool volume: %s total, %s free (shared mutation requires %s free)",
		formatKiB(report.totalKiB), formatKiB(report.freeKiB), formatKiB(worker.MinFreeKiB))
	if report.freeKiB < worker.MinFreeKiB {
		c.fail("free space is below the %s shared-mutation floor; `rexec setup` will abort before acquisition",
			formatKiB(worker.MinFreeKiB))
	}

	var parts []string
	for _, category := range storageCategories(view.compat.Layout) {
		parts = append(parts, fmt.Sprintf("%s %s", category.name, formatKiB(report.sizes[category.name])))
	}
	c.ok("worker storage by owner: %s", strings.Join(parts, ", "))

	// Emitted after both [ok] storage lines so the advisory follows the raw
	// numbers it is derived from rather than preceding them.
	for _, warning := range report.capacityWarnings() {
		c.warn("%s", warning)
	}

	orphans := report.orphans()
	switch {
	case len(report.residue) == 0:
		c.ok("inactive install residue: none")
	case len(orphans) == 0:
		c.ok("inactive install residue: %d with a live owner, 0 orphan (nothing is reclaimable yet)", report.liveOwned())
	default:
		c.ok("inactive install residue: %d orphan reclaimable by `rexec setup`, %d with a live owner",
			len(orphans), report.liveOwned())
	}
}

// doctorTools checks published receipts, repairs rejected existing identities
// through Converger.Repair, then checks fresh warm state. Missing tools remain
// setup's responsibility; healthy tools retain their lock-free warm path.
// The returned PATH entries are what a command would actually run under, and
// feed doctorExecutables: a [tools]-provided executable is on PATH only after
// activation prepends the store, so probing without them would report a
// satisfied contract as missing. An unconverged or unreadable environment
// yields none, which narrows the following check to the worker's own PATH
// rather than silencing it.
func doctorTools(ctx context.Context, rc *runContext, c *checklist, view workerView) []string {
	if len(rc.root.Tools) == 0 {
		c.ok("declared tools: none")
		return nil
	}
	req, err := rc.toolRequest(view)
	if err != nil {
		c.fail("declared tools: %v", err)
		return nil
	}
	converger := rc.converger(view)
	found, rejected, err := converger.Warm(ctx, req)
	if err != nil {
		c.fail("declared tools: %v", err)
		return nil
	}
	if len(rejected) > 0 {
		for _, id := range req.Identities {
			if reason, ok := rejected[id.Digest()]; ok {
				c.warn("repairing declared tool %s (%s)", id.Canonical(), reason)
			}
		}
		if _, repairErr := converger.Repair(ctx, req); repairErr != nil {
			c.fail("declared tool repair failed: %v", repairErr)
		}
		// A transaction result alone is not readiness evidence: another caller
		// may have changed the store before the executable checks use its PATH.
		found, _, err = converger.Warm(ctx, req)
		if err != nil {
			c.fail("declared tools after repair: %v", err)
			return nil
		}
		for _, id := range req.Identities {
			if _, wasRejected := rejected[id.Digest()]; !wasRejected {
				continue
			}
			if _, healthy := found[id.Digest()]; healthy {
				c.ok("declared tool repair succeeded: %s", id.Canonical())
			} else {
				c.fail("declared tool repair failed: %s is not healthy", id.Canonical())
			}
		}
	}
	var missing []string
	for _, id := range req.Identities {
		if _, ok := found[id.Digest()]; !ok {
			missing = append(missing, id.Canonical())
		}
	}
	if len(missing) > 0 {
		c.fail("declared tools not converged: %s (run `rexec setup`)", strings.Join(missing, ", "))
		return nil
	}
	c.ok("declared tools converged (%d)", len(req.Identities))
	return warmPathEntries(view.compat.Layout, req, found)
}

// warmPathEntries rebuilds the activation PATH from warm receipts alone.
//
// Cross-file contract with internal/worker: the install root is
// Layout.ToolPath(digest) joined with the receipt's InstallRelPath, and "bin" is
// appended exactly when the receipt records HasBin — the same mapping
// Converger.entryFor performs. doctor cannot call it: entryFor is unexported and
// Converger.Activate refuses a Result the read-only warm path never builds.
// Choosing between BinPath and InstallPath stays with activationPathEntries in
// run.go, so the fallback rule keeps one owner. A change to either end of this
// mapping has to be made here too, or doctor probes a PATH no run ever uses.
func warmPathEntries(l worker.Layout, req worker.Request, found map[string]worker.Receipt) []string {
	entries := make([]worker.Entry, 0, len(req.Identities))
	for _, id := range req.Identities {
		receipt, ok := found[id.Digest()]
		if !ok {
			continue
		}
		root, err := l.ToolPath(id.Digest())
		if err != nil {
			continue
		}
		entry := worker.Entry{InstallPath: path.Join(root, receipt.InstallRelPath)}
		if receipt.HasBin {
			entry.BinPath = path.Join(entry.InstallPath, "bin")
		}
		entries = append(entries, entry)
	}
	return activationPathEntries(worker.Result{Entries: entries})
}

// doctorExecutables reports whether every name in [project].executables
// resolves on the worker under the PATH a command would run with.
//
// rexec never installs these: the list is a statement about what the worker must
// already provide, which is why the remedy names the three places that could
// provide it rather than offering to converge anything. The check is what turns
// a mid-run exit 127 into a readiness verdict (review 2026-08-26, Finding 5).
func doctorExecutables(ctx context.Context, rc *runContext, c *checklist, pathEntries []string) {
	if len(rc.root.Executables) == 0 {
		c.skip("required executables: none declared")
		return
	}
	missing, err := rc.missingExecutables(ctx, pathEntries, rc.root.Executables)
	if err != nil {
		// An unanswered probe is not evidence of absence, but it is also not a
		// clean bill of health: doctor's verdict must not claim readiness it
		// could not establish.
		c.fail("required executables: %v", err)
		return
	}
	if len(missing) == 0 {
		c.ok("required executables: %s", strings.Join(rc.root.Executables, ", "))
		return
	}
	c.fail("required executables missing on %s: %s (%s)",
		rc.root.Remote.Host, strings.Join(missing, ", "), requiredExecutablesRemedy)
}

// debianPackagesKey is the dotted [config.Root.Declared] key for the package
// list. A defaulted list is the compiled worker baseline rexec expects, while
// a declared one is a contract this repository states.
const debianPackagesKey = "provision.debian.packages"
const debianAdditionalPackagesKey = "provision.debian.additional_packages"

func (rc *runContext) debianPackagesDeclared() bool {
	return rc.root.Declared(debianPackagesKey) || (rc.root.Declared(debianAdditionalPackagesKey) && len(rc.root.Debian.AdditionalPackages) > 0)
}

// packageLabel names the package list the way its origin justifies, so a report
// never calls the compiled baseline "declared" in a repository that declared
// nothing.
func packageLabel(baseDeclared, additional bool) string {
	if baseDeclared {
		return "declared debian packages"
	}
	if additional {
		return "baseline and additional debian packages"
	}
	return "baseline debian packages"
}

// doctorPackages reports Debian package drift with an unprivileged query. It
// never installs: only explicit setup may (SPEC-8T82 FR-003).
//
// The declared/defaulted distinction decides what a non-Debian worker means.
// A declared list is a repository contract, so a worker that cannot satisfy it
// is a failure; the compiled baseline is only rexec's own assumption about the
// worker family, so being wrong about it is reported as inapplicable and the
// verdict stays clean. Failing on the baseline would make `doctor` permanently
// "not ready" on every non-Debian worker for a repository that never asked for
// a package at all.
func doctorPackages(ctx context.Context, rc *runContext, c *checklist) {
	declared := rc.debianPackagesDeclared()
	label := packageLabel(rc.root.Declared(debianPackagesKey), len(rc.root.Debian.AdditionalPackages) > 0)
	if len(rc.root.Debian.Packages) == 0 {
		c.ok("%s: none", label)
		return
	}
	provider, family, err := rc.selectProvider(ctx, false)
	if err != nil {
		c.fail("worker package family: %v", err)
		return
	}
	if family != provision.FamilyDebian {
		if !declared {
			c.skip("Debian baseline packages not applicable on %s", family)
			return
		}
		c.fail("declared [provision.debian] packages need a Debian worker, but %s was detected", family)
		return
	}
	req, err := provision.DebianRequirements(rc.root.Debian.Packages)
	if err != nil {
		c.fail("%s: %v", label, err)
		return
	}
	plan, err := provider.Plan(ctx, req, provision.PlanOptions{})
	if err != nil {
		c.fail("%s: %v", label, err)
		return
	}
	if len(plan.MissingPackages) == 0 {
		c.ok("%s installed (%d)", label, len(plan.SatisfiedPackages))
		return
	}
	c.fail("%s missing: %s (run `rexec setup`)", label, strings.Join(plan.MissingPackages, ", "))
}

// doctorProject reports project readiness separately from tool readiness,
// because a converged toolchain says nothing about whether a project's own
// dependencies exist (FR-014). Remedies are printed, never run.
func doctorProject(ctx context.Context, rc *runContext, c *checklist, view workerView) {
	if len(rc.root.Project) == 0 {
		return
	}
	present, err := rc.readiness(ctx, view)
	if err != nil {
		c.fail("project requirements: %v", err)
		return
	}
	for _, req := range rc.root.Project {
		if present[req.Path] {
			c.ok("project requirement present: %s", req.Path)
			continue
		}
		if req.Remedy == "" {
			c.fail("project requirement missing: %s", req.Path)
			continue
		}
		c.fail("project requirement missing: %s — remedy: %s", req.Path, req.Remedy)
	}
}

// selectProvider detects the worker distribution and returns the typed provider
// that owns it.
//
// Detection precedes selection because choosing a package manager before
// knowing the distribution would mean aiming privileged commands at a host
// whose semantics rexec has not confirmed. It is read-only, and interactive is
// threaded down to the ssh base rather than decided here: only the caller knows
// whether the commands it is about to run may prompt.
func (rc *runContext) selectProvider(ctx context.Context, interactive bool) (provision.Provider, provision.Family, error) {
	runner := provision.NewSSHRunner(rc.provisionBase(interactive))
	info, err := provision.DetectOS(ctx, runner)
	if err != nil {
		return nil, "", err
	}
	family, err := provision.FamilyFor(info)
	if err != nil {
		return nil, "", fmt.Errorf("%w (detected on %s)", err, rc.root.Remote.Host)
	}
	provider, err := provision.ProviderFor(info, runner)
	if err != nil {
		return nil, family, err
	}
	return provider, family, nil
}

// ---- setup ----

// cmdSetupTarget implements `setup`, `setup --check` and `setup --upgrade`.
//
// It is the only command permitted to change the worker's Debian packages or
// its shared tool store. --check is strictly non-mutating and reports drift
// through statusCheckDrift rather than a failure status (FR-011, AW-002).
func cmdSetupTarget(ctx context.Context, inv targetInvocation) (int, error) {
	return runManaged(ctx, inv, runlog.ModeSetup, func(ctx context.Context, rc *runContext, rec *runRecorder) (int, error) {
		req, err := provision.DebianRequirements(rc.root.Debian.Packages)
		if err != nil {
			return rc.fail(rec, reasonClientConfig, err)
		}

		rec.enterPhase(phaseCompatibility)
		view, err := rc.openWorker(ctx)
		if err != nil {
			return rc.failWorker(ctx, rec, phaseCompatibility, err)
		}

		// --check never mutates, so it can never prompt; anything else may reach
		// a sudo password prompt, which is answerable only when a human is
		// attached to this process's stdin (FR-010).
		interactive := !inv.opts.setupCheck && stdinIsTerminal()

		state, err := rc.surveySetup(ctx, inv, view, req, interactive)
		if err != nil {
			return rc.failWorker(ctx, rec, phaseCompatibility, err)
		}
		state.print(os.Stdout, rc.root.Remote.Host)

		if inv.opts.setupCheck {
			if state.changesWorker() {
				fmt.Println("drift: `rexec setup` would change this worker")
				return rc.fail(rec, reasonCheckDrift, nil)
			}
			fmt.Println("converged")
			return 0, nil
		}
		return rc.setupApply(ctx, inv, view, state, rec)
	})
}

// setupState is everything one setup decision needs, gathered read-only.
type setupState struct {
	requirements provision.Requirements
	provider     provision.Provider
	family       provision.Family
	plan         provision.Plan

	// packagesApply reports whether the package list applies to the detected
	// worker family at all. packagesDeclared records whether the repository
	// named a package. An additive declaration on another family fails before
	// this state is printed, because setup cannot satisfy that requirement.
	packagesApply    bool
	packagesDeclared bool

	missingTools []string
	storage      storageReport
	interactive  bool

	// missingRequirements is probed with the same read-only rc.readiness() call
	// doctorProject uses (FR-014). setup never remedies these — see setupApply —
	// so this list is unchanged by an apply and reused verbatim afterward to
	// decide whether the run may claim convergence.
	missingRequirements []config.Requirement
}

// surveySetup gathers the complete picture without changing anything, so that
// `--check` and a real setup are decided from identical evidence and cannot
// drift apart.
func (rc *runContext) surveySetup(
	ctx context.Context,
	inv targetInvocation,
	view workerView,
	req provision.Requirements,
	interactive bool,
) (setupState, error) {
	state := setupState{
		requirements:     req,
		interactive:      interactive,
		packagesDeclared: rc.debianPackagesDeclared(),
	}

	if len(req.DebianPackages) > 0 {
		provider, family, err := rc.selectProvider(ctx, interactive)
		if err != nil {
			return setupState{}, err
		}
		state.provider, state.family = provider, family
		state.packagesApply = family == provision.FamilyDebian
		if !state.packagesApply && len(rc.root.Debian.AdditionalPackages) > 0 {
			return setupState{}, fmt.Errorf("declared [provision.debian].additional_packages need a Debian worker, but %s was detected", family)
		}
		if state.packagesApply {
			plan, err := provider.Plan(ctx, req, provision.PlanOptions{Upgrade: inv.opts.setupUpgrade})
			if err != nil {
				return setupState{}, err
			}
			state.plan = plan
		}
	}

	if len(rc.root.Tools) > 0 {
		request, err := rc.toolRequest(view)
		if err != nil {
			return setupState{}, err
		}
		// The warm lookup is read-only and takes no lock, which is what lets
		// --check answer "what would change" without mutating anything.
		found, _, err := rc.converger(view).Warm(ctx, request)
		if err != nil {
			return setupState{}, err
		}
		for _, id := range request.Identities {
			if _, ok := found[id.Digest()]; !ok {
				state.missingTools = append(state.missingTools, id.Canonical())
			}
		}
	}

	report, err := rc.storage(ctx, view.compat.Layout)
	if err != nil {
		return setupState{}, err
	}
	state.storage = report

	if len(rc.root.Project) > 0 {
		present, err := rc.readiness(ctx, view)
		if err != nil {
			return setupState{}, err
		}
		for _, req := range rc.root.Project {
			if !present[req.Path] {
				state.missingRequirements = append(state.missingRequirements, req)
			}
		}
	}

	return state, nil
}

// changesWorker reports whether setup would change anything, which is exactly
// what `--check` returns as drift.
func (s setupState) changesWorker() bool {
	return len(s.plan.MissingPackages) > 0 ||
		len(s.plan.UpgradePackages) > 0 ||
		len(s.missingTools) > 0 ||
		len(s.storage.orphans()) > 0 ||
		len(s.missingRequirements) > 0
}

// print renders what setup would do, before it does it.
func (s setupState) print(w io.Writer, host string) {
	_, _ = fmt.Fprintf(w, "worker %s: %s\n", host, s.workerDescription())
	printPlanList(w, "install packages", s.plan.MissingPackages)
	printPlanList(w, "upgrade packages", s.plan.UpgradePackages)
	printPlanList(w, "already installed", s.plan.SatisfiedPackages)
	printPlanList(w, "tools to install", s.missingTools)
	if orphans := s.storage.orphans(); len(orphans) > 0 {
		names := make([]string, 0, len(orphans))
		for _, entry := range orphans {
			names = append(names, fmt.Sprintf("%s (%s)", entry.name, formatKiB(entry.kiB)))
		}
		printPlanList(w, "reclaimable install residue", names)
	}
	if live := s.storage.liveOwned(); live > 0 {
		_, _ = fmt.Fprintf(w, "  install residue with a live owner, preserved: %d\n", live)
	}
	_, _ = fmt.Fprintf(w, "  free space on the tool volume: %s (shared mutation requires %s)\n",
		formatKiB(s.storage.freeKiB), formatKiB(worker.MinFreeKiB))
	if len(s.requirements.DebianPackages) > 0 && !s.packagesApply {
		if s.packagesDeclared {
			_, _ = fmt.Fprintf(w, "  declared [provision.debian] packages are not applicable to a %s worker\n", s.family)
		} else {
			_, _ = fmt.Fprintf(w, "  Debian baseline packages are not applicable to a %s worker; none were converged\n", s.family)
		}
	}
	// Requirements are probed, never installed by setup (FR-014, NG-002): unlike
	// the sections above, this one never becomes something `setup` applies, so
	// it stays missing across the apply below and must be reported here again.
	for _, req := range s.missingRequirements {
		if req.Remedy == "" {
			_, _ = fmt.Fprintf(w, "  project requirement missing (probed, not installed by setup): %s\n", req.Path)
			continue
		}
		_, _ = fmt.Fprintf(w, "  project requirement missing (probed, not installed by setup): %s — remedy: %s\n",
			req.Path, req.Remedy)
	}
}

func (s setupState) workerDescription() string {
	if s.plan.OS.ID != "" {
		return fmt.Sprintf("%s (%s family)", s.plan.OS, s.plan.Family)
	}
	if s.family != "" {
		return string(s.family) + " family"
	}
	return "no declared system packages"
}

func printPlanList(w io.Writer, label string, items []string) {
	if len(items) == 0 {
		return
	}
	_, _ = fmt.Fprintf(w, "  %s: %s\n", label, strings.Join(items, ", "))
}

// setupApply performs the mutation, in the one order the requirements permit.
//
// The capacity precondition comes first: a worker below the 5 GiB floor must
// abort before acquisition begins rather than fail partway through an install
// and leave more residue behind (FR-013, ERR-006). Residue reclamation comes
// last, and only over the orphans observed before this invocation started its
// own installs, so a directory this setup is still using can never be a
// candidate (FR-015).
func (rc *runContext) setupApply(
	ctx context.Context,
	inv targetInvocation,
	view workerView,
	state setupState,
	rec *runRecorder,
) (int, error) {
	if view.compat.FreeBytes < worker.MinFreeKiB*1024 {
		return rc.fail(rec, reasonSetupUnsatisfied, fmt.Errorf(
			"the worker has %s free on its tool volume but shared mutation requires %s; nothing was changed",
			formatKiB(view.compat.FreeBytes/1024), formatKiB(worker.MinFreeKiB)))
	}

	if state.packagesApply && (len(state.plan.MissingPackages) > 0 || len(state.plan.UpgradePackages) > 0) {
		// The lock file's directory is worker-owned but may not exist yet on a
		// freshly built baseline; flock cannot create a path, only a file.
		if err := rc.client.EnsureDirs(ctx, path.Dir(view.compat.Layout.LockPath)); err != nil {
			return rc.fail(rec, reasonWorkerUnavailable, err)
		}
		if err := rc.applyPackages(ctx, view, state); err != nil {
			return rc.fail(rec, setupFailureReason(err), err)
		}
	}

	rec.enterPhase(phaseConvergence)
	result, err := rc.prewarmTools(ctx, view, rec)
	if err != nil {
		return rc.fail(rec, setupFailureReason(err), err)
	}
	for _, entry := range result.Entries {
		fmt.Printf("[ok] tool %s: %s\n", entry.Canonical, entry.Status)
	}

	reclaimed, err := rc.reclaimResidue(ctx, view.compat.Layout, state.storage.orphans())
	if err != nil {
		return rc.fail(rec, reasonWorkerUnavailable, err)
	}
	for _, name := range reclaimed {
		fmt.Printf("reclaimed inactive install residue: %s\n", name)
	}

	if state.packagesApply {
		results, verifyErr := state.provider.Verify(ctx, state.requirements)
		if verifyErr != nil {
			return rc.fail(rec, setupFailureReason(verifyErr), verifyErr)
		}
		unresolved := 0
		for _, r := range results {
			if r.Satisfied {
				fmt.Printf("[ok] %s %s: %s\n", r.Kind, r.Name, r.Detail)
				continue
			}
			unresolved++
			fmt.Printf("[fail] %s %s: %s\n", r.Kind, r.Name, r.Detail)
		}
		if unresolved > 0 {
			return rc.fail(rec, reasonSetupUnsatisfied,
				fmt.Errorf("%d declared requirement(s) remain unsatisfied on %s", unresolved, rc.root.Remote.Host))
		}
	}

	// setup never remedies a project requirement (FR-014, NG-002), so a missing
	// one survives every apply above untouched. An unqualified "converged" here
	// would contradict the requirement lines state.print already showed, the
	// same way doctor's summary distinguishes "ready" from a report that still
	// lists a failed check.
	if len(state.missingRequirements) > 0 {
		fmt.Printf("%s is converged for packages and tools; %d project requirement(s) remain missing (see above)\n",
			rc.root.Remote.Host, len(state.missingRequirements))
		return rc.fail(rec, reasonSetupUnsatisfied, fmt.Errorf(
			"%d project requirement(s) remain missing on %s", len(state.missingRequirements), rc.root.Remote.Host))
	}

	fmt.Printf("%s is converged\n", rc.root.Remote.Host)
	return 0, nil
}

// applyPackages runs the typed apt convergence under the worker mutation lock.
func (rc *runContext) applyPackages(ctx context.Context, view workerView, state setupState) error {
	locked := lockedRunner{
		inner:    provision.NewSSHRunner(rc.provisionBase(state.interactive)),
		lockPath: view.compat.Layout.LockPath,
	}
	// The provider is rebuilt on the locking runner: the surveyed provider was
	// deliberately built on the read-only one, so no probe could ever have
	// taken the mutation lock.
	provider := provision.NewDebian(locked)
	return provider.Apply(ctx, state.plan, provision.ApplyOptions{
		Interactive: state.interactive,
		Stdout:      os.Stdout,
		Stderr:      os.Stderr,
	})
}

// setupFailureReason separates a worker that cannot be reached from a worker
// that refused the change. Both stop setup, but only the second is a
// declaration or package problem the caller can act on (ERR-005).
func setupFailureReason(err error) outcomeReason {
	switch {
	case remote.KindOf(err) == remote.RemoteUnavailable:
		return reasonWorkerUnavailable
	case worker.ReasonOf(err) != "":
		// A classified protocol failure keeps the lifecycle's own mapping, so
		// compatibility and transport faults are named the same way in every
		// command.
		return workerFailureReason(err)
	default:
		return reasonSetupUnsatisfied
	}
}
