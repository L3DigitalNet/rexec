package remote

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/L3DigitalNet/rexec/internal/exec"
	"github.com/L3DigitalNet/rexec/internal/parallel"
	"github.com/L3DigitalNet/rexec/internal/safety"
	"github.com/L3DigitalNet/rexec/internal/shell"
)

// ErrCPUDetection reports that remote logical-CPU detection failed. It is
// recoverable: remote execution may continue with automatic parallelism
// disabled for that invocation (spec §11.9.1).
var ErrCPUDetection = errors.New("remote: CPU detection failed")

// Preflight timeout bounds. The preflight exists so that an offline host costs
// only a bounded probe before local fallback (spec §27.4), which means it must
// have its own deadline: ConnectTimeout alone bounds only the TCP/handshake
// phase, not authentication or a hung remote shell.
const (
	preflightGrace      = 5 * time.Second
	preflightMinTimeout = 5 * time.Second
	preflightMaxTimeout = 30 * time.Second
)

// Preflight determines whether the host can accept a noninteractive command,
// by running `true` remotely under a bounded deadline.
//
// Every failure mode — ssh not startable, non-zero exit, authentication prompt
// suppressed by BatchMode, timeout — is reported as one explicit
// RemoteUnavailable error, so callers decide fallback from the classification
// rather than by inspecting generic subprocess errors later (spec §27.4).
func (c *Client) Preflight(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, c.preflightTimeout())
	defer cancel()

	var stderr strings.Builder
	_, code, err := c.runner().Output(ctx, exec.Cmd{
		Argv:   c.sessionArgv(ctx, "true"),
		Stderr: &stderr,
	})
	if err != nil {
		return &Error{Kind: RemoteUnavailable, Op: "preflight", Host: c.Host, Err: err}
	}
	if code != 0 {
		return &Error{
			Kind: RemoteUnavailable,
			Op:   "preflight",
			Host: c.Host,
			Err:  fmt.Errorf("ssh exited %d%s", code, detail(stderr.String())),
		}
	}
	return nil
}

func (c *Client) preflightTimeout() time.Duration {
	d := time.Duration(c.SSH.ConnectTimeoutSeconds)*time.Second + preflightGrace
	return min(max(d, preflightMinTimeout), preflightMaxTimeout)
}

// DetectCPUs reports the number of logical CPUs available to remote processes,
// probing `nproc` first and falling back to `getconf _NPROCESSORS_ONLN`.
//
// The count must come from the remote host: the local CPU count says nothing
// about the remote one (spec §27.7). A returned error wraps ErrCPUDetection and
// is not fatal — the caller continues with automatic parallelism disabled.
func (c *Client) DetectCPUs(ctx context.Context) (int, error) {
	probes := []string{"nproc", "getconf _NPROCESSORS_ONLN"}
	var problems []error
	for _, probe := range probes {
		out, code, err := c.probe(ctx, probe)
		switch {
		case err != nil:
			problems = append(problems, fmt.Errorf("%s: %w", probe, err))
			continue
		case code != 0:
			problems = append(problems, fmt.Errorf("%s: exited %d", probe, code))
			continue
		}
		n, parseErr := parallel.ParseCPUCount(out)
		if parseErr != nil {
			problems = append(problems, fmt.Errorf("%s: %w", probe, parseErr))
			continue
		}
		return n, nil
	}
	return 0, fmt.Errorf("%w on %s: %w", ErrCPUDetection, c.Host, errors.Join(problems...))
}

// EnsureDirs creates the given remote directories (and their parents) if they
// do not exist. Calling it with no directories is a no-op.
func (c *Client) EnsureDirs(ctx context.Context, dirs ...string) error {
	if len(dirs) == 0 {
		return nil
	}
	for _, dir := range dirs {
		if strings.TrimSpace(dir) == "" {
			return &Error{
				Kind: ClientFailure,
				Op:   "mkdir",
				Host: c.Host,
				Err:  fmt.Errorf("%w: empty remote directory", ErrInvalidCommand),
			}
		}
	}
	cmd := "mkdir -p -- " + shell.QuoteCommand(dirs)
	return c.runControl(ctx, "mkdir", cmd)
}

// EnsureContainedDirs creates directories below root, refusing any path whose
// components below root are not real directories the worker owns.
//
// It exists because [EnsureDirs] is `mkdir -p`, which *follows* an existing
// symlink: a worker-side command that replaced a disposable directory — the
// Git context's `.git`, or its `objects` child — with a link to somewhere else
// would have that link silently adopted, and every later removal and rsync pass
// addressed at the same path would then write and delete outside the workspace
// (2026-08-31 Codex review, finding 5). Lexical validation alone cannot see
// that; only an `lstat` of each component can.
//
// Containment is checked against root *lexically*, and root is deliberately
// never resolved with `realpath`. Resolving it is the defect being fixed: it
// answers "where does this path point", when the question is "is this path
// still the directory we created". A symlinked ancestor above root is out of
// scope by the same reasoning — the workspaces root is worker-owned
// infrastructure, while everything below it is written by synchronization.
//
// Each directory is expanded into its ancestor chain below root and every link
// in that chain is checked and created in order, so on success the whole path
// from root down is symlink-free. A component that exists as a symlink, or as
// anything other than a directory, is a refusal rather than a repair: the
// removal is a destructive operation on attacker-chosen state, and the caller
// (a Git-context materialization) is free to fail closed or degrade.
func (c *Client) EnsureContainedDirs(ctx context.Context, root string, dirs ...string) error {
	fail := func(err error) error {
		return &Error{Kind: ClientFailure, Op: "mkdir", Host: c.Host, Err: err}
	}
	if strings.TrimSpace(root) == "" || strings.ContainsAny(root, "\r\n") {
		return fail(fmt.Errorf("%w: unusable containment root %q", ErrInvalidCommand, root))
	}
	if len(dirs) == 0 {
		return nil
	}
	var chain []string
	for _, dir := range dirs {
		validated, err := safety.ValidateUnderRoot(root, dir)
		if err != nil {
			return fail(err)
		}
		if strings.ContainsAny(validated, "\r\n") {
			return fail(errors.New("remote directory paths must not contain newlines"))
		}
		// Ancestors first: the script checks and creates in argument order, so
		// a deeper path may not be reached before its parent has been proven.
		rel := strings.TrimPrefix(validated, root+"/")
		prefix := root
		for component := range strings.SplitSeq(rel, "/") {
			prefix = path.Join(prefix, component)
			if !slices.Contains(chain, prefix) {
				chain = append(chain, prefix)
			}
		}
	}

	slog.Info("ensuring contained remote directories", "host", c.Host, "root", root, "paths", chain)
	argv := append([]string{"sh", "-c", ensureContainedDirsScript, "rexec-mkdir", root}, chain...)
	return c.runControl(ctx, "mkdir", shell.QuoteCommand(argv))
}

