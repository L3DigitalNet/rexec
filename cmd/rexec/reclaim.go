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
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/L3DigitalNet/rexec/internal/remote"
	"github.com/L3DigitalNet/rexec/internal/runlog"
	"github.com/L3DigitalNet/rexec/internal/safety"
	"github.com/L3DigitalNet/rexec/internal/worker"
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
// when an operator asks it to, in its own invocation, and it touches only
// workspaces and their matching compact scratch namespaces — the shared tool
// store, receipts, download cache and install-residue root remain outside it.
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

// workspaceClockName is the name field of the listing's clock record.
//
// Cross-file contract, both ends in this file: [workspaceListScript] prints it
// as the first record and [parseWorkspaceListing] requires it there. It cannot
// collide with a real workspace because a workspace identity must begin with a
// letter or digit ([workspaceNamePattern]), but the parser does not rely on
// that — the record is recognized by position, so a directory an operator
// literally names "#now" is just another entry outside the grammar (M2).
const workspaceClockName = "#now"

// workspaceListScript enumerates and measures every workspace in one control
// op.
//
// Output is a flat stream of NUL-terminated fields in groups of four — name,
// size in KiB, idle epoch, signal — one group per immediate child directory of
// the workspaces root, preceded by a group whose name field is "#now" and whose
// size field carries the worker's clock. The framing is NUL rather than
// line/TAB because the name field is a raw directory basename that the worker's
// filesystem accepts verbatim: a directory named
// "aaa<LF>victim<TAB>1<TAB>0<TAB>stamp<LF>zzz" printed into a line/TAB protocol
// parses as several well-formed rows, one of which forges an ancient entry for
// the innocent sibling "victim" and puts it on the removal list. NUL is the one
// byte a POSIX filename cannot contain, so no name can close its own field or
// open another (H1).
//
// Idle age is computed against the worker's clock rather than the
// workstation's: the two disagree by seconds to minutes in practice, and a
// threshold evaluated across the skew would classify a workspace differently
// depending on which machine asked. The clock record must be printed FIRST and
// exactly once: the parser reads it by position, so moving this printf below the
// loop makes every listing unreadable rather than merely reordered (M2).
//
// The idle signal per workspace: the stamp's mtime when the stamp file exists,
// otherwise the newest mtime anywhere in the subtree. The workspace directory's
// own mtime is never used — it does not move when synchronization writes deeper
// in the tree, and trusting it would classify live mirrors as idle (issue #14).
//
// Measurement is fail-closed. A failed stat, find or du used to collapse into
// an epoch or a size of 0, and an epoch of 0 reads as "idle since 1970", which
// sorts an unmeasurable workspace to the very top of the removal list. Such a
// workspace is now reported with the `unmeasured` signal and empty numbers, and
// the parser keeps it out of the candidates entirely: an unknown age is not
// evidence of idleness (H3).
//
// The signal also carries whether the workspace has an exclusion object at all,
// as the [signalUnprotectedSuffix] on the dating word: an operator reading the
// table can then see which workspaces the FR-031 guarantee covers. The check is
// an lstat and an `-f` test on a path this script never opens — a listing that
// opened, locked, or created the object would be a removing party creating a
// lock object, which is the two-inode state FR-031 exists to prevent.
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
now=$(date +%s) || exit 1
printf '` + workspaceClockName + `\0%s\0\0\0' "$now"
for d in "$root"/*; do
  [ -d "$d" ] || continue
  base=${d##*/}
  case "$base" in ''|.|..) continue ;; esac
  idle=
  signal=subtree
  stamp="$d/` + remote.WorkspaceStampName + `"
  if [ -f "$stamp" ]; then
    if idle=$(stat -c %Y -- "$stamp" 2>/dev/null) && [ -n "$idle" ]; then
      signal=stamp
    else
      idle=
    fi
  fi
  if [ -z "$idle" ] && scan=$(find "$d" -printf '%Ts\n' 2>/dev/null); then
    idle=$(printf '%s\n' "$scan" | awk 'BEGIN {m = 0} {if ($1 + 0 > m) m = $1 + 0} END {print m}')
  fi
  if size=$(du -sk -- "$d" 2>/dev/null); then
    size=$(printf '%s\n' "$size" | awk 'END {print $1 + 0}')
  else
    size=
  fi
  if [ -z "$idle" ] || [ -z "$size" ]; then
    signal=unmeasured
  elif [ -L "$d/` + remote.ExclusionObjectName + `" ] || [ ! -f "$d/` + remote.ExclusionObjectName + `" ]; then
    signal="$signal` + signalUnprotectedSuffix + `"
  fi
  printf '%s\0%s\0%s\0%s\0' "$base" "$size" "$idle" "$signal"
