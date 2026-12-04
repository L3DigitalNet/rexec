package main

// Run and sync multiplexing lifecycle (spec FR-038, FR-040, ERR-014, EC-037,
// EC-038; plan T5, PV-T5-001 and PV-T5-002).
//
// Every case drives the real lifecycle through the harness's fake OpenSSH
// client, whose multiplexing layer (harness_test.go fakeSSHMux) answers the
// master, `-O check` and `-O exit` invocations and can kill the master as a
// named phase begins. The in-process fakeWorker answers the worker protocol,
// so the compatibility probe opens no ssh session; "the master starts before
// worker.Probe" is therefore observed from the fakeWorker's own op log.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/L3DigitalNet/rexec/internal/config"
	"github.com/L3DigitalNet/rexec/internal/remote"
	"github.com/L3DigitalNet/rexec/internal/runlog"
	"github.com/L3DigitalNet/rexec/internal/shell"
	"github.com/L3DigitalNet/rexec/internal/worker"
)

// masterExitClause is the fixed part of the FR-040 diagnostic clause closeMux
// appends (app.go withMasterExit).
const masterExitClause = "ssh multiplexing master had exited"

// muxEntry is one of the two operations that own a master.
type muxEntry struct {
	name   string
	invoke func(ctx context.Context) (int, error)
}

func muxRunEntry(argv ...string) muxEntry {
	return muxEntry{name: "run", invoke: func(ctx context.Context) (int, error) {
		return cmdRunTarget(ctx, targetInvocation{argv: argv})
	}}
}

func muxSyncEntry() muxEntry {
	return muxEntry{name: "sync", invoke: func(ctx context.Context) (int, error) {
		return cmdSyncTarget(ctx, targetInvocation{sub: "sync"})
	}}
}

// masterPIDs returns the pid of every master the fake layer started, in order.
func (p *inproc) masterPIDs(t *testing.T) []int {
	t.Helper()
	var pids []int
	for line := range strings.SplitSeq(p.muxEvents(t), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[0] != "master" {
			continue
		}
		pid, err := strconv.Atoi(fields[1])
		if err != nil {
			t.Fatalf("mux log line %q carries no pid: %v", line, err)
		}
		pids = append(pids, pid)
	}
	return pids
}

// muxReport is the context every failed assertion prints.
func (p *inproc) muxReport(t *testing.T) string {
	t.Helper()
	_, stderr := p.output()
	return "\nmux log:\n" + p.muxEvents(t) + "\nstderr:\n" + stderr
}