// ensureContainedDirsScript runs on the remote host: root in $1, then every
// path to prove and create, parents before children.
//
// `mkdir` is used without `-p` on purpose. `-p` accepts an existing symlink to
// a directory as success, which is exactly the escape this refuses; the
// unconditional `-L` test before it is what turns that case into an error.
const ensureContainedDirsScript = `if [ -L "$1" ] || [ ! -d "$1" ]; then
  printf 'rexec: containment root is not a directory: %s\n' "$1" >&2; exit 1
fi
root=$1
shift
for arg in "$@"; do
  case "$arg" in
    "$root"/*) ;;
    *) printf 'rexec: refusing path outside %s: %s\n' "$root" "$arg" >&2; exit 1 ;;
  esac
  if [ -L "$arg" ]; then
    printf 'rexec: refusing symlinked path %s\n' "$arg" >&2; exit 1
  elif [ -e "$arg" ]; then
    if [ ! -d "$arg" ]; then
      printf 'rexec: refusing non-directory path %s\n' "$arg" >&2; exit 1
    fi
  elif ! mkdir -- "$arg"; then
    exit 1
  fi
done`

// VerifyContainedPath re-proves that every component from root down to target
// is still a real directory the worker owns, without creating, resolving or
// removing anything.
//
// It is [Client.EnsureContainedDirs] with the creation removed, and it exists
// because the creation is what made that method unusable as a *repeated* proof:
// materialization is many round trips long and the workspace is shared by
// design, so a concurrent shared holder's command can replace `.git`, `objects`
// or an ancestor with a symlink after the pre-transfer proof and before one of
// the rsync passes that follow it. Cross-file contract: internal/sync calls
// this adjacent to each pass through the Syncer.VerifyRemotePath hook, which
// cmd/rexec/gitcontext.go wires to this method; the local-mode half of the same
// proof is the lstat walk in Syncer.verifyPassDest.
//
// A MISSING component — including a missing target — is success, and that is
// the requirement rather than a leniency: the D-005 pre-removal deletes the
// object store immediately before the pass that re-creates it, so absence is
// the ordinary state at the moment of the check. Rejected alternative:
// [Client.ResolveUnderRoot], whose `realpath -e` cannot tell that legitimate
// absence from a symlinked destination and fails the whole materialization on
// it.
//
// Containment is checked lexically against root and root is never resolved,
// for the reason given on EnsureContainedDirs: the question is whether the path
// is still the directory we created, not where it points.
func (c *Client) VerifyContainedPath(ctx context.Context, root, target string) error {
	fail := func(err error) error {
		return &Error{Kind: ClientFailure, Op: "verify", Host: c.Host, Err: err}
	}
	if strings.TrimSpace(root) == "" || strings.ContainsAny(root, "\r\n") {
		return fail(fmt.Errorf("%w: unusable containment root %q", ErrInvalidCommand, root))
	}
	validated, err := safety.ValidateUnderRoot(root, target)
	if err != nil {
		return fail(err)
	}
	if strings.ContainsAny(validated, "\r\n") {
		return fail(errors.New("remote directory paths must not contain newlines"))
	}
	var chain []string
	prefix := root
	for component := range strings.SplitSeq(strings.TrimPrefix(validated, root+"/"), "/") {
		prefix = path.Join(prefix, component)
		chain = append(chain, prefix)
	}

	argv := append([]string{"sh", "-c", verifyContainedPathScript, "rexec-verify", root}, chain...)
	return c.runControl(ctx, "verify", shell.QuoteCommand(argv))
}

// verifyContainedPathScript runs on the remote host: root in $1, then every
// component to prove, parents before children.
//
// The `-L` test precedes the existence test on purpose, and both precede any
// use of the path: `[ -e ]` follows the link, so a symlink to a directory would
// pass a `-d` test alone. A component that does not exist ends nothing — the
// loop simply accepts it, because its children cannot exist either and the pass
// that follows creates only the final component itself.
const verifyContainedPathScript = `if [ -L "$1" ] || [ ! -d "$1" ]; then
  printf 'rexec: containment root is not a directory: %s\n' "$1" >&2; exit 1
fi
root=$1
shift
for arg in "$@"; do
  case "$arg" in
    "$root"/*) ;;
    *) printf 'rexec: refusing path outside %s: %s\n' "$root" "$arg" >&2; exit 1 ;;
  esac
  if [ -L "$arg" ]; then
    printf 'rexec: refusing symlinked path %s\n' "$arg" >&2; exit 1
  elif [ -e "$arg" ] && [ ! -d "$arg" ]; then
    printf 'rexec: refusing non-directory path %s\n' "$arg" >&2; exit 1
  fi
done`

// RemoveUnderRoot deletes target, which must resolve strictly below root.
//
// Validation happens before any command string is built, so an empty, relative,
// traversing or root-equal identifier can never reach `rm -rf` (spec §24). The
// generated command prints the exact path it removes to the remote stderr
// (spec §17.4).
//
// The local validation is only the first boundary: an intermediate component
// can be a remote symlink. The remote command therefore resolves both paths,
// rechecks strict containment, and removes the resolved target. Passing the
// original lexical path to rm would let an ancestor symlink escape the root.
func (c *Client) RemoveUnderRoot(ctx context.Context, root, target string) error {
	validated, err := safety.ValidateUnderRoot(root, target)
	if err != nil {
		return &Error{Kind: ClientFailure, Op: "remove", Host: c.Host, Err: err}
	}
	if strings.ContainsAny(root, "\r\n") || strings.ContainsAny(validated, "\r\n") {
		return &Error{
			Kind: ClientFailure,
			Op:   "remove",
			Host: c.Host,
			Err:  errors.New("remote removal paths must not contain newlines"),
		}
	}

	slog.Info("removing remote path", "host", c.Host, "path", validated)
	cmd := shell.QuoteCommand([]string{"sh", "-c", removeUnderRootScript, "rexec-remove", root, validated})
	return c.runControl(ctx, "remove", cmd)
}