done`

// Idle-signal names as the listing script reports them. They are printed
// verbatim in the report, so an operator reading a row knows whether the
// workspace was dated by its stamp or by the fallback scan.
const (
	signalStamp   = "stamp"
	signalSubtree = "subtree"

	// signalUnmeasured marks a workspace the worker could not date or size. It
	// is reported to the operator and never selected for removal.
	signalUnmeasured = "unmeasured"

	// signalUnprotectedSuffix marks a dating signal that came from a workspace
	// carrying no usable exclusion object, so the pre-protocol v0.5.0 rules —
	// the stamp or the subtree scan, plus the age threshold, with no exclusion
	// lock participating — are the only thing standing between it and a
	// concurrent synchronization (FR-031 **Absent object**, REQ-015).
	//
	// It is a suffix on the released signal words rather than a signal of its
	// own, and it is stripped back off by [parseWorkspaceListing], so the SIGNAL
	// column keeps exactly its released vocabulary and a released v0.5.0 worker
	// script — which never emits the suffix — is still read correctly. The flag
	// survives on [workspaceRow.unprotected], and what the operator sees is the
	// [preProtocolNote] both report paths append beside the workspace name —
	// [writeReclaimReport]'s candidate rows and the per-workspace outcome lines
	// in [cmdReclaimTarget] — which is where REQ-015's "report line names that
	// guard" is satisfied.
	//
	// It is advisory only. The removal script re-classifies the object under its
	// own custody, so a workspace that acquired an object between the listing
	// and the removal is removed under that object's exclusive hold whatever
	// this listing said.
	signalUnprotectedSuffix = "-unprotected"
)

// workspaceNamePattern is the shape a workspace directory name must have to be
// reported or removed at all.
//
// Cross-file contract: it is the grammar internal/worker's unexported
// workspaceSegment enforces in [worker.Layout.WorkspacePath], which is the only
// place rexec ever creates a workspace directory. A name outside it was not
// created by rexec — a stray directory, a legacy layout, or the planted name
// this check exists for — so it is reported as skipped rather than measured or
// removed. Widening the grammar in internal/worker without widening it here
// makes newly legal workspaces silently unreclaimable; narrowing it there
// without narrowing it here leaves this end trusting names the worker itself
// would refuse to create.
var workspaceNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// validWorkspaceName reports whether name can be a workspace identity: a single
// contained path component with no control bytes and nothing that could
// traverse out of the workspaces root.
func validWorkspaceName(name string) bool {
	if name == "." || name == ".." {
		return false
	}
	return workspaceNamePattern.MatchString(name)
}

// validateReclaimNames rejects ambiguous or unsafe selectors before any worker
// contact. A duplicate must not accidentally authorize a broader batch.
func validateReclaimNames(names []string) error {
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		if !validWorkspaceName(name) {
			return usagef("--workspace %q is not a workspace identity", name)
		}
		if seen[name] {
			return usagef("--workspace %q was selected more than once", name)
		}
		seen[name] = true
	}
	return nil
}

// workspaceRow is one workspace as the worker reported it.
type workspaceRow struct {
	name      string
	kiB       int64
	idleEpoch int64
	signal    string

	// unprotected records that the worker found no usable exclusion object at
	// this workspace's root when it listed it (see [signalUnprotectedSuffix]).
	unprotected bool
}

// workspaceListing is one complete enumeration, carrying the worker clock the
// rows must be dated against plus everything the enumeration could not turn
// into a usable row.
type workspaceListing struct {
	now  int64
	rows []workspaceRow

	// unmeasured names the directories the worker reported but could not date
	// or size. They are printed so an operator sees that the workspaces root
	// holds more than the candidate table shows — silence here would read as
	// "nothing else is there".
	unmeasured []string

	// unreadable counts records dropped before they became rows: a name outside
	// the workspace grammar, a duplicate, an unknown signal word, or a number
	// that would not parse. The count includes hostile names that must never be
	// echoed; usable names also appear in unreadableNames for exact selectors.
	unreadable int

	// unreadableNames contains only names that passed the workspace identity
	// grammar but had unusable or duplicate records. It lets an explicit
	// selector report uncertainty without echoing hostile directory names.
	unreadableNames map[string]bool
}

// parseWorkspaceListing decodes the listing script's NUL-framed output.
//
// Fields arrive in groups of four, each NUL-terminated, so the trailing element
// of the split is always the empty remainder after the final terminator. A
// stream that does not divide into whole groups means the framing itself broke
// — a truncated transfer, or a worker running something other than the compiled
// script — and is refused outright rather than parsed as far as it goes: half a
// record cannot be told from a record whose fields shifted by one, and a
// shifted record is exactly how a name ends up in the epoch column.
//
// A record is dropped, never guessed at, when its name is not a workspace
// identity, when it repeats a name already seen, when its signal word is
// unknown, or when its numbers do not parse. Duplicates drop *both* copies: a
// second row for one name can only come from a forged listing, and there is no
// way to tell the forgery from the original, so neither is trusted. Coercing an
// unparsable number to zero was the old behaviour and is precisely the bug —
// zero is the most dangerous value in this file, because it means "idle since
// 1970" (H1, H3).
//
// The clock record is positional, not addressed by name (M2). The script emits
// it as the very first record and nothing else may claim it: a listing whose
// first record is not the clock is refused outright, because every threshold
// decision below depends on the clock and a listing that lost it must not be
// read as "no workspaces are old enough". A later record calling itself "#now"
// is not a clock at all but a directory the operator really did create with
// that name — the name-addressed version of this loop let it overwrite the
// worker's clock with its own size field, which moves every idle age at once —
// so it is dropped like any other name outside the workspace grammar and
// counted.
func parseWorkspaceListing(out string) (workspaceListing, error) {
	listing := workspaceListing{unreadableNames: make(map[string]bool)}
	fields := strings.Split(out, "\x00")
	if len(fields) > 0 && fields[len(fields)-1] == "" {
		fields = fields[:len(fields)-1]
	}
	if len(fields)%4 != 0 {
		return workspaceListing{}, fmt.Errorf(
			"the worker's workspace listing is not whole records (%d NUL-separated fields, expected a multiple of 4)", len(fields))
	}
	// An empty stream is the workspaces root not existing, which the script
	// reports by printing nothing at all; that is a legitimate "no workspaces",
	// not a lost clock.
	if len(fields) == 0 {
		return listing, nil
	}
	if fields[0] != workspaceClockName {
		return workspaceListing{}, errors.New(
			"the worker's workspace listing does not begin with its clock record, so idle age cannot be computed")
	}
	listing.now = parseEpoch(fields[1])
	if listing.now <= 0 {
		return workspaceListing{}, errors.New("the worker did not report its clock, so idle age cannot be computed")
	}

	seen := make(map[string]int, len(fields)/4)
	for i := 4; i < len(fields); i += 4 {
		name, sizeText, idleText, signal := fields[i], fields[i+1], fields[i+2], fields[i+3]
		signal, unprotected := strings.CutSuffix(signal, signalUnprotectedSuffix)
		if !validWorkspaceName(name) {
			listing.unreadable++
			continue
		}
		if _, ok := seen[name]; ok {
			seen[name]++
			listing.unreadable++
			listing.unreadableNames[name] = true
			continue
		}
		seen[name] = 1
		if signal == signalUnmeasured {
			listing.unmeasured = append(listing.unmeasured, name)
			continue
		}
		if signal != signalStamp && signal != signalSubtree {
			listing.unreadable++
			listing.unreadableNames[name] = true
			continue
		}
		kiB, sizeOK := parseNonNegative(sizeText)
		idle, idleOK := parseNonNegative(idleText)
		if !sizeOK || !idleOK {
			listing.unreadable++
			listing.unreadableNames[name] = true
			continue
		}
		listing.rows = append(listing.rows, workspaceRow{
			name:        name,
			kiB:         kiB,
			idleEpoch:   idle,
			signal:      signal,
			unprotected: unprotected,
		})
	}

	// A name that appeared twice was counted as unreadable above but is still on
	// the candidate list from its first appearance; drop that copy too, so a
	// forged duplicate cannot select the workspace it impersonates.
	if hasDuplicates(seen) {
		listing.rows, listing.unmeasured = dropDuplicates(seen, listing.rows, listing.unmeasured)
	}
	return listing, nil
}

func hasDuplicates(seen map[string]int) bool {
	for _, n := range seen {
		if n > 1 {
			return true
		}
	}
	return false
}

// dropDuplicates removes every row and unmeasured entry whose name the worker
// reported more than once. It runs after the whole stream is read, because a
// duplicate is only visible once its second copy has arrived.
func dropDuplicates(seen map[string]int, rows []workspaceRow, unmeasured []string) ([]workspaceRow, []string) {
	keptRows := rows[:0]
	for _, row := range rows {
		if seen[row.name] == 1 {
			keptRows = append(keptRows, row)
		}
	}
	var keptNames []string
	for _, name := range unmeasured {
		if seen[name] == 1 {
			keptNames = append(keptNames, name)
		}
	}
	return keptRows, keptNames
}

// parseEpoch reads a clock value, treating anything unreadable as "no clock",
// which the caller turns into a refusal.
func parseEpoch(s string) int64 {
	n, ok := parseNonNegative(s)
	if !ok {
		return 0
	}
	return n
}

// parseNonNegative reads one of the worker's numeric fields. The ok result is
// what keeps a bad number from being silently coerced to zero: callers drop the
// record instead (H3). No trimming is done — a numeric field carrying spaces
// did not come from the compiled script.
func parseNonNegative(s string) (int64, bool) {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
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
//
// The comparison is strictly greater than the threshold because every word this
// command prints and documents says "idle longer than": at exactly the
// threshold the workspace has not yet been idle longer than it, and the safe
// reading of a boundary in a destructive command is the one that removes less
// (L10). Callers that recheck the age on the worker must use the matching
// boundary — see [reclaimCutoff].
func selectReclaimCandidates(listing workspaceListing, threshold time.Duration, currentWorkspace string) []reclaimCandidate {
	var out []reclaimCandidate
	for _, row := range listing.rows {
		idle := time.Duration(listing.now-row.idleEpoch) * time.Second
		if idle <= threshold {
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
// selected rather than of what the command happens to be able to delete. The
// skipped directories are printed for the same reason from the other side: a
// workspace that could not be measured or whose record could not be read is
// still occupying the volume the operator is trying to free, and a report that
// mentioned only the candidates would read as an all-clear (H3).
func writeReclaimReport(w io.Writer, host string, listing workspaceListing, candidates []reclaimCandidate, ageText string) {
	if len(listing.unmeasured) > 0 {
		_, _ = fmt.Fprintf(w, "skipped %d workspace(s) the worker could not measure: %s\n",
			len(listing.unmeasured), strings.Join(listing.unmeasured, " "))
	}
	if listing.unreadable > 0 {
		_, _ = fmt.Fprintf(w, "skipped %d unreadable directory entr(ies) under the workspaces root on %s\n",
			listing.unreadable, host)
	}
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
		// The guard note rides the table row as well as the outcome lines,
		// because --dry-run prints this table and nothing else: a disclosure
		// that appeared only after a removal would be missing from exactly the
		// output an operator inspects before authorizing one, and from the
		// dry-run listings the FR-029/FR-031 interop acceptance compares client
		// against client (spec §17.3, REQ-015).
		note += preProtocolNote(c.unprotected)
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
// the workspaces. interactive comes from [stdinIsTerminal], which is a real
// isatty(3): stdin redirected from /dev/null is a character device but not a
// terminal, and treating it as one made `rexec reclaim </dev/null` print a
// prompt nobody could answer and then exit 0 — contradicting the exit-2 promise
// in --help and docs/usage.md (M9).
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
// Removal is NOT the listing's decision replayed. Between the enumeration and
// this script a run can have started in one of the selected workspaces, and the
// old script removed whatever the client named, so a workspace that became busy
// in that window was destroyed under a live rsync. Each name is therefore
// rechecked here, under a lock that is HELD across the removal (H2):
//
//   - lease: a run wrapper holds a shared flock on the workspace's stamp file
//     for its whole lifetime (see runGroupLeaderScript in run.go), so an
//     exclusive non-blocking lock that cannot be taken proves someone is using
//     the workspace right now. The lock is taken on a spare fd rather than with
//     `flock -n -x "$stamp" true`, which released the lock the instant the `true`
//     exited and left every subsequent step racing a run that started in the
//     window — the probe answered a question about the past.
//   - age: the stamp is re-stated WHILE the lock is held (or the subtree
//     rescanned when there is no stamp) and compared against the cutoff epoch
//     the client computed from the same listing clock, so a workspace touched
//     since the listing is reported `skipped-newer` instead of removed. A stamp
//     whose mtime cannot be read or is not a plain number is `failed`, never
//     removed on a guess.
//
// FR-031 closes that exposure for a workspace carrying an exclusion object,
// and this script is one of the two exclusive removers: it acquires
// [remote.ExclusionObjectName] exclusively and non-blockingly before it touches
// anything, so a `sync` — which now holds that same object shared for its whole
// span, synchronization included — excludes this removal outright rather than
// racing it. The closure is conditional and the condition is stated wherever it
// is documented: it holds for a workspace only while every client touching that
// workspace implements FR-031, because a protocol binds only its participants.
//
// The two custodies have deliberately different durations, and reading one
// duration onto the other reopens a hole FR-031 closes:
//
//	object-bearing — the exclusive descriptor on fd 7 is retained from before
//	    the rename until the deletion of the renamed tree has completed or
//	    failed. It is NOT released at the rename: a removal is one indivisible
//	    custody, so no observer may find the object unlocked while any part of
//	    the removal is still in flight, and the descriptor stays valid on the
//	    unlinked inode once the deletion removes the object with the tree.
//	objectless — the arbitration lock on the workspaces root DIRECTORY (fd 6,
//	    read-only, nothing created for it) is retained from the final absence
//	    re-check until the rename has succeeded and is released there, the
//	    deletion following outside any hold. Holding the root across a deletion
//	    would queue every unrelated bootstrap on this worker behind it, and it
//	    buys nothing: a renamed tree can no longer be found, opened, or
//	    bootstrapped by any party.
//
// The under-lock stamp re-stat below is no longer only FR-030's freshness
// guard: it is now load-bearing as FR-031's **Eligibility re-check**, and it is
// what makes the bootstrap's publication interval safe. A creating client
// releases its exclusive hold on a freshly published object and re-acquires it
// shared, and that unlock interval is genuinely open to this remover, which
// never takes the arbitration lock for an object-bearing workspace. What closes
// it is eligibility rather than exclusion: the bootstrap refreshes the stamp
// under its exclusive hold, so a remover that does acquire the object inside the
// interval re-reads a stamp seconds old against a threshold floored at an hour,
// fails the age test by orders of magnitude, releases, and reports the workspace
// kept at exit 0. Moving the re-stat above the exclusive acquisition, or
// dropping it because "the lock already excludes everyone", reopens that
// interval.
//
// LIMITATION: two exposures remain, and neither is a bug this lock could close.
//
//	(a) Mixed fleets and objectless workspaces. A workspace carrying no usable
//	    exclusion object — one last touched by a pre-v0.6.0 client, one built by
//	    hand, or one whose object was unlinked — is dated and decided by the
//	    pre-protocol v0.5.0 rules alone: the stamp lease, the subtree scan when
//	    there is no stamp, and the age threshold, with no exclusion lock
//	    participating. That is the released behaviour rather than a regression,
//	    and the recovery is an operation that already exists, since any current
//	    -client invocation of that workspace bootstraps the object. The removal
//	    is arbitrated at the root instead, so it cannot be mid-decision when such
//	    a bootstrap lands. `reclaim` says which rule applied on that workspace's
//	    report line (see [signalUnprotectedSuffix]).
//	(b) Caller-authoritative forfeiture. The worker runs the caller's own code
//	    as the same account that owns the workspace, so a requested command can
//	    unlink the exclusion object, replace it, or overwrite its token with a
//	    different well-formed value, and the guarantee is forfeit for that
//	    workspace exactly as the file header's LOCAL-lock limitation describes.
//	    A destroyed token makes a workspace unusable, never unremovable: this
//	    remover requires no token at all, precisely so a corrupted one cannot
//	    pin the workspace on the volume — the storage exhaustion this command
//	    exists to relieve.
//
// `flock -E 75` is what separates contention from breakage (M1). Without a
// distinct conflict exit code every nonzero status — a missing flock binary, an
// unusable fd, a flock too old to understand its own options — read as "someone
// holds the lock", which reports a workspace `active`, keeps it, and exits 0:
// a broken worker would look like a busy one forever and the volume would never
// be reclaimed. Only 75 is contention (`active`); every other nonzero status,
// and a stamp that cannot even be opened, is `failed` and fails the command.
//
// The removal itself is a rename-then-delete rather than an `rm -rf` in place,
// because `rm -rf` is not atomic: a run that started midway through it would
// find a half-emptied tree that still looks like a workspace. Under the lock
// the workspace is renamed to `.reclaim-<base>.<pid>` — dot-prefixed, so it
// fails the workspace identity grammar ([workspaceNamePattern]) and no listing
// or removal can ever select it — and only then is the lock released and the
// renamed tree deleted at leisure. A run that starts after the rename finds no
// workspace, and EnsureWorkspace's `mkdir -p` builds it a fresh one that shares
// nothing with the tree being deleted; a run that started before it holds the
// shared lease and blocks the exclusive lock, so it is reported `active`. A
// rename that succeeds and a delete that then fails is `failed`: the workspace
// is gone from the operator's point of view but the space was not freed, and
// reporting success there would tell a script the volume has room it does not
// have.
//
// The leftover sweep at the top removes any `.reclaim-*` left by an invocation
// that died between the rename and the delete. Those entries are always this
// command's own — nothing else creates that name — so the sweep needs no
// ownership check; a concurrent reclaim sweeping another's grave only helps,
// since both are deleting a tree already condemned under its owner's lock. That
// is also why the removed/failed decision below is `[ ! -e "$grave" ]` after
// `rm -rf`, never `rm`'s own exit status: when two `reclaim` runs race the same
// grave (this sweep racing the owner's own delete, or two operators invoking
// reclaim at once), the loser's `rm -rf` can exit nonzero purely because the
// winner already removed the tree out from under it. Exit-status alone would
// report that race as `failed` even though the grave is gone and nothing needs
// retrying; checking existence reports the true outcome regardless of which
// invocation's `rm` actually did the work.
//
// Every deletion here -- the graves, the leftover sweep and the scratch
// namespace -- goes through [remote.RemoveTreeShellFunctions]' rexec_remove_tree
// rather than a bare `rm -rf` (bug 024). Worker content routinely holds
// directories without the owner write bit (Go's module cache is all 0555), the
// owner's `rm -rf` cannot unlink anything inside them, and a bare rm therefore
// failed on such a tree on every run forever: a grave on a read-only module
// cache sat in the workspaces root for three weeks on the worker. The repair pass
// only restores directory modes inside the tree being deleted; its containment
// reasoning and its residual are stated where it is defined.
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
// Output is NUL-framed pairs — outcome, then name — for the same reason the
// listing is (see [workspaceListScript]): the name is echoed back from the
// argument list, and a line protocol would let a planted name forge outcomes
// for its neighbours. A name skipped by the containment guard produces no pair
// at all, which the client reports as an unaccounted-for target rather than as
// a success.
//
// Requirements: a POSIX shell, GNU coreutils `stat` and `mv` (the rename must
// be atomic, which it is because the grave name is a sibling inside the same
// directory and therefore the same filesystem), GNU `find` (for -printf) and a
// util-linux `flock` new enough to accept `-E`, all part of the Debian worker
// baseline the compatibility probe validates. The embedded
// [remote.ExclusionShellFunctions] add coreutils `timeout` and `readlink` plus
// /proc/self/fd, and the embedded scratchNamespaceRemoveFunctions and
// [remote.RemoveTreeShellFunctions] add GNU `mv -T`, `chmod` and find's
// `-perm`/`-exec`; each states its own reasons, and none of them is new to this
// script's baseline.
//
// Descriptor contract, which is fixed numbers because POSIX sh has no portable
// variable-numbered redirection: fd 8 is this script's released stamp lease, fd
// 7 is the exclusion object and fd 6 the workspaces-root arbitration lock, both
// owned by the embedded acquisition rules. run.go's wrapper holds the stamp on
// fd 9. Renumbering any of them requires changing the other end.
//
// Shell semantics trap: the stamp is probed with `: >>"$stamp"` before `exec
// 8>>"$stamp"` because a redirection failure on the special builtin `exec` kills
// a non-interactive shell outright, which would abandon every remaining name in
// the argument list with no output at all — the client would then report "the
// worker reported no outcome" for workspaces it never even looked at. The same
// guard, for the same reason, appears in run.go's lease and in the root open of
// the objectless custody below.
//
// Each candidate's two custody attempts run in SUBSHELLS, which is a
// correctness requirement rather than decomposition: an expiry of the
// open-and-verify deadline exits the acquiring shell by
// [remote.ExclusionShellFunctions]' documented contract, so calling it in this
// loop's own shell would abandon every remaining name in the argument list.
// Subshell exit is also what releases fds 6 and 7 on every path that does not
// reach the deletion.
// It is assembled at package initialization rather than declared as a single
// constant only because the embedded rules carry the open-and-verify deadline
// as a number; the text is never modified afterwards.
var reclaimWorkspacesScript = `set -u
root="$1"
case "$2" in
  ''|*[!0-9]*) scratchroot="$2"; cutoff="$3"; shift 3; paired=1 ;;
  *) scratchroot="$root"; cutoff="$2"; shift 2; paired=0 ;;
esac
deadline='` + strconv.Itoa(int(remote.ExclusionOpenVerifyDeadline.Seconds())) + `'
object_name='` + remote.ExclusionObjectName + `'

` + remote.ExclusionShellFunctions + `
` + scratchNamespaceRemoveFunctions + `

# remove_locked is the object-bearing custody: the exclusion object is acquired
# exclusively and non-blockingly and fd 7 is retained across the rename AND the
# deletion. It runs in a subshell, so an expiry of the open-and-verify deadline
# -- which exits the acquiring shell by contract -- abandons this candidate
# rather than the whole argument list, and so the descriptor is released by the
# subshell's exit whatever path it takes.
#
# Exit 66 means "no usable object at the workspace path" and is the caller's
# signal to take the objectless custody instead; every classified outcome is
# printed here and exits 0.
remove_locked() {
  canonical=$(rexec_exclusion_canonical "$target" "$object") || exit 66
  rexec_exclusion_open "$object" "$canonical" "$deadline" 66 || exit 66
  flock -E 75 -n -x 7
  rc=$?
  if [ "$rc" -eq 75 ]; then
    printf 'active\0%s\0' "$base"
    exit 0
  fi
  if [ "$rc" -ne 0 ]; then
    printf 'failed\0%s\0' "$base"
    exit 0
  fi
  # No token is read and none is required: this party holds the object
  # exclusively and has no successor to convince, and requiring one would pin a
  # workspace whose token a requested command destroyed on the volume forever.
  if ! rexec_exclusion_revalidate "$object"; then
    printf 'failed\0%s\0' "$base"
    exit 0
  fi
  remove_workspace object
  exit 0
}

# remove_unprotected is the objectless custody: the arbitration lock on the
# workspaces root DIRECTORY, held from the final absence re-check through the
# rename and released there, with the deletion following outside any hold.
# Nothing is created for it and nothing is created at the object's path.
#
# Exit 67 means the re-check found a usable object after all, so the caller
# discards its earlier observation and returns to the object-bearing path.
remove_unprotected() {
  # The arbitration descriptor is opened ONCE, guarded, and retained. A
  # redirection error on the special builtin exec is fatal to the shell it runs
  # in, and an EACCES or newly absent root is the ordinary way this open fails;
  # this function runs in a subshell whose status the caller reads as a custody
  # signal, so a bare 1 would abandon the candidate with no outcome token printed
  # and the diagnostic naming "$root" would corrupt the NUL-framed stream.
  # command is XCU 2.14's exemption from that rule while fd 6 is still bound in
  # THIS shell, and the brace group is not a subshell, so the descriptor survives
  # it; the 2>/dev/null sits on the group rather than on the redirection because
  # redirections apply left to right.
  #
  # The released form probed the root in a subshell and then opened fd 6 bare,
  # which left the retained open -- the one that matters -- unguarded: a root
  # whose accessibility changed between the two opens still killed this shell
  # (2026-08-31 Codex verification, F6). The [ -d ] test stays because it
  # classifies a non-directory root, which an open would happily accept.
  if [ ! -d "$root" ] || ! { command exec 6<"$root"; } 2>/dev/null; then
    printf 'failed\0%s\0' "$base"
    exit 0
  fi
  if ! flock -x 6; then
    printf 'failed\0%s\0' "$base"
    exit 0
  fi
  # The re-check asks the same question the classification asked, not merely
  # whether an entry exists: an entry that fails containment (a symlink at the
  # object's name above all) is not an object this remover could ever hold, so
  # bouncing back to the object-bearing path on its mere presence would leave
  # the workspace unremovable -- the outcome FR-031 rejects in terms.
  # It runs in a subshell so that a rejection, and an expiry that exits the
  # acquiring shell, leave this removal's root hold intact.
  if ( rexec_exclusion_open "$object" "$(rexec_exclusion_canonical "$target" "$object")" "$deadline" 1 ) >/dev/null 2>&1; then
    exit 67
  fi
  remove_workspace root
  exit 0
}

# remove_workspace is every released FR-030 guard, unchanged and in order: the
# stamp lease probe, the under-lock stamp re-stat (or the subtree rescan when
# there is no stamp), the age recheck against the client's cutoff, the rename
# out of the identity grammar, and the [ ! -e "$grave" ] success oracle. The
# exclusion custody is added around it and never replaces any of it.
#
# $1 is the custody the caller holds and decides one thing only: when the root
# arbitration lock is released. "root" releases it at the rename, because a
# renamed tree can no longer be found, opened, or bootstrapped by anyone;
# "object" releases nothing here, because the exclusion-object hold is one
# indivisible custody that must span the deletion as well.
remove_workspace() {
  idle=
  leased=0
  if [ -f "$stamp" ]; then
    # The lease descriptor is opened once, guarded, and kept: POSIX makes a
    # redirection failure on a SPECIAL builtin -- the colon and exec alike --
    # fatal to the shell running it, and an unwritable or full workspace is the
    # ordinary way this append open fails. Here that shell drives the whole
    # candidate list, so one unwritable stamp would abandon every remaining
    # candidate with no outcome token printed for any of them, and the escaping
    # diagnostic would corrupt the NUL-framed stream this function writes.
    #
    # command is what makes the failure ordinary: XCU 2.14 exempts a special
    # builtin "preceded by command" from the fatal-redirection rule, while the
    # descriptor is still bound in THIS shell, so the candidate classifies
    # failed -- "unusable, never unremovable" (D-009). Verified live on the
    # worker's /bin/sh (dash 0.5.12) and on bash 5.2.
    #
    # The released form probed in a subshell and then opened fd 8 bare, which
    # left the retained open unguarded: a stamp replaced between the two opens
    # still killed this shell mid-list (2026-08-31 Codex re-review, F6). The
    # 2>/dev/null is on the brace group, not on the redirection, because
    # redirections apply left to right and the open's own diagnostic would
    # otherwise escape into the NUL-framed stream; a brace group is not a
    # subshell, so the descriptor survives it.
    if ! { command exec 8>>"$stamp"; } 2>/dev/null; then
      printf 'failed\0%s\0' "$base"
      return 0
    fi
    leased=1
    flock -E 75 -n -x 8
    rc=$?
    if [ "$rc" -eq 75 ]; then
      exec 8>&-
      printf 'active\0%s\0' "$base"
      return 0
    fi
    if [ "$rc" -ne 0 ]; then
      exec 8>&-
      printf 'failed\0%s\0' "$base"
      return 0
    fi
    idle=$(stat -c %Y -- "$stamp" 2>/dev/null) || idle=
  elif scan=$(find "$target" -printf '%Ts\n' 2>/dev/null); then
    idle=$(printf '%s\n' "$scan" | awk 'BEGIN {m = 0} {if ($1 + 0 > m) m = $1 + 0} END {print m}')
  fi
  case "$idle" in
    ''|*[!0-9]*)
      [ "$leased" -eq 0 ] || exec 8>&-
      printf 'failed\0%s\0' "$base"
      return 0
      ;;
  esac
  if [ "$idle" -ge "$cutoff" ]; then
    [ "$leased" -eq 0 ] || exec 8>&-
    printf 'skipped-newer\0%s\0' "$base"
    return 0
  fi
  if ! remove_scratch; then
    [ "$leased" -eq 0 ] || exec 8>&-
    [ "$1" != root ] || exec 6<&-
    printf 'failed\0%s\0' "$base"
    return 0
  fi
  grave="$root/.reclaim-$base.$$"
  if mv -- "$target" "$grave"; then
    [ "$leased" -eq 0 ] || exec 8>&-
    [ "$1" != root ] || exec 6<&-
    rexec_remove_tree "$grave" || :
    if [ ! -e "$grave" ]; then
      printf 'removed\0%s\0' "$base"
    else
      printf 'failed\0%s\0' "$base"
    fi
  else
    [ "$leased" -eq 0 ] || exec 8>&-
    [ "$1" != root ] || exec 6<&-
    printf 'failed\0%s\0' "$base"
  fi
}

# Scratch is external to the workspace rename, so it is removed before the
# custody is released. The full-identity marker is the collision fence: a
# mismatched namespace is retained and reported failed rather than adopted. The
# fence, the rename-then-delete and the success oracle all live in
# scratchNamespaceRemoveFunctions (cmd/rexec/scratch_namespace.go), shared with
# both clean scripts.
remove_scratch() {
  rexec_remove_scratch_namespace "$scratchroot" "$scratchtoken" "$base"
}

# Graves are condemned trees, so the sweep needs no custody (see the header).
# The scratch-root sweep is the only collector for a scratch grave whose
# deletion failed -- here or in a clean -- and it selects only that grave name
# (cross-file contract with scratchGravePrefix). It runs only on a scratch root
# that is a real directory: the per-candidate guard below has not run yet, and
# sweeping through a symlinked scratch root would delete outside it. With an
# unpaired argument list the scratch root IS the workspaces root, which the
# first sweep already covers.
for leftover in "$root"/.reclaim-*; do
  [ -e "$leftover" ] || continue
  rexec_remove_tree "$leftover" || :
done
if [ "$scratchroot" != "$root" ] && [ -d "$scratchroot" ] && [ ! -L "$scratchroot" ]; then
  for leftover in "$scratchroot"/` + scratchGravePrefix + `*; do
    [ -e "$leftover" ] || [ -L "$leftover" ] || continue
    rexec_remove_tree "$leftover" || :
  done
fi
while [ "$#" -gt 0 ]; do
  base="$1"
  shift
  if [ "$paired" -eq 1 ]; then
    [ "$#" -gt 0 ] || break
    scratchtoken="$1"
    shift
  else
    scratchtoken=0000000000
  fi
  case "$base" in ''|.|..|*/*) continue ;; esac
  case "$scratchtoken" in ??????????) ;; *) printf 'failed\0%s\0' "$base"; continue ;; esac
  case "$scratchtoken" in *[!0-9a-f]*) printf 'failed\0%s\0' "$base"; continue ;; esac
  if [ ! -d "$scratchroot" ] || [ -L "$scratchroot" ]; then
    printf 'failed\0%s\0' "$base"
    continue
  fi
  target="$root/$base"
  if [ ! -d "$target" ]; then
    if [ ! -e "$scratchroot/$scratchtoken" ] && [ ! -L "$scratchroot/$scratchtoken" ]; then
      printf 'absent\0%s\0' "$base"
      continue
    fi
    if ! { command exec 6<"$root"; } 2>/dev/null || ! flock -x 6; then
      exec 6<&-
      printf 'failed\0%s\0' "$base"
      continue
    fi
    # Re-check under the bootstrap arbiter, matching cleanWorkspaceScript.
    # A workspace published since the first check requires its own custody.
    if [ ! -d "$target" ]; then
      if remove_scratch; then
        printf 'absent\0%s\0' "$base"
      else
        printf 'failed\0%s\0' "$base"
      fi
      exec 6<&-
      continue
    fi
    exec 6<&-
  fi
  stamp="$target/` + remote.WorkspaceStampName + `"
  object="$target/$object_name"
  attempt=1
  while :; do
    ( remove_locked )
    rc=$?
    [ "$rc" -eq 66 ] || break
    ( remove_unprotected )
    rc=$?
    [ "$rc" -eq 67 ] || break
    # The two custodies handed the candidate back and forth, which means
    # something is creating and destroying the object under this removal. Give
    # up rather than spin: reporting failed keeps the workspace and can never be
    # read as idleness.
    attempt=$((attempt + 1))
    if [ "$attempt" -gt 3 ]; then
      printf 'failed\0%s\0' "$base"
      rc=0
      break
    fi
  done
  if [ "$rc" -ne 0 ]; then
    printf 'failed\0%s\0' "$base"
  fi
done`

