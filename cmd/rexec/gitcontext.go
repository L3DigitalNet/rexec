package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path"
	"strings"

	"github.com/L3DigitalNet/remote-execution/internal/remote"
	"github.com/L3DigitalNet/remote-execution/internal/sync"
	"github.com/L3DigitalNet/remote-execution/internal/worker"
	"github.com/L3DigitalNet/remote-execution/internal/workspace"
)

// The `[sync].git_context` opt-in, client side (issue #6).
//
// internal/sync owns what may leave the workstation and how it is transferred.
// This file owns the two things that must happen around that transfer: writing
// the generated remote config, and proving before the requested command starts
// that the materialized context describes the tree that was just synchronized.
//
// Consistency has a precise meaning here, and it is narrower than "the mirror
// equals the local checkout". The mirror deliberately carries uncommitted local
// modifications, so the working tree may differ from HEAD on the worker exactly
// as it does locally. What is proven is that history, refs, HEAD and the index
// describe the same revision and staged state the mirror was taken from:
//
//   - local HEAD is captured before the transfer and re-read after it, so a
//     rebase or checkout landing mid-transfer is caught rather than shipped;
//   - the worker resolves HEAD through ordinary Git discovery from the mirror
//     root and must report the same commit;
//   - that discovery must land on the mirror itself, which an empty
//     `rev-parse --show-prefix` proves: a non-empty prefix means Git walked up
//     past an absent context into some enclosing repository on the worker.
//
// Anything unproven fails before command start with reasonGitContextFailure, so
// a gate never runs against a stale or foreign repository and silently passes.

// gitContextScript writes the generated config and reports what the worker's
// own Git discovery sees, in one round trip.
//
// It is one command rather than two because the config is written by the same
// invocation that validates the result: PushGitContext's first pass has just
// deleted the previous config, so a context that is described as ready without
// this script having run would be a context Git may refuse to open.
//
// Cross-file contract with [readGitContextProbe], which parses exactly the two
// `key=value` lines below, and with [sync.Syncer.PushGitContext], which owns
// everything the script assumes already exists under $1. `set -e` makes a
// failed discovery abort with a non-zero status rather than print a partial
// report the parser would then have to distrust.
//
// The prefix is captured into a variable before it is printed, and that is not
// style: a command substitution used as a printf *operand* has its status
// discarded, so `printf '%s' "$(git rev-parse ...)"` would report an empty
// prefix — the value that passes the check — for a repository Git could not
// open at all. A standalone assignment keeps the substitution's status, which
// is what set -e acts on.
const gitContextScript = `set -e
printf '%s' "$2" > "$1/config"
cd "$3"
prefix=$(git rev-parse --show-prefix)
printf 'prefix=%s\n' "$prefix"
if oid=$(git rev-parse HEAD 2>/dev/null); then
	printf 'head=%s\n' "$oid"
else
	printf 'head=%s\n' "$4"
fi`

// gitContextProbe is the worker's answer to [gitContextScript].
type gitContextProbe struct {
	prefix string
	head   string
}

