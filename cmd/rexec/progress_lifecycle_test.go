package main

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/L3DigitalNet/rexec/internal/runlog"
)

func TestVerboseProgressIndependentOfPersistentLogging(t *testing.T) {
	for _, verbosity := range []string{"", "-v", "-vv"} {
		for _, logging := range []bool{false, true} {
			t.Run(fmt.Sprintf("verbosity=%s/logging=%t", verbosity, logging), func(t *testing.T) {
				p := newInproc(t)
				p.rootConfig(t, fmt.Sprintf("\n[logging]\nenabled = %t\n", logging))
				installFakeWorker(t)
				args := []string{"--", "sh", "-c", "printf 'command-only'; exit 7"}
				if verbosity != "" {
					args = append([]string{verbosity}, args...)
				}
				if code := run(args); code != 7 {
					_, stderr := p.output()
					t.Fatalf("run(%v) = %d, want 7; stderr: %s", args, code, stderr)
				}
				stdout, stderr := p.output()
				if stdout != "command-only" {
					t.Fatalf("stdout = %q, want command-only", stdout)
				}
				if verbosity == "" {
					if strings.Contains(stderr, "event=start phase=") {
						t.Fatalf("quiet stderr contains progress: %s", stderr)
					}
				} else {
					assertProgressPhaseOrder(t, stderr, "compatibility", "tool-convergence", "workspace-lock", "worker-exclusion", "mirror-transfer", "mirror-verification", "command-execution-starting")
				}
				logDir := filepath.Join(p.repo, runlog.DirName)
				if !logging {
					if _, err := os.Stat(logDir); !os.IsNotExist(err) {
						t.Fatalf("disabled log directory stat = %v, want absent", err)
					}
				} else {
					data, err := os.ReadFile(filepath.Join(logDir, "diagnostics.log")) // #nosec G304 -- logDir is inside this test's sandbox repository.
					if err != nil {
						t.Fatal(err)
					}
					if strings.Contains(string(data), "event=start phase=") {
						t.Fatal("periodic progress was persisted in diagnostics.log")
					}
				}
			})
		}
	}
}

func assertProgressPhaseOrder(t *testing.T, output string, phases ...string) {
	t.Helper()
	remaining := output
	for _, phase := range phases {
		_, after, found := strings.Cut(remaining, "phase="+phase+" ")
		if !found {
			t.Fatalf("missing ordered phase %s in output: %s", phase, output)
		}
		remaining = after
	}
}

