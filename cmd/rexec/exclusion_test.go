package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/L3DigitalNet/remote-execution/internal/config"
	"github.com/L3DigitalNet/remote-execution/internal/lock"
	"github.com/L3DigitalNet/remote-execution/internal/remote"
	"github.com/L3DigitalNet/remote-execution/internal/runlog"
)

// FR-031's run-mode protected span, proved against a real filesystem.
//
// These tests are not simulations of the lock: the harness's fake ssh `eval`s
// the remote command locally, so internal/remote's holder script really runs,
// really opens the exclusion object, and really takes a `flock` on it. Every
// exclusion assertion below is therefore made with util-linux `flock(1)` from a
// second process against the same inode, which is exactly the oracle a
// concurrent `reclaim` would use.
//
// Requirements: Linux plus util-linux `flock(1)`. The holder script needs
// `/proc/self/fd` for its descriptor verification and `timeout`, `stat`,
// `readlink` and `od` besides, all of which the Debian worker baseline
// guarantees and which FR-030's removal already required; a host without them
// skips rather than fails, because their absence is not a defect in this code.

// exclusionFlock resolves the real util-linux flock, or skips.
//
// It must be called before any test installs a `flock` shim into the harness's
// bin directory, which is first on PATH: the shim execs this same path, and a
// lookup made afterwards would resolve to the shim and recurse.
func exclusionFlock(t *testing.T) string {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("the exclusion protocol is specified against the Linux worker baseline")
	}
	bin, err := exec.LookPath("flock")
	if err != nil {
		t.Skipf("util-linux flock is required to observe the exclusion object: %v", err)
	}
	return bin
}

// stageExclusionObject creates a workspace already carrying a well-formed
// exclusion object, and returns its path.
//
// The object must be present and its token complete, because that is what sends
// the holder down the ordinary object-present path: its first blocking operation
// is then the shared `flock`, with the arbitration lock never taken and no
// bootstrap step in between. A workspace staged without the object would make
// the holder bootstrap instead, and the blocked wait these tests stage would
// never happen.
func stageExclusionObject(t *testing.T, workspace string) string {
	t.Helper()
	if err := os.MkdirAll(workspace, 0o700); err != nil {
		t.Fatalf("stage workspace %s: %v", workspace, err)
	}
	object := filepath.Join(workspace, remote.ExclusionObjectName)
	token := strings.Repeat("ab", remote.ExclusionTokenLength/2)
	if err := os.WriteFile(object, []byte(token+"\n"), 0o600); err != nil {
		t.Fatalf("stage exclusion object %s: %v", object, err)
	}
	return object
}

