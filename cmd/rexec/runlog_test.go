package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/L3DigitalNet/remote-execution/internal/runlog"
)

// readHistory decodes every record the sandbox repository's history holds.
func readHistory(t *testing.T, p *inproc) []runlog.Record {
	t.Helper()

	path := filepath.Join(p.repo, runlog.DirName, runlog.HistoryName)
	data, err := os.ReadFile(path) // #nosec G304 -- the path is inside the test sandbox.
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}

	var records []runlog.Record
	for i, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		var rec runlog.Record
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("decode history line %d (%q): %v", i, line, err)
		}
		records = append(records, rec)
	}
	return records
}

// A remote run and a fallback run must both be recorded, and each must say where
// it actually ran: the log's whole value is telling those two apart after the
// fact, when the terminal output is long gone.
func TestHistoryRecordsRemoteAndFallbackRuns(t *testing.T) {
	p := newInproc(t)

	if code := run([]string{"--", "sh", "-c", "exit 3"}); code != 3 {
		t.Fatalf("remote run exit status = %d, want 3", code)
	}

	// The same command with the host removed falls back locally.
	t.Setenv("REXEC_TEST_SSH_FAIL", "1")
	if code := run([]string{"--", "sh", "-c", "exit 4"}); code != 4 {
		t.Fatalf("fallback run exit status = %d, want 4", code)
	}

	records := readHistory(t, p)
	if len(records) != 2 {
		t.Fatalf("history holds %d records, want 2: %+v", len(records), records)
	}

	remoteRec, fallbackRec := records[0], records[1]
	if remoteRec.Mode != runlog.ModeRemote {
		t.Errorf("first record mode = %q, want %q", remoteRec.Mode, runlog.ModeRemote)
	}
	if remoteRec.ExitCode != 3 {
		t.Errorf("first record exit_code = %d, want 3", remoteRec.ExitCode)
	}
	if remoteRec.CommandExitCode == nil || *remoteRec.CommandExitCode != 3 || remoteRec.RemoteExecution != "started" {
		t.Errorf("first record command outcome = %+v, want known remote exit 3", remoteRec)
	}
	if remoteRec.FailureKind != "" {
		t.Errorf("first record failure_kind = %q, want empty for a command that merely exited non-zero", remoteRec.FailureKind)
	}
	if remoteRec.CPUsDetected <= 0 {
		t.Errorf("first record cpus_detected = %d, want the detected remote count", remoteRec.CPUsDetected)
	}
	if remoteRec.JobsEffective <= 0 {
		t.Errorf("first record jobs_effective = %d, want a positive count", remoteRec.JobsEffective)
	}
	if remoteRec.SyncPasses <= 0 {
		t.Errorf("first record sync_passes = %d, want the convergence count", remoteRec.SyncPasses)
	}
	if remoteRec.Host != fakeHost {
		t.Errorf("first record host = %q, want %q", remoteRec.Host, fakeHost)
	}

	if fallbackRec.Mode != runlog.ModeLocalFallback {
		t.Errorf("second record mode = %q, want %q", fallbackRec.Mode, runlog.ModeLocalFallback)
	}
	if fallbackRec.ExitCode != 4 {
		t.Errorf("second record exit_code = %d, want 4", fallbackRec.ExitCode)
	}
	if fallbackRec.CPUsDetected != 0 {
		t.Errorf("second record cpus_detected = %d, want 0: no host was reachable", fallbackRec.CPUsDetected)
	}
	if fallbackRec.CommandExitCode == nil || *fallbackRec.CommandExitCode != 4 ||
		fallbackRec.RemoteExecution != "not-started" || fallbackRec.FallbackReason != "remote-unavailable" {
		t.Errorf("fallback record command outcome = %+v, want classified local fallback", fallbackRec)
	}

	for i, rec := range records {
		if rec.WorkspaceID == "" || rec.Timestamp == "" || rec.Version == "" {
			t.Errorf("record %d is missing identity fields: %+v", i, rec)
		}
		if len(rec.Argv) == 0 {
			t.Errorf("record %d has no argv", i)
		}
	}
}

