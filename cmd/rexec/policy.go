package main

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"

	"github.com/L3DigitalNet/remote-execution/internal/exec"
	"github.com/L3DigitalNet/remote-execution/internal/lock"
	"github.com/L3DigitalNet/remote-execution/internal/provision"
	"github.com/L3DigitalNet/remote-execution/internal/remote"
	"github.com/L3DigitalNet/remote-execution/internal/shell"
	"github.com/L3DigitalNet/remote-execution/internal/sync"
	"github.com/L3DigitalNet/remote-execution/internal/worker"
)

// Client-side exit codes owned by cmd/rexec. They extend the reserved range
// documented in internal/remote (20-24), which rexec never uses for a remote
// program's own status (spec §27.12).
const (
	// exitUsage reports an unusable command line. 2 is the conventional
	// getopt/flag usage status and is deliberately outside the 20-25 range so
	// scripts can tell "you invoked rexec wrong" from "the run failed".
	exitUsage = 2

	// exitSetupUnsatisfied reports that package convergence succeeded but
	// declared tools remain absent (provision.UnsatisfiedToolsError). Typed
	// configuration declares only how to probe a tool, never how to install it,
	// so this is a configuration gap rather than a failed operation.
	exitSetupUnsatisfied = 25
)

// classify maps an error onto rexec's exit status. It is the single place the
// spec §27.12 taxonomy becomes a number, so that no call site invents one.
func classify(err error) int {
	if err == nil {
		return 0
	}

	var ue *usageError
	if errors.As(err, &ue) {
		return exitUsage
	}
	var re *remote.Error
	if errors.As(err, &re) {
		if code := re.ExitCode(); code != 0 {
			return code
		}
		return remote.ExitClientFailure
	}
	var pe *sync.PullError
	if errors.As(err, &pe) {
		return remote.ExitArtifactFailure
	}
	var rse *sync.RsyncError
	if errors.As(err, &rse) {
		return remote.ExitSyncFailure
	}
	var ute *provision.UnsatisfiedToolsError
	if errors.As(err, &ute) {
		return exitSetupUnsatisfied
	}
	switch {
	case errors.Is(err, sync.ErrUnstableTree), errors.Is(err, sync.ErrMirrorDiverged):
		// Both are "the mirror never converged, so the command was not
		// started", which is what the status has to tell a script. They are
		// separated in the history record by failureKind, not here (spec 0.7
		// OQ-005).
		return remote.ExitSyncFailure
	case errors.Is(err, lock.ErrBusy):
		return remote.ExitClientFailure
	}
	return remote.ExitClientFailure
}

// syncExitCode maps a synchronization failure onto an exit status.
//
// It exists because rsync killed by a signal reaches this package as a bare
// *exec.SignalError rather than a *sync.RsyncError, and classify's fallback —
// "unrecognized means client failure" — would then report a transfer that was
// killed mid-flight as a configuration fault.
//
// The run lifecycle no longer calls it: every synchronization failure there is
// classified by reason rather than by status. It is retained for the management
// subcommands, which still classify by status and whose `sync` path has the
// same signalled-rsync problem.
func syncExitCode(err error) int {
	if exec.IsSignaled(err) {
		return remote.ExitSyncFailure
	}
	return classify(err)
}

// failureKindMirrorDivergence extends internal/remote's failure vocabulary with
// the one kind that package cannot name: the mirror kept content the transfer
// could not reconcile and rexec's own recovery did not clear it.
//
// It is a distinct kind rather than remote.SyncFailure's "sync_failure" (spec
// 0.7 OQ-005) because the two send a reader to different places: sync_failure
// means the local tree kept changing and the answer is an exclude rule, while
// this one means the worker's copy is broken and the answer is `rexec clean`.
// Reporting both as sync_failure is what sent developers hunting a nonexistent
// editor race (issues #9, #10, #11). The exit status stays 22 for both, so
// history is the only place the distinction survives.
//
// The runlog record carries FailureKind as a free string (internal/runlog is
// deliberately not a closed enum), so this constant is the vocabulary: any new
// value must be added here beside the remote.FailureKind names, never spelled
// at a call site.
const failureKindMirrorDivergence = "mirror_divergence"

