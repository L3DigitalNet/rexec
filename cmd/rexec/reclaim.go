package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/L3DigitalNet/remote-execution/internal/remote"
	"github.com/L3DigitalNet/remote-execution/internal/safety"
	"github.com/L3DigitalNet/remote-execution/internal/worker"
)

// `rexec reclaim`: the operator-invoked counterpart to automatic pruning
// (issue #14).
//
// A workspace outlives the checkout that created it. Branches, worktrees and
// work legs are deleted locally, and nothing on the worker notices; `rexec
// clean` cannot help, because it is per-repository and is run from a root that
// no longer exists. Left alone the workspaces root grows until the worker's
// volume fills, which is what happened on the production worker: 366
// workspaces, 66.2 GiB, 69% of them untouched for more than a week.
//
// Why this is not the automatic garbage collection SPEC-8T82 FR-012 and REQ-012
// forbid: those prohibit the worker from pruning during ordinary commands, so
// that warm assets survive while capacity is ample. This command prunes only
// when an operator asks it to, in its own invocation, and it touches nothing
// but workspaces — the shared tool store, its receipts, the shared download
// cache and the install-residue root are outside its reach entirely.
//
// The idle signal is the load-bearing safety property, and it is deliberately
// not the workspace directory's own mtime: that does not change when
// synchronization writes deeper in the tree. On the surveyed worker a
// top-level-mtime test called 265 workspaces stale while a full-subtree test
// found 254, so eleven live mirrors would have been destroyed. Every candidate
// therefore reports which signal dated it — the [remote.WorkspaceStampName]
// stamp that each run and sync refreshes, or a full subtree scan for a
// workspace predating the stamp — and the report prints it per row so an
// operator can see when the cheap signal was unavailable.
//
// LIMITATION, and the reason the age threshold is the real guard: the
// per-workspace lock is a LOCAL sidecar under internal/lock, held on the
// workstation that owns the checkout. The worker cannot see it, so no remote
// probe can prove that some other checkout — on another machine, or another
// worktree of this one — is not using a workspace right now. Nothing here takes
// the worker's own mutation lock either: that lock serializes the shared store,
// and workspaces are not shared assets, so taking it would make an unrelated
// cold install block reclamation and vice versa. What keeps this safe is the
// threshold plus the idle signal, which is why the minimum threshold is an hour
// and why the default is two weeks.

// Reclaim threshold bounds.
const (
	// reclaimDefaultAge is the default idle threshold, expressed in the same
	// `d` form the flag accepts so `--help`, the flag default and this constant
	// cannot drift apart.
	reclaimDefaultAge = "14d"

	// reclaimMinimumAge floors the threshold. A workspace that has been idle
	// for minutes is indistinguishable from one whose owner is mid-edit between
	// two runs, and the worker cannot prove otherwise (see the LIMITATION note
	// above), so the flag refuses to express that request at all.
	reclaimMinimumAge = time.Hour
)

// modeReclaim is the runlog mode recorded for this subcommand. It extends the
// management mode set the same way the others do: [runlog.Record.Mode] is a
// plain string, so a reader that predates this command decodes the record and
// simply meets a mode it does not know.
const modeReclaim = "reclaim"

