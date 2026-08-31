package main

// This file owns the client half of FR-031's protected span for run mode: the
// one shared hold a run keeps on its workspace's exclusion object from before
// the first byte reaches the workspace until after the last `--pull` byte.
//
// Why one span rather than a lock per phase. The object exists to exclude
// whole-workspace removal, not to serialize phases, and a hold that is dropped
// and re-taken between phases is exactly the race FR-030 disclosed: `reclaim`
// only has to win one boundary to delete a mirror that a run is still using
// (plan D-015). The lock is deliberately not taken on the `last-used` stamp,
// whose inode ordinary use replaces, so two parties would lock two inodes at
// one path and each believe it excluded the other.
//
// Why the hold lives in a worker-side process rather than in this client. A
// client that is SIGKILLed, crashes, or loses its network cannot run any
// cleanup path, so the only release mechanism that always runs is the kernel
// releasing a dead process's locks. [remote.Session] is therefore the hold
// itself; releasing it is closing its stdin and reaping it, and there is no
// compensating step anywhere in this package.
//
// Requirements: nothing beyond what FR-030's removal already needs on the
// worker — util-linux `flock(1)`, coreutils `timeout`, `stat`, `readlink` and
// `od`, and a Linux `/proc/self/fd`. internal/remote's holder script owns all of
// them; this file only starts, retains, and releases it.

import (
	"context"
	"log/slog"

	"github.com/L3DigitalNet/remote-execution/internal/remote"
)

// spanHolder is one run's live protected span.
//
// The zero value is not usable: a spanHolder only ever exists because a worker
// process reported that it holds the object shared and revalidated it.
type spanHolder struct {
	// session IS the hold. Nothing else in this process represents it, and
	// nothing this process does other than releasing or dying ends it.
	session *remote.Session

	// triple names which exclusion object the span began on — device, inode and
	// generation token, all read under the holder's own lock. It is retained for
	// the whole span because the command wrapper must prove its own hold equals
	// this one: the path alone accepts a replacement object created after a
	// removal, and device and inode alone accept it too, an inode number being
	// reusable once its last link is gone (EC-033).
	//
	// It carries the token, so it is never logged, displayed, or persisted
	// (REQ-028, plan D-002).
	triple remote.IdentityTriple

	// workspace is the worker path the span covers, kept for diagnostics that
	// must name the workspace without naming the triple.
	workspace string
}

// acquireSpan opens the run's protected span on the workspace under root.
//
// It returns only once a worker-side holder reports that it holds the exclusion
// object shared and has revalidated it, which is what makes "no byte was
// transferred before the hold existed" true by construction: every caller
// invokes this before the first transfer and fails the invocation on error.
//
// Failure policy: an acquisition failure is fatal before command start and is
// never downgraded to a warning. The returned error carries internal/remote's
// classification, which [spanFailureReason] maps onto ERR-012's status split;
// callers must consult the caller's context first, because a cancelled
// acquisition is ERR-008 rather than ERR-012.
func (rc *runContext) acquireSpan(ctx context.Context, root string, paths runPaths) (*spanHolder, error) {
	session, triple, err := rc.client.StartExclusionHolder(ctx, remote.ExclusionSpec{
		Root:      root,
		Workspace: paths.workspace,
		Worktree:  paths.worktree,
	})
	if err != nil {
		return nil, err
	}
	// The workspace, never the triple: the token must not reach a log record.
	slog.Debug("exclusion span acquired", "workspace", paths.workspace)
	return &spanHolder{session: session, triple: triple, workspace: paths.workspace}, nil
}

// release ends the span by closing the holder's stdin and reaping it.
//
// It must not be called before the last retrieved byte: releasing early hands
// the workspace to any remover while this invocation is still using it.
//
// Draining is safe here rather than a deadlock risk, which is a cross-file
// contract with [remote.Session.Close]: Close preserves every line the worker
// wrote and blocks a caller that has stopped reading, and the holder writes
// exactly one line — the readiness report [remote.Client.StartExclusionHolder]
// has already consumed — before it blocks on its stdin.
func (h *spanHolder) release() {
	res := h.session.Close()
	if res.Err != nil {
		// The span is over either way: the holder is dead, so the lock is
		// released. A holder that died badly is worth recording and is not worth
		// failing an invocation whose command has already run.
		slog.Debug("exclusion span released after a holder failure", "workspace", h.workspace, "error", res.Err)
		return
	}
	slog.Debug("exclusion span released", "workspace", h.workspace, "status", res.Code)
}

// spanFailureReason maps an acquisition failure onto ERR-012's status split.
//
// The split is between "the worker or its holder process is unreachable",
// which is `20`, and "the failure is client-side", which is `21`. A holder that
// reported an unusable object — a containment rejection or an absent, truncated
// or malformed token — exits with its own status and reaches here as a client
// failure, which is the `21` side: the worker answered, and what it answered
// was that this workspace cannot be used.
//
// Caller cancellation is NOT classified here. A cancelled acquisition surfaces
// from internal/remote as TransportAfterStart, which is indistinguishable at
// that layer from a transport lost on its own, so the caller must test its own
// context first and report ERR-008 `pre_command_cancelled` — never ERR-012 —
// when it is done. Nothing failed to acquire in that case and no acquired hold
// was observed lost.
func spanFailureReason(err error) outcomeReason {
	if remote.KindOf(err) == remote.ClientFailure {
		return reasonClientConfig
	}
	return reasonWorkerUnavailable
}