// Per-name removal outcomes, exactly as reclaimWorkspacesScript prints them.
// Cross-file contract: the script's printf calls and this set are the two ends
// of one vocabulary; an outcome the client does not recognize is treated as a
// failure rather than ignored.
const (
	outcomeRemoved      = "removed"
	outcomeAbsent       = "absent"
	outcomeActive       = "active"
	outcomeSkippedNewer = "skipped-newer"
	outcomeFailed       = "failed"
)

// reclaimResult is one authorized target's fate.
type reclaimResult struct {
	name string

	// outcome is one of the tokens above, or empty when the worker reported
	// nothing for a name the client authorized.
	outcome string
}

// removed reports whether the workspace is gone: either this invocation removed
// it, or it had already disappeared between the listing and the removal.
func (r reclaimResult) removed() bool {
	return r.outcome == outcomeRemoved || r.outcome == outcomeAbsent
}

// protectedSkip reports that the worker deliberately declined to remove the
// workspace because the pre-removal recheck found it in use or freshly used.
//
// The distinction from a failure is the whole exit-status policy: these two
// outcomes are the safety mechanism doing its job, so they are reported and the
// command still succeeds. The unknown-outcome case is deliberately absent —
// only a token this client recognizes as protective may suppress a failure, so
// a worker running a drifted script cannot silence one.
func (r reclaimResult) protectedSkip() bool {
	return r.outcome == outcomeActive || r.outcome == outcomeSkippedNewer
}

