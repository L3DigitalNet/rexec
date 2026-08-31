package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/L3DigitalNet/remote-execution/internal/remote"
	"github.com/L3DigitalNet/remote-execution/internal/runlog"
)

// FR-031's holder-loss matrix: what losing the protected span costs at each
// point of one invocation (plan T10, REQ-021; proofs PV-T10-001 … PV-T10-004).
//
// Every case here stages the loss against ONE boundary — the client's own
// observation at the proven-hold decision — and never against the `exec`
// instant or the moment of the kill, because that observation is the only
// boundary FR-031 makes observable and therefore the only one an outcome may
// depend on (ERR-012, ERR-013).
//
// The fail-closed cases pause the wrapper BEFORE it emits its report, kill the
// holder there, and release the report only once the death has been reaped, so
// the report reaches a client that could already have seen the loss. The
// pass-through cases deliver the kill only AFTER the client has answered: at
// the wrapper's stamp lease, which the wrapper reaches only by having read the
// go-ahead, or from inside the requested command itself. No case is selected by
// when the kill landed relative to `exec`.
//
// "No command started" is asserted throughout by the requested command having
// left no side effect on the worker — the canary marker, the invocation
// scratch directory, the retrieved artifact — and never by inspecting a process
// table, which could not distinguish a command that has not started yet from
// one that has already finished.
//
// Requirements: Linux plus util-linux `flock(1)`, `/proc` (the staging kills a
// process tree it enumerates there) and the worker baseline tools the shipped
// scripts call. A host without them skips rather than fails: their absence is
// not a defect in the code under test.

// lossFlockShim returns a `flock` shim that kills the span holder's whole
// process tree at one named point of the WRAPPER's own sequence and then execs
// the real flock, so the kill is ordered against that sequence rather than
// against a sleep.
//
// Cross-file contract with internal/remote's ExclusionShellFunctions and with
// [runGroupLeaderScript]: the exclusion hold is taken with exactly `flock -s 7`
// and the stamp lease with exactly `flock -s 9`. The first `-s 7` of a run is
// the span holder's and the second is the wrapper's — the same counting
// [refusingSecondFlockShim] relies on — which is what lets one shim distinguish
// the two parties without either script knowing it is observed. A change to
// either call site silently disarms this staging.
//
// atReport selects the boundary: the wrapper's `-s 7`, which runs strictly
// before it prints the proven-hold report, or its `-s 9`, which it reaches only
// after having read the go-ahead the client committed to.
func lossFlockShim(flockBin, counter string, atReport bool) string {
	staging := "case \"$*\" in\n\"-s 9\")\n" + killHolderShell + ";;\nesac\n"
	if atReport {
		// The holder's own `-s 7` must go through untouched: killing it there
		// would be a loss the client could observe long before the decision
		// this case is about.
		staging = "case \"$*\" in\n\"-s 7\")\n" +
			"if [ -f " + shellQuote(counter) + " ]; then\n" + killHolderShell + "else\n: > " + shellQuote(counter) + "\nfi\n;;\nesac\n"
	}
	return "#!/bin/sh\n" + staging + "exec " + shellQuote(flockBin) + " \"$@\"\n"
}

// stageLossAt installs the pid-recording ssh and the shim that kills the
// recorded holder at one wrapper boundary.
func stageLossAt(t *testing.T, p *inproc, flockBin string, atReport bool) {
	t.Helper()
	stageHolderLoss(t, p)
	p.script(t, "flock", lossFlockShim(flockBin, filepath.Join(t.TempDir(), "flock-seen"), atReport))
}

// ---- PV-T10-001: a loss observed inside synchronization (ERR-012, §10.4) ----

