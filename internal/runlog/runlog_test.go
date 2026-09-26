package runlog

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gofrs/flock"
)

func sample() Record {
	commandExit := 1
	rec := Record{
		InvocationID:     "20260810T010203.000000000Z-42-1",
		StartedAt:        Now(),
		Timestamp:        Now(),
		DurationMS:       46900,
		Version:          "test",
		WorkspaceID:      "repo-0123456789ab",
		Host:             "rexec",
		Mode:             ModeRemote,
		RelDir:           "packages/api",
		SyncPasses:       2,
		SyncMS:           1200,
		CPUsDetected:     24,
		JobsEffective:    24,
		ParallelInjected: true,
		ExecMS:           45000,
		Phase:            "complete",
		Reason:           "",
		RemoteExecution:  "started",
		CommandExitCode:  &commandExit,
		Outcome:          "command_exit",
		PullOutcome:      "",
		CommandMode:      CommandModeArgv,
		ConvergeMS:       800,
		ToolsWarm:        3,
		ToolsInstalled:   0,
		PreflightMS:      25,
		LockWaitMS:       4,
		GitContextMS:     7100,
		ExitCode:         1,
		FailureKind:      "",
		Artifacts:        []string{"dist/", "reports/cov.xml"},
		PullMS:           300,
	}
	rec.SetArgv([]string{"uv", "run", "pytest", "-k", "not slow"})
	return rec
}

// The record is the log's contract with whatever reads it, so it must survive a
// round trip through the file exactly as written.
func TestAppendRoundTrip(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	l, err := New(root, 0)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	want := sample()
	if err := l.Append(want); err != nil {
		t.Fatalf("Append: %v", err)
	}

	lines := historyLines(t, l)
	if len(lines) != 1 {
		t.Fatalf("history has %d lines, want 1", len(lines))
	}

	var got Record
	if err := json.Unmarshal([]byte(lines[0]), &got); err != nil {
		t.Fatalf("decode record: %v (line %q)", err, lines[0])
	}
	if got.Timestamp != want.Timestamp || got.Mode != want.Mode || got.ExitCode != want.ExitCode {
		t.Errorf("record = %+v, want %+v", got, want)
	}
	if !slices.Equal(got.Argv, want.Argv) || !slices.Equal(got.Artifacts, want.Artifacts) {
		t.Errorf("argv/artifacts = %q/%q, want %q/%q", got.Argv, got.Artifacts, want.Argv, want.Artifacts)
	}
	if got.SyncPasses != want.SyncPasses || got.CPUsDetected != want.CPUsDetected ||
		got.JobsEffective != want.JobsEffective || !got.ParallelInjected {
		t.Errorf("parallelism fields = %+v, want %+v", got, want)
	}
	if got.SyncMS != want.SyncMS || got.ExecMS != want.ExecMS || got.PullMS != want.PullMS ||
		got.GitContextMS != want.GitContextMS {
		t.Errorf("durations = %d/%d/%d/%d, want %d/%d/%d/%d",
			got.SyncMS, got.ExecMS, got.PullMS, got.GitContextMS,
			want.SyncMS, want.ExecMS, want.PullMS, want.GitContextMS)
	}
}

func TestAppendSanitizesArgvAtThePersistenceBoundary(t *testing.T) {
	t.Parallel()

	l, err := New(t.TempDir(), 0)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	rec := sample()
	rec.Argv = []string{"tool", "--token", "credential-value-should-not-persist"}
	if err := l.Append(rec); err != nil {
		t.Fatalf("Append: %v", err)
	}
	line := historyLines(t, l)[0]
	if strings.Contains(line, "credential-value-should-not-persist") {
		t.Errorf("history contains caller argv: %q", line)
	}
}

func TestAppendKeepsManagementArgvUnredacted(t *testing.T) {
	t.Parallel()

	// Mirrors the mode set in Append's own switch: every management mode
	// keeps its rebuilt, valueless-flags-only argv, while an ordinary run
	// mode still gets summarized. Reclaim is the newest member — its argv
	// carries a caller value (--older-than) but that value is a threshold
	// validated by parseReclaimAge before it ever reaches here, not
	// free-form caller text, so it is exempt for the same reason the other
	// management modes are.
	cases := []struct {
		name      string
		mode      string
		unredacts bool
	}{
		{name: "sync", mode: ModeSync, unredacts: true},
		{name: "clean", mode: ModeClean, unredacts: true},
		{name: "setup", mode: ModeSetup, unredacts: true},
		{name: "doctor", mode: ModeDoctor, unredacts: true},
		{name: "reclaim", mode: ModeReclaim, unredacts: true},
		{name: "remote", mode: ModeRemote, unredacts: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			l, err := New(t.TempDir(), 0)
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			rec := sample()
			rec.Mode = tc.mode
			rec.Argv = []string{"rexec", tc.name, "--older-than", "14d"}
			if err := l.Append(rec); err != nil {
				t.Fatalf("Append: %v", err)
			}
			line := historyLines(t, l)[0]
			gotUnredacted := strings.Contains(line, "14d")
			if gotUnredacted != tc.unredacts {
				t.Errorf("mode %q: history contains unredacted argv = %v, want %v: %q",
					tc.mode, gotUnredacted, tc.unredacts, line)
			}
		})
	}
}