// failureKind names the rexec-level failure an invocation ended with, for the
// history record. It is empty when nothing rexec owns went wrong — including
// when the command itself exited non-zero, which is a result and not a failure
// (spec §18.5).
//
// It mirrors classify's taxonomy rather than deriving from the exit code,
// because two different conditions can share a status while meaning different
// things to whoever reads the log.
func failureKind(err error) string {
	if err == nil {
		return ""
	}
	if kind := remote.KindOf(err); kind != remote.FailureNone && kind != remote.RemoteExit {
		return kind.String()
	}
	// A local command that could not start is the program's own 127, exactly as
	// the remote "command not found" that carries no failure kind either: rexec
	// worked, the command named did not exist (spec §11.7.1, §18.5).
	if exec.IsStartFailure(err) {
		return ""
	}
	var pe *sync.PullError
	if errors.As(err, &pe) {
		return remote.ArtifactFailure.String()
	}
	// Checked before the SyncFailure group, which ErrMirrorDiverged would
	// otherwise fall into: the two conditions share exit 22 but not a remedy.
	if errors.Is(err, sync.ErrMirrorDiverged) {
		return failureKindMirrorDivergence
	}
	var rse *sync.RsyncError
	if errors.As(err, &rse) || errors.Is(err, sync.ErrUnstableTree) {
		return remote.SyncFailure.String()
	}
	return remote.ClientFailure.String()
}

// cancellation reports the pre-command cancellation diagnostic when ctx is
// done, or nil when it is still live.
//
// It exists because the underlying packages cannot tell the two apart at the
// points that matter: internal/remote reports every control failure the same
// way whether the worker is offline or the caller pressed Ctrl-C mid-probe, and
// ERR-008 requires a distinct reason and record for the second. The recorder is
// stamped here so the phase the caller interrupted survives into the history
// record.
func (rc *runContext) cancellation(ctx context.Context, rec *runRecorder, phase string) error {
	if ctx.Err() == nil {
		return nil
	}
	rec.enterPhase(phase)
	return fmt.Errorf("interrupted during %s: %w", phase, ctx.Err())
}

// fail records one classified rexec failure and returns the status it carries.
//
// Every non-command exit in the run lifecycle passes through here, so the
// status and the correlated reason can never disagree: the status comes from
// statusForReason, never from a literal at a call site (IR-005).
func (rc *runContext) fail(rec *runRecorder, reason outcomeReason, err error) (int, error) {
	rec.observeOutcome(reason)
	status, ok := statusForReason(reason)
	if !ok {
		status = statusClientOrCancelled
	}
	return status, err
}

// failWorker classifies a worker-protocol failure raised before command start.
//
// Cancellation outranks the protocol reason: a caller who interrupted a cold
// install needs to be told the command never started, not that the worker was
// unavailable. Otherwise the split is between "this worker cannot serve this
// client at all" — an availability failure the operator fixes — and "the
// declared environment could not be satisfied", which is a configuration or
// upstream problem the repository fixes (ERR-002, ERR-003).
func (rc *runContext) failWorker(ctx context.Context, rec *runRecorder, phase string, err error) (int, error) {
	if cancelled := rc.cancellation(ctx, rec, phase); cancelled != nil {
		return rc.fail(rec, reasonPreCommandCancelled, cancelled)
	}
	return rc.fail(rec, workerFailureReason(err), err)
}

// workerFailureReason maps internal/worker's taxonomy onto the client outcome
// taxonomy.
func workerFailureReason(err error) outcomeReason {
	switch worker.ReasonOf(err) {
	case worker.ReasonCancelled:
		return reasonPreCommandCancelled
	case worker.ReasonCompatibilityMalformed,
		worker.ReasonCompatibilityMismatch,
		worker.ReasonLayoutInvalid,
		worker.ReasonStoreSchemaMismatch,
		worker.ReasonBackendUnsupported,
		worker.ReasonTransportLost,
		worker.ReasonProtocolMalformed:
		return reasonWorkerUnavailable
	case "":
		// Not a worker error at all: a transport or client fault raised by
		// internal/remote before the protocol could answer.
		if remote.KindOf(err) == remote.ClientFailure {
			return reasonClientConfig
		}
		return reasonWorkerUnavailable
	default:
		// Install, timeout, capacity, lock, verification and receipt failures
		// all mean the same thing to the caller: the declared environment is not
		// satisfied and the command was not started.
		return reasonSetupUnsatisfied
	}
}

// cancellationError converts a done context into the diagnostic rexec reports
// for an interrupted invocation, or nil when the context is still live.
//
// It exists so that the caller can distinguish "the operation failed" from "the
// operation was interrupted" at the points where the underlying package cannot:
// internal/remote classifies every preflight failure as RemoteUnavailable, so a
// Ctrl-C during the probe is indistinguishable from an offline host unless the
// context is consulted separately. Reporting cancellation as unavailability
// would announce a fallback and then run the local command on the same dead
// context (spec §27.13).
func cancellationError(ctxErr error, host, op string) error {
	if ctxErr == nil {
		return nil
	}
	return fmt.Errorf("interrupted during %s of %s: %w", op, host, ctxErr)
}

