package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/L3DigitalNet/remote-execution/internal/config"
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

// The §18.5 field inventory: every run record carries correlation, identity,
// mode, phase timings, the command-start boundary, the outcome and its reason.
// The inventory is asserted as a whole rather than field by field, because a
// record that silently loses one field is exactly the regression the
// observability contract exists to prevent.
func TestRunRecordCarriesTheFullFieldInventory(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "\n[tools]\ngo = \"1.26.5\"\n")
	installFakeWorker(t)

	if code := run([]string{"--pull", "reports/cov.xml", "--",
		"sh", "-c", "mkdir -p reports; : > reports/cov.xml; exit 3"}); code != 3 {
		t.Fatalf("exit status = %d, want 3", code)
	}

	rec := onlyRecord(t, p)
	for name, present := range map[string]bool{
		"invocation_id":    rec.InvocationID != "",
		"started_at":       rec.StartedAt != "",
		"ts":               rec.Timestamp != "",
		"version":          rec.Version != "",
		"workspace_id":     rec.WorkspaceID != "",
		"host":             rec.Host == fakeHost,
		"mode":             rec.Mode == runlog.ModeRemote,
		"command_mode":     rec.CommandMode == runlog.CommandModeArgv,
		"argv":             len(rec.Argv) > 0,
		"rel_dir":          rec.RelDir != "",
		"sync_passes":      rec.SyncPasses > 0,
		"converge_ms":      rec.ConvergeMS >= 0,
		"tools_installed":  rec.ToolsInstalled == 1,
		"cpus_detected":    rec.CPUsDetected == 8,
		"jobs_effective":   rec.JobsEffective == 8,
		"phase":            rec.Phase != "",
		"remote_execution": rec.RemoteExecution == "started",
		"command_exit":     rec.CommandExitCode != nil && *rec.CommandExitCode == 3,
		"exit_code":        rec.ExitCode == 3,
		"outcome":          rec.Outcome == string(reasonCommandExit),
		"artifacts":        len(rec.Artifacts) == 1,
		"duration_ms":      rec.DurationMS >= 0,
	} {
		if !present {
			t.Errorf("record field %q is missing or wrong: %+v", name, rec)
		}
	}
}

// A shell invocation records the same inventory under the shell command mode.
func TestShellRunRecordsItsCommandMode(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "")
	installFakeWorker(t)

	if code := run([]string{"--shell", "exit 0"}); code != 0 {
		t.Fatalf("exit status = %d, want 0", code)
	}
	rec := onlyRecord(t, p)
	if rec.CommandMode != runlog.CommandModeShell || rec.Mode != runlog.ModeRemote {
		t.Errorf("record = %+v, want a remote shell invocation", rec)
	}
}

// The log directory ignores itself, so enabling logging never dirties a
// developer's `git status`.
func TestRunLogDirectoryIsSelfIgnoring(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "")
	installFakeWorker(t)

	if code := run([]string{"--", "true"}); code != 0 {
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

// A rexec-level failure is classified in the record, unlike a command that
// simply exited non-zero.
func TestHistoryRecordsFailureKind(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "")
	w := installFakeWorker(t)
	w.failOp = "compatibility"

	if code := run([]string{"--", "true"}); code != statusWorkerUnavailable {
		t.Fatalf("exit status = %d, want %d", code, statusWorkerUnavailable)
	}

	rec := onlyRecord(t, p)
	if rec.Outcome != string(reasonWorkerUnavailable) {
		t.Errorf("outcome = %q, want %q", rec.Outcome, reasonWorkerUnavailable)
	}
	if rec.InvocationID == "" || rec.StartedAt == "" || rec.DurationMS < 0 {
		t.Errorf("record is missing correlation/timing fields: %+v", rec)
	}
	if rec.Phase != phaseCompatibility || rec.Reason == "" || rec.RemoteExecution != "not-started" {
		t.Errorf("record lacks actionable failure context: %+v", rec)
	}
}