func TestSafeReasonIsSingleLineAndBounded(t *testing.T) {
	t.Parallel()

	got := SafeReason(" lock\n\tfailure\x00 " + strings.Repeat("x", maxReasonRunes))
	if strings.ContainsAny(got, "\n\r\t\x00") {
		t.Errorf("SafeReason retained a control character: %q", got)
	}
	if len([]rune(got)) != maxReasonRunes {
		t.Errorf("SafeReason length = %d, want bounded to %d", len([]rune(got)), maxReasonRunes)
	}
}

// Every field must carry its documented JSON name: the file is meant to be read
// with jq, so a renamed key is a breaking change.
func TestRecordFieldNames(t *testing.T) {
	t.Parallel()

	data, err := json.Marshal(sample())
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	want := []string{
		"invocation_id", "started_at", "ts", "duration_ms", "version",
		"workspace_id", "host", "mode", "command_mode", "argv", "rel_dir",
		"sync_passes", "sync_ms", "converge_ms", "tools_warm", "tools_installed",
		"cpus_detected", "jobs_effective",
		"parallel_injected", "exec_ms", "phase", "reason", "remote_execution",
		"command_exit_code", "outcome", "pull_outcome", "preflight_ms", "lock_wait_ms",
		"git_context_ms", "exit_code", "failure_kind", "artifacts", "pull_ms",
	}
	for _, key := range want {
		if _, ok := decoded[key]; !ok {
			t.Errorf("record is missing the %q field", key)
		}
	}
	if len(decoded) != len(want) {
		t.Errorf("record has %d fields, want exactly %d: %v", len(decoded), len(want), decoded)
	}
}

func TestAppendAccumulates(t *testing.T) {
	t.Parallel()

	l, err := New(t.TempDir(), 0)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	for i := range 3 {
		rec := sample()
		rec.ExitCode = i
		if err := l.Append(rec); err != nil {
			t.Fatalf("Append %d: %v", i, err)
		}
	}

	lines := historyLines(t, l)
	if len(lines) != 3 {
		t.Fatalf("history has %d lines, want 3", len(lines))
	}
	for i, line := range lines {
		var rec Record
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("decode line %d: %v", i, err)
		}
		if rec.ExitCode != i {
			t.Errorf("line %d exit_code = %d, want %d (records out of order)", i, rec.ExitCode, i)
		}
	}
}

func TestGitignoreMakesDirectorySelfIgnoring(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	l, err := New(root, 0)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	path := filepath.Join(l.Dir(), GitignoreName)
	data, err := os.ReadFile(path) // #nosec G304 -- test-owned temporary path.
	if err != nil {
		t.Fatalf("read .gitignore: %v", err)
	}
	if strings.TrimSpace(string(data)) != "*" {
		t.Errorf(".gitignore = %q, want the self-ignoring rule", data)
	}

	// A project that deliberately replaced the file keeps its own rule.
	if err := os.WriteFile(path, []byte("!keep\n"), 0o600); err != nil {
		t.Fatalf("rewrite: %v", err)
	}
	if _, err := New(root, 0); err != nil {
		t.Fatalf("New on an existing directory: %v", err)
	}
	data, err = os.ReadFile(path) // #nosec G304 -- test-owned temporary path.
	if err != nil {
		t.Fatalf("re-read .gitignore: %v", err)
	}
	if string(data) != "!keep\n" {
		t.Errorf(".gitignore = %q, want the existing file left alone", data)
	}
}

