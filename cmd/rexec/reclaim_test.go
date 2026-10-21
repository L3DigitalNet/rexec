package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/L3DigitalNet/rexec/internal/remote"
	"github.com/L3DigitalNet/rexec/internal/runlog"
	"github.com/L3DigitalNet/rexec/internal/worker"
)

func TestCleanupScratchRechecksAbsentWorkspaceAfterArbitration(t *testing.T) {
	requireCustodyTooling(t)
	for _, removal := range []string{"clean", "reclaim"} {
		t.Run(removal, func(t *testing.T) {
			root, scratchRoot := t.TempDir(), t.TempDir()
			const name, token = "ws-bootstrap", "0123456789"
			scratch := filepath.Join(scratchRoot, token)
			if err := os.Mkdir(scratch, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(scratch, worker.ScratchOwnerFileName), []byte(name+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			pause := newGate(t)
			flock, err := exec.LookPath("flock")
			if err != nil {
				t.Fatal(err)
			}
			// Pause after the initial absence observation, before the root hold.
			// A bootstrap can legitimately publish a live workspace in this gap.
			stub := writeStub(t, "flock", "#!/bin/sh\nif [ \"$1\" = -x ] && [ \"$2\" = 6 ]; then\n"+pause.boundedShell()+"fi\nexec "+shellQuote(flock)+" \"$@\"\n")
			script := cleanWorkspaceScript
			args := []string{root, name, scratchRoot, token}
			if removal == "reclaim" {
				script = reclaimWorkspacesScript
				args = []string{root, scratchRoot, reclaimCutoff1h(), name, token}
			}
			_, done := startShell(t, script, "cleanup-race", stub, args...)
			pause.await(t)
			dir := stageExclusionWorkspace(t, root, name, []byte(validExclusionToken+"\n"))
			holdFlock(t, filepath.Join(dir, remote.ExclusionObjectName), syscall.LOCK_SH)
			pause.release(t)
			out := awaitScript(t, done, removal)
			got := strings.TrimSpace(out)
			if removal == "reclaim" {
				got = reclaimOutcome(t, out, name)
			}
			if got != outcomeActive {
				t.Errorf("%s after bootstrap = %q, want %q", removal, got, outcomeActive)
			}
			mustExist(t, scratch, "cleanup removed scratch belonging to the newly active workspace")
			mustExist(t, dir, "cleanup removed the newly active workspace")
		})
	}
}

// isUsageError reports whether err is the class that exits with the usage
// status. The reclaim threshold and the unattended-confirmation refusal both
// promise that status, and a plain error would exit 21 instead.
func isUsageError(err error) bool {
	var ue *usageError
	return errors.As(err, &ue)
}

// testLayout is a worker layout whose only load-bearing field is the
// workspaces root the containment check resolves against.
func testLayout() worker.Layout {
	return worker.Layout{Workspaces: "/srv/rexec/workspaces"}
}

// The `d` suffix and the one-hour floor are the two parts of the threshold
// grammar a caller can get wrong destructively: "14" silently meaning
// nanoseconds, or a minutes-scale threshold that would reclaim a workspace its
// owner is between runs on.
func TestParseReclaimAge(t *testing.T) {
	t.Parallel()

	cases := []struct {
		in   string
		want time.Duration
	}{
		{"14d", 14 * 24 * time.Hour},
		{" 30d ", 30 * 24 * time.Hour},
		{"0.5d", 12 * time.Hour},
		{"36h", 36 * time.Hour},
		{"1h", time.Hour},
		{"90m", 90 * time.Minute},
	}
	for _, c := range cases {
		got, err := parseReclaimAge(c.in)
		if err != nil {
			t.Errorf("parseReclaimAge(%q): %v", c.in, err)
			continue
		}
		if got != c.want {
			t.Errorf("parseReclaimAge(%q) = %s, want %s", c.in, got, c.want)
		}
	}

	for _, bad := range []string{"", "  ", "14", "0d", "59m", "-3d", "d", "1w", "abcd", "1e400d"} {
		if got, err := parseReclaimAge(bad); err == nil {
			t.Errorf("parseReclaimAge(%q) = %s, want a usage error", bad, got)
		} else if !isUsageError(err) {
			t.Errorf("parseReclaimAge(%q) error %v is not a usage error", bad, err)
		}
	}
}

// nulRecords frames fields the way the listing script does: every field NUL
// terminated, records implied by position.
func nulRecords(fields ...string) string {
	var b strings.Builder
	for _, f := range fields {
		b.WriteString(f)
		b.WriteByte(0)
	}
	return b.String()
}

func TestParseWorkspaceListing(t *testing.T) {
	t.Parallel()

	out := nulRecords(
		"#now", "1000000", "", "",
		"alpha", "2048", "990000", "stamp",
		"beta", "512", "900000", "subtree",
		// Records a wrong or hostile worker could produce. None may become a
		// removal candidate: a traversal name, a name carrying the framing of
		// the old line/TAB protocol, an unknown signal word, and a size that
		// is not a number — which must drop the record rather than coerce to
		// the "idle since 1970" zero the old parser produced.
		"../escape", "1", "1", "stamp",
		"aaa\nvictim\t1\t0\tstamp\nzzz", "1", "1", "stamp",
		"delta", "1", "1", "guessed",
		"epsilon", "not-a-number", "990000", "stamp",
		// An unmeasurable workspace is reported, never selected.
		"zeta", "", "", "unmeasured",
	)

	listing, err := parseWorkspaceListing(out)
	if err != nil {
		t.Fatalf("parseWorkspaceListing: %v", err)
	}
	if listing.now != 1000000 {
		t.Errorf("now = %d, want 1000000", listing.now)
	}
	if len(listing.rows) != 2 {
		t.Fatalf("rows = %+v, want exactly alpha and beta", listing.rows)
	}
	if listing.rows[0] != (workspaceRow{name: "alpha", kiB: 2048, idleEpoch: 990000, signal: signalStamp}) {
		t.Errorf("first row = %+v", listing.rows[0])
	}
	if listing.rows[1].signal != signalSubtree {
		t.Errorf("second row signal = %q, want %q", listing.rows[1].signal, signalSubtree)
	}
	if len(listing.unmeasured) != 1 || listing.unmeasured[0] != "zeta" {
		t.Errorf("unmeasured = %v, want [zeta]", listing.unmeasured)
	}
	if listing.unreadable != 4 {
		t.Errorf("unreadable = %d, want 4 (escape, forged name, unknown signal, bad number)", listing.unreadable)
	}
}

// The forgery H1 describes: a directory whose *name* carries the old protocol's
// separators plus a complete row for an innocent sibling. Under NUL framing the
// whole name stays one field, so the sibling it names is never selected, and the
// name itself is refused by the identity grammar.
func TestParseWorkspaceListingRefusesForgedRows(t *testing.T) {
	t.Parallel()

	listing, err := parseWorkspaceListing(nulRecords(
		"#now", "1000000", "", "",
		"aaa\nvictim\t1\t0\tstamp\nzzz", "4", "999999", "stamp",
		"victim", "4", "999999", "stamp",
	))
	if err != nil {
		t.Fatalf("parseWorkspaceListing: %v", err)
	}
	if len(listing.rows) != 1 || listing.rows[0].name != "victim" {
		t.Fatalf("rows = %+v, want only the real victim row", listing.rows)
	}
	if listing.rows[0].idleEpoch != 999999 {
		t.Errorf("victim was dated %d, want its own 999999 rather than a forged epoch", listing.rows[0].idleEpoch)
	}
	if listing.unreadable != 1 {
		t.Errorf("unreadable = %d, want the hostile name counted once", listing.unreadable)
	}
}

// A repeated name can only come from a forged listing, and there is no way to
// tell the forgery from the original — so neither copy is trusted.
func TestParseWorkspaceListingDropsDuplicateNames(t *testing.T) {
	t.Parallel()

	listing, err := parseWorkspaceListing(nulRecords(
		"#now", "1000000", "", "",
		"alpha", "1", "999999", "stamp",
		"dup", "1", "999999", "stamp",
		"dup", "1", "1", "stamp",
		"other", "1", "1", "unmeasured",
		"other", "1", "1", "unmeasured",
	))
	if err != nil {
		t.Fatalf("parseWorkspaceListing: %v", err)
	}
	if len(listing.rows) != 1 || listing.rows[0].name != "alpha" {
		t.Fatalf("rows = %+v, want only alpha", listing.rows)
	}
	if len(listing.unmeasured) != 0 {
		t.Errorf("unmeasured = %v, want the duplicated name dropped as well", listing.unmeasured)
	}
}

// An empty workspaces root is a legitimate answer and must not be an error; a
// listing with rows but no clock is, because every threshold decision depends
// on that clock. Broken framing is refused outright: a stream that does not
// divide into whole records may have shifted a name into a number's column.
func TestParseWorkspaceListingClockAndFramingRequirements(t *testing.T) {
	t.Parallel()

	empty, err := parseWorkspaceListing("")
	if err != nil || len(empty.rows) != 0 {
		t.Errorf("parseWorkspaceListing(\"\") = %+v, %v; want an empty listing and no error", empty, err)
	}
	if _, err := parseWorkspaceListing(nulRecords("alpha", "1", "1", "stamp")); err == nil {
		t.Error("parseWorkspaceListing without a clock record succeeded, want an error")
	}
	if _, err := parseWorkspaceListing(nulRecords("#now", "1000000", "", "", "alpha", "1", "1")); err == nil {
		t.Error("parseWorkspaceListing accepted a truncated record, want a framing error")
	}
}

func TestSelectReclaimCandidates(t *testing.T) {
	t.Parallel()

	const now = 1_000_000
	hour := int64(3600)
	listing := workspaceListing{
		now: now,
		rows: []workspaceRow{
			{name: "fresh", kiB: 10, idleEpoch: now - 2*hour, signal: signalStamp},
			// Exactly at the threshold has not been idle *longer than* it,
			// which is what every line of help and usage promises (L10).
			{name: "boundary", kiB: 60, idleEpoch: now - 24*hour, signal: signalStamp},
			{name: "old", kiB: 20, idleEpoch: now - 100*hour, signal: signalStamp},
			{name: "oldest", kiB: 30, idleEpoch: now - 500*hour, signal: signalSubtree},
			{name: "mine", kiB: 40, idleEpoch: now - 50*hour, signal: signalStamp},
			// A stamp in the future is what a corrected worker clock leaves
			// behind; its negative age must never select it.
			{name: "future", kiB: 50, idleEpoch: now + 100*hour, signal: signalStamp},
		},
	}

	got := selectReclaimCandidates(listing, 24*time.Hour, "mine")
	var names []string
	for _, c := range got {
		names = append(names, c.name)
	}
	want := []string{"oldest", "old", "mine"}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Fatalf("candidates = %v, want %v (oldest first, boundary excluded)", names, want)
	}
	if !got[2].current {
		t.Error("this invocation's own workspace was not marked current")
	}

	removable := removableCandidates(got)
	if len(removable) != 2 || removable[0].name != "oldest" || removable[1].name != "old" {
		t.Fatalf("removable = %+v, want oldest and old only", removable)
	}
	if total := totalKiB(removable); total != 50 {
		t.Errorf("totalKiB(removable) = %d, want 50", total)
	}
}

// The report is the operator's whole account of what the threshold selected, so
// the excluded current workspace must appear in it, annotated.
func TestWriteReclaimReportAnnotatesTheCurrentWorkspace(t *testing.T) {
	t.Parallel()

	candidates := []reclaimCandidate{
		{workspaceRow: workspaceRow{name: "oldest", kiB: 2 * 1024 * 1024, signal: signalSubtree}, idle: 480 * time.Hour},
		{workspaceRow: workspaceRow{name: "mine", kiB: 1024, signal: signalStamp}, idle: 48 * time.Hour, current: true},
	}
	listing := workspaceListing{unmeasured: []string{"unreadable-ws"}, unreadable: 2}
	var b strings.Builder
	writeReclaimReport(&b, "worker", listing, candidates, "14d")
	out := b.String()

	for _, want := range []string{
		"oldest", "20d 0h", "2.0 GiB", "subtree", "mine", "never removed", "1 removable",
		// Space the command cannot free is still space the operator is looking
		// for, so the skips are part of the account (H3).
		"could not measure", "unreadable-ws", "2 unreadable",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("report does not contain %q:\n%s", want, out)
		}
	}

	var empty strings.Builder
	writeReclaimReport(&empty, "worker", workspaceListing{}, nil, "14d")
	if !strings.Contains(empty.String(), "no workspace on worker") {
		t.Errorf("empty report = %q", empty.String())
	}
}