// A loss observed at a synchronization boundary ends the invocation there at
// statusSyncFailure, and nothing beyond that boundary is transferred, started
// or retrieved (REQ-021, ERR-012).
//
// Both boundaries the client drains inside synchronization are exercised,
// because they are two distinct observation points with one required outcome:
// the transfer boundary and the Git-context materialization boundary that
// follows it. Each case requests `--pull`, so "nothing further" covers the
// retrieval as well as the command.
func TestLossDuringSyncEndsTheInvocationAndTransfersNothingFurther(t *testing.T) {
	t.Run("observed at the transfer boundary", func(t *testing.T) {
		exclusionFlock(t)
		p := newInproc(t)
		p.rootConfig(t, "")
		w := installFakeWorker(t)
		name, started := canary(t, p)
		stageExclusionObject(t, workspaceFor(w, t))
		stageHolderLoss(t, p)
		p.script(t, "rsync", `#!/bin/sh
set -u
printf '%s\n' "$*" >> "$REXEC_TEST_RSYNC_LOG"
`+killHolderShell+`
exit 0
`)

		code := run([]string{"--pull", "dist", "--", name})
		_, stderr := p.output()
		if code != statusSyncFailure {
			t.Fatalf("exit status = %d, want %d (stderr %q)", code, statusSyncFailure, stderr)
		}
		rec := onlyRecord(t, p)
		if rec.Outcome != string(reasonExclusionLost) || rec.Phase != phaseSync {
			t.Errorf("record outcome/phase = %q/%q, want %q/%q", rec.Outcome, rec.Phase, reasonExclusionLost, phaseSync)
		}
		if started() {
			t.Error("a lost span started the requested command")
		}
		assertNothingFurther(t, p, rec)
	})

	t.Run("observed at the Git-context boundary", func(t *testing.T) {
		exclusionFlock(t)
		p := newInproc(t)
		installRealRsync(t, p)
		p.rootConfig(t, "\n[sync]\ngit_context = true\n")
		w := installFakeWorker(t)
		seedHistory(t, p)
		name, started := canary(t, p)
		stageExclusionObject(t, workspaceFor(w, t))
		stageHolderLoss(t, p)
		// The kill rides on the Git-context transfer alone — the pass addressed
		// at the mirror's `.git` — so the mirror synchronization ahead of it
		// completes with the span intact and the loss can only be observed at
		// the second boundary. The transfers are real because the phase
		// verifies its own result with worker-side `git` reads, which a proxy
		// transferring nothing would fail for an unrelated reason.
		p.script(t, "rsync", strings.Replace(probingRsyncScript,
			"if \"$REXEC_TEST_FLOCK\"",
			"case \"$*\" in\n*worktree/.git*)\n"+killHolderShell+";;\nesac\nif \"$REXEC_TEST_FLOCK\"", 1))
		t.Setenv("REXEC_TEST_FLOCK", exclusionFlock(t))
		t.Setenv("REXEC_TEST_EXCLUSION_OBJECT", filepath.Join(workspaceFor(w, t), remote.ExclusionObjectName))
		t.Setenv("REXEC_TEST_PROBE_LOG", filepath.Join(t.TempDir(), "probe.log"))

		code := run([]string{"--pull", "dist", "--", name})
		_, stderr := p.output()
		if code != statusSyncFailure {
			t.Fatalf("exit status = %d, want %d (stderr %q)", code, statusSyncFailure, stderr)
		}
		rec := onlyRecord(t, p)
		if rec.Outcome != string(reasonExclusionLost) || rec.Phase != phaseGitContext {
			t.Errorf("record outcome/phase = %q/%q, want %q/%q", rec.Outcome, rec.Phase, reasonExclusionLost, phaseGitContext)
		}
		if started() {
			t.Error("a lost span started the requested command")
		}
		assertNothingFurther(t, p, rec)
	})
}

// assertNothingFurther holds ERR-012's "nothing further" to what the two
// transports were asked to do: the command wrapper was never launched, so no
// requested command and no retrieval followed the observation, and the record
// carries no command status.
func assertNothingFurther(t *testing.T, p *inproc, rec runlog.Record) {
	t.Helper()
	if cmds := p.sshCommands(t); strings.Contains(cmds, runGroupSentinel) {
		t.Errorf("the command wrapper was launched after the span was lost: %q", cmds)
	}
	for line := range strings.SplitSeq(strings.TrimSpace(p.rsyncCommands(t)), "\n") {
		// BuildPullArgs never emits --delete, so a transfer without it is either
		// the retrieval or the Git-context materialization, which is addressed at
		// the mirror's .git and belongs to synchronization.
		if line != "" && !strings.Contains(line, "--delete") && !strings.Contains(line, "worktree/.git") {
			t.Errorf("a retrieval ran after the span was lost: %q", line)
		}
	}
	if rec.CommandExitCode != nil {
		t.Errorf("recorded command status = %v, want none: no command ran", rec.CommandExitCode)
	}
	if rec.PullOutcome != "" {
		t.Errorf("pull_outcome = %q, want none: no retrieval was attempted", rec.PullOutcome)
	}
}

