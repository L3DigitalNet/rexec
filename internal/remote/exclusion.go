// This file owns FR-031's worker-side exclusion protocol: the exclusion
// object's name and token grammar, the acquisition rules every party reuses,
// and the bootstrap-and-hold holder that carries a client operation's
// protected span.
//
// Why an object of its own, and not the last-used stamp: a lock whose inode
// ordinary use replaces excludes nobody, because two parties then hold two
// inodes at one path and each believes it excludes the other (plan D-015). And
// why the object carries a token at all rather than being empty: device and
// inode alone cannot tell this object from a replacement created at the same
// path after the workspace was removed and re-bootstrapped, since a freed inode
// number is reusable by the very file that later bootstrap creates (EC-033).
// The token is the non-replayable continuity witness that turns "a lock exists
// at this path" into "this is the object the span began on".
//
// Requirements beyond a POSIX shell, all guaranteed by the Debian worker
// baseline the compatibility probe validates and none of them new — FR-030's
// removal already requires every one: util-linux `flock(1)` for both locks,
// coreutils `timeout` for the open-and-verify deadline, `stat` for the
// descriptor's device and inode, `readlink` for the /proc/self/fd comparison,
// and `od` for the token's bytes. /proc/self/fd itself is a worker fact: the
// worker is a Linux container under SPEC-8T82.
//
// One requirement is new in form only: rexec_exclusion_open runs `sh` as a
// command twice — to bound its probe, and to learn its own pid for the watchdog
// — so `sh` must be resolvable on PATH and not merely be the interpreter
// hosting this text. It is the same executable the client already invokes to
// run the snippet at all.

package remote

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/L3DigitalNet/remote-execution/internal/safety"
)

// ExclusionObjectName is the basename of a workspace's exclusion object, the
// regular file whose worker-visible flock state decides whether the workspace
// may be removed (FR-031).
//
// It is declared here beside [WorkspaceStampName] and is deliberately not that
// name: the stamp's inode is replaced by ordinary use, so it cannot carry a
// span. Every worker script receives the object as a *path operand* rather than
// re-deriving this basename in shell, which is the same convention
// runGroupLeaderScript already follows for the stamp, precisely so the worker
// and this package cannot disagree about a literal (plan D-006).
//
// Cross-file contract: cmd/rexec's run wrapper, `reclaim`, and `clean` all
// address the same file. `clean --cache` must withhold it from removal exactly
// as it withholds the mirror, and no removing party may ever create it.
const ExclusionObjectName = ".rexec-exclusion"

// ExclusionTokenLength is the fixed textual length of a generation token: 16
// bytes of /dev/urandom rendered as lowercase hex. 16 bytes is exactly the 128
// bits FR-031 requires, and hex is the fixed-length rendering the worker
// baseline can produce with no new tool (plan D-005).
const ExclusionTokenLength = 32

// ExclusionOpenVerifyDeadline bounds exactly two operations — the read-only
// open of the object and the descriptor verification that follows it — and
// nothing else (FR-031 **Bounded open and verification**).
//
// It exists solely so that a requested command swapping a regular file for a
// writer-less FIFO between the lstat and the open cannot hang an acquirer
// indefinitely; an open and a /proc/self/fd comparison complete in
// microseconds, so any generous constant is safe and nothing depends on this
// magnitude. The flock is taken OUTSIDE it: a shared acquirer waiting on a
// legitimate publication hold is not hung and must not be cut short, so a long
// wait is never an expiry and an expiry is never a wait.
const ExclusionOpenVerifyDeadline = 10 * time.Second

// Worker-side exit statuses of the holder and of any script that reuses the
// acquisition rules below. They exist so that the four containment rejection
// outcomes, an unusable token, a failed bootstrap, and a failed revalidation
// are distinguishable in the client's diagnostics; the client's own exit code
// is decided by the phase, not by these (plan D-003).
const (
	// ExclusionExitUnusable is every outcome that makes the object unusable for
	// shared use: any of the four exhaustive containment rejections, or a token
	// that is absent, truncated, or malformed. A shared acquirer fails closed
	// here under ERR-012 and repairs nothing.
	ExclusionExitUnusable = 71

	// ExclusionExitBootstrap is a failure of the arbitrated bootstrap itself —
	// the root descriptor, the mirror directory, the stamp, the exclusive
	// create, or the token write.
	ExclusionExitBootstrap = 72

	// ExclusionExitRevalidate is a post-lock revalidation that still failed
	// after its bounded retries, so the descriptor cannot be proven to be the
	// object at the workspace-root path.
	ExclusionExitRevalidate = 73
)

