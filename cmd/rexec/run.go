package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	// The internal mirror package owns the unqualified name in this file.
	stdsync "sync"
	"time"

	"github.com/L3DigitalNet/rexec/internal/lock"
	"github.com/L3DigitalNet/rexec/internal/parallel"
	"github.com/L3DigitalNet/rexec/internal/remote"
	"github.com/L3DigitalNet/rexec/internal/runlog"
	"github.com/L3DigitalNet/rexec/internal/sync"
	"github.com/L3DigitalNet/rexec/internal/worker"
)

// The remote-only run lifecycle (SPEC-IUFN §10.1, FR-005 through FR-013).
//
// The phase order below is the contract, not an implementation detail. Every
// step before [phaseExecute] must complete successfully or the invocation ends
// with the requested command provably never started. During [phaseExecute],
// only the wrapper's go-ahead permits the command to start; after that boundary
// completion may be unknown, forbidding retry and artifact pull (NFR-002,
// ERR-008, ERR-009).
//
// There is no local execution path anywhere in this file. That absence is the
// requirement: FR-006 makes zero local starts an observable property across
// every fault class, so a "just run it here" branch added for convenience would
// be a specification violation rather than a fallback.
const (
	phaseConfiguration = "configuration"
	phaseCompatibility = "compatibility"
	phaseConvergence   = "convergence"
	phaseLock          = "lock"
	phaseLayout        = "layout"
	phaseSync          = "sync"
	phaseGitContext    = "git_context"
	phaseExecute       = "execute"
	phasePull          = "pull"
)

// worktreeDirName is the mirror directory inside the worker-reported workspace
// root. The workspace root also holds mutable project state, so the mirror is a
// named child rather than the root itself (SPEC-8T82 FR-010).
const worktreeDirName = "worktree"

// scratchDirName is the retired workspace-relative namespace. Cleanup still
// treats it as ordinary workspace state, so rollback-era residue disappears
// with the old workspace instead of becoming a second cleanup protocol.
const scratchDirName = "scratch"

// newWorkerTransport builds the protocol transport for a validated client.
//
// It is a variable so that the lifecycle tests can drive the whole phase
// machine against an in-process worker with no SSH. Production always returns
// the SSH adapter: convergence goes through internal/worker and nothing here
// reimplements the protocol.
var newWorkerTransport = func(c *remote.Client) worker.Transport {
	return worker.SSHTransport{Runner: c}
}

// convergeParams are the transaction bounds handed to internal/worker. Tests
// shorten the deadline; production uses the specified bounds.
var convergeParams = worker.DefaultConvergeParams()

// commandArgv is the argv the caller asked for, before any parallelism
// rewriting. Shell mode is expressed as an explicit `sh -c` argv so that both
// modes carry one representation, and the expression stays a single argument
// so the remote shell parses it exactly as written (FR-010).
func commandArgv(inv targetInvocation) []string {
	if inv.opts.shellSet {
		return shellArgv(inv.opts.shell)
	}
	return inv.argv
}

// cmdRunTarget runs one command on the worker under the declared exact
// environment.
//
// The returned int is the status rexec exits with and a non-nil error is the
// diagnostic printed beside it. A completed command's own status is returned
// with a nil error however non-zero it is: a failing test run is a result, not
// a rexec failure (IR-005).
func cmdRunTarget(ctx context.Context, inv targetInvocation) (int, error) {
	argv := commandArgv(inv)
	rc, cfgErr := newRunContext()
	if cfgErr != nil {
		// A configuration failure still deserves a correlated record whenever a
		// repository root was discovered at all; newRunContext returns the
		// partially built context precisely so that this path can write one.
		rec := rc.newRecorder(inv, argv)
		defer rec.close()
		rc.enterPhase(rec, phaseConfiguration)
		code, err := rc.fail(rec, reasonClientConfig, cfgErr)
		rec.finish(code, err)
		return code, err
	}

	rec := rc.newRecorder(inv, argv)
	defer rec.close()
	rc.progress = newProgressReporter(ctx, os.Stderr, inv.opts.verbose || inv.opts.veryVerbose)
	defer rc.progress.close()
	// Restated after the recorder attaches, so diagnostics.log opens with the
	// run's identity even though discovery necessarily preceded it.
	slog.Debug("run", "host", rc.root.Remote.Host, "workspace_id", rc.workspaceID, "repo_root", rc.ws.Root, "argv", argv)

	code, err := rc.lifecycle(ctx, inv, argv, rec)
	// Teardown point of the multiplexing lifecycle (plan D-008, FR-038): the
	// body has returned, so its deferred span release and any remote group
	// termination — the last sessions that may ride the master — have ended,
	// and the record is not finished yet, so the teardown result still reaches
	// diagnostics.log and the master-exit clause the diagnostic rec.finish
	// logs. The status is already decided and closeMux never changes it
	// (ERR-014).
	code, err = rc.closeMux(code, err)
	rec.finish(code, err)
	return code, err
}

// lifecycle is cmdRunTarget's body, separated so that every exit path passes
// through the recorder exactly once.
func (rc *runContext) lifecycle(ctx context.Context, inv targetInvocation, argv []string, rec *runRecorder) (int, error) {
	rc.enterPhase(rec, phaseCompatibility)
	// First worker contact (FR-038): the master is ready before the
	// compatibility probe, so the probe and every later session ride it.
	// Its failures are ERR-014's, classified at this phase; cmdRunTarget's
	// closeMux releases whatever openMux had created.
	if err := rc.openMux(ctx); err != nil {
		return rc.failMux(ctx, rec, phaseCompatibility, err)
	}
	transport := newWorkerTransport(rc.client)
	convergeStart := time.Now()
	compat, err := worker.Probe(ctx, transport, worker.RequiredBackends(rc.root.Tools))
	if err != nil {
		rec.observeConverge(time.Since(convergeStart))
		return rc.failWorker(ctx, rec, phaseCompatibility, err)
	}

	rc.enterPhase(rec, phaseConvergence)
	activation, result, err := rc.converge(ctx, transport, compat)
	rec.observeConverge(time.Since(convergeStart))
	rec.observeTools(result)
	if err != nil {
		return rc.failWorker(ctx, rec, phaseConvergence, err)
	}

	// Required executables are proven here: still inside convergence, before the
	// workspace lock and before a single byte is synchronized. A repository
	// whose worker is missing a declared command learns it without queueing
	// behind another invocation and without pushing a tree the run will not use
	// (review 2026-08-26, Finding 5).
	missingExec, argv0Missing, err := rc.checkExecutables(ctx, activation.PathEntries, rc.undeclaredArgv0(inv, argv))
	if err != nil {
		return rc.failWorker(ctx, rec, phaseConvergence, err)
	}
	if len(missingExec) > 0 {
		return rc.fail(rec, reasonSetupUnsatisfied, fmt.Errorf(
			"[project] executables declared by this repository are missing on %s: %s; %s",
			rc.root.Remote.Host, strings.Join(missingExec, ", "), requiredExecutablesRemedy))
	}
	if argv0Missing {
		fmt.Fprintln(os.Stderr, undeclaredArgv0Warning(argv[0]))
	}

	scratch, err := compat.Layout.ScratchPath(rc.workspaceID, rc.invocationID)
	if err != nil {
		rc.enterPhase(rec, phaseLayout)
		return rc.fail(rec, reasonClientConfig, err)
	}
	paths, err := workerPaths(activation, rc.ws.RelDir, scratch)
	if err != nil {
		rc.enterPhase(rec, phaseLayout)
		return rc.fail(rec, reasonClientConfig, err)
	}

	// The lock spans synchronization, execution and artifact retrieval, so no
	// second invocation can move the mirror underneath a running command
	// (NFR-003).
	rc.enterPhase(rec, phaseLock)
	lockFile, err := rc.lockPath()
	if err != nil {
		return rc.fail(rec, reasonClientConfig, err)
	}
	lockStart := time.Now()
	// Built from the same runlogModeFor and SafeArgv this run's history record
	// uses, so the sidecar can never describe the holder differently from
	// history.jsonl or expose an argv the run log would have redacted.
	holder := lock.NewHolder(rc.invocationID, "run", runlogModeFor(inv), runlog.SafeArgv(argv))
	held, err := lock.AcquireNotify(ctx, lockFile, rc.root.Sync.LockWait && !inv.opts.noWait, holder, func(current lock.Holder, known bool) {
		// The queue is otherwise invisible: a waiting invocation produces no
		// output at any verbosity until the holder finishes, so a caller
		// wrapping rexec in `timeout` cannot tell a 45-minute queue from a
		// hung command. One unconditional line, printed once, is the whole
		// remedy — a spinner or repeated notice would corrupt the executed
		// command's own output stream.
		fmt.Fprintln(os.Stderr, lockWaitNotice(lockFile, current, known))
	})
	rec.observeLockWait(time.Since(lockStart))
	if err != nil {
		if cancelled := rc.cancellation(ctx, rec, phaseLock); cancelled != nil {
			return rc.fail(rec, reasonPreCommandCancelled, cancelled)
		}
		if errors.Is(err, lock.ErrBusy) {
			return rc.fail(rec, reasonClientConfig,
				fmt.Errorf("workspace %s is busy: another rexec invocation holds %s", rc.workspaceID, lockFile))
		}
		return rc.fail(rec, reasonClientConfig, err)
	}
	defer func() {
		if releaseErr := held.Release(); releaseErr != nil {
			slog.Warn("releasing workspace lock", "path", lockFile, "error", releaseErr)
		}
	}()

	// The protected span opens here and closes when this function returns,
	// which is after `--pull` has retrieved its last byte: one uninterrupted
	// shared hold on the workspace's exclusion object across synchronization,
	// Git-context materialization, execution and retrieval (FR-031 **Protected
	// span**). It is deliberately not a lock per phase — `reclaim` only has to
	// win one boundary to delete a mirror a run is still using, which is the
	// FR-030 race this closes (plan D-015) — and it is deliberately not the
	// client-side sidecar lock above, which is invisible to the worker.
	//
	// The holder also bootstraps the workspace under the root arbitration lock,
	// so it must precede EnsureWorkspace rather than follow it.
	rc.enterPhase(rec, phaseLayout)
	span, err := rc.acquireSpan(ctx, compat.Layout.Workspaces, paths)
	if err != nil {
		if cancelled := rc.cancellation(ctx, rec, phaseLayout); cancelled != nil {
			return rc.fail(rec, reasonPreCommandCancelled, cancelled)
		}
		return rc.fail(rec, spanFailureReason(err), err)
	}
	// Seal point (plan D-006, FR-040, EC-038): from here the holder rides the
	// master, so a master that exits takes the span with it and must fail the
	// invocation through ERR-012/ERR-013 — a replacement now would let later
	// sessions carry on over a new connection after the span they depend on
	// is gone. Sealing goes first, before any other session can start.
	rc.sealMux()
	// Released by holder-process death alone: this defer is the graceful path,
	// and an abandoned, killed or disconnected client releases the same hold
	// with no cleanup step at all.
	defer span.release()

	// EnsureWorkspace is retained here, under the hold, for its second half:
	// the FR-030 stamp refresh is mandatory on every run, and the holder
	// refreshes the stamp only on the bootstrap path it takes when the object
	// is absent. Its mkdir is idempotent by the time it runs.
	if err := rc.client.EnsureWorkspace(ctx, paths.workspace, paths.worktree); err != nil {
		if cancelled := rc.cancellation(ctx, rec, phaseLayout); cancelled != nil {
			return rc.fail(rec, reasonPreCommandCancelled, cancelled)
		}
		return rc.fail(rec, reasonWorkerUnavailable, err)
	}

	syncer, err := rc.newSyncer(paths.worktree)
	if err != nil {
		// Fail closed before any transfer: with nested-worktree discovery
		// unanswered rexec cannot tell whether a sibling worktree would be
		// mirrored into this workspace, and mirroring one is the defect the
		// discovery exists to prevent (FR-021, OQ-003).
		return rc.fail(rec, reasonClientConfig, err)
	}
	logNestedWorktrees(syncer)

	rc.enterPhase(rec, phaseSync)
	syncStart := time.Now()
	passes, err := syncer.Converge(ctx)
	rec.observeSync(passes, time.Since(syncStart))
	if err != nil {
		if cancelled := rc.cancellation(ctx, rec, phaseSync); cancelled != nil {
			return rc.fail(rec, reasonPreCommandCancelled, cancelled)
		}
		return rc.fail(rec, reasonSyncFailure, fmt.Errorf("synchronization failed after %d pass(es): %w", passes, err))
	}
	slog.Info("synchronized", "passes", passes, "worktree", paths.worktree)

	// A phase boundary is a decision point, so the drain runs here too: ERR-012
	// forbids continuing synchronization, materialization or retrieval once the
	// hold cannot be proven, and a loss observed at this boundary is the `22`
	// side of the split — the client was inside synchronization when it saw it.
	if loss := observeSpanLoss(span); loss.lost {
		return failExclusionLost(rec, phaseSync, spanLostError(phaseSync, loss))
	}

	// The Git context is materialized and proven here, still before command
	// start: a gate that reads history must never run against a stale or
	// foreign repository and report a clean result.
	if rc.root.Sync.GitContext {
		rc.enterPhase(rec, phaseGitContext)
		gitContextStart := time.Now()
		err := rc.materializeGitContext(ctx, syncer, paths.worktree)
		// Timed on both the success and failure paths, so a run that fails
		// here still attributes the time it spent (matching observeSync).
		rec.observeGitContext(time.Since(gitContextStart))
		if err != nil {
			if cancelled := rc.cancellation(ctx, rec, phaseGitContext); cancelled != nil {
				return rc.fail(rec, reasonPreCommandCancelled, cancelled)
			}
			return rc.fail(rec, reasonGitContextFailure,
				fmt.Errorf("the repository enables [sync].git_context, but the worker's Git context could not be established: %w", err))
		}
		// The materialization runs inside synchronization for ERR-012's split,
		// so a loss observed at its boundary is `22` exactly as one observed at
		// the boundary above is.
		if loss := observeSpanLoss(span); loss.lost {
			return failExclusionLost(rec, phaseGitContext, spanLostError(phaseGitContext, loss))
		}
	}

	return rc.execute(ctx, inv, argv, activation, paths, syncer, span, rec)
}

