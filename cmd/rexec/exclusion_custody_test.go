package main

import (
	"bufio"
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/L3DigitalNet/rexec/internal/remote"
	"github.com/L3DigitalNet/rexec/internal/workspace"
)

// FR-031's arbitration, its two removal custodies, and its mixed-fleet
// behaviour, proved adversarially against a real filesystem (plan T11,
// REQ-022 and REQ-023; proofs PV-T11-001 … PV-T11-006).
//
// Nothing here simulates a lock. Every case runs the shipped worker scripts —
// internal/remote's holder, reclaim.go's removal, and manage.go's `clean --all`
// removal — through a real `sh` against a real workspaces root, and makes every
// exclusion assertion with util-linux `flock(1)` from an independent process,
// which is exactly the oracle the other party would use.
//
// The races are STAGED, never timed. A stub shadowing one of the tools a script
// calls announces that the script has reached a named point and then blocks
// until this test releases it, which is what turns "the remover acquires inside
// the creator's unlock interval" into a deterministic sequence rather than a
// hope. T11's invariants forbid the alternative: a case in which the remover
// fails to acquire in that interval proves nothing and must not pass.
//
// Requirements: Linux plus the worker baseline SPEC-8T82 fixes — `sh`, GNU
// coreutils (`mv`, `rm`, `stat`, `readlink`, `od`, `timeout`, `sleep` with a
// fractional argument), GNU `find`, util-linux `flock(1)` new enough for `-E`,
// and `/proc/self/fd`. A host without one of them skips: its absence is not a
// defect in the code under test.

// requireCustodyTooling skips unless every tool the two custodies and the
// holder need is present.
func requireCustodyTooling(t *testing.T) {
	t.Helper()
	requireShellTooling(t)
	for _, tool := range []string{"flock", "timeout", "readlink", "od", "sleep", "du", "awk"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("worker baseline tool %s is not available here: %v", tool, err)
		}
	}
	if _, err := os.Stat("/proc/self/fd"); err != nil {
		t.Skipf("/proc/self/fd is not available here: %v", err)
	}
}

// ---- staging primitives ----

// gate is a rendezvous between this test and a worker-side shell stub: the stub
// creates `reached` when it arrives at the staged point, then blocks until this
// test creates `open`.
//
// Two files rather than one, and no sleep on the test's side: the pause point
// is established by the stub's own report, so a case can never pass because a
// timing guess happened to hold. The stub blocks with a poll loop because a
// POSIX shell has no portable wait-for-file primitive; the poll interval only
// bounds how long the staged interval outlives the release.
type gate struct{ reached, open string }

func newGate(t *testing.T) gate {
	t.Helper()
	dir := t.TempDir()
	return gate{reached: filepath.Join(dir, "reached"), open: filepath.Join(dir, "open")}
}

// shell renders the snippet a stub embeds at the point to be paused. It uses no
// external command other than `sleep`, because several call sites shadow `mv`
// or `rm` and a stub calling the shadowed name would recurse into itself.
func (g gate) shell() string {
	return "printf 'x\\n' > " + shellQuote(g.reached) + "\n" +
		"while [ ! -e " + shellQuote(g.open) + " ]; do sleep 0.05; done\n"
}

// boundedShell releases its own wait if the test dies before opening the gate.
// --foreground leaves the watchdog's child in the holder's process group, so
// the registered cleanup can stop the whole fixture before TempDir runs.
func (g gate) boundedShell() string {
	wait := "while [ ! -e " + shellQuote(g.open) + " ]; do sleep 0.05; done"
	return "printf 'x\\n' > " + shellQuote(g.reached) + "\n" +
		"timeout --foreground --kill-after=2s 30s sh -c " + shellQuote(wait) + " || exit 124\n"
}

// await blocks until the stub reports arrival, and fails the case if it never
// does: every assertion downstream is about what is true AT that point, so a
// case that never reached it must not go on to pass.
func (g gate) await(t *testing.T) {
	t.Helper()
	waitForFile(g.reached)
	if _, err := os.Stat(g.reached); err != nil {
		t.Fatalf("the staged pause point was never reached: %v", err)
	}
}

func (g gate) release(t *testing.T) {
	t.Helper()
	if err := os.WriteFile(g.open, []byte("x"), 0o600); err != nil {
		t.Fatalf("release the staged pause: %v", err)
	}
}

// scriptResult is one worker script's whole answer.
type scriptResult struct {
	out    string
	stderr string
	code   int
	err    error
}