// The log directory ignores itself, so enabling logging never dirties a
// developer's `git status`.
func TestRunLogDirectoryIsSelfIgnoring(t *testing.T) {
	p := newInproc(t)

	if code := run([]string{"--local", "--", "true"}); code != 0 {
		t.Fatalf("exit status = %d, want 0", code)
	}

	data, err := os.ReadFile(filepath.Join(p.repo, runlog.DirName, runlog.GitignoreName)) // #nosec G304 -- test sandbox path.
	if err != nil {
		t.Fatalf("read .gitignore: %v", err)
	}
	if strings.TrimSpace(string(data)) != "*" {
		t.Errorf(".gitignore = %q, want the self-ignoring rule", data)
	}
}

// A --local run is recorded too, and names no host because it never chose one.
func TestHistoryRecordsLocalMode(t *testing.T) {
	p := newInproc(t)

	if code := run([]string{"--local", "--", "sh", "-c", "exit 5"}); code != 5 {
		t.Fatalf("exit status = %d, want 5", code)
	}

	records := readHistory(t, p)
	if len(records) != 1 {
		t.Fatalf("history holds %d records, want 1", len(records))
	}
	rec := records[0]
	if rec.Mode != runlog.ModeLocal {
		t.Errorf("mode = %q, want %q", rec.Mode, runlog.ModeLocal)
	}
	if rec.Host != "" {
		t.Errorf("host = %q, want empty for a --local run", rec.Host)
	}
	if rec.SyncPasses != 0 || rec.CPUsDetected != 0 {
		t.Errorf("record = %+v, want no remote phases recorded", rec)
	}
}

// A rexec-level failure is classified in the record, unlike a command that
// simply exited non-zero.
func TestHistoryRecordsFailureKind(t *testing.T) {
	p := newInproc(t)
	t.Setenv("REXEC_TEST_SSH_FAIL", "1")

	if code := run([]string{"--remote-only", "--", "true"}); code == 0 {
		t.Fatal("--remote-only against an unavailable host succeeded")
	}

	records := readHistory(t, p)
	if len(records) != 1 {
		t.Fatalf("history holds %d records, want 1", len(records))
	}
	rec := records[0]
	if got := rec.FailureKind; got != "remote-unavailable" {
		t.Errorf("failure_kind = %q, want %q", got, "remote-unavailable")
	}
	if rec.InvocationID == "" || rec.StartedAt == "" || rec.DurationMS < 0 {
		t.Errorf("record is missing correlation/timing fields: %+v", rec)
	}
	if rec.Phase != "preflight" || rec.Reason == "" || rec.RemoteExecution != "not-started" {
		t.Errorf("record lacks actionable failure context: %+v", rec)
	}
}

// diagnostics.log always captures correlated debug detail and retains prior
// invocations: re-running with -vv is not an option once a failure is noticed.
func TestDiagnosticsLogAppendsCorrelatedDebugRecords(t *testing.T) {
	p := newInproc(t)

	if code := run([]string{"--", "sh", "-c", "true"}); code != 0 {
		t.Fatalf("exit status = %d, want 0", code)
	}

	data, err := os.ReadFile(filepath.Join(p.repo, runlog.DirName, runlog.DiagnosticsName)) // #nosec G304 -- test sandbox path.
	if err != nil {
		t.Fatalf("read diagnostics.log: %v", err)
	}
	got := string(data)
	firstID := readHistory(t, p)[0].InvocationID
	for _, want := range []string{"level=DEBUG", "msg=run", "remote command", "invocation_id=" + firstID} {
		if !strings.Contains(got, want) {
			t.Errorf("diagnostics.log = %q, want it to contain %q", got, want)
		}
	}

	// The terminal stays at its own level; debug detail must not leak into it.
	_, stderr := p.output()
	if strings.Contains(stderr, "level=DEBUG") {
		t.Errorf("stderr = %q, want no debug records at the default verbosity", stderr)
	}

	// A later run appends its own correlated records without erasing the first.
	if code := run([]string{"--local", "--", "true"}); code != 0 {
		t.Fatalf("second run exit status = %d, want 0", code)
	}
	data, err = os.ReadFile(filepath.Join(p.repo, runlog.DirName, runlog.DiagnosticsName)) // #nosec G304 -- test sandbox path.
	if err != nil {
		t.Fatalf("re-read diagnostics.log: %v", err)
	}
	records := readHistory(t, p)
	if len(records) != 2 || records[0].InvocationID == records[1].InvocationID {
		t.Fatalf("history correlation ids = %+v, want two distinct invocations", records)
	}
	for _, rec := range records {
		if !strings.Contains(string(data), "invocation_id="+rec.InvocationID) {
			t.Errorf("diagnostics.log lacks invocation %q: %q", rec.InvocationID, data)
		}
	}
	if !strings.Contains(string(data), "remote command") {
		t.Errorf("diagnostics.log erased first run: %q", data)
	}
}