// lockWaitNotice is the single line a queued invocation prints before it
// blocks on the workspace lock.
//
// It names the holder when internal/lock could validate one against the live
// lock, and falls back to "another rexec invocation" otherwise — a holder that
// took the lock but had not yet published its sidecar, or one taken by a path
// that publishes none. The unattributed wording is deliberately still printed:
// the queue itself is the fact worth reporting, and suppressing the line for
// want of a name would restore exactly the silent 45-minute stall this exists
// to remove. The --no-wait pointer closes the line because the alternative to
// waiting is the only action the reader can still take.
func lockWaitNotice(lockFile string, holder lock.Holder, known bool) string {
	who := "another rexec invocation"
	if known {
		who = fmt.Sprintf("invocation %s since %s", holder.InvocationID, holder.StartedAt)
	}
	return fmt.Sprintf("rexec: waiting for the workspace lock %s held by %s; pass --no-wait to fail immediately instead", lockFile, who)
}

// converge validates the declared environment on the compatible worker and
// returns the activation the command runs under.
func (rc *runContext) converge(ctx context.Context, transport worker.Transport, compat worker.Compatibility) (worker.Activation, worker.Result, error) {
	req, err := worker.NewRequest(compat, rc.root.Tools, rc.workspaceID, rc.invocationID)
	if err != nil {
		return worker.Activation{}, worker.Result{}, err
	}
	converger := &worker.Converger{Transport: transport, Layout: compat.Layout, Params: convergeParams}
	result, err := converger.Converge(ctx, req)
	if err != nil {
		return worker.Activation{}, result, err
	}
	activation, err := converger.Activate(req, result)
	if err != nil {
		return worker.Activation{}, result, err
	}
	activation.PathEntries = activationPathEntries(result)
	rc.cpus = effectiveWorkerCPUs(compat)
	return activation, result, nil
}

// activationPathEntries reduces a convergence result to the PATH the command
// runs under: exactly one entry per converged identity, in the result's own
// deterministic order.
//
// The fallback to the install directory is the point. [worker.Entry.BinPath] is
// set only when the receipt recorded has_bin, and aqua- and github-backed
// installs put their executable at the install root with no bin/ directory at
// all (observed on the worker: installs/aqua-mikefarah-yq/4.53.3/yq and the same
// shape for fd). Activation's own PathEntries carry only bin paths, which drops
// those identities after convergence has already reported them satisfied, so
// the run claims a complete environment and the command then fails with 127.
// Widening the rule here rather than narrowing what may be converged keeps the
// receipt schema untouched.
//
// Cross-file contract with internal/worker: BinPath is set exactly when the
// receipt records has_bin, and InstallPath is always the receipt's install
// directory. An entry carrying neither is a failed identity, which cannot reach
// this function because Activate refuses an incomplete result.
func activationPathEntries(result worker.Result) []string {
	entries := make([]string, 0, len(result.Entries))
	for _, e := range result.Entries {
		switch {
		case e.BinPath != "":
			entries = append(entries, e.BinPath)
		case e.InstallPath != "":
			entries = append(entries, e.InstallPath)
		}
	}
	return entries
}

// runPaths is the resolved worker layout for one invocation. Its roots
// originate in the compatibility record; the client contributes only validated
// workspace and invocation identities plus the caller's relative directory
// (SPEC-8T82 IR-004).
type runPaths struct {
	workspace string
	worktree  string
	workDir   string
	cache     string

	// scratch is the compact workspace-token parent and scratchLeaf is this
	// invocation's token. Keeping them separate lets cleanup address the parent
	// while the wrapper creates only the collision-refusing leaf.
	scratch     string
	scratchLeaf string
}

