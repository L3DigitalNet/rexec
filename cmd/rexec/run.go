package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/L3DigitalNet/remote-execution/internal/lock"
	"github.com/L3DigitalNet/remote-execution/internal/parallel"
	"github.com/L3DigitalNet/remote-execution/internal/remote"
	"github.com/L3DigitalNet/remote-execution/internal/runlog"
	"github.com/L3DigitalNet/remote-execution/internal/sync"
	"github.com/L3DigitalNet/remote-execution/internal/worker"
)

// The remote-only run lifecycle (SPEC-IUFN §10.1, FR-005 through FR-013).
//
// The phase order below is the contract, not an implementation detail. Every
// step before [phaseExecute] must complete successfully or the invocation ends
// with the requested command provably never started; from [phaseExecute] onward
// completion may be unknown, which is what forbids retry and artifact pull
// (NFR-002, ERR-008, ERR-009).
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
	phaseExecute       = "execute"
	phasePull          = "pull"
)

// worktreeDirName is the mirror directory inside the worker-reported workspace
// root. The workspace root also holds mutable project state, so the mirror is a
// named child rather than the root itself (SPEC-8T82 FR-010).
const worktreeDirName = "worktree"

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
		rec.enterPhase(phaseConfiguration)
		code, err := rc.fail(rec, reasonClientConfig, cfgErr)
		rec.finish(code, err)
		return code, err
	}

	rec := rc.newRecorder(inv, argv)
	defer rec.close()
	// Restated after the recorder attaches, so diagnostics.log opens with the
	// run's identity even though discovery necessarily preceded it.
	slog.Debug("run", "host", rc.root.Remote.Host, "workspace_id", rc.workspaceID, "repo_root", rc.ws.Root, "argv", argv)

	code, err := rc.lifecycle(ctx, inv, argv, rec)
	rec.finish(code, err)
	return code, err
}

// lifecycle is cmdRunTarget's body, separated so that every exit path passes
// through the recorder exactly once.
func (rc *runContext) lifecycle(ctx context.Context, inv targetInvocation, argv []string, rec *runRecorder) (int, error) {
	rec.enterPhase(phaseCompatibility)
	transport := newWorkerTransport(rc.client)
	convergeStart := time.Now()
	compat, err := worker.Probe(ctx, transport, worker.RequiredBackends(rc.root.Tools))
	if err != nil {
		rec.observeConverge(time.Since(convergeStart))
		return rc.failWorker(ctx, rec, phaseCompatibility, err)
	}

	rec.enterPhase(phaseConvergence)
	activation, result, err := rc.converge(ctx, transport, compat)
	rec.observeConverge(time.Since(convergeStart))
	rec.observeTools(result)
	if err != nil {
		return rc.failWorker(ctx, rec, phaseConvergence, err)
	}

	paths, err := workerPaths(activation, rc.ws.RelDir)
	if err != nil {
		rec.enterPhase(phaseLayout)
		return rc.fail(rec, reasonClientConfig, err)
	}

	// The lock spans synchronization, execution and artifact retrieval, so no
	// second invocation can move the mirror underneath a running command
	// (NFR-003).
	rec.enterPhase(phaseLock)
	lockFile, err := rc.lockPath()
	if err != nil {
		return rc.fail(rec, reasonClientConfig, err)
	}
	lockStart := time.Now()
	held, err := lock.Acquire(ctx, lockFile, rc.root.Sync.LockWait && !inv.opts.noWait)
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

	rec.enterPhase(phaseLayout)
	if err := rc.client.EnsureDirs(ctx, paths.worktree); err != nil {
		if cancelled := rc.cancellation(ctx, rec, phaseLayout); cancelled != nil {
			return rc.fail(rec, reasonPreCommandCancelled, cancelled)
		}
		return rc.fail(rec, reasonWorkerUnavailable, err)
	}

	syncer := sync.NewRoot(rc.root, rc.ws.Root, paths.worktree, rc.remoteShell())
	syncer.ResolveRemotePath = rc.client.ResolveUnderRoot
	syncer.Stderr = os.Stderr

	rec.enterPhase(phaseSync)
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

	return rc.execute(ctx, inv, argv, activation, paths, syncer, rec)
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

// runPaths is the resolved worker layout for one invocation. Every path below
// originates in the worker's own compatibility record; the client contributes
// only the validated workspace segment and the caller's relative directory
// (SPEC-8T82 IR-004).
type runPaths struct {
	workspace string
	worktree  string
	workDir   string
	cache     string
}

// workerPaths places the mirror and the caller's working directory inside the
// worker-reported workspace root.
//
// relDir is required to stay inside the worktree. workspace.Discover only ever
// produces a contained relative path, so a violation means an invariant broke
// upstream; the guard is here because workDir becomes a remote working
// directory and a "../.." would silently place the run outside the mirror
// rather than fail (NFR-001).
func workerPaths(a worker.Activation, relDir string) (runPaths, error) {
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
		workspace: a.WorkspaceDir,
		worktree:  worktree,
		workDir:   path.Join(worktree, rel),
		cache:     a.CacheDir,
	}, nil
}