// RemoveManyUnderRoot deletes several targets, each of which must resolve
// strictly below root, in a single round trip.
//
// It exists for the mirror repair in internal/sync, which discovers a small set
// of paths the worker copy is holding on to and must remove them between two
// rsync passes: one ssh connection per path would put the repair's cost in the
// hands of whatever the mirror happened to accumulate.
//
// The guarantees are exactly [RemoveUnderRoot]'s, per target and in order: local
// validation before any command string exists, remote realpath containment
// against a resolved root, and one printed line per removal on the remote
// stderr. The first target that fails containment aborts the rest, so a caller
// cannot end up with a partially applied list it believes was fully validated.
// An empty list makes no connection at all.
func (c *Client) RemoveManyUnderRoot(ctx context.Context, root string, targets []string) error {
	validated, err := c.validateRemovalBatch(root, targets)
	if err != nil || len(validated) == 0 {
		return err
	}

	slog.Info("removing remote paths", "host", c.Host, "paths", validated)
	argv := append([]string{"sh", "-c", removeManyUnderRootScript, "rexec-remove", root}, validated...)
	return c.runControl(ctx, "remove", shell.QuoteCommand(argv))
}

// validateRemovalBatch is the local half of both multi-target removals: an
// empty batch (reported as a nil slice, so the caller makes no connection), the
// newline rejection the generated command string depends on, and lexical
// containment for every target. Sharing it keeps the two entry points from
// drifting into different local guarantees, which is the same reason the two
// remote scripts share their loop text.
func (c *Client) validateRemovalBatch(root string, targets []string) ([]string, error) {
	fail := func(err error) ([]string, error) {
		return nil, &Error{Kind: ClientFailure, Op: "remove", Host: c.Host, Err: err}
	}
	if len(targets) == 0 {
		return nil, nil
	}
	if strings.ContainsAny(root, "\r\n") {
		return fail(errors.New("remote removal paths must not contain newlines"))
	}
	validated := make([]string, 0, len(targets))
	for _, target := range targets {
		v, err := safety.ValidateUnderRoot(root, target)
		if err != nil {
			return fail(err)
		}
		if strings.ContainsAny(v, "\r\n") {
			return fail(errors.New("remote removal paths must not contain newlines"))
		}
		validated = append(validated, v)
	}
	return validated, nil
}

// removeUnderRootPrelude resolves the root and is shared by both removal
// scripts. A root that never existed is already clean, while a dangling root
// symlink is deliberately not treated as absent. It also carries
// [RemoveTreeShellFunctions], which the shared target fragment calls.
const removeUnderRootPrelude = RemoveTreeShellFunctions + `if [ ! -e "$1" ] && [ ! -L "$1" ]; then exit 0; fi
root=$(realpath -e -- "$1") || exit 1
`

// removeUnderRootTarget validates and removes the target in "$2" against the
// already-resolved "$root". realpath -m supports a missing target below an
// existing root, so removing something already gone is a success. The removal
// is rexec_remove_tree rather than a bare `rm -rf`, so a target holding
// read-only directories (a Go module cache above all) is removed instead of
// failing the caller on every retry (bug 024).
//
// It is a fragment rather than a shell function so that both scripts run
// byte-identical validation text: a divergence between the single- and
// multi-target paths would be a containment check that exists in only one of
// them.
const removeUnderRootTarget = `target=$(realpath -m -- "$2") || exit 1
case "$target" in
  "$root"/*) ;;
  *) printf 'rexec: refusing path outside %s: %s\n' "$root" "$target" >&2; exit 1 ;;
esac
printf 'rexec: removing %s\n' "$target" >&2
rexec_remove_tree "$target"`

// removeUnderRootScript runs on the remote host: root in $1, target in $2.
const removeUnderRootScript = removeUnderRootPrelude + removeUnderRootTarget

// removeManyUnderRootScript runs on the remote host: root in $1, targets in the
// remaining positional parameters.
//
// `for arg in "$@"` expands the positional parameters once, before the first
// iteration, so re-setting them inside the loop is safe — and it is what lets
// the shared fragment above keep reading its target from "$2" instead of being
// duplicated with a different parameter name. The loop aborts on the first
// refusal, matching the single-target script's exit-on-refusal.
const removeManyUnderRootScript = removeUnderRootPrelude + removeManyUnderRootLoop

// removeManyUnderRootLoop is the multi-target loop both multi-target scripts
// share, so the two preludes are the only thing that differs between them.
const removeManyUnderRootLoop = `shift
for arg in "$@"; do
  set -- "$root" "$arg"
  ` + removeUnderRootTarget + ` || exit 1
done`

// RemoveManyUnderContainedRoot is [Client.RemoveManyUnderRoot] with one extra
// refusal: a root that is itself a symlink.
//
// It exists for the Git-context materialization, whose removal roots are the
// disposable `.git`, its `objects` child and the shared reference's `objects`.
// Every one of those is a directory a worker-side command can replace with a
// link, and the shared prelude resolves the root with `realpath` before
// checking the targets — so a symlinked root becomes the accepted containment
// root and its target's children are removed instead (2026-08-31 Codex review,
// finding 5). Refusing the root closes that, and the released per-target check
// then covers a symlinked component *inside* the root, whose resolved path
// falls outside.
//
// It is a separate method rather than a change to [Client.RemoveManyUnderRoot]
// because the released mirror-repair and reclamation callers have their
// containment semantics pinned by released tests; consolidating the two is
// safe only once those semantics are re-proven.
func (c *Client) RemoveManyUnderContainedRoot(ctx context.Context, root string, targets []string) error {
	validated, err := c.validateRemovalBatch(root, targets)
	if err != nil || len(validated) == 0 {
		return err
	}
	slog.Info("removing contained remote paths", "host", c.Host, "root", root, "paths", validated)
	argv := append([]string{"sh", "-c", removeManyUnderContainedRootScript, "rexec-remove", root}, validated...)
	return c.runControl(ctx, "remove", shell.QuoteCommand(argv))
}