// workerPaths places the mirror and caller's working directory inside the
// worker-reported workspace, and carries the separately validated compact
// scratch path without re-deriving either root.
//
// relDir is required to stay inside the worktree. workspace.Discover only ever
// produces a contained relative path, so a violation means an invariant broke
// upstream; the guard is here because workDir becomes a remote working
// directory and a "../.." would silently place the run outside the mirror
// rather than fail (NFR-001).
func workerPaths(a worker.Activation, relDir, scratch string) (runPaths, error) {
	worktree := path.Join(a.WorkspaceDir, worktreeDirName)
	rel := path.Clean(strings.ReplaceAll(relDir, `\`, "/"))
	switch {
	case rel == "." || rel == "":
		rel = ""
	case path.IsAbs(rel):
		return runPaths{}, fmt.Errorf("working directory %q is absolute, not relative to the repository root", relDir)
	case rel == ".." || strings.HasPrefix(rel, "../"):
		return runPaths{}, fmt.Errorf("working directory %q escapes the repository root", relDir)
	}
	return runPaths{
		workspace:   a.WorkspaceDir,
		worktree:    worktree,
		workDir:     path.Join(worktree, rel),
		cache:       a.CacheDir,
		scratch:     path.Dir(scratch),
		scratchLeaf: path.Base(scratch),
	}, nil
}

// execute starts the requested command and reconciles its outcome with any
// requested artifact pull.
//
// The pre-command boundary is the go-ahead this function sends, not the
// [remote.Client.Run] call and not the wrapper's `exec`. Command start is not
// observable to a client, so FR-031 defines every "before command start" rule
// by the client's own answer to the wrapper's proven-hold report: until that
// answer is written, the wrapper is blocked reading for it and the requested
// command provably has not run, so a cancellation there is still ERR-008 and
// nothing is completion-unknown. From the go-ahead onward only the
// completion-unknown classification is honest.
func (rc *runContext) execute(
	ctx context.Context,
	inv targetInvocation,
	argv []string,
	activation worker.Activation,
	paths runPaths,
	syncer *sync.Syncer,
	span *spanHolder,
	rec *runRecorder,
) (int, error) {
	jobs := targetEffectiveJobs(inv.opts, rc.root.Execution, rc.cpus, rc.cpus > 0)
	env, err := rc.commandEnv(activation, paths, jobs, inv.opts.env)
	if err != nil {
		return rc.fail(rec, reasonClientConfig, err)
	}

	final, injected := rc.transform(ctx, inv, argv, jobs, activation, paths, env)
	rec.observeParallel(rc.cpus, jobs.Count, injected)
	rec.observeCommand(final)

	activated, err := activatedArgv(activation.PathEntries, final)
	if err != nil {
		return rc.fail(rec, reasonClientConfig, err)
	}

	slog.Info("executing remotely",
		"host", rc.root.Remote.Host, "dir", paths.workDir, "jobs", jobs.Count, "tools", len(activation.PathEntries))

	rc.enterPhase(rec, phaseExecute)
	execStart := time.Now()
	// The identity triple the span holder reported, carried to the wrapper on
	// its stdin so the wrapper can prove it holds the same object this span
	// began on rather than a replacement at the same path (EC-033).
	stdin, err := newWrapperStdin(span.triple, os.Stdin)
	if err != nil {
		return rc.fail(rec, reasonClientConfig, err)
	}
	defer stdin.close()
	// The answer, never the raw go-ahead: FR-031 makes the client's reply to
	// the report the decision point, and every reply is preceded by the
	// mandatory liveness drain (REQ-011).
	answer := &holdAnswer{span: span, stdin: stdin}
	stdout := &groupPreamble{dst: os.Stdout, onProvenHold: answer.decide}
	code, runErr := rc.client.Run(ctx, remote.Command{
		Dir:    paths.workDir,
		Env:    env,
		Argv:   groupedArgv(activated, env["TMPDIR"], path.Join(paths.workspace, remote.WorkspaceStampName), wrapperHoldFor(paths)),
		Stdin:  stdin.child,
		Stdout: stdout,
		Stderr: os.Stderr,
	})
	// The preamble filter holds bytes back only until it can decide whether they
	// are the wrapper's line; a run that ended before that decision (a transport
	// killed mid-line) must still surrender them to the caller's stdout.
	if err := stdout.flush(); err != nil {
		slog.Warn("flushing remote command output", "error", err)
	}
	rec.observeExec(time.Since(execStart))
	if runErr != nil {
		if !stdin.sentGoAhead() && ctx.Err() != nil {
			if group := stdout.groupID(); group > 1 {
				rc.terminateRemoteGroup(ctx, group)
			}
			return rc.fail(rec, reasonPreCommandCancelled, cancellationError(ctx.Err(), rc.client.Host, phaseExecute))
		}
		if remote.KindOf(runErr) == remote.ClientFailure {
			// The local ssh process never started, so the requested command
			// provably did not either. Classifying that as completion-unknown
			// would forbid the retry the caller is entitled to make.
			return rc.fail(rec, reasonClientConfig, runErr)
		}
		if !stdin.sentGoAhead() {
			// The wrapper cannot run the requested argv before our reply.
			// Run's generic transport classification has no knowledge of that
			// boundary, so discard its completion-unknown diagnostic here.
			if group := stdout.groupID(); group > 1 {
				rc.terminateRemoteGroup(ctx, group)
			}
			cause := runErr
			if transportErr, ok := errors.AsType[*remote.Error](runErr); ok {
				cause = transportErr.Err
			}
			return rc.fail(rec, reasonWorkerUnavailable, &remote.Error{
				Kind: remote.RemoteUnavailable, Op: "command wrapper", Host: rc.client.Host, Err: cause,
			})
		}
		// Completion is unknown after a transport failure, so artifacts are not
		// pulled and the command is never re-run: a partially written output
		// copied back would look authoritative, and a retry could duplicate side
		// effects the worker has already had (FR-011, ERR-006).
		rec.observeRemoteUncertain()
		rc.terminateRemoteGroup(ctx, stdout.groupID())
		if ctx.Err() != nil {
			return rc.fail(rec, reasonCompletionUnknownCancelled, runErr)
		}
		return rc.fail(rec, reasonCompletionUnknown, runErr)
	}

	if !stdin.sentGoAhead() {
		// No go-ahead was sent, so the requested command did not run and its
		// status is not what `code` carries — the wrapper's own no-proven-hold
		// status is. Both branches below are ERR-012 `exclusion_lost` at the
		// same pre-command status, and they are kept apart because the
		// diagnostic must name which party could not prove the hold.
		if cancelled := rc.cancellation(ctx, rec, phaseExecute); cancelled != nil {
			// Cancelling the invocation kills this run's own holder, so an
			// observation taken at the answer can be the caller's own Ctrl-C
			// arriving as a dead holder. ERR-008 outranks ERR-012 there and
			// nothing started either way (PV-T3-004, PV-T4-006).
			return rc.fail(rec, reasonPreCommandCancelled, cancelled)
		}
		if loss, withheld := answer.withheld(); withheld {
			return failExclusionLost(rec, phaseExecute, spanLostError(phaseExecute, loss))
		}
		// The wrapper itself proved nothing: it could not open the object,
		// could not take the lock, read no complete token, or holds a different
		// object than the span began on (EC-033).
		return failExclusionLost(rec, phaseExecute, fmt.Errorf(
			"the remote command wrapper proved no hold on the workspace exclusion object for %s and started nothing (wrapper status %d)",
			paths.workspace, code))
	}

	rec.observeCommandResult(code, "started")
	rec.observeOutcome(reasonCommandExit)
	if code == exitCommandNotFound {
		rc.reportMissingTool(ctx, final, inv.opts.shellSet, paths, rc.workerToolProbe())
	}
	// The command has completed and its status is known, so a loss observed
	// from here on can never make the invocation completion-unknown: it decides
	// only whether the retrieval may still run (ERR-013, EC-029, EC-030).
	// Caller cancellation outranks it for the reason [runContext.pull] states:
	// cancelling kills this run's own holder.
	if loss := observeSpanLoss(span); loss.lost && ctx.Err() == nil {
		return rc.refuseRetrievalAfterSpanLoss(inv, code, loss, "before it began", rec)
	}
	return rc.pull(ctx, syncer, inv, code, span, rec)
}

// spanLoss is one liveness observation of the run's span holder.
//
// It deliberately carries no line the holder wrote: the holder's only protocol
// line carries the generation token, so a cause assembled from its stdout could
// put that token into a diagnostic REQ-028 forbids it to reach — the token is
// a stdin-carried value precisely because no output surface may name it (plan
// D-002). The cause is
// therefore derived from the session's own classified outcome alone.
type spanLoss struct {
	lost bool

	// cause is the holder's exit as internal/remote classified it, empty when
	// the channel closed before a result was published.
	cause string
}

// observeSpanLoss is FR-031's mandatory liveness observation: one non-blocking
// drain of the holder's channel, immediately before the client answers.
//
// Why it exists at all. Holder loss reaches this client asynchronously, so
// without a drain "the loss had not been observed yet" could always be
// satisfied by simply not looking, and the fail-closed half of ERR-012 would be
// unreachable in practice — a client would answer "go ahead" for a holder whose
// death was already sitting in its own pipe. The drain removes that excuse
// while leaving the boundary honest: a death that has not reached this process
// is still ERR-013 and not this row, because no notification is atomic with the
// answer and a client cannot act on knowledge it does not have.
//
// Why it never blocks and never polls. A healthy holder must not delay the
// invocation by one scheduling quantum, and a poll loop would turn "already
// observed" into "observed if I wait long enough", which is the boundary this
// function exists to keep fixed. One pass, whatever it finds, is the whole
// contract.
//
// A nil session is not observable and is reported as no loss. Only the focused
// wrapper integrations construct such a holder; every lifecycle path carries a
// live session by construction, since [runContext.acquireSpan] returns only
// once the worker reported the hold.
func observeSpanLoss(span *spanHolder) spanLoss {
	if span == nil || span.session == nil {
		return spanLoss{}
	}
	var loss spanLoss
drain:
	for {
		select {
		case _, open := <-span.session.Lines():
			// A closed channel is a definitive end of the holder's output,
			// which internal/remote publishes only after the holder has exited:
			// it is the loss itself. Any line delivered before it is discarded
			// rather than reported (see the type comment).
			if !open {
				loss.lost = true
				break drain
			}
		default:
			break drain
		}
	}
	if res, exited := span.session.Exit(); exited {
		loss.lost = true
		loss.cause = fmt.Sprintf("the holder exited %d", res.Code)
		if res.Err != nil {
			loss.cause = fmt.Sprintf("%s: %v", loss.cause, res.Err)
		}
	}
	return loss
}

// spanLostError is the diagnostic for a hold observed lost, naming the phase in
// which the client observed it and the worker-reported cause where there was
// one. It names no workspace path component beyond what the caller passes and
// never the triple.
func spanLostError(phase string, loss spanLoss) error {
	if loss.cause == "" {
		return fmt.Errorf("the workspace exclusion span was lost and the loss was observed during %s; nothing further was transferred, started, or retrieved", phase)
	}
	return fmt.Errorf("the workspace exclusion span was lost during %s (%s); nothing further was transferred, started, or retrieved", phase, loss.cause)
}

// failExclusionLost records one ERR-012 fail-closed outcome.
//
// It exists beside [runContext.fail] rather than inside it because
// `exclusion_lost` is the one reason with no fixed status: the status is the
// observing phase's, so it cannot come from statusForReason (plan D-003).
func failExclusionLost(rec *runRecorder, phase string, err error) (int, error) {
	rec.observeOutcome(reasonExclusionLost)
	return exclusionLostStatus(phase), err
}

// holdAnswer is the client's half of the proven-hold handshake: it decides,
// once, whether to send the go-ahead or withhold it.
//
// The decision belongs here rather than at the call site because the report
// arrives on the stdout-copying goroutine while the status is classified on the
// goroutine that drove Run, and both need the observation the decision was
// taken on.
type holdAnswer struct {
	span  *spanHolder
	stdin *wrapperStdin

	mu   stdsync.Mutex
	loss spanLoss
}

// decide answers the report, draining the holder's channel first.
//
// Withholding is expressed by closing the wrapper's stdin: the wrapper reads
// end of stream where the go-ahead would be and exits having started nothing,
// which is what makes "no command started" an enforceable observation rather
// than a claim about the unobservable instant of exec. A go-ahead once sent is
// never withdrawn — there is deliberately no path here that revokes one.
func (a *holdAnswer) decide() {
	loss := observeSpanLoss(a.span)
	a.mu.Lock()
	a.loss = loss
	a.mu.Unlock()
	if loss.lost {
		slog.Debug("withholding the go-ahead: the exclusion span was already observed lost", "cause", loss.cause)
		a.stdin.closeWrite()
		return
	}
	a.stdin.goAhead()
}

// withheld reports the observation the answer was taken on, and whether it
// withheld the go-ahead.
func (a *holdAnswer) withheld() (spanLoss, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.loss, a.loss.lost
}

// refuseRetrievalAfterSpanLoss reports an ERR-013 loss observed at or after the
// answer, with the requested command's own status already known.
//
// The command is never cancelled and never becomes completion-unknown: the
// wrapper's own shared hold covered it for its whole lifetime, so the workspace
// stayed excluded from removal whatever became of the separate holder. What the
// loss does end is the retrieval phase, which nothing then covers — the wrapper
// released its hold when it exited — so a requested `--pull` is refused or
// aborted and any bytes already written are left in place and disclosed
// (EC-030, EC-031).
//
// when names whether the retrieval was refused before it began or aborted in
// flight, which ERR-013 requires recorded.
func (rc *runContext) refuseRetrievalAfterSpanLoss(
	inv targetInvocation, code int, loss spanLoss, when string, rec *runRecorder,
) (int, error) {
	slog.Warn("the workspace exclusion span ended before the invocation finished",
		"cause", loss.cause, "command_status", code, "pull_requested", len(inv.opts.pull) > 0)
	if len(inv.opts.pull) == 0 {
		// Nothing to refuse: the command's own status passes through under
		// IR-005 with reasonCommandExit, and the loss is reported as a warning
		// and recorded rather than turned into a rexec failure.
		fmt.Fprintln(os.Stderr, spanLostWarning(code, loss))
		return code, nil
	}
	rec.enterPhase(phasePull)
	rec.observePullOutcome(reasonPullRefusedExclusionLost)
	fmt.Fprintln(os.Stderr, spanLostWarning(code, loss))
	err := fmt.Errorf(
		"the remote command exited %d, and artifact retrieval was refused %s because the workspace exclusion span was lost: rerun with the same --pull to retrieve the artifacts under a fresh span",
		code, when)
	if code == 0 {
		// ERR-007's precedence: returning 0 would claim outputs the caller does
		// not have, so the refusal owns the status and the outcome.
		rec.observeOutcome(reasonPullRefusedExclusionLost)
		return pullRefusedExclusionLostStatus(code), err
	}
	// The command's own failure stays primary and the outcome stays
	// command_exit; the refusal is recorded beside it, exactly as ERR-007
	// already reconciles a failed command with a failed pull.
	return pullRefusedExclusionLostStatus(code), err
}

// spanLostWarning is the stderr line ERR-013 requires. It states the observed
// command status, because that status is what the caller must act on and it is
// no longer the process's own exit status once a refusal overrides it.
func spanLostWarning(code int, loss spanLoss) string {
	detail := ""
	if loss.cause != "" {
		detail = " (" + loss.cause + ")"
	}
	return fmt.Sprintf(
		"rexec: the workspace exclusion span ended before this invocation finished%s; the requested command was left to finish and exited %d",
		detail, code)
}

// The remote command group contract (ERR-009).
//
// Closing an ssh channel does not signal the remote command when no PTY was
// allocated: sshd signals the session shell, and a command that never reads
// stdin or writes stdout — `sleep 300`, a linker — never notices the closed
// pipes either. Observed live on the worker (2026-08-10): a cancelled
// `rexec -- sleep 300` exited 23 correctly while the remote sleep survived,
// orphaned to PPID 1. rexec must therefore know the command's remote process
// group and kill it over a second connection; allocating a PTY instead is
// refused because it would merge the command's stdout and stderr and rewrite its
// bytes (FR-010).
//
// The wrapper is two shells deep, and the depth is load-bearing.
//
// runGroupLeaderScript is the inner one: setsid makes it a session leader, so
// its own $$ is the process group id of everything the command goes on to fork,
// and it reports that id before exec'ing the command — the id is therefore on
// the wire before the command can produce a single byte, however instantly it
// exits or however empty it is. Reading the id from the leader rather than
// observing a pid from outside is also what makes the later kill safe: a pid
// that is not a group leader would name some other group, possibly the worker's
// own login session.
//
// runGroupScript is the outer one, and it exists solely to keep setsid out of
// leader position. setsid forks instead of exec'ing when it is already a process
// group leader, and its parent then exits immediately, so ssh reports that
// parent's status rather than the command's: `rexec -- sh -c 'exit 7'` returned
// 0 against the worker while the wrapper ran setsid directly (observed
// 2026-08-10). Leadership is not hypothetical there — sshd's session shell is a
// session leader and dash execs the last command of the remote command string in
// place — so the outer script runs setsid as a non-final command and propagates
// its status explicitly. A future edit that makes the setsid line the last
// command of this script reintroduces exactly that lost status.
//
// The preamble printf runs in a subshell so the bytes reach the channel through
// a process exit, which no shell can lose the way an unflushed stdio buffer can
// be lost across exec.
//
// The leader script holds two independent worker-visible holds for the
// command's whole lifetime, and they are not interchangeable.
//
// The EXCLUSION HOLD (fd 7) is custody. The wrapper opens the workspace's
// exclusion object, proves under its own shared lock that the object it holds
// is the same one the client's span holder acquired — same device, same inode,
// same generation token — and holds it shared until it exits, which is what
// makes the workspace unremovable for as long as the requested command is alive
// whatever becomes of that separate holder (FR-031 **Execution hold**).
//
// The STAMP LEASE (fd 9) is a signal, never custody, and nothing above rests on
// it (REQ-024). It is retained exactly as released for one reason: a
// pre-v0.6.0 `reclaim`, which opens no exclusion object, still honors it on its
// pre-removal recheck. It cannot be custody, because the stamp's inode is
// replaced by ordinary use — a concurrent `clean --cache` can unlink it under a
// running wrapper, leaving this wrapper locked on the discarded inode while
// another party locks its replacement, which is the two-inode defeat FR-031
// rejects (plan D-015). It also binds `reclaim` only and never `clean --all`.
//
// Why the lease exists at all: internal/remote/stamp.go only touches
// [remote.WorkspaceStampName] before synchronization, so a command that runs
// for hours leaves a stamp that ages the whole time it is working. The wrapper
// opens the stamp on fd 9, takes a SHARED flock before the command starts, and
// never closes it: the lock is released by process exit, including SIGKILL and
// host loss, which is exactly the set of endings no trap can cover. It is
// shared so that concurrent invocations from one checkout can hold it together.
// The EXIT trap touches the stamp again so its mtime records when the command
// ended rather than when it started.
//
// Cross-file contract with the removal script in cmd/rexec/reclaim.go: that
// script must probe the same file with `flock -n -x` and skip any workspace
// whose probe fails, in addition to re-checking the stamp against the cutoff.
// A shared lock here with no exclusive probe there buys nothing, and a name
// change on either side (the basename comes from [remote.WorkspaceStampName],
// declared in internal/remote/stamp.go) silently disables the lease.
//
// Why the go-ahead travels on stdin, and not as an operand or on stderr (plan
// D-002): argv is persisted verbatim by internal/remote/ops.go's debug record
// into `.rexec/diagnostics.log`, and neither the token nor the triple may reach
// such a record (REQ-028); stderr is caller-visible output, so using it would
// be a new output mode FR-031 forbids. Stdout already carries a filtered
// sentinel, which is the released precedent for the wrapper's report, and stdin
// is the only remaining client-to-wrapper direction. [remote.Client.SSHArgs]
// requests no pty, so the remote standard input is a pipe and a POSIX `read`
// consumes no byte past the newline: the caller's own stream reaches the
// requested command intact behind the two preamble lines.
//
// What the exclusion hold does NOT close, stated rather than defended away.
//
// The guarantee is conditional on participation: it holds for a workspace only
// while every client touching it implements FR-031, because a protocol binds
// only its participants. A released pre-v0.6.0 client honors the stamp and the
// age threshold and takes no lock at all, which is the v0.5.0 status quo rather
// than a regression, and is exactly why the stamp lease above is retained.
//
// Both descriptors are inherited by the requested command and by everything it
// forks. That is accepted deliberately: a command that closes or rewrites fd 7
// or fd 9 forfeits its own invocation's custody and nothing else, whereas
// dropping either before exec would reopen the removal race they exist to
// close. The same boundary covers a command that overwrites the exclusion
// object's token with another well-formed value — caller-authoritative
// forfeiture, not a detected fault.
//
// Scratch creation and removal are symlink-safe even though the requested
// command can write its compact workspace namespace. The reported root and
// token parent are refused as symlinks or non-directories, the parent's full-
// identity marker fences truncated-token collisions, and the invocation leaf
// is created WITHOUT -p so a collision is never adopted.
//
// The cleanup then removes the leaf only when all of: the parent is still not a
// symlink, the leaf is still not a symlink and is still a directory, and the
// leaf's freshly resolved path lies under the SETUP-TIME resolved parent. The
// last two conditions are what an ancestor swap defeats separately — `mv
// scratch scratch.real && ln -s /elsewhere scratch` leaves a leaf that is a
// real directory reached through a symlinked ancestor — so both are checked and
// the parent is not re-resolved at cleanup (H4). Without them `rm -rf` follows
// the planted link and deletes somewhere else entirely on the worker.
//
// The leaf is deleted with [remote.RemoveTreeShellFunctions]' rexec_remove_tree,
// not a bare `rm -rf`: a requested command that leaves a read-only directory in
// its TMPDIR (a Go module cache, a test fixture's `dr-xr-xr-x` home) would
// otherwise leave the whole invocation directory behind on every run, which is
// how the residue that wedged `reclaim` on the worker accumulated (bug 024). The
// repair pass runs only after a failed rm and only restores directory modes
// below the already-validated leaf.
//
// LIMITATION (Codex round-3 review), and not one FR-031 closes: the checks
// above are validated at cleanup TIME, not held across it — there is no lock
// protecting the window between the check and the `rm -rf`. A background
// descendant the command left running (e.g. a detached daemon it spawned) can
// swap the parent for a symlink after cleanup's checks pass but before
// `rm -rf` walks it, and redirect the removal. The worker runs
// caller-authoritative code, and nothing here defends against that command's
// own descendants racing its own cleanup — only against an unrelated,
// uninvolved path being reached by mistake. The exclusion hold is orthogonal:
// it excludes whole-workspace removal by another rexec operation, not a
// command's own descendants rearranging the tree under its own TMPDIR.
//
// Cross-file contract with [groupPreamble], which strips exactly this line from
// the command's stdout, and with [remote.Client.TerminateGroup], which signals
// the reported id as a group. Changing the sentinel, the field order or the
// stream requires changing both counterparts in the same commit.
//
// Requirements beyond the POSIX shell: util-linux `flock(1)` for the lease and
// GNU `readlink -f` for the cleanup containment check, plus GNU `find` and
// `chmod` for the cleanup's read-only-tree repair, all guaranteed by the
// Debian worker baseline the compatibility probe validates.
// wrapperExitNoProvenHold is the wrapper's own status for every no-proven-hold
// outcome: an unusable object, a lock it could not take, a token that is not
// complete, a triple that differs, or a go-ahead that never arrived. It is the
// wrapper's report of why it started nothing and is never the requested
// command's status, because the requested command provably never ran.
//
// The client does not classify on it: the discriminator is whether the client
// ever sent the go-ahead, which is the only boundary FR-031 makes observable.
// The status exists so a worker-side diagnostic can say which wrapper failed.
const wrapperExitNoProvenHold = 71

// wrapperExitNoProvenHoldText is the same status as shell text, because the
// leader script below is a const expression and strconv is not available in
// one. TestWrapperExitStatusTextMatches pins the two together.
const wrapperExitNoProvenHoldText = "71"

const (
	runGroupSentinel = "rexec-run-pgid "

	// runHoldSentinel is the whole proven-hold report: one fixed line, on the
	// same filtered stdout as the process-group line and carrying no field at
	// all. It deliberately carries neither the identity triple nor the token,
	// because stdout is a stream a caller can capture and a diagnostic can
	// quote, and REQ-028 forbids either value on any such surface; the client
	// already knows the triple it supplied, so a report that merely says "the
	// triple I hold equals the one you sent" is complete.
	runHoldSentinel = "rexec-run-hold"

	// runGoAheadLine is the client's answer, the second line of the wrapper's
	// stdin preamble. Withholding it is expressed by ending that stream without
	// it, so the wrapper distinguishes "start" from "stop" without a second
	// vocabulary.
	runGoAheadLine = "rexec-run-go"

	runGroupScript = `inner=$1; sentinel=$2; shift 2
setsid sh -c "$inner" rexec-group "$sentinel" "$@"
status=$?
exit "$status"`

	runGroupLeaderScript = `pgid=$$
( printf '%s%s\n' "$1" "$pgid" )
scratch=$2
stamp=$3
workspace=$4
object=$5
holdline=$6
goahead=$7
deadline=$8
parent=${scratch%/*}
root=${parent%/*}
workspace_identity=${workspace##*/}
owner="$parent/` + worker.ScratchOwnerFileName + `"
shift 8

` + remote.ExclusionShellFunctions + `
` + remote.RemoveTreeShellFunctions + `

# FR-031 execution hold and proven-hold handshake, run before the workspace
# lease and the scratch setup so that a wrapper which cannot prove custody has
# created nothing, leased nothing, and started nothing.
#
# Line one of the two-line stdin preamble carries the identity triple the span
# holder reported. It arrives on stdin rather than in argv because argv is
# persisted verbatim -- internal/remote/ops.go logs it at debug level into
# .rexec/diagnostics.log -- and the token must reach no such record (REQ-028).
# A POSIX read consumes no byte past the newline from a pipe, and SSHArgs never
# requests a pty, so the caller's own stdin reaches the requested command below
# byte for byte.
rexec_dev=''
rexec_ino=''
rexec_token=''
read -r rexec_dev rexec_ino rexec_token || exit ` + wrapperExitNoProvenHoldText + `
canonical=$(rexec_exclusion_canonical "$workspace" "$object") || exit ` + wrapperExitNoProvenHoldText + `
# lstat first, then the read-only open and the descriptor verification under the
# open-and-verify deadline; the shared flock is taken outside it, because a wait
# behind a legitimate exclusive hold is contention rather than a hang and must
# never be cut short (FR-031 Containment, Bounded open and verification).
rexec_exclusion_open "$object" "$canonical" "$deadline" ` + wrapperExitNoProvenHoldText + ` || exit ` + wrapperExitNoProvenHoldText + `
flock -s 7 || exit ` + wrapperExitNoProvenHoldText + `
# The token is read from the locked descriptor under that same lock: a token
# read without a held lock proves nothing (FR-031 Publication). The read is
# rexec_exclusion_read_token rather than a bare read, so the WHOLE descriptor
# is judged: a valid token followed by anything -- a line a requested command
# appended, or unterminated trailing bytes -- is malformed and fails closed,
# which a first-line reader would have accepted.
rexec_exclusion_read_token || exit ` + wrapperExitNoProvenHoldText + `
held_token=$rexec_object_token
held_identity=$(rexec_exclusion_identity || :)
# All three components, never the path: the path resolves just as well to a
# replacement object bootstrapped after a removal, and a freed inode number is
# reusable by that very replacement (EC-033).
[ "$held_identity" = "$rexec_dev $rexec_ino" ] || exit ` + wrapperExitNoProvenHoldText + `
[ "$held_token" = "$rexec_token" ] || exit ` + wrapperExitNoProvenHoldText + `
# Post-lock revalidation, and the triple above cannot stand in for it: an object
# UNLINKED between this wrapper's open and its lock still matches its own triple
# forever, because device, inode and token are properties of the descriptor and
# survive the last link's removal. Without this check a wrapper could report a
# proven hold -- and run -- inside a workspace an exclusive remover had already
# renamed away and deleted, holding a lock no other party can see. Revalidation
# is what ties the locked descriptor back to the workspace-root path; it is
# bounded by its own contract (a fixed retry count), so it cannot delay the
# handshake indefinitely, and any failure means no proven hold at all.
rexec_exclusion_revalidate "$object" || exit ` + wrapperExitNoProvenHoldText + `
printf '%s\n' "$holdline"
# Nothing starts until the client answers. An ended stream, or any line that is
# not the go-ahead, means the go-ahead was withheld: the wrapper exits having
# started nothing, which is what makes "no command started" enforceable rather
# than an assertion about the unobservable instant of exec.
rexec_go=''
read -r rexec_go || exit ` + wrapperExitNoProvenHoldText + `
[ "$rexec_go" = "$goahead" ] || exit ` + wrapperExitNoProvenHoldText + `
# fd 7 stays open, unlocked by nothing but this shell's death, for the whole of
# the wrapper's lifetime, and is inherited by the requested command exactly as
# fd 9 below is: a command that closes it forfeits its own invocation's custody
# and nothing else, whereas dropping the hold before exec would reopen the
# removal race the hold exists to close (FR-031 Execution hold).
# The lease descriptor this wrapper keeps for its whole life is opened HERE,
# and the open is guarded rather than probed. POSIX makes a redirection failure
# on a SPECIAL builtin fatal to the shell running it, and exec is one: this
# shell has by now REPORTED ITS HOLD AND READ THE GO-AHEAD, so a stamp that
# cannot be opened for append (ENOSPC, EACCES, an entry that is not an
# appendable regular file) would kill it before "$@" ever ran, and the client --
# already committed to starting the command -- would record the dead shell's own
# status as the requested command's command_exit with execution marked started.
#
# command is what removes that fatality: XCU 2.14 makes a redirection error on
# a special builtin fatal "unless the special built-in utility is preceded by
# command", and command exec still binds the descriptor in THIS shell because
# command runs a builtin in the current execution environment. Verified live on
# the worker's own /bin/sh (dash 0.5.12) and on bash 5.2.
#
# A subshell probe followed by a bare retained open -- the released form -- is
# deliberately NOT used, and adding one back would reopen the defect this
# closes: the descriptor probed and the
# descriptor retained were two different opens, so an entry replaced between
# them (a last-used swapped for a directory by a concurrent shared holder's
# command) passed the probe and then killed the shell on the open that mattered
# (2026-08-31 Codex re-review, F6). One guarded open has no such window.
#
# The 2>/dev/null is on the BRACE GROUP rather than on the redirection because
# redirections are applied left to right: written as command exec 9>>"$stamp"
# 2>/dev/null the open fails before stderr is redirected, and the shell's
# diagnostic -- which names the stamp path -- escapes to the client. A brace
# group is not a subshell, so the descriptor survives the group.
#
# Residual bound, deliberate: 70 is this wrapper's own setup-failure status and
# is reported as the command's status once the go-ahead has been read, so a
# requested command that itself exits 70 is indistinguishable from a setup
# failure here. The diagnostic on stderr is what separates them; a distinct
# out-of-band channel would need a third protocol line, which the handshake
# deliberately does not have.
if ! { command exec 9>>"$stamp"; } 2>/dev/null; then
  printf 'rexec: cannot open the workspace lease %s\n' "$stamp" >&2
  exit 70
fi
if ! flock -s 9; then
  printf 'rexec: cannot lease the workspace through %s\n' "$stamp" >&2
  exit 70
fi
if [ -L "$root" ] || [ ! -d "$root" ]; then
  printf 'rexec: refusing to use %s: the scratch root is a symlink or not a directory\n' "$root" >&2
  exit 70
fi
if ! { command exec 8<"$root"; } 2>/dev/null || ! flock -x 8; then
  printf 'rexec: cannot lock the scratch root %s. Check the SSH account permissions and run the worker installer with --check.\n' "$root" >&2
  exit 70
fi
if [ -L "$parent" ] || { [ -e "$parent" ] && [ ! -d "$parent" ]; }; then
  printf 'rexec: refusing to use %s: the scratch parent is a symlink or not a directory\n' "$parent" >&2
  exit 70
fi
if [ ! -e "$parent" ]; then
  mkdir -m 700 -- "$parent" || exit 70
  if ! printf '%s\n' "$workspace_identity" > "$owner" || ! chmod 600 -- "$owner"; then
    rm -rf -- "$parent"
    exit 70
  fi
fi
if [ -L "$owner" ] || [ ! -f "$owner" ] || [ "$(cat -- "$owner" 2>/dev/null)" != "$workspace_identity" ]; then
  printf 'rexec: refusing scratch workspace token collision at %s\n' "$parent" >&2
  exit 70
fi
exec 8<&-
# Resolve the parent ONCE, here, and never again: the cleanup below compares
# against this value. Resolving it at cleanup time instead would ask the
# question of whatever the parent has become, so a command that replaced the
# parent with a symlink to /etc mid-run would have its own new answer accepted
# and rm -rf run outside the workspace (H4). It has to come after the mkdir -p
# because readlink -f needs every component but the last to exist.
realparent=$(readlink -f -- "$parent" 2>/dev/null || :)
[ -n "$realparent" ] || exit 70
mkdir -m 700 -- "$scratch" || exit 70
chmod 700 -- "$scratch" || exit 70
TMPDIR=$scratch
export TMPDIR
cleanup() {
  status=$?
  trap - EXIT HUP INT TERM
  real=$(readlink -f -- "$scratch" 2>/dev/null || :)
  if [ -n "$real" ] && [ ! -L "$parent" ] && [ ! -L "$scratch" ] && [ -d "$scratch" ]; then
    case "$real" in
      "$realparent"/?*) rexec_remove_tree "$real" ;;
    esac
  fi
  touch -- "$stamp" 2>/dev/null || :
  exit "$status"
}
trap cleanup EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM
"$@"
status=$?
exit "$status"`
)

// groupedArgv wraps argv in the process-group reporter above.
//
// setsid is baseline-guaranteed: the compatibility probe refuses a worker
// without it (internal/worker, SPEC-8T82 FR-001). Argument boundaries survive
// because argv arrives as separate operands and is passed on and re-executed
// with "$@" at both levels. The inner shell stays alive instead of exec'ing the
// command so its EXIT and signal traps can remove the invocation-scoped TMPDIR;
// the outer shell still propagates the requested command's status unchanged.
//
// scratch is the invocation's complete compact directory. Its workspace-token
// parent is created under a short worker-reported root, while the invocation
// leaf is created without -p and is never adopted after a collision.
//
// stamp is the workspace's [remote.WorkspaceStampName] file, passed as a path
// rather than derived in the shell so the basename never becomes a literal the
// worker and internal/remote/stamp.go could disagree about. The wrapper leases
// the workspace through it for the command's whole lifetime.
func groupedArgv(argv []string, scratch, stamp string, hold wrapperHold) []string {
	wrapped := make([]string, 0, len(argv)+11)
	wrapped = append(wrapped, "sh", "-c", runGroupScript, "rexec-run", runGroupLeaderScript, runGroupSentinel,
		scratch, stamp, hold.workspace, hold.object, runHoldSentinel, runGoAheadLine,
		strconv.Itoa(int(remote.ExclusionOpenVerifyDeadline.Seconds())))
	return append(wrapped, argv...)
}

// wrapperHold names the exclusion object the wrapper must prove custody of.
//
// Both values are worker paths derived by the client and passed as operands,
// never re-derived in the shell, so the wrapper and internal/remote cannot
// disagree about the object's basename. Neither carries a secret: the identity
// triple travels on stdin (REQ-028) and nothing in this struct reaches it.
type wrapperHold struct {
	// workspace is the workspace root directory, resolved on the worker to the
	// canonical path the opened descriptor must match.
	workspace string
	// object is the exclusion object's path inside that workspace.
	object string
}

// wrapperHoldFor derives the wrapper's hold operands from the run's paths.
func wrapperHoldFor(paths runPaths) wrapperHold {
	return wrapperHold{workspace: paths.workspace, object: remote.ExclusionObjectPath(paths.workspace)}
}

// wrapperStdin is the client half of the two-line stdin preamble: the identity
// triple the span holder reported, then — once the wrapper has reported a
// proven hold — the go-ahead, and then the caller's own stream unaltered
// (FR-031 Identity propagation, plan D-002).
//
// It is a real pipe rather than an io.Reader handed to os/exec, and that is
// load-bearing. os/exec interposes a copy goroutine for any stdin that is not
// an *os.File, and Cmd.WaitDelay then bounds that goroutine after the child
// exits: every run whose caller keeps stdin open — an interactive terminal is
// the ordinary case — would pay that delay and come back with ErrWaitDelay
// instead of the command's own status. Writing into a pipe the child owns
// keeps the released status pass-through exactly as it was.
//
// Why the go-ahead cannot simply be written up front: it is an answer. The
// wrapper must have proved custody before the client commits to starting the
// command, so line two is written only when the report arrives, and a client
// that withholds it closes the write end instead — which the wrapper reads as
// end of stream and exits without starting anything.
type wrapperStdin struct {
	// child is the read end handed to the transport; caller keeps its own end.
	child *os.File
	w     *os.File
	// caller is the invocation's own standard input, spliced in after the
	// go-ahead. It is copied by this type rather than dup'ed, because the
	// preamble and the caller's bytes must share one stream.
	caller io.Reader

	once stdsync.Once
	sent atomicBool
	// closeOnce guards the write end against the double close of a normal
	// return racing the splice goroutine's own end-of-stream close.
	closeOnce stdsync.Once
}

// newWrapperStdin opens the pipe and writes line one immediately.
//
// Line one is written before the transport starts, which is safe because a
// pipe's buffer far exceeds one identity line, so no reader is needed yet.
func newWrapperStdin(triple remote.IdentityTriple, caller io.Reader) (*wrapperStdin, error) {
	child, w, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("preparing the remote command's standard input: %w", err)
	}
	s := &wrapperStdin{child: child, w: w, caller: caller}
	// The triple is written and never logged: it carries the generation token
	// (REQ-028).
	if _, err := fmt.Fprintf(w, "%d %d %s\n", triple.Device, triple.Inode, triple.Token); err != nil {
		s.close()
		return nil, fmt.Errorf("sending the exclusion identity to the remote command: %w", err)
	}
	return s, nil
}

// goAhead answers a proven-hold report: it writes line two and then splices the
// caller's own stdin behind it.
//
// It is idempotent and safe to call from the stdout-copying goroutine. The
// splice runs on its own goroutine because the caller's stdin may never end;
// closing the write end is what releases it, and a blocked copy holds nothing
// this invocation needs.
func (s *wrapperStdin) goAhead() {
	s.once.Do(func() {
		if _, err := io.WriteString(s.w, runGoAheadLine+"\n"); err != nil {
			slog.Debug("sending the go-ahead to the remote command wrapper", "error", err)
			return
		}
		s.sent.set()
		go func() {
			if s.caller != nil {
				_, _ = io.Copy(s.w, s.caller)
			}
			// End of the caller's stream is end of the command's stdin.
			s.closeWrite()
		}()
	})
}

// sentGoAhead reports whether the client ever committed to starting the
// requested command. It is the client-side half of FR-031's start boundary: no
// go-ahead means the wrapper started nothing, whatever else happened.
func (s *wrapperStdin) sentGoAhead() bool { return s.sent.get() }

func (s *wrapperStdin) closeWrite() {
	s.closeOnce.Do(func() { _ = s.w.Close() })
}

// close releases both ends. The read end is the client's own copy of the
// descriptor the transport duplicated into the child, so closing it after the
// run neither disturbs the child nor leaks a descriptor per invocation.
func (s *wrapperStdin) close() {
	s.closeWrite()
	_ = s.child.Close()
}

// atomicBool is a mutex-guarded flag rather than sync/atomic so that this file
// keeps one concurrency vocabulary; it is written once and read once.
type atomicBool struct {
	mu stdsync.Mutex
	v  bool
}

func (b *atomicBool) set() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.v = true
}

func (b *atomicBool) get() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.v
}

