package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/L3DigitalNet/remote-execution/internal/remote"
	"github.com/L3DigitalNet/remote-execution/internal/sync"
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

	if err := syncer.PushGitContext(ctx, gc); err != nil {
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