func TestRunLogsDoNotPersistCommandSecrets(t *testing.T) {
	p := newInproc(t)
	const secret = "credential-value-should-not-persist" // #nosec G101 -- synthetic marker verifies persistent-log redaction.

	if code := run([]string{"--local", "--", "/usr/bin/printf", "%s", secret}); code != 0 {
		t.Fatalf("exit status = %d, want 0", code)
	}

	records := readHistory(t, p)
	if len(records) != 1 {
		t.Fatalf("history holds %d records, want 1", len(records))
	}
	encoded, err := json.Marshal(records[0])
	if err != nil {
		t.Fatalf("encode record: %v", err)
	}
	diagnostics, err := os.ReadFile(filepath.Join(p.repo, runlog.DirName, runlog.DiagnosticsName)) // #nosec G304 -- test sandbox path.
	if err != nil {
		t.Fatalf("read diagnostics.log: %v", err)
	}
	for name, data := range map[string][]byte{"history": encoded, "diagnostics": diagnostics} {
		if strings.Contains(string(data), secret) {
			t.Errorf("%s contains the command secret: %q", name, data)
		}
	}
	if want := []string{"printf", "<2 arguments redacted>"}; !slices.Equal(records[0].Argv, want) {
		t.Errorf("recorded argv = %q, want %q", records[0].Argv, want)
	}
}

func TestRunLogsMakeShellSourceOpaque(t *testing.T) {
	p := newInproc(t)
	const secret = "shell-secret-should-not-persist"

	if code := run([]string{"--local", "--shell=printf ok; : " + secret}); code != 0 {
		t.Fatalf("exit status = %d, want 0", code)
	}

	records := readHistory(t, p)
	if len(records) != 1 {
		t.Fatalf("history holds %d records, want 1", len(records))
	}
	want := []string{"sh", "-c", "<shell expression redacted>"}
	if !slices.Equal(records[0].Argv, want) {
		t.Errorf("recorded argv = %q, want %q", records[0].Argv, want)
	}
	diagnostics, err := os.ReadFile(filepath.Join(p.repo, runlog.DirName, runlog.DiagnosticsName)) // #nosec G304 -- test sandbox path.
	if err != nil {
		t.Fatalf("read diagnostics.log: %v", err)
	}
	if strings.Contains(string(diagnostics), secret) {
		t.Errorf("diagnostics.log contains shell source: %q", diagnostics)
	}
}