// A pipe or CI job with no --yes must be refused, not silently treated as
// consent: this is the command's only defence against an unattended caller
// deleting state belonging to checkouts it cannot see.
func TestConfirmReclaim(t *testing.T) {
	t.Parallel()

	var out strings.Builder
	ok, err := confirmReclaim(false, false, strings.NewReader(""), &out, 3, 1024)
	if ok || err == nil {
		t.Fatalf("non-interactive without --yes: ok = %v, err = %v; want refusal", ok, err)
	}
	if !isUsageError(err) {
		t.Errorf("refusal %v is not a usage error", err)
	}
	if !strings.Contains(err.Error(), "--yes") {
		t.Errorf("refusal does not name --yes: %v", err)
	}

	if ok, err := confirmReclaim(true, false, strings.NewReader(""), &out, 3, 1024); !ok || err != nil {
		t.Errorf("--yes: ok = %v, err = %v; want approval", ok, err)
	}

	for answer, want := range map[string]bool{"y\n": true, "Y\n": true, "yes\n": true, "n\n": false, "\n": false, "": false, "maybe\n": false} {
		var prompt strings.Builder
		got, err := confirmReclaim(false, true, strings.NewReader(answer), &prompt, 2, 2048)
		if err != nil {
			t.Errorf("confirmReclaim(%q): %v", answer, err)
			continue
		}
		if got != want {
			t.Errorf("confirmReclaim(%q) = %v, want %v", answer, got, want)
		}
		if !strings.Contains(prompt.String(), "Remove 2 workspaces") {
			t.Errorf("prompt = %q", prompt.String())
		}
	}
}

// The listing and removal scripts are the two ends of the containment contract,
// and both are compiled text rather than assembled per invocation. Pin the
// guards that keep a removal inside the workspaces root and the stamp name the
// listing shares with internal/remote.
func TestReclaimScriptsPinTheirGuards(t *testing.T) {
	t.Parallel()

	if !strings.Contains(reclaimWorkspacesScript, `case "$base" in ''|.|..|*/*) continue ;; esac`) {
		t.Error("the removal script no longer rejects empty, dot and slash-bearing names")
	}
	if !strings.Contains(reclaimWorkspacesScript, `grave="$root/.reclaim-$base.$$"`) || !strings.Contains(reclaimWorkspacesScript, `target="$root/$base"`) {
		t.Error("the removal script no longer builds its target and grave from the reported root plus one base name")
	}
	// The pre-removal recheck is the whole of H2: without a lock HELD across the
	// rename a run that started after the listing loses its workspace mid-rsync,
	// and without the re-stat a workspace touched in that window is removed
	// anyway. `flock -n -x "$stamp" true` — the version this replaced — released
	// the lock before any of that ran.
	if !strings.Contains(reclaimWorkspacesScript, `exec 8>>"$stamp"`) ||
		!strings.Contains(reclaimWorkspacesScript, "flock -E 75 -n -x 8") {
		t.Error("the removal script no longer holds the workspace lease on its own fd with a distinct conflict code")
	}
	if strings.Contains(reclaimWorkspacesScript, `flock -n -x "$stamp" true`) {
		t.Error("the removal script is back to a lock it releases before it acts on the answer (H2)")
	}
	// Rename first, delete after: an in-place `rm -rf` leaves a half-emptied tree
	// that a starting run would still adopt as its workspace.
	if !strings.Contains(reclaimWorkspacesScript, `mv -- "$target" "$grave"`) ||
		!strings.Contains(reclaimWorkspacesScript, `rexec_remove_tree "$grave"`) {
		t.Error("the removal script no longer renames the workspace aside before deleting it")
	}
	if strings.Contains(reclaimWorkspacesScript, `rm -rf -- "$target"`) {
		t.Error("the removal script deletes the live workspace path in place again")
	}
	if !strings.Contains(reclaimWorkspacesScript, `for leftover in "$root"/.reclaim-*`) {
		t.Error("the removal script no longer sweeps graves left by an interrupted run")
	}
	if !strings.Contains(reclaimWorkspacesScript, `[ "$idle" -ge "$cutoff" ]`) {
		t.Error("the removal script no longer rechecks the age against the cutoff before removing")
	}
	if strings.Contains(workspaceListScript, "rm ") || strings.Contains(workspaceListScript, "mkdir") {
		t.Error("the listing script must stay read-only")
	}
	for _, script := range []string{workspaceListScript, reclaimWorkspacesScript} {
		if !strings.Contains(script, "/"+remote.WorkspaceStampName+`"`) {
			t.Errorf("a reclaim script no longer reads the stamp internal/remote writes:\n%s", script)
		}
	}
	// Both protocols must stay NUL framed: a line-oriented one lets a directory
	// name forge records (H1).
	if strings.Contains(workspaceListScript, `\n' "$base"`) || !strings.Contains(workspaceListScript, `\0%s\0' "$base"`) {
		t.Error("the listing script no longer NUL-frames its records")
	}
	if !strings.Contains(reclaimWorkspacesScript, `\0%s\0' "$base"`) {
		t.Error("the removal script no longer NUL-frames its outcomes")
	}
}

// The outcome vocabulary is shared between the removal script's printf calls
// and the client's classification, and a token that drifts on one side must not
// read as a success on the other.
func TestReclaimOutcomeClassification(t *testing.T) {
	t.Parallel()

	for _, token := range []string{outcomeRemoved, outcomeAbsent, outcomeActive, outcomeSkippedNewer, outcomeFailed} {
		if !strings.Contains(reclaimWorkspacesScript, "'"+token+`\0%s\0'`) {
			t.Errorf("the removal script never prints the %q outcome the client expects", token)
		}
	}
	// gone drives the "reclaimed N of M" count; skip decides whether the
	// outcome may leave the exit status at 0. An outcome that is neither must
	// fail, which is why the unknown and empty tokens are pinned here: a worker
	// running a drifted script must not be able to silence a failure.
	for outcome, want := range map[string]struct{ gone, skip bool }{
		outcomeRemoved:      {gone: true},
		outcomeAbsent:       {gone: true},
		outcomeActive:       {skip: true},
		outcomeSkippedNewer: {skip: true},
		outcomeFailed:       {},
		"":                  {},
		"something-new":     {},
	} {
		r := reclaimResult{name: "ws", outcome: outcome}
		if got := r.removed(); got != want.gone {
			t.Errorf("reclaimResult{%q}.removed() = %v, want %v", outcome, got, want.gone)
		}
		if got := r.protectedSkip(); got != want.skip {
			t.Errorf("reclaimResult{%q}.protectedSkip() = %v, want %v", outcome, got, want.skip)
		}
		if !strings.Contains(r.explain(), "ws") {
			t.Errorf("explain(%q) does not name the workspace: %q", outcome, r.explain())
		}
	}
}