// startShell starts one of the shipped worker scripts asynchronously, so a test
// can stage a second party against it while it is paused.
//
// stubDir, when non-empty, is prepended to PATH: that is how a case shadows one
// tool the script calls without disturbing the others.
func startShell(t *testing.T, script, argv0, stubDir string, args ...string) (*exec.Cmd, <-chan scriptResult) {
	t.Helper()
	cmd := exec.Command("sh", append([]string{"-c", script, argv0}, args...)...) // #nosec G204 -- the script is a package constant and every argument is this test's own fixture path.
	cmd.Env = os.Environ()
	if stubDir != "" {
		cmd.Env = append(cmd.Env, "PATH="+stubDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start %s: %v", argv0, err)
	}
	done := make(chan scriptResult, 1)
	go func() {
		err := cmd.Wait()
		done <- scriptResult{out: stdout.String(), stderr: stderr.String(), code: cmd.ProcessState.ExitCode(), err: err}
	}()
	return cmd, done
}

// awaitScript waits for a started script and fails the case on a nonzero exit:
// both removal scripts classify every outcome and exit 0, so a nonzero status
// is a broken fixture rather than an outcome.
func awaitScript(t *testing.T, done <-chan scriptResult, what string) string {
	t.Helper()
	select {
	case res := <-done:
		if res.code != 0 {
			t.Fatalf("%s exited %d (%v):\n%s\n%s", what, res.code, res.err, res.out, res.stderr)
		}
		return res.out
	case <-time.After(90 * time.Second):
		t.Fatalf("%s never finished", what)
		return ""
	}
}

// reclaimCutoff1h is the cutoff every case here passes to a removal script: one
// hour ago, which is [reclaimMinimumAge] and the floor the specification makes
// load-bearing for the publication interval.
func reclaimCutoff1h() string {
	return strconv.FormatInt(time.Now().Add(-reclaimMinimumAge).Unix(), 10)
}

// reclaimOutcome extracts the outcome the removal script reported for one name.
func reclaimOutcome(t *testing.T, out, name string) string {
	t.Helper()
	for _, r := range matchReclaimOutcomes([]string{name}, out) {
		if r.name == name {
			return r.outcome
		}
	}
	t.Fatalf("the removal reported nothing for %q in %q", name, out)
	return ""
}

// runReclaimAt runs the shipped removal script synchronously against root.
func runReclaimAt(t *testing.T, script, root, stubDir, name string) string {
	t.Helper()
	_, done := startShell(t, script, "reclaim-test", stubDir, root, reclaimCutoff1h(), name)
	return reclaimOutcome(t, awaitScript(t, done, "reclaim"), name)
}

// runCleanAll runs the shipped `clean --all` removal script synchronously. Its
// answer is one bare outcome token on one line, not a NUL-framed pair.
func runCleanAll(t *testing.T, root, stubDir, base string) string {
	t.Helper()
	_, done := startShell(t, cleanWorkspaceScript, "rexec-clean-workspace", stubDir, root, base)
	return strings.TrimSpace(awaitScript(t, done, "clean --all"))
}

// probeLocked reports whether an independent process can take path exclusively
// right now, without waiting. A separate process is required: an flock is held
// per open file description, and this test binary's own descriptors are not the
// worker's.
func probeLocked(t *testing.T, path string) bool {
	t.Helper()
	return exec.Command("flock", "-n", "-x", path, "-c", "true").Run() != nil // #nosec G204 -- flock is resolved from PATH and the operand is this test's own fixture path.
}

// startHolderProcess starts internal/remote's real holder script against one
// workspace and returns it with a reader on its stdout.
//
// The holder is driven directly rather than through the client, because these
// cases stage the interior of its publication sequence: the stub PATH must
// reach the holder's own `flock` calls and nothing else.
func startHolderProcess(t *testing.T, root, workspaceDir, stubDir string) (*exec.Cmd, *bufio.Reader) {
	t.Helper()
	cmd := exec.Command("sh", "-c", remote.ExclusionHolderScript(), "rexec-exclusion-holder", // #nosec G204 -- the script is internal/remote's own constant and every operand is this test's fixture.
		root,
		workspaceDir,
		filepath.Join(workspaceDir, "tree"),
		filepath.Join(workspaceDir, remote.WorkspaceStampName),
		remote.ExclusionObjectPath(workspaceDir),
		remote.ExclusionReadySentinel,
		strconv.Itoa(int(remote.ExclusionOpenVerifyDeadline.Seconds())),
	)
	cmd.Env = os.Environ()
	if stubDir != "" {
		cmd.Env = append(cmd.Env, "PATH="+stubDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	}
	// The holder releases by dying, so its stdin is held open for the whole
	// case and closed by the cleanup below; nothing is ever written to it.
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("holder stdin: %v", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("holder stdout: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start the holder: %v", err)
	}
	t.Cleanup(func() {
		_ = stdin.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	return cmd, bufio.NewReader(stdout)
}

// awaitHold reads the holder's readiness line and returns the generation token
// it published, failing the case if the holder never reported a hold.
func awaitHold(t *testing.T, out *bufio.Reader) string {
	t.Helper()
	type read struct {
		line string
		err  error
	}
	ch := make(chan read, 1)
	go func() {
		line, err := out.ReadString('\n')
		ch <- read{line, err}
	}()
	select {
	case r := <-ch:
		if r.err != nil {
			t.Fatalf("the holder reported no hold: %v", r.err)
		}
		rest, ok := strings.CutPrefix(strings.TrimSpace(r.line), remote.ExclusionReadySentinel)
		if !ok {
			t.Fatalf("the holder wrote something other than a readiness line")
		}
		fields := strings.Fields(rest)
		if len(fields) != 3 || !remote.ValidGenerationToken(fields[2]) {
			t.Fatalf("the holder reported a malformed identity of %d fields", len(fields))
		}
		return fields[2]
	case <-time.After(60 * time.Second):
		t.Fatal("the holder never reported a hold")
		return ""
	}
}

// gatedToolStub installs a shim for tool that pauses at the gate when its
// argument list matches pattern, then execs the real tool.
//
// The real tool is resolved by absolute path before the stub directory reaches
// any PATH, so the shim cannot recurse into itself.
func gatedToolStub(t *testing.T, dir, tool, pattern string, g gate, log, note string) {
	t.Helper()
	real := mustLookPath(t, tool)
	body := "#!/bin/sh\ncase \"$*\" in\n" + pattern + ")\n"
	if log != "" {
		body += "printf '%s\\n' " + shellQuote(note) + " >> " + shellQuote(log) + "\n"
	}
	body += g.shell() + ";;\nesac\nexec " + shellQuote(real) + " \"$@\"\n"
	writeStubAt(t, dir, tool, body)
}

// ---- PV-T11-001: bootstrap arbitration against a paused remover (EC-028, D-017) ----

// A remover that has already observed the candidate's object absent is
// committed to the objectless custody, and no object created afterwards binds
// it — which is precisely why the absence must be re-checked under the root
// hold rather than trusted from before it.
//
// The pause is staged inside `flock -x 6`: the remover has classified the
// candidate as objectless (its object-bearing attempt exited 66 without any
// lock) and is about to take the arbitration lock. A complete bootstrap then
// lands in that interval. On resuming, the remover must find the object present
// under the root hold, hand the candidate back to the object-bearing custody,
// contend with the bootstrap's shared hold, and report the workspace in use at
// exit 0 with nothing renamed and nothing deleted.
//
// decoy churns a regular file at the workspaces root for the whole case: the
// arbiter is the root DIRECTORY's inode and no file at all (D-017), so
// unlinking and recreating an unrelated entry there must change no outcome.
func TestBootstrapArbitrationPausedRemoverFindsALandedBootstrap(t *testing.T) {
	for _, decoy := range []bool{false, true} {
		name := "plain"
		if decoy {
			name = "with a churning decoy at the workspaces root"
		}
		t.Run(name, func(t *testing.T) {
			requireCustodyTooling(t)

			root := t.TempDir()
			const base = "ws-arbitrated"
			dir := stageExclusionWorkspace(t, root, base, nil)

			if decoy {
				stop := churnDecoy(t, filepath.Join(root, "decoy"))
				defer stop()
			}

			g := newGate(t)
			stubDir := t.TempDir()
			gatedToolStub(t, stubDir, "flock", `"-x 6"`, g, "", "")

			_, done := startShell(t, reclaimWorkspacesScript, "reclaim-test", stubDir,
				root, reclaimCutoff1h(), base)
			g.await(t)

			// The bootstrap lands entirely inside the remover's staged pause:
			// it takes the root (free, because the remover has not reached it),
			// publishes the object, downgrades to its shared span hold and
			// releases the root, and is still holding when the remover resumes.
			_, out := startHolderProcess(t, root, dir, "")
			token := awaitHold(t, out)
			object := remote.ExclusionObjectPath(dir)
			if body, err := os.ReadFile(object); err != nil || !strings.Contains(string(body), token) { // #nosec G304 -- the path is this test's own fixture.
				t.Fatalf("the bootstrap published no object carrying its token: %v", err)
			}

			g.release(t)

			if got := reclaimOutcome(t, awaitScript(t, done, "reclaim"), base); got != outcomeActive {
				t.Errorf("outcome = %q, want %q: the remover did not re-check the absence under the root hold", got, outcomeActive)
			}
			mustExist(t, dir, "a workspace bootstrapped while the remover was paused")
			mustExist(t, object, "the object the bootstrap published")
			for _, grave := range mustGlob(t, filepath.Join(root, ".reclaim-*")) {
				t.Errorf("the remover renamed the workspace aside after the bootstrap landed: %s", grave)
			}
		})
	}
}

// The mirrored order: the remover reaches the root first and holds it from its
// absence re-check through the rename, so the bootstrap must WAIT at the root
// and then prepare a fresh workspace rather than bootstrapping into a tree that
// is about to be renamed away.
//
// The ordering log is the evidence, not a timing: the remover records that it
// is at the rename with the root held, and the bootstrap records the instant it
// acquires that root. A bootstrap that did not wait would record its
// acquisition first.
func TestBootstrapArbitrationBootstrapWaitsForARemoverAtTheRename(t *testing.T) {
	requireCustodyTooling(t)

	root := t.TempDir()
	const base = "ws-arbitrated-mirror"
	dir := stageExclusionWorkspace(t, root, base, nil)
	order := filepath.Join(t.TempDir(), "order")

	g := newGate(t)
	removerStubs := t.TempDir()
	gatedToolStub(t, removerStubs, "mv", `*"/.reclaim-"*`, g, order, "remover-at-rename")

	_, done := startShell(t, reclaimWorkspacesScript, "reclaim-test", removerStubs,
		root, reclaimCutoff1h(), base)
	g.await(t)

	// The bootstrap starts while the root is held. Its own `flock` shim records
	// the acquisition after the real lock returns, which is the only point at
	// which "the wait ended" is observable from outside the shell.
	holderStubs := t.TempDir()
	realFlock := mustLookPath(t, "flock")
	writeStubAt(t, holderStubs, "flock", "#!/bin/sh\ncase \"$*\" in\n\"-x 6\")\n"+
		shellQuote(realFlock)+" \"$@\"\nrc=$?\n"+
		"printf '%s\\n' 'bootstrap-took-root' >> "+shellQuote(order)+"\nexit $rc\n;;\nesac\n"+
		"exec "+shellQuote(realFlock)+" \"$@\"\n")
	_, out := startHolderProcess(t, root, dir, holderStubs)

	g.release(t)

	if got := reclaimOutcome(t, awaitScript(t, done, "reclaim"), base); got != outcomeRemoved {
		t.Fatalf("outcome = %q, want %q", got, outcomeRemoved)
	}
	awaitHold(t, out)

	recorded := readLog(t, order)
	remover := strings.Index(recorded, "remover-at-rename")
	bootstrap := strings.Index(recorded, "bootstrap-took-root")
	if remover < 0 || bootstrap < 0 {
		t.Fatalf("the ordering log is incomplete, so neither party's position is established:\n%s", recorded)
	}
	if bootstrap < remover {
		t.Errorf("the bootstrap took the workspaces root while the remover held it at the rename:\n%s", recorded)
	}
	// A fresh workspace, not the removed one: the staged mirror is gone with the
	// renamed tree and the bootstrap's own mirror directory is what is there.
	mustBeGone(t, filepath.Join(dir, "mirror"), "the removed workspace's mirror")
	mustExist(t, filepath.Join(dir, "tree"), "the mirror directory the bootstrap prepared")
	mustExist(t, remote.ExclusionObjectPath(dir), "the object the bootstrap published")
	for _, grave := range mustGlob(t, filepath.Join(root, ".reclaim-*")) {
		t.Errorf("a grave survived the removal: %s", grave)
	}
}

// churnDecoy unlinks and recreates a regular file at the workspaces root until
// the returned stop is called. It exists to falsify any implementation that
// arbitrated on a file at the root instead of on the root directory's own
// inode: such an implementation would lose its arbiter mid-case.
func churnDecoy(t *testing.T, path string) func() {
	t.Helper()
	done := make(chan struct{})
	var once sync.Once
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			select {
			case <-done:
				_ = os.Remove(path)
				return
			default:
			}
			_ = os.WriteFile(path, []byte("decoy"), 0o600)
			_ = os.Remove(path)
			time.Sleep(time.Millisecond)
		}
	})
	return func() {
		once.Do(func() { close(done) })
		wg.Wait()
	}
}

// ---- PV-T11-002: the object-bearing custody outlives a slow synchronization (EC-022) ----

// A synchronization that takes longer than `--older-than` is the case FR-030
// could not survive: the stamp it refreshed at the start is stale by the time
// `reclaim` re-reads it, so the age test alone would delete a live mirror. The
// span's shared hold is what keeps it, and the workspace becomes removable only
// once that span has ended — with nothing else changed in between.
func TestSlowSyncSurvivesReclaimUntilTheSpanEnds(t *testing.T) {
	requireCustodyTooling(t)

	root := t.TempDir()
	const base = "ws-slow-sync"
	dir := stageExclusionWorkspace(t, root, base, []byte(validExclusionToken+"\n"))

	// The stamp is 24 hours old against a one-hour cutoff, so nothing but the
	// exclusion object can be keeping this workspace: FR-030's age guard has
	// already decided it is removable.
	cmd, out := startHolderProcess(t, root, dir, "")
	awaitHold(t, out)

	if got := runReclaimAt(t, reclaimWorkspacesScript, root, "", base); got != outcomeActive {
		t.Errorf("outcome under a live span = %q, want %q", got, outcomeActive)
	}
	mustExist(t, dir, "a workspace whose synchronization outlived the idle threshold")

	// Ending the span is the only change: the same command, the same cutoff and
	// the same stamp now remove the workspace.
	if err := cmd.Process.Kill(); err != nil {
		t.Fatalf("end the span: %v", err)
	}
	_ = cmd.Wait()
	if got := runReclaimAt(t, reclaimWorkspacesScript, root, "", base); got != outcomeRemoved {
		t.Errorf("outcome after the span ended = %q, want %q", got, outcomeRemoved)
	}
	mustBeGone(t, dir, "a workspace whose span had ended")
}

// The object-bearing custody is one indivisible hold: the exclusive descriptor
// is retained from before the rename until the deletion has completed or
// failed, so an independent exclusive probe contends THROUGHOUT a deletion that
// is blocked mid-flight.
//
// The negative control is the same case against a deliberately wrong
// implementation — one that releases the descriptor at the rename — whose probe
// must then succeed. Without it, a probe that contended for some unrelated
// reason would look like a pass.
func TestSlowSyncSurvivesReclaimCustodySpansABlockedDeletion(t *testing.T) {
	for _, tc := range []struct {
		name       string
		script     string
		wantLocked bool
	}{
		{name: "shipped custody", script: reclaimWorkspacesScript, wantLocked: true},
		{name: "negative control: released at the rename", script: releasesObjectAtRename(t), wantLocked: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requireCustodyTooling(t)

			root := t.TempDir()
			const base = "ws-blocked-deletion"
			stageExclusionWorkspace(t, root, base, []byte(validExclusionToken+"\n"))

			g := newGate(t)
			stubDir := t.TempDir()
			gatedToolStub(t, stubDir, "rm", `*"/.reclaim-"*`, g, "", "")

			_, done := startShell(t, tc.script, "reclaim-test", stubDir, root, reclaimCutoff1h(), base)
			g.await(t)

			// The deletion is blocked with the renamed tree still on disk, so
			// the object it carries is exactly the inode the custody must still
			// hold. Probing repeatedly is what makes "throughout" mean the whole
			// blocked interval rather than one instant of it.
			graves := mustGlob(t, filepath.Join(root, ".reclaim-*"))
			if len(graves) != 1 {
				t.Fatalf("the deletion was not blocked with exactly one renamed tree: %v", graves)
			}
			buried := remote.ExclusionObjectPath(graves[0])
			for i := range 5 {
				if locked := probeLocked(t, buried); locked != tc.wantLocked {
					t.Fatalf("probe %d found the object locked=%t during the blocked deletion, want locked=%t",
						i, locked, tc.wantLocked)
				}
				time.Sleep(20 * time.Millisecond)
			}

			g.release(t)
			if got := reclaimOutcome(t, awaitScript(t, done, "reclaim"), base); got != outcomeRemoved {
				t.Errorf("outcome = %q, want %q", got, outcomeRemoved)
			}
		})
	}
}