func TestConfigurationFailureLeavesHistoryAndDiagnostics(t *testing.T) {
	p := newInproc(t)
	if err := os.WriteFile(filepath.Join(p.repo, ".rexec.toml"), []byte("unknown_key = true\n"), 0o600); err != nil {
		t.Fatalf("write invalid config: %v", err)
	}

	if code := run([]string{"--", "true"}); code != 21 {
		t.Fatalf("exit status = %d, want 21", code)
	}
	records := readHistory(t, p)
	if len(records) != 1 {
		t.Fatalf("history holds %d records, want 1", len(records))
	}
	rec := records[0]
	if rec.Phase != "configuration" || rec.FailureKind != "client-failure" || rec.Reason == "" {
		t.Errorf("config failure record = %+v, want actionable context", rec)
	}
	diagnostics, err := os.ReadFile(filepath.Join(p.repo, runlog.DirName, runlog.DiagnosticsName)) // #nosec G304 -- test sandbox path.
	if err != nil {
		t.Fatalf("read diagnostics: %v", err)
	}
	if !strings.Contains(string(diagnostics), rec.InvocationID) || !strings.Contains(string(diagnostics), "configuration") {
		t.Errorf("diagnostics = %q, want correlated configuration failure", diagnostics)
	}
	if err := os.Remove(filepath.Join(p.repo, ".rexec.toml")); err != nil {
		t.Fatalf("remove invalid config: %v", err)
	}
	if code := run([]string{"--local", "--", "true"}); code != 0 {
		t.Fatalf("follow-up exit status = %d, want 0", code)
	}
	diagnostics, err = os.ReadFile(filepath.Join(p.repo, runlog.DirName, runlog.DiagnosticsName)) // #nosec G304 -- test sandbox path.
	if err != nil {
		t.Fatalf("re-read diagnostics: %v", err)
	}
	if !strings.Contains(string(diagnostics), rec.InvocationID) {
		t.Errorf("follow-up invocation erased configuration evidence: %q", diagnostics)
	}
}

func TestRecorderUsesEffectiveCommandSummary(t *testing.T) {
	t.Parallel()

	r := &runRecorder{rec: runlog.Record{Argv: runlog.SafeArgv([]string{"go", "test", "./..."})}}
	r.observeCommand([]string{"go", "test", "-p", "24", "./..."})
	want := []string{"go", "<4 arguments redacted>"}
	if !slices.Equal(r.rec.Argv, want) {
		t.Errorf("effective argv = %q, want %q", r.rec.Argv, want)
	}
}

func TestLoggingDisabledWritesNothing(t *testing.T) {
	p := newInproc(t)
	p.hostConfig(t, "\n[logging]\nenabled = false\n")

	if code := run([]string{"--local", "--", "true"}); code != 0 {
		t.Fatalf("exit status = %d, want 0", code)
	}

	if _, err := os.Stat(filepath.Join(p.repo, runlog.DirName)); !os.IsNotExist(err) {
		t.Errorf("stat %s = %v, want the directory never to be created", runlog.DirName, err)
	}
}

// Logging is best-effort: a log that cannot be written must cost the user
// nothing but a -v diagnostic.
func TestLoggingFailureDoesNotAffectTheCommand(t *testing.T) {
	p := newInproc(t)

	// A regular file where the log directory belongs makes every runlog
	// operation fail.
	if err := os.WriteFile(filepath.Join(p.repo, runlog.DirName), []byte("blocked"), 0o600); err != nil {
		t.Fatalf("seed blocker: %v", err)
	}

	if code := run([]string{"-v", "--local", "--", "sh", "-c", "echo ran; exit 6"}); code != 6 {
		t.Fatalf("exit status = %d, want the command's 6", code)
	}
	stdout, stderr := p.output()
	if !strings.Contains(stdout, "ran") {
		t.Errorf("stdout = %q, want the command's output", stdout)
	}
	if !strings.Contains(stderr, "execution log unavailable") {
		t.Errorf("stderr = %q, want the -v diagnostic naming the unusable log", stderr)
	}
}

// The log is local state: it must never be pushed to the remote worktree, and no
// configuration can drop the rule that keeps it out.
func TestRunLogNeverReachesTheMirror(t *testing.T) {
	p := newInproc(t)
	p.hostConfig(t, "\n[sync]\nexclude = [\"custom/\"]\n")

	if code := run([]string{"--", "sh", "-c", "true"}); code != 0 {
		t.Fatalf("exit status = %d, want 0", code)
	}

	rsync := p.rsyncCommands(t)
	if rsync == "" {
		t.Fatal("no rsync invocation was recorded")
	}
	for line := range strings.SplitSeq(strings.TrimSpace(rsync), "\n") {
		if !strings.Contains(line, "--delete") {
			continue // a pull, which carries no exclude rules
		}
		if !strings.Contains(line, "--exclude=.rexec/") {
			t.Errorf("push argv %q does not exclude the run log directory", line)
		}
	}
}