// ---- PV-T10-002: the loss is already observable, and nothing announced it ----

// With the holder dead and its channel closed before the report is released,
// and no asynchronous notification delivered to the client at all, the
// go-ahead is still withheld and the invocation ends at statusClientOrCancelled
// having started nothing (REQ-021, ERR-012, EC-032).
//
// This case is decisive against the one implementation ERR-012 must exclude: a
// client whose "already observed" test reduces to not looking. The holder
// writes exactly one protocol line in its life, at acquisition, and the client
// consumed it before this staging begins; the death that follows is therefore
// visible only to a client that deliberately drains its channel immediately
// before answering. Skipping that drain sends the go-ahead, starts the command,
// and fails every assertion below.
//
// The diagnostic is asserted too, and it is what separates a pass from a pass
// for the wrong reason: the client must fail because IT observed the loss, not
// because the wrapper could not prove its own hold — the wrapper's own hold is
// legitimate throughout, and it does report it.
func TestLossNoNotificationStillWithholdsTheGoAhead(t *testing.T) {
	flockBin := exclusionFlock(t)
	p := newInproc(t)
	p.rootConfig(t, "")
	w := installFakeWorker(t)
	name, started := canary(t, p)
	workspace := workspaceFor(w, t)
	stageExclusionObject(t, workspace)
	stageLossAt(t, p, flockBin, true)

	code := run([]string{"--pull", "dist", "--", name})
	_, stderr := p.output()
	if code != statusClientOrCancelled {
		t.Fatalf("exit status = %d, want %d (stderr %q)", code, statusClientOrCancelled, stderr)
	}
	rec := onlyRecord(t, p)
	if rec.Outcome != string(reasonExclusionLost) || rec.Phase != phaseExecute {
		t.Errorf("record outcome/phase = %q/%q, want %q/%q", rec.Outcome, rec.Phase, reasonExclusionLost, phaseExecute)
	}
	if started() {
		t.Error("the requested command ran although the span was already observed lost")
	}
	if !strings.Contains(stderr, "exclusion span was lost during "+phaseExecute) {
		t.Errorf("the diagnostic does not report a loss observed at the answer: %q", stderr)
	}
	if strings.Contains(stderr, "proved no hold") {
		t.Errorf("the wrapper, not the client, is blamed for the withheld go-ahead: %q", stderr)
	}
	// No side effect of any kind: the wrapper exits before it creates its own
	// invocation scratch, and no retrieval follows.
	if _, err := os.Stat(filepath.Join(workspace, scratchDirName)); err == nil {
		t.Error("the wrapper created invocation scratch although it started nothing")
	}
	if rec.CommandExitCode != nil || rec.PullOutcome != "" {
		t.Errorf("record = %+v, want no command status and no retrieval", rec)
	}
}

// ---- PV-T10-003: the pass-through side (ERR-013, ERR-007, EC-029 … EC-031) ----

// lossPassThroughStaging is one way of losing the holder strictly after the
// client answered. Both must produce the identical outcome, which is the point
// of the case: the classification follows the answer, never the kill.
type lossPassThroughStaging struct {
	name string

	// stage installs the staging and returns the requested command's script
	// body, which must exit 7.
	stage func(t *testing.T, p *inproc, flockBin string) string
}

func lossPassThroughStagings() []lossPassThroughStaging {
	return []lossPassThroughStaging{
		{
			// The kill lands at the wrapper's stamp lease, which it reaches
			// only by having read the go-ahead: the client had therefore
			// already committed to starting the command, and the command has
			// not run yet. This is EC-029's "sent but not yet execed" and, at
			// the same time, the negative control REQ-021 requires — a holder
			// killed just before a committed go-ahead is still pass-through,
			// never the fail-closed row.
			name: "go-ahead committed, command not yet started",
			stage: func(t *testing.T, p *inproc, flockBin string) string {
				stageLossAt(t, p, flockBin, false)
				return "exit 7\n"
			},
		},
		{
			name: "command already running",
			stage: func(t *testing.T, p *inproc, _ string) string {
				stageHolderLoss(t, p)
				return killHolderShell + "exit 7\n"
			},
		},
	}
}