// releasesObjectAtRename returns the removal script with one defect injected:
// the exclusion descriptor is closed at the rename instead of being retained
// across the deletion. It is the negative control's whole subject, and the
// anchor is asserted present so the control can never degrade into running the
// correct script.
func releasesObjectAtRename(t *testing.T) string {
	t.Helper()
	return injectOnce(t, reclaimWorkspacesScript, renameAnchor, renameAnchor+"    exec 7<&-\n")
}

// holdsRootThroughDeletion returns the removal script with the opposite defect:
// the arbitration lock is retained across the deletion instead of being
// released at the rename, which is what would serialize every unrelated
// bootstrap on the worker behind one deletion.
func holdsRootThroughDeletion(t *testing.T) string {
	t.Helper()
	return injectOnce(t, reclaimWorkspacesScript,
		"    [ \"$1\" != root ] || exec 6<&-\n    rexec_remove_tree \"$grave\" || :\n",
		"    rexec_remove_tree \"$grave\" || :\n    [ \"$1\" != root ] || exec 6<&-\n")
}

// renameAnchor is the shipped script's rename-success branch, up to and
// including the line each mutant replaces or extends. Its exact text is a
// cross-file dependency on reclaim.go's remove_workspace: [injectOnce] fails
// the case rather than silently producing an unmutated script if that branch is
// reshaped, so a drifted anchor is a red test rather than a vacuous control.
const renameAnchor = "  if mv -- \"$target\" \"$grave\"; then\n" +
	"    [ \"$leased\" -eq 0 ] || exec 8>&-\n"