// explain renders the outcome for the operator. Every non-removal is explained,
// because "reclaimed 3 of 5" without the two reasons is exactly the report that
// makes an operator rerun the command instead of looking at the workspace.
func (r reclaimResult) explain() string {
	switch r.outcome {
	case outcomeAbsent:
		return fmt.Sprintf("%s: already gone", r.name)
	case outcomeActive:
		return fmt.Sprintf("%s: in use by a run on the worker, kept", r.name)
	case outcomeSkippedNewer:
		return fmt.Sprintf("%s: used again since the listing, kept", r.name)
	case outcomeFailed:
		return fmt.Sprintf("%s: the worker could not remove it", r.name)
	case "":
		return fmt.Sprintf("%s: the worker reported no outcome", r.name)
	default:
		return fmt.Sprintf("%s: unrecognized worker outcome %q", r.name, r.outcome)
	}
}

// preProtocolNote annotates a per-workspace outcome line with the rule that
// decided it, for a workspace the worker listed as carrying no exclusion object
// (REQ-015: "`reclaim` shall say so on that workspace's report line").
//
// It is appended to both report paths — [writeReclaimReport]'s candidate rows
// and the per-workspace outcome lines — because `--dry-run` prints the table
// alone, so a note carried only by the outcome lines would be absent from the
// output an operator reads before authorizing a removal and from the dry-run
// listings the interop acceptance compares (spec §17.3).
//
// Cross-file contract: appending it means a table row no longer ends in its
// workspace name, so `reclaimReportRow` in cmd/rexec/reclaim_reference_test.go
// — which identifies a row by that trailing field, to tell one workspace's row
// from a line merely mentioning it — cuts a trailing "  (" annotation off the
// line first. Any further annotation must keep that two-space-parenthesis
// shape, or that reader silently stops finding rows.
//
// The flag comes from the listing pass and is therefore advisory: the removal
// script re-classifies the object under its own custody, so a workspace that
// acquired an object in between is removed under that object's exclusive hold
// whatever this line says. What the operator needs from it is which regime the
// workspace was in, not a claim about an instant.
func preProtocolNote(unprotected bool) string {
	if !unprotected {
		return ""
	}
	return "  (no exclusion object: the pre-v0.6.0 stamp and age rules alone decide it)"
}