// A loss observed only after the client answered never cancels the command and
// never makes the invocation completion-unknown: the command's own status
// passes through, warned and recorded, identically for both stagings (REQ-021,
// ERR-013, EC-029).
func TestLossPassThroughIsIdenticalForBothStagings(t *testing.T) {
	type outcome struct {
		code            int
		recordedOutcome string
		commandStatus   int
		remoteExecution string
		warned          bool
	}
	got := map[string]outcome{}
	for _, tc := range lossPassThroughStagings() {
		t.Run(tc.name, func(t *testing.T) {
			flockBin := exclusionFlock(t)
			p := newInproc(t)
			p.rootConfig(t, "")
			w := installFakeWorker(t)
			stageExclusionObject(t, workspaceFor(w, t))
			body := tc.stage(t, p, flockBin)
			p.script(t, "rexec-loses-the-span", "#!/bin/sh\n"+body)

			code := run([]string{"--", "rexec-loses-the-span"})
			_, stderr := p.output()
			rec := onlyRecord(t, p)
			status := -1
			if rec.CommandExitCode != nil {
				status = *rec.CommandExitCode
			}
			got[tc.name] = outcome{
				code:            code,
				recordedOutcome: rec.Outcome,
				commandStatus:   status,
				remoteExecution: rec.RemoteExecution,
				warned:          strings.Contains(stderr, "exclusion span ended"),
			}
			if code != 7 {
				t.Errorf("exit status = %d, want the command's own 7 (stderr %q)", code, stderr)
			}
			if rec.Outcome != string(reasonCommandExit) || rec.RemoteExecution != "started" {
				t.Errorf("record = %+v, want an observed command_exit", rec)
			}
			if status != 7 {
				t.Errorf("recorded command status = %d, want 7", status)
			}
			if !strings.Contains(stderr, "exclusion span ended") || !strings.Contains(stderr, "exited 7") {
				t.Errorf("the loss was not warned with the observed command status: %q", stderr)
			}
		})
	}
	// The equality is the requirement, not a summary of it: an implementation
	// that classified on when the kill landed would differ here even with every
	// per-case assertion above satisfied.
	stagings := lossPassThroughStagings()
	first, second := got[stagings[0].name], got[stagings[1].name]
	if len(got) == 2 && first != second {
		t.Errorf("the two pass-through stagings differ: %+v versus %+v", first, second)
	}
}