// removeUnderContainedRootPrelude refuses a symlinked root before resolving it.
// The `-e`/`-L` test above it is the released idempotence rule: a root that
// never existed is already clean.
const removeUnderContainedRootPrelude = RemoveTreeShellFunctions + `if [ ! -e "$1" ] && [ ! -L "$1" ]; then exit 0; fi
if [ -L "$1" ]; then
  printf 'rexec: refusing a symlinked removal root: %s\n' "$1" >&2; exit 1
fi
root=$(realpath -e -- "$1") || exit 1
`

// removeManyUnderContainedRootScript is the contained variant end to end: the
// symlink-refusing prelude plus a loop that re-proves containment adjacent to
// each rm rather than only once per batch.
const removeManyUnderContainedRootScript = removeUnderContainedRootPrelude + removeManyUnderContainedRootLoop

// removeManyUnderContainedRootLoop is removeManyUnderRootLoop with the
// component re-verification moved to the last possible instant.
//
// The released loop resolves every target with realpath and then removes it,
// and the resolution of the FIRST target can precede the rm of the LAST by an
// unbounded interval. The workspace this runs in is shared by design -- run
// mode spans share a workspace, and a shared holder's requested command may be
// hostile -- so a concurrent command can replace `.git`, `objects` or any
// ancestor with a symlink inside that interval, and rm -rf then descends
// through the replacement into a directory outside the workspace (2026-08-31
// Codex re-review, finding 1).
//
// The walk below re-lstats every ancestor component of the resolved target,
// from the containment root down, in the same shell and immediately before the
// rm. The final component is deliberately not tested: realpath -m already
// resolved it, and rm never follows a terminal symlink -- it unlinks the link
// itself -- so a link appearing there removes nothing outside the root.
//
// RESIDUAL, structural and deliberate: the last check and the rm are separate
// syscalls, so a swap landing between them is still followed. Closing it
// completely needs a descriptor-addressed removal (openat/unlinkat with
// O_NOFOLLOW from a held root descriptor), which no POSIX shell utility offers
// and which the rsync passes in internal/sync/gitcontext.go cannot use either
// -- rsync addresses its destination by pathname. The precondition is a
// concurrent shared holder in the SAME workspace running a hostile command, and
// the window is reduced from "the whole batch" to one syscall boundary per
// path. The same residual is disclosed in
// docs/evidence/rexec-v0.6.0/fr031-proof-summary.md.
//
// A target holding read-only directories (bug 024) takes a second pass: the
// first rm fails, rexec_make_tree_writable repairs the directory modes, and the
// component walk runs AGAIN before the second rm. That is why this loop does not
// simply call rexec_remove_tree: the repair walk is unbounded in time, and a
// second rm issued after it without a fresh walk would reopen exactly the
// whole-interval swap window the walk exists to shrink. `continue 2` resumes the
// outer per-target loop once a pass has removed its target.
const removeManyUnderContainedRootLoop = `shift
for arg in "$@"; do
  set -- "$root" "$arg"
  target=$(realpath -m -- "$2") || exit 1
  case "$target" in
    "$root"/*) ;;
    *) printf 'rexec: refusing path outside %s: %s\n' "$root" "$target" >&2; exit 1 ;;
  esac
  for pass in 1 2; do
    rest=${target#"$root"/}
    prefix=$root
    if [ -L "$prefix" ]; then
      printf 'rexec: refusing a symlinked removal root: %s\n' "$prefix" >&2; exit 1
    fi
    while [ "$rest" != "${rest#*/}" ]; do
      prefix=$prefix/${rest%%/*}
      rest=${rest#*/}
      if [ -L "$prefix" ]; then
        printf 'rexec: refusing symlinked path %s\n' "$prefix" >&2; exit 1
      fi
    done
    if [ "$pass" = 2 ]; then
      rm -rf -- "$target" || exit 1
      continue 2
    fi
    printf 'rexec: removing %s\n' "$target" >&2
    rm -rf -- "$target" 2>/dev/null && continue 2
    rexec_make_tree_writable "$target"
  done
done`

// ResolveUnderRoot returns target's canonical remote path after verifying that
// both it and root exist and that the resolved target is strictly below the
// resolved root.
//
// It has no production caller: since the batched retrieval (spec FR-041),
// every --pull path resolves through [Client.ResolveManyUnderRoot]. It is kept
// as the released single-path behavior that ResolveManyUnderRoot's parity
// tests compare against. Do not wire it back into retrieval: its `$()` capture
// strips trailing newlines from a canonical name, so a target whose real name
// ends in a newline can resolve to a different, existing sibling.
func (c *Client) ResolveUnderRoot(ctx context.Context, root, target string) (string, error) {
	validated, err := safety.ValidateUnderRoot(root, target)
	if err != nil {
		return "", &Error{Kind: ClientFailure, Op: "resolve", Host: c.Host, Err: err}
	}
	if strings.ContainsAny(root, "\r\n") || strings.ContainsAny(validated, "\r\n") {
		return "", &Error{
			Kind: ClientFailure,
			Op:   "resolve",
			Host: c.Host,
			Err:  errors.New("remote resolution paths must not contain newlines"),
		}
	}

	var stdout, stderr strings.Builder
	code, err := c.RunControl(ctx, "resolve", Command{
		Argv:   []string{"sh", "-c", resolveUnderRootScript, "rexec-resolve", root, validated},
		Stdout: &stdout,
		Stderr: &stderr,
	})
	if err != nil {
		return "", err
	}
	if code != 0 {
		return "", &Error{
			Kind: RemoteExit,
			Op:   "resolve",
			Host: c.Host,
			Err:  fmt.Errorf("remote command exited %d%s", code, detail(stderr.String())),
		}
	}

	resolved := strings.TrimSuffix(stdout.String(), "\n")
	if resolved == "" || strings.ContainsAny(resolved, "\r\n") {
		return "", &Error{
			Kind: ControlFailure,
			Op:   "resolve",
			Host: c.Host,
			Err:  errors.New("remote resolver returned an invalid path"),
		}
	}
	return resolved, nil
}