func injectOnce(t *testing.T, script, anchor, replacement string) string {
	t.Helper()
	if strings.Count(script, anchor) != 1 {
		t.Fatalf("the mutation anchor appears %d times in the shipped script, so the negative control would not be one",
			strings.Count(script, anchor))
	}
	return strings.Replace(script, anchor, replacement, 1)
}

// ---- PV-T11-003: the objectless custody, and the two removers racing (EC-025) ----

// The objectless custody ends at the rename. A renamed tree can no longer be
// found, opened or bootstrapped by anyone, so holding the workspaces root
// across the deletion would buy nothing and would queue every unrelated
// bootstrap on the worker behind it. The expected probe result here is
// therefore the exact opposite of the object-bearing case above: the root probe
// must SUCCEED while the deletion is blocked.
//
// The negative control is the wrong implementation that keeps the root through
// the deletion, whose probe must then contend.
func TestObjectlessCustodyReleasesTheRootAtTheRename(t *testing.T) {
	for _, tc := range []struct {
		name       string
		script     string
		wantLocked bool
	}{
		{name: "shipped custody", script: reclaimWorkspacesScript, wantLocked: false},
		{name: "negative control: root held through the deletion", script: holdsRootThroughDeletion(t), wantLocked: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requireCustodyTooling(t)

			root := t.TempDir()
			const base = "ws-objectless-blocked"
			stageExclusionWorkspace(t, root, base, nil)

			g := newGate(t)
			stubDir := t.TempDir()
			gatedToolStub(t, stubDir, "rm", `*"/.reclaim-"*`, g, "", "")

			_, done := startShell(t, tc.script, "reclaim-test", stubDir, root, reclaimCutoff1h(), base)
			g.await(t)

			for i := range 5 {
				if locked := probeLocked(t, root); locked != tc.wantLocked {
					t.Fatalf("probe %d found the workspaces root locked=%t during the blocked deletion, want locked=%t",
						i, locked, tc.wantLocked)
				}
				time.Sleep(20 * time.Millisecond)
			}

			g.release(t)
			if got := reclaimOutcome(t, awaitScript(t, done, "reclaim"), base); got != outcomeRemoved {
				t.Errorf("outcome = %q, want %q", got, outcomeRemoved)
			}
			// No removing party may ever create the object: two inodes at one
			// path is the state the whole protocol exists to prevent.
			for _, created := range mustGlob(t, filepath.Join(root, "*", remote.ExclusionObjectName)) {
				t.Errorf("the removal created an exclusion object: %s", created)
			}
		})
	}
}