// maxGroupPreamble bounds how many bytes may be withheld while the preamble is
// still undecided. It is far above the longest well-formed line and exists only
// so that a transport writing a long unterminated first line cannot stall the
// caller's stdout indefinitely.
const maxGroupPreamble = 256

// groupPreamble forwards the remote command's stdout to dst after removing the
// two protocol lines [runGroupLeaderScript] writes ahead of it — the process
// group id and the proven-hold report — and records what each carries.
//
// The caller's stdout must receive exactly the command's own bytes, so this is a
// filter rather than a parser of command output: it inspects only the bytes
// before each protocol line's newline, and any stream that does not begin with
// the expected sentinel is passed through untouched — including one where the
// wrapper never ran because the transport failed first, and one where the
// wrapper failed to prove a hold and therefore never reported.
//
// Ordering is guaranteed by the wrapper rather than assumed here: the group id
// is printed before anything else, the report follows it, and the requested
// command cannot write a byte until the client has answered the report, so no
// command output can ever be mistaken for either line.
//
// The mutex is not decorative. os/exec copies the child's output on its own
// goroutine, while groupID, provenHold and flush are called from the goroutine
// that drove Run once it returns.
type groupPreamble struct {
	dst io.Writer

	// onProvenHold is called exactly once, on the stdout-copying goroutine, the
	// moment the wrapper's report is classified. It is how the report reaches
	// the client's answer: the go-ahead cannot be sent before this fires, which
	// is what makes "the command had not started" decidable (FR-031 Proven
	// hold). A nil value disables the handshake's client half, which is what
	// the tests exercising the released filter alone use.
	onProvenHold func()

	mu stdsync.Mutex
	// buf holds the bytes withheld while a protocol line is still undecided; it
	// is empty once stage reaches preambleDone.
	buf   []byte
	stage preambleStage
	// notified records that onProvenHold has already run, so a second Write
	// cannot answer the same report twice.
	notified bool
	pgid     int
	proven   bool
}