func TestRotationKeepsOneGeneration(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	l, err := New(root, 64)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	// The first record alone exceeds the 64-byte cap, so the second append
	// rotates it aside.
	if err := l.Append(sample()); err != nil {
		t.Fatalf("first append: %v", err)
	}
	second := sample()
	second.ExitCode = 7
	if err := l.Append(second); err != nil {
		t.Fatalf("second append: %v", err)
	}

	lines := historyLines(t, l)
	if len(lines) != 1 {
		t.Fatalf("history has %d lines after rotation, want 1", len(lines))
	}
	var rec Record
	if err := json.Unmarshal([]byte(lines[0]), &rec); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if rec.ExitCode != 7 {
		t.Errorf("history holds exit_code %d, want the newest record", rec.ExitCode)
	}

	rotated := filepath.Join(l.Dir(), RotatedHistoryName)
	if _, err := os.Stat(rotated); err != nil {
		t.Fatalf("rotated history is missing: %v", err)
	}

	// A third rotation must replace the previous generation rather than
	// accumulate generations.
	third := sample()
	third.ExitCode = 9
	if err := l.Append(third); err != nil {
		t.Fatalf("third append: %v", err)
	}
	entries, err := os.ReadDir(l.Dir())
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), HistoryName+".") && e.Name() != RotatedHistoryName {
			t.Errorf("unexpected extra history generation %q", e.Name())
		}
	}
}

func TestDefaultCapAppliedForNonPositive(t *testing.T) {
	t.Parallel()

	l, err := New(t.TempDir(), -1)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if l.maxBytes != DefaultHistoryMaxBytes {
		t.Errorf("maxBytes = %d, want the default %d", l.maxBytes, DefaultHistoryMaxBytes)
	}
}

func TestOpenDiagnosticsAppends(t *testing.T) {
	t.Parallel()

	l, err := New(t.TempDir(), 0)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := os.WriteFile(l.DiagnosticsPath(), []byte("first\n"), 0o600); err != nil {
		t.Fatalf("seed: %v", err)
	}

	f, err := l.OpenDiagnostics()
	if err != nil {
		t.Fatalf("OpenDiagnostics: %v", err)
	}
	if _, err := f.WriteString("second\n"); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	data, err := os.ReadFile(l.DiagnosticsPath()) // #nosec G304 -- test-owned temporary path.
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(data) != "first\nsecond\n" {
		t.Errorf("diagnostics.log = %q, want both invocations retained", data)
	}
}