// diagnostics.log always captures correlated debug detail and retains prior
// invocations: re-running with -vv is not an option once a failure is noticed.
// DR-003 gives it no automatic bound, so nothing here may rotate or truncate it.
func TestDiagnosticsLogAppendsCorrelatedDebugRecords(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "")
	installFakeWorker(t)

	if code := run([]string{"--", "sh", "-c", "true"}); code != 0 {
		t.Fatalf("exit status = %d, want 0", code)
	}

	path := filepath.Join(p.repo, runlog.DirName, runlog.DiagnosticsName)
	data, err := os.ReadFile(path) // #nosec G304 -- test sandbox path.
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

	// A later run appends its own correlated records without erasing the first,
	// and the file only grows.
	before := len(data)
	if code := run([]string{"--", "true"}); code != 0 {
		t.Fatalf("second run exit status = %d, want 0", code)
	}
	data, err = os.ReadFile(path) // #nosec G304 -- test sandbox path.
	if err != nil {
		t.Fatalf("re-read diagnostics.log: %v", err)
	}
	if len(data) <= before {
		t.Errorf("diagnostics.log shrank from %d to %d bytes; it is append-only", before, len(data))
	}
	records := readHistory(t, p)
	if len(records) != 2 || records[0].InvocationID == records[1].InvocationID {
		t.Fatalf("history correlation ids = %+v, want two distinct invocations", records)
	}
	for _, rec := range records {
		if !strings.Contains(string(data), "invocation_id="+rec.InvocationID) {
			t.Errorf("diagnostics.log lacks invocation %q", rec.InvocationID)
		}
	}
}

// DR-003: history.jsonl is bounded by the configured rotation size, which is
// the same value `config show` publishes. Diagnostics are not bounded.
func TestHistoryRotatesAtTheConfiguredBound(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "\n[logging]\nhistory_max_bytes = 512\n")
	installFakeWorker(t)

	for range 4 {
		if code := run([]string{"--", "true"}); code != 0 {
			t.Fatalf("exit status = %d, want 0", code)
		}
	}

	history := filepath.Join(p.repo, runlog.DirName, runlog.HistoryName)
	info, err := os.Stat(history)
	if err != nil {
		t.Fatalf("stat history: %v", err)
	}
	if info.Size() >= 2*512 {
		t.Errorf("history is %d bytes; the configured 512-byte bound never rotated it", info.Size())
	}
	if _, err := os.Stat(filepath.Join(p.repo, runlog.DirName, runlog.RotatedHistoryName)); err != nil {
		t.Errorf("no rotated generation was retained: %v", err)
	}
}

// NFR-004: no caller argument value, shell source, environment value or command
// output may survive into either persistent record.
func TestRunLogsDoNotPersistSecretMarkers(t *testing.T) {
	const (
		argSecret    = "arg-marker-should-not-persist"    // #nosec G101 -- synthetic redaction marker.
		envSecret    = "env-marker-should-not-persist"    // #nosec G101 -- synthetic redaction marker.
		shellSecret  = "shell-marker-should-not-persist"  // #nosec G101 -- synthetic redaction marker.
		outputSecret = "output-marker-should-not-persist" // #nosec G101 -- synthetic redaction marker.
	)

	p := newInproc(t)
	p.rootConfig(t, "")
	installFakeWorker(t)

	if code := run([]string{"--env", "SECRET=" + envSecret, "--",
		"printf", "%s %s\n", argSecret, outputSecret}); code != 0 {
		t.Fatalf("argv run exit status = %d, want 0", code)
	}
	if code := run([]string{"--shell", "printf 'ok'; : " + shellSecret}); code != 0 {
		t.Fatalf("shell run exit status = %d, want 0", code)
	}

	persisted := readPersistedRecords(t, p)
	for _, secret := range []string{argSecret, envSecret, shellSecret, outputSecret} {
		if strings.Contains(persisted, secret) {
			t.Errorf("a persistent record retained the marker %q", secret)
		}
	}

	records := readHistory(t, p)
	if want := []string{"printf", "<3 arguments redacted>"}; !slices.Equal(records[0].Argv, want) {
		t.Errorf("recorded argv = %q, want %q", records[0].Argv, want)
	}
	if want := []string{"sh", "-c", "<shell expression redacted>"}; !slices.Equal(records[1].Argv, want) {
		t.Errorf("recorded shell argv = %q, want %q", records[1].Argv, want)
	}
}