// ArtifactIsDirUnderRoot reports whether a contained, existing artifact is a
// directory. Like [Client.ResolveUnderRoot] it has no production caller and is
// kept as the parity reference for ResolveManyUnderRoot's type answer.
func (c *Client) ArtifactIsDirUnderRoot(ctx context.Context, root, target string) (bool, error) {
	// Keep the root-relative request: a canonical absolute source may be
	// lexically outside an aliased root before ResolveUnderRoot resolves it.
	resolved, err := c.ResolveUnderRoot(ctx, root, target)
	if err != nil {
		return false, err
	}
	var stdout, stderr strings.Builder
	code, err := c.RunControl(ctx, "artifact-type", Command{
		Argv:   []string{"sh", "-c", `if [ -d "$1" ]; then printf 'directory\n'; elif [ -e "$1" ]; then printf 'file\n'; else exit 1; fi`, "rexec-artifact-type", resolved},
		Stdout: &stdout,
		Stderr: &stderr,
	})
	if err != nil {
		return false, err
	}
	if code != 0 {
		return false, &Error{Kind: RemoteExit, Op: "artifact-type", Host: c.Host,
			Err: fmt.Errorf("remote command exited %d%s", code, detail(stderr.String()))}
	}
	switch stdout.String() {
	case "directory\n":
		return true, nil
	case "file\n":
		return false, nil
	default:
		return false, &Error{Kind: ControlFailure, Op: "artifact-type", Host: c.Host,
			Err: errors.New("remote artifact type resolver returned an invalid type")}
	}
}

// resolveUnderRootScript's containment rule — `realpath -e` of root and target,
// target strictly below root by the quoted "$root"/* pattern — is repeated per
// target by resolveManyUnderRootScript; a change to the rule must be made to
// both. Only the batch script guards against `$()` stripping a trailing newline
// from a canonical name; see its comment.
const resolveUnderRootScript = `root=$(realpath -e -- "$1") || exit 1
target=$(realpath -e -- "$2") || exit 1
case "$target" in
  "$root"/*) printf '%s\n' "$target" ;;
  *) printf 'rexec: refusing path outside %s: %s\n' "$root" "$target" >&2; exit 1 ;;
esac`

// ResolvedArtifact is one requested target's outcome in a
// [Client.ResolveManyUnderRoot] batch (plan contract pull-resolution-v1).
//
// Exactly one of Err and Canonical is set. Canonical is the absolute,
// symlink-free worker path strictly below the batch's canonical root; IsDir is
// meaningful only with it. Err carries the same classification
// [Client.ResolveUnderRoot] gave that path alone: ClientFailure for a target
// rejected locally, RemoteExit for one that does not resolve or resolves
// outside the root, ControlFailure for a canonical path that cannot be
// represented on one line.
type ResolvedArtifact struct {
	Target    string
	Canonical string
	IsDir     bool
	Err       error
}

// ResolvedArtifacts is a [Client.ResolveManyUnderRoot] result. Paths holds one
// record per requested target, in request order. Root is the canonical worker
// root, empty only when no target reached the worker.
type ResolvedArtifacts struct {
	Root  string
	Paths []ResolvedArtifact
}

// Reason tokens of resolveManyUnderRootScript's `err` records. They are the
// only reasons the parser accepts.
const (
	resolveReasonUnresolvable    = "unresolvable"
	resolveReasonOutsideRoot     = "outside-root"
	resolveReasonUnrepresentable = "unrepresentable"
)

// ResolveManyUnderRoot resolves and classifies every target in one worker
// session (spec FR-041, plan D-009). Each target gets [Client.ResolveUnderRoot]'s
// containment rule independently — root and target both exist under
// `realpath -e` and the canonical target lies strictly below the canonical root
// — and [Client.ArtifactIsDirUnderRoot]'s type answer, so a record equals the
// pair of single-path calls it replaces.
//
// A per-path failure is that record's Err and never affects a sibling. The
// returned error is reserved for failures of the batch as a whole, which fail
// every path: a root that does not resolve (RemoteExit, as each single-path
// call reported it), a transport or start failure, or a response that does not
// frame exactly one record per target sent (ControlFailure). Targets rejected
// locally are not sent; when none remain, or targets is empty, no session is
// opened and Root is empty.
func (c *Client) ResolveManyUnderRoot(ctx context.Context, root string, targets []string) (ResolvedArtifacts, error) {
	if strings.ContainsAny(root, "\r\n") {
		return ResolvedArtifacts{}, &Error{Kind: ClientFailure, Op: "resolve", Host: c.Host,
			Err: errors.New("remote resolution paths must not contain newlines")}
	}

	paths := make([]ResolvedArtifact, len(targets))
	// Targets travel as argv after the script, never as script text, so no
	// name can alter the script; the newline rejection below is the released
	// pre-session rule, and the script itself refuses a canonical path that
	// would break its one-line record.
	argv := []string{"sh", "-c", resolveManyUnderRootScript, "rexec-resolve-many", root}
	type sentTarget struct {
		index     int
		validated string
	}
	sent := make([]sentTarget, 0, len(targets))
	for i, target := range targets {
		paths[i].Target = target
		validated, err := safety.ValidateUnderRoot(root, target)
		if err == nil && strings.ContainsAny(validated, "\r\n") {
			err = errors.New("remote resolution paths must not contain newlines")
		}
		if err != nil {
			paths[i].Err = &Error{Kind: ClientFailure, Op: "resolve", Host: c.Host, Err: err}
			continue
		}
		argv = append(argv, validated)
		sent = append(sent, sentTarget{index: i, validated: validated})
	}
	if len(sent) == 0 {
		return ResolvedArtifacts{Paths: paths}, nil
	}

	var stdout, stderr strings.Builder
	code, err := c.RunControl(ctx, "resolve", Command{Argv: argv, Stdout: &stdout, Stderr: &stderr})
	if err != nil {
		return ResolvedArtifacts{}, err
	}
	if code != 0 {
		return ResolvedArtifacts{}, &Error{Kind: RemoteExit, Op: "resolve", Host: c.Host,
			Err: fmt.Errorf("remote command exited %d%s", code, detail(stderr.String()))}
	}

	canonicalRoot, records, err := parseResolveMany(stdout.String(), len(sent))
	if err != nil {
		return ResolvedArtifacts{}, &Error{Kind: ControlFailure, Op: "resolve", Host: c.Host,
			Err: fmt.Errorf("malformed batch resolution response: %w", err)}
	}
	for j, st := range sent {
		rec, i, requested := records[j], st.index, st.validated
		switch rec.reason {
		case "":
			paths[i].Canonical, paths[i].IsDir = rec.canonical, rec.isDir
		case resolveReasonUnrepresentable:
			paths[i].Err = &Error{Kind: ControlFailure, Op: "resolve", Host: c.Host,
				Err: fmt.Errorf("remote resolver returned an invalid path for %s", requested)}
		case resolveReasonOutsideRoot:
			paths[i].Err = &Error{Kind: RemoteExit, Op: "resolve", Host: c.Host,
				Err: fmt.Errorf("refusing path outside %s: %s", canonicalRoot, requested)}
		default:
			paths[i].Err = &Error{Kind: RemoteExit, Op: "resolve", Host: c.Host,
				Err: fmt.Errorf("remote path %s does not resolve to an existing path", requested)}
		}
	}
	return ResolvedArtifacts{Root: canonicalRoot, Paths: paths}, nil
}