// reclaimCutoff is the epoch a workspace must be older than to stay removable.
//
// It is derived from the listing's own worker clock rather than from a fresh
// one, so the recheck on the worker applies exactly the boundary
// [selectReclaimCandidates] applied to the report the operator approved: a
// workspace is removable when its mtime is strictly below the cutoff, which is
// the same "idle longer than the threshold" test seen from the other side
// (L10).
func reclaimCutoff(now int64, threshold time.Duration) int64 {
	return now - int64(threshold/time.Second)
}

// selectedReclaimStatus reports why an exact selector will not enter the
// removal batch. A dropped listing record cannot prove absence, even when its
// name is unsafe to echo; global unreadability therefore keeps an otherwise
// missing selector uncertain rather than declaring it absent.
func selectedReclaimStatus(listing workspaceListing, name, current string, threshold time.Duration, ageText string) string {
	if name == current {
		return fmt.Sprintf("%s: retained (current workspace)", name)
	}
	if slices.Contains(listing.unmeasured, name) {
		return fmt.Sprintf("%s: retained (worker could not measure it)", name)
	}
	if listing.unreadableNames[name] {
		return fmt.Sprintf("%s: retained (worker reported an unreadable record)", name)
	}
	for _, row := range listing.rows {
		if row.name != name {
			continue
		}
		if time.Duration(listing.now-row.idleEpoch)*time.Second <= threshold {
			return fmt.Sprintf("%s: retained (not idle longer than %s)", name, ageText)
		}
		return ""
	}
	if listing.unreadable > 0 {
		return fmt.Sprintf("%s: retained (worker listing is unreadable; absence cannot be confirmed)", name)
	}
	return fmt.Sprintf("%s: absent", name)
}