// preambleStage is which protocol line the filter is still looking for.
type preambleStage int

const (
	preambleGroupID preambleStage = iota
	preambleProvenHold
	preambleDone
)

func (g *groupPreamble) Write(p []byte) (int, error) {
	n, notify, err := g.write(p)
	// Called outside the mutex: the callback writes the go-ahead into the
	// wrapper's stdin, and holding this filter's lock across another stream's
	// write is how one blocked pipe would stall the other.
	if notify != nil {
		notify()
	}
	return n, err
}

func (g *groupPreamble) write(p []byte) (int, func(), error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.stage == preambleDone {
		n, err := g.dst.Write(p)
		return n, nil, err
	}

	g.buf = append(g.buf, p...)
	notify := g.resolve()
	if g.stage != preambleDone {
		return len(p), notify, nil
	}
	rest := g.buf
	g.buf = nil
	if len(rest) == 0 {
		return len(p), notify, nil
	}
	// The count reported is always the caller's own, because the buffered bytes
	// it is now paying for were already acknowledged by an earlier call.
	_, err := g.dst.Write(rest)
	return len(p), notify, err
}

// resolve classifies as many of the withheld protocol lines as the buffer
// allows, returning the callback the caller must run once it has released the
// mutex. When stage reaches preambleDone, buf holds exactly the bytes still
// owed to dst: empty, the remainder after the consumed lines, or the whole
// buffer for a stream that turned out not to carry them.
func (g *groupPreamble) resolve() func() {
	for {
		switch g.stage {
		case preambleGroupID:
			rest, end, state := g.peekLine(runGroupSentinel)
			switch state {
			case preambleNeedMore:
				return nil
			case preambleNoMatch:
				g.stage = preambleDone
				return nil
			}
			// A malformed id is not worth a diagnostic: the line is forwarded
			// like any other output and the invocation simply has no group to
			// kill. It also ends the classification, because a stream that did
			// not carry a well-formed group line is not this wrapper's.
			pgid, err := strconv.Atoi(rest)
			if err != nil {
				g.stage = preambleDone
				return nil
			}
			g.pgid = pgid
			g.buf = g.buf[end+1:]
			g.stage = preambleProvenHold
		case preambleProvenHold:
			rest, end, state := g.peekLine(runHoldSentinel)
			// The report is the bare sentinel: a line carrying anything after
			// it is not this protocol's and is surrendered to the caller.
			if state == preambleNeedMore {
				return nil
			}
			if state == preambleNoMatch || rest != "" {
				g.stage = preambleDone
				return nil
			}
			g.buf = g.buf[end+1:]
			g.proven = true
			g.stage = preambleDone
			if g.notified || g.onProvenHold == nil {
				return nil
			}
			g.notified = true
			return g.onProvenHold
		default:
			return nil
		}
	}
}