// parseReclaimAge interprets the --older-than value: any Go duration, plus a
// `d` (day) suffix Go itself does not accept.
//
// The day suffix exists because the useful thresholds for this command are
// stated in days and "336h" is not a threshold anyone reads back correctly. A
// day is exactly 24 hours here; no calendar or daylight-saving arithmetic is
// involved, because the comparison is against an idle span, not a wall date.
//
// Every rejection is a usage error, so a mistyped threshold fails before the
// worker is contacted at all.
func parseReclaimAge(s string) (time.Duration, error) {
	text := strings.TrimSpace(s)
	if text == "" {
		return 0, usagef("--older-than requires a duration (for example %s)", reclaimDefaultAge)
	}

	var d time.Duration
	if days, ok := strings.CutSuffix(text, "d"); ok {
		n, err := strconv.ParseFloat(days, 64)
		if err != nil || math.IsNaN(n) || math.IsInf(n, 0) {
			return 0, usagef("--older-than %q is not a duration (try 14d, 36h or 90m)", s)
		}
		hours := n * 24
		// float64 hours can exceed what a time.Duration holds; converting an
		// out-of-range float to int64 is undefined in Go, so the overflow is
		// refused rather than wrapped into a nonsense threshold.
		if hours > float64(math.MaxInt64/int64(time.Hour)) {
			return 0, usagef("--older-than %q is too large", s)
		}
		d = time.Duration(hours * float64(time.Hour))
	} else {
		parsed, err := time.ParseDuration(text)
		if err != nil {
			return 0, usagef("--older-than %q is not a duration (try 14d, 36h or 90m)", s)
		}
		d = parsed
	}

	if d < reclaimMinimumAge {
		return 0, usagef("--older-than must be at least %s (got %s)", reclaimMinimumAge, s)
	}
	return d, nil
}

// workspaceListScript enumerates and measures every workspace in one control
// op.
//
// Output is one tab-separated row per immediate child directory of the
// workspaces root — name, size in KiB, idle epoch, signal — preceded by a
// single "#now" line carrying the worker's clock. Idle age is computed against
// that clock rather than the workstation's: the two disagree by seconds to
// minutes in practice, and a threshold evaluated across the skew would classify
// a workspace differently depending on which machine asked. "#now" cannot
// collide with a workspace name because a workspace identity must begin with a
// letter or digit ([worker.Layout.WorkspacePath]).
//
// The idle signal per workspace: the stamp's mtime when the stamp file exists,
// otherwise the newest mtime anywhere in the subtree. The workspace directory's
// own mtime is never used — it does not move when synchronization writes deeper
// in the tree, and trusting it would classify live mirrors as idle (issue #14).
//
// It is strictly read-only. Nothing here creates, moves or removes anything, so
// `--dry-run` is a client-side decision about a report this script has already
// finished producing.
//
// Requirements: a POSIX shell plus GNU coreutils `du`, `stat` and `date` and
// GNU `find` (for -printf), all of which the Debian worker baseline the
// compatibility probe validates already guarantees.
const workspaceListScript = `set -u
root="$1"
[ -d "$root" ] || exit 0
printf '#now\t%s\n' "$(date +%s)"
for d in "$root"/*; do
  [ -d "$d" ] || continue
  base=${d##*/}
  case "$base" in ''|.|..) continue ;; esac
  idle=
  signal=subtree
  stamp="$d/` + remote.WorkspaceStampName + `"
  if [ -f "$stamp" ]; then
    idle=$(stat -c %Y -- "$stamp" 2>/dev/null || :)
    [ -n "$idle" ] && signal=stamp
  fi
  if [ -z "$idle" ]; then
    idle=$(find "$d" -printf '%Ts\n' 2>/dev/null | awk 'BEGIN {m = 0} {if ($1 + 0 > m) m = $1 + 0} END {print m}')
  fi
  size=$(du -sk -- "$d" 2>/dev/null | awk 'END {print $1 + 0}')
  printf '%s\t%s\t%s\t%s\n' "$base" "$size" "${idle:-0}" "$signal"
done`

// Idle-signal names as the listing script reports them. They are printed
// verbatim in the report, so an operator reading a row knows whether the
// workspace was dated by its stamp or by the fallback scan.
const (
	signalStamp   = "stamp"
	signalSubtree = "subtree"
)

// workspaceRow is one workspace as the worker reported it.
type workspaceRow struct {
	name      string
	kiB       int64
	idleEpoch int64
	signal    string
}

// workspaceListing is one complete enumeration, carrying the worker clock the
// rows must be dated against.
type workspaceListing struct {
	now  int64
	rows []workspaceRow
}