// reclaimWorkspaces removes each named workspace and its matching compact
// scratch namespace, then reports every fate in authorization order.
//
// Each name is validated against the reported root locally before any command
// exists — against the workspace identity grammar and then the containment
// helper the clean path removes with — so a name that could not be a contained
// child never reaches the script's own guard. The checks are redundant on
// purpose: this is the one command that deletes state belonging to checkouts it
// cannot see.
//
// Every authorized name gets a result even when the worker reported nothing for
// it, because a silent omission and a success are indistinguishable to a caller
// that only counts removals — which is how a partial failure used to exit 0
// (M8).
func (rc *runContext) reclaimWorkspaces(ctx context.Context, l worker.Layout, names []string, cutoff int64) ([]reclaimResult, error) {
	if len(names) == 0 {
		return nil, nil
	}
	argv := make([]string, 0, len(names)*2+7)
	argv = append(argv, "sh", "-c", reclaimWorkspacesScript, "rexec-reclaim-workspaces",
		l.Workspaces, l.Scratch, strconv.FormatInt(cutoff, 10))
	for _, name := range names {
		// Identity first, containment second. ValidateUnderRoot alone accepts a
		// nested relative path ("a/b") because it does resolve inside the root,
		// but the script's own guard skips any name carrying a slash — so a
		// nested name would be silently dropped instead of removed. Refusing it
		// here keeps the two boundaries agreeing on what a workspace name is.
		if !validWorkspaceName(name) {
			return nil, fmt.Errorf("refusing to remove workspace %q: not a workspace identity", name)
		}
		if _, err := safety.ValidateUnderRoot(l.Workspaces, name); err != nil {
			return nil, fmt.Errorf("refusing to remove workspace %q: %w", name, err)
		}
		scratch, err := l.ScratchWorkspacePath(name)
		if err != nil {
			return nil, fmt.Errorf("refusing scratch namespace for workspace %q: %w", name, err)
		}
		argv = append(argv, name, path.Base(scratch))
	}
	out, err := rc.control(ctx, "reclaim-workspaces", argv)
	if err != nil {
		return nil, err
	}
	return matchReclaimOutcomes(names, out), nil
}