func TestVerboseProgressRealTransferBeforeCommandThroughPipe(t *testing.T) {
	p := newInproc(t)
	installRealRsync(t, p)
	p.script(t, "rsync", strings.Replace(realRsyncScript, `exec "$REXEC_TEST_REAL_RSYNC" "$@"`, `exec "$REXEC_TEST_REAL_RSYNC" --bwlimit=1024 "$@"`, 1))
	p.rootConfig(t, "\n[logging]\nenabled = false\n")
	installFakeWorker(t)
	for i := range 4 {
		if err := os.WriteFile(filepath.Join(p.repo, fmt.Sprintf("private-file-canary-%d", i)), make([]byte, 2*1024*1024), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	previous := os.Stderr
	os.Stderr = write
	t.Cleanup(func() { os.Stderr = previous })
	type observation struct {
		lines                 []string
		advancedBeforeCommand bool
		err                   error
	}
	done := make(chan observation, 1)
	go func() {
		var observed observation
		commandSeen := false
		scanner := bufio.NewScanner(read)
		for scanner.Scan() {
			line := scanner.Text()
			observed.lines = append(observed.lines, line)
			if line == "COMMAND_STARTED" {
				commandSeen = true
			}
			if strings.Contains(line, "event=update phase=mirror-transfer ") && !commandSeen {
				for field := range strings.FieldsSeq(line) {
					if value, ok := strings.CutPrefix(field, "processed_bytes="); ok {
						n, parseErr := strconv.ParseUint(value, 10, 64)
						observed.advancedBeforeCommand = parseErr == nil && n > 0 || observed.advancedBeforeCommand
					}
				}
			}
		}
		observed.err = scanner.Err()
		done <- observed
	}()
	started := time.Now()
	code := run([]string{"-v", "--", "sh", "-c", "echo COMMAND_STARTED >&2; printf command-only"})
	elapsed := time.Since(started)
	os.Stderr = previous
	if err := write.Close(); err != nil {
		t.Fatal(err)
	}
	observed := <-done
	if err := read.Close(); err != nil {
		t.Fatal(err)
	}
	if observed.err != nil {
		t.Fatal(observed.err)
	}
	if code != 0 || !observed.advancedBeforeCommand {
		t.Fatalf("code=%d, live advancement=%t, want 0/true; lines: %v", code, observed.advancedBeforeCommand, observed.lines)
	}
	updates := 0
	for _, line := range observed.lines {
		if strings.Contains(line, "event=update ") {
			updates++
		}
		if strings.Contains(line, "progress event=") && strings.Contains(line, "private-file-canary") {
			t.Fatalf("filename leaked in progress: %s", line)
		}
	}
	if limit := int(elapsed / progressInterval); updates > limit {
		t.Fatalf("updates=%d over %s, want at most %d", updates, elapsed, limit)
	}
	if stdout, _ := p.output(); stdout != "command-only" {
		t.Fatalf("stdout=%q, want command-only", stdout)
	}
}

func TestVerboseProgressGitContextAndPull(t *testing.T) {
	p := newInproc(t)
	installRealRsync(t, p)
	p.rootConfig(t, "\n[sync]\ngit_context = true\n")
	installFakeWorker(t)
	seedHistory(t, p)
	if code := run([]string{"-v", "--pull", "result.txt", "--", "sh", "-c", "printf artifact > result.txt; printf command-only"}); code != 0 {
		_, stderr := p.output()
		t.Fatalf("run = %d, want 0; stderr: %s", code, stderr)
	}
	stdout, stderr := p.output()
	if stdout != "command-only" {
		t.Fatalf("stdout=%q, want command-only", stdout)
	}
	assertProgressPhaseOrder(t, stderr, "mirror-verification", "git-context-preparation", "git-context-transfer", "git-context-proof", "command-execution-starting", "artifact-pull")
	data, err := os.ReadFile(filepath.Join(p.repo, "result.txt"))
	if err != nil || string(data) != "artifact" {
		t.Fatalf("artifact=%q, err=%v, want artifact/nil", data, err)
	}
}

func TestVerboseSyncProgressDuringLockContention(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "")
	w := installFakeWorker(t)
	workerDirs(t, w)
	held, _ := holdTargetWorkspaceLock(t)
	released := make(chan error, 1)
	go func() {
		time.Sleep(200 * time.Millisecond)
		released <- held.Release()
	}()
	code := run([]string{"sync", "-v"})
	if err := <-released; err != nil {
		t.Fatal(err)
	}
	_, stderr := p.output()
	if code != 0 {
		t.Fatalf("sync = %d, want 0; stderr: %s", code, stderr)
	}
	assertProgressPhaseOrder(t, stderr, "tool-convergence", "workspace-lock", "worker-exclusion", "mirror-transfer", "mirror-verification")
	if got := strings.Count(stderr, "rexec: waiting for the workspace lock"); got != 1 {
		t.Fatalf("wait notices=%d, want 1; stderr: %s", got, stderr)
	}
	if strings.Contains(stderr, "command-execution-starting") {
		t.Fatal("sync reported a command execution boundary")
	}
}

func TestVerboseProgressPreservesFailureStatuses(t *testing.T) {
	for _, tc := range []struct {
		name    string
		want    int
		arrange func(*testing.T, *fakeWorker)
		pull    bool
	}{
		{"sync", statusSyncFailure, func(t *testing.T, _ *fakeWorker) { t.Setenv("REXEC_TEST_RSYNC_EXIT", "12") }, false},
		{"transport before go-ahead", statusWorkerUnavailable, func(t *testing.T, _ *fakeWorker) { t.Setenv("REXEC_TEST_SSH_KILL_MATCH", "cd *") }, false},
		{"tools", statusSetupUnsatisfied, func(_ *testing.T, w *fakeWorker) { w.abortConverge = true }, false},
		{"pull", statusPullOnly, func(t *testing.T, _ *fakeWorker) { t.Setenv("REXEC_TEST_RSYNC_PULL_EXIT", "5") }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newInproc(t)
			p.rootConfig(t, "\n[tools]\ngo = \"1.26.5\"\n")
			w := installFakeWorker(t)
			tc.arrange(t, w)
			args := []string{"-v"}
			if tc.pull {
				args = append(args, "--pull", "result.txt")
			}
			args = append(args, "--", "sh", "-c", ": > result.txt")
			if code := run(args); code != tc.want {
				_, stderr := p.output()
				t.Fatalf("%s exit=%d, want %d; stderr: %s", tc.name, code, tc.want, stderr)
			}
			if stdout, _ := p.output(); stdout != "" {
				t.Fatalf("failure stdout=%q, want empty", stdout)
			}
		})
	}
}