// A stubbed rm that deletes its target and then exits 1 pins the Codex round-3
// fix: reclaimWorkspacesScript must decide removed-vs-failed from the grave's
// existence after `rm -rf`, never from rm's own exit status, because two
// concurrent reclaim runs racing the same grave (this sweep racing the owner's
// delete, or two operators invoking reclaim at once) can make the loser's `rm`
// report nonzero purely because the winner already removed the tree.
//
// The staged workspace has no stamp file, so the run takes the subtree-scan
// branch and never touches flock — the fixture isolates the grave-existence
// decision from the separate lease mechanism TestReclaimScriptsPinTheirGuards
// already covers.
func TestReclaimWorkspacesScriptReportsRemovedWhenGraveIsGoneDespiteRMFailure(t *testing.T) {
	t.Parallel()
	requireShellTooling(t)

	root := t.TempDir()
	ws := filepath.Join(root, "ws-a")
	if err := os.MkdirAll(ws, 0o750); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(filepath.Join(ws, "file"), []byte("x"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	// Comfortably before the cutoff below, so the subtree-mtime idle check
	// selects this workspace for removal without depending on wall-clock timing
	// at test run time.
	old := time.Now().Add(-24 * time.Hour)
	if err := os.Chtimes(ws, old, old); err != nil {
		t.Fatalf("Chtimes: %v", err)
	}
	if err := os.Chtimes(filepath.Join(ws, "file"), old, old); err != nil {
		t.Fatalf("Chtimes: %v", err)
	}

	stubDir := t.TempDir()
	// The stub really deletes what it is asked to remove — so the grave is
	// genuinely gone — and then exits 1, exactly as a `rm` racing a concurrent
	// deleter of the same path can (e.g. ENOENT on a component it already won).
	realRM, err := exec.LookPath("rm")
	if err != nil {
		t.Fatalf("LookPath(rm): %v", err)
	}
	stub := "#!/bin/sh\n" + shellQuote(realRM) + ` "$@"` + "\nexit 1\n"
	stubPath := filepath.Join(stubDir, "rm")
	if err := os.WriteFile(stubPath, []byte(stub), 0o700); err != nil { // #nosec G306 -- the stub must be executable by the test's own user.
		t.Fatalf("WriteFile stub rm: %v", err)
	}

	cutoff := time.Now().Add(-time.Hour).Unix()
	cmd := exec.Command("sh", "-c", reclaimWorkspacesScript, "reclaim-test", root, strconv.FormatInt(cutoff, 10), "ws-a") // #nosec G204 -- fixed script under test, fixture-controlled args.
	cmd.Env = append(os.Environ(), "PATH="+stubDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	out, err := cmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			t.Fatalf("script exited %v, stderr: %s", err, exitErr.Stderr)
		}
		t.Fatalf("run script: %v", err)
	}

	fields := strings.Split(string(out), "\x00")
	// printf NUL-frames outcome,name pairs and ends on a trailing empty field.
	if len(fields) < 2 || fields[0] != outcomeRemoved || fields[1] != "ws-a" {
		t.Fatalf("script output = %q, want %q then %q first", fields, outcomeRemoved, "ws-a")
	}
	if _, statErr := os.Stat(filepath.Join(root, ".reclaim-ws-a")); statErr == nil {
		t.Error("a grave named without its pid suffix should not exist; check the fixture's assumptions")
	}
}

// requireShellTooling skips a script-execution test on a host missing the
// GNU/util-linux tools reclaimWorkspacesScript itself requires (see its own
// Requirements comment) — this test exercises the script directly with sh
// rather than through the worker baseline probe.
func requireShellTooling(t *testing.T) {
	t.Helper()
	for _, name := range []string{"sh", "rm", "mv", "find", "stat"} {
		if _, err := exec.LookPath(name); err != nil {
			t.Skipf("%s not on PATH: %v", name, err)
		}
	}
}

// shellQuote wraps a path in single quotes for interpolation into a generated
// shell script, escaping any embedded single quote the POSIX way.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// Outcomes are paired with names by name, not position, and an authorized name
// the worker said nothing about must not read as removed (M8).
func TestMatchReclaimOutcomes(t *testing.T) {
	t.Parallel()

	names := []string{"a", "b", "c"}
	got := matchReclaimOutcomes(names, nulRecords("removed", "a", "active", "c", "removed", "unauthorized"))
	want := map[string]string{"a": outcomeRemoved, "b": "", "c": outcomeActive}
	if len(got) != len(names) {
		t.Fatalf("results = %+v, want one per authorized name", got)
	}
	for _, r := range got {
		if r.outcome != want[r.name] {
			t.Errorf("%s outcome = %q, want %q", r.name, r.outcome, want[r.name])
		}
	}

	// Broken framing shifts outcomes onto the wrong names, so the whole
	// response is discarded rather than partly believed.
	for _, r := range matchReclaimOutcomes(names, nulRecords("removed", "a", "active")) {
		if r.outcome != "" {
			t.Errorf("%s outcome = %q, want nothing from a malformed response", r.name, r.outcome)
		}
	}
}

// The recheck boundary on the worker must be the same boundary the report used,
// or a workspace could be listed as a candidate and then refused, or worse,
// removed after being reported as not idle enough.
func TestReclaimCutoffMatchesSelection(t *testing.T) {
	t.Parallel()

	const now = 1_000_000
	threshold := 24 * time.Hour
	cutoff := reclaimCutoff(now, threshold)

	for _, epoch := range []int64{now - 24*3600, now - 24*3600 - 1} {
		selected := len(selectReclaimCandidates(
			workspaceListing{now: now, rows: []workspaceRow{{name: "ws", idleEpoch: epoch, signal: signalStamp}}},
			threshold, "")) == 1
		if removable := epoch < cutoff; removable != selected {
			t.Errorf("epoch %d: selection = %v but the worker recheck would remove = %v", epoch, selected, removable)
		}
	}
}

// Client-side containment is the first of the two boundaries: a name that could
// not be a contained child must be refused before any command string exists.
func TestReclaimWorkspacesRejectsUncontainedNames(t *testing.T) {
	t.Parallel()

	rc := &runContext{}
	for _, bad := range []string{"..", "../elsewhere", "/etc", "a/b", "aaa\nvictim", "with space", ".hidden"} {
		if _, err := rc.reclaimWorkspaces(t.Context(), testLayout(), []string{bad}, 0); err == nil {
			t.Errorf("reclaimWorkspaces(%q) succeeded, want a containment refusal", bad)
		} else if !strings.Contains(err.Error(), "refusing to remove workspace") {
			t.Errorf("reclaimWorkspaces(%q) error = %v", bad, err)
		}
	}

	// An empty name list makes no connection at all, which is what lets the
	// nil-client receiver above prove the refusal happened before any I/O.
	if got, err := rc.reclaimWorkspaces(t.Context(), testLayout(), nil, 0); got != nil || err != nil {
		t.Errorf("reclaimWorkspaces(nil) = %v, %v; want no work and no error", got, err)
	}
}

// TestReclaimRecordsArgv proves the runlog record for `rexec reclaim` carries
// its real switches rather than the generic argument-count redaction other
// modes get. --older-than's value is included on purpose (see
// manageTargetArgv): it is a bounded, pre-validated duration, not free-form
// caller text, and runlog.ModeReclaim is in Append's un-redacted mode set the
// same way sync/clean/setup/doctor are.
func TestReclaimRecordsArgv(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "")
	w := installFakeWorker(t)
	workerDirs(t, w)
	baselineDebianWorker(t)

	// --dry-run keeps this deterministic regardless of what the fake worker
	// reports for workspaces: no removal path, no confirmation prompt.
	if code := run([]string{"reclaim", "--older-than", "14d", "--dry-run"}); code != 0 {
		stdout, stderr := p.output()
		t.Fatalf("exit status = %d, want 0\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}

	rec := onlyRecord(t, p)
	if rec.Mode != runlog.ModeReclaim {
		t.Errorf("mode = %q, want %q", rec.Mode, runlog.ModeReclaim)
	}
	got := strings.Join(rec.Argv, " ")
	want := "rexec reclaim --older-than 14d --dry-run"
	if got != want {
		t.Errorf("argv = %q, want %q", got, want)
	}
}

// stageStaleWorkspace creates a real workspace directory under the fake
// worker's workspaces root with a stamp file aged well past any threshold
// these tests use. The listing control op is answered by the compiled
// workspaceListScript itself (fakeSSH's default branch `eval`s the remote
// command), so a real aged directory — not a canned response — is what makes
// it a reclaim candidate.
func stageStaleWorkspace(t *testing.T, w *fakeWorker, name string) {
	t.Helper()
	dir := filepath.Join(w.layout.Workspaces, name)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatalf("create stale workspace %s: %v", name, err)
	}
	stamp := filepath.Join(dir, remote.WorkspaceStampName)
	if err := os.WriteFile(stamp, nil, 0o600); err != nil {
		t.Fatalf("write stamp %s: %v", stamp, err)
	}
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(stamp, old, old); err != nil {
		t.Fatalf("age stamp %s: %v", stamp, err)
	}
}

// reclaimOpMarker is reclaimWorkspaces' argv[3] (see reclaimWorkspacesScript's
// callers), the literal token that only the removal control op's command line
// carries. Asserting its absence from the transport log is the "no
// reclaim-workspaces control op reached the transport" check the brief calls
// for: sshCommands records exactly what reached ssh, independent of anything
// cmdReclaimTarget printed to stdout.
const reclaimOpMarker = "rexec-reclaim-workspaces"

func TestReclaimWorkspaceSelectorOnlyRemovesNamedWorkspace(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "")
	w := installFakeWorker(t)
	workerDirs(t, w)
	baselineDebianWorker(t)
	selected := "selected-workspace-0123456789ab"
	other := "other-workspace-0123456789ab"
	stageStaleWorkspace(t, w, selected)
	stageStaleWorkspace(t, w, other)
	if code := run([]string{"reclaim", "--workspace", selected, "--older-than", "1h", "--yes"}); code != 0 {
		stdout, stderr := p.output()
		t.Fatalf("exit = %d, want 0; stdout=%q stderr=%q", code, stdout, stderr)
	}
	mustBeGone(t, filepath.Join(w.layout.Workspaces, selected), "selected workspace survived")
	mustExist(t, filepath.Join(w.layout.Workspaces, other), "unselected workspace removed")
}

func TestReclaimWorkspaceSelectorRejectsDuplicateBeforeRemoval(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "")
	w := installFakeWorker(t)
	workerDirs(t, w)
	baselineDebianWorker(t)
	name := "selected-workspace-0123456789ab"
	stageStaleWorkspace(t, w, name)
	if code := run([]string{"reclaim", "--workspace", name, "--workspace", name, "--older-than", "1h", "--yes"}); code != statusUsage {
		t.Fatalf("exit = %d, want %d", code, statusUsage)
	}
	if got := p.sshCommands(t); strings.Contains(got, reclaimOpMarker) {
		t.Errorf("removal reached worker: %q", got)
	}
	mustExist(t, filepath.Join(w.layout.Workspaces, name), "duplicate selector removed workspace")
}

func TestReclaimWorkspaceSelectorReportsMissingWithoutBroadening(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "")
	w := installFakeWorker(t)
	workerDirs(t, w)
	baselineDebianWorker(t)
	other := "other-workspace-0123456789ab"
	stageStaleWorkspace(t, w, other)
	if code := run([]string{"reclaim", "--workspace", "missing-workspace-0123456789ab", "--older-than", "1h", "--yes"}); code != 0 {
		stdout, stderr := p.output()
		t.Fatalf("exit = %d, want 0; stdout=%q stderr=%q", code, stdout, stderr)
	}
	stdout, _ := p.output()
	if !strings.Contains(stdout, "missing-workspace-0123456789ab: absent") {
		t.Errorf("stdout = %q, want absent outcome", stdout)
	}
	if got := p.sshCommands(t); strings.Contains(got, reclaimOpMarker) {
		t.Errorf("removal reached worker: %q", got)
	}
	mustExist(t, filepath.Join(w.layout.Workspaces, other), "unselected stale workspace removed")
}

func TestReclaimWorkspaceSelectorRetainsRecentAndCurrent(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "")
	w := installFakeWorker(t)
	workerDirs(t, w)
	baselineDebianWorker(t)
	recent := "recent-workspace-0123456789ab"
	stageStaleWorkspace(t, w, recent)
	stamp := filepath.Join(w.layout.Workspaces, recent, remote.WorkspaceStampName)
	now := time.Now()
	if err := os.Chtimes(stamp, now, now); err != nil {
		t.Fatal(err)
	}
	current := filepath.Base(filepath.Dir(worktreeFor(w, t)))
	stageStaleWorkspace(t, w, current)
	if code := run([]string{"reclaim", "--workspace", recent, "--workspace", current, "--older-than", "1h", "--yes"}); code != 0 {
		stdout, stderr := p.output()
		t.Fatalf("exit = %d, want 0; stdout=%q stderr=%q", code, stdout, stderr)
	}
	stdout, _ := p.output()
	if !strings.Contains(stdout, recent+": retained") || !strings.Contains(stdout, current+": retained") {
		t.Errorf("stdout = %q, want both retained reasons", stdout)
	}
	if got := p.sshCommands(t); strings.Contains(got, reclaimOpMarker) {
		t.Errorf("removal reached worker: %q", got)
	}
	mustExist(t, filepath.Join(w.layout.Workspaces, recent), "recent workspace removed")
	mustExist(t, filepath.Join(w.layout.Workspaces, current), "current workspace removed")
}

func TestReclaimWorkspaceSelectorRejectsMalformedName(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "")
	if code := run([]string{"reclaim", "--workspace", "../escape", "--yes"}); code != statusUsage {
		t.Fatalf("exit = %d, want %d", code, statusUsage)
	}
	if got := p.sshCommands(t); got != "" {
		t.Errorf("invalid selector contacted worker: %q", got)
	}
}