// resolveRecord is one parsed target record: reason is empty for `ok`.
type resolveRecord struct {
	canonical string
	isDir     bool
	reason    string
}

// parseResolveMany parses resolveManyUnderRootScript's output for want targets.
//
// The parse is fail-closed because the output is untrusted worker data and its
// records carry no target identity: attribution is purely positional. A
// response with a record missing, added, or out of place would otherwise pin
// one path's canonical source — the source a later rsync pulls from — on
// another path, so any deviation in count, order, token, or path shape rejects
// the whole response instead of salvaging the records that look right. Every
// `ok` path is also re-checked to lie strictly below the header root, so a
// response cannot widen the containment the script enforced.
//
// Two records with valid shapes swapped between paths are not detectable here:
// the D-009 framing carries no index or echo to check them against.
func parseResolveMany(stdout string, want int) (string, []resolveRecord, error) {
	body, terminated := strings.CutSuffix(stdout, "\n")
	if !terminated {
		return "", nil, errors.New("response is not newline-terminated")
	}
	if strings.ContainsRune(body, '\r') {
		return "", nil, errors.New("response contains a carriage return")
	}
	lines := strings.Split(body, "\n")
	if len(lines) != want+1 {
		return "", nil, fmt.Errorf("got %d lines, want a header and %d records", len(lines), want)
	}

	root, ok := strings.CutPrefix(lines[0], "root\t")
	if !ok || !path.IsAbs(root) || path.Clean(root) != root {
		return "", nil, errors.New("first line is not a canonical root header")
	}
	records := make([]resolveRecord, want)
	for i, line := range lines[1:] {
		status, rest, _ := strings.Cut(line, "\t")
		switch status {
		case "ok":
			kind, canonical, found := strings.Cut(rest, "\t")
			if !found || (kind != "d" && kind != "f") {
				return "", nil, fmt.Errorf("record %d has no valid type", i+1)
			}
			if !strings.HasPrefix(canonical, root+"/") || len(canonical) == len(root)+1 || path.Clean(canonical) != canonical {
				return "", nil, fmt.Errorf("record %d path is not canonical below the root", i+1)
			}
			records[i] = resolveRecord{canonical: canonical, isDir: kind == "d"}
		case "err":
			switch rest {
			case resolveReasonUnresolvable, resolveReasonOutsideRoot, resolveReasonUnrepresentable:
				records[i] = resolveRecord{reason: rest}
			default:
				return "", nil, fmt.Errorf("record %d has an unknown reason", i+1)
			}
		default:
			return "", nil, fmt.Errorf("record %d has an unknown status token", i+1)
		}
	}
	return root, records, nil
}

// resolveManyUnderRootScript is ResolveManyUnderRoot's worker side: $1 is the
// root and every later argument a validated absolute target. Its output is the
// D-009 framing parseResolveMany reads — a `root<TAB>canonical` header, then
// per target, in order, `ok<TAB>d|f<TAB>canonical` or `err<TAB>reason` — so the
// reason tokens and record shapes here and in the parser change together.
//
// rexec_canon appends a sentinel inside the command substitution because `$()`
// strips every trailing newline: a canonical name ending in one would
// otherwise come back as a different, shorter path, which could exist and
// escape. Only the one newline realpath itself prints is then removed, and any
// CR or LF left marks the path unrepresentable on a line. A root in that state
// cannot head the response, so it fails the batch on stderr instead.
//
// The type test mirrors ArtifactIsDirUnderRoot's probe: `[ -d ]` is a
// directory and anything else that exists — a regular file, FIFO, socket, or
// device — is `f`. A target that vanishes between realpath and the test is
// unresolvable, as the released probe's non-zero exit reported it.
const resolveManyUnderRootScript = `nl='
'
cr=$(printf '\r')
rexec_canon() {
  canonical=$(realpath -e -- "$1" 2>/dev/null && printf x) || return 1
  canonical=${canonical%x}
  canonical=${canonical%"$nl"}
}
rexec_canon "$1" || { printf 'rexec: cannot resolve root %s\n' "$1" >&2; exit 1; }
root=$canonical
case "$root" in
  *"$nl"*|*"$cr"*) printf 'rexec: canonical root is not representable\n' >&2; exit 1 ;;
esac
shift
printf 'root\t%s\n' "$root"
for path do
  if ! rexec_canon "$path"; then printf 'err\tunresolvable\n'; continue; fi
  case "$canonical" in
    *"$nl"*|*"$cr"*) printf 'err\tunrepresentable\n'; continue ;;
  esac
  case "$canonical" in
    "$root"/*) ;;
    *) printf 'err\toutside-root\n'; continue ;;
  esac
  if [ -d "$canonical" ]; then printf 'ok\td\t%s\n' "$canonical"
  elif [ -e "$canonical" ]; then printf 'ok\tf\t%s\n' "$canonical"
  else printf 'err\tunresolvable\n'
  fi
done`