// parseWorkspaceListing decodes the listing script's output.
//
// A malformed row is skipped rather than guessed at: a name containing a tab or
// a newline cannot survive a line-oriented protocol, and inventing an idle age
// for a row we cannot read would put an unidentified directory on the removal
// list. A listing that reports workspaces without a clock is refused outright,
// because every threshold decision below depends on that clock.
func parseWorkspaceListing(out string) (workspaceListing, error) {
	var listing workspaceListing
	for line := range strings.SplitSeq(out, "\n") {
		line = strings.TrimRight(line, "\r")
		if line == "" {
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) == 2 && fields[0] == "#now" {
			listing.now = parseEpoch(fields[1])
			continue
		}
		if len(fields) != 4 {
			continue
		}
		name := fields[0]
		if name == "" || name == "." || name == ".." || strings.Contains(name, "/") {
			continue
		}
		signal := fields[3]
		if signal != signalStamp && signal != signalSubtree {
			continue
		}
		listing.rows = append(listing.rows, workspaceRow{
			name:      name,
			kiB:       parseKiB(fields[1]),
			idleEpoch: parseEpoch(fields[2]),
			signal:    signal,
		})
	}
	if len(listing.rows) > 0 && listing.now <= 0 {
		return workspaceListing{}, errors.New("the worker did not report its clock, so idle age cannot be computed")
	}
	return listing, nil
}