// holdExclusive takes a legitimate exclusive flock on the object and returns
// the release. It is the fixture a shared acquirer must wait behind, standing
// in for a `reclaim` that reached the object first.
func holdExclusive(t *testing.T, object string) func() {
	t.Helper()
	f, err := os.Open(object) // #nosec G304 -- the path is the test's own staged object.
	if err != nil {
		t.Fatalf("open exclusion object: %v", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatalf("take the fixture's exclusive hold: %v", err)
	}
	var once sync.Once
	release := func() {
		once.Do(func() {
			_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
			_ = f.Close()
		})
	}
	t.Cleanup(release)
	return release
}

// probeExclusive reports whether an independent process can take the object
// exclusively right now, on its first attempt and without waiting.
//
// A separate process is required rather than an in-process syscall: flock is
// held per open file description, and the fixture's own descriptor lives in
// this test binary.
func probeExclusive(t *testing.T, flockBin, object string) bool {
	t.Helper()
	return exec.Command(flockBin, "-n", "-x", object, "-c", "true").Run() == nil // #nosec G204 -- flockBin is resolved from PATH by the test.
}

// waitForRelease waits, bounded, for the object to become exclusively
// lockable, and reports whether it did.
func waitForRelease(t *testing.T, flockBin, object string) bool {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if probeExclusive(t, flockBin, object) {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

// ---- PV-T3-001: one uninterrupted span across every phase ----

// probingRsyncScript is gitcontext_test.go's real-rsync proxy with an
// independent exclusive probe of the exclusion object prepended, so every
// transfer the lifecycle performs — the synchronization passes, the Git-context
// materialization, and the `--pull` retrieval — records whether a remover could
// have taken the workspace at that moment.
//
// The transfers are real because the Git-context phase verifies its own result
// with worker-side `git` reads: a proxy that transferred nothing would fail
// that phase for a reason unrelated to the span. The probe's own binary and
// paths arrive in environment variables, following the same rule as the proxy
// it extends — nothing derived from the ambient PATH is written into a file.
//
// Phase tags: the Git-context passes are addressed at the mirror's `.git`,
// every other `--delete` pass is the mirror synchronization, and a pass without
// `--delete` is the retrieval (BuildPullArgs never emits it).
const probingRsyncScript = `#!/bin/sh
set -u
printf '%s\n' "$*" >> "$REXEC_TEST_RSYNC_LOG"
case "$*" in
*worktree/.git*) rexec_phase=git_context ;;
*--delete*) rexec_phase=push ;;
*) rexec_phase=pull ;;
esac
if "$REXEC_TEST_FLOCK" -n -x "$REXEC_TEST_EXCLUSION_OBJECT" -c true >/dev/null 2>&1; then
	printf 'acquired %s\n' "$rexec_phase" >> "$REXEC_TEST_PROBE_LOG"
else
	printf 'excluded %s\n' "$rexec_phase" >> "$REXEC_TEST_PROBE_LOG"
fi
n=$#
i=0
while [ "$i" -lt "$n" ]; do
	case "$1" in
	--rsh=*) : ;;
	"$REXEC_TEST_FAKE_HOST":*) set -- "$@" "${1#*:}" ;;
	*) set -- "$@" "$1" ;;
	esac
	shift
	i=$(( i + 1 ))
done
exec "$REXEC_TEST_REAL_RSYNC" "$@"
`

func TestExclusionSpanExcludesRemovalUntilTheInvocationEnds(t *testing.T) {
	flockBin := exclusionFlock(t)
	p := newInproc(t)
	installRealRsync(t, p)
	p.rootConfig(t, "\n[sync]\ngit_context = true\n")
	w := installFakeWorker(t)
	seedHistory(t, p)

	workspace := workspaceFor(w, t)
	object := filepath.Join(workspace, remote.ExclusionObjectName)
	probeLog := filepath.Join(t.TempDir(), "probe.log")
	t.Setenv("REXEC_TEST_FLOCK", flockBin)
	t.Setenv("REXEC_TEST_EXCLUSION_OBJECT", object)
	t.Setenv("REXEC_TEST_PROBE_LOG", probeLog)
	p.script(t, "rsync", probingRsyncScript)

	// The requested command probes from the execution phase, which is the one
	// phase no transfer covers, and creates the directory `--pull` retrieves so
	// that the retrieval phase is reached with a real source.
	command := "mkdir -p dist && { " + flockBin + " -n -x " + object + " -c true >/dev/null 2>&1" +
		" && printf 'acquired command\\n' >> " + probeLog +
		" || printf 'excluded command\\n' >> " + probeLog + "; }"

	if code := run([]string{"--pull", "dist", "--", "sh", "-c", command}); code != 0 {
		_, stderr := p.output()
		t.Fatalf("exit status = %d, want 0 (stderr %q)", code, stderr)
	}

	probes := readLog(t, probeLog)
	if strings.Contains(probes, "acquired") {
		t.Errorf("an exclusive probe succeeded during the span: %q", probes)
	}
	// Every phase that touches the workspace must be represented, or the
	// absence of "acquired" would prove nothing.
	for _, want := range []string{"excluded push", "excluded git_context", "excluded command", "excluded pull"} {
		if !strings.Contains(probes, want) {
			t.Errorf("probe log %q is missing %q; that phase was never probed", probes, want)
		}
	}
	// Released no earlier than after the last retrieved byte, and released
	// completely: the first attempt after the invocation must succeed.
	if !probeExclusive(t, flockBin, object) {
		t.Error("the exclusion object is still held after the invocation ended")
	}
}

// ---- PV-T3-002: acquisition failures, with ERR-012's status split ----

func TestExclusionAcquireFailureFailsBeforeAnyTransfer(t *testing.T) {
	for _, tc := range []struct {
		name string
		// stage prepares the failure and returns nothing; workspace is the
		// worker workspace directory this invocation maps to.
		stage      func(t *testing.T, workspace string)
		wantStatus int
		wantReason outcomeReason
	}{
		{
			// The worker answers the holder's channel with a dropped
			// connection, which is the unreachable-holder class: ssh's own 255
			// rather than any status the holder chose.
			name: "unreachable holder",
			stage: func(t *testing.T, _ string) {
				t.Setenv("REXEC_TEST_SSH_FAIL_MATCH", "*rexec-exclusion-holder*")
			},
			wantStatus: statusWorkerUnavailable,
			wantReason: reasonWorkerUnavailable,
		},
		{
			// A directory at the object's name is one of the four containment
			// rejections: the holder classifies it without opening it, exits
			// fail-closed, and repairs nothing. The worker was reachable and
			// answered, so this is the client-side side of the split.
			name: "object rejected by containment",
			stage: func(t *testing.T, workspace string) {
				if err := os.MkdirAll(filepath.Join(workspace, remote.ExclusionObjectName), 0o700); err != nil {
					t.Fatalf("stage a non-regular object: %v", err)
				}
			},
			wantStatus: statusClientOrCancelled,
			wantReason: reasonClientConfig,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exclusionFlock(t)
			p := newInproc(t)
			p.rootConfig(t, "")
			w := installFakeWorker(t)
			name, started := canary(t, p)
			tc.stage(t, workspaceFor(w, t))

			code := run([]string{"--", name})
			if code != tc.wantStatus {
				_, stderr := p.output()
				t.Errorf("exit status = %d, want %d (stderr %q)", code, tc.wantStatus, stderr)
			}
			if rec := onlyRecord(t, p); rec.Outcome != string(tc.wantReason) {
				t.Errorf("outcome = %q, want %q", rec.Outcome, tc.wantReason)
			}
			if rsyncs := p.rsyncCommands(t); rsyncs != "" {
				t.Errorf("an acquisition failure transferred something: %q", rsyncs)
			}
			if started() {
				t.Error("an acquisition failure started the requested command")
			}
		})
	}
}

// ---- PV-T3-003: release by holder-process death alone ----

// spanDeathHelperEnv carries the worker paths to the helper process below. Its
// presence is what tells that test it is the helper rather than an ordinary
// case of the suite.
const spanDeathHelperEnv = "REXEC_TEST_SPAN_DEATH_HELPER"

// TestExclusionSpanDeathHelperProcess is the client that gets killed.
//
// It is a separate process precisely because the proof is about a client that
// dies without running anything: no defer, no trap, and no cleanup command can
// be reached by SIGKILL, so a release that depended on one would never happen.
// It acquires the span through the same acquireSpan the lifecycle uses, reports
// that it holds it, and then blocks until it is killed.
func TestExclusionSpanDeathHelperProcess(t *testing.T) {
	spec := os.Getenv(spanDeathHelperEnv)
	if spec == "" {
		t.Skip("not the span-death helper process")
	}
	fields := strings.Split(spec, string(os.PathListSeparator))
	if len(fields) != 4 {
		t.Fatalf("malformed helper specification %q", spec)
	}
	root, workspace, worktree, ready := fields[0], fields[1], fields[2], fields[3]

	rc := &runContext{client: &remote.Client{
		Host: fakeHost,
		SSH:  config.SSHConfig{BatchMode: true, ConnectTimeoutSeconds: 1},
	}}
	span, err := rc.acquireSpan(context.Background(), root, runPaths{workspace: workspace, worktree: worktree})
	if err != nil {
		t.Fatalf("acquire the span: %v", err)
	}
	if !remote.ValidGenerationToken(span.triple.Token) {
		t.Fatalf("the span holder reported no usable generation token")
	}
	if err := os.WriteFile(ready, []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil { // #nosec G703 -- ready is a path the parent test created inside its own t.TempDir.
		t.Fatalf("report the held span: %v", err)
	}
	// Long enough that the parent's kill always arrives first, bounded so a
	// parent that never kills cannot leave this process behind.
	time.Sleep(2 * time.Minute)
}

func TestExclusionSpanDeathReleasesTheHold(t *testing.T) {
	flockBin := exclusionFlock(t)
	// The package directory, captured before the harness chdirs into its
	// sandbox: the helper re-executes this test binary, whose TestMain builds
	// the rexec binary from the module and would fail from a sandbox that is a
	// Git repository without a go.mod.
	moduleDir, wdErr := os.Getwd()
	if wdErr != nil {
		t.Fatalf("getwd: %v", wdErr)
	}
	// The environment as it was before the harness redirected HOME and the XDG
	// roots into a temporary sandbox. The helper needs the developer's real
	// HOME, because TestMain rebuilds the package and would otherwise populate a
	// fresh module cache inside a t.TempDir that cannot then be removed.
	pristineEnv := os.Environ()
	p := newInproc(t)
	p.rootConfig(t, "")

	root := filepath.Join(t.TempDir(), "workspaces")
	workspace := filepath.Join(root, "client-workspace")
	worktree := filepath.Join(workspace, worktreeDirName)
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatalf("create the workspaces root: %v", err)
	}
	ready := filepath.Join(t.TempDir(), "held")

	helper := exec.Command(os.Args[0], "-test.run=TestExclusionSpanDeathHelperProcess", "-test.timeout=150s") // #nosec G204,G702 -- re-executes this test binary with fixed flags; no caller input reaches the argv.
	helper.Dir = moduleDir
	// Later entries win, so the harness's PATH and transport log are layered
	// over the pristine environment: the helper must reach the fake ssh and
	// leave its evidence where this test reads it.
	helper.Env = append(pristineEnv,
		"PATH="+os.Getenv("PATH"),
		"REXEC_TEST_SSH_LOG="+p.sshLog,
		"REXEC_TEST_SSH_ARGV_LOG="+p.sshArgvLog,
		spanDeathHelperEnv+"="+strings.Join(
			[]string{root, workspace, worktree, ready}, string(os.PathListSeparator)))
	var helperOutput strings.Builder
	helper.Stdout = &helperOutput
	helper.Stderr = &helperOutput
	if err := helper.Start(); err != nil {
		t.Fatalf("start the span-death helper: %v", err)
	}
	defer func() { _ = helper.Process.Kill() }()

	waitForFile(ready)
	object := filepath.Join(workspace, remote.ExclusionObjectName)
	if readPID(t, ready) == 0 {
		_ = helper.Process.Kill()
		_ = helper.Wait()
		t.Fatalf("the helper never reported a held span: %s", helperOutput.String())
	}
	if probeExclusive(t, flockBin, object) {
		t.Fatal("the exclusion object was removable while the span was held")
	}

	// SIGKILL: the client runs no code after this point, so any release that
	// followed can only have come from the worker-side holder's own death.
	sshBefore := p.sshCommands(t)
	if err := helper.Process.Kill(); err != nil {
		t.Fatalf("kill the client: %v", err)
	}
	_ = helper.Wait()

	if !waitForRelease(t, flockBin, object) {
		t.Error("the exclusion hold survived the client's death")
	}
	if after := p.sshCommands(t); after != sshBefore {
		t.Errorf("a command reached the transport after the client was killed:\nbefore %q\nafter  %q", sshBefore, after)
	}
}

// ---- PV-T3-004: cancellation while blocked in the shared flock wait ----

// blockedFlockShim reports the holder's own progress at the one point this
// proof needs: the instant it enters the shared `flock` wait, its lstat,
// read-only open and descriptor verification already complete.
//
// It is a shim rather than a sleep because the staging must be deterministic.
// The marker records the holder shell's pid and the pid that becomes `flock`
// itself, so the test can afterwards prove both were reaped rather than left
// running. `exec` preserves the inherited descriptor 7 the holder opened and
// the pid the marker just published.
//
// Cross-file contract with internal/remote's ExclusionShellFunctions and holder
// script: the matched argv is exactly the `flock -s 7` the object-present path
// runs. If that call site changes shape, this shim stops matching and the case
// degrades into a timeout rather than a failure, which is why the test also
// asserts the marker appeared.
func blockedFlockShim(flockBin, marker string) string {
	return `#!/bin/sh
case "$*" in
"-s 7")
	printf '%s %s\n' "$PPID" "$$" > ` + marker + `.tmp
	mv -- ` + marker + `.tmp ` + marker + `
	;;
esac
exec ` + flockBin + ` "$@"
`
}

func TestExclusionSharedLockCancellation(t *testing.T) {
	t.Run("span holder blocked on a legitimate exclusive hold", func(t *testing.T) {
		flockBin := exclusionFlock(t)
		p := newInproc(t)
		p.rootConfig(t, "")
		w := installFakeWorker(t)
		name, started := canary(t, p)

		workspace := workspaceFor(w, t)
		object := stageExclusionObject(t, workspace)
		releaseFixture := holdExclusive(t, object)

		marker := filepath.Join(t.TempDir(), "blocked")
		p.script(t, "flock", blockedFlockShim(flockBin, marker))

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go func() {
			waitForFile(marker)
			// The blocked state is established from the holder's own report plus
			// the fixture's hold still being in force — never from a sleep.
			if probeExclusive(t, flockBin, object) {
				t.Error("the fixture's exclusive hold was not in force when the caller was cancelled")
			}
			cancel()
		}()

		code, err := cmdRunTarget(ctx, targetInvocation{argv: []string{name}})

		// (a) The holder really reached the shared wait; without this the
		// assertions below could all pass for a run that never got there.
		blocked := readLog(t, marker)
		if blocked == "" {
			t.Fatal("the holder never reported entering the shared flock wait")
		}

		// (c) ERR-008, not ERR-012: nothing failed to acquire and no acquired
		// hold was observed lost.
		if code != statusClientOrCancelled {
			t.Errorf("exit status = %d, want %d", code, statusClientOrCancelled)
		}
		if err == nil {
			t.Error("a cancelled acquisition reported no diagnostic")
		}
		rec := onlyRecord(t, p)
		if rec.Outcome != string(reasonPreCommandCancelled) {
			t.Errorf("outcome = %q, want %q", rec.Outcome, reasonPreCommandCancelled)
		}
		stdout, stderr := p.output()
		history := readLog(t, filepath.Join(p.repo, runlog.DirName, runlog.HistoryName))
		for what, text := range map[string]string{"stdout": stdout, "stderr": stderr, "history": history} {
			if strings.Contains(text, "exclusion_lost") {
				t.Errorf("%s reports exclusion_lost for a cancelled wait: %q", what, text)
			}
		}

		// (d) Nothing transferred and no side effect of the requested command.
		if rsyncs := p.rsyncCommands(t); rsyncs != "" {
			t.Errorf("a cancelled acquisition transferred something: %q", rsyncs)
		}
		if _, statErr := os.Stat(filepath.Join(workspace, worktreeDirName)); statErr == nil {
			t.Error("a cancelled acquisition created the mirror directory")
		}
		if started() {
			t.Error("a cancelled acquisition started the requested command")
		}

		// (e) The holder shell and the flock process it was blocked in are
		// reaped, not left running.
		fields := strings.Fields(blocked)
		if len(fields) != 2 {
			t.Fatalf("malformed progress report %q", blocked)
		}
		for i, label := range []string{"holder shell", "flock wait"} {
			pid, convErr := strconv.Atoi(fields[i])
			if convErr != nil {
				t.Fatalf("malformed %s pid in %q: %v", label, blocked, convErr)
			}
			if processAlive(pid) {
				t.Errorf("the %s (pid %d) survived the cancellation", label, pid)
			}
		}

		// (f) Every lock the invocation took is released, including the
		// client-side sidecar the span does not replace.
		rc, ctxErr := newRunContext()
		if ctxErr != nil {
			t.Fatalf("newRunContext: %v", ctxErr)
		}
		lockFile, lockErr := rc.lockPath()
		if lockErr != nil {
			t.Fatalf("lockPath: %v", lockErr)
		}
		held, lockErr := lock.Acquire(context.Background(), lockFile, false)
		if lockErr != nil {
			t.Errorf("the workspace lock was not released: %v", lockErr)
		} else {
			_ = held.Release()
		}

		// (g) The object itself carries no residual descriptor or lock: once
		// the fixture drops its own hold, an independent exclusive probe
		// succeeds on its first attempt.
		releaseFixture()
		if !probeExclusive(t, flockBin, object) {
			t.Error("an exclusive probe failed on its first attempt after the fixture released")
		}
	})
}