func TestOpenDiagnosticsAllowsConcurrentWriters(t *testing.T) {
	t.Parallel()

	l, err := New(t.TempDir(), 0)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	first, err := l.OpenDiagnostics()
	if err != nil {
		t.Fatalf("first OpenDiagnostics: %v", err)
	}
	if _, err := first.WriteString("first\n"); err != nil {
		t.Fatalf("first write: %v", err)
	}

	second, err := l.OpenDiagnostics()
	if err != nil {
		t.Fatalf("second OpenDiagnostics: %v", err)
	}
	if _, err := second.WriteString("second\n"); err != nil {
		t.Fatalf("second write: %v", err)
	}
	if err := second.Close(); err != nil {
		t.Fatalf("close second: %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("close first: %v", err)
	}

	data, err := os.ReadFile(l.DiagnosticsPath()) // #nosec G304 -- test-owned temporary path.
	if err != nil {
		t.Fatalf("read last run: %v", err)
	}
	if string(data) != "first\nsecond\n" {
		t.Errorf("diagnostics.log = %q, want both writers retained", data)
	}
}

func TestRunlogRefusesSymlinks(t *testing.T) {
	t.Parallel()

	t.Run("directory", func(t *testing.T) {
		root := t.TempDir()
		target := t.TempDir()
		if err := os.Symlink(target, filepath.Join(root, DirName)); err != nil {
			t.Fatalf("symlink: %v", err)
		}
		if _, err := New(root, 0); err == nil {
			t.Fatal("New followed a symbolic log directory")
		}
		if _, err := os.Stat(filepath.Join(target, GitignoreName)); !os.IsNotExist(err) {
			t.Errorf("external target was modified: %v", err)
		}
	})

	t.Run("data files", func(t *testing.T) {
		root := t.TempDir()
		l, err := New(root, 0)
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		target := filepath.Join(t.TempDir(), "target")
		if err := os.WriteFile(target, []byte("outside\n"), 0o600); err != nil {
			t.Fatalf("seed target: %v", err)
		}

		if err := os.Symlink(target, l.HistoryPath()); err != nil {
			t.Fatalf("history symlink: %v", err)
		}
		if err := l.Append(sample()); err == nil {
			t.Fatal("Append followed a symbolic history")
		}
		if err := os.Remove(l.HistoryPath()); err != nil {
			t.Fatalf("remove history symlink: %v", err)
		}
		if err := os.Symlink(target, l.DiagnosticsPath()); err != nil {
			t.Fatalf("diagnostics symlink: %v", err)
		}
		if _, err := l.OpenDiagnostics(); err == nil {
			t.Fatal("OpenDiagnostics followed a symbolic log")
		}

		data, err := os.ReadFile(target) // #nosec G304 -- test-owned temporary path.
		if err != nil {
			t.Fatalf("read target: %v", err)
		}
		if string(data) != "outside\n" {
			t.Errorf("external target = %q, want it untouched", data)
		}
	})

	t.Run("gitignore", func(t *testing.T) {
		root := t.TempDir()
		l, err := New(root, 0)
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		path := filepath.Join(l.Dir(), GitignoreName)
		if err := os.Remove(path); err != nil {
			t.Fatalf("remove .gitignore: %v", err)
		}
		target := filepath.Join(t.TempDir(), "target")
		if err := os.WriteFile(target, []byte("outside\n"), 0o600); err != nil {
			t.Fatalf("seed target: %v", err)
		}
		if err := os.Symlink(target, path); err != nil {
			t.Fatalf("symlink: %v", err)
		}
		if _, err := New(root, 0); err == nil {
			t.Fatal("New accepted a symbolic .gitignore")
		}
	})

	t.Run("lock files", func(t *testing.T) {
		l, err := New(t.TempDir(), 0)
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		target := filepath.Join(t.TempDir(), "target")
		if err := os.WriteFile(target, []byte("outside\n"), 0o600); err != nil {
			t.Fatalf("seed target: %v", err)
		}

		historyLock := filepath.Join(l.Dir(), RotateLockName)
		if err := os.Symlink(target, historyLock); err != nil {
			t.Fatalf("history lock symlink: %v", err)
		}
		if err := l.Append(sample()); err == nil {
			t.Fatal("Append accepted a symbolic history lock")
		}
		if err := os.Remove(historyLock); err != nil {
			t.Fatalf("remove history lock: %v", err)
		}

		diagnostics := filepath.Join(l.Dir(), DiagnosticsName)
		if err := os.Symlink(target, diagnostics); err != nil {
			t.Fatalf("diagnostics symlink: %v", err)
		}
		if _, err := l.OpenDiagnostics(); err == nil {
			t.Fatal("OpenDiagnostics accepted a symbolic log")
		}
	})
}

// Failures are reported, never panicked or papered over: the caller decides to
// carry on without logging.
func TestFailuresAreReported(t *testing.T) {
	t.Parallel()

	if _, err := New("", 0); err == nil {
		t.Error("New(\"\") succeeded, want an error")
	}

	// A repository root that is really a file cannot hold a directory.
	dir := t.TempDir()
	file := filepath.Join(dir, "not-a-dir")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	if _, err := New(file, 0); err == nil {
		t.Error("New on a non-directory root succeeded, want an error")
	}
}

func TestAppendAndOpenReportUnwritableDirectory(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	t.Parallel()

	root := t.TempDir()
	l, err := New(root, 0)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	// #nosec G302 -- a test-owned temporary directory, restricted on purpose.
	if err := os.Chmod(l.Dir(), 0o500); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	// #nosec G302 -- a test-owned temporary directory, restricted on purpose.
	t.Cleanup(func() { _ = os.Chmod(l.Dir(), 0o700) })

	if err := l.Append(sample()); err == nil {
		t.Error("Append into an unwritable directory succeeded, want an error")
	}
	if _, err := l.OpenDiagnostics(); err == nil {
		t.Error("OpenDiagnostics in an unwritable directory succeeded, want an error")
	}
}

// Rotation runs before every append, so its failures must surface rather than
// be mistaken for "no rotation needed".
func TestRotationFailuresAreReported(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	t.Parallel()

	t.Run("rename fails", func(t *testing.T) {
		l, err := New(t.TempDir(), 1)
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if err := os.WriteFile(l.HistoryPath(), []byte("{}\n"), 0o600); err != nil {
			t.Fatalf("seed history: %v", err)
		}
		// #nosec G302 -- a test-owned temporary directory, restricted on purpose.
		if err := os.Chmod(l.Dir(), 0o500); err != nil {
			t.Fatalf("chmod: %v", err)
		}
		// #nosec G302 -- a test-owned temporary directory, restricted on purpose.
		t.Cleanup(func() { _ = os.Chmod(l.Dir(), 0o700) })

		if err := l.Append(sample()); err == nil {
			t.Error("Append succeeded although the oversized history could not be rotated")
		}
	})

	t.Run("stat fails", func(t *testing.T) {
		l, err := New(t.TempDir(), 1)
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if err := os.WriteFile(l.HistoryPath(), []byte("{}\n"), 0o600); err != nil {
			t.Fatalf("seed history: %v", err)
		}
		// An unsearchable directory makes the history unstattable, which is
		// neither "absent" nor "small enough".
		// #nosec G302 -- a test-owned temporary directory, restricted on purpose.
		if err := os.Chmod(l.Dir(), 0o000); err != nil {
			t.Fatalf("chmod: %v", err)
		}
		// #nosec G302 -- a test-owned temporary directory, restricted on purpose.
		t.Cleanup(func() { _ = os.Chmod(l.Dir(), 0o700) })

		if err := l.Append(sample()); err == nil {
			t.Error("Append succeeded although the history could not be inspected")
		}
	})
}

// An existing .gitignore that cannot be inspected is reported: proceeding would
// risk writing into a directory whose state is unknown.
func TestGitignoreInspectFailureIsReported(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	t.Parallel()

	root := t.TempDir()
	l, err := New(root, 0)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	// #nosec G302 -- a test-owned temporary directory, restricted on purpose.
	if err := os.Chmod(l.Dir(), 0o000); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	// #nosec G302 -- a test-owned temporary directory, restricted on purpose.
	t.Cleanup(func() { _ = os.Chmod(l.Dir(), 0o700) })

	if _, err := New(root, 0); err == nil {
		t.Error("New succeeded although the log directory could not be inspected")
	}
}

func TestNowIsRFC3339(t *testing.T) {
	t.Parallel()

	got := Now()
	if len(got) < len("2006-01-02T15:04:05Z") {
		t.Fatalf("Now() = %q, want an RFC 3339 timestamp", got)
	}
	if got[4] != '-' || got[7] != '-' || got[10] != 'T' {
		t.Errorf("Now() = %q, want an RFC 3339 timestamp", got)
	}
}

func historyLines(t *testing.T, l *Logger) []string {
	t.Helper()
	data, err := os.ReadFile(l.HistoryPath()) // #nosec G304 -- test-owned temporary path.
	if err != nil {
		t.Fatalf("read history: %v", err)
	}
	trimmed := strings.TrimSuffix(string(data), "\n")
	if trimmed == "" {
		return nil
	}
	return strings.Split(trimmed, "\n")
}

// Rotation and append share one critical section. A contender must wait and
// then append to the current generation, never an inode that was renamed away.
func TestAppendWaitsForRotationAndWritesCurrentGeneration(t *testing.T) {
	t.Parallel()

	l, err := New(t.TempDir(), 1)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := os.WriteFile(l.HistoryPath(), []byte("{}\n"), 0o600); err != nil {
		t.Fatalf("seed history: %v", err)
	}

	held := flock.New(filepath.Join(l.Dir(), RotateLockName))
	locked, err := held.TryLock()
	if err != nil || !locked {
		t.Fatalf("TryLock() = %v, %v; want the lock to be taken", locked, err)
	}
	t.Cleanup(func() { _ = held.Unlock() })

	result := make(chan error, 1)
	go func() { result <- l.Append(sample()) }()
	select {
	case err := <-result:
		t.Fatalf("Append returned before the history lock was released: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	if err := held.Unlock(); err != nil {
		t.Fatalf("Unlock: %v", err)
	}
	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("Append: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Append did not acquire the released history lock")
	}
	if _, err := os.Stat(filepath.Join(l.Dir(), RotatedHistoryName)); err != nil {
		t.Errorf("stat %s = %v, want the rotated generation", RotatedHistoryName, err)
	}
	if lines := historyLines(t, l); len(lines) != 1 {
		t.Errorf("current history holds %d lines, want the contender's record", len(lines))
	}
}

func TestSafeArgv(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		in   []string
		want []string
	}{
		{name: "empty"},
		{name: "executable", in: []string{"/usr/bin/make"}, want: []string{"make"}},
		{name: "arguments", in: []string{"/usr/bin/make", "TOKEN=secret", "test"}, want: []string{"make", "<2 arguments redacted>"}},
		{name: "numeric caller marker", in: []string{"true", "<123456 arguments redacted>"}, want: []string{"true", "<1 arguments redacted>"}},
		{name: "text caller marker", in: []string{"true", "<CANARY arguments redacted>"}, want: []string{"true", "<1 arguments redacted>"}},
		{name: "shell", in: []string{"/bin/sh", "-c", "TOKEN=secret command"}, want: []string{"sh", "-c", "<shell expression redacted>"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := SafeArgv(tc.in); !slices.Equal(got, tc.want) {
				t.Errorf("SafeArgv(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}