// readPersistedRecords returns both record files as one string, which is the
// whole persistent surface a redaction assertion has to cover.
func readPersistedRecords(t *testing.T, p *inproc) string {
	t.Helper()
	var b strings.Builder
	for _, name := range []string{runlog.HistoryName, runlog.DiagnosticsName} {
		data, err := os.ReadFile(filepath.Join(p.repo, runlog.DirName, name)) // #nosec G304 -- test sandbox path.
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		b.Write(data)
	}
	return b.String()
}

func TestConfigurationFailureLeavesHistoryAndDiagnostics(t *testing.T) {
	p := newInproc(t)
	installFakeWorker(t)
	if err := os.WriteFile(filepath.Join(p.repo, config.RootFileName), []byte("schema = 1\nunknown_key = true\n"), 0o600); err != nil {
		t.Fatalf("write invalid config: %v", err)
	}

	if code := run([]string{"--", "true"}); code != statusClientOrCancelled {
		t.Fatalf("exit status = %d, want %d", code, statusClientOrCancelled)
	}
	rec := onlyRecord(t, p)
	if rec.Phase != phaseConfiguration || rec.Outcome != string(reasonClientConfig) || rec.Reason == "" {
		t.Errorf("config failure record = %+v, want actionable context", rec)
	}
	diagnostics, err := os.ReadFile(filepath.Join(p.repo, runlog.DirName, runlog.DiagnosticsName)) // #nosec G304 -- test sandbox path.
	if err != nil {
		t.Fatalf("read diagnostics: %v", err)
	}
	if !strings.Contains(string(diagnostics), rec.InvocationID) {
		t.Errorf("diagnostics = %q, want correlated configuration failure", diagnostics)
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
	p.rootConfig(t, "\n[logging]\nenabled = false\n")
	installFakeWorker(t)

	if code := run([]string{"--", "true"}); code != 0 {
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
	p.rootConfig(t, "")
	installFakeWorker(t)

	// A regular file where the log directory belongs makes every runlog
	// operation fail.
	if err := os.WriteFile(filepath.Join(p.repo, runlog.DirName), []byte("blocked"), 0o600); err != nil {
		t.Fatalf("seed blocker: %v", err)
	}

	if code := run([]string{"-v", "--", "sh", "-c", "echo ran; exit 6"}); code != 6 {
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
	p.rootConfig(t, "\n[sync]\nexclude = [\"custom/\"]\n")
	installFakeWorker(t)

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
		if !strings.Contains(line, "--filter=-p .rexec/") {
			t.Errorf("push argv %q does not exclude the run log directory", line)
		}
	}
}

// Finding 3 of the 2026-08-26 fleet review: the git_context phase ran untimed,
// so the seconds it costs were charged to no phase at all. The recorder side is
// asserted directly because the phase's real duration is not reproducible.
func TestRecorderTimesTheGitContextPhase(t *testing.T) {
	r := &runRecorder{}
	r.observeGitContext(7*time.Second + 100*time.Millisecond)
	if r.rec.GitContextMS != 7100 {
		t.Errorf("GitContextMS = %d, want 7100", r.rec.GitContextMS)
	}

	// The recorder is best-effort everywhere else, so this observer must also
	// tolerate the disabled-logging nil receiver rather than panic mid-run.
	var absent *runRecorder
	absent.observeGitContext(time.Second)
}

// The phase is optional, and an invocation that never entered it must leave the
// field zero rather than report a duration it did not spend.
func TestGitContextDurationIsZeroWhenThePhaseDoesNotRun(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "")
	installFakeWorker(t)

	if code := run([]string{"--", "true"}); code != 0 {
		t.Fatalf("exit status = %d, want 0", code)
	}
	if rec := onlyRecord(t, p); rec.GitContextMS != 0 {
		t.Errorf("git_context_ms = %d with [sync].git_context off, want 0", rec.GitContextMS)
	}
}