func parseEpoch(s string) int64 {
	n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

// listWorkspaces runs the enumeration against the worker's own workspaces
// root. The client contributes no path: the root comes from the validated
// compatibility record, exactly as every other management probe does (IR-004).
func (rc *runContext) listWorkspaces(ctx context.Context, l worker.Layout) (workspaceListing, error) {
	out, err := rc.control(ctx, "workspace-list", []string{"sh", "-c", workspaceListScript, "rexec-workspace-list", l.Workspaces})
	if err != nil {
		return workspaceListing{}, err
	}
	return parseWorkspaceListing(out)
}

// reclaimCandidate is one workspace that has been idle at least as long as the
// requested threshold.
type reclaimCandidate struct {
	workspaceRow

	// idle is the age measured against the worker's clock at listing time.
	idle time.Duration

	// current marks this invocation's own workspace. It is reported like any
	// other candidate — it is idle or not by the same rule — but it is never
	// removed, because this very invocation is using it.
	current bool
}

// selectReclaimCandidates filters and orders the report.
//
// A row whose idle epoch is in the future (a clock that moved backwards, a file
// stamped ahead) yields a negative age and is therefore never a candidate:
// failing to reclaim something is recoverable, removing a live mirror is not.
// The order is oldest first, so the rows an operator most wants to see come
// first and truncated output loses the least interesting end.
func selectReclaimCandidates(listing workspaceListing, threshold time.Duration, currentWorkspace string) []reclaimCandidate {
	var out []reclaimCandidate
	for _, row := range listing.rows {
		idle := time.Duration(listing.now-row.idleEpoch) * time.Second
		if idle < threshold {
			continue
		}
		out = append(out, reclaimCandidate{
			workspaceRow: row,
			idle:         idle,
			current:      row.name == currentWorkspace,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].idle != out[j].idle {
			return out[i].idle > out[j].idle
		}
		return out[i].name < out[j].name
	})
	return out
}

// removableCandidates is the subset reclamation may actually remove.
//
// The current workspace is excluded structurally rather than by a lock: the
// local sidecar lock cannot be observed by the worker, so "not the one this
// process is standing in" is the only exclusion this command can prove.
func removableCandidates(candidates []reclaimCandidate) []reclaimCandidate {
	var out []reclaimCandidate
	for _, c := range candidates {
		if c.current {
			continue
		}
		out = append(out, c)
	}
	return out
}

func totalKiB(candidates []reclaimCandidate) int64 {
	var total int64
	for _, c := range candidates {
		total += c.kiB
	}
	return total
}

// formatIdleAge renders an idle span the way the threshold is written, so a row
// can be compared with the --older-than value by eye. Seconds are dropped: this
// command's smallest meaningful unit is an hour.
func formatIdleAge(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	days := int64(d / (24 * time.Hour))
	hours := int64(d%(24*time.Hour)) / int64(time.Hour)
	if days > 0 {
		return fmt.Sprintf("%dd %dh", days, hours)
	}
	minutes := int64(d%time.Hour) / int64(time.Minute)
	return fmt.Sprintf("%dh %dm", hours, minutes)
}

// writeReclaimReport prints the candidate table and the totals.
//
// Every candidate is printed before anything is removed, including the one this
// invocation holds, so the report is a complete account of what the threshold
// selected rather than of what the command happens to be able to delete.
func writeReclaimReport(w io.Writer, host string, candidates []reclaimCandidate, ageText string) {
	if len(candidates) == 0 {
		_, _ = fmt.Fprintf(w, "no workspace on %s has been idle longer than %s\n", host, ageText)
		return
	}
	_, _ = fmt.Fprintf(w, "%-12s %11s  %-8s %s\n", "IDLE", "SIZE", "SIGNAL", "WORKSPACE")
	for _, c := range candidates {
		note := ""
		if c.current {
			note = "  (this repository's workspace, held by this invocation and never removed)"
		}
		_, _ = fmt.Fprintf(w, "%-12s %11s  %-8s %s%s\n",
			formatIdleAge(c.idle), formatKiB(c.kiB), c.signal, c.name, note)
	}
	removable := removableCandidates(candidates)
	_, _ = fmt.Fprintf(w, "%d workspace(s) idle longer than %s on %s, %s\n",
		len(candidates), ageText, host, formatKiB(totalKiB(candidates)))
	if len(removable) != len(candidates) {
		_, _ = fmt.Fprintf(w, "%d removable, %s\n", len(removable), formatKiB(totalKiB(removable)))
	}
}

// confirmReclaim decides whether the removal may proceed.
//
// The three paths are deliberately different: --yes is an explicit
// authorization, a terminal gets a prompt it can answer, and a pipe or CI job
// with neither is refused with the usage status rather than silently treated as
// consent. That refusal is the whole point — this command removes state that no
// local checkout can be shown to still want, so an unattended caller must say
// so in its own command line.
//
// Anything other than y/yes declines, so an interrupted or empty answer keeps
// the workspaces. interactive comes from [stdinIsTerminal], which answers on
// the character-device bit rather than isatty(3): stdin redirected from
// /dev/null therefore reaches the prompt and declines at EOF instead of being
// refused. Both outcomes remove nothing, which is the direction that matters.
func confirmReclaim(yes, interactive bool, in io.Reader, out io.Writer, count int, kiB int64) (bool, error) {
	if yes {
		return true, nil
	}
	if !interactive {
		return false, usagef(
			"refusing to remove %d workspace(s) without confirmation: standard input is not a terminal, so pass --yes to authorize it",
			count)
	}
	_, _ = fmt.Fprintf(out, "Remove %d workspaces (%s)? [y/N] ", count, formatKiB(kiB))
	answer, err := bufio.NewReader(in).ReadString('\n')
	if err != nil && answer == "" {
		return false, nil
	}
	switch strings.ToLower(strings.TrimSpace(answer)) {
	case "y", "yes":
		return true, nil
	default:
		return false, nil
	}
}

// reclaimWorkspacesScript removes the named workspaces, each addressed as a
// single base name below the worker-reported root.
//
// The containment discipline mirrors the residue reclamation in manage.go and
// is structural rather than advisory: a name that is empty, ".", ".." or that
// carries a slash is skipped, so even a listing that was wrong or a response
// that was tampered with cannot make the removal leave the workspaces root. The
// root itself never comes from the client.
//
// The worker's own mutation lock is deliberately NOT taken. It serializes the
// shared tool store; workspaces are per-client state, and queueing reclamation
// behind an unrelated cold install (or the reverse) would violate NFR-003 for
// no gain.
//
// Each successful removal prints its name, so the client reports what actually
// went rather than what it asked for.
const reclaimWorkspacesScript = `set -u
root="$1"
shift
for base in "$@"; do
  case "$base" in ''|.|..|*/*) continue ;; esac
  target="$root/$base"
  [ -d "$target" ] || continue
  rm -rf -- "$target" && printf 'rexec-reclaimed %s\n' "$base"
done`

// reclaimWorkspaces removes the named workspaces and reports which ones went.
//
// Each name is validated against the reported root locally before any command
// exists, using the same containment helper the clean path removes with, so a
// name that could not be a contained child never reaches the script's own
// guard. The two checks are redundant on purpose: this is the one command that
// deletes state belonging to checkouts it cannot see.
func (rc *runContext) reclaimWorkspaces(ctx context.Context, l worker.Layout, names []string) ([]string, error) {
	if len(names) == 0 {
		return nil, nil
	}
	argv := make([]string, 0, len(names)+5)
	argv = append(argv, "sh", "-c", reclaimWorkspacesScript, "rexec-reclaim-workspaces", l.Workspaces)
	for _, name := range names {
		// Single-component first, containment second. ValidateUnderRoot alone
		// accepts a nested relative path ("a/b") because it does resolve inside
		// the root, but the script's own guard skips any name carrying a slash
		// — so a nested name would be silently dropped instead of removed.
		// Refusing it here keeps the two boundaries agreeing on what a
		// workspace name is.
		if name == "" || name == "." || name == ".." || strings.Contains(name, "/") {
			return nil, fmt.Errorf("refusing to remove workspace %q: not a single path component", name)
		}
		if _, err := safety.ValidateUnderRoot(l.Workspaces, name); err != nil {
			return nil, fmt.Errorf("refusing to remove workspace %q: %w", name, err)
		}
		argv = append(argv, name)
	}
	out, err := rc.control(ctx, "reclaim-workspaces", argv)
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

// cmdReclaimTarget implements `rexec reclaim`: report every workspace idle
// longer than the threshold, and remove the ones this invocation is not using.
//
// Ordering matters. The report is printed before any confirmation and before
// any removal, so `--dry-run`, a declined prompt and a completed reclamation
// all show the operator the same table; and the threshold is parsed before the
// worker is contacted, so a mistyped duration costs no SSH connection.
func cmdReclaimTarget(ctx context.Context, inv targetInvocation) (int, error) {
	return runManaged(ctx, inv, modeReclaim, func(ctx context.Context, rc *runContext, rec *runRecorder) (int, error) {
		threshold, err := parseReclaimAge(inv.opts.reclaimOlderThan)
		if err != nil {
			return rc.fail(rec, reasonUsage, err)
		}

		rec.enterPhase(phaseCompatibility)
		view, err := rc.openWorker(ctx)
		if err != nil {
			return rc.failWorker(ctx, rec, phaseCompatibility, err)
		}

		listing, err := rc.listWorkspaces(ctx, view.compat.Layout)
		if err != nil {
			return rc.fail(rec, reasonWorkerUnavailable, err)
		}

		candidates := selectReclaimCandidates(listing, threshold, rc.workspaceID)
		writeReclaimReport(os.Stdout, rc.root.Remote.Host, candidates, inv.opts.reclaimOlderThan)

		if inv.opts.reclaimDryRun {
			fmt.Println("dry run: nothing was removed")
			return 0, nil
		}
		removable := removableCandidates(candidates)
		if len(removable) == 0 {
			return 0, nil
		}

		approved, err := confirmReclaim(inv.opts.reclaimYes, stdinIsTerminal(), os.Stdin, os.Stdout,
			len(removable), totalKiB(removable))
		if err != nil {
			return rc.fail(rec, reasonUsage, err)
		}
		if !approved {
			fmt.Println("aborted: nothing was removed")
			return 0, nil
		}

		names := make([]string, 0, len(removable))
		for _, c := range removable {
			names = append(names, c.name)
		}
		reclaimed, err := rc.reclaimWorkspaces(ctx, view.compat.Layout, names)
		if err != nil {
			return rc.fail(rec, reasonWorkerUnavailable, err)
		}
		for _, name := range reclaimed {
			fmt.Printf("removed %s:%s\n", rc.root.Remote.Host, path.Join(view.compat.Layout.Workspaces, name))
		}
		fmt.Printf("reclaimed %d of %d workspace(s)\n", len(reclaimed), len(removable))
		return 0, nil
	})
}