// peekLineState is what the buffer can currently say about one protocol line.
type peekLineState int

const (
	preambleNeedMore peekLineState = iota
	preambleNoMatch
	preambleFound
)

// peekLine classifies the head of buf against one sentinel without consuming
// it, returning the text between the sentinel and the newline and that
// newline's index.
func (g *groupPreamble) peekLine(sentinel string) (string, int, peekLineState) {
	if len(g.buf) < len(sentinel) {
		// Still a possible prefix of the sentinel: withhold and wait for more.
		if bytes.HasPrefix([]byte(sentinel), g.buf) {
			return "", 0, preambleNeedMore
		}
		return "", 0, preambleNoMatch
	}
	if !bytes.HasPrefix(g.buf, []byte(sentinel)) {
		return "", 0, preambleNoMatch
	}
	end := bytes.IndexByte(g.buf, '\n')
	if end < 0 {
		if len(g.buf) <= maxGroupPreamble {
			return "", 0, preambleNeedMore
		}
		return "", 0, preambleNoMatch
	}
	return string(g.buf[len(sentinel):end]), end, preambleFound
}

// flush releases any withheld bytes. It must be called once the run has ended,
// because a stream that stopped mid-preamble leaves bytes the command did write
// still buffered here.
func (g *groupPreamble) flush() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	rest := g.buf
	g.buf, g.stage = nil, preambleDone
	if len(rest) == 0 {
		return nil
	}
	_, err := g.dst.Write(rest)
	return err
}

// groupID reports the remote process group the wrapper announced, or zero when
// no preamble arrived.
func (g *groupPreamble) groupID() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.pgid
}

// provenHold reports whether the wrapper reported a proven hold on the
// exclusion object. It is false for every wrapper that could not prove one, and
// for every run whose transport died before the report.
func (g *groupPreamble) provenHold() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.proven
}

// terminateRemoteGroup makes the bounded best-effort attempt to stop a command
// whose completion is already unknown.
//
// Nothing it observes may change the invocation's outcome: the caller has
// already classified the run as completion-unknown, and a kill that fails, or a
// group that had exited on its own, leaves that classification exactly as true
// as it was. A missing group id is the one case worth a warning, because it is
// the only one where rexec knowingly leaves a command it cannot address.
func (rc *runContext) terminateRemoteGroup(ctx context.Context, pgid int) {
	if pgid <= 0 {
		slog.Warn("the remote command never reported its process group; it may still be running",
			"host", rc.root.Remote.Host)
		return
	}
	if err := rc.client.TerminateGroup(ctx, pgid); err != nil {
		slog.Warn("terminating the remote command group failed",
			"host", rc.root.Remote.Host, "pgid", pgid, "error", err)
	}
}

// watchSpanLoss derives a context that is cancelled the moment the span
// holder's output channel closes, which internal/remote closes only after the
// holder has exited.
//
// It is the one place FR-031 needs a blocking wait on the holder rather than
// the non-blocking drain: EC-031 requires an in-flight retrieval to be aborted
// at once, and a check between transfers would let a whole unprotected transfer
// complete first. The returned stop function must be called before the caller
// uses the transfer's result, so the watcher cannot cancel a transfer that has
// already finished.
//
// A nil session cannot be watched and yields ctx unchanged, matching
// [observeSpanLoss]; only the focused wrapper integrations construct one.
func watchSpanLoss(ctx context.Context, span *spanHolder) (context.Context, func()) {
	if span == nil || span.session == nil {
		return ctx, func() {}
	}
	derived, cancel := context.WithCancel(ctx)
	stopped := make(chan struct{})
	go func() {
		for {
			select {
			case _, open := <-span.session.Lines():
				// Lines are discarded rather than reported for the reason
				// [spanLoss] states: the holder's protocol line carries the
				// token. A closed channel is the holder's death.
				if !open {
					cancel()
					return
				}
			case <-stopped:
				return
			}
		}
	}()
	return derived, func() {
		close(stopped)
		// Releases the derived context's own resources; the transfer is over by
		// the time any caller runs this.
		cancel()
	}
}

// pull retrieves the requested outputs after the command completed, whether it
// succeeded or not, and reconciles the two statuses (FR-013, ERR-007).
//
// A retrieval failure after a successful command becomes statusPullOnly, since
// reporting 0 would claim outputs the caller does not have. After a failed
// command the command's own status is kept, because that is the failure the
// caller needs to see first; both reasons are recorded. Nothing already written
// locally is removed: a partial artifact is reported for inspection rather than
// deleted behind the caller's back.
func (rc *runContext) pull(
	ctx context.Context, syncer *sync.Syncer, inv targetInvocation, code int, span *spanHolder, rec *runRecorder,
) (int, error) {
	if len(inv.opts.pull) == 0 {
		return code, nil
	}
	slog.Info("pulling artifacts", "paths", inv.opts.pull, "dest", rc.ws.Root)
	rc.enterPhase(rec, phasePull)
	pullStart := time.Now()
	// EC-031 requires the retrieval to be aborted AT ONCE when the hold ends
	// under it, which a check between transfers cannot do: the watcher cancels
	// the transfer itself. It derives from ctx, so caller cancellation still
	// reaches rsync unchanged and is still classified as cancellation below.
	pullCtx, stopWatch := watchSpanLoss(ctx, span)
	err := syncer.Pull(pullCtx, inv.opts.pull, rc.ws.Root)
	stopWatch()
	rec.observePull(time.Since(pullStart))
	if err == nil {
		return code, nil
	}

	// A retrieval that ended because the span did is ERR-013 and not ERR-007's
	// ordinary failure, whatever rsync's own error says: the bytes already
	// written are left in place and disclosed either way, but the reason and
	// the remedy differ — this one needs a rerun, not a diagnosis.
	//
	// Caller cancellation outranks it, because cancelling the invocation kills
	// this run's own holder: a cancelled pull is ERR-008's `pull_cancelled` and
	// never a lost span, and reporting it as one would name the caller's own
	// Ctrl-C as a worker fault.
	if loss := observeSpanLoss(span); loss.lost && ctx.Err() == nil {
		return rc.refuseRetrievalAfterSpanLoss(inv, code, loss, "in flight", rec)
	}

	reason := reasonPullFailure
	if ctx.Err() != nil {
		reason = reasonPullCancelled
	}
	rec.observePullOutcome(reason)
	if code == 0 {
		rec.observeOutcome(reason)
		status, _ := statusForReason(reason)
		return status, fmt.Errorf("the remote command succeeded but artifact retrieval failed: %w", err)
	}
	// The command status stays primary and the outcome stays command_exit; the
	// pull reason is recorded beside it so both conditions are visible.
	return code, fmt.Errorf("the remote command exited %d and artifact retrieval also failed: %w", code, err)
}

// exitCommandNotFound is the POSIX shell status for an executable that could
// not be found. It passes through unchanged, augmented with a diagnostic rather
// than replaced by a rexec status or a local retry (IR-005).
const exitCommandNotFound = 127

// reportMissingTool augments a command-not-found status with the actionable
// part: whether the root configuration already declares a tool by the name the
// caller invoked, in which case the convergence contract — not the caller's
// PATH — is what needs fixing.
//
// The status is all rexec actually observed, so the diagnostic states only
// that. Naming argv[0] as the missing program is a claim the transport never
// proved: a shell expression, a wrapper script or a Makefile recipe reaches
// exit 127 from a lookup that failed several levels inside a program that ran
// perfectly well. That misreport was observed live (worker): a shell run
// printed `"sh" was not found` while sh was the one program demonstrably
// present, sending the operator after the wrong thing entirely.
//
// shellMode suppresses everything below the first line, because in shell mode
// argv[0] is rexec's own `sh` wrapper rather than anything the caller named.
//
// Every statement about argv[0] is therefore framed as "rexec checked X" and
// reports only what the worker answered: what rexec looked at, and what it
// found there. That framing is what keeps the worker misreport impossible while
// still naming something the operator can act on — the review found 6 of 30
// exit-127 exemplars were repository-local build artifacts absent from the
// mirror, a fact rexec can establish (review 2026-08-26, Finding 5).
func (rc *runContext) reportMissingTool(
	ctx context.Context,
	argv []string,
	shellMode bool,
	paths runPaths,
	probe toolProbe,
) {
	fmt.Fprintf(os.Stderr,
		"rexec: the command exited 127 on %s; a shell reports that status when a program it tried to run could not be found\n",
		rc.root.Remote.Host)
	if shellMode || len(argv) == 0 || argv[0] == "" {
		return
	}
	if strings.ContainsRune(argv[0], '/') {
		rc.reportMissingPath(ctx, argv[0], paths, probe)
		return
	}
	rc.reportMissingName(ctx, argv[0], probe)
}