// EC-025's deliberate asymmetry: `clean --all` and `reclaim` are two exclusive
// removers with different eligibility rules, and they may legitimately target
// one workspace at the same time. Whichever wins, exactly one removal happens,
// the loser reports an outcome that is never read as reclaimed space, and no
// grave is left behind — under both custodies.
func TestObjectlessCustodyRaceBetweenCleanAllAndReclaim(t *testing.T) {
	for _, tc := range []struct {
		name   string
		object []byte
	}{
		{name: "object-bearing", object: []byte(validExclusionToken + "\n")},
		{name: "objectless", object: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requireCustodyTooling(t)

			// Several rounds, because one round only samples one interleaving.
			for round := range 5 {
				root := t.TempDir()
				base := "ws-race-" + strconv.Itoa(round)
				dir := stageExclusionWorkspace(t, root, base, tc.object)

				_, reclaimDone := startShell(t, reclaimWorkspacesScript, "reclaim-test", "",
					root, reclaimCutoff1h(), base)
				_, cleanDone := startShell(t, cleanWorkspaceScript, "rexec-clean-workspace", "", root, base)

				outcomes := []string{
					reclaimOutcome(t, awaitScript(t, reclaimDone, "reclaim"), base),
					strings.TrimSpace(awaitScript(t, cleanDone, "clean --all")),
				}
				removals := 0
				for _, outcome := range outcomes {
					switch outcome {
					case outcomeRemoved:
						removals++
					case outcomeAbsent, outcomeActive, outcomeFailed:
					default:
						t.Errorf("round %d: outcome %q is neither a removal nor a kept-or-failed report (%v)",
							round, outcome, outcomes)
					}
				}
				if removals != 1 {
					t.Errorf("round %d: %d removals reported, want exactly 1 (%v)", round, removals, outcomes)
				}
				mustBeGone(t, dir, "the raced workspace")
				for _, grave := range mustGlob(t, filepath.Join(root, ".reclaim-*")) {
					t.Errorf("round %d: a grave survived the race: %s", round, grave)
				}
			}
		})
	}
}

// ---- PV-T11-004: the mixed fleet (EC-024, REQ-023) ----