// matchReclaimOutcomes pairs each authorized name with the outcome the worker
// reported for it.
//
// Outcomes are looked up by name rather than by position: the script skips a
// name its containment guard rejects, so positions do not necessarily line up,
// and an outcome for a name that was never authorized is discarded instead of
// being allowed to stand in for one that was.
// A stream that does not divide into whole pairs is discarded entirely rather
// than read as far as it goes: a shift of one field swaps outcomes onto the
// wrong names, and "removed" reported for the wrong workspace is a false
// success. Every name then reports no outcome, which is a failure.
func matchReclaimOutcomes(names []string, out string) []reclaimResult {
	fields := strings.Split(out, "\x00")
	if len(fields) > 0 && fields[len(fields)-1] == "" {
		fields = fields[:len(fields)-1]
	}
	reported := make(map[string]string, len(names))
	if len(fields)%2 == 0 {
		for i := 0; i < len(fields); i += 2 {
			reported[fields[i+1]] = fields[i]
		}
	}
	results := make([]reclaimResult, 0, len(names))
	for _, name := range names {
		results = append(results, reclaimResult{name: name, outcome: reported[name]})
	}
	return results
}

// cmdReclaimTarget implements `rexec reclaim`: report every workspace idle
// longer than the threshold, and remove the ones this invocation is not using.
//
// Ordering matters. The report is printed before any confirmation and before
// any removal, so `--dry-run`, a declined prompt and a completed reclamation
// all show the operator the same table; and the threshold is parsed before the
// worker is contacted, so a mistyped duration costs no SSH connection.
func cmdReclaimTarget(ctx context.Context, inv targetInvocation) (int, error) {
	return runManaged(ctx, inv, runlog.ModeReclaim, func(ctx context.Context, rc *runContext, rec *runRecorder) (int, error) {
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
		if len(inv.opts.reclaimWorkspaces) > 0 {
			selected := make(map[string]bool, len(inv.opts.reclaimWorkspaces))
			for _, name := range inv.opts.reclaimWorkspaces {
				selected[name] = true
			}
			filtered := candidates[:0]
			for _, candidate := range candidates {
				if selected[candidate.name] {
					filtered = append(filtered, candidate)
				}
			}
			candidates = filtered
			for _, name := range inv.opts.reclaimWorkspaces {
				if status := selectedReclaimStatus(listing, name, rc.workspaceID, threshold, inv.opts.reclaimOlderThan); status != "" {
					fmt.Println(status)
				}
			}
			keptRows := listing.rows[:0]
			for _, row := range listing.rows {
				if selected[row.name] {
					keptRows = append(keptRows, row)
				}
			}
			listing.rows = keptRows
			keptNames := listing.unmeasured[:0]
			for _, name := range listing.unmeasured {
				if selected[name] {
					keptNames = append(keptNames, name)
				}
			}
			listing.unmeasured = keptNames
		}
		writeReclaimReport(os.Stdout, rc.root.Remote.Host, listing, candidates, inv.opts.reclaimOlderThan)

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
		results, err := rc.reclaimWorkspaces(ctx, view.compat.Layout, names,
			reclaimCutoff(listing.now, threshold))
		if err != nil {
			return rc.fail(rec, reasonWorkerUnavailable, err)
		}

		unprotected := make(map[string]bool, len(removable))
		for _, c := range removable {
			unprotected[c.name] = c.unprotected
		}
		removed := 0
		var failures []string
		for _, r := range results {
			note := preProtocolNote(unprotected[r.name])
			if r.outcome == outcomeRemoved {
				removed++
				fmt.Printf("removed %s:%s%s\n", rc.root.Remote.Host,
					path.Join(view.compat.Layout.Workspaces, r.name), note)
				continue
			}
			if r.removed() {
				removed++
			} else if !r.protectedSkip() {
				failures = append(failures, r.name)
			}
			fmt.Println(r.explain() + note)
		}
		fmt.Printf("reclaimed %d of %d workspace(s)\n", removed, len(removable))

		// Only a removal that was attempted and did not happen is a failure. The
		// two protective skips are the command working correctly — the worker
		// found the workspace busy or freshly used and declined — so they are
		// reported and left at exit 0; making them fail would mean a scheduled
		// reclaim goes red whenever anyone happens to be running something.
		//
		// A `failed` outcome, an outcome word this client does not know, and a
		// name the worker said nothing about are all "the workspace should be
		// gone and may not be": exiting 0 there tells a script the volume was
		// freed when it was not (M8).
		//
		// Cross-file contract: the status matches the one cmdCleanTarget returns
		// when a RemoveUnderRoot removal fails, because both are the same event
		// — the worker could not remove state rexec told it to remove — and two
		// different statuses for it would make the pair unscriptable. Change one
		// end and the other must move with it.
		if len(failures) > 0 {
			return rc.fail(rec, reasonWorkerUnavailable, fmt.Errorf(
				"%d of %d workspace(s) could not be removed: %s",
				len(failures), len(removable), strings.Join(failures, " ")))
		}
		return 0, nil
	})
}