// remotePaths is the resolved remote layout for one workspace (spec §7).
type remotePaths struct {
	// StateRoot and CacheRoot are the configured roots, with any leading "~"
	// already replaced by the remote user's home directory.
	StateRoot string
	CacheRoot string

	// WorkspaceState is the per-workspace state directory that contains the
	// worktree, and the value "{remote_state}" expands to in [env].
	WorkspaceState string

	// Worktree is the synchronization mirror: the remote counterpart of the
	// local repository root.
	Worktree string

	// CacheDir is the per-workspace cache directory, and the value
	// "{remote_cache}" expands to in [env].
	CacheDir string

	// WorkDir is the remote counterpart of the caller's working directory,
	// preserving its position relative to the repository root (spec §11.2).
	WorkDir string
}

// buildRemotePaths assembles the remote layout. Remote paths are POSIX paths
// and are joined with "path", never "path/filepath" (spec §27.11); relDir
// arrives from workspace.Discover in the local separator form, so it is
// converted here rather than at every use.
//
// relDir is required to stay inside the worktree. workspace.Discover only ever
// produces a contained relative path, so a violation means an invariant broke
// upstream; the guard is here because WorkDir is handed to the remote host as a
// working directory and a "../.." would silently place the run outside the
// mirror rather than fail. It mirrors internal/safety's stance: refuse by name
// rather than normalize an escape away.
func buildRemotePaths(stateRoot, cacheRoot, sourceHost, workspaceID, relDir string) (remotePaths, error) {
	workspaceState := path.Join(stateRoot, "workspaces", sourceHost, workspaceID)
	worktree := path.Join(workspaceState, "worktree")
	rel := path.Clean(strings.ReplaceAll(relDir, `\`, "/"))
	switch {
	case rel == "." || rel == "":
		rel = ""
	case path.IsAbs(rel):
		return remotePaths{}, fmt.Errorf("working directory %q is absolute, not relative to the repository root", relDir)
	case rel == ".." || strings.HasPrefix(rel, "../"):
		return remotePaths{}, fmt.Errorf("working directory %q escapes the repository root", relDir)
	}
	return remotePaths{
		StateRoot:      stateRoot,
		CacheRoot:      cacheRoot,
		WorkspaceState: workspaceState,
		Worktree:       worktree,
		CacheDir:       path.Join(cacheRoot, workspaceID),
		WorkDir:        path.Join(worktree, rel),
	}, nil
}

// expandRemoteHome replaces a leading "~" in a remote path with home.
//
// It exists because internal/safety refuses a non-absolute root, so every path
// handed to a destructive or containment-checked operation must already be
// absolute. "~user" forms are rejected rather than guessed at: rexec always acts
// as the configured SSH user and has no way to resolve another account's home.
func expandRemoteHome(p, home string) (string, error) {
	switch {
	case p == "~":
		if home == "" {
			return "", errors.New("remote home directory is unknown")
		}
		return home, nil
	case strings.HasPrefix(p, "~/"):
		if home == "" {
			return "", errors.New("remote home directory is unknown")
		}
		return path.Join(home, p[2:]), nil
	case strings.HasPrefix(p, "~"):
		return "", errors.New("remote paths of the form ~user are not supported; use an absolute path")
	default:
		return p, nil
	}
}

// hasTilde reports whether a configured remote root still needs $HOME resolved.
func hasTilde(p string) bool { return strings.HasPrefix(p, "~") }

// xdistProbeArgv returns the argv that tests for pytest-xdist in the same
// environment the given pytest invocation would select, and whether argv is a
// recognized pytest form at all.
//
// The recognized forms mirror internal/parallel's adapter table exactly (spec
// §11.9.3). They are duplicated rather than exported from there because the two
// answer different questions — which interpreter to probe with, versus where to
// inject -n — and a probe that guessed the wrong environment would report xdist
// from the system Python for a command that runs under uv. Any change to the
// forms recognized in internal/parallel/transform.go must be mirrored here.
func xdistProbeArgv(argv []string) ([]string, bool) {
	if len(argv) == 0 {
		return nil, false
	}
	switch commandBase(argv[0]) {
	case "pytest", "py.test":
		// A bare `pytest` is whatever the remote PATH resolves, and its
		// interpreter is not knowable from the argv: a `python3 -c "import
		// xdist"` probe would answer for the system interpreter while
		// internal/parallel injects -n into a pytest that may live in a virtual
		// environment. Asking that exact executable whether it offers xdist's
		// option is the only probe guaranteed to describe the environment the
		// run will use.
		//
		// The plugin advertises "--numprocesses" in --help, so a grep for it is
		// the presence test; -p no:cacheprovider keeps the probe from writing a
		// .pytest_cache into the mirror. Anything unexpected (a broken conftest,
		// a non-zero help, no grep) leaves the pipeline non-zero, which
		// probeXdist reads as "unavailable" — the safe direction, since spec
		// §11.9.3 requires pytest to run unchanged unless xdist is known present.
		return shellArgv(shell.Quote(argv[0]) + " -p no:cacheprovider --help 2>/dev/null | grep -q -- --numprocesses"), true
	case "python", "python3":
		if isDashMPytest(argv, 1) {
			return []string{argv[0], "-c", "import xdist"}, true
		}
		// `python -m coverage run -m pytest ...`: coverage is only a wrapper
		// around this same interpreter, so the probe answers for argv[0] exactly
		// as the plain `-m pytest` case above does.
		if isDashMCoverageRunPytest(argv, 1) {
			return []string{argv[0], "-c", "import xdist"}, true
		}
	case "coverage":
		// Bare `coverage run -m pytest ...` resolves from PATH just like bare
		// `pytest`, and for the same reason its interpreter is not knowable from
		// argv. Run the exact command coverage would use, swapped to --help, so
		// the probe answers for whichever pytest coverage actually reaches.
		if isCoverageRunPytest(argv, 0) {
			return shellArgv(shell.Quote(argv[0]) +
				" run -m pytest -p no:cacheprovider --help 2>/dev/null | grep -q -- --numprocesses"), true
		}
	case "uv":
		if len(argv) >= 3 && argv[1] == "run" {
			switch commandBase(argv[2]) {
			case "pytest", "py.test":
				return []string{argv[0], "run", "python", "-c", "import xdist"}, true
			case "python", "python3":
				if isDashMPytest(argv, 3) {
					return []string{argv[0], "run", argv[2], "-c", "import xdist"}, true
				}
				// `uv run python -m coverage run -m pytest ...`: same uv-managed
				// interpreter as the `-m pytest` case, coverage is transparent to
				// which environment answers the probe.
				if isDashMCoverageRunPytest(argv, 3) {
					return []string{argv[0], "run", argv[2], "-c", "import xdist"}, true
				}
			case "coverage":
				// `uv run coverage run -m pytest ...`: uv's own environment is
				// what matters, same as `uv run pytest` — the coverage wrapper
				// runs inside it rather than selecting a different interpreter.
				if isCoverageRunPytest(argv, 2) {
					return []string{argv[0], "run", "python", "-c", "import xdist"}, true
				}
			}
		}
	}
	return nil, false
}

func isDashMPytest(argv []string, i int) bool {
	return len(argv) > i+1 && argv[i] == "-m" && argv[i+1] == "pytest"
}

// isCoverageRunPytest reports whether argv holds the fixed `coverage run -m
// pytest` sequence starting at i. Kept in exact lockstep with
// internal/parallel/transform.go's isCoverageRunPytest per the cross-file
// contract noted above xdistProbeArgv.
func isCoverageRunPytest(argv []string, i int) bool {
	return len(argv) > i+3 &&
		argv[i] == "coverage" && argv[i+1] == "run" &&
		argv[i+2] == "-m" && argv[i+3] == "pytest"
}

// isDashMCoverageRunPytest reports whether argv holds `-m coverage run -m
// pytest` at index i. Kept in exact lockstep with
// internal/parallel/transform.go's isDashMCoverageRunPytest per the
// cross-file contract noted above xdistProbeArgv.
func isDashMCoverageRunPytest(argv []string, i int) bool {
	return len(argv) > i+4 &&
		argv[i] == "-m" && argv[i+1] == "coverage" &&
		argv[i+2] == "run" && argv[i+3] == "-m" && argv[i+4] == "pytest"
}

// commandBase strips any directory prefix so /usr/bin/python3 is recognized.
func commandBase(cmd string) string {
	if cmd == "" || !strings.ContainsRune(cmd, '/') {
		return cmd
	}
	return path.Base(cmd)
}

// shellArgv wraps a shell expression as an argv. The expression is passed as a
// single argument to sh -c, so the shell — remote or local — parses it exactly
// as written and no rexec-side splitting can alter its meaning (spec §11.5).
func shellArgv(expr string) []string {
	return []string{"sh", "-c", expr}
}