// reportMissingPath describes a path-form argv[0] — the `.tools/bin/x` and
// `./script` shapes — by resolving it the way the worker's shell would and
// asking the worker whether an executable is actually there.
//
// A relative argv[0] resolves against the command's working directory, not the
// mirror root, so --dir is honored here; only the containment statement is made
// about the mirror. A path that leaves the mirror gets no existence claim at
// all, because rexec knows nothing about what lives outside it.
func (rc *runContext) reportMissingPath(ctx context.Context, argv0 string, paths runPaths, probe toolProbe) {
	host := rc.root.Remote.Host
	var target, where string
	switch {
	case path.IsAbs(argv0):
		target = path.Clean(argv0)
		where = fmt.Sprintf("the absolute worker path %s on %s", target, host)
	default:
		target = path.Join(paths.workDir, argv0)
		if target != paths.worktree && !strings.HasPrefix(target, paths.worktree+"/") {
			fmt.Fprintf(os.Stderr,
				"rexec: checked %q: it is a relative path that leaves the mirrored worktree on %s, so rexec cannot say what it resolves to there\n",
				argv0, host)
			return
		}
		where = fmt.Sprintf("%s inside the mirrored worktree on %s", target, host)
	}

	found, err := probe.executable(ctx, target)
	switch {
	case err != nil:
		fmt.Fprintf(os.Stderr,
			"rexec: checked %q: it names %s, but rexec could not verify whether an executable file is there: %v\n",
			argv0, where, err)
	case found:
		fmt.Fprintf(os.Stderr,
			"rexec: checked %q: it names %s, where an executable file does exist, so the 127 came from a lookup the command made itself\n",
			argv0, where)
	default:
		fmt.Fprintf(os.Stderr,
			"rexec: checked %q: it names %s, where no executable file exists\n", argv0, where)
		if !path.IsAbs(argv0) {
			fmt.Fprint(os.Stderr,
				"rexec: the mirror carries only what rexec synchronized from this checkout, so a repository-local build artifact has to be committed or produced on the worker\n")
		}
	}
}

// reportMissingName describes a bare-name argv[0], where [tools] is the remedy
// rexec can point at.
//
// The declared case keeps its original hint and asks no question of the worker:
// a declared tool that is still not found is a convergence problem, and
// `rexec doctor` is the tool that inspects convergence. Only the undeclared
// case probes, and its PATH answer describes the worker's default PATH — not
// the activated PATH the command ran under, which no probe reconstructs.
func (rc *runContext) reportMissingName(ctx context.Context, name string, probe toolProbe) {
	host := rc.root.Remote.Host
	for _, t := range rc.root.Tools {
		if t.Name == name {
			fmt.Fprintf(os.Stderr, "rexec: %q is declared in [tools]; run `rexec doctor` to inspect the converged environment\n", name)
			return
		}
	}

	found, err := probe.onPath(ctx, name)
	switch {
	case err != nil:
		fmt.Fprintf(os.Stderr,
			"rexec: checked %q: no [tools] entry declares it, and rexec could not check the worker's default PATH on %s: %v; declaring it in [tools] is what makes a tool available to every rexec command\n",
			name, host, err)
	case found:
		fmt.Fprintf(os.Stderr,
			"rexec: checked %q: no [tools] entry declares it, though a program of that name is on the worker's default PATH on %s; an undeclared tool is whatever that worker happens to have, so declaring it in [tools] is what pins the version\n",
			name, host)
	default:
		fmt.Fprintf(os.Stderr,
			"rexec: checked %q: no [tools] entry declares it and it is not on the worker's default PATH on %s; declaring it in [tools] is what makes a tool available to every rexec command\n",
			name, host)
	}
}

// toolProbe answers the two worker-side existence questions the exit-127
// diagnostic can ask.
//
// It is a value rather than a method set so the diagnostic's wording can be
// tested without a worker, and so every failure stays soft: an implementation
// returns (false, nil) only when the worker positively answered "no". Any
// unanswered question is a non-nil error, which the caller renders as "could
// not verify" — a diagnostic printed after a failure must never become a
// second failure.
type toolProbe struct {
	executable func(ctx context.Context, path string) (bool, error)
	onPath     func(ctx context.Context, name string) (bool, error)
}

// toolProbeTimeout bounds the diagnostic's worker round trips. The probes run
// only after a command already exited 127, so the cost is irrelevant, but an
// unresponsive worker must not hold the process open past its own answer.
const toolProbeTimeout = 15 * time.Second

// workerToolProbe binds the diagnostic's questions to the live worker.
func (rc *runContext) workerToolProbe() toolProbe {
	return toolProbe{
		executable: func(ctx context.Context, target string) (bool, error) {
			return rc.probeTest(ctx, "probe-executable", probeExecutableScript, target)
		},
		onPath: func(ctx context.Context, name string) (bool, error) {
			return rc.probeTest(ctx, "probe-path", probeOnPathScript, name)
		},
	}
}

// probeTest runs a shell predicate on the worker and maps its status onto a
// three-way answer: yes, no, or unanswered.
//
// Only 0 and 1 are answers. Any other status — 127 from a worker without a
// usable sh, a signal, the protocol's own control statuses — means the
// predicate itself did not run to a verdict, so it becomes an error rather
// than a false "absent" that would send the operator after the wrong thing.
func (rc *runContext) probeTest(ctx context.Context, op, script, arg string) (bool, error) {
	if rc.client == nil {
		return false, errors.New("no worker connection")
	}
	ctx, cancel := context.WithTimeout(ctx, toolProbeTimeout)
	defer cancel()

	code, err := rc.client.RunControl(ctx, op, remote.Command{
		Argv:   []string{"sh", "-c", script, "rexec-" + op, arg},
		Stdout: io.Discard,
		Stderr: io.Discard,
	})
	switch {
	case err != nil:
		return false, err
	case code == 0:
		return true, nil
	case code == 1:
		return false, nil
	default:
		return false, fmt.Errorf("the probe exited %d", code)
	}
}

// The predicates run on the worker with the checked value as $1, never
// interpolated into the script text, so a path or name containing shell
// metacharacters stays one value (IR-003).
//
// probeOnPathScript deliberately reports the worker's *default* login PATH:
// reproducing the activated PATH the command ran under would require replaying
// the whole activation, and a wrong PATH answer is worse than a narrower one.
const (
	probeExecutableScript = `[ -x "$1" ]`
	// A name beginning with a dash is refused rather than passed to
	// `command -v`, which has no portable end-of-options marker and would read
	// it as its own option — the answer would be about a flag, not the name.
	probeOnPathScript = `case "$1" in -*) exit 2 ;; esac
command -v "$1" >/dev/null 2>&1`
)

// Required-executable resolution (review 2026-08-26 Finding 5, recommendations
// 6 and 13).
//
// [config.Root.Executables] names commands this repository expects to find on
// the worker. Unlike [tools], rexec does not install them: the check exists so a
// missing one is a readiness verdict before synchronization rather than an
// opaque exit 127 in the middle of a build, which the review found was the
// single largest source of wasted agent judgement.
//
// The probe runs under the converged tool activation PATH, not the worker's
// default login PATH. A name a [tools] entry provides is on PATH only once
// activation has prepended the store's bin directories, so probing the default
// PATH would report a satisfied contract as missing.
const (
	// executablesProbeTimeout bounds the round trip. The check is on the
	// pre-command path, so an unresponsive worker must fail it rather than hold
	// the invocation open indefinitely.
	executablesProbeTimeout = 30 * time.Second

	// executablesScript prints the operands it could not resolve, one per line,
	// and always exits 0.
	//
	// Reporting through stdout rather than the exit status is what keeps the
	// whole check to a single control round trip: `command -v a b c` answers
	// only "all" or "not all", so a failing batch would have to be re-run once
	// per name to say which one is absent.
	//
	// A name beginning with a dash is reported missing without being passed to
	// `command -v`, which has no portable end-of-options marker and would read
	// it as its own option — the answer would be about a flag, not the name.
	// Configuration already refuses such an entry; argv[0] is not validated
	// that way, and this is the shared path.
	executablesScript = `for name; do
	case "$name" in -*) printf '%s\n' "$name"; continue ;; esac
	command -v "$name" >/dev/null 2>&1 || printf '%s\n' "$name"
done`
)

// missingExecutables reports which of names cannot be resolved as commands on
// the worker under pathEntries, preserving the caller's order.
//
// A non-nil error means the question went unanswered — the worker was
// unreachable, the probe did not run — and is never a claim that anything is
// absent. Callers must not convert it into a missing-executable verdict:
// refusing a run over an unanswered probe would be a false accusation against
// the repository's configuration. It is surfaced as a worker failure only when
// the names asked about were required; see [runContext.checkExecutables] for
// how the optional argv[0] lookup is separated out.
func (rc *runContext) missingExecutables(ctx context.Context, pathEntries, names []string) ([]string, error) {
	if len(names) == 0 {
		return nil, nil
	}
	if rc.client == nil {
		return nil, errors.New("no worker connection")
	}
	probe := append([]string{"sh", "-c", executablesScript, "rexec-executables"}, names...)
	argv, err := activatedArgv(pathEntries, probe)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, executablesProbeTimeout)
	defer cancel()
	out, err := rc.control(ctx, "executables", argv)
	if err != nil {
		return nil, err
	}

	reported := make(map[string]bool, len(names))
	for line := range strings.SplitSeq(out, "\n") {
		if name := strings.TrimSpace(line); name != "" {
			reported[name] = true
		}
	}
	// Rebuilt from the caller's slice rather than from the worker's output, so
	// the report follows declaration order and cannot be reshaped by anything
	// the worker printed.
	var missing []string
	for _, name := range names {
		if reported[name] {
			missing = append(missing, name)
		}
	}
	return missing, nil
}

// requiredExecutablesRemedy is the one actionable sentence both the doctor
// failure and the run failure end with. It is shared because the two must not
// drift into naming different remedies for the same condition.
const requiredExecutablesRemedy = "declare it in [tools] or [provision.debian] packages, or add it to the worker baseline"

// checkExecutables answers, in one worker round trip, both questions the
// pre-command path has about names: which declared [project] executables are
// missing, and whether a bare argv[0] the repository never declared can be
// resolved at all.
//
// Batching them is deliberate. They ask the same question of the same PATH, and
// the check sits before the workspace lock on every single run, so a second
// round trip would be pure added latency on the hot path.
//
// The two questions carry different weight, and a non-nil error must never be
// allowed to blur them (FR-023): a declared executable that cannot be proven
// present stops the run, while the argv[0] lookup is best-effort and an
// unanswered one produces neither a warning nor a failure. Because the batched
// probe fails as a whole, its error alone cannot say which question went
// unanswered — so a failure with declared names present is re-asked for the
// declared names only, and the run is refused solely when that narrower,
// required question also goes unanswered. The extra round trip is paid on the
// failure path only; the successful path keeps its single probe.
//
// argv0 is probed only when it is a bare name that neither [tools] nor
// [project].executables declares: a declared name is already covered by the
// checks above, and a path-form argv[0] is not a PATH lookup at all. It returns
// "" for a name that needs no probe.
func (rc *runContext) checkExecutables(ctx context.Context, pathEntries []string, argv0 string) (missing []string, argv0Missing bool, err error) {
	names := append([]string(nil), rc.root.Executables...)
	if argv0 != "" {
		names = append(names, argv0)
	}
	absent, err := rc.missingExecutables(ctx, pathEntries, names)
	if err != nil {
		if len(rc.root.Executables) == 0 {
			// Nothing required was asked, so nothing required went unanswered.
			// Failing here would abort a run over a question whose answer could
			// only ever have been a warning.
			slog.Debug("undeclared argv[0] probe unanswered", "argv0", argv0, "error", err)
			return nil, false, nil
		}
		if argv0 == "" {
			return nil, false, err
		}
		slog.Debug("executables probe unanswered; re-asking for the declared names only",
			"argv0", argv0, "error", err)
		// The argv[0] answer is deliberately discarded rather than retried: it
		// is worth at most one warning, never a second round trip.
		absent, err = rc.missingExecutables(ctx, pathEntries, rc.root.Executables)
		if err != nil {
			return nil, false, err
		}
	}
	declared := make(map[string]bool, len(rc.root.Executables))
	for _, name := range rc.root.Executables {
		declared[name] = true
	}
	for _, name := range absent {
		if declared[name] {
			missing = append(missing, name)
			continue
		}
		argv0Missing = true
	}
	return missing, argv0Missing, nil
}

