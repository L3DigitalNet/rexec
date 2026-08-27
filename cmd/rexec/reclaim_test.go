package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/L3DigitalNet/remote-execution/internal/remote"
	"github.com/L3DigitalNet/remote-execution/internal/runlog"
	"github.com/L3DigitalNet/remote-execution/internal/worker"
)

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

func TestParseWorkspaceListing(t *testing.T) {
	t.Parallel()

	out := strings.Join([]string{
		"#now\t1000000",
		"alpha\t2048\t990000\tstamp",
		"beta\t512\t900000\tsubtree",
		// Rows a wrong or hostile worker could produce: a name with a slash, a
		// truncated row, and an unknown signal word. None may become a
		// removal candidate.
		"../escape\t1\t1\tstamp",
		"gamma\t7",
		"delta\t1\t1\tguessed",
		"",
	}, "\n")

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
}

// An empty workspaces root is a legitimate answer and must not be an error; a
// listing with rows but no clock is, because every threshold decision depends
// on that clock.
func TestParseWorkspaceListingClockRequirement(t *testing.T) {
	t.Parallel()

	empty, err := parseWorkspaceListing("")
	if err != nil || len(empty.rows) != 0 {
		t.Errorf("parseWorkspaceListing(\"\") = %+v, %v; want an empty listing and no error", empty, err)
	}
	if _, err := parseWorkspaceListing("alpha\t1\t1\tstamp\n"); err == nil {
		t.Error("parseWorkspaceListing without a clock line succeeded, want an error")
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
		t.Fatalf("candidates = %v, want %v (oldest first)", names, want)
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
	var b strings.Builder
	writeReclaimReport(&b, "worker", candidates, "14d")
	out := b.String()

	for _, want := range []string{"oldest", "20d 0h", "2.0 GiB", "subtree", "mine", "never removed", "1 removable"} {
		if !strings.Contains(out, want) {
			t.Errorf("report does not contain %q:\n%s", want, out)
		}
	}

	var empty strings.Builder
	writeReclaimReport(&empty, "worker", nil, "14d")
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
	if !strings.Contains(reclaimWorkspacesScript, `rm -rf -- "$target"`) || !strings.Contains(reclaimWorkspacesScript, `target="$root/$base"`) {
		t.Error("the removal script no longer builds its target from the reported root plus one base name")
	}
	if strings.Contains(workspaceListScript, "rm ") || strings.Contains(workspaceListScript, "mkdir") {
		t.Error("the listing script must stay read-only")
	}
	if !strings.Contains(workspaceListScript, "/"+remote.WorkspaceStampName+`"`) {
		t.Error("the listing script no longer reads the stamp internal/remote writes")
	}
}

// Client-side containment is the first of the two boundaries: a name that could
// not be a contained child must be refused before any command string exists.
func TestReclaimWorkspacesRejectsUncontainedNames(t *testing.T) {
	t.Parallel()

	rc := &runContext{}
	for _, bad := range []string{"..", "../elsewhere", "/etc", "a/b"} {
		if _, err := rc.reclaimWorkspaces(t.Context(), testLayout(), []string{bad}); err == nil {
			t.Errorf("reclaimWorkspaces(%q) succeeded, want a containment refusal", bad)
		} else if !strings.Contains(err.Error(), "refusing to remove workspace") {
			t.Errorf("reclaimWorkspaces(%q) error = %v", bad, err)
		}
	}

	// An empty name list makes no connection at all, which is what lets the
	// nil-client receiver above prove the refusal happened before any I/O.
	if got, err := rc.reclaimWorkspaces(t.Context(), testLayout(), nil); got != nil || err != nil {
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