// A released pre-v0.6.0 client neither opens nor is blocked by the exclusion
// object. That is the conditional guarantee stated honestly rather than a
// regression: the protocol binds only its participants, and what a workspace a
// released client touches keeps is exactly the FR-030 exposure.
//
// The oracle is the v0.5.0 listing and removal grammar extracted verbatim in
// reclaim_reference_test.go, whose provenance (the retained
// `bin/rexec-v0.5.0.rollback` binary, hash recorded there) is the reason a copy
// rather than this package's own constants is the right subject.
//
// The decisive control is the current client in the identical position: it IS
// blocked, so the released client's reading is attributable to the client and
// not to the fixture.
func TestReleasedClientExclusionIsNeitherBlockedNorOpening(t *testing.T) {
	requireCustodyTooling(t)

	t.Run("not blocked by a held object", func(t *testing.T) {
		root := t.TempDir()
		released := stageExclusionWorkspace(t, root, "ws-released", []byte(validExclusionToken+"\n"))
		current := stageExclusionWorkspace(t, root, "ws-current", []byte(validExclusionToken+"\n"))
		// A live exclusive hold on each object, which is what a current-client
		// remover would take and what a current-client span would contend with.
		holdFlock(t, remote.ExclusionObjectPath(released), syscall.LOCK_EX)
		holdFlock(t, remote.ExclusionObjectPath(current), syscall.LOCK_EX)

		_, done := startShell(t, releasedReclaimWorkspacesScript, "rexec-reclaim-workspaces", "",
			root, reclaimCutoff1h(), "ws-released")
		if got := reclaimOutcome(t, awaitScript(t, done, "released reclaim"), "ws-released"); got != outcomeRemoved {
			t.Errorf("released outcome = %q, want %q: the released client was blocked by the object", got, outcomeRemoved)
		}
		mustBeGone(t, released, "a workspace the released client removed")

		if got := runReclaimAt(t, reclaimWorkspacesScript, root, "", "ws-current"); got != outcomeActive {
			t.Errorf("current outcome = %q, want %q: the control does not discriminate, so the released reading proves nothing",
				got, outcomeActive)
		}
		mustExist(t, current, "a workspace whose object a current client found held")
	})

	// A writer-less FIFO at the object's name is the case that decides "never
	// opens" without a syscall tracer: any party that opened it would block
	// forever, so a completed removal is the proof. The released client is also
	// the only party here that would meet it as a regular workspace entry.
	t.Run("never opens the object", func(t *testing.T) {
		root := t.TempDir()
		dir := stageExclusionWorkspace(t, root, "ws-fifo", nil)
		object := remote.ExclusionObjectPath(dir)
		if err := exec.Command("mkfifo", "--", object).Run(); err != nil { // #nosec G204 -- the operand is this test's own fixture path.
			t.Skipf("mkfifo is unavailable: %v", err)
		}

		_, done := startShell(t, releasedReclaimWorkspacesScript, "rexec-reclaim-workspaces", "",
			root, reclaimCutoff1h(), "ws-fifo")
		if got := reclaimOutcome(t, awaitScript(t, done, "released reclaim"), "ws-fifo"); got != outcomeRemoved {
			t.Errorf("released outcome = %q, want %q", got, outcomeRemoved)
		}
		mustBeGone(t, dir, "a workspace whose object path held a writer-less FIFO")
	})

	// The released listing is unchanged by the object's presence: the entry is
	// enumerated, admitted by the released name grammar, and dated by the same
	// `stamp` signal, so the object is invisible to that client end to end.
	t.Run("listing is unchanged by the object", func(t *testing.T) {
		root := t.TempDir()
		stageExclusionWorkspace(t, root, "ws-listed", []byte(validExclusionToken+"\n"))

		_, done := startShell(t, releasedWorkspaceListScript, "rexec-workspace-list", "", root)
		fields := strings.Split(awaitScript(t, done, "released listing"), "\x00")
		admitted := ""
		for i := 4; i+3 < len(fields); i += 4 {
			if fields[i] == "ws-listed" && releasedWorkspaceNamePattern.MatchString(fields[i]) {
				admitted = fields[i+3]
			}
			if fields[i] == remote.ExclusionObjectName {
				t.Errorf("the released listing enumerated the exclusion object as a workspace")
			}
		}
		if admitted != signalStamp {
			t.Errorf("the released listing dated an object-bearing workspace by %q, want %q", admitted, signalStamp)
		}
	})
}

// ---- PV-T11-005: first-attempt arbitration and the untouched root (D-017) ----

// A worker that has never run a current client has no arbitration state of any
// kind, because there is none to have: the arbiter is the workspaces root
// directory's own inode, so nothing is created for it and nothing has to exist
// first. The bootstrap therefore succeeds on the first attempt against a root
// holding nothing at all.
func TestFirstAttemptArbitrationOnAWorkerWithNoState(t *testing.T) {
	requireCustodyTooling(t)

	root := t.TempDir()
	dir := filepath.Join(root, "ws-first")

	_, out := startHolderProcess(t, root, dir, "")
	token := awaitHold(t, out)

	body, err := os.ReadFile(remote.ExclusionObjectPath(dir)) // #nosec G304 -- the path is this test's own fixture.
	if err != nil || strings.TrimSpace(string(body)) != token {
		t.Fatalf("the first attempt published no object carrying its token: %v", err)
	}
	mustExist(t, filepath.Join(dir, "tree"), "the mirror directory the first bootstrap prepared")

	// Nothing but the workspace: an implementation that needed a lock file, a
	// marker or a state directory at the root would have created one here.
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatalf("read the workspaces root: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "ws-first" || !entries[0].IsDir() {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Errorf("the arbitration created state at the workspaces root: %v", names)
	}
}