func TestSelectedReclaimCannotCallUnreadableWorkspaceAbsent(t *testing.T) {
	const name = "unreadable-workspace-0123456789ab"
	for _, tc := range []struct {
		name string
		rows string
	}{
		{"bad number", name + "\x00bad\x001\x00stamp\x00"},
		{"duplicate", name + "\x001\x001\x00stamp\x00" + name + "\x001\x001\x00stamp\x00"},
		{"unattributed unreadable row", "bad/name\x001\x001\x00stamp\x00"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			listing, err := parseWorkspaceListing("#now\x007200\x00\x00\x00" + tc.rows)
			if err != nil {
				t.Fatal(err)
			}
			got := selectedReclaimStatus(listing, name, "current-workspace", time.Hour, "1h")
			if !strings.Contains(got, "retained") || strings.Contains(got, "absent") {
				t.Errorf("selected status = %q, want retained unreadable", got)
			}
			if listing.unreadable == 0 {
				t.Error("listing lost unreadable warning")
			}
		})
	}
}

// A pipe or CI job with a stale candidate and no --yes must be refused before
// any removal control op is even built, per confirmReclaim's contract (see the
// comment above that function). newInproc's redirected stdin is a regular
// file, not a character device, so it already reads as non-interactive.
func TestReclaimTargetRefusesUnattendedRemovalWithoutYes(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "")
	w := installFakeWorker(t)
	workerDirs(t, w)
	baselineDebianWorker(t)
	stageStaleWorkspace(t, w, "stale-workspace-0123456789ab")

	if code := run([]string{"reclaim", "--older-than", "1h"}); code != statusUsage {
		stdout, stderr := p.output()
		t.Fatalf("exit status = %d, want %d\nstdout: %s\nstderr: %s", code, statusUsage, stdout, stderr)
	}
	if got := p.sshCommands(t); strings.Contains(got, reclaimOpMarker) {
		t.Errorf("a removal control op reached the transport without confirmation: %q", got)
	}
}