// ExclusionReadySentinel prefixes the single line the holder writes to its
// stdout once it holds the object shared and has revalidated it.
//
// Cross-file contract with [Client.StartExclusionHolder], which parses exactly
// this line, and with cmd/rexec's span holder, which never forwards it: the
// line carries the generation token, so it is protocol traffic and never
// output. Changing the prefix or the field order requires changing both ends in
// the same commit.
const ExclusionReadySentinel = "rexec-exclusion-hold "

// IdentityTriple names *which* exclusion object a party is holding: the device
// and inode read by fstat on the descriptor it has locked, together with the
// generation token read from that same descriptor under that same lock
// (FR-031 **Acquisition**).
//
// It is what one shared holder proves to another, and the path is not: a
// path-only check accepts a replacement object created at the identical
// workspace-identity path after a removal, and device and inode alone accept it
// too, an inode number being reusable once its last link is gone (EC-033).
//
// The triple is propagated client-to-wrapper on the wrapper's stdin and never
// as an argv element, and is never logged, displayed, or persisted (REQ-028,
// plan D-002). This type deliberately has no String method, so a triple cannot
// reach a log record through an incidental %v.
type IdentityTriple struct {
	Device uint64
	Inode  uint64
	Token  string
}

// Equal reports whether both parties hold the same object. Equality is all
// three components: a triple agreeing on device and inode but not on the token
// is the replacement case EC-033 requires to fail closed.
func (t IdentityTriple) Equal(other IdentityTriple) bool {
	return t.Device == other.Device && t.Inode == other.Inode && t.Token == other.Token
}