// A remover of an object-bearing workspace never takes the arbitration lock:
// that lock exists for the objectless fallback alone, and taking it for an
// ordinary candidate would serialize every removal on the worker at the root.
//
// The control is the objectless candidate in the identical position, which must
// NOT complete while the root is held — without it, a removal that succeeded
// for some unrelated reason would look like a proof.
func TestFirstAttemptArbitrationRemoverOfAnObjectBearingWorkspaceNeverTakesTheRoot(t *testing.T) {
	requireCustodyTooling(t)

	root := t.TempDir()
	bearing := stageExclusionWorkspace(t, root, "ws-bearing", []byte(validExclusionToken+"\n"))
	stageExclusionWorkspace(t, root, "ws-objectless", nil)

	releaseRoot := holdExclusive(t, root)

	if got := runReclaimAt(t, reclaimWorkspacesScript, root, "", "ws-bearing"); got != outcomeRemoved {
		t.Errorf("outcome = %q, want %q: the remover waited for a root it must never take", got, outcomeRemoved)
	}
	mustBeGone(t, bearing, "an object-bearing workspace removed while the root was held")

	// Control: the objectless custody genuinely needs that root, so the same
	// removal must still be running when the root is released.
	_, done := startShell(t, reclaimWorkspacesScript, "reclaim-test", "",
		root, reclaimCutoff1h(), "ws-objectless")
	select {
	case res := <-done:
		t.Fatalf("the objectless removal finished while the root was held (%q), so the root hold was not in force", res.out)
	case <-time.After(2 * time.Second):
	}
	releaseRoot()
	if got := reclaimOutcome(t, awaitScript(t, done, "objectless reclaim"), "ws-objectless"); got != outcomeRemoved {
		t.Errorf("control outcome = %q, want %q", got, outcomeRemoved)
	}
}

// ---- PV-T11-006: the Publication unlock-gap race (FR-031 Publication, Eligibility re-check) ----

// The one interval the arbitration hold does not cover, raced rather than
// reasoned about.
//
// A creating client publishes the object under an exclusive `flock`, then
// downgrades with a release-then-acquire pair. Between the release and the
// re-acquisition the object is genuinely free, and a remover of an
// object-bearing workspace never takes the arbitration lock, so the creator's
// root hold excludes it from nothing. What closes the interval is ELIGIBILITY,
// not exclusion: the bootstrap refreshes the `last-used` stamp under its
// exclusive hold, before the downgrade, so a remover that does acquire in the
// interval re-reads a stamp seconds old against a threshold floored at an hour.
//
// The staging holds the interval open deterministically by pausing the
// creator's `flock -u 7` after the real unlock and before the shell reaches
// `flock -s 7`. T11's invariant is binding here: the remover must be shown to
// ACQUIRE and revalidate in that interval — an outcome of `active` would mean
// it never got in and would prove nothing.
func TestPublicationUnlockGapRemoverAcquiresAndFindsTheWorkspaceIneligible(t *testing.T) {
	requireCustodyTooling(t)

	host, err := os.Hostname()
	if err != nil {
		t.Fatalf("local hostname: %v", err)
	}
	// Real workspace identities, because the `clean --all` variant below turns
	// on two checkouts deriving different ones.
	base := workspace.ID(host, "/srv/checkouts/repo")
	otherBase := workspace.ID(host, "/srv/checkouts/other")
	if base == otherBase {
		t.Fatal("two distinct checkouts derived one workspace identity, so the second-checkout variant is vacuous")
	}

	root := t.TempDir()
	// Objectless and 24 hours idle, so the bootstrap takes the arbitrated path
	// and the stamp the remover reads can only be the one the publication
	// refreshed. A workspace still bearing its original stale stamp is exactly
	// what the negative control produces.
	dir := stageExclusionWorkspace(t, root, base, nil)

	g := newGate(t)
	stubDir := t.TempDir()
	realFlock := mustLookPath(t, "flock")
	// The pause is AFTER the real unlock: the interval this stages is the
	// specification's own, between the released exclusive hold and the shared
	// re-acquisition, and not a fabricated one in which the object is still
	// locked.
	writeStubAt(t, stubDir, "flock", "#!/bin/sh\ncase \"$*\" in\n\"-u 7\")\n"+
		shellQuote(realFlock)+" \"$@\"\nrc=$?\n"+g.shell()+"exit $rc\n;;\nesac\n"+
		"exec "+shellQuote(realFlock)+" \"$@\"\n")

	_, out := startHolderProcess(t, root, dir, stubDir)
	g.await(t)

	object := remote.ExclusionObjectPath(dir)
	mustExist(t, object, "the object the creator published before its downgrade")
	if probeLocked(t, object) {
		t.Fatal("the object is still locked, so the staged interval is not the unlock gap the specification names")
	}

	t.Run("current reclaim", func(t *testing.T) {
		got := runReclaimAt(t, reclaimWorkspacesScript, root, "", base)
		if got == outcomeActive {
			t.Fatalf("outcome = %q: the remover never acquired inside the interval, so this case proves nothing", got)
		}
		if got != outcomeSkippedNewer {
			t.Errorf("outcome = %q, want %q: the under-lock stamp-age re-check did not stop the removal", got, outcomeSkippedNewer)
		}
		mustExist(t, dir, "a workspace whose bootstrap was mid-publication")
		mustExist(t, object, "the object the remover released without removing")
		for _, grave := range mustGlob(t, filepath.Join(root, ".reclaim-*")) {
			t.Errorf("the remover renamed the workspace aside inside the unlock gap: %s", grave)
		}
	})

	// The same interval against the released pre-v0.6.0 remover, which opens no
	// object and takes no exclusion lock: the stamp and the age threshold alone
	// are what must stop it, and they are enough because the publication
	// refreshed that stamp before releasing its exclusive hold.
	t.Run("released reclaim", func(t *testing.T) {
		_, done := startShell(t, releasedReclaimWorkspacesScript, "rexec-reclaim-workspaces", "",
			root, reclaimCutoff1h(), base)
		if got := reclaimOutcome(t, awaitScript(t, done, "released reclaim"), base); got != outcomeSkippedNewer {
			t.Errorf("released outcome = %q, want %q", got, outcomeSkippedNewer)
		}
		mustExist(t, dir, "a workspace a released remover met mid-publication")
	})

	// `clean --all` from a second checkout. Its eligibility rule is caller
	// intent — it removes only the invoking repository's own workspace — and
	// that rule is structural: the client derives the base name from its own
	// workspace identity, so a second checkout's invocation cannot address this
	// one. What it does address is absent, and this workspace is untouched.
	t.Run("clean --all from a second checkout", func(t *testing.T) {
		if got := runCleanAll(t, root, "", otherBase); got != outcomeAbsent {
			t.Errorf("outcome = %q, want %q for a second checkout's own workspace", got, outcomeAbsent)
		}
		mustExist(t, dir, "a workspace another checkout's clean --all must never target")
		mustExist(t, object, "the object another checkout's clean --all must never remove")
	})

	// The publication completes normally afterwards: the remover released the
	// object, renamed nothing and deleted nothing, so the creator's shared
	// re-acquisition and revalidation still succeed.
	g.release(t)
	awaitHold(t, out)
	mustExist(t, filepath.Join(dir, "tree"), "the mirror directory of a completed bootstrap")
}