// --dry-run reports the same stale candidate but must never build the removal
// control op at all (cmdReclaimTarget returns before confirmReclaim or
// reclaimWorkspaces run).
func TestReclaimTargetDryRunSkipsRemoval(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "")
	w := installFakeWorker(t)
	workerDirs(t, w)
	baselineDebianWorker(t)
	stageStaleWorkspace(t, w, "stale-workspace-0123456789ab")

	if code := run([]string{"reclaim", "--older-than", "1h", "--dry-run"}); code != 0 {
		stdout, stderr := p.output()
		t.Fatalf("exit status = %d, want 0\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}
	if got := p.sshCommands(t); strings.Contains(got, reclaimOpMarker) {
		t.Errorf("--dry-run reached the removal control op: %q", got)
	}
}

// H1 end to end, on real disk: a directory whose name carries a complete forged
// row for its sibling. The listing control op is answered by the compiled
// script itself (fakeSSH evals the remote command), so this exercises the shell
// framing and the Go parser together — which is the only way to prove the
// protocol survives a name the filesystem actually accepts.
func TestReclaimTargetIgnoresForgedRowsFromAHostileWorkspaceName(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "")
	w := installFakeWorker(t)
	workerDirs(t, w)
	baselineDebianWorker(t)

	const victim = "victim-0123456789ab"
	stageStaleWorkspace(t, w, victim)
	// The forged row claims epoch 0 for the sibling, which under the old
	// line/TAB protocol sorted it to the top of the removal list.
	stageStaleWorkspace(t, w, "aaa\n"+victim+"\t1\t0\tstamp\nzzz")

	if code := run([]string{"reclaim", "--older-than", "1h", "--dry-run"}); code != 0 {
		stdout, stderr := p.output()
		t.Fatalf("exit status = %d, want 0\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}
	stdout, _ := p.output()
	if n := strings.Count(stdout, victim); n != 1 {
		t.Errorf("the victim workspace appears %d times, want exactly its own row:\n%s", n, stdout)
	}
	if !strings.Contains(stdout, "unreadable") {
		t.Errorf("the hostile entry was not reported as skipped:\n%s", stdout)
	}
	if strings.Contains(stdout, "aaa") {
		t.Errorf("the hostile name was echoed back into the report:\n%s", stdout)
	}
}

// H2: a workspace whose lease is held must be reported active and kept, and the
// invocation must still succeed — declining to delete a workspace someone is
// using is the safety mechanism working, not a failure, and a periodic reclaim
// that went red whenever a colleague was mid-run would be turned off. The
// shared lock stands in for the run wrapper holding it for a run's lifetime.
func TestReclaimTargetKeepsALeasedWorkspace(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "")
	w := installFakeWorker(t)
	workerDirs(t, w)
	baselineDebianWorker(t)

	const name = "leased-workspace-0123456789ab"
	stageStaleWorkspace(t, w, name)
	dir := filepath.Join(w.layout.Workspaces, name)
	lease, err := os.Open(filepath.Join(dir, remote.WorkspaceStampName)) // #nosec G304 -- the stamp is inside the test's own fake worker root.
	if err != nil {
		t.Fatalf("open stamp: %v", err)
	}
	t.Cleanup(func() { _ = lease.Close() })
	if err := syscall.Flock(int(lease.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
		t.Fatalf("hold the workspace lease: %v", err)
	}

	code := run([]string{"reclaim", "--workspace", name, "--older-than", "1h", "--yes"})
	stdout, stderr := p.output()
	if code != 0 {
		t.Fatalf("exit status = %d, want 0\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "in use by a run") || !strings.Contains(stdout, "reclaimed 0 of 1") {
		t.Errorf("the leased workspace was not reported as kept:\n%s", stdout)
	}
	mustExist(t, dir, "a leased workspace was removed")
}

// M8: a removal the worker attempted and could not perform must not exit 0. A
// read-only workspaces root makes the rm fail exactly the way a permission or
// busy-mount failure would on the real worker.
//
// The status is the one `clean` returns when one of its own RemoveUnderRoot
// removals fails, because it is the same event — the worker could not remove
// state rexec told it to remove — and the two commands must not disagree about
// what that costs a script.
func TestReclaimTargetFailsWhenARemovalDoesNot(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "")
	w := installFakeWorker(t)
	workerDirs(t, w)
	baselineDebianWorker(t)

	const name = "stuck-workspace-0123456789ab"
	stageStaleWorkspace(t, w, name)
	if err := os.Chmod(w.layout.Workspaces, 0o500); err != nil { // #nosec G302 -- deliberately unwritable so the removal fails, not a production permission.
		t.Fatalf("make the workspaces root read-only: %v", err)
	}
	// Restored before the temporary directory is cleaned up, or the harness
	// cannot remove the fixture it created.
	t.Cleanup(func() { _ = os.Chmod(w.layout.Workspaces, 0o750) }) // #nosec G302 -- restoring the write bit for t.TempDir() cleanup.

	code := run([]string{"reclaim", "--older-than", "1h", "--yes"})
	stdout, stderr := p.output()
	if code != statusWorkerUnavailable {
		t.Fatalf("exit status = %d, want %d\nstdout: %s\nstderr: %s", code, statusWorkerUnavailable, stdout, stderr)
	}
	if !strings.Contains(stdout, "could not remove") || !strings.Contains(stdout, "reclaimed 0 of 1") {
		t.Errorf("the failed removal was not reported:\n%s", stdout)
	}
	mustExist(t, filepath.Join(w.layout.Workspaces, name), "the workspace was reported unremovable but is gone")
}

// H2's other half: the workspace must leave through a rename, and the renamed
// tree must not survive the invocation. The transient `.reclaim-<base>.<pid>`
// name is deliberately not observable from here — it exists only while the
// removal script holds the lock — so what is asserted is its absence
// afterwards: a grave left behind would be invisible to every listing (its
// leading dot fails the identity grammar) and would occupy the volume the
// operator ran this command to free.
func TestReclaimTargetRemovesThroughARenamedGrave(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "")
	w := installFakeWorker(t)
	workerDirs(t, w)
	baselineDebianWorker(t)

	const name = "doomed-workspace-0123456789ab"
	stageStaleWorkspace(t, w, name)
	compact, err := w.layout.ScratchWorkspacePath(name)
	if err != nil {
		t.Fatalf("compact scratch path: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(compact) })
	if err := os.MkdirAll(filepath.Join(compact, "deadbeef"), 0o700); err != nil {
		t.Fatalf("stage compact scratch residue: %v", err)
	}
	if err := os.WriteFile(filepath.Join(compact, worker.ScratchOwnerFileName), []byte(name+"\n"), 0o600); err != nil {
		t.Fatalf("write compact scratch owner: %v", err)
	}

	code := run([]string{"reclaim", "--older-than", "1h", "--yes"})
	stdout, stderr := p.output()
	if code != 0 {
		t.Fatalf("exit status = %d, want 0\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "reclaimed 1 of 1") {
		t.Errorf("the workspace was not reported reclaimed:\n%s", stdout)
	}
	mustBeGone(t, filepath.Join(w.layout.Workspaces, name), "the reclaimed workspace")
	mustBeGone(t, compact, "the reclaimed workspace's compact scratch namespace")
	for _, leftover := range graves(t, w) {
		t.Errorf("a renamed grave survived the removal: %s", leftover)
	}
}

func TestReclaimRetainsScratchNamespaceOwnedByAnotherWorkspace(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "")
	w := installFakeWorker(t)
	workerDirs(t, w)
	baselineDebianWorker(t)
	const name = "collision-workspace-0123456789ab"
	stageStaleWorkspace(t, w, name)
	compact, err := w.layout.ScratchWorkspacePath(name)
	if err != nil {
		t.Fatalf("compact scratch path: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(compact) })
	if err := os.MkdirAll(compact, 0o700); err != nil {
		t.Fatalf("create compact scratch namespace: %v", err)
	}
	if err := os.WriteFile(filepath.Join(compact, worker.ScratchOwnerFileName), []byte("another-workspace\n"), 0o600); err != nil {
		t.Fatalf("write conflicting scratch owner: %v", err)
	}

	if code := run([]string{"reclaim", "--workspace", name, "--older-than", "1h", "--yes"}); code != statusWorkerUnavailable {
		stdout, stderr := p.output()
		t.Fatalf("exit status = %d, want %d\nstdout: %s\nstderr: %s", code, statusWorkerUnavailable, stdout, stderr)
	}
	mustExist(t, filepath.Join(w.layout.Workspaces, name), "reclaim removed a workspace whose scratch token had collided")
	mustExist(t, compact, "reclaim removed a scratch namespace owned by another workspace")
}

// A grave from an invocation that died between the rename and the delete is
// swept by the next removal. Without the sweep such a tree is unreachable
// forever: no listing reports it, so no operator can ever be told to remove it.
func TestReclaimSweepsAGraveLeftByAnInterruptedRun(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "")
	w := installFakeWorker(t)
	workerDirs(t, w)
	baselineDebianWorker(t)

	const name = "doomed-workspace-0123456789ab"
	stageStaleWorkspace(t, w, name)
	orphan := filepath.Join(w.layout.Workspaces, ".reclaim-earlier-workspace.4242")
	if err := os.MkdirAll(filepath.Join(orphan, "deep"), 0o750); err != nil {
		t.Fatalf("stage an orphaned grave: %v", err)
	}

	if code := run([]string{"reclaim", "--older-than", "1h", "--yes"}); code != 0 {
		stdout, stderr := p.output()
		t.Fatalf("exit status = %d, want 0\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}
	mustBeGone(t, orphan, "an orphaned grave")
}

// graves lists the transient removal directories under the workspaces root.
func graves(t *testing.T, w *fakeWorker) []string {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(w.layout.Workspaces, ".reclaim-*"))
	if err != nil {
		t.Fatalf("scan for graves: %v", err)
	}
	return matches
}

// M1: only a lock conflict may report `active`. Every other flock failure is an
// operational fault, and classifying it as contention would keep the workspace
// and exit 0 — a worker with a broken or absent flock would look permanently
// busy and never be reclaimed, silently, forever.
//
// The stub shadows the real flock on the PATH the fake transport executes the
// remote command with, so the removal script runs against it exactly as it
// would against a worker whose util-linux is missing (exit 127) or too old to
// understand `-E` (a usage exit).
func TestReclaimTargetFailsWhenTheLeaseProbeIsBroken(t *testing.T) {
	for _, tc := range []struct {
		name string
		stub string
	}{
		{name: "flock rejects its options", stub: "#!/bin/sh\nexit 1\n"},
		{name: "flock is not installed", stub: "#!/bin/sh\nexit 127\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newInproc(t)
			p.rootConfig(t, "")
			w := installFakeWorker(t)
			workerDirs(t, w)
			baselineDebianWorker(t)
			p.script(t, "flock", tc.stub)

			const name = "stale-workspace-0123456789ab"
			stageStaleWorkspace(t, w, name)

			code := run([]string{"reclaim", "--older-than", "1h", "--yes"})
			stdout, stderr := p.output()
			if code != statusWorkerUnavailable {
				t.Fatalf("exit status = %d, want %d\nstdout: %s\nstderr: %s", code, statusWorkerUnavailable, stdout, stderr)
			}
			if strings.Contains(stdout, "in use by a run") {
				t.Errorf("a broken flock was reported as contention:\n%s", stdout)
			}
			if !strings.Contains(stdout, "could not remove") {
				t.Errorf("the broken lease probe was not reported as a failure:\n%s", stdout)
			}
			mustExist(t, filepath.Join(w.layout.Workspaces, name), "a workspace whose lease could not be probed")
		})
	}
}

// M2: the clock is a positional record, so a directory an operator really did
// name "#now" is just another entry outside the workspace grammar. Read by name
// instead, its size field would have replaced the worker's clock and moved
// every idle age in the report at once.
func TestParseWorkspaceListingRejectsALaterClockRecord(t *testing.T) {
	t.Parallel()

	listing, err := parseWorkspaceListing(nulRecords(
		workspaceClockName, "1000000", "", "",
		"alpha", "1", "990000", "stamp",
		workspaceClockName, "5", "990000", "stamp",
	))
	if err != nil {
		t.Fatalf("parseWorkspaceListing: %v", err)
	}
	if listing.now != 1000000 {
		t.Errorf("now = %d, want the first record's 1000000", listing.now)
	}
	if len(listing.rows) != 1 || listing.rows[0].name != "alpha" {
		t.Errorf("rows = %+v, want only alpha", listing.rows)
	}
	if listing.unreadable != 1 {
		t.Errorf("unreadable = %d, want the second clock-shaped record counted once", listing.unreadable)
	}
}

// The same thing on real disk, which is the only way to prove the shell script
// and the parser agree about it: a directory the filesystem genuinely accepts
// under the name the protocol reserves.
func TestReclaimTargetIgnoresAWorkspaceNamedLikeTheClock(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "")
	w := installFakeWorker(t)
	workerDirs(t, w)
	baselineDebianWorker(t)

	const real = "stale-workspace-0123456789ab"
	stageStaleWorkspace(t, w, real)
	stageStaleWorkspace(t, w, workspaceClockName)

	if code := run([]string{"reclaim", "--older-than", "1h", "--dry-run"}); code != 0 {
		stdout, stderr := p.output()
		t.Fatalf("exit status = %d, want 0\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}
	stdout, _ := p.output()
	if !strings.Contains(stdout, real) {
		t.Errorf("the real stale workspace was not reported:\n%s", stdout)
	}
	// A two-hour-old stamp against a threshold of one hour: if the planted
	// directory had been read as the clock, its size field (a small kiB count)
	// would have become "now" and every age would have gone negative, dropping
	// the real candidate from the report entirely.
	if !strings.Contains(stdout, "unreadable") {
		t.Errorf("the clock-named directory was not reported as skipped:\n%s", stdout)
	}
	mustExist(t, filepath.Join(w.layout.Workspaces, workspaceClockName), "the clock-named directory")
}

// FR-031 exclusion custody (T6). Every case below drives the compiled removal
// script against a real directory tree with `sh`, because custody is a property
// of descriptors and lock state that no fake transport can exhibit: what is
// under test is which lock is held at which instant, not which string the
// client printed.

// validExclusionToken is a well-formed generation token: 32 lowercase hex
// characters, the grammar internal/remote and the worker snippet both enforce.
// Its value is arbitrary; only its shape is load-bearing.
const validExclusionToken = "0123456789abcdef0123456789abcdef"

// stageExclusionWorkspace creates a workspace under root that is stale enough
// to be a candidate against the cutoff runReclaimScript uses, with the given
// exclusion-object bytes. A nil body leaves the workspace objectless, which is
// the pre-protocol case FR-031 routes to the arbitration lock.
func stageExclusionWorkspace(t *testing.T, root, name string, object []byte) string {
	t.Helper()
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Join(dir, "mirror"), 0o750); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	stamp := filepath.Join(dir, remote.WorkspaceStampName)
	if err := os.WriteFile(stamp, nil, 0o600); err != nil {
		t.Fatalf("write stamp: %v", err)
	}
	if object != nil {
		if err := os.WriteFile(remote.ExclusionObjectPath(dir), object, 0o600); err != nil {
			t.Fatalf("write exclusion object: %v", err)
		}
	}
	old := time.Now().Add(-24 * time.Hour)
	for _, p := range []string{filepath.Join(dir, "mirror"), stamp, dir} {
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatalf("Chtimes %s: %v", p, err)
		}
	}
	return dir
}

// runReclaimScript executes the compiled removal script against root with a
// one-hour cutoff and returns the outcome the script reported for each name.
// stubDir, when non-empty, is prepended to PATH so a test can shadow one of the
// tools the script calls.
func runReclaimScript(t *testing.T, root, stubDir string, names ...string) map[string]string {
	t.Helper()
	requireShellTooling(t)
	cutoff := time.Now().Add(-time.Hour).Unix()
	args := append([]string{"-c", reclaimWorkspacesScript, "reclaim-test", root, strconv.FormatInt(cutoff, 10)}, names...)
	cmd := exec.Command("sh", args...) // #nosec G204 -- fixed script under test, fixture-controlled args.
	cmd.Env = os.Environ()
	if stubDir != "" {
		cmd.Env = append(cmd.Env, "PATH="+stubDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	}
	out, err := cmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			t.Fatalf("script exited %v, stderr: %s", err, exitErr.Stderr)
		}
		t.Fatalf("run removal script: %v", err)
	}
	outcomes := make(map[string]string)
	for _, r := range matchReclaimOutcomes(names, string(out)) {
		outcomes[r.name] = r.outcome
	}
	return outcomes
}

// writeStub installs an executable shim under a fresh directory returned for
// use as runReclaimScript's stubDir.
func writeStub(t *testing.T, name, body string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o700); err != nil { // #nosec G306 -- the stub must be executable by the test's own user.
		t.Fatalf("write %s stub: %v", name, err)
	}
	return dir
}

// holdFlock takes a lock on path for the rest of the test and returns nothing:
// what matters is that the descriptor stays open, which the cleanup guarantees.
func holdFlock(t *testing.T, path string, how int) {
	t.Helper()
	f, err := os.Open(path) // #nosec G304 -- a fixture path built by the test itself.
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	t.Cleanup(func() { _ = f.Close() })
	if err := syscall.Flock(int(f.Fd()), how|syscall.LOCK_NB); err != nil {
		t.Fatalf("flock %s: %v", path, err)
	}
}

// A shared hold on the exclusion object is what a live sync or run leaves on
// the worker, and it is the whole point of FR-031: the removal must report the
// workspace in use, keep it, and still exit 0 (contention is the mechanism
// working, not a fault). The stamp is deliberately left unlocked, so nothing
// but the exclusion object can be producing this answer — under the released
// v0.5.0 behaviour this workspace would have been deleted under a running sync.
func TestReclaimExclusionKeepsAWorkspaceHeldShared(t *testing.T) {
	t.Parallel()
	requireShellTooling(t)

	root := t.TempDir()
	dir := stageExclusionWorkspace(t, root, "ws-shared", []byte(validExclusionToken+"\n"))
	holdFlock(t, remote.ExclusionObjectPath(dir), syscall.LOCK_SH)

	if got := runReclaimScript(t, root, "", "ws-shared")["ws-shared"]; got != outcomeActive {
		t.Errorf("outcome = %q, want %q for a workspace whose exclusion object is held shared", got, outcomeActive)
	}
	mustExist(t, dir, "a workspace held shared through its exclusion object")
	for _, g := range mustGlob(t, filepath.Join(root, ".reclaim-*")) {
		t.Errorf("the workspace was renamed aside despite the shared hold: %s", g)
	}
}

// PV-T6-001: the exclusive descriptor must be held from BEFORE the rename until
// the deletion has finished, not released at the rename. The two stubs probe
// the object with an independent non-blocking exclusive flock at exactly those
// two instants; an implementation that unlocks at the rename lets the probe
// inside `rm` succeed, which is the regression this pins.
func TestReclaimExclusionCustodySpansTheRenameAndTheDeletion(t *testing.T) {
	t.Parallel()
	requireShellTooling(t)
	if _, err := exec.LookPath("flock"); err != nil {
		t.Skipf("flock not on PATH: %v", err)
	}

	root := t.TempDir()
	stageExclusionWorkspace(t, root, "ws-custody", []byte(validExclusionToken+"\n"))
	probe := filepath.Join(t.TempDir(), "probes")

	realMV, realRM := mustLookPath(t, "mv"), mustLookPath(t, "rm")
	stubDir := t.TempDir()
	// mv's last two operands are the source workspace and the grave; rm's last
	// operand is the grave. Both probe the exclusion object of the tree they are
	// about to act on and record the flock status, then do the real work.
	writeStubAt(t, stubDir, "mv", "#!/bin/sh\nprev=''\nlast=''\nfor a; do prev=$last; last=$a; done\n"+
		"flock -n -x \"$prev/"+remote.ExclusionObjectName+"\" true; echo \"mv=$?\" >> "+shellQuote(probe)+"\n"+
		"exec "+shellQuote(realMV)+" \"$@\"\n")
	writeStubAt(t, stubDir, "rm", "#!/bin/sh\nlast=''\nfor a; do last=$a; done\n"+
		"flock -n -x \"$last/"+remote.ExclusionObjectName+"\" true; echo \"rm=$?\" >> "+shellQuote(probe)+"\n"+
		"exec "+shellQuote(realRM)+" \"$@\"\n")

	if got := runReclaimScript(t, root, stubDir, "ws-custody")["ws-custody"]; got != outcomeRemoved {
		t.Fatalf("outcome = %q, want %q", got, outcomeRemoved)
	}
	recorded, err := os.ReadFile(probe) // #nosec G304 -- a fixture path built by the test itself.
	if err != nil {
		t.Fatalf("read probe log: %v", err)
	}
	for _, want := range []string{"mv=", "rm="} {
		if !strings.Contains(string(recorded), want) {
			t.Fatalf("no %s probe ran; the fixture never reached that step:\n%s", want, recorded)
		}
	}
	if strings.Contains(string(recorded), "mv=0") {
		t.Error("an independent exclusive lock succeeded just before the rename: the removal does not hold the object")
	}
	if strings.Contains(string(recorded), "rm=0") {
		t.Error("an independent exclusive lock succeeded during the deletion: the hold was released at the rename")
	}
}

// M1's rule, now applied to the exclusion object as well: only a lock conflict
// may report `active`. A flock that fails for any other reason is breakage, and
// classifying it as contention would keep the workspace and exit 0 forever.
func TestReclaimExclusionFailsWhenTheObjectLockBreaks(t *testing.T) {
	t.Parallel()
	requireShellTooling(t)

	root := t.TempDir()
	dir := stageExclusionWorkspace(t, root, "ws-broken", []byte(validExclusionToken+"\n"))
	real := mustLookPath(t, "flock")
	stubDir := writeStub(t, "flock", "#!/bin/sh\ncase \"$*\" in *'-x 7') exit 9 ;; esac\nexec "+shellQuote(real)+" \"$@\"\n")

	if got := runReclaimScript(t, root, stubDir, "ws-broken")["ws-broken"]; got != outcomeFailed {
		t.Errorf("outcome = %q, want %q for a non-contention acquisition failure", got, outcomeFailed)
	}
	mustExist(t, dir, "a workspace whose exclusion lock could not be taken")
}

// FR-031 **Eligibility re-check**: a candidate whose stamp was refreshed after
// the listing must be released and reported kept at exit 0 without being
// renamed. This is what closes the publication unlock interval, so it must run
// under the held exclusive lock and before any rename.
func TestReclaimExclusionAbandonsARefreshedCandidate(t *testing.T) {
	t.Parallel()
	requireShellTooling(t)

	root := t.TempDir()
	dir := stageExclusionWorkspace(t, root, "ws-fresh", []byte(validExclusionToken+"\n"))
	now := time.Now()
	if err := os.Chtimes(filepath.Join(dir, remote.WorkspaceStampName), now, now); err != nil {
		t.Fatalf("refresh stamp: %v", err)
	}

	if got := runReclaimScript(t, root, "", "ws-fresh")["ws-fresh"]; got != outcomeSkippedNewer {
		t.Errorf("outcome = %q, want %q", got, outcomeSkippedNewer)
	}
	mustExist(t, dir, "a workspace used again since the listing")
	// The object must be released, not leaked: a removal that abandoned its
	// candidate while still holding the object would exclude the very client
	// whose freshness saved it.
	holdFlock(t, remote.ExclusionObjectPath(dir), syscall.LOCK_EX)
}

// D-010: an object whose bytes are not a well-formed token is still an object,
// so the workspace is object-bearing and is removed under that object's own
// exclusive custody — never under the arbitration-lock fallback. Asserting the
// rejection alone would pass an implementation that pins the workspace on the
// volume forever, so the pair is asserted here: held shared it is `active`
// (proving the custody is that object's), and unheld it is removed.
func TestReclaimExclusionRemovesAMalformedTokenUnderTheObjectCustody(t *testing.T) {
	t.Parallel()
	requireShellTooling(t)

	root := t.TempDir()
	held := stageExclusionWorkspace(t, root, "ws-malformed-held", []byte("not-a-token\n"))
	stageExclusionWorkspace(t, root, "ws-malformed-free", []byte(""))
	holdFlock(t, remote.ExclusionObjectPath(held), syscall.LOCK_SH)

	got := runReclaimScript(t, root, "", "ws-malformed-held", "ws-malformed-free")
	if got["ws-malformed-held"] != outcomeActive {
		t.Errorf("held outcome = %q, want %q: a malformed token must not route the removal off the object", got["ws-malformed-held"], outcomeActive)
	}
	if got["ws-malformed-free"] != outcomeRemoved {
		t.Errorf("free outcome = %q, want %q: a destroyed token must leave the workspace removable", got["ws-malformed-free"], outcomeRemoved)
	}
	mustBeGone(t, filepath.Join(root, "ws-malformed-free"), "a workspace with a truncated token")
}

// PV-T6-003: the objectless custody. The root arbitration lock must be held
// from the final absence re-check through the rename and released there, so an
// independent root probe contends at the rename and succeeds during the
// deletion — holding the root across a deletion would queue every unrelated
// bootstrap on the worker behind it.
func TestReclaimAbsentObjectHoldsTheRootThroughTheRename(t *testing.T) {
	t.Parallel()
	requireShellTooling(t)
	if _, err := exec.LookPath("flock"); err != nil {
		t.Skipf("flock not on PATH: %v", err)
	}

	root := t.TempDir()
	stageExclusionWorkspace(t, root, "ws-objectless", nil)
	probe := filepath.Join(t.TempDir(), "probes")
	realMV, realRM := mustLookPath(t, "mv"), mustLookPath(t, "rm")
	stubDir := t.TempDir()
	writeStubAt(t, stubDir, "mv", "#!/bin/sh\nflock -n -x "+shellQuote(root)+" true; echo \"mv=$?\" >> "+shellQuote(probe)+"\n"+
		"exec "+shellQuote(realMV)+" \"$@\"\n")
	writeStubAt(t, stubDir, "rm", "#!/bin/sh\nflock -n -x "+shellQuote(root)+" true; echo \"rm=$?\" >> "+shellQuote(probe)+"\n"+
		"exec "+shellQuote(realRM)+" \"$@\"\n")

	if got := runReclaimScript(t, root, stubDir, "ws-objectless")["ws-objectless"]; got != outcomeRemoved {
		t.Fatalf("outcome = %q, want %q", got, outcomeRemoved)
	}
	recorded, err := os.ReadFile(probe) // #nosec G304 -- a fixture path built by the test itself.
	if err != nil {
		t.Fatalf("read probe log: %v", err)
	}
	if strings.Contains(string(recorded), "mv=0") {
		t.Error("the workspaces root was not held at the rename: the absence re-check does not span it")
	}
	if !strings.Contains(string(recorded), "rm=0") {
		t.Errorf("the workspaces root was still held during the deletion, which the objectless custody must release at the rename:\n%s", recorded)
	}
	// Nothing may be created at the object's path by a removing party — that is
	// the two-inode state the protocol exists to prevent.
	for _, g := range mustGlob(t, filepath.Join(root, "*", remote.ExclusionObjectName)) {
		t.Errorf("the removal created an exclusion object: %s", g)
	}
}

// requireUnprivileged refuses the case that chmods the workspaces root to
// mode 000: a privileged reader traverses it regardless, so the EACCES
// rejection asserted below would be vacuous rather than merely unexercised.
func requireUnprivileged(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("running as root: mode 000 does not deny a privileged reader")
	}
}

