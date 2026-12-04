package sync

import (
	"strings"
	"unicode"
)

// modeFlags recurses and preserves symlinks, permissions, times, and
// device/special files. Deliberately not -a: -a additionally implies -og
// (owner/group), which is meaningless across two accounts and only produces
// chown errors. It applies in both transfer directions.
const modeFlags = "-rlptD"

// baseTransferFlags are the push-direction flags fixed by spec §9.6.
//
//   - --delete: files removed locally are removed from the mirror, which is what
//     makes the remote tree a mirror rather than an accumulating union (AC-02).
//   - --delete-delay: deletions are computed during the transfer but applied at
//     the end, so a file that is moved rather than deleted is not removed before
//     its replacement arrives.
//
// Compression is intentionally absent: on a LAN it trades CPU for negligible
// transfer savings (spec §9.6).
var baseTransferFlags = []string{modeFlags, "--delete", "--delete-delay"}

// secludedArgs keeps remote paths off the remote shell's command line.
//
// Without it, rsync pastes the remote path into a shell command that ssh runs,
// so a worktree path containing a space, quote, or glob character is re-split or
// expanded remotely. The alternative — pre-quoting the path for a shell we do
// not control — was rejected: it hard-codes an assumption about the remote login
// shell's quoting rules and silently double-escapes on any rsync new enough to
// seclude arguments by default (3.2.4+). Passing -s makes the behaviour explicit
// and identical on every rsync from 3.0.0 onward, which is well below the
// versions shipped by the supported platforms. Local (host-less) transfers never
// involve a shell, so the flag is inert there.
const secludedArgs = "-s"

// remoteShellArg renders the remote-shell command rsync must use, or "" when
// the transfer is local and needs none.
//
// SPEC-IUFN IR-004 requires the effective validated SSH options to reach the
// rsync remote shell as well as direct SSH: without them an rsync transfer
// would authenticate interactively, keep no keepalive, and hang indefinitely on
// a wedged worker while the direct SSH path bounded itself correctly.
//
// rsync word-splits this value on whitespace, so a token containing a space
// would silently become two arguments. Rather than invent a quoting convention
// for a splitter we do not control, a token like that is dropped from the
// rendered shell entirely — every token rexec generates comes from a fixed
// option name plus a bounded integer, so the guard is a fail-closed assertion,
// not a routine path.
func remoteShellArg(remoteShell []string) string {
	if len(remoteShell) == 0 {
		return ""
	}
	safe := make([]string, 0, len(remoteShell))
	for _, token := range remoteShell {
		if token == "" || strings.ContainsFunc(token, unicode.IsSpace) {
			continue
		}
		safe = append(safe, token)
	}
	if len(safe) == 0 {
		return ""
	}
	return strings.Join(safe, " ")
}

// BuildArgs returns the complete argv for one push pass, from the executable
// name through the source and destination operands.
//
// Exclusion policy is emitted as one repeated --filter= argument per rule
// rather than an --exclude-from file: rsync applies filter rules in order, and
// keeping them in argv means the effective policy is visible in any process
// listing or verbose diagnostic instead of hidden in a temporary file whose
// lifetime would have to be managed across the convergence loop. [FilterRule]
// owns why a rule is perishable or hiding rather than a plain exclude.
//
// remoteShell carries the effective SSH options (see [remoteShellArg]); an
// empty slice selects rsync's own default, which is what a local transfer
// needs. itemize adds --itemize-changes, whose report is the convergence
// signal.
func BuildArgs(rsyncPath, source, dest string, remoteShell []string, rules []FilterRule, itemize bool) []string {
	argv := make([]string, 0, len(rules)+len(baseTransferFlags)+7)
	argv = append(argv, rsyncPath)
	argv = append(argv, baseTransferFlags...)
	argv = append(argv, secludedArgs)
	if rsh := remoteShellArg(remoteShell); rsh != "" {
		argv = append(argv, "--rsh="+rsh)
	}
	if itemize {
		argv = append(argv, "--itemize-changes")
	}
	for _, rule := range rules {
		argv = append(argv, rule.Arg())
	}
	// "--" terminates option parsing so a repository path beginning with a
	// hyphen cannot be read as a flag.
	argv = append(argv, "--", source, dest)
	return argv
}

// BuildPullArgs returns the argv that copies one remote artifact back.
//
// The direction is reversed and --delete is deliberately absent: the local tree
// is authoritative (D1), so a pull must never remove local files that the remote
// side happens not to have.
//
// Normally source is the remote artifact path without a trailing slash and dest
// is the local parent directory with one. That pairing behaves
// identically for files and directories and stays idempotent whether or not the
// destination already exists: rsync places the named entry inside dest, so
// `reports/cov.xml` lands at `<root>/reports/cov.xml` and `dist` lands at
// `<root>/dist` on both the first and every later pull. Trailing-slashing the
// source instead would be an error for a file, and omitting the trailing slash
// on dest would nest `dist/dist` once `dist` exists.
//
// When canonical resolution changes the source basename, Pull instead uses an
// exact destination: a file source has no trailing slash; a directory source
// and its destination both have one so contents merge under the requested name.
func BuildPullArgs(rsyncPath, source, dest string, remoteShell []string) []string {
	// The mode flags carry over; --delete/--delete-delay are dropped.
	argv := []string{rsyncPath, modeFlags, secludedArgs}
	if rsh := remoteShellArg(remoteShell); rsh != "" {
		argv = append(argv, "--rsh="+rsh)
	}
	return append(argv, "--", source, dest)
}

// BuildSharedPullArgs returns the argv of FR-041's shared retrieval transfer:
// every direct pull path in one rsync, named relative to the canonical root by
// a NUL-separated list rsync reads from standard input (plan D-010,
// contract pull-batch-argv-v1).
//
// source is the remote canonical root and dest the local destination root,
// both trailing-slashed. --files-from implies --relative, so each listed path
// lands at the same path under dest — exactly where the per-path parent
// pairing of [BuildPullArgs] puts it, provided the listed relative path is
// both the requested and the canonical one; Pull guarantees that by routing
// every other path to the per-path form. --no-implied-dirs stops --relative
// from also sending each listed path's ancestors, which would otherwise stamp
// the remote ancestors' modes and times onto pre-existing local directories
// the per-path transfer never touched. --from0 makes the list immune to any
// byte a path may contain other than NUL, which validation already rejects.
// As with every pull, --delete is absent: the local tree is authoritative.
func BuildSharedPullArgs(rsyncPath, source, dest string, remoteShell []string) []string {
	argv := []string{rsyncPath, modeFlags, secludedArgs}
	if rsh := remoteShellArg(remoteShell); rsh != "" {
		argv = append(argv, "--rsh="+rsh)
	}
	return append(argv, "--no-implied-dirs", "--from0", "--files-from=-", "--", source, dest)
}