// execute starts the requested command and reconciles its outcome with any
// requested artifact pull.
//
// Everything before the [remote.Client.Run] call is still pre-command: the
// caller may cancel and be told the command never started. From that call
// onward only the completion-unknown classification is honest.
func (rc *runContext) execute(
	ctx context.Context,
	inv targetInvocation,
	argv []string,
	activation worker.Activation,
	paths runPaths,
	syncer *sync.Syncer,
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

	rec.enterPhase(phaseExecute)
	execStart := time.Now()
	code, runErr := rc.client.Run(ctx, remote.Command{
		Dir:    paths.workDir,
		Env:    env,
		Argv:   activated,
		Stdin:  os.Stdin,
		Stdout: os.Stdout,
		Stderr: os.Stderr,
	})
	rec.observeExec(time.Since(execStart))
	if runErr != nil {
		if remote.KindOf(runErr) == remote.ClientFailure {
			// The local ssh process never started, so the requested command
			// provably did not either. Classifying that as completion-unknown
			// would forbid the retry the caller is entitled to make.
			return rc.fail(rec, reasonClientConfig, runErr)
		}
		// Completion is unknown after a transport failure, so artifacts are not
		// pulled and the command is never re-run: a partially written output
		// copied back would look authoritative, and a retry could duplicate side
		// effects the worker has already had (FR-011, ERR-006).
		rec.observeRemoteUncertain()
		if ctx.Err() != nil {
			return rc.fail(rec, reasonCompletionUnknownCancelled, runErr)
		}
		return rc.fail(rec, reasonCompletionUnknown, runErr)
	}

	rec.observeCommandResult(code, "started")
	rec.observeOutcome(reasonCommandExit)
	if code == exitCommandNotFound {
		rc.reportMissingTool(final, inv.opts.shellSet)
	}
	return rc.pull(ctx, syncer, inv, code, rec)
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
func (rc *runContext) pull(ctx context.Context, syncer *sync.Syncer, inv targetInvocation, code int, rec *runRecorder) (int, error) {
	if len(inv.opts.pull) == 0 {
		return code, nil
	}
	slog.Info("pulling artifacts", "paths", inv.opts.pull, "dest", rc.ws.Root)
	rec.enterPhase(phasePull)
	pullStart := time.Now()
	err := syncer.Pull(ctx, inv.opts.pull, rc.ws.Root)
	rec.observePull(time.Since(pullStart))
	if err == nil {
		return code, nil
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
// shellMode suppresses the declared-tool hint, because in shell mode argv[0] is
// rexec's own `sh` wrapper rather than anything the caller named.
func (rc *runContext) reportMissingTool(argv []string, shellMode bool) {
	fmt.Fprintf(os.Stderr,
		"rexec: the command exited 127 on %s; a shell reports that status when a program it tried to run could not be found\n",
		rc.root.Remote.Host)
	if shellMode || len(argv) == 0 {
		return
	}
	name := commandBase(argv[0])
	for _, t := range rc.root.Tools {
		if t.Name == name {
			fmt.Fprintf(os.Stderr, "rexec: %q is declared in [tools]; run `rexec doctor` to inspect the converged environment\n", name)
			return
		}
	}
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
// and finally the caller's --env forwarding, which wins over configuration.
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