// Termination bounds for TerminateGroup. The grace is what the remote script
// spends between TERM and KILL; the timeout additionally covers connecting to a
// host that has just dropped a connection, which is the only situation this call
// is ever made in.
const (
	terminateGroupGrace   = 5
	terminateGroupTimeout = 20 * time.Second
)

// TerminateGroup signals the remote process group pgid, escalating from TERM to
// KILL, over a connection of its own — or, for a Client bound to a
// multiplexing master, over that master while it is live and otherwise over
// one standalone connection that never attaches to any master (plan D-007).
//
// It exists because a command started over ssh without a PTY is not signalled
// when the channel closes: sshd notifies only the session shell, and a command
// that never reads stdin or writes stdout — `sleep 300`, a compiler — never
// notices the closed pipes either. Observed live on the worker (2026-08-10): a
// cancelled `rexec -- sleep 300` left the remote sleep orphaned to PPID 1. The
// client therefore has to reconnect and kill the group explicitly.
//
// The context is deliberately detached from the caller's: every call site is a
// cancellation or transport-loss path, so inheriting the cancelled context would
// make the kill a guaranteed no-op. The internal timeout is what bounds it.
//
// The result is diagnostic only. Callers on the cancellation path must not let a
// failure here change the invocation's classification: the command's completion
// was already unknown before the kill was attempted, and it still is after.
func (c *Client) TerminateGroup(ctx context.Context, pgid int) error {
	// A negative pid is how the kernel addresses a process group, so pgid 1 would
	// become `kill -TERM -1`: every process the remote user owns. 0 addresses the
	// killer's own group. Neither can ever be a legitimate command group, so both
	// are refused before a command string exists at all.
	if pgid <= 1 {
		return &Error{
			Kind: ClientFailure,
			Op:   "terminate",
			Host: c.Host,
			Err:  fmt.Errorf("%w: remote process group %d is not addressable", ErrInvalidCommand, pgid),
		}
	}

	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), terminateGroupTimeout)
	defer cancel()

	slog.Info("terminating remote process group", "host", c.Host, "pgid", pgid)
	cmd := shell.QuoteCommand([]string{
		"sh", "-c", terminateGroupScript, "rexec-terminate",
		strconv.Itoa(pgid), strconv.Itoa(terminateGroupGrace),
	})
	if c.Mux == nil {
		return c.runControlArgv(ctx, "terminate", c.SSHArgs(cmd), cmd)
	}

	// Bound (D-007, FR-040). Termination bypasses the replacement hook: it
	// follows transport loss or cancellation, which in run comes after the
	// span is sealed, and FR-040 grants it a standalone connection rather than
	// a new master even before the seal.
	if c.Mux.masterLive() {
		err := c.runControlArgv(ctx, "terminate", c.SSHArgs(cmd), cmd)
		// A master that died under this attempt made the guard fail it with
		// 255; the master's exit is what decides, not the error, because only
		// a gone master entitles termination to its own connection.
		if err == nil || c.Mux.masterLive() {
			return err
		}
	}
	c.Mux.note("ssh multiplexing master is gone; terminating remote process group %d over a standalone connection", pgid)
	return c.runControlArgv(ctx, "terminate", c.standaloneArgs(cmd), cmd)
}

// terminateGroupScript runs on the remote host. It polls for the group's death
// rather than sleeping out the whole grace, so an ordinary termination returns
// in about a second; the final KILL is unconditional because a group that is
// already gone makes it a harmless no-op.
//
// Every kill is silenced and the script always succeeds: a group that exited on
// its own between the client's decision and this connection is the expected
// case, not a failure worth reporting.
const terminateGroupScript = `pg="$1"; grace="$2"
kill -TERM -"$pg" 2>/dev/null
waited=0
while [ "$waited" -lt "$grace" ] && kill -0 -"$pg" 2>/dev/null; do
  sleep 1
  waited=$(( waited + 1 ))
done
kill -KILL -"$pg" 2>/dev/null
exit 0`

// Run executes r on the remote host, streaming its output, and returns the
// remote command's exit status.
//
// Classification (spec §18.6, §27.12): a local failure to start ssh is a
// ClientFailure; ssh exit 255 or a cancelled connection is TransportAfterStart,
// where the remote command may have started and completion is unknown, so the
// caller must not retry locally; any other status is the remote command's own
// exit and is returned with a nil error, whether zero or not.
func (c *Client) Run(ctx context.Context, r Command) (int, error) {
	remoteCmd, err := BuildCommand(r)
	if err != nil {
		return ExitClientFailure, &Error{Kind: ClientFailure, Op: "run", Host: c.Host, Err: err}
	}

	argv := c.sessionArgv(ctx, remoteCmd)
	// Diagnostics record what was run, never with what secrets: spec §19.5
	// forbids environment *values* in any rexec log or history record, and
	// cmd/rexec installs a debug-level file handler on every run, so anything
	// logged here is persisted to .rexec/. The assembled command string carries
	// the `NAME='value'` assignment prefix and therefore must not be logged in
	// any form; names alone are permitted and are what a reader actually needs.
	slog.Debug("remote command",
		"host", c.Host,
		"dir", r.Dir,
		"argv", r.Argv,
		"env_names", sortedNames(r.Env))

	code, err := c.runner().Run(ctx, exec.Cmd{
		Argv:   argv,
		Stdin:  r.Stdin,
		Stdout: r.Stdout,
		Stderr: r.Stderr,
	})
	// Keep this boundary-level redaction even though internal/exec now omits
	// arguments from its own errors. A custom Runner may still return an error
	// containing the assembled environment-bearing command string.
	err = redactEnvValues(err, r, remoteCmd)
	return c.classifyUserProcess("run", code, err)
}