// A retrieval that the lost span no longer covers is refused before it begins
// and aborted in flight, at ERR-007's precedence, with the bytes already
// written left in place and disclosed (REQ-021, ERR-013, EC-030, EC-031).
//
// The two refusal points are staged apart, because they are two observation
// points and not one: EC-030's refusal is proved with the holder lost at the
// committed go-ahead, so the span was already gone before the retrieval could
// begin, while EC-031's abort is proved with the holder lost from inside the
// retrieval itself, which is the only staging in which a transfer that has
// already written bytes can be cut off.
func TestLossPassThroughRefusesTheRetrieval(t *testing.T) {
	// pullingRsyncKill writes one artifact byte into the destination, loses the
	// holder, and then blocks: the retrieval is genuinely in flight and can only
	// end by being aborted, which is EC-031 rather than a transfer that failed
	// on its own.
	const pullingRsyncKill = `#!/bin/sh
set -u
printf '%s\n' "$*" >> "$REXEC_TEST_RSYNC_LOG"
case "$*" in
*--delete*) exit 0 ;;
esac
printf 'partial' > "$REXEC_TEST_PARTIAL"
` + killHolderShell + `
while :; do
	sleep 0.05
done
`
	for _, tc := range []struct {
		name        string
		command     string
		rsync       string
		wantCode    int
		wantOutcome outcomeReason
		wantPartial bool
	}{
		{
			name:        "refused before it begins",
			command:     "exit 0\n",
			wantCode:    statusPullOnly,
			wantOutcome: reasonPullRefusedExclusionLost,
		},
		{
			// ERR-007's precedence: the command's own failure stays primary and
			// the refusal is recorded beside it.
			name:        "a failing command status stays primary",
			command:     "exit 3\n",
			wantCode:    3,
			wantOutcome: reasonCommandExit,
		},
		{
			// The command must create the requested path: a retrieval can only
			// be aborted in flight if it had something to retrieve.
			name:        "aborted in flight",
			command:     "mkdir -p dist\nexit 0\n",
			rsync:       pullingRsyncKill,
			wantCode:    statusPullOnly,
			wantOutcome: reasonPullRefusedExclusionLost,
			wantPartial: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			flockBin := exclusionFlock(t)
			p := newInproc(t)
			p.rootConfig(t, "")
			w := installFakeWorker(t)
			stageExclusionObject(t, workspaceFor(w, t))
			if tc.rsync == "" {
				stageLossAt(t, p, flockBin, false)
			} else {
				stageHolderLoss(t, p)
			}
			partial := filepath.Join(p.repo, "dist-partial")
			t.Setenv("REXEC_TEST_PARTIAL", partial)
			p.script(t, "rexec-loses-the-span", "#!/bin/sh\n"+tc.command)
			if tc.rsync != "" {
				p.script(t, "rsync", tc.rsync)
			}

			code := run([]string{"--pull", "dist", "--", "rexec-loses-the-span"})
			_, stderr := p.output()
			if code != tc.wantCode {
				t.Errorf("exit status = %d, want %d (stderr %q)", code, tc.wantCode, stderr)
			}
			rec := onlyRecord(t, p)
			if rec.PullOutcome != string(reasonPullRefusedExclusionLost) {
				t.Errorf("pull_outcome = %q, want %q", rec.PullOutcome, reasonPullRefusedExclusionLost)
			}
			if rec.Outcome != string(tc.wantOutcome) {
				t.Errorf("outcome = %q, want %q", rec.Outcome, tc.wantOutcome)
			}
			if tc.wantPartial {
				if _, err := os.Stat(partial); err != nil {
					t.Errorf("the aborted retrieval's bytes were removed: %v", err)
				}
				if !strings.Contains(stderr, "in flight") {
					t.Errorf("the diagnostic does not disclose an aborted retrieval: %q", stderr)
				}
			}
		})
	}
}

// Negative control: losing the command TRANSPORT instead of the holder is still
// ERR-006 completion-unknown and never an exclusion outcome (REQ-021, FR-011).
//
// The span holder stays alive throughout, so the only thing that ended is the
// connection carrying the command — the case an implementation that reclassified
// every ended invocation as a lost span would get wrong.
func TestLossPassThroughTransportLossStaysCompletionUnknown(t *testing.T) {
	exclusionFlock(t)
	p := newInproc(t)
	p.rootConfig(t, "")
	w := installFakeWorker(t)
	stageExclusionObject(t, workspaceFor(w, t))
	// The wrapper's remote command is the one that begins with `cd `, so only
	// the command transport is dropped: the holder's session is untouched.
	t.Setenv("REXEC_TEST_SSH_FAIL_MATCH", "cd *")

	code := run([]string{"--", "true"})
	_, stderr := p.output()
	if code != statusCompletionUnknown {
		t.Fatalf("exit status = %d, want %d (stderr %q)", code, statusCompletionUnknown, stderr)
	}
	rec := onlyRecord(t, p)
	if rec.Outcome != string(reasonCompletionUnknown) || rec.RemoteExecution != "possibly-started" {
		t.Errorf("record = %+v, want a completion-unknown outcome", rec)
	}
	if rec.Outcome == string(reasonExclusionLost) || rec.PullOutcome == string(reasonPullRefusedExclusionLost) {
		t.Error("a transport loss was classified as an exclusion outcome")
	}
}

// ---- PV-T10-004: the wrapper's hold is independent of the dead holder ----