// PV-T9-006, #17: remove_unprotected's readability probe on the workspaces
// root used to be `: <"$root" 2>/dev/null`. `:` is a POSIX special builtin, so
// a redirection error on it is fatal to the shell it runs in, and the
// diagnostic escapes because the redirection is applied before the probe's
// own 2>/dev/null takes effect: an EACCES root (mode 000, the deterministic
// reproducer -- readable directory metadata but no traversal) killed
// remove_unprotected's subshell with a bare status 1 and a leaked "Permission
// denied" line instead of the printed "failed" outcome. This test pins the
// corrected behavior — the subshell probe `( exec 3<"$root" ) 2>/dev/null`
// demotes that fatal exit to an ordinary command failure — and the doc
// comment above remove_unprotected's probe in reclaim.go quotes the pre-fix
// line this regression test is against.
func TestReclaimAbsentObjectUnreadableRootReportsFailedWithoutKillingTheShell(t *testing.T) {
	t.Parallel()
	requireShellTooling(t)
	requireUnprivileged(t)

	root := t.TempDir()
	stageExclusionWorkspace(t, root, "ws-objectless-root", nil)
	// Mode 100 (execute, no read) is deliberate, not mode 0: it still lets the
	// script traverse into root by the known workspace name -- so the listing
	// and candidate-selection steps ahead of remove_unprotected succeed -- while
	// denying exactly the open remove_unprotected's probe performs
	// (`exec 3<"$root"` needs the directory's own read bit). Mode 0 blocks
	// traversal too, so the workspace itself is never found and the script
	// short-circuits before reaching the probe under test.
	if err := os.Chmod(root, 0o100); err != nil { // #nosec G302 -- deliberately unreadable-but-traversable to reproduce the EACCES the probe must survive.
		t.Fatalf("Chmod(root, 0o100): %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(root, 0o750) }) // #nosec G302 -- restoring the read/traverse bits for t.TempDir() cleanup.

	cutoff := time.Now().Add(-time.Hour).Unix()
	args := append([]string{"-c", reclaimWorkspacesScript, "reclaim-test", root, strconv.FormatInt(cutoff, 10)}, "ws-objectless-root")
	cmd := exec.Command("sh", args...) // #nosec G204 -- fixed script under test, fixture-controlled args.
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	var exitErr *exec.ExitError
	status := 0
	switch {
	case err == nil:
	case errors.As(err, &exitErr):
		status = exitErr.ExitCode()
	default:
		t.Fatalf("run removal script: %v", err)
	}
	if status != 0 {
		t.Fatalf("script exited %d (want 0, a killed shell dies with 1): stdout %q, stderr %q", status, stdout.String(), stderr.String())
	}
	if stderr.String() != "" {
		t.Fatalf("the removal leaked to stderr (status %d): %q", status, stderr.String())
	}
	outcomes := make(map[string]string)
	for _, r := range matchReclaimOutcomes([]string{"ws-objectless-root"}, stdout.String()) {
		outcomes[r.name] = r.outcome
	}
	if got := outcomes["ws-objectless-root"]; got != outcomeFailed {
		t.Fatalf("outcome = %q, want %q for an unreadable workspaces root", got, outcomeFailed)
	}
}

// D-011: a symlink planted at the object's name is one of the four containment
// rejections, so the workspace carries no usable object and takes the objectless
// custody. The planted target is held exclusively by this test for the whole
// run: a remover that followed the link would find that lock and report the
// workspace in use, so a completed removal is the proof that it never locked it.
// Its bytes and modification time are asserted unchanged afterwards.
func TestReclaimAbsentObjectRemovesThroughAPlantedSymlink(t *testing.T) {
	t.Parallel()
	requireShellTooling(t)

	root := t.TempDir()
	outside := filepath.Join(t.TempDir(), "victim")
	const victimBody = "bytes that must survive\n"
	if err := os.WriteFile(outside, []byte(victimBody), 0o600); err != nil {
		t.Fatalf("write the planted target: %v", err)
	}
	before, err := os.Stat(outside)
	if err != nil {
		t.Fatalf("stat the planted target: %v", err)
	}
	holdFlock(t, outside, syscall.LOCK_EX)

	dir := stageExclusionWorkspace(t, root, "ws-symlinked", nil)
	if err := os.Symlink(outside, remote.ExclusionObjectPath(dir)); err != nil {
		t.Fatalf("plant the symlink: %v", err)
	}

	if got := runReclaimScript(t, root, "", "ws-symlinked")["ws-symlinked"]; got != outcomeRemoved {
		t.Fatalf("outcome = %q, want %q: a planted symlink must not make the workspace unremovable", got, outcomeRemoved)
	}
	mustBeGone(t, dir, "a workspace whose object path held a symlink")
	body, err := os.ReadFile(outside) // #nosec G304 -- a fixture path built by the test itself.
	if err != nil {
		t.Fatalf("the planted target was removed with the workspace: %v", err)
	}
	if string(body) != victimBody {
		t.Errorf("the planted target was rewritten: %q", body)
	}
	after, err := os.Stat(outside)
	if err != nil {
		t.Fatalf("stat the planted target: %v", err)
	}
	if !after.ModTime().Equal(before.ModTime()) {
		t.Errorf("the planted target was modified: mtime %v, want %v", after.ModTime(), before.ModTime())
	}
}

// The listing pass must stay read-only under FR-031 as well: a removing party
// that creates a lock object is the two-inode state the protocol prevents. It
// must also report which workspaces carry no object, because that is where the
// operator's report line names the pre-protocol guard (REQ-015).
func TestReclaimListingReportsTheObjectWithoutCreatingIt(t *testing.T) {
	t.Parallel()
	requireShellTooling(t)

	root := t.TempDir()
	stageExclusionWorkspace(t, root, "ws-with", []byte(validExclusionToken+"\n"))
	stageExclusionWorkspace(t, root, "ws-without", nil)

	cmd := exec.Command("sh", "-c", workspaceListScript, "list-test", root) // #nosec G204 -- fixed script under test, fixture-controlled args.
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("run listing script: %v", err)
	}
	listing, err := parseWorkspaceListing(string(out))
	if err != nil {
		t.Fatalf("parseWorkspaceListing: %v", err)
	}
	seen := map[string]workspaceRow{}
	for _, row := range listing.rows {
		seen[row.name] = row
	}
	if row, ok := seen["ws-with"]; !ok || row.unprotected {
		t.Errorf("ws-with row = %+v, want a protected row", row)
	}
	if row, ok := seen["ws-without"]; !ok || !row.unprotected {
		t.Errorf("ws-without row = %+v, want it marked as carrying no exclusion object", row)
	}
	// The SIGNAL column keeps its released vocabulary: the marker is stripped
	// back off, so a released v0.5.0 worker and this one read identically.
	for _, row := range listing.rows {
		if row.signal != signalStamp && row.signal != signalSubtree {
			t.Errorf("%s signal = %q, want a released dating signal", row.name, row.signal)
		}
	}
	if _, err := os.Lstat(remote.ExclusionObjectPath(filepath.Join(root, "ws-without"))); err == nil {
		t.Error("the listing pass created an exclusion object")
	}
}

// REQ-015: the report line for a workspace carrying no exclusion object must
// name the rule that decided it, or the conditional FR-031 guarantee is
// invisible exactly where it does not apply. This case pins the per-workspace
// outcome lines; the candidate table's rows are pinned by
// [TestReclaimDryRunNamesThePreProtocolGuardOnTheReportLine].
func TestReclaimTargetNamesThePreProtocolGuardOnItsReportLine(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "")
	w := installFakeWorker(t)
	workerDirs(t, w)
	baselineDebianWorker(t)

	const bare = "bare-workspace-0123456789ab"
	const held = "held-workspace-0123456789ab"
	stageStaleWorkspace(t, w, bare)
	stageStaleWorkspace(t, w, held)
	if err := os.WriteFile(remote.ExclusionObjectPath(filepath.Join(w.layout.Workspaces, held)),
		[]byte(validExclusionToken+"\n"), 0o600); err != nil {
		t.Fatalf("write exclusion object: %v", err)
	}

	if code := run([]string{"reclaim", "--older-than", "1h", "--yes"}); code != 0 {
		stdout, stderr := p.output()
		t.Fatalf("exit status = %d, want 0\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}
	stdout, _ := p.output()
	for line := range strings.SplitSeq(stdout, "\n") {
		if !strings.HasPrefix(line, "removed ") {
			continue
		}
		named := strings.Contains(line, "no exclusion object")
		if strings.Contains(line, bare) != named {
			t.Errorf("the objectless workspace's report line does not name the guard: %q", line)
		}
		if strings.Contains(line, held) && named {
			t.Errorf("a workspace carrying an exclusion object was reported as pre-protocol: %q", line)
		}
	}
	if !strings.Contains(stdout, "reclaimed 2 of 2") {
		t.Errorf("both workspaces should have been reclaimed:\n%s", stdout)
	}
}

// REQ-015, spec §17.3's FR-029/FR-031 projection clause: the candidate table
// `--dry-run` prints is a report line too, so a workspace carrying no exclusion
// object must name the pre-protocol guard there as well — the dry run is the
// output the interop acceptance compares client against client, and a guard
// visible only after a removal would be invisible in it.
//
// The `held` control is what makes the assertion about the object rather than
// about the table: both entries are staged identically apart from the object.
func TestReclaimDryRunNamesThePreProtocolGuardOnTheReportLine(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "")
	w := installFakeWorker(t)
	workerDirs(t, w)
	baselineDebianWorker(t)

	const bare = "bare-workspace-0123456789ab"
	const held = "held-workspace-0123456789ab"
	stageStaleWorkspace(t, w, bare)
	stageStaleWorkspace(t, w, held)
	if err := os.WriteFile(remote.ExclusionObjectPath(filepath.Join(w.layout.Workspaces, held)),
		[]byte(validExclusionToken+"\n"), 0o600); err != nil {
		t.Fatalf("write exclusion object: %v", err)
	}

	if code := run([]string{"reclaim", "--older-than", "1h", "--dry-run"}); code != 0 {
		stdout, stderr := p.output()
		t.Fatalf("exit status = %d, want 0\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}
	stdout, _ := p.output()

	rows := map[string]string{}
	for line := range strings.SplitSeq(stdout, "\n") {
		for _, name := range []string{bare, held} {
			if strings.Contains(line, " "+name) {
				rows[name] = line
			}
		}
	}
	if len(rows) != 2 {
		t.Fatalf("the dry run did not report both workspaces:\n%s", stdout)
	}
	if !strings.Contains(rows[bare], "no exclusion object") {
		t.Errorf("the objectless workspace's dry-run row does not name the guard: %q", rows[bare])
	}
	if strings.Contains(rows[held], "no exclusion object") {
		t.Errorf("a workspace carrying an exclusion object was reported as pre-protocol: %q", rows[held])
	}
	// The guard rides beside the row; the released SIGNAL vocabulary must not
	// grow a word for it, because the interop projection compares that column
	// against a released v0.5.0 client's.
	for name, row := range rows {
		if !strings.Contains(row, " "+signalStamp+" ") {
			t.Errorf("%s row lost the released %q signal word: %q", name, signalStamp, row)
		}
	}
}

// The custody rules are compiled text, so they are pinned the way the released
// guards are: a reordering that takes a lock before the containment check, or
// releases the object at the rename, is a silent regression the behavioural
// tests above could only catch by timing.
func TestReclaimScriptPinsItsExclusionCustody(t *testing.T) {
	t.Parallel()

	if !strings.Contains(reclaimWorkspacesScript, remote.ExclusionShellFunctions) {
		t.Error("the removal script no longer embeds internal/remote's acquisition rules verbatim")
	}
	if !strings.Contains(reclaimWorkspacesScript, "flock -E 75 -n -x 7") {
		t.Error("the exclusion acquisition is no longer exclusive, non-blocking, and distinguishable from breakage")
	}
	if strings.Contains(reclaimWorkspacesScript, "flock -s 7") {
		t.Error("the remover takes a shared hold on the object it is removing")
	}
	// The object is opened and verified before any lock, and the deletion runs
	// with fd 7 still open; the root, by contrast, is closed at the rename.
	open := strings.Index(reclaimWorkspacesScript, "rexec_exclusion_open")
	lock := strings.Index(reclaimWorkspacesScript, "flock -E 75 -n -x 7")
	if open < 0 || lock < 0 || open > lock {
		t.Error("the exclusion lock is taken before the containment open and verification")
	}
	// The pins below look only at this script's OWN text: the embedded
	// acquisition rules legitimately close fd 7 on their rejection paths and
	// define the token grammar the shared acquirers use.
	own := reclaimWorkspacesScript[strings.Index(reclaimWorkspacesScript, remote.ExclusionShellFunctions)+len(remote.ExclusionShellFunctions):]
	if strings.Contains(own, "exec 7<&-") {
		t.Error("the removal releases the exclusion object explicitly; the custody must span the deletion")
	}
	if !strings.Contains(reclaimWorkspacesScript, `exec 6<"$root"`) || !strings.Contains(reclaimWorkspacesScript, "exec 6<&-") {
		t.Error("the objectless custody no longer takes the workspaces-root arbitration lock and releases it at the rename")
	}
	for _, forbidden := range []string{
		remote.ExclusionObjectName + `" ` + `>`,
		`>"$object"`,
		`touch -- "$object"`,
		`rm -f -- "$object"`,
	} {
		if strings.Contains(reclaimWorkspacesScript, forbidden) {
			t.Errorf("the removal script creates or destroys the exclusion object directly: %q", forbidden)
		}
	}
	if strings.Contains(own, "rexec_exclusion_token_ok") {
		t.Error("the remover requires a token; an exclusive remover has no successor to convince (D-009)")
	}
}

// mustLookPath resolves a tool a stub must delegate to, failing rather than
// skipping: requireShellTooling has already established the tool is present.
func mustLookPath(t *testing.T, name string) string {
	t.Helper()
	p, err := exec.LookPath(name)
	if err != nil {
		t.Fatalf("LookPath(%s): %v", name, err)
	}
	return p
}

// writeStubAt installs an executable shim in an existing stub directory, so
// several stubs can share one PATH entry.
func writeStubAt(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o700); err != nil { // #nosec G306 -- the stub must be executable by the test's own user.
		t.Fatalf("write %s stub: %v", name, err)
	}
}

func mustGlob(t *testing.T, pattern string) []string {
	t.Helper()
	matches, err := filepath.Glob(pattern)
	if err != nil {
		t.Fatalf("glob %s: %v", pattern, err)
	}
	return matches
}

// deadlineExpiryStubs shadows two tools so that the acquisition of the one
// candidate whose name contains slowName overruns the open-and-verify deadline:
// timeout clamps every bound the embedded rules ask for to a second, and
// readlink makes exactly that candidate's descriptor comparison inside the
// bound take three. Every other readlink -- rexec_exclusion_canonical's own
// readlink -f, and every other candidate's verification -- runs at full speed,
// so the case pins that the expiry is confined to one candidate rather than
// merely that the script finished.
//
// Shimming is what makes the expiry deterministic. The real blocking case is a
// pathname swapped to a writer-less FIFO between the lstat and the open, and an
// inode is one type at a time, so no fixture makes one path both lstat as a
// regular file and block on open.
func deadlineExpiryStubs(t *testing.T, slowName string) string {
	t.Helper()
	realTimeout, err := exec.LookPath("timeout")
	if err != nil {
		t.Skipf("timeout not on PATH: %v", err)
	}
	realReadlink, err := exec.LookPath("readlink")
	if err != nil {
		t.Skipf("readlink not on PATH: %v", err)
	}
	dir := t.TempDir()
	stubs := map[string]string{
		"timeout": "#!/bin/sh\nshift\nexec " + realTimeout + " 1 \"$@\"\n",
		"readlink": "#!/bin/sh\ncase \"$1\" in /proc/self/fd/*)\n" +
			"  case \"$(" + realReadlink + " \"$1\")\" in *" + slowName + "*) sleep 3 ;; esac\n" +
			"  ;;\nesac\nexec " + realReadlink + " \"$@\"\n",
	}
	for name, body := range stubs {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o700); err != nil { // #nosec G306 -- the stubs must be executable by the test's own user.
			t.Fatalf("write %s stub: %v", name, err)
		}
	}
	return dir
}

// #17: an open-and-verify deadline that expires inside `( remove_locked )` must
// unwind that subshell alone, leaving the removal loop to classify the
// candidate and continue.
//
// The rules arm an ALRM watchdog that signals by pid, and $$ names the invoking
// shell rather than the subshell running them: the expiry therefore reached
// this script's own loop, which has no ALRM trap, so the whole removal died of
// the default action (128+SIGALRM = 142) with no outcome printed for any name
// — every later candidate silently abandoned. The second workspace here is the
// evidence: it has nothing wrong with it and can only be reported if the loop
// survived the first one's expiry.
func TestReclaimDeadlineExpiryUnwindsOnlyTheCandidateSubshell(t *testing.T) {
	t.Parallel()
	requireShellTooling(t)

	root := t.TempDir()
	stageExclusionWorkspace(t, root, "ws-expiring", []byte(validExclusionToken+"\n"))
	stageExclusionWorkspace(t, root, "ws-after", []byte(validExclusionToken+"\n"))

	cutoff := time.Now().Add(-time.Hour).Unix()
	args := append([]string{"-c", reclaimWorkspacesScript, "reclaim-test", root, strconv.FormatInt(cutoff, 10)}, "ws-expiring", "ws-after")
	cmd := exec.Command("sh", args...) // #nosec G204 -- fixed script under test, fixture-controlled args.
	cmd.Env = append(os.Environ(), "PATH="+deadlineExpiryStubs(t, "ws-expiring")+string(os.PathListSeparator)+os.Getenv("PATH"))
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()

	status := 0
	var exitErr *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &exitErr):
		status = exitErr.ExitCode()
		if ws, ok := exitErr.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			status = 128 + int(ws.Signal())
		}
	default:
		t.Fatalf("run removal script: %v", err)
	}
	if status != 0 {
		t.Fatalf("the removal exited %d (142 is the loop dying of SIGALRM): stdout %q, stderr %q", status, stdout.String(), stderr.String())
	}
	if stderr.String() != "" {
		t.Fatalf("the removal leaked to stderr: %q", stderr.String())
	}
	outcomes := make(map[string]string)
	for _, r := range matchReclaimOutcomes([]string{"ws-expiring", "ws-after"}, stdout.String()) {
		outcomes[r.name] = r.outcome
	}
	for _, name := range []string{"ws-expiring", "ws-after"} {
		if outcomes[name] == "" {
			t.Errorf("no outcome reported for %s: the loop did not survive the expiry (stdout %q)", name, stdout.String())
		}
	}
}