// materializeGitContext transfers the sanitized, disposable Git context and proves it
// corresponds to the synchronized revision.
//
// It runs after the mirror has converged and before any requested command, and
// every failure it returns is pre-command: nothing the caller asked for has
// started, so the invocation is free to fail closed.
func (rc *runContext) materializeGitContext(ctx context.Context, syncer *sync.Syncer, worktree string) error {
	gc, err := sync.DiscoverGitContext(ctx, rc.ws.Root)
	if err != nil {
		return err
	}
	slog.Info("materializing git context",
		"git_dir", gc.GitDir, "common_dir", gc.CommonDir, "head", gc.Head, "dest", syncer.GitContextDest())

	// Cross-file contract with [sync.Syncer.PushGitContext]: its object pass is
	// addressed at `{dest}/objects` and rsync creates only the final component
	// of a destination path, so the context directory must exist before the
	// transfer starts. It used to be created implicitly by the released
	// combined pass, which was addressed one level higher.
	//
	// It is [remote.Client.EnsureContainedDirs] rather than EnsureDirs because
	// this destination is *disposable*: the worker may run arbitrary commands
	// inside the mirror, and one of them can replace `.git` or its `objects`
	// child with a symlink pointing anywhere. `mkdir -p` adopts such a link,
	// and the D-005 pre-removal and every rsync pass below are then addressed
	// through it — deleting and writing outside the workspace (2026-08-31 Codex
	// review, finding 5). Both levels are proven, not just the top one, and the
	// containment root is derived from the destination itself so it cannot
	// disagree with the path the passes actually use.
	dest := syncer.GitContextDest()
	objects := path.Join(dest, sync.GitContextObjectsDirName)
	if err := rc.client.EnsureContainedDirs(ctx, path.Dir(dest), dest, objects); err != nil {
		return err
	}

	// The pre-transfer proof above is a point-in-time answer, so the removals
	// the transfer itself performs re-establish it: this hook refuses a root
	// that has become a symlink since. Restoring the released hook afterwards
	// keeps the change scoped to the Git context — the mirror repair's roots
	// have their containment semantics pinned by released tests.
	released := syncer.RemoveRemote
	syncer.RemoveRemote = rc.client.RemoveManyUnderContainedRoot
	defer func() { syncer.RemoveRemote = released }()

	// The same point-in-time problem applies to the passes themselves, which
	// only *write*: rsync addresses its destination by pathname, so a `.git`,
	// `objects` or ancestor swapped for a symlink after the proof above is
	// followed by every pass that comes later, and the --delete-excluded
	// metadata pass deletes through it. This hook is what lets internal/sync
	// re-prove the chain adjacent to each hosted pass, exactly as its own lstat
	// walk does in local mode (2026-08-31 Codex re-review, finding 1). It is
	// deliberately not the removal hook above: verification must not remove
	// anything, and a reference-side answer must be able to degrade sharing
	// without failing the invocation.
	releasedVerify := syncer.VerifyRemotePath
	syncer.VerifyRemotePath = rc.client.VerifyContainedPath
	defer func() { syncer.VerifyRemotePath = releasedVerify }()

	if err := syncer.PushGitContext(ctx, gc, rc.gitContextReference(ctx, gc, worktree)); err != nil {
		return err
	}

	// Re-reading HEAD after the transfer is the whole point of reading it
	// twice: objects and refs were captured at the start of the transfer and
	// HEAD and the index at its end, so a local checkout landing in between
	// would produce a remote repository that is internally plausible and wrong.
	after, err := sync.LocalHead(ctx, rc.ws.Root)
	if err != nil {
		return err
	}
	if after != gc.Head {
		return fmt.Errorf(
			"the local repository moved from %s to %s while its Git context was being transferred; the worker's copy would not describe the synchronized tree",
			gc.Head, after)
	}

	probe, err := rc.probeGitContext(ctx, syncer.GitContextDest(), worktree, sync.RemoteGitConfig(gc.ObjectFormat))
	if err != nil {
		return err
	}
	switch {
	case probe.prefix != "":
		return fmt.Errorf(
			"git on %s resolved %s into an enclosing repository (prefix %q) rather than the materialized context, so a command would read the wrong repository",
			rc.root.Remote.Host, worktree, probe.prefix)
	case probe.head != after:
		return fmt.Errorf(
			"the Git context on %s reports HEAD %s but the synchronized tree is at %s",
			rc.root.Remote.Host, probe.head, after)
	}
	slog.Info("git context ready", "head", probe.head, "worktree", worktree)
	return nil
}