// assertMuxTornDown checks the FR-038 end state after an invocation returned:
// no master process or anything in its session survives, no fake master is
// still registered, and no control directory is left under the base.
func assertMuxTornDown(t *testing.T, p *inproc) {
	t.Helper()
	for _, pid := range p.masterPIDs(t) {
		// The master's session leader is reaped by the client before closeMux
		// returns; its background sleep is reparented and reaped by init a
		// moment later, so the group is polled rather than read once.
		deadline := time.Now().Add(5 * time.Second)
		for syscall.Kill(-pid, 0) == nil || syscall.Kill(pid, 0) == nil {
			if time.Now().After(deadline) {
				t.Errorf("fake master %d or a process of its session outlived the invocation%s", pid, p.muxReport(t))
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	if left, err := os.ReadDir(p.muxState); err != nil || len(left) != 0 {
		t.Errorf("fake master state after the invocation = %v (err %v), want none%s", left, err, p.muxReport(t))
	}
	entries, err := os.ReadDir(p.controlBase)
	if err != nil {
		t.Fatalf("read the control-directory base: %v", err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "rexec-mux-") {
			t.Errorf("control directory %s outlived the invocation%s", e.Name(), p.muxReport(t))
		}
	}
}

// waitForMaster blocks until the fake layer logged a master start, or for at
// most ten seconds. It runs off the test goroutine, so it reports nothing
// itself: a master that never started fails the caller's own assertions.
func waitForMaster(p *inproc) {
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if data, err := os.ReadFile(p.muxLog); err == nil && strings.Contains(string(data), "master ") {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// muxKillCommand is a shell fragment that kills the master from inside the
// requested command. The variables are passed inline because the command
// runs under the declared environment, not the harness's.
func muxKillCommand(p *inproc) string {
	return "REXEC_TEST_MUX_STATE=" + shell.Quote(p.muxState) +
		" REXEC_TEST_MUX_LOG=" + shell.Quote(p.muxLog) +
		" " + shell.Quote(filepath.Join(p.muxBin, "rexec-test-mux-kill"))
}

// killingWorker kills the master from inside one protocol operation, which
// is a moment with no ssh session in flight: the death the next session must
// find and replace (EC-037). before runs first, so a case can arm the
// replacement's own failure.
type killingWorker struct {
	*fakeWorker
	t      *testing.T
	p      *inproc
	op     string
	before func()
	done   bool
}

func (k *killingWorker) Run(ctx context.Context, op worker.Op) (int, error) {
	if op.Name == k.op && !k.done {
		k.done = true
		if k.before != nil {
			k.before()
		}
		// #nosec G204 -- the helper is the script this harness installed.
		if out, err := exec.Command(filepath.Join(k.p.muxBin, "rexec-test-mux-kill")).CombinedOutput(); err != nil {
			k.t.Errorf("kill the master during %s: %v: %s", op.Name, err, out)
		}
	}
	return k.fakeWorker.Run(ctx, op)
}

func installKillingWorker(t *testing.T, p *inproc, op string, before func()) *fakeWorker {
	t.Helper()
	w := installFakeWorker(t)
	k := &killingWorker{fakeWorker: w, t: t, p: p, op: op, before: before}
	newWorkerTransport = func(*remote.Client) worker.Transport { return k }
	return w
}

// PV-T5-001, ERR-014: every first-contact failure maps to its status and
// reason, before the compatibility probe and before any worker session, and
// leaves nothing behind.
func TestMuxFirstContactFailuresFollowERR014(t *testing.T) {
	for _, entry := range []muxEntry{muxRunEntry("true"), muxSyncEntry()} {
		for _, tc := range []struct {
			name       string
			arrange    func(t *testing.T, p *inproc)
			cancel     bool
			wantStatus int
			wantReason outcomeReason
			wantDiag   string
			wantMaster bool
		}{
			{
				name: "no usable control-directory base",
				arrange: func(t *testing.T, _ *inproc) {
					previous := controlDirOptions
					controlDirOptions = func() remote.ControlDirOptions {
						opts := previous()
						opts.RuntimeDir = ""
						opts.FallbackBase = filepath.Join(t.TempDir(), "absent")
						return opts
					}
					t.Cleanup(func() { controlDirOptions = previous })
				},
				wantStatus: statusClientOrCancelled,
				wantReason: reasonClientConfig,
				wantDiag:   "no usable control directory base",
			},
			{
				name: "ssh cannot be started",
				arrange: func(t *testing.T, _ *inproc) {
					// git stays reachable for workspace discovery; ssh does not
					// exist at all.
					real, err := exec.LookPath("git")
					if err != nil {
						t.Skipf("git is required: %v", err)
					}
					dir := t.TempDir()
					if err := os.WriteFile(filepath.Join(dir, "git"), []byte("#!/bin/sh\nexec "+real+" \"$@\"\n"), 0o700); err != nil { // #nosec G306 -- the shim must be executable.
						t.Fatal(err)
					}
					t.Setenv("PATH", dir)
				},
				wantStatus: statusClientOrCancelled,
				wantReason: reasonClientConfig,
				wantDiag:   "ssh multiplexing master",
			},
			{
				name:       "master exits before it is ready",
				arrange:    func(t *testing.T, _ *inproc) { t.Setenv("REXEC_TEST_MUX_MASTER", "fail") },
				wantStatus: statusWorkerUnavailable,
				wantReason: reasonWorkerUnavailable,
				wantDiag:   "Permission denied (publickey)",
				wantMaster: true,
			},
			{
				name:       "cancelled during the readiness wait",
				arrange:    func(t *testing.T, _ *inproc) { t.Setenv("REXEC_TEST_MUX_MASTER", "hang") },
				cancel:     true,
				wantStatus: statusClientOrCancelled,
				wantReason: reasonPreCommandCancelled,
				wantDiag:   "interrupted during " + phaseCompatibility,
				wantMaster: true,
			},
		} {
			t.Run(entry.name+"/"+tc.name, func(t *testing.T) {
				exclusionFlock(t)
				p := newInproc(t)
				p.rootConfig(t, "")
				w := installFakeWorker(t)
				tc.arrange(t, p)

				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				waited := make(chan struct{})
				if tc.cancel {
					go func() {
						defer close(waited)
						waitForMaster(p)
						cancel()
					}()
				} else {
					close(waited)
				}
				code, err := entry.invoke(ctx)
				cancel()
				<-waited

				if code != tc.wantStatus {
					t.Errorf("exit status = %d (%v), want %d%s", code, err, tc.wantStatus, p.muxReport(t))
				}
				if err == nil || !strings.Contains(err.Error(), tc.wantDiag) {
					t.Errorf("diagnostic = %v, want it to contain %q", err, tc.wantDiag)
				}
				if rec := onlyRecord(t, p); rec.Outcome != string(tc.wantReason) || rec.Phase != phaseCompatibility {
					t.Errorf("record outcome/phase = %q/%q, want %q/%q", rec.Outcome, rec.Phase, tc.wantReason, phaseCompatibility)
				}
				if got := len(p.masterPIDs(t)); (got == 1) != tc.wantMaster || got > 1 {
					t.Errorf("masters started = %d, want %d%s", got, map[bool]int{true: 1}[tc.wantMaster], p.muxReport(t))
				}
				// First contact means first: the compatibility probe never ran
				// and no worker session was opened.
				if len(w.ops) != 0 {
					t.Errorf("worker protocol ops = %v, want none before the master is ready", w.ops)
				}
				if got := p.sshCommands(t); got != "" {
					t.Errorf("worker sessions = %q, want none", got)
				}
				if got := p.rsyncCommands(t); got != "" {
					t.Errorf("transfers = %q, want none", got)
				}
				assertMuxTornDown(t, p)
			})
		}
	}
}

// PV-T5-001, EC-037 and EC-038: a master that died before the span is
// replaced by the next session and the invocation proceeds; a replacement
// that fails is that session's own connection failure; after the span no
// replacement is ever started.
func TestMuxReplacesTheMasterOnlyBeforeTheSpan(t *testing.T) {
	t.Run("before the span the next session replaces it", func(t *testing.T) {
		exclusionFlock(t)
		p := newInproc(t)
		p.rootConfig(t, "")
		installKillingWorker(t, p, "compatibility", nil)

		code, err := cmdRunTarget(context.Background(), targetInvocation{argv: []string{"true"}})
		if code != 0 || err != nil {
			t.Fatalf("exit status = %d (%v), want 0 after a replacement%s", code, err, p.muxReport(t))
		}
		if got := len(p.masterPIDs(t)); got != 2 {
			t.Errorf("masters started = %d, want the original and one replacement%s", got, p.muxReport(t))
		}
		diagnostics := readLog(t, filepath.Join(p.repo, runlog.DirName, runlog.DiagnosticsName))
		if !strings.Contains(diagnostics, "replacement ready") {
			t.Errorf("diagnostics.log records no replacement (ERR-014):\n%s", diagnostics)
		}
		assertMuxTornDown(t, p)
	})

	t.Run("a failed replacement is the needing session's connection failure", func(t *testing.T) {
		exclusionFlock(t)
		p := newInproc(t)
		p.rootConfig(t, "")
		installKillingWorker(t, p, "compatibility", func() { t.Setenv("REXEC_TEST_MUX_MASTER", "fail") })

		code, err := cmdRunTarget(context.Background(), targetInvocation{argv: []string{"true"}})
		// Each unsealed session retries the replacement and, when it fails,
		// still runs guarded and fails as its own connection failure. The
		// advisory argv0 probe tolerates that; the span holder's acquisition
		// does not, and an unreachable holder is ERR-012's 20 in the layout
		// phase — the same answer a direct connection failing there gives.
		if !slices.ContainsFunc(p.sessionArgvs(t), func(argv string) bool { return strings.Contains(argv, "rexec-exclusion-holder") }) {
			t.Fatal("the span holder's acquisition was never attempted")
		}
		if code != statusWorkerUnavailable {
			t.Errorf("exit status = %d (%v), want %d%s", code, err, statusWorkerUnavailable, p.muxReport(t))
		}
		if rec := onlyRecord(t, p); rec.Outcome != string(reasonWorkerUnavailable) || rec.Phase != phaseLayout {
			t.Errorf("record outcome/phase = %q/%q, want %q/%q", rec.Outcome, rec.Phase, reasonWorkerUnavailable, phaseLayout)
		}
		if got := len(p.masterPIDs(t)); got < 2 {
			t.Errorf("masters started = %d, want the original and at least one failed replacement%s", got, p.muxReport(t))
		}
		if err == nil || !strings.Contains(err.Error(), masterExitClause) {
			t.Errorf("diagnostic = %v, want the master-exit clause", err)
		}
		if strings.Contains(p.sshCommands(t), "rexec-run") {
			t.Error("the command wrapper was reached after the replacement failed")
		}
		assertMuxTornDown(t, p)
	})

	t.Run("after the span it is never replaced", func(t *testing.T) {
		exclusionFlock(t)
		p := newInproc(t)
		p.rootConfig(t, "")
		installFakeWorker(t)
		// The master dies as synchronization's last transfer succeeds, so
		// the command wrapper is the first session to find it gone: an
		// unsealed binding would replace it there and the run would succeed
		// (the negative control), a sealed one must let the session fail
		// guarded — 20, before the go-ahead.
		t.Setenv("REXEC_TEST_MUX_KILL_RSYNC_AFTER", "*--itemize-changes*")

		code, err := cmdRunTarget(context.Background(), targetInvocation{argv: []string{"true"}})
		if code != statusWorkerUnavailable {
			t.Errorf("exit status = %d (%v), want %d%s", code, err, statusWorkerUnavailable, p.muxReport(t))
		}
		if rec := onlyRecord(t, p); rec.Phase != phaseExecute {
			t.Errorf("record phase = %q, want %q: the death must be found by the command wrapper", rec.Phase, phaseExecute)
		}
		if got := len(p.masterPIDs(t)); got != 1 {
			t.Errorf("masters started = %d, want exactly 1 — a sealed binding must never replace%s", got, p.muxReport(t))
		}
		assertMuxTornDown(t, p)
	})

	t.Run("after the span sync never replaces it either", func(t *testing.T) {
		exclusionFlock(t)
		p := newInproc(t)
		p.rootConfig(t, "\n[sync]\ngit_context = true\n")
		installFakeWorker(t)
		// sync runs no command, so the first session after its last
		// synchronization transfer is the Git-context materialization's.
		// The status is 22 whether or not that session is replaced (the
		// fake rsync materializes nothing), so the master count alone is
		// the discriminator here.
		t.Setenv("REXEC_TEST_MUX_KILL_RSYNC_AFTER", "*--delete-delay*--itemize-changes*")

		code, err := cmdSyncTarget(context.Background(), targetInvocation{sub: "sync"})
		if code != statusSyncFailure {
			t.Errorf("exit status = %d (%v), want %d%s", code, err, statusSyncFailure, p.muxReport(t))
		}
		if rec := onlyRecord(t, p); rec.Phase != phaseGitContext {
			t.Errorf("record phase = %q, want %q", rec.Phase, phaseGitContext)
		}
		if !strings.Contains(p.muxEvents(t), "killed ") {
			t.Errorf("the staged master death never happened%s", p.muxReport(t))
		}
		if got := len(p.masterPIDs(t)); got != 1 {
			t.Errorf("masters started = %d, want exactly 1 — a sealed binding must never replace%s", got, p.muxReport(t))
		}
		assertMuxTornDown(t, p)
	})
}

// PV-T5-001, FR-040 and EC-038: a master death is classified exactly as a
// killed direct transport in the same phase, and the diagnostic says the
// master exited. The after-the-go-ahead case is the negative control for the
// before-the-go-ahead one: the same death one decision later must be 23, never
// 20.
func TestMuxMasterDeathIsClassifiedByPhase(t *testing.T) {
	for _, tc := range []struct {
		name        string
		config      string
		gitHistory  bool
		realRsync   bool
		entry       func(p *inproc) muxEntry
		env         map[string]string
		wantStatus  int
		wantReasons []outcomeReason
		wantPhase   string
	}{
		{
			name:        "run: synchronization",
			entry:       func(*inproc) muxEntry { return muxRunEntry("true") },
			env:         map[string]string{"REXEC_TEST_MUX_KILL_RSYNC": "push"},
			wantStatus:  statusSyncFailure,
			wantReasons: []outcomeReason{reasonSyncFailure},
			wantPhase:   phaseSync,
		},
		{
			name:        "sync: synchronization",
			entry:       func(*inproc) muxEntry { return muxSyncEntry() },
			env:         map[string]string{"REXEC_TEST_MUX_KILL_RSYNC": "push"},
			wantStatus:  statusSyncFailure,
			wantReasons: []outcomeReason{reasonSyncFailure},
			wantPhase:   phaseSync,
		},
		{
			name:        "run: Git-context materialization",
			config:      "\n[sync]\ngit_context = true\n",
			gitHistory:  true,
			entry:       func(*inproc) muxEntry { return muxRunEntry("true") },
			realRsync:   true,
			env:         map[string]string{"REXEC_TEST_MUX_KILL_MATCH": "*rexec-mkdir*"},
			wantStatus:  statusSyncFailure,
			wantReasons: []outcomeReason{reasonGitContextFailure},
			wantPhase:   phaseGitContext,
		},
		{
			name:        "sync: Git-context materialization",
			config:      "\n[sync]\ngit_context = true\n",
			gitHistory:  true,
			entry:       func(*inproc) muxEntry { return muxSyncEntry() },
			realRsync:   true,
			env:         map[string]string{"REXEC_TEST_MUX_KILL_MATCH": "*rexec-mkdir*"},
			wantStatus:  statusSyncFailure,
			wantReasons: []outcomeReason{reasonGitContextFailure},
			wantPhase:   phaseGitContext,
		},
		{
			name:        "run: execution before the go-ahead",
			entry:       func(*inproc) muxEntry { return muxRunEntry("true") },
			env:         map[string]string{"REXEC_TEST_MUX_KILL_MATCH": "*rexec-run*"},
			wantStatus:  statusWorkerUnavailable,
			wantReasons: []outcomeReason{reasonWorkerUnavailable},
			wantPhase:   phaseExecute,
		},
		{
			name: "run: execution after the go-ahead",
			entry: func(p *inproc) muxEntry {
				return muxRunEntry("sh", "-c", muxKillCommand(p)+"; exit 0")
			},
			wantStatus:  statusCompletionUnknown,
			wantReasons: []outcomeReason{reasonCompletionUnknown},
			wantPhase:   phaseExecute,
		},
		{
			// The command succeeded, so ERR-007's precedence makes the
			// retrieval's failure own the status. Whether the client
			// attributes it to the transfer or to the span is the ERR-013
			// precedence between pull_failure and pull_refused_exclusion_lost;
			// both are 24.
			name: "run: retrieval",
			entry: func(*inproc) muxEntry {
				return muxEntry{name: "run", invoke: func(ctx context.Context) (int, error) {
					return cmdRunTarget(ctx, targetInvocation{
						argv: []string{"sh", "-c", "mkdir -p dist"},
						opts: targetOptions{pull: []string{"dist"}},
					})
				}}
			},
			env:         map[string]string{"REXEC_TEST_MUX_KILL_RSYNC": "pull"},
			wantStatus:  statusPullOnly,
			wantReasons: []outcomeReason{reasonPullFailure, reasonPullRefusedExclusionLost},
			wantPhase:   phasePull,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exclusionFlock(t)
			p := newInproc(t)
			p.rootConfig(t, tc.config)
			installFakeWorker(t)
			if tc.realRsync {
				installRealRsync(t, p)
			}
			if tc.gitHistory {
				seedHistory(t, p)
			}
			for k, v := range tc.env {
				t.Setenv(k, v)
			}

			code, err := tc.entry(p).invoke(context.Background())

			if code != tc.wantStatus {
				t.Errorf("exit status = %d (%v), want %d%s", code, err, tc.wantStatus, p.muxReport(t))
			}
			rec := onlyRecord(t, p)
			if !slices.Contains(tc.wantReasons, outcomeReason(rec.Outcome)) || rec.Phase != tc.wantPhase {
				t.Errorf("record outcome/phase = %q/%q, want one of %v in %q", rec.Outcome, rec.Phase, tc.wantReasons, tc.wantPhase)
			}
			if err == nil || !strings.Contains(err.Error(), masterExitClause) {
				t.Errorf("diagnostic = %v, want the master-exit clause %q", err, masterExitClause)
			}
			if !strings.Contains(p.muxEvents(t), "killed ") {
				t.Errorf("the staged master death never happened%s", p.muxReport(t))
			}
			if got := len(p.masterPIDs(t)); got != 1 {
				t.Errorf("masters started = %d, want 1: no replacement after the span%s", got, p.muxReport(t))
			}
			assertMuxTornDown(t, p)
		})
	}
}

// PV-T5-001: teardown runs on success, on a classified failure and on
// caller cancellation after the command may have started, and leaves no
// master, socket or control directory (FR-038).
func TestMuxTeardownOnEveryControlledExit(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		exclusionFlock(t)
		p := newInproc(t)
		p.rootConfig(t, "")
		installFakeWorker(t)
		if code, err := cmdRunTarget(context.Background(), targetInvocation{argv: []string{"true"}}); code != 0 {
			t.Fatalf("exit status = %d (%v), want 0%s", code, err, p.muxReport(t))
		}
		if !strings.Contains(p.muxEvents(t), "op exit ") {
			t.Errorf("teardown never asked the master to exit%s", p.muxReport(t))
		}
		assertMuxTornDown(t, p)
	})

	t.Run("classified failure", func(t *testing.T) {
		exclusionFlock(t)
		p := newInproc(t)
		p.rootConfig(t, "")
		installFakeWorker(t)
		t.Setenv("REXEC_TEST_RSYNC_EXIT", "23")
		if code, err := cmdRunTarget(context.Background(), targetInvocation{argv: []string{"true"}}); code != statusSyncFailure {
			t.Fatalf("exit status = %d (%v), want %d%s", code, err, statusSyncFailure, p.muxReport(t))
		} else if strings.Contains(err.Error(), masterExitClause) {
			t.Errorf("diagnostic = %v, want no master-exit clause while the master was live", err)
		}
		assertMuxTornDown(t, p)
	})

	t.Run("cancellation after the command may have started", func(t *testing.T) {
		exclusionFlock(t)
		p := newInproc(t)
		p.rootConfig(t, "")
		installFakeWorker(t)
		started := filepath.Join(t.TempDir(), "started")
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		waited := make(chan struct{})
		go func() {
			defer close(waited)
			waitForFile(started)
			cancel()
		}()
		// The marker must be non-empty: waitForFile ignores an empty file.
		code, err := cmdRunTarget(ctx, targetInvocation{argv: []string{"sh", "-c", "echo started > " + shell.Quote(started) + "; exec sleep 30"}})
		<-waited
		// D-008's order: the remote group termination and the span release
		// both precede the teardown, because both may still ride the master.
		diagnostics := readLog(t, filepath.Join(p.repo, runlog.DirName, runlog.DiagnosticsName))
		teardown := strings.Index(diagnostics, "ssh multiplexing master torn down")
		for _, before := range []string{"terminating remote process group", "exclusion span released"} {
			if at := strings.Index(diagnostics, before); at < 0 || teardown < 0 || at > teardown {
				t.Errorf("diagnostics.log has %q at %d and the teardown at %d, want it first:\n%s", before, at, teardown, diagnostics)
			}
		}
		if code != statusCompletionUnknown {
			t.Errorf("exit status = %d (%v), want %d%s", code, err, statusCompletionUnknown, p.muxReport(t))
		}
		if rec := onlyRecord(t, p); rec.Outcome != string(reasonCompletionUnknownCancelled) {
			t.Errorf("record outcome = %q, want %q", rec.Outcome, reasonCompletionUnknownCancelled)
		}
		assertMuxTornDown(t, p)
	})
}

// PV-T5-002: exactly one master per run and per sync, and every session of
// theirs carries the FR-040 options and guard.
func TestMuxOneMasterPerRunAndSync(t *testing.T) {
	for _, entry := range []muxEntry{muxRunEntry("true"), muxSyncEntry()} {
		t.Run(entry.name, func(t *testing.T) {
			exclusionFlock(t)
			p := newInproc(t)
			p.rootConfig(t, "")
			installFakeWorker(t)
			if code, err := entry.invoke(context.Background()); code != 0 {
				t.Fatalf("exit status = %d (%v), want 0%s", code, err, p.muxReport(t))
			}
			pids := p.masterPIDs(t)
			if len(pids) != 1 {
				t.Fatalf("masters started = %d, want exactly 1%s", len(pids), p.muxReport(t))
			}
			master := ""
			for line := range strings.SplitSeq(p.muxEvents(t), "\n") {
				if strings.HasPrefix(line, "master ") {
					master = line
				}
			}
			controlPath := ""
			for field := range strings.FieldsSeq(master) {
				if after, ok := strings.CutPrefix(field, "ControlPath="); ok {
					controlPath = after
				}
			}
			if !strings.HasPrefix(controlPath, p.controlBase+"/rexec-mux-") {
				t.Errorf("master ControlPath = %q, want one under %s (FR-039)", controlPath, p.controlBase)
			}
			sessions := p.sessionArgvs(t)
			if len(sessions) == 0 {
				t.Fatal("the invocation opened no worker session")
			}
			want := "-o ControlMaster=no -o ControlPath=" + controlPath + " -o ControlPersist=no -o ProxyCommand=false -- " + fakeHost + " "
			for _, argv := range sessions {
				if !strings.Contains(argv, want) {
					t.Errorf("session argv %q does not carry %q", firstLine(argv), want)
				}
			}
			for line := range strings.SplitSeq(strings.TrimSpace(p.rsyncCommands(t)), "\n") {
				if !strings.Contains(line, "-o ControlPath="+controlPath+" -o ControlPersist=no -o ProxyCommand=false") {
					t.Errorf("rsync remote shell %q does not ride the master", line)
				}
			}
			assertMuxTornDown(t, p)
		})
	}
}

// PV-T5-002, WH-006 and plan D-005: every other operation starts no master
// and keeps the released argv — the unbound Client's — byte for byte.
func TestMuxOtherOperationsKeepTheReleasedArgv(t *testing.T) {
	released := (&remote.Client{Host: fakeHost, SSH: config.SSHConfig{
		BatchMode: true, ConnectTimeoutSeconds: 1, ServerAliveIntervalSeconds: 15, ServerAliveCountMax: 3,
	}}).SSHArgs("")
	// Everything between "ssh" and the remote command, which is what the
	// argv log holds ahead of that command.
	prefix := strings.Join(released[1:len(released)-1], " ") + " "

	for _, args := range [][]string{{"doctor"}, {"clean", "--all"}, {"path"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			exclusionFlock(t)
			p := newInproc(t)
			p.rootConfig(t, "\n[provision.debian]\npackages = [\"rsync\"]\n")
			w := installFakeWorker(t)
			workerDirs(t, w)
			debianWorker(t, "rsync")

			code := run(args)

			if got := p.muxEvents(t); got != "" {
				t.Errorf("rexec %v made multiplexing invocations:\n%s", args, got)
			}
			argvs := p.sessionArgvs(t)
			for _, argv := range argvs {
				if !strings.HasPrefix(argv, prefix) {
					t.Errorf("rexec %v session argv %q, want the released prefix %q", args, firstLine(argv), prefix)
				}
			}
			if args[0] != "path" && len(argvs) == 0 {
				_, stderr := p.output()
				t.Errorf("rexec %v (exit %d) opened no session, so the argv comparison is vacuous; stderr: %s", args, code, stderr)
			}
			assertMuxTornDown(t, p)
		})
	}
}

// releasedHistoryFields is the history.jsonl field set before multiplexing
// (plan PV-T5-002), captured by running TestMuxHistoryFieldSetIsUnchanged's
// four invocations on the code without the lifecycle wiring, whose
// internal/runlog and cmd/rexec/runlog.go are unchanged since rev-110. Every
// record carries every field (none is omitempty), so one set serves all four.
// A changed set fails here before it reaches a reader of the file.
var releasedHistoryFields = []string{
	"argv", "artifacts", "command_exit_code", "command_mode", "converge_ms", "cpus_detected",
	"duration_ms", "exec_ms", "exit_code", "failure_kind", "git_context_ms", "host",
	"invocation_id", "jobs_effective", "lock_wait_ms", "mode", "outcome", "parallel_injected",
	"phase", "preflight_ms", "pull_ms", "pull_outcome", "reason", "rel_dir", "remote_execution",
	"started_at", "sync_ms", "sync_passes", "tools_installed", "tools_warm", "ts", "version",
	"workspace_id",
}

// PV-T5-002: the master adds no history field on success, on a failure, or
// on a first-contact failure, whose record must look like the released
// record of the same status and phase.
func TestMuxHistoryFieldSetIsUnchanged(t *testing.T) {
	for _, tc := range []struct {
		name    string
		arrange func(t *testing.T, w *fakeWorker)
		args    []string
	}{
		{name: "run success", args: []string{"--", "true"}},
		{
			name:    "run synchronization failure",
			arrange: func(t *testing.T, _ *fakeWorker) { t.Setenv("REXEC_TEST_RSYNC_EXIT", "23") },
			args:    []string{"--", "true"},
		},
		{
			// Released: the compatibility probe's own transport failure.
			// Multiplexed: the master's, at the same phase and status.
			name: "run first-contact availability",
			arrange: func(t *testing.T, w *fakeWorker) {
				w.failOp = "compatibility"
				t.Setenv("REXEC_TEST_MUX_MASTER", "fail")
			},
			args: []string{"--", "true"},
		},
		{name: "sync success", args: []string{"sync"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exclusionFlock(t)
			p := newInproc(t)
			p.rootConfig(t, "")
			w := installFakeWorker(t)
			if tc.arrange != nil {
				tc.arrange(t, w)
			}
			code := run(tc.args)

			if got := historyFieldSet(t, p); !slices.Equal(got, releasedHistoryFields) {
				t.Errorf("history.jsonl fields = %q, want the released %q", got, releasedHistoryFields)
			}
			// The first-contact case only proves something if it failed
			// where the released one did.
			if tc.name == "run first-contact availability" {
				if rec := onlyRecord(t, p); code != statusWorkerUnavailable || rec.Phase != phaseCompatibility {
					t.Errorf("exit %d in phase %q, want %d in %q", code, rec.Phase, statusWorkerUnavailable, phaseCompatibility)
				}
			}
		})
	}
}

// historyFieldSet returns the sorted top-level keys of the one record in
// history.jsonl, read as raw JSON so that a field runlog.Record does not
// declare would still be seen.
func historyFieldSet(t *testing.T, p *inproc) []string {
	t.Helper()
	f, err := os.Open(filepath.Join(p.repo, runlog.DirName, runlog.HistoryName))
	if err != nil {
		t.Fatalf("open history: %v", err)
	}
	defer func() { _ = f.Close() }()
	scanner := bufio.NewScanner(f)
	var keys []string
	records := 0
	for scanner.Scan() {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(scanner.Bytes(), &fields); err != nil {
			t.Fatalf("history line %q: %v", scanner.Text(), err)
		}
		records++
		for k := range fields {
			keys = append(keys, k)
		}
	}
	if err := scanner.Err(); err != nil && !errors.Is(err, os.ErrClosed) {
		t.Fatalf("read history: %v", err)
	}
	if records != 1 {
		t.Fatalf("history holds %d records, want 1", records)
	}
	slices.Sort(keys)
	return keys
}