// ValidGenerationToken reports whether s is a complete, well-formed generation
// token: exactly [ExclusionTokenLength] lowercase hexadecimal characters.
//
// The grammar is strict and fixed-length on purpose — it is what makes
// "truncated or malformed" decidable rather than heuristic (plan D-005). Cross-
// file contract with rexec_exclusion_token_ok in [ExclusionShellFunctions],
// which enforces the same grammar on the worker under the held lock; the two
// definitions must move together.
//
// Who must call this is deliberately asymmetric, and the asymmetry is a rule
// rather than an oversight (plan D-009). A party holding the object SHARED —
// the span holder here and the command wrapper — requires a well-formed token
// and fails closed under ERR-012 without repairing, completing, or replacing
// anything: the token authenticates continuity to the other shared user, and
// shared users do not exclude each other. A party holding it EXCLUSIVELY to
// remove the whole workspace requires none, records one only where it is well
// formed, and removes the workspace whatever the bytes contain: it has no
// successor to convince, and requiring a token there would make a workspace
// whose token a requested command corrupted permanently unremovable — exactly
// the storage exhaustion `reclaim` exists to relieve. A destroyed token
// therefore makes a workspace unusable, never unremovable.
func ValidGenerationToken(s string) bool {
	if len(s) != ExclusionTokenLength {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// ExclusionObjectPath returns the exclusion object's path for a workspace root.
// The object sits beside the mirror and never inside it, because rsync owns the
// mirror's contents and would delete a file the local tree does not have.
func ExclusionObjectPath(workspace string) string {
	return path.Join(workspace, ExclusionObjectName)
}

// ExclusionShellFunctions is the acquisition rule set every party reuses
// verbatim: the span holder below, the command wrapper, and both exclusive
// removers. It is exported as shell text rather than as a Go abstraction
// because the parties are client-built POSIX shell snippets run over ssh
// against the unchanged worker baseline, and the only way two of them cannot
// drift apart is to embed the same text.
//
// Cross-file contract on file descriptors, which are fixed numbers because
// POSIX sh has no portable variable-numbered redirection: this protocol takes
// fd 7 for the exclusion object and fd 6 for the workspaces-root arbitration
// lock. Neither collides with cmd/rexec's released scripts, where the run
// wrapper holds the last-used stamp on fd 9 (runGroupLeaderScript) and
// `reclaim` probes that stamp on fd 8. A script embedding these functions
// inherits 6 and 7 and must leave them alone.
//
// Contract for an embedding script:
//
//	rexec_exclusion_open OBJECT CANONICAL DEADLINE REJECT_STATUS
//	    Classifies and opens the object, leaving fd 7 open read-only on a
//	    verified descriptor with NO lock taken. Returns 0 on success and 1 for a
//	    containment rejection the caller must classify, an expired probe
//	    included, and equally an acquiring open that failed outright. An expiry
//	    of the deadline during the VERIFICATION instead *exits* the calling
//	    process with REJECT_STATUS: that expiry arrives as a signal while the
//	    process is mid-verification, where there is no branch to take it, so
//	    exiting is the only unwind. An expiry during the acquiring open itself
//	    may take either route -- the trap, or the open's own guard returning 1
//	    -- and the routes converge because every caller here turns that 1 into
//	    the same REJECT_STATUS. A caller that must survive a rejection (a
//	    removal iterating over candidates) therefore calls this in a subshell,
//	    and gets that status as the subshell's own: the watchdog signals the
//	    process that armed the trap, never the shell that invoked it.
//	rexec_exclusion_token_ok TOKEN
//	    The token grammar, enforced on the worker under the held lock.
//	rexec_exclusion_read_token
//	    Reads the WHOLE descriptor on fd 7 under the caller's held lock and
//	    publishes a well-formed token in the shell variable rexec_object_token.
//	    Returns nonzero, with that variable emptied, for anything else — a
//	    malformed first field, and equally a valid token followed by any byte at
//	    all. Every shared acquirer takes the token from here rather than reading
//	    fd 7 itself: the object's contents are exactly one token and EOF, and a
//	    reader that stops at the first line accepts an object a requested command
//	    appended to (FR-031 **Publication**). The variable name is deliberately
//	    not rexec_token, which cmd/rexec's wrapper already uses for the token the
//	    CLIENT propagated — clobbering that would make the wrapper's
//	    same-object comparison compare a value with itself.
//	rexec_exclusion_identity
//	    Prints "DEVICE INODE" from fstat on the locked descriptor.
//	rexec_exclusion_revalidate OBJECT
//	    Under the held lock: the workspace-root path still resolves to the
//	    descriptor's device and inode, retried a bounded number of times.
//	rexec_exclusion_canonical WORKSPACE OBJECT
//	    Prints the canonical object path the descriptor must resolve to.
//
// The ordering inside rexec_exclusion_open is normative and is the whole point
// of the sequence (FR-031 **Containment**, plan D-011): lstat first, so a
// symlink, directory, FIFO, socket or device is classified without any open at
// all; then the read-only open and the descriptor verification alone under the
// deadline; then — outside it, in the caller — the flock under the policy the
// lock kind fixes. All four rejection outcomes classify identically and take no
// lock, so no path is left undefined — and so does an open that fails for any
// other reason, whatever its errno, which is what the bounded probe in front of
// the open is for: a permission the lstat cannot see must reach the caller as
// that same rejection rather than as a dead shell, and a FIFO swapped in behind
// the lstat must reach it as that rejection rather than as a hang.
//
// What this guarantees is narrower than a no-follow open, and is stated as
// narrowed: the external target of a symlink planted at the object's name is
// never locked, never written, and never modified. It is NOT claimed to be
// never opened. The design cannot claim that: shell redirection follows a final
// symlink, flock(1) has no no-follow mode, and an lstat taken before the open is
// racy against a swap, so an entry lstat called a regular file and swapped
// afterwards is still opened read-only, checked, and dropped. That open confers
// nothing — it is a read by the same worker account the requested command
// already runs as — and it cannot hang, which is what the deadline is for.
const ExclusionShellFunctions = `rexec_exclusion_canonical() {
  rexec_dir=$(readlink -f -- "$1" 2>/dev/null || :)
  [ -n "$rexec_dir" ] || return 1
  # The basename comes from the operand the client passed, never from a literal
  # this script could disagree with internal/remote about (D-006). The workspace
  # DIRECTORY is what is resolved: resolving the object path itself would follow
  # exactly the final symlink the check exists to catch.
  printf '%s/%s' "$rexec_dir" "${2##*/}"
}

rexec_exclusion_token_ok() {
  case "$1" in
    *[!0-9a-f]*) return 1 ;;
  esac
  [ "${#1}" -eq 32 ]
}

rexec_exclusion_read_token() {
  rexec_object_token=''
  rexec_object_trailing=''
  # IFS is emptied for both reads rather than left at its default: with the
  # default, a first line of "TOKEN junk" would be split and only TOKEN kept,
  # and a trailing line of blanks would be stripped to the empty string and read
  # as absent. The framing rule is exactly one token and EOF, so no byte of the
  # object may be discarded before it is judged.
  IFS= read -r rexec_object_token <&7 2>/dev/null || :
  # Two distinct ways for bytes to follow the token, and both are trailing data:
  # a read that SUCCEEDS found a further newline-terminated line, and one that
  # fails having still assigned found a final line with no newline. Testing only
  # the status would accept the second, which is the cheaper of the two for a
  # requested command to append.
  if IFS= read -r rexec_object_trailing <&7 2>/dev/null || [ -n "$rexec_object_trailing" ]; then
    rexec_object_token=''
    return 1
  fi
  if ! rexec_exclusion_token_ok "$rexec_object_token"; then
    rexec_object_token=''
    return 1
  fi
  return 0
}

rexec_exclusion_identity() {
  stat -L -c '%d %i' /proc/self/fd/7 2>/dev/null
}

rexec_exclusion_open() {
  rexec_object=$1
  rexec_canonical=$2
  rexec_deadline=$3
  rexec_reject=$4
  # Containment step 1, lstat first: an entry that is not a regular file is
  # classified here and is never opened at all. Opening first and judging
  # afterwards is not available to this design -- a FIFO with no writer blocks
  # the open indefinitely, and a dangling symlink fails it before any descriptor
  # exists, so a rule that inspects a descriptor first leaves an acquirer hung
  # or unclassified.
  if [ -L "$rexec_object" ] || [ ! -f "$rexec_object" ]; then
    return 1
  fi
  # Containment step 2: the open and the verification, and nothing else, run
  # under the open-and-verify deadline. It is enforced two ways, because the two
  # opens differ in what may bound them. coreutils timeout cannot wrap the
  # acquiring open, since a descriptor opened inside a timeout child dies with
  # that child and the lock below must be taken on the descriptor that was
  # verified; that open and the verification are therefore bounded by the
  # watchdog armed here, which signals the process running these rules if either
  # step has not completed in time and is killed the moment they have. The probe below keeps
  # no descriptor, so it takes the direct bound instead -- and must, since a
  # signal cannot interrupt it (see there). Either way the flock that follows in
  # the caller lies outside the deadline.
  #
  # The watchdog must signal THIS process, and $$ does not name it: POSIX fixes
  # $$ to the pid of the invoking shell and keeps it unchanged inside a
  # subshell, while the ALRM trap armed below belongs to whichever process runs
  # this function. Every removal calls these rules in a subshell -- that is how
  # a rejection abandons one candidate instead of the whole argument list -- so
  # with $$ an expiry reaches the outer loop, which has no ALRM trap and dies of
  # the default action (status 142) with every remaining candidate unprocessed,
  # while the reject status the contract promises reaches nobody. Command
  # substitution runs in a subshell of this process, so the sh it execs reports
  # this process as its PPID; at the top level that is $$ again. Verified on
  # dash and bash.
  rexec_self=$(exec sh -c 'echo $PPID')
  trap 'exit '"$rexec_reject" ALRM
  ( timeout "$rexec_deadline" sleep 86400 >/dev/null 2>&1
    kill -ALRM "$rexec_self" 2>/dev/null ) >/dev/null 2>&1 &
  rexec_guard=$!
  # Probe before exec: a redirection failure on the special builtin exec exits a
  # non-interactive shell outright and no || can catch it, so the caller would
  # get a bare status instead of a containment rejection. The probe is itself an
  # open, which is why it is inside the deadline with the open it guards.
  #
  # The probe therefore runs in a separate PROCESS under its own timeout, and
  # both halves of that are load-bearing:
  #
  #   - Separate process, because POSIX makes a redirection error on a SPECIAL
  #     builtin fatal to the shell it runs in, and both in-shell probe forms --
  #     a bare colon, or exec here -- are exactly that. An open failure the
  #     lstat above cannot classify (EACCES on a mode-000 object is the
  #     deterministic one) would then kill the acquiring shell with a bare
  #     status 1: neither the holder's unusable status nor the removal's "no
  #     usable object" convention, which leaves an exclusive remover reporting
  #     the workspace failed forever -- the unremovable outcome FR-031
  #     Containment and D-009 forbid.
  #   - timeout rather than the ALRM watchdog, because a POSIX shell defers a
  #     caught signal's trap until the FOREGROUND command completes. A plain
  #     ( exec 3<... ) subshell is a foreground command, so the watchdog's
  #     kill -ALRM cannot interrupt it: an lstat-admitted regular file swapped
  #     to a writer-less FIFO before the probe hangs the acquirer forever, and
  #     FR-031's Bounded open and verification stops binding (PV-T9-007). Under
  #     timeout the foreground command completes within the bound by
  #     construction, because timeout kills its own child.
  #
  # An expiry here is an ordinary rejection (timeout exits 124, so the branch
  # below is taken) rather than the watchdog's exit-the-shell unwind, and the
  # two agree because every containment outcome classifies identically. The
  # watchdog is armed before this probe, so a probe that runs its full deadline
  # does not extend the sequence to two deadlines.
  #
  # The 2>/dev/null is attached to the whole command rather than to a
  # redirection in this shell, because redirections are applied left to right:
  # with it on an in-shell probe the open fails before stderr is redirected, so
  # the shell's "Permission denied" diagnostic -- which names the object path --
  # escapes to the client. The helper inherits the already-redirected stderr.
  if ! timeout "$rexec_deadline" sh -c 'exec 3<"$1"' rexec-exclusion-probe "$rexec_object" 2>/dev/null; then
    kill "$rexec_guard" 2>/dev/null
    trap - ALRM
    return 1
  fi
  # The acquiring open is guarded like every other retained open in this
  # protocol, and for the same reason: the probe above ran in a separate process,
  # so an object whose openability changed between the probe and this open --
  # unlinked, chmod'd, or replaced -- would fail HERE, and a bare special builtin
  # whose redirection fails kills this shell with status 1 before any trap runs.
  # That status is no party's rejection convention, which is the "unusable, never
  # unremovable" outcome FR-031 Containment and D-009 forbid (2026-08-31 Codex
  # verification, F6). command exec is XCU 2.14's exemption from the fatal
  # redirection rule and still binds fd 7 in this shell, and the 2>/dev/null sits
  # on the brace group rather than on the redirection so the diagnostic naming the
  # object cannot escape ahead of it.
  #
  # The guard does NOT usurp the deadline, and the two classifications converge
  # by construction rather than by racing. A watchdog ALRM that arrives while
  # this open blocks interrupts it, so either the pending trap runs first and
  # exits "$rexec_reject", or this branch runs first and returns 1 -- and every
  # caller of these rules turns that 1 into the same reject status it passed
  # here, so the observable outcome is identical either way. What the trap is
  # still load-bearing for is the verification below, which is not a redirection
  # and has no branch of its own; that is the case
  # TestExclusionDeadlineExpiryUnwindsTheProcessThatArmedTheTrap pins.
  if ! { command exec 7<"$rexec_object"; } 2>/dev/null; then
    kill "$rexec_guard" 2>/dev/null
    trap - ALRM
    return 1
  fi
  # Descriptor verification, proved on the descriptor rather than on the name: a
  # symlink planted or exchanged around the open leaves the descriptor resolving
  # somewhere other than the canonical workspace path, which no check on the
  # name could see.
  rexec_resolved=$(readlink /proc/self/fd/7 2>/dev/null || :)
  if [ "$rexec_resolved" != "$rexec_canonical" ] || [ ! -f /proc/self/fd/7 ] || [ -L "$rexec_object" ]; then
    exec 7<&-
    kill "$rexec_guard" 2>/dev/null
    trap - ALRM
    return 1
  fi
  kill "$rexec_guard" 2>/dev/null
  trap - ALRM
  return 0
}

rexec_exclusion_revalidate() {
  rexec_locked=$(rexec_exclusion_identity || :)
  [ -n "$rexec_locked" ] || return 1
  rexec_try=1
  while [ "$rexec_try" -le 3 ]; do
    if [ ! -L "$1" ]; then
      rexec_at_path=$(stat -c '%d %i' -- "$1" 2>/dev/null || :)
      if [ "$rexec_at_path" = "$rexec_locked" ]; then
        return 0
      fi
    fi
    rexec_try=$((rexec_try + 1))
    sleep 1
  done
  return 1
}`

// exclusionHolderScript is the bootstrap-and-hold holder: the worker-side
// process whose exit — and nothing else — releases a client operation's
// protected span.
//
// Two paths, selected by what the object's path holds, and the difference is
// normative rather than an optimization (FR-031 **Bootstrap arbitration**). A
// workspace that already carries the object takes the ordinary path and never
// touches the workspaces root, so ordinary runs never contend at the root. A
// workspace that carries none — or one whose revalidation failed — arbitrates:
// the root hold is held across workspace creation, object creation, the shared
// acquisition, and the revalidation, and released immediately afterwards,
// because a remover that has already observed the object absent is committed to
// the objectless fallback and no object created afterwards binds it.
//
// The publication sequence is exactly the order FR-031 states, and the two
// steps that look redundant are the ones that carry it (plan D-004):
//
//   - The stamp is refreshed UNDER the exclusive hold, before the downgrade.
//     That is what makes the unlock interval safe. The interval between
//     releasing the exclusive lock and taking the shared one is genuinely open —
//     a remover of an object-bearing workspace never takes the arbitration lock,
//     so the root hold excludes it from nothing — and it is closed by
//     eligibility rather than by exclusion: a remover that does acquire the
//     object there re-reads a stamp refreshed moments earlier, fails an age test
//     floored at 1h by orders of magnitude, and removes nothing.
//   - The downgrade is a release-then-acquire pair, never a lock conversion.
//
// Two micro-gaps remain and are classified fail-closed rather than serialized,
// which is the one residual advisory the converged review left standing (plan
// R-003): the instant between the O_EXCL create and the first exclusive flock,
// and the unlock-to-relock instant above. Serializing them differently would be
// a specification change, not an implementation choice.
//
// The holder blocks on its stdin forever and releases by dying. There is no
// trap and no cleanup step by design: whatever cleanup path a client could run
// is exactly the path a client that was killed, crashed, or lost its network
// cannot run, and the kernel's release of a dead process's locks is the one
// mechanism that always runs.
// It is assembled at package initialization rather than declared as a single
// constant only because the exit statuses above are shared with the client that
// classifies them; the text is never modified afterwards.
var exclusionHolderScript = `set -u
root=$1
workspace=$2
worktree=$3
stamp=$4
object=$5
sentinel=$6
deadline=$7

` + ExclusionShellFunctions + `

token=''

# present_hold takes the ordinary object-present path: no arbitration lock, a
# blocking shared acquisition -- a transient exclusive hold is a bootstrap
# publishing the object, not breakage -- the token read from the locked
# descriptor under that same lock, and the post-lock revalidation. Returns 1
# only for a failed revalidation, which is the single case that falls through to
# the arbitrated path; every unusable-object outcome exits fail-closed here.
present_hold() {
  canonical=$(rexec_exclusion_canonical "$workspace" "$object") || exit ` + strconv.Itoa(ExclusionExitUnusable) + `
  rexec_exclusion_open "$object" "$canonical" "$deadline" ` + strconv.Itoa(ExclusionExitUnusable) + ` || exit ` + strconv.Itoa(ExclusionExitUnusable) + `
  flock -s 7 || exit ` + strconv.Itoa(ExclusionExitUnusable) + `
  rexec_exclusion_read_token || exit ` + strconv.Itoa(ExclusionExitUnusable) + `
  token=$rexec_object_token
  rexec_exclusion_revalidate "$object" || return 1
  return 0
}

bootstrap_hold() {
  # The arbitration lock is a flock on a read-only descriptor of the workspaces
  # root DIRECTORY. Nothing is created for it: the arbiter exists whenever the
  # root exists, so there is no creation step to arbitrate and nothing a
  # caller-authoritative command can unlink or replace (D-008, D-017).
  #
  # The readability probe runs in a subshell for the special-builtin reason
  # rexec_exclusion_open's does: a redirection error on exec in this shell would
  # kill the holder with a bare status instead of the bootstrap rejection, and
  # the diagnostic naming the root would escape the outer 2>/dev/null.
  #
  # It is deliberately NOT bounded the way that probe is. FR-031's Bounded open
  # and verification covers exactly the object's read-only open and descriptor
  # verification, whose blocking case is a requested command swapping a regular
  # file for a FIFO at a path it may write; this probe opens a path already
  # proven a DIRECTORY, and a directory open does not block. The exec 6<"$root"
  # that follows carries the same exposure and is equally unbounded, so bounding
  # only the probe would buy nothing.
  #
  # The retained open is command exec because the probe and it are two
  # different opens: a root whose accessibility changes in between passed the
  # probe and then killed this holder with a bare status on the open that
  # mattered. XCU 2.14 exempts a special builtin "preceded by command" from the
  # fatal-redirection rule while still binding fd 6 in this shell, so that race
  # now classifies as the ordinary bootstrap rejection every caller of this
  # script already handles (2026-08-31 Codex re-review, F6).
  if [ ! -d "$root" ] || ! ( exec 3<"$root" ) 2>/dev/null; then
    exit ` + strconv.Itoa(ExclusionExitBootstrap) + `
  fi
  if ! { command exec 6<"$root"; } 2>/dev/null; then
    exit ` + strconv.Itoa(ExclusionExitBootstrap) + `
  fi
  flock -x 6 || exit ` + strconv.Itoa(ExclusionExitBootstrap) + `
  mkdir -p -- "$worktree" || exit ` + strconv.Itoa(ExclusionExitBootstrap) + `
  touch -- "$stamp" || exit ` + strconv.Itoa(ExclusionExitBootstrap) + `
  canonical=$(rexec_exclusion_canonical "$workspace" "$object") || exit ` + strconv.Itoa(ExclusionExitBootstrap) + `
  if [ -e "$object" ] || [ -L "$object" ]; then
    # An exclusive create that finds the file already there is success: another
    # party published it while this one waited for the root. Acquire it under
    # the root hold exactly as the ordinary path would.
    present_hold || exit ` + strconv.Itoa(ExclusionExitRevalidate) + `
    exec 6<&-
    return 0
  fi
  token=$(od -An -tx1 -N16 /dev/urandom 2>/dev/null | tr -d ' \n')
  rexec_exclusion_token_ok "$token" || exit ` + strconv.Itoa(ExclusionExitBootstrap) + `
  # Publication, in exactly this order. The EXIT trap is armed only across the
  # create because a redirection failure on exec cannot be caught any other way;
  # without it an unwritable workspace would kill this shell with a bare status.
  trap 'exit ` + strconv.Itoa(ExclusionExitBootstrap) + `' EXIT
  set -C
  # Left as a bare special builtin on purpose: the armed EXIT trap already turns
  # a failed exclusive create into the bootstrap status, so command would add
  # a second classification path over a proven unwind rather than close a gap.
  exec 7>"$object"
  set +C
  trap - EXIT
  flock -x 7 || exit ` + strconv.Itoa(ExclusionExitBootstrap) + `
  printf '%s\n' "$token" >&7 || exit ` + strconv.Itoa(ExclusionExitBootstrap) + `
  touch -- "$stamp" || exit ` + strconv.Itoa(ExclusionExitBootstrap) + `
  flock -u 7 || exit ` + strconv.Itoa(ExclusionExitBootstrap) + `
  flock -s 7 || exit ` + strconv.Itoa(ExclusionExitBootstrap) + `
  rexec_exclusion_revalidate "$object" || exit ` + strconv.Itoa(ExclusionExitRevalidate) + `
  exec 6<&-
  return 0
}
# end bootstrap_hold

if [ -e "$object" ] || [ -L "$object" ]; then
  present_hold || bootstrap_hold
else
  bootstrap_hold
fi

identity=$(rexec_exclusion_identity || :)
[ -n "$identity" ] || exit ` + strconv.Itoa(ExclusionExitRevalidate) + `
printf '%s%s %s\n' "$sentinel" "$identity" "$token"

# The span ends when this process does. Reading stdin to EOF is the client's
# release signal; being killed, or losing the transport, is every other one.
while read -r rexec_ignored; do :; done
exit 0`

// ExclusionHolderScript returns the holder's worker script.
//
// It is a function rather than an exported constant so that the script cannot
// be spliced into another command string by accident: callers wanting the
// acquisition rules embed [ExclusionShellFunctions], while callers wanting a
// holder start one through [Client.StartExclusionHolder].
func ExclusionHolderScript() string { return exclusionHolderScript }

// ExclusionSpec names the one workspace a holder covers. Every path is the one
// the caller has already derived; none is re-derived on the worker.
type ExclusionSpec struct {
	// Root is the worker's workspaces root directory, whose inode is the
	// arbitration lock.
	Root string
	// Workspace is this workspace's root directory, which carries the exclusion
	// object and the last-used stamp.
	Workspace string
	// Worktree is the mirror directory inside the workspace, created by the
	// arbitrated bootstrap exactly as EnsureWorkspace creates it.
	Worktree string
}

// StartExclusionHolder starts the worker-side holder for one workspace and
// returns once it holds that workspace's exclusion object shared and has
// revalidated it, together with the identity triple it recorded.
//
// The returned session IS the hold: it must be kept alive for the whole
// protected span and released by closing it no earlier than after the last
// retrieved byte. Releasing it early releases the workspace to any remover.
//
// Failure policy: a holder that exits, closes its output, or never reports
// before ctx ends is an acquisition failure, never a silent success — the
// caller transfers nothing (ERR-012). The session is reaped here on every
// failure path, so no caller can leak a worker process by ignoring the error.
//
// The reported triple carries the generation token, so it is returned to the
// caller and never logged: this function's own debug record names the argv,
// which by construction contains no token (plan D-002).
func (c *Client) StartExclusionHolder(ctx context.Context, spec ExclusionSpec) (*Session, IdentityTriple, error) {
	fail := func(err error) (*Session, IdentityTriple, error) {
		return nil, IdentityTriple{}, &Error{Kind: ClientFailure, Op: "exclusion", Host: c.Host, Err: err}
	}
	if strings.TrimSpace(spec.Root) == "" || strings.TrimSpace(spec.Workspace) == "" || strings.TrimSpace(spec.Worktree) == "" {
		return fail(errors.New("remote: empty workspaces root, workspace, or worktree path"))
	}
	// The same containment discipline EnsureWorkspace applies: proving it here
	// means neither the object nor the stamp path below can be steered outside
	// the workspaces root by a malformed caller path.
	if _, err := safety.ValidateUnderRoot(spec.Root, spec.Workspace); err != nil {
		return fail(err)
	}
	if _, err := safety.ValidateUnderRoot(spec.Workspace, spec.Worktree); err != nil {
		return fail(err)
	}

	argv := []string{
		"sh", "-c", exclusionHolderScript, "rexec-exclusion-holder",
		spec.Root,
		spec.Workspace,
		spec.Worktree,
		path.Join(spec.Workspace, WorkspaceStampName),
		ExclusionObjectPath(spec.Workspace),
		ExclusionReadySentinel,
		strconv.Itoa(int(ExclusionOpenVerifyDeadline.Seconds())),
	}
	session, err := c.StartSession(ctx, Command{Argv: argv})
	if err != nil {
		return nil, IdentityTriple{}, err
	}

	line, err := session.NextLine(ctx)
	if err != nil {
		// The exit status carries which of the acquisition outcomes occurred;
		// it is the holder's own report and outranks the read error, which is
		// only ever "the holder stopped talking".
		res := session.Cancel()
		if res.Err != nil {
			return nil, IdentityTriple{}, res.Err
		}
		return fail(fmt.Errorf("remote: exclusion holder for %s reported no hold (status %d)", spec.Workspace, res.Code))
	}
	triple, err := parseExclusionReady(line)
	if err != nil {
		session.Cancel()
		return fail(err)
	}
	return session, triple, nil
}

// parseExclusionReady decodes the holder's readiness line.
//
// It rejects a malformed token here as well as on the worker, so a holder that
// somehow reported an incomplete token is an acquisition failure on both sides
// rather than a hold the client believes in (ERR-012). The line itself is never
// echoed into the returned error: it carries the token.
func parseExclusionReady(line string) (IdentityTriple, error) {
	rest, ok := strings.CutPrefix(line, ExclusionReadySentinel)
	if !ok {
		return IdentityTriple{}, errors.New("remote: exclusion holder reported no readiness line")
	}
	fields := strings.Fields(rest)
	if len(fields) != 3 {
		return IdentityTriple{}, errors.New("remote: exclusion holder reported a malformed identity")
	}
	device, err := strconv.ParseUint(fields[0], 10, 64)
	if err != nil {
		return IdentityTriple{}, errors.New("remote: exclusion holder reported a malformed device number")
	}
	inode, err := strconv.ParseUint(fields[1], 10, 64)
	if err != nil {
		return IdentityTriple{}, errors.New("remote: exclusion holder reported a malformed inode number")
	}
	if !ValidGenerationToken(fields[2]) {
		return IdentityTriple{}, errors.New("remote: exclusion holder reported an incomplete generation token")
	}
	return IdentityTriple{Device: device, Inode: inode, Token: fields[2]}, nil
}