// gitContextReference bootstraps this repository's shared object-store
// reference and returns the absolute remote path of its `context` directory, or
// "" when the invocation must materialize a private object store (FR-029).
//
// The reference is an ordinary workspaces-root entry: a directory named by
// [workspace.ReferenceID] holding `context/objects` and a `last-used` stamp,
// and nothing else. Bootstrapping it is therefore a *call* to the same
// [remote.Client.EnsureWorkspace] that bootstraps a workspace, which is what
// keeps the stamp identical to a workspace's — refreshed on every
// materialization, so `reclaim` dates the reference by its `stamp` signal
// rather than by a subtree scan and removes it as an ordinary idle entry when
// it stops being used. That is the whole of the reference's lifecycle: there is
// no collector, no interlock and no schema.
//
// Every failure here returns "" after a log line and never reaches the caller.
// Sharing is an optimization; losing it costs disk on the worker and nothing
// else, while failing the invocation over it would turn an optimization into a
// correctness precondition (D-006).
//
// The workspaces root is derived from the worker-reported worktree
// (`{workspaces}/{workspace-id}/worktree`, as workerPaths in run.go builds it)
// rather than threaded down separately, so the reference can only ever be
// created as a sibling of the workspace being materialized.
func (rc *runContext) gitContextReference(ctx context.Context, gc sync.GitContext, worktree string) string {
	host, err := os.Hostname()
	if err != nil {
		slog.Info("git context object sharing unavailable: local hostname unknown", "error", err)
		return ""
	}
	workspaces := path.Dir(path.Dir(worktree))
	if !path.IsAbs(workspaces) || path.Clean(workspaces) != workspaces || workspaces == "/" {
		slog.Info("git context object sharing unavailable: unusable workspaces root", "workspaces", workspaces)
		return ""
	}
	// WorkspacePath applies the worker's own segment grammar, so a reference
	// name that could not be created remotely is refused here rather than
	// producing a failing control operation.
	reference, err := worker.Layout{Workspaces: workspaces}.WorkspacePath(workspace.ReferenceID(host, gc.CommonDir))
	if err != nil {
		slog.Info("git context object sharing unavailable: reference identity rejected", "error", err)
		return ""
	}
	contextDir := path.Join(reference, gitContextReferenceDirName)
	if err := rc.client.EnsureWorkspace(ctx, reference, contextDir); err != nil {
		slog.Info("git context object sharing unavailable: reference could not be prepared",
			"reference", reference, "error", err)
		return ""
	}
	// EnsureWorkspace's own `mkdir -p` would adopt a symlink planted at
	// `context`, and the reference's object pass writes there with rsync. The
	// same containment proof the workspace destination gets therefore applies
	// here, and its failure degrades rather than fails: sharing is an
	// optimization (D-006).
	if err := rc.client.EnsureContainedDirs(ctx, reference, contextDir,
		path.Join(contextDir, sync.GitContextObjectsDirName)); err != nil {
		slog.Info("git context object sharing unavailable: reference path is not contained",
			"reference", contextDir, "error", err)
		return ""
	}
	slog.Info("git context reference ready", "reference", contextDir)
	return contextDir
}

// gitContextReferenceDirName is the one directory a context reference holds.
// Its `objects` child is the shared object store and is the only thing ever
// written under a reference: no ref, `packed-refs`, `shallow`, HEAD, index or
// generated config may be materialized here, because those are mutable or
// per-checkout and sharing them would export one workspace's Git state to its
// siblings (FR-029, D-011).
const gitContextReferenceDirName = "context"

// probeGitContext runs [gitContextScript] and parses its report.
//
// It goes through RunControl rather than Run: this is a pre-command control
// operation, so a lost connection here must be classified as "nothing started"
// rather than as the requested command's completion being unknown.
func (rc *runContext) probeGitContext(ctx context.Context, gitDir, worktree, config string) (gitContextProbe, error) {
	var stdout, stderr strings.Builder
	code, err := rc.client.RunControl(ctx, "git-context", remote.Command{
		Argv:   []string{"sh", "-c", gitContextScript, "rexec-git-context", gitDir, config, worktree, sync.UnbornHead},
		Stdout: &stdout,
		Stderr: &stderr,
	})
	if err != nil {
		return gitContextProbe{}, err
	}
	if code != 0 {
		return gitContextProbe{}, fmt.Errorf(
			"preparing the Git context on %s exited %d; the worker needs a git executable for [sync].git_context%s",
			rc.root.Remote.Host, code, remoteDetail(stderr.String()))
	}
	return readGitContextProbe(stdout.String())
}

// readGitContextProbe parses the worker's report.
//
// A missing field is a failure rather than a default: the two answers are the
// consistency proof itself, and reading an absent one as "empty" would turn a
// truncated report into a passing check.
func readGitContextProbe(out string) (gitContextProbe, error) {
	var probe gitContextProbe
	seen := map[string]bool{}
	for line := range strings.SplitSeq(out, "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			continue
		}
		switch key {
		case "prefix":
			probe.prefix, seen["prefix"] = value, true
		case "head":
			probe.head, seen["head"] = value, true
		}
	}
	if !seen["prefix"] || !seen["head"] {
		return gitContextProbe{}, errors.New("the worker's Git context report was incomplete")
	}
	return probe, nil
}

// remoteDetail folds captured remote stderr into a single trailing clause, or
// nothing when the worker said nothing.
func remoteDetail(stderr string) string {
	s := strings.TrimSpace(stderr)
	if s == "" {
		return ""
	}
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return ": " + s
}