// The stamp-ordering negative control, which is the decisive one: the
// requirement makes the position of the `last-used` refresh normative, so an
// implementation that refreshes it AFTER the downgrade rather than before
// releasing the exclusive hold must fail the case above.
//
// The mutant moves every refresh past the downgrade and changes nothing else.
// A remover acquiring in the identical interval then reads the workspace's
// original 24-hour-old stamp, passes the age test, and destroys a workspace
// whose bootstrap is still in flight — which is precisely what the shipped
// ordering prevents.
func TestPublicationUnlockGapStampOrderingNegativeControl(t *testing.T) {
	requireCustodyTooling(t)

	root := t.TempDir()
	const base = "ws-gap-control"
	dir := stageExclusionWorkspace(t, root, base, nil)

	g := newGate(t)
	stubDir := t.TempDir()
	realFlock := mustLookPath(t, "flock")
	writeStubAt(t, stubDir, "flock", "#!/bin/sh\ncase \"$*\" in\n\"-u 7\")\n"+
		shellQuote(realFlock)+" \"$@\"\nrc=$?\n"+g.boundedShell()+"exit $rc\n;;\nesac\n"+
		"exec "+shellQuote(realFlock)+" \"$@\"\n")

	cmd := exec.Command("sh", "-c", lateStampHolderScript(t), "rexec-exclusion-holder", // #nosec G204 -- the script is a mutation of internal/remote's own constant and every operand is this test's fixture.
		root, dir, filepath.Join(dir, "tree"),
		filepath.Join(dir, remote.WorkspaceStampName),
		remote.ExclusionObjectPath(dir),
		remote.ExclusionReadySentinel,
		strconv.Itoa(int(remote.ExclusionOpenVerifyDeadline.Seconds())))
	cmd.Env = append(os.Environ(), "PATH="+stubDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	// The shim can still be waiting when an assertion fails. Its own process
	// group makes cleanup reach the shim and the watchdog's sleep child.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("holder stdin: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start the mutated holder: %v", err)
	}
	reaped := make(chan error, 1)
	go func() { reaped <- cmd.Wait() }()
	t.Cleanup(func() {
		if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil && err != syscall.ESRCH {
			t.Errorf("kill mutated holder process group: %v", err)
		}
		_ = stdin.Close()
		select {
		case err := <-reaped:
			// The holder was just SIGKILLed, so a non-nil Wait error is expected.
			_ = err
		case <-time.After(5 * time.Second):
			t.Error("mutated holder was not reaped after its process group was killed")
		}
	})

	g.await(t)
	got := runReclaimAt(t, reclaimWorkspacesScript, root, "", base)
	g.release(t)

	if got != outcomeRemoved {
		t.Errorf("outcome against the mutated ordering = %q, want %q: the case does not discriminate, so the shipped ordering's pass proves nothing",
			got, outcomeRemoved)
	}
	mustBeGone(t, dir, "the workspace a late stamp refresh failed to protect")
}

// lateStampHolderScript returns the holder with the stamp refresh moved after
// the downgrade. Both anchors are asserted present, so a reshaped publication
// sequence fails this control rather than silently turning it into a second run
// of the correct script.
func lateStampHolderScript(t *testing.T) string {
	t.Helper()
	script := remote.ExclusionHolderScript()
	bootstrap := strconv.Itoa(remote.ExclusionExitBootstrap)
	revalidate := strconv.Itoa(remote.ExclusionExitRevalidate)

	script = injectOnce(t, script,
		"  mkdir -p -- \"$worktree\" || exit "+bootstrap+"\n  touch -- \"$stamp\" || exit "+bootstrap+"\n",
		"  mkdir -p -- \"$worktree\" || exit "+bootstrap+"\n")
	return injectOnce(t, script,
		"  touch -- \"$stamp\" || exit "+bootstrap+"\n"+
			"  flock -u 7 || exit "+bootstrap+"\n"+
			"  flock -s 7 || exit "+bootstrap+"\n"+
			"  rexec_exclusion_revalidate \"$object\" || exit "+revalidate+"\n",
		"  flock -u 7 || exit "+bootstrap+"\n"+
			"  flock -s 7 || exit "+bootstrap+"\n"+
			"  touch -- \"$stamp\" || exit "+bootstrap+"\n"+
			"  rexec_exclusion_revalidate \"$object\" || exit "+revalidate+"\n")
}