// undeclaredArgv0 returns the bare command name worth probing for the exit-127
// warning, or "" when the invocation needs no probe.
//
// Shell mode is exempt because argv[0] is then rexec's own `sh` wrapper, not
// anything the caller named — the same reason [runContext.reportMissingTool]
// suppresses its per-name diagnosis there. A path-form argv[0] is exempt because
// it is a filesystem lookup, not a PATH lookup.
func (rc *runContext) undeclaredArgv0(inv targetInvocation, argv []string) string {
	if inv.opts.shellSet || len(argv) == 0 || argv[0] == "" {
		return ""
	}
	name := argv[0]
	if strings.ContainsRune(name, '/') {
		return ""
	}
	for _, t := range rc.root.Tools {
		if t.Name == name {
			return ""
		}
	}
	if slices.Contains(rc.root.Executables, name) {
		return ""
	}
	return name
}

// undeclaredArgv0Warning is the single stderr line an unresolvable, undeclared
// argv[0] earns.
//
// It is a warning and never a refusal: rexec cannot prove the command will fail
// — a wrapper, a shell function or a PATH the probe could not reconstruct may
// still resolve it — and turning an unproven prediction into a blocked run
// would break invocations that work today. Exactly one line, printed once,
// because it precedes the command's own output stream.
func undeclaredArgv0Warning(name string) string {
	return fmt.Sprintf("rexec: warning: %q is neither declared in [tools] nor [project] executables "+
		"and is not on the worker PATH; the command may exit 127", name)
}

// effectiveWorkerCPUs reduces the worker's three concurrency sources to the one
// count a command may assume (FR-018, SPEC-8T82 NFR-005).
//
// The minimum of the positive sources is the only safe answer: an affinity mask
// or a cgroup quota narrower than the online count is a hard ceiling, and
// exporting the online count there would oversubscribe the container. A worker
// that reports nothing positive degrades the probe rather than the invocation —
// REXEC_JOBS simply stays unset unless the caller or the configuration named a
// count.
func effectiveWorkerCPUs(c worker.Compatibility) int {
	cpus := 0
	for _, source := range []int{c.CPUOnline, c.CPUAffinity, c.CPUQuota} {
		if source > 0 && (cpus == 0 || source < cpus) {
			cpus = source
		}
	}
	return cpus
}

// transform applies command-aware parallelism, probing for pytest-xdist only
// when the command is a recognized pytest form (FR-018).
func (rc *runContext) transform(
	ctx context.Context,
	inv targetInvocation,
	argv []string,
	jobs jobsDecision,
	activation worker.Activation,
	paths runPaths,
	env map[string]string,
) (final []string, injected bool) {
	// Shell expressions are never rewritten: rexec does not parse shell syntax,
	// so it cannot know what command the expression will run.
	if inv.opts.shellSet {
		slog.Info("parallelism", "decision", "shell mode: argv not rewritten")
		return argv, false
	}

	opts := parallel.Options{AutoParallel: jobs.RewriteArgv}
	if jobs.RewriteArgv && jobs.Count > 0 {
		if probe, ok := xdistProbeArgv(argv); ok {
			// The probe runs in the command's own activated environment, --env
			// forwarding included: a forwarded VIRTUAL_ENV or a converged tool's
			// PATH entry selects which interpreter answers, so probing without
			// them could report xdist from an environment the command never uses.
			// REXEC_JOBS is the one deliberate omission — the probe is not the
			// parallel work.
			probeEnv := maps.Clone(env)
			delete(probeEnv, "REXEC_JOBS")
			opts.PytestXdistAvailable = rc.probeXdist(ctx, probe, activation, paths, probeEnv)
		}
	}

	decision := parallel.Transform(argv, jobs.Count, opts)
	slog.Info("parallelism", "decision", decision.Reason, "injected", decision.Injected)
	return decision.Argv, decision.Injected
}

// probeXdist reports whether pytest-xdist can be imported in the environment
// the pytest command itself would use. Any failure — a broken probe, a missing
// interpreter, a transport hiccup — is read as "unavailable", because pytest
// must run unchanged unless xdist is known to be present (FR-018).
func (rc *runContext) probeXdist(ctx context.Context, probe []string, activation worker.Activation, paths runPaths, env map[string]string) bool {
	activated, err := activatedArgv(activation.PathEntries, probe)
	if err != nil {
		return false
	}
	// Probe output is discarded rather than streamed: the caller's streams
	// belong exclusively to the requested command.
	code, err := rc.client.Run(ctx, remote.Command{
		Dir:    paths.workDir,
		Env:    env,
		Argv:   activated,
		Stdout: io.Discard,
		Stderr: io.Discard,
	})
	available := err == nil && code == 0
	slog.Info("pytest-xdist probe", "argv", probe, "available", available, "error", err)
	return available
}

// commandEnv assembles the remote environment: the effective job count, the
// configured [env] entries with their worker-reported placeholders expanded,
// and the caller's --env forwarding. TMPDIR is applied last because its
// invocation-scoped lifecycle is owned by rexec rather than repository input.
//
// Nothing from the local process environment is forwarded implicitly, so a
// secret in the caller's shell never reaches the worker (NFR-004).
func (rc *runContext) commandEnv(a worker.Activation, paths runPaths, jobs jobsDecision, forwarded []string) (map[string]string, error) {
	env := make(map[string]string, len(rc.root.Env)+len(forwarded)+1)
	if jobs.ExportJobs && jobs.Count > 0 {
		env["REXEC_JOBS"] = strconv.Itoa(jobs.Count)
	}
	// The workspace placeholder resolves to this invocation's own workspace
	// root, not to the shared workspaces root the layout reports.
	scoped := worker.Activation{PathEntries: a.PathEntries, WorkspaceDir: paths.workspace, CacheDir: paths.cache}
	maps.Copy(env, scoped.ExpandEnv(rc.root.Env))
	maps.Copy(env, envMap(forwarded))
	leaf := paths.scratchLeaf
	if leaf == "" {
		leaf = "rexec-" + rc.invocationID
	}
	env["TMPDIR"] = path.Join(paths.scratch, leaf)
	return env, nil
}

// activationScript prepends the converged tools' PATH entries (see
// [activationPathEntries]) to PATH and then execs the requested command.
//
// A shell wrapper is required rather than an environment assignment because the
// prefix has to be joined onto the worker's own non-interactive PATH, which the
// client cannot know: `PATH=/a:/b` as a plain assignment would erase the
// worker's PATH and break every system utility a command relies on. Argument
// boundaries survive because the requested argv arrives as separate operands
// and is re-executed with "$@", and stdin is untouched because exec replaces
// the shell in place (FR-010).
const activationScript = `PATH="$1:$PATH"; export PATH; shift; exec "$@"`

// activatedArgv wraps argv so it runs with the converged tools on PATH.
//
// A PATH entry containing ":" or a control byte would silently split into two
// directories, so it is refused before command start instead of being cleaned:
// the entries originate in worker receipts, and a receipt that needs cleaning is
// not one this client should activate (NFR-001).
func activatedArgv(pathEntries, argv []string) ([]string, error) {
	if len(pathEntries) == 0 {
		return argv, nil
	}
	for _, entry := range pathEntries {
		if strings.ContainsAny(entry, ":\x00\n\r") {
			return nil, fmt.Errorf("converged tool path %q is not usable as a single PATH entry", entry)
		}
	}
	argvOut := make([]string, 0, len(argv)+4)
	argvOut = append(argvOut, "sh", "-c", activationScript, "rexec-activate", strings.Join(pathEntries, ":"))
	return append(argvOut, argv...), nil
}

// runlogModeFor names the command expression a record describes.
func runlogModeFor(inv targetInvocation) string {
	if inv.opts.shellSet {
		return runlog.CommandModeShell
	}
	return runlog.CommandModeArgv
}

// newSyncer builds the Syncer for one mirror worktree with every hosted-mode
// callback wired.
//
// It is shared by `rexec run` and `rexec sync` because the two must agree
// exactly on what the mirror may contain: a callback wired on one path only
// would make the same repository converge differently depending on which
// command touched it last. Callers keep their own failure classification —
// construction fails closed on unanswered nested-worktree discovery (FR-021).
//
// RemoveRemote is the mirror-repair hook internal/sync calls for the
// nested-worktree purge and for divergence recovery. It is a method value
// rather than a closure over a captured root: the Syncer passes its own
// RemoteWorktree as the root on every call, so the removal can never target a
// workspace other than the one being synchronized. Leaving it nil (its state
// before this wiring) silently disables both repairs on hosted runs, which is
// what left orphan directories and stale nested checkouts on the worker
// (issues #9, #10, #11).
func (rc *runContext) newSyncer(worktree string) (*sync.Syncer, error) {
	syncer, err := sync.NewRoot(rc.root, rc.ws.Root, worktree, rc.remoteShell())
	if err != nil {
		return nil, err
	}
	syncer.ResolveRemotePaths = pullResolver(rc.client)
	syncer.RemoveRemote = rc.client.RemoveManyUnderRoot
	syncer.VerifyRemotePath = rc.client.VerifyContainedPath
	syncer.Stderr = os.Stderr
	if rc.progress != nil {
		syncer.Progress = func(event sync.ProgressEvent) {
			if event.HasBytes {
				rc.progress.observeBytes(event.Bytes)
				return
			}
			rc.progress.phase(event.Phase)
			if event.PhaseOnly {
				rc.progress.phaseOnly()
			}
		}
	}
	return syncer, nil
}

// pullResolver adapts remote.Client.ResolveManyUnderRoot to the Syncer's
// batched resolution hook, so every `--pull` path of one retrieval is
// resolved and classified in a single worker session (spec FR-041). The
// single-path ResolveUnderRoot and ArtifactIsDirUnderRoot are deliberately
// not wired: they cost one or two sessions per path, and ResolveUnderRoot's
// `$()` capture strips a trailing newline from a canonical name.
//
// The record shapes correspond one to one; internal/sync re-checks the
// answer's framing (count, root, containment) itself rather than trusting
// this adapter or the worker.
func pullResolver(client *remote.Client) sync.ResolveRemotePathsFunc {
	return func(ctx context.Context, root string, relatives []string) (sync.PullResolution, error) {
		resolved, err := client.ResolveManyUnderRoot(ctx, root, relatives)
		if err != nil {
			return sync.PullResolution{}, err
		}
		out := sync.PullResolution{Root: resolved.Root, Paths: make([]sync.ResolvedPull, len(resolved.Paths))}
		for i, record := range resolved.Paths {
			out.Paths[i] = sync.ResolvedPull{Canonical: record.Canonical, IsDir: record.IsDir, Err: record.Err}
		}
		return out, nil
	}
}

// logNestedWorktrees reports the linked worktrees rexec withholds from the
// mirror and purges from it, for both `rexec run` and the management path in
// manage.go.
//
// Silence would be the wrong default here: the exclusion is implicit and
// unconfigurable, so a developer who looks for a sibling leg's checkout on the
// worker and does not find it has no other way to tell a deliberate withholding
// from a synchronization defect (issue #11). Nothing is logged when there are
// none, because the ordinary single-worktree repository should not pay a line
// for a rule that changed nothing.
//
// This is the only report of the purge: internal/sync logs nothing at all — it
// returns errors and leaves diagnostics to its callers — so the line states both
// halves of what happens to these paths, and no second line elsewhere repeats
// it under -v.
func logNestedWorktrees(syncer *sync.Syncer) {
	if len(syncer.NestedWorktrees) == 0 {
		return
	}
	slog.Info("withholding nested worktrees and purging them from the mirror", "paths", syncer.NestedWorktrees)
}