// classifyUserProcess maps one local ssh process outcome onto the released
// user-command classification of spec §18.6 and §27.12.
//
// It is shared by Run and by the long-lived session (session.go) so that a
// cancellation, a local signal death and an ssh exit 255 mean exactly the same
// thing on both paths. Splitting them would give FR-031's span holder a second,
// untested classification path for precisely the failures that decide whether a
// remote command's completion is unknown. Control commands deliberately do NOT
// use this: see runControlCommand.
func (c *Client) classifyUserProcess(op string, code int, err error) (int, error) {
	switch {
	case exec.IsStartFailure(err):
		return ExitClientFailure, &Error{Kind: ClientFailure, Op: op, Host: c.Host, Err: err}
	case exec.IsSignaled(err):
		// The local ssh process was killed. Its 128+N status describes the local
		// client's death, not the remote program's: a remote signal death would
		// have arrived as an ordinary ssh exit code, already mapped by the remote
		// shell. Returning that status would be indistinguishable from a remote
		// result while the remote process is very likely still running
		// (spec §18.6, AC-13).
		return ExitTransportAfterStart, &Error{Kind: TransportAfterStart, Op: op, Host: c.Host, Err: err}
	case err != nil:
		// Cancellation and undeterminable wait status both leave the remote
		// side unknown: ssh was already connected, so the remote command may be
		// running or finished.
		return ExitTransportAfterStart, &Error{Kind: TransportAfterStart, Op: op, Host: c.Host, Err: err}
	case code == sshTransportExit:
		return ExitTransportAfterStart, &Error{
			Kind: TransportAfterStart,
			Op:   op,
			Host: c.Host,
			Err:  fmt.Errorf("ssh exited %d", sshTransportExit),
		}
	}
	return code, nil
}

// RunControl executes a probe or management command that runs before the
// caller's requested command. Ordinary remote exit statuses are returned for
// the caller to interpret; failures of the local ssh process, including exit
// 255, signals and cancellation, are classified as control failures because no
// user command has started and its completion cannot be in doubt.
//
// op is used only for diagnostics and should name the control operation (for
// example, "probe" or "detect-os").
func (c *Client) RunControl(ctx context.Context, op string, r Command) (int, error) {
	remoteCmd, err := BuildCommand(r)
	if err != nil {
		return ExitClientFailure, &Error{Kind: ClientFailure, Op: op, Host: c.Host, Err: err}
	}

	slog.Debug("remote control command",
		"op", op,
		"host", c.Host,
		"dir", r.Dir,
		"argv", r.Argv,
		"env_names", sortedNames(r.Env))
	return c.runControlCommand(ctx, op, c.sessionArgv(ctx, remoteCmd), remoteCmd, r)
}

// probe runs a small remote command and captures its stdout. Transport and
// local-process failures use the control-command classification because the
// probe runs before the user's requested command.
func (c *Client) probe(ctx context.Context, remoteCmd string) (string, int, error) {
	var stdout, stderr strings.Builder
	code, err := c.runControlCommand(ctx, "probe", c.sessionArgv(ctx, remoteCmd), remoteCmd, Command{
		Stdout: &stdout,
		Stderr: &stderr,
	})
	return stdout.String(), code, err
}

// runControl executes a management command (mkdir, rm) whose output is
// diagnostic rather than user-facing, and classifies its result.
//
// Transport loss here is deliberately *not* TransportAfterStart. Control
// operations run before (or instead of) any user command, so nothing the user
// asked for can have started: spec §27.12 cases 1-2 apply, not §18.6. Reporting
// them as transport-after-start would tell the developer that the requested
// user command's completion is unknown even though that command was never
// attempted.
func (c *Client) runControl(ctx context.Context, op, remoteCmd string) error {
	return c.runControlArgv(ctx, op, c.sessionArgv(ctx, remoteCmd), remoteCmd)
}

// runControlArgv is runControl over a caller-built argv, for TerminateGroup,
// whose argv must not pass through the replacement hook.
func (c *Client) runControlArgv(ctx context.Context, op string, argv []string, remoteCmd string) error {
	var stderr strings.Builder
	code, err := c.runControlCommand(ctx, op, argv, remoteCmd, Command{
		Stderr: &stderr,
	})
	if err != nil {
		return err
	}
	if code != 0 {
		return &Error{
			Kind: RemoteExit,
			Op:   op,
			Host: c.Host,
			Err:  fmt.Errorf("remote command exited %d%s", code, detail(stderr.String())),
		}
	}
	return nil
}

// runControlCommand runs argv, built from remoteCmd by the caller, and
// classifies it by the control-command rules. remoteCmd is needed only to
// redact it from errors.
func (c *Client) runControlCommand(ctx context.Context, op string, argv []string, remoteCmd string, r Command) (int, error) {
	code, err := c.runner().Run(ctx, exec.Cmd{
		Argv:   argv,
		Stdin:  r.Stdin,
		Stdout: r.Stdout,
		Stderr: r.Stderr,
	})
	err = redactEnvValues(err, r, remoteCmd)
	switch {
	case exec.IsStartFailure(err):
		return ExitClientFailure, &Error{Kind: ClientFailure, Op: op, Host: c.Host, Err: err}
	case err != nil:
		return ExitClientFailure, &Error{Kind: ControlFailure, Op: op, Host: c.Host, Err: err}
	case code == sshTransportExit:
		return ExitClientFailure, &Error{
			Kind: ControlFailure,
			Op:   op,
			Host: c.Host,
			Err:  fmt.Errorf("ssh exited %d", sshTransportExit),
		}
	}
	return code, nil
}

// detail formats captured stderr for inclusion in an error message, collapsing
// it to a single trimmed clause and dropping it entirely when empty.
func detail(stderr string) string {
	s := strings.TrimSpace(stderr)
	if s == "" {
		return ""
	}
	return ": " + strings.Join(strings.Fields(s), " ")
}