// With the separate span holder dead under a running command, the wrapper's own
// hold still excludes both removers, and a concurrent `clean --cache` leaves
// the object and that hold intact while removing the stamp it targets
// (REQ-021, FR-031 **Execution hold**).
//
// `clean --all` is the discriminating half: it honours no stamp and no age, so
// the only thing that can keep the workspace from it is the exclusion hold the
// wrapper is holding on its own. The `clean --cache` half is the counterpart to
// plan D-015 — the stamp is an ordinary target whose inode this removal
// replaces, which is precisely why the stamp could never have been the lock.
func TestExecutionHoldIndependenceOfADeadHolder(t *testing.T) {
	flockBin := exclusionFlock(t)
	requireCustodyTooling(t)
	p := newInproc(t)
	p.rootConfig(t, "")
	w := installFakeWorker(t)
	workerDirs(t, w)
	f := newCleanFixture(t, w)
	root := w.layout.Workspaces
	base := filepath.Base(f.workspace)
	fixture := stageWrapperFixture(t, f.workspace)
	stamp := filepath.Join(f.workspace, remote.WorkspaceStampName)
	if err := os.WriteFile(stamp, nil, 0o600); err != nil {
		t.Fatalf("stage the workspace stamp: %v", err)
	}

	// A real holder, acquired against the same object and then killed: the
	// separate party FR-031 says the execution hold must not depend on is
	// therefore genuinely gone, not merely absent.
	holder, out := startHolderProcess(t, root, f.workspace, "")
	awaitHold(t, out)
	if err := holder.Process.Kill(); err != nil {
		t.Fatalf("kill the span holder: %v", err)
	}
	_ = holder.Wait()

	// The command reports that it is running and then blocks until this test
	// releases it, so every assertion below is made at a staged point inside
	// the command's lifetime rather than at a guessed instant.
	g := newGate(t)
	argv := groupedArgv([]string{"sh", "-c", g.shell()},
		filepath.Join(f.workspace, scratchDirName, "rexec-inv-1"), stamp, fixture.hold)
	cmd := exec.Command(argv[0], argv[1:]...) // #nosec G204 -- the argv is built by the code under test.
	cmd.Stdin = fixture.preamble("")
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start the wrapper: %v", err)
	}
	wrapperDone := make(chan error, 1)
	go func() { wrapperDone <- cmd.Wait() }()
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	g.await(t)

	// The stamp the wrapper refreshed is fresh again, so a candidate aged past
	// the cutoff is restaged: without it `reclaim` would keep the workspace for
	// its age and the case would prove nothing about the hold.
	old := time.Now().Add(-24 * time.Hour)
	if err := os.Chtimes(stamp, old, old); err != nil {
		t.Fatalf("age the stamp: %v", err)
	}

	if got := runReclaimAt(t, reclaimWorkspacesScript, root, "", base); got != outcomeActive {
		t.Errorf("reclaim outcome under a dead holder's live wrapper = %q, want %q", got, outcomeActive)
	}
	if got := runCleanAll(t, root, "", base); got != outcomeActive {
		t.Errorf("clean --all outcome = %q, want %q", got, outcomeActive)
	}
	mustExist(t, f.workspace, "a workspace whose command was still running")

	if code := run([]string{"clean", "--cache"}); code != 0 {
		_, stderr := p.output()
		t.Fatalf("clean --cache exit status = %d, want 0 (stderr %q)", code, stderr)
	}
	mustBeGone(t, stamp, "clean --cache left the stamp it targets")
	body, err := os.ReadFile(fixture.object) // #nosec G304 -- the test's own staged object.
	if err != nil || strings.TrimSpace(string(body)) != fixture.triple.Token {
		t.Fatalf("clean --cache did not leave the exclusion object intact: %v", err)
	}
	if probeExclusive(t, flockBin, fixture.object) {
		t.Error("the wrapper's hold did not survive clean --cache")
	}
	select {
	case err := <-wrapperDone:
		t.Fatalf("the wrapper exited while its command was still blocked: %v", err)
	default:
	}

	g.release(t)
	if err := <-wrapperDone; err != nil {
		t.Fatalf("the wrapper failed: %v", err)
	}
	// Released by the wrapper's own exit and by nothing else: with the holder
	// dead since before the command started, its hold was the only one left.
	if !waitForRelease(t, flockBin, fixture.object) {
		t.Error("the exclusion object is still held after the wrapper exited")
	}
	// Control for both removals above: the same command against the same
	// workspace now removes it. Without it, a workspace kept for an unrelated
	// reason — an unreadable root, a name the removers never matched — would
	// look exactly like a workspace the execution hold protected.
	if got := runCleanAll(t, root, "", base); got != outcomeRemoved {
		t.Errorf("clean --all outcome after the wrapper exited = %q, want %q", got, outcomeRemoved)
	}
	mustBeGone(t, f.workspace, "a workspace whose command had finished")
}