// #17: remove_workspace's stamp-lease probe used to be `: >>"$stamp"`, a POSIX
// special builtin carrying a fallible redirection, which is fatal to the shell
// running it. The blast radius was bounded by two things this case also pins,
// so the fix is the removal of a leak rather than of a wrong outcome: the
// custody attempt already runs in a subshell, and the candidate loop already
// classifies a nonzero subshell status as `failed`. What escaped that
// containment is the shell's own diagnostic — redirections are applied before
// the probe's `2>/dev/null` takes effect, so a "Permission denied" line NAMING
// A WORKER PATH reached the client's stderr for every unwritable stamp.
//
// The stamp is staged mode 000, so the case skips for a privileged user, who
// would open it regardless. The second candidate holds the containment itself:
// the loop must still classify it after the first candidate's probe failed.
func TestReclaimUnwritableStampFailsOneCandidateWithoutLeakingADiagnostic(t *testing.T) {
	requireShellTooling(t)
	requireUnprivileged(t)

	root := t.TempDir()
	blocked := stageExclusionWorkspace(t, root, "ws-unwritable-stamp", nil)
	stageExclusionWorkspace(t, root, "ws-removable", nil)
	stamp := filepath.Join(blocked, remote.WorkspaceStampName)
	if err := os.Chmod(stamp, 0); err != nil {
		t.Fatalf("Chmod(stamp, 0): %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(stamp, 0o600) })

	cutoff := time.Now().Add(-time.Hour).Unix()
	args := append([]string{"-c", reclaimWorkspacesScript, "reclaim-test", root, strconv.FormatInt(cutoff, 10)},
		"ws-unwritable-stamp", "ws-removable")
	cmd := exec.Command("sh", args...) // #nosec G204 -- fixed script under test, fixture-controlled args.
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("the removal script exited %v (stderr %q)", err, stderr.String())
	}

	outcomes := map[string]string{}
	for _, r := range matchReclaimOutcomes([]string{"ws-unwritable-stamp", "ws-removable"}, stdout.String()) {
		outcomes[r.name] = r.outcome
	}
	if got := outcomes["ws-unwritable-stamp"]; got != outcomeFailed {
		t.Errorf("outcome for the unwritable stamp = %q, want %q", got, outcomeFailed)
	}
	if got := outcomes["ws-removable"]; got != outcomeRemoved {
		t.Errorf("outcome for the candidate behind it = %q, want %q", got, outcomeRemoved)
	}
	if stderr.String() != "" {
		t.Errorf("the removal leaked a shell diagnostic naming a worker path: %q", stderr.String())
	}
	mustExist(t, blocked, "a workspace whose lease could not be probed")
}

// 2026-08-31 Codex verification, F6: remove_unprotected's arbitration
// descriptor had the same shape the stamp lease below had before it was fixed --
// a subshell probe of the root followed by a separate bare `exec 6<"$root"`. The
// retained open was the unguarded one, so a root whose openability changed
// between the two killed the shell driving the WHOLE candidate list: every
// remaining candidate went unclassified and the open's diagnostic corrupted the
// NUL-framed stream.
//
// RLIMIT_NOFILE is lowered to 6 to refuse exactly fd 6 while admitting every
// earlier descriptor, because the window between two adjacent shell builtins
// cannot be forced from outside the process. The workspace carries no exclusion
// object, which is what routes the removal into the objectless custody; the
// second candidate holds the containment, since the loop must still classify it.
func TestReclaimRetainedRootOpenFailureClassifiesTheCandidate(t *testing.T) {
	requireShellTooling(t)

	root := t.TempDir()
	const base = "ws-root-open-fails"
	dir := stageExclusionWorkspace(t, root, base, nil)
	stageExclusionWorkspace(t, root, "ws-after", nil)

	cmd := exec.Command("sh", "-c", // #nosec G204 -- the script is a package constant and every operand is this test's own fixture path.
		`ulimit -n 6 || exit 99; exec sh -c "$1" reclaim-test "$2" "$3" "$4" "$5"`,
		"rexec-fd-limit", reclaimWorkspacesScript, root, reclaimCutoff1h(), base, "ws-after")
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("the removal script did not survive an unopenable root: %v (stdout %q, stderr %q)", err, stdout.String(), stderr.String())
	}

	outcomes := map[string]string{}
	for _, r := range matchReclaimOutcomes([]string{base, "ws-after"}, stdout.String()) {
		outcomes[r.name] = r.outcome
	}
	if got := outcomes[base]; got != outcomeFailed {
		t.Errorf("outcome for the unretainable root descriptor = %q, want %q", got, outcomeFailed)
	}
	if outcomes["ws-after"] == "" {
		t.Errorf("the candidate behind it went unclassified: the loop did not survive (stdout %q)", stdout.String())
	}
	mustExist(t, dir, "a workspace whose arbitration descriptor could not be retained")
	if stderr.String() != "" {
		t.Errorf("the removal leaked a shell diagnostic naming the workspaces root: %q", stderr.String())
	}
	for _, raw := range []string{"Bad file descriptor", "Too many open files", "Permission denied"} {
		if strings.Contains(stdout.String(), raw) {
			t.Errorf("the shell's own redirection diagnostic escaped into the NUL-framed stream: %q", stdout.String())
		}
	}
}

// M12, #17: the removal script probed the stamp in a subshell and then opened
// the lease it retains with a bare `exec 8>>"$stamp"`. That second open is a
// special-builtin redirection, so a stamp that became unopenable between the
// two opens killed the shell driving the WHOLE candidate list: every remaining
// candidate went unclassified and the shell's diagnostic corrupted the
// NUL-framed stream (2026-08-31 Codex re-review, F6).
//
// RLIMIT_NOFILE is lowered below the retained descriptor's number to stage that
// divergence deterministically -- fd 8 is refused while every earlier
// descriptor the script opens is admitted. The true swap window between two
// adjacent shell builtins cannot be staged from outside the process; the
// classification it must produce is what this case pins.
func TestReclaimRetainedLeaseOpenFailureClassifiesTheCandidate(t *testing.T) {
	requireShellTooling(t)
	root := t.TempDir()
	const base = "ws-lease-open-fails"
	dir := stageExclusionWorkspace(t, root, base, []byte(validExclusionToken+"\n"))

	cmd := exec.Command("sh", "-c", // #nosec G204 -- the script is a package constant and every operand is this test's own fixture path.
		`ulimit -n 8 || exit 99; exec sh -c "$1" reclaim-test "$2" "$3" "$4"`,
		"rexec-fd-limit", reclaimWorkspacesScript, root, reclaimCutoff1h(), base)
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("the removal script did not survive an unopenable lease: %v (stderr %q)", err, stderr.String())
	}
	if got := reclaimOutcome(t, stdout.String(), base); got != outcomeFailed {
		t.Errorf("outcome = %q, want %q", got, outcomeFailed)
	}
	mustExist(t, dir, "a workspace whose lease descriptor could not be retained")
	// The escaping diagnostic is half the defect: on a shell that survives the
	// failed redirection instead of dying on it, the open's own message is
	// still written to the stream the client parses.
	for _, raw := range []string{"Bad file descriptor", "Too many open files", "Is a directory"} {
		if strings.Contains(stderr.String(), raw) || strings.Contains(stdout.String(), raw) {
			t.Errorf("the shell's own redirection diagnostic escaped: stdout %q stderr %q", stdout.String(), stderr.String())
		}
	}
}
