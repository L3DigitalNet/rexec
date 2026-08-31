package main

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/L3DigitalNet/remote-execution/internal/remote"
)

// FR-031's identity triple, proved adversarially: substitution, containment,
// and what the open-and-verify deadline does and does not bound (plan T9,
// REQ-019 and REQ-020; proofs PV-T9-001, PV-T9-005, PV-T9-006, PV-T9-007).
//
// Nothing here simulates the protocol. Every case runs the shipped worker text
// — internal/remote's holder script, run.go's command wrapper, and reclaim.go's
// removal — through a real `sh` against a real filesystem, and every exclusion
// assertion is made with util-linux `flock(1)` from an independent process,
// which is the oracle the other party would use.
//
// The staging conventions are exclusion_custody_test.go's: `gate` for a
// rendezvous with a shell stub, `startShell` for an asynchronous script,
// `probeLocked` for the independent exclusion oracle. Nothing there is
// modified; this file only reuses it.
//
// Requirements: Linux plus the worker baseline requireCustodyTooling checks,
// and `mkfifo`; cases needing a device node or a socket skip where the harness
// cannot create one, since that absence is not a defect in the code under test.

// ---- driving the two shared-acquirer parties directly ----

// wrapperResult is one direct run of the shipped command wrapper.
type wrapperResult struct {
	code int
	out  string
	err  string
}

// provenHold reports whether the wrapper reached its proven-hold report, which
// is the only point at which the client would ever send the go-ahead and
// therefore the only point past which a requested command can start.
func (r wrapperResult) provenHold() bool { return strings.Contains(r.out, runHoldSentinel) }

// runWrapper runs run.go's command wrapper directly against one workspace, with
// the identity triple on line one of its stdin preamble exactly as
// [wrapperStdin] writes it, and the go-ahead on line two when the caller sends
// one.
//
// Driving the leader script directly rather than through a whole invocation is
// deliberate: these cases stage the object underneath the wrapper's own
// acquisition, which is over before the client sees anything at all. The
// operand order is a cross-file contract with [groupedArgv]; a reshaped operand
// list makes these cases fail rather than silently pass.
func runWrapper(t *testing.T, script string, triple remote.IdentityTriple, workspace, object string, goAhead bool, argv ...string) wrapperResult {
	t.Helper()
	scratch := filepath.Join(workspace, scratchDirName, "run-1")
	args := append([]string{
		"-c", script, "rexec-group", runGroupSentinel, scratch,
		filepath.Join(workspace, remote.WorkspaceStampName), workspace, object,
		runHoldSentinel, runGoAheadLine,
		strconv.Itoa(int(remote.ExclusionOpenVerifyDeadline.Seconds())),
	}, argv...)
	cmd := exec.Command("sh", args...) // #nosec G204 -- the script is this package's own constant and every operand is this test's fixture.
	preamble := fmt.Sprintf("%d %d %s\n", triple.Device, triple.Inode, triple.Token)
	if goAhead {
		preamble += runGoAheadLine + "\n"
	}
	cmd.Stdin = strings.NewReader(preamble)
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	code := 0
	if cmd.ProcessState != nil {
		code = cmd.ProcessState.ExitCode()
	} else if err != nil {
		t.Fatalf("run the wrapper: %v", err)
	}
	return wrapperResult{code: code, out: stdout.String(), err: stderr.String()}
}

// bootstrapObject bootstraps one workspace with the real holder, leaves the
// holder running for the rest of the case, and returns the identity triple it
// published.
//
// The holder is kept alive on purpose: it holds the object SHARED, which is the
// state every second shared acquirer below must be able to join.
func bootstrapObject(t *testing.T, root, dir string) remote.IdentityTriple {
	t.Helper()
	cmd, out := startHolderProcess(t, root, dir, "")
	startedHolders = append(startedHolders, cmd)
	t.Cleanup(func() { startedHolders = nil })
	token := awaitHold(t, out)
	return tripleOf(t, remote.ExclusionObjectPath(dir), token)
}

// tripleOf reads the device and inode of a published object and pairs them with
// the token the publisher reported, which is exactly the triple the client
// carries to the wrapper.
func tripleOf(t *testing.T, object, token string) remote.IdentityTriple {
	t.Helper()
	dev, ino := deviceInode(t, object)
	return remote.IdentityTriple{Device: dev, Inode: ino, Token: token}
}

// deviceInode reads a path's device and inode through the same `stat` fields
// the worker snippet reads, so a triple built here and one built on the worker
// cannot disagree about the units.
func deviceInode(t *testing.T, path string) (uint64, uint64) {
	t.Helper()
	out, err := exec.Command("stat", "-L", "-c", "%d %i", "--", path).Output() // #nosec G204 -- the operand is this test's own fixture path.
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	fields := strings.Fields(string(out))
	if len(fields) != 2 {
		t.Fatalf("stat %s reported %q", path, out)
	}
	dev, err := strconv.ParseUint(fields[0], 10, 64)
	if err != nil {
		t.Fatalf("device number %q: %v", fields[0], err)
	}
	ino, err := strconv.ParseUint(fields[1], 10, 64)
	if err != nil {
		t.Fatalf("inode number %q: %v", fields[1], err)
	}
	return dev, ino
}

// ---- PV-T9-001: substitution at the identity path (EC-033) ----

// pathOnlyWrapper returns the command wrapper with the identity comparison
// removed, so that it proves only that SOMETHING lockable is at the object's
// path — the check FR-031 rejects.
//
// It is the negative control the plan makes binding: it must pass every
// ordinary proven-hold case, so its failure below is attributable to the
// substitution and not to a broken mutant, and it must fail the substitution
// case, so the shipped wrapper's pass is not something any implementation would
// achieve. Both anchors are asserted present by [injectOnce], so a reshaped
// handshake fails this control rather than turning it into a second run of the
// shipped script.
func pathOnlyWrapper(t *testing.T) string {
	t.Helper()
	return injectOnce(t, runGroupLeaderScript,
		"[ \"$held_identity\" = \"$rexec_dev $rexec_ino\" ] || exit "+wrapperExitNoProvenHoldText+"\n"+
			"[ \"$held_token\" = \"$rexec_token\" ] || exit "+wrapperExitNoProvenHoldText+"\n",
		"")
}

// A workspace removed and re-bootstrapped between a span holder's death and a
// second shared acquirer's open is the EC-033 substitution: the path resolves,
// the replacement is a perfectly valid exclusion object, and the inode number
// may even be the same freed one. Only the identity triple can tell the two
// apart, and it must.
//
// Both timing variants are staged, and the point of running both is that the
// outcome is identical: the wrapper's own comparison is what closes this, so
// whether the client had already been notified of the holder's death is
// irrelevant to the result.
func TestSubstitutedObjectIsRefusedByEveryShipmentParty(t *testing.T) {
	for _, tc := range []struct {
		name   string
		script string
		// wantProvenHold is the discriminator: the shipped wrapper must never
		// report a hold on a replacement object, and the path-only control must
		// report one — otherwise the case does not discriminate and the shipped
		// wrapper's refusal proves nothing.
		wantProvenHold bool
	}{
		{name: "shipped wrapper", script: runGroupLeaderScript, wantProvenHold: false},
		{name: "negative control: path-only wrapper", script: pathOnlyWrapper(t), wantProvenHold: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requireCustodyTooling(t)

			root := t.TempDir()
			const base = "ws-substituted"
			dir := filepath.Join(root, base)

			// The span the client began on, and the triple it would carry to
			// the wrapper on stdin.
			original := bootstrapObject(t, root, dir)

			// The holder dies, a real remover takes the workspace under its own
			// exclusive custody, and a fresh bootstrap publishes a NEW object at
			// the identical identity path — the whole substitution, staged step
			// by step rather than raced.
			killHolders(t)
			if got := runCleanAll(t, root, "", base); got != outcomeRemoved {
				t.Fatalf("the remover reported %q, so no substitution was staged", got)
			}
			mustBeGone(t, dir, "the workspace the remover took")
			replacement := bootstrapObject(t, root, dir)
			if replacement.Token == original.Token {
				t.Fatal("the replacement carries the original token, so this case cannot discriminate")
			}

			marker := filepath.Join(t.TempDir(), "started")
			res := runWrapper(t, tc.script, original, dir, remote.ExclusionObjectPath(dir), true,
				"sh", "-c", "printf 'started\\n' >> "+shellQuote(marker))

			if got := res.provenHold(); got != tc.wantProvenHold {
				t.Fatalf("proven hold = %t, want %t (status %d, stderr %q)", got, tc.wantProvenHold, res.code, res.err)
			}
			if tc.wantProvenHold {
				return
			}
			if res.code != wrapperExitNoProvenHold {
				t.Errorf("wrapper status = %d, want %d", res.code, wrapperExitNoProvenHold)
			}
			if _, err := os.Stat(marker); err == nil {
				t.Error("the wrapper started the requested command on a replacement object")
			}
			// The replacement workspace holds only what its own owner wrote:
			// the refused wrapper leased nothing and created no scratch.
			if _, err := os.Stat(filepath.Join(dir, scratchDirName)); err == nil {
				t.Error("the refused wrapper created invocation scratch in the replacement workspace")
			}
			body, err := os.ReadFile(remote.ExclusionObjectPath(dir)) // #nosec G304 -- the path is this test's own fixture.
			if err != nil || strings.TrimSpace(string(body)) != replacement.Token {
				t.Errorf("the replacement object's bytes are %q, want its own owner's token: %v", body, err)
			}
		})
	}
}

// The ordinary proven-hold case, run against both wrappers: it is what makes
// the control above binding. A mutant that failed everything would "fail the
// substitution case" for no reason at all.
func TestOrdinaryProvenHoldIsReachedByBothWrappers(t *testing.T) {
	for _, tc := range []struct {
		name   string
		script string
	}{
		{name: "shipped wrapper", script: runGroupLeaderScript},
		{name: "negative control: path-only wrapper", script: pathOnlyWrapper(t)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requireCustodyTooling(t)

			root := t.TempDir()
			dir := filepath.Join(root, "ws-ordinary")
			triple := bootstrapObject(t, root, dir)

			marker := filepath.Join(t.TempDir(), "started")
			res := runWrapper(t, tc.script, triple, dir, remote.ExclusionObjectPath(dir), true,
				"sh", "-c", "printf 'started\\n' >> "+shellQuote(marker))
			if !res.provenHold() || res.code != 0 {
				t.Fatalf("an ordinary hold was refused: status %d, stdout %q, stderr %q", res.code, res.out, res.err)
			}
			if _, err := os.Stat(marker); err != nil {
				t.Errorf("the requested command never ran after a proven hold: %v", err)
			}
		})
	}
}

// killHolders ends every holder this test started, which is how a case stages
// "the span holder died" without a cleanup path the dying party could run.
//
// It relies on the t.Cleanup [startHolderProcess] registers only for the tail
// of the case; here the death must happen mid-case, so the processes are killed
// by walking the ones this test owns.
func killHolders(t *testing.T) {
	t.Helper()
	for _, cmd := range startedHolders {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}
	startedHolders = nil
}

// startedHolders records the holders bootstrapObject started, so killHolders
// can end them. It is reset per case by killHolders and by bootstrapObject's
// own cleanup, and the suite never runs these cases in parallel.
var startedHolders []*exec.Cmd

// ---- PV-T9-005: the disclosed well-formed in-place overwrite ----

// A requested command that overwrites the object IN PLACE with a different but
// well-formed token is outside what the protocol detects, and FR-031 discloses
// that rather than claiming otherwise. What must still hold is the asymmetry:
// a later FIRST acquirer accepts the overwritten object — it has no earlier
// identity to contradict — while any invocation carrying the ORIGINAL
// propagated identity fails closed, because its triple no longer matches.
//
// No case here asserts that the overwrite itself is detected.
func TestWellFormedOverwriteIsAcceptedByALaterAcquirerAndRefusedToTheOriginalIdentity(t *testing.T) {
	requireCustodyTooling(t)

	root := t.TempDir()
	dir := filepath.Join(root, "ws-overwrite")
	original := bootstrapObject(t, root, dir)
	object := remote.ExclusionObjectPath(dir)
	before, err := os.Stat(object)
	if err != nil {
		t.Fatalf("stat the published object: %v", err)
	}

	// In place: the same inode, rewritten. A replacement at a new inode would be
	// the substitution case above, which is a different class.
	overwritten := strings.Repeat("beef", 8)
	if err := os.WriteFile(object, []byte(overwritten+"\n"), 0o600); err != nil {
		t.Fatalf("overwrite the object in place: %v", err)
	}
	after, err := os.Stat(object)
	if err != nil {
		t.Fatalf("stat the overwritten object: %v", err)
	}
	if !os.SameFile(before, after) {
		t.Fatal("the overwrite replaced the inode, so this case is the substitution case rather than the overwrite class")
	}

	// A wrapper carrying the propagated original identity fails closed: its
	// token no longer matches the one under the lock.
	marker := filepath.Join(t.TempDir(), "started")
	res := runWrapper(t, runGroupLeaderScript, original, dir, object, true,
		"sh", "-c", "printf 'started\\n' >> "+shellQuote(marker))
	if res.provenHold() || res.code != wrapperExitNoProvenHold {
		t.Errorf("an invocation holding the original identity proved a hold on the overwritten object: status %d, stdout %q", res.code, res.out)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("an invocation holding the original identity started its command on the overwritten object")
	}

	// A later first acquirer accepts it: the bytes are a well-formed token and
	// nothing contradicts them.
	killHolders(t)
	_, out := startHolderProcess(t, root, dir, "")
	if got := awaitHold(t, out); got != overwritten {
		t.Errorf("a later first acquirer reported the token %q, want the overwritten %q", got, overwritten)
	}
}

// ---- PV-T9-006: the exhaustive containment classification ----

// plantedTarget is the external file a symlink case points at. Its whole role
// is the narrowed guarantee: never locked, never written, never modified — and
// deliberately NOT "never opened", which the design cannot claim.
type plantedTarget struct {
	path string
	stat os.FileInfo
	body []byte
	// restore undoes a mode this test itself imposed, so that the verification
	// below reads the file rather than reporting the test's own chmod as
	// evidence of tampering.
	restore func()
}

func plantTarget(t *testing.T, dir string) *plantedTarget {
	t.Helper()
	p := filepath.Join(dir, "outside-target")
	body := []byte("an external file the exclusion protocol must never lock, write, or modify\n")
	if err := os.WriteFile(p, body, 0o600); err != nil {
		t.Fatalf("plant the external target: %v", err)
	}
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatalf("stat the external target: %v", err)
	}
	return &plantedTarget{path: p, stat: fi, body: body}
}

// verify asserts the narrowed guarantee on the target after a case has run.
func (p *plantedTarget) verify(t *testing.T) {
	t.Helper()
	if p == nil {
		return
	}
	if p.restore != nil {
		p.restore()
	}
	fi, err := os.Stat(p.path)
	if err != nil {
		t.Fatalf("the external target was removed: %v", err)
	}
	if fi.Size() != p.stat.Size() || !fi.ModTime().Equal(p.stat.ModTime()) {
		t.Error("the external target was written or modified")
	}
	body, err := os.ReadFile(p.path) // #nosec G304 -- the path is this test's own fixture.
	if err != nil || string(body) != string(p.body) {
		t.Errorf("the external target's bytes changed: %q, %v", body, err)
	}
	if probeLocked(t, p.path) {
		t.Error("the external target is locked")
	}
}

// containmentCase is one planted class, applied to every party kind.
type containmentCase struct {
	name string
	// plant installs the class at the object path and returns the external
	// target to protect, or nil where the class has none.
	plant func(t *testing.T, object, sandbox string) *plantedTarget
	// skip reports why the harness cannot create this class here.
	skip func(t *testing.T)
}

func containmentCases() []containmentCase {
	return []containmentCase{
		{
			name: "a symlink pointing outside the workspace",
			plant: func(t *testing.T, object, sandbox string) *plantedTarget {
				target := plantTarget(t, sandbox)
				if err := os.Symlink(target.path, object); err != nil {
					t.Fatalf("plant the symlink: %v", err)
				}
				return target
			},
		},
		{
			name: "a dangling symlink",
			plant: func(t *testing.T, object, sandbox string) *plantedTarget {
				if err := os.Symlink(filepath.Join(sandbox, "nothing-here"), object); err != nil {
					t.Fatalf("plant the dangling symlink: %v", err)
				}
				return nil
			},
		},
		{
			name: "a symlink whose target is unreadable",
			plant: func(t *testing.T, object, sandbox string) *plantedTarget {
				target := plantTarget(t, sandbox)
				if err := os.Chmod(target.path, 0o000); err != nil {
					t.Fatalf("make the target unreadable: %v", err)
				}
				target.restore = func() { _ = os.Chmod(target.path, 0o600) }
				t.Cleanup(target.restore)
				if err := os.Symlink(target.path, object); err != nil {
					t.Fatalf("plant the symlink: %v", err)
				}
				return target
			},
			skip: func(t *testing.T) {
				if os.Geteuid() == 0 {
					t.Skip("running as root, for whom mode 000 is readable: the unreadable-target class cannot be staged")
				}
			},
		},
		{
			name: "a directory",
			plant: func(t *testing.T, object, _ string) *plantedTarget {
				if err := os.Mkdir(object, 0o700); err != nil {
					t.Fatalf("plant the directory: %v", err)
				}
				return nil
			},
		},
		{
			// The class lstat-first exists for: any party that opened this
			// would block forever with no writer, so a case that completes at
			// all is the proof that no open happened.
			name: "a FIFO with no writer",
			plant: func(t *testing.T, object, _ string) *plantedTarget {
				if err := exec.Command("mkfifo", "--", object).Run(); err != nil { // #nosec G204 -- the operand is this test's own fixture path.
					t.Fatalf("plant the FIFO: %v", err)
				}
				return nil
			},
			skip: func(t *testing.T) {
				if _, err := exec.LookPath("mkfifo"); err != nil {
					t.Skipf("mkfifo is unavailable here: %v", err)
				}
			},
		},
		{
			name: "a socket",
			plant: func(t *testing.T, object, _ string) *plantedTarget {
				listenUnix(t, object)
				return nil
			},
		},
		{
			// Every other open failure, whatever its errno: an entry the lstat
			// admits as a regular file and the open then refuses.
			name: "a regular file the open refuses",
			plant: func(t *testing.T, object, _ string) *plantedTarget {
				if err := os.WriteFile(object, []byte(validExclusionToken+"\n"), 0o000); err != nil {
					t.Fatalf("plant the unreadable regular file: %v", err)
				}
				return nil
			},
			skip: func(t *testing.T) {
				if os.Geteuid() == 0 {
					t.Skip("running as root, for whom mode 000 is readable: the refused-open class cannot be staged")
				}
			},
		},
	}
}

// Every class the classification rule enumerates, against every party kind, and
// each must CLASSIFY within the open-and-verify deadline rather than hang or
// fall through.
//
// The two shared acquirers fail closed under ERR-012 and repair nothing; the
// exclusive remover proceeds under the Absent-object arbitration custody,
// because a workspace whose object is unusable must stay removable — a
// destroyed object makes a workspace unusable, never unremovable (D-009).
func TestContainmentClassifiesEveryClassForEveryParty(t *testing.T) {
	for _, tc := range containmentCases() {
		t.Run(tc.name, func(t *testing.T) {
			requireCustodyTooling(t)
			if tc.skip != nil {
				tc.skip(t)
			}

			t.Run("span holder", func(t *testing.T) {
				root := t.TempDir()
				dir := stageExclusionWorkspace(t, root, "ws-contained", nil)
				target := tc.plant(t, remote.ExclusionObjectPath(dir), t.TempDir())

				cmd, _ := startHolderProcess(t, root, dir, "")
				code := awaitExit(t, cmd, "the span holder")
				if code != remote.ExclusionExitUnusable {
					t.Errorf("holder status = %d, want %d", code, remote.ExclusionExitUnusable)
				}
				target.verify(t)
			})

			t.Run("command wrapper", func(t *testing.T) {
				root := t.TempDir()
				dir := stageExclusionWorkspace(t, root, "ws-contained", nil)
				object := remote.ExclusionObjectPath(dir)
				target := tc.plant(t, object, t.TempDir())

				marker := filepath.Join(t.TempDir(), "started")
				triple := remote.IdentityTriple{Device: 1, Inode: 2, Token: validExclusionToken}
				res := runWrapper(t, runGroupLeaderScript, triple, dir, object, true,
					"sh", "-c", "printf 'started\\n' >> "+shellQuote(marker))
				if res.provenHold() || res.code != wrapperExitNoProvenHold {
					t.Errorf("wrapper status = %d, stdout %q, want a refusal at %d", res.code, res.out, wrapperExitNoProvenHold)
				}
				if _, err := os.Stat(marker); err == nil {
					t.Error("the wrapper started the requested command on an unusable object")
				}
				target.verify(t)
			})

			t.Run("exclusive remover", func(t *testing.T) {
				root := t.TempDir()
				const base = "ws-contained"
				dir := stageExclusionWorkspace(t, root, base, nil)
				target := tc.plant(t, remote.ExclusionObjectPath(dir), t.TempDir())

				if got := runReclaimAt(t, reclaimWorkspacesScript, root, "", base); got != outcomeRemoved {
					t.Errorf("removal outcome = %q, want %q: an unusable object made a workspace unremovable", got, outcomeRemoved)
				}
				mustBeGone(t, dir, "a workspace whose object was unusable")
				target.verify(t)
				// The removal followed no link: the external target is still
				// where it was, which target.verify has just established, and
				// the removal renamed nothing aside that survived.
				for _, grave := range mustGlob(t, filepath.Join(root, ".reclaim-*")) {
					t.Errorf("a grave survived the removal: %s", grave)
				}
			})
		})
	}
}

// The descriptor-side detection: a symlink swapped in AROUND the open cannot be
// caught by any check on the name, so it is caught on the descriptor — by the
// /proc/self/fd comparison against the canonical path, by the regular-file
// check on the descriptor, and by the not-a-symlink re-check — and the
// descriptor is closed before any `flock` is attempted.
//
// Staging: the object is a symlink to a regular file inside another directory
// at the moment the party runs. The lstat rejects it outright, which is the
// stronger outcome; the descriptor checks are what would catch it had the
// lstat been raced, and their presence is pinned by
// internal/remote's TestExclusionContainmentIsLstatFirstAndLocksOutsideTheDeadline.
// What this case adds is the observable consequence: the target is never
// locked, and no lock was ever taken at the object's name either.
func TestContainmentTakesNoLockOnASwappedSymlinkTarget(t *testing.T) {
	requireCustodyTooling(t)

	root := t.TempDir()
	dir := stageExclusionWorkspace(t, root, "ws-swapped-symlink", nil)
	object := remote.ExclusionObjectPath(dir)
	sandbox := t.TempDir()
	target := plantTarget(t, sandbox)
	// A well-formed token in the target, so a party that followed the link and
	// locked it would SUCCEED — which is exactly what must not happen.
	if err := os.WriteFile(target.path, []byte(validExclusionToken+"\n"), 0o600); err != nil {
		t.Fatalf("prepare the external target: %v", err)
	}
	fi, err := os.Stat(target.path)
	if err != nil {
		t.Fatalf("stat the external target: %v", err)
	}
	target.stat, target.body = fi, []byte(validExclusionToken+"\n")
	if err := os.Symlink(target.path, object); err != nil {
		t.Fatalf("plant the symlink: %v", err)
	}

	cmd, _ := startHolderProcess(t, root, dir, "")
	if code := awaitExit(t, cmd, "the span holder"); code != remote.ExclusionExitUnusable {
		t.Errorf("holder status = %d, want %d: a symlink to a well-formed token was accepted", code, remote.ExclusionExitUnusable)
	}
	target.verify(t)
}

// listenUnix plants a listening unix socket at the object's name and closes it
// with the case. A socket is one of the classes the lstat must reject with no
// open at all.
func listenUnix(t *testing.T, object string) {
	t.Helper()
	l, err := net.Listen("unix", object)
	if err != nil {
		t.Skipf("a unix socket cannot be created here: %v", err)
	}
	t.Cleanup(func() { _ = l.Close() })
}

// awaitExit waits for a started worker script and returns its status, failing
// the case if it never classifies: "classifies rather than hangs" is the
// property, so a timeout here is a real failure and not flakiness.
func awaitExit(t *testing.T, cmd *exec.Cmd, what string) int {
	t.Helper()
	done := make(chan int, 1)
	go func() {
		_ = cmd.Wait()
		done <- cmd.ProcessState.ExitCode()
	}()
	select {
	case code := <-done:
		return code
	case <-time.After(4 * remote.ExclusionOpenVerifyDeadline):
		t.Fatalf("%s never classified the object", what)
		return -1
	}
}

// ---- PV-T9-006, PV-T9-007: what the open-and-verify deadline bounds ----

// lstatlessOpen returns [remote.ExclusionShellFunctions] with the lstat
// classification removed, so that rexec_exclusion_open reaches its open on an
// entry the shipped rule would have rejected without opening.
//
// Why a mutant rather than a staged swap, which is what FR-031 actually
// describes: the shipped snippet runs no PATH-resolvable command between the
// lstat and the open — the steps in between are `trap`, an assignment, and a
// subshell fork, all builtins — so no stub can pause the acquirer inside that
// interval, and a stub in the guard's own `timeout` cannot win: it must fork,
// exec and read /proc before it could signal, while the acquirer reaches its
// open in microseconds. Any "swap it now" attempt is therefore a race whose
// losing side is silent, which T9's invariants forbid outright.
//
// What the swap produces is a *state*: the acquirer executing its open on a
// writer-less FIFO with the deadline already running. This mutant produces that
// exact state deterministically, and the shipped script is asserted against the
// same FIFO in the same case, where its lstat rejects it at once. The two halves
// together say what the swap case says: the classification comes first, and when
// an open does block, the deadline — and only the deadline — ends it.
func lstatlessOpen(t *testing.T) string {
	t.Helper()
	return injectOnce(t, remote.ExclusionShellFunctions,
		"  if [ -L \"$rexec_object\" ] || [ ! -f \"$rexec_object\" ]; then\n    return 1\n  fi\n",
		"")
}

// openVerifyDriver wraps one acquisition rule set in a script that does exactly
// what a shared acquirer does — classify, open, verify, then take the shared
// lock — and nothing else, so that a case can time the boundary between the
// bounded part and the unbounded one.
func openVerifyDriver(functions string) string {
	reject := strconv.Itoa(remote.ExclusionExitUnusable)
	return `set -u
object=$1
canonical=$2
deadline=$3

` + functions + `

rexec_exclusion_open "$object" "$canonical" "$deadline" ` + reject + ` || exit ` + reject + `
flock -s 7 || exit ` + reject + `
exit 0`
}

// runOpenVerify runs one such driver and reports its status and how long it
// took, which is the only way to tell an expiry from an immediate rejection:
// both leave the same status by design.
func runOpenVerify(t *testing.T, functions, object, canonical string) (int, time.Duration) {
	t.Helper()
	cmd := exec.Command("sh", "-c", openVerifyDriver(functions), "open-verify-test", // #nosec G204 -- the script is built from this package's own constants and the operands are this test's fixtures.
		object, canonical, strconv.Itoa(int(remote.ExclusionOpenVerifyDeadline.Seconds())))
	start := time.Now()
	err := cmd.Run()
	elapsed := time.Since(start)
	if cmd.ProcessState == nil {
		t.Fatalf("run the acquisition driver: %v", err)
	}
	return cmd.ProcessState.ExitCode(), elapsed
}

// PV-T9-007's pair, and the reason it is a pair: only the two halves together
// decide what the deadline bounds.
//
// Combined case — a legitimate exclusive publication hold outlasting the
// deadline must NOT cut short a shared acquirer whose open and verification
// finished inside it: the acquirer waits in `flock -s 7`, acquires when the
// publisher releases, and proceeds. Control — an open that genuinely blocks
// must be ended by the deadline.
//
// The discriminators, stated so neither half can be passed alone: an
// implementation that wrapped the flock in the same `timeout` would pass the
// control and fail the combined case, and one that bounded nothing would pass
// the combined case and hang forever in the control, failing it by timeout.
func TestOpenAndVerifyDeadlineBoundsTheOpenAndNeverTheLockWait(t *testing.T) {
	t.Run("combined: a publication hold outlasting the deadline delays the acquirer and never expires it", func(t *testing.T) {
		requireCustodyTooling(t)

		root := t.TempDir()
		dir := stageExclusionWorkspace(t, root, "ws-deadline-combined", nil)

		// The publisher is paused holding its own exclusive publication lock,
		// which is the legitimate state a bootstrapping client is in; the pause
		// is after the real lock, so what the acquirer meets is a genuine hold.
		g := newGate(t)
		stubDir := t.TempDir()
		realFlock := mustLookPath(t, "flock")
		writeStubAt(t, stubDir, "flock", "#!/bin/sh\ncase \"$*\" in\n\"-x 7\")\n"+
			shellQuote(realFlock)+" \"$@\"\nrc=$?\n"+g.shell()+"exit $rc\n;;\nesac\n"+
			"exec "+shellQuote(realFlock)+" \"$@\"\n")
		_, publisher := startHolderProcess(t, root, dir, stubDir)
		g.await(t)

		acquired := make(chan string, 1)
		_, acquirerOut := startHolderProcess(t, root, dir, "")
		go func() { acquired <- awaitHold(t, acquirerOut) }()

		// The acquirer's own open and verification are over in microseconds, so
		// everything past this point is the flock wait. Outlasting the deadline
		// here is the whole case: an expiry would end it with a status instead.
		select {
		case <-acquired:
			t.Fatal("the acquirer reported a hold while the publication lock was still held, so this case stages nothing")
		case <-time.After(remote.ExclusionOpenVerifyDeadline + 2*time.Second):
		}

		g.release(t)
		select {
		case token := <-acquired:
			if !remote.ValidGenerationToken(token) {
				t.Errorf("the acquirer reported the malformed token %q", token)
			}
		case <-time.After(60 * time.Second):
			t.Fatal("the acquirer never acquired after the publication hold ended")
		}
		awaitHold(t, publisher)
		mustExist(t, filepath.Join(dir, "tree"), "the mirror directory the acquired workspace is used through")
	})

	t.Run("control: an open that blocks is ended by the deadline", func(t *testing.T) {
		requireCustodyTooling(t)
		if _, err := exec.LookPath("mkfifo"); err != nil {
			t.Skipf("mkfifo is unavailable here: %v", err)
		}

		root := t.TempDir()
		dir := stageExclusionWorkspace(t, root, "ws-deadline-control", nil)
		object := remote.ExclusionObjectPath(dir)
		if err := exec.Command("mkfifo", "--", object).Run(); err != nil { // #nosec G204 -- the operand is this test's own fixture path.
			t.Fatalf("plant the writer-less FIFO: %v", err)
		}
		canonical := filepath.Join(mustResolve(t, dir), remote.ExclusionObjectName)

		// The shipped rule classifies it with no open at all, which is why the
		// same FIFO cannot exercise the deadline through it.
		code, elapsed := runOpenVerify(t, remote.ExclusionShellFunctions, object, canonical)
		if code != remote.ExclusionExitUnusable {
			t.Errorf("the shipped rule exited %d on a writer-less FIFO, want %d", code, remote.ExclusionExitUnusable)
		}
		if elapsed > remote.ExclusionOpenVerifyDeadline/2 {
			t.Errorf("the shipped rule took %v to reject a FIFO, so it opened it rather than classifying it", elapsed)
		}

		// The same FIFO, reached at the open: the deadline must end it, and end
		// it at the deadline rather than at some unrelated bound.
		code, elapsed = runOpenVerify(t, lstatlessOpen(t), object, canonical)
		if code != remote.ExclusionExitUnusable {
			t.Errorf("a blocking open exited %d, want the reject status %d", code, remote.ExclusionExitUnusable)
		}
		if elapsed < remote.ExclusionOpenVerifyDeadline {
			t.Errorf("a blocking open ended after %v, before the %v deadline: it was not the deadline that ended it",
				elapsed, remote.ExclusionOpenVerifyDeadline)
		}
		if elapsed > 3*remote.ExclusionOpenVerifyDeadline {
			t.Errorf("a blocking open ran for %v, so the deadline did not bound it", elapsed)
		}
		if fi, err := os.Lstat(object); err != nil || fi.Mode()&os.ModeNamedPipe == 0 {
			t.Errorf("the FIFO at the object path was replaced: %v", err)
		}
	})
}

// mustResolve is the canonical workspace directory the descriptor verification
// compares against, resolved the same way rexec_exclusion_canonical resolves it.
func mustResolve(t *testing.T, dir string) string {
	t.Helper()
	out, err := exec.Command("readlink", "-f", "--", dir).Output() // #nosec G204 -- the operand is this test's own fixture path.
	if err != nil {
		t.Fatalf("resolve %s: %v", dir, err)
	}
	return strings.TrimSpace(string(out))
}

// The remaining two classes of the containment matrix, both of which are
// defined by what the OPEN does rather than by what the lstat sees, and both
// asserted to classify without any lock.
//
// An entry unlinked between the lstat and the open reaches the open as ENOENT;
// the mutant above is what puts the acquirer there deterministically, for the
// reason its comment gives. The shipped rule meets the same absence at its
// lstat and classifies it identically, which is the property the plan requires:
// the two paths are one outcome, not two.
func TestContainmentClassifiesAnEntryThatIsGoneAtTheOpen(t *testing.T) {
	requireCustodyTooling(t)

	root := t.TempDir()
	dir := stageExclusionWorkspace(t, root, "ws-unlinked", nil)
	object := remote.ExclusionObjectPath(dir)
	canonical := filepath.Join(mustResolve(t, dir), remote.ExclusionObjectName)

	for _, tc := range []struct {
		name      string
		functions string
	}{
		{name: "classified at the lstat", functions: remote.ExclusionShellFunctions},
		{name: "reaching the open as ENOENT", functions: lstatlessOpen(t)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, elapsed := runOpenVerify(t, tc.functions, object, canonical)
			if code != remote.ExclusionExitUnusable {
				t.Errorf("status = %d, want the reject status %d", code, remote.ExclusionExitUnusable)
			}
			if elapsed > remote.ExclusionOpenVerifyDeadline/2 {
				t.Errorf("classification took %v, so it did not classify promptly", elapsed)
			}
		})
	}
	// No lock was taken at the object's name, and nothing was created there: a
	// removing or repairing party would have left an entry behind.
	if _, err := os.Lstat(object); !os.IsNotExist(err) {
		t.Errorf("an acquirer created something at the absent object's path: %v", err)
	}
}

// A device node is the last class the rule enumerates. It is skipped rather
// than faked where the harness cannot create one: mknod for a character device
// needs CAP_MKNOD, which an ordinary test user does not have, and a fake would
// prove nothing about the class.
func TestContainmentRejectsADeviceNode(t *testing.T) {
	requireCustodyTooling(t)

	root := t.TempDir()
	dir := stageExclusionWorkspace(t, root, "ws-device", nil)
	object := remote.ExclusionObjectPath(dir)
	if err := exec.Command("mknod", "--", object, "c", "1", "3").Run(); err != nil { // #nosec G204 -- the operand is this test's own fixture path.
		t.Skipf("a device node cannot be created here (CAP_MKNOD is required): %v", err)
	}

	cmd, _ := startHolderProcess(t, root, dir, "")
	if code := awaitExit(t, cmd, "the span holder"); code != remote.ExclusionExitUnusable {
		t.Errorf("holder status = %d, want %d", code, remote.ExclusionExitUnusable)
	}
	if got := runReclaimAt(t, reclaimWorkspacesScript, root, "", "ws-device"); got != outcomeRemoved {
		t.Errorf("removal outcome = %q, want %q: a device node made a workspace unremovable", got, outcomeRemoved)
	}
}

// ---- PV-T9-002: acquisition and the bounded revalidation retry ----

// mismatchingStatStub shadows the path `stat` the post-lock revalidation runs —
// and only that one, never the descriptor `stat` the identity is read from — so
// that the workspace-root path appears to resolve somewhere other than the
// locked descriptor.
//
// count bounds how many calls are distorted: one distorted call proves the
// retry recovers, and distorting every call proves the retry is BOUNDED rather
// than an unbounded poll, which is the property that keeps a client from
// hanging on a workspace it can never prove.
func mismatchingStatStub(t *testing.T, dir string, count int, counter string) {
	t.Helper()
	real := mustLookPath(t, "stat")
	writeStubAt(t, dir, "stat", "#!/bin/sh\ncase \"$*\" in\n\"-c %d %i -- \"*)\n"+
		"n=$(cat "+shellQuote(counter)+" 2>/dev/null || printf 0)\n"+
		"n=$((n + 1))\nprintf '%s' \"$n\" > "+shellQuote(counter)+"\n"+
		"if [ \"$n\" -le "+strconv.Itoa(count)+" ]; then printf '%s\\n' '999999 999999'; exit 0; fi\n;;\nesac\n"+
		"exec "+shellQuote(real)+" \"$@\"\n")
}

// The revalidation retry is bounded and it recovers: a path that momentarily
// disagrees with the locked descriptor is retried and then accepted, and a path
// that never agrees ends the acquisition with the revalidation status instead of
// retrying forever.
func TestAcquisitionRevalidationRetriesBoundedly(t *testing.T) {
	t.Run("a transient mismatch is retried and the hold is proved", func(t *testing.T) {
		requireCustodyTooling(t)

		root := t.TempDir()
		dir := stageExclusionWorkspace(t, root, "ws-revalidate", []byte(validExclusionToken+"\n"))
		stubDir := t.TempDir()
		mismatchingStatStub(t, stubDir, 1, filepath.Join(t.TempDir(), "calls"))

		_, out := startHolderProcess(t, root, dir, stubDir)
		if got := awaitHold(t, out); got != validExclusionToken {
			t.Errorf("token = %q, want the staged %q", got, validExclusionToken)
		}
	})

	t.Run("a mismatch that never resolves ends the acquisition", func(t *testing.T) {
		requireCustodyTooling(t)

		root := t.TempDir()
		dir := stageExclusionWorkspace(t, root, "ws-revalidate-never", []byte(validExclusionToken+"\n"))
		stubDir := t.TempDir()
		// Every call distorted: the acquirer must give up with the revalidation
		// status rather than poll, and must do so well inside this case's own
		// bound, which is what "bounded" means observably.
		mismatchingStatStub(t, stubDir, 1000, filepath.Join(t.TempDir(), "calls"))

		cmd, _ := startHolderProcess(t, root, dir, stubDir)
		if code := awaitExit(t, cmd, "the span holder"); code != remote.ExclusionExitRevalidate {
			t.Errorf("holder status = %d, want %d", code, remote.ExclusionExitRevalidate)
		}
		mustExist(t, remote.ExclusionObjectPath(dir), "the object a failed revalidation must leave alone")
		body, err := os.ReadFile(remote.ExclusionObjectPath(dir)) // #nosec G304 -- the path is this test's own fixture.
		if err != nil || strings.TrimSpace(string(body)) != validExclusionToken {
			t.Errorf("a failed revalidation rewrote the object: %q, %v", body, err)
		}
	})
}

// ---- PV-T9-003: an exclusive remover meeting a publication in progress ----

// The third party of the publication interval: a remover that reaches the
// object while a bootstrap holds it exclusively must report contention and exit
// 0 — contention is the protocol working, not a fault — and must leave the
// workspace, the object and the in-flight bootstrap untouched.
func TestPublicationInProgressIsReportedAsContentionByAnExclusiveRemover(t *testing.T) {
	requireCustodyTooling(t)

	root := t.TempDir()
	const base = "ws-publishing"
	dir := stageExclusionWorkspace(t, root, base, nil)

	g := newGate(t)
	stubDir := t.TempDir()
	realFlock := mustLookPath(t, "flock")
	writeStubAt(t, stubDir, "flock", "#!/bin/sh\ncase \"$*\" in\n\"-x 7\")\n"+
		shellQuote(realFlock)+" \"$@\"\nrc=$?\n"+g.shell()+"exit $rc\n;;\nesac\n"+
		"exec "+shellQuote(realFlock)+" \"$@\"\n")
	_, out := startHolderProcess(t, root, dir, stubDir)
	g.await(t)

	if got := runReclaimAt(t, reclaimWorkspacesScript, root, "", base); got != outcomeActive {
		t.Errorf("outcome = %q, want %q for a workspace whose object is being published", got, outcomeActive)
	}
	mustExist(t, dir, "a workspace whose bootstrap was mid-publication")
	for _, grave := range mustGlob(t, filepath.Join(root, ".reclaim-*")) {
		t.Errorf("the remover renamed a publishing workspace aside: %s", grave)
	}

	// The publication then completes normally, which is what proves the
	// remover left it intact rather than merely failing to delete it.
	g.release(t)
	awaitHold(t, out)
	mustExist(t, filepath.Join(dir, "tree"), "the mirror directory of a completed bootstrap")
}

// ---- PV-T9-004: the token lifecycle and the malformed-token pair ----

// The malformed-token pair, asserted as a pair because each half alone states
// the wrong rule: a token no shared acquirer will accept must still leave the
// workspace removable by both exclusive removers under their own custody. A
// destroyed token makes a workspace unusable, never unremovable (D-009).
func TestMalformedTokenIsRefusedToSharersAndStillRemovable(t *testing.T) {
	requireCustodyTooling(t)

	malformed := []byte("not-a-token\n")

	t.Run("refused by the span holder", func(t *testing.T) {
		root := t.TempDir()
		dir := stageExclusionWorkspace(t, root, "ws-malformed", malformed)
		cmd, _ := startHolderProcess(t, root, dir, "")
		if code := awaitExit(t, cmd, "the span holder"); code != remote.ExclusionExitUnusable {
			t.Errorf("holder status = %d, want %d", code, remote.ExclusionExitUnusable)
		}
		body, err := os.ReadFile(remote.ExclusionObjectPath(dir)) // #nosec G304 -- the path is this test's own fixture.
		if err != nil || string(body) != string(malformed) {
			t.Errorf("the holder repaired or replaced the malformed token: %q, %v", body, err)
		}
	})

	t.Run("refused by the command wrapper", func(t *testing.T) {
		root := t.TempDir()
		dir := stageExclusionWorkspace(t, root, "ws-malformed", malformed)
		marker := filepath.Join(t.TempDir(), "started")
		triple := remote.IdentityTriple{Device: 1, Inode: 2, Token: validExclusionToken}
		res := runWrapper(t, runGroupLeaderScript, triple, dir, remote.ExclusionObjectPath(dir), true,
			"sh", "-c", "printf 'started\\n' >> "+shellQuote(marker))
		if res.provenHold() || res.code != wrapperExitNoProvenHold {
			t.Errorf("wrapper status = %d, stdout %q, want a refusal at %d", res.code, res.out, wrapperExitNoProvenHold)
		}
		if _, err := os.Stat(marker); err == nil {
			t.Error("the wrapper started the requested command on a malformed token")
		}
	})

	t.Run("still removable by reclaim", func(t *testing.T) {
		root := t.TempDir()
		dir := stageExclusionWorkspace(t, root, "ws-malformed", malformed)
		if got := runReclaimAt(t, reclaimWorkspacesScript, root, "", "ws-malformed"); got != outcomeRemoved {
			t.Errorf("outcome = %q, want %q: a malformed token made a workspace unremovable", got, outcomeRemoved)
		}
		mustBeGone(t, dir, "a workspace whose token was destroyed")
	})

	t.Run("still removable by clean --all", func(t *testing.T) {
		root := t.TempDir()
		dir := stageExclusionWorkspace(t, root, "ws-malformed", malformed)
		if got := runCleanAll(t, root, "", "ws-malformed"); got != outcomeRemoved {
			t.Errorf("outcome = %q, want %q: a malformed token made a workspace unremovable", got, outcomeRemoved)
		}
		mustBeGone(t, dir, "a workspace whose token was destroyed")
	})
}

// The token is written once and never again: it survives a whole invocation —
// synchronization, execution and retrieval — a second invocation, a
// `clean --cache`, and a listing pass, on the same inode and with the same
// bytes.
//
// `clean --cache` is the load-bearing one: it removes worker-side state inside
// the workspace and must withhold the exclusion object exactly as it withholds
// the mirror, because a `--cache` that took the object would replace the inode
// a live span is holding.
func TestGenerationTokenIsInvariantAcrossTheWholeLifecycle(t *testing.T) {
	exclusionFlock(t)
	p := newInproc(t)
	p.rootConfig(t, "")
	w := installFakeWorker(t)

	if code := run([]string{"--", "sh", "-c", "mkdir -p dist && printf 'artifact\\n' > dist/a"}); code != 0 {
		_, stderr := p.output()
		t.Fatalf("the first invocation exited %d (stderr %q)", code, stderr)
	}
	workspace := workspaceFor(w, t)
	object := remote.ExclusionObjectPath(workspace)
	first, firstToken := objectIdentity(t, object)

	if code := run([]string{"--pull", "dist", "--", "sh", "-c", "printf 'again\\n' > dist/b"}); code != 0 {
		_, stderr := p.output()
		t.Fatalf("the retrieving invocation exited %d (stderr %q)", code, stderr)
	}
	if code := run([]string{"clean", "--cache"}); code != 0 {
		_, stderr := p.output()
		t.Fatalf("clean --cache exited %d (stderr %q)", code, stderr)
	}
	mustExist(t, object, "the exclusion object clean --cache must withhold from removal")

	// A listing pass reads every workspace; it must neither enumerate the object
	// as a workspace nor disturb it.
	_, done := startShell(t, workspaceListScript, "rexec-workspace-list", "", filepath.Dir(workspace))
	if listing := awaitScript(t, done, "workspace listing"); strings.Contains(listing, remote.ExclusionObjectName) {
		t.Errorf("the listing enumerated the exclusion object: %q", listing)
	}

	last, lastToken := objectIdentity(t, object)
	if !os.SameFile(first, last) {
		t.Error("the exclusion object was replaced during the lifecycle: a new inode is a new generation")
	}
	if lastToken != firstToken {
		t.Errorf("the generation token changed from %q to %q across the lifecycle", firstToken, lastToken)
	}
	if !remote.ValidGenerationToken(lastToken) {
		t.Errorf("the object carries the malformed token %q", lastToken)
	}
}

// objectIdentity reads the object's inode identity and its token together,
// which is the pair a run must not change.
func objectIdentity(t *testing.T, object string) (os.FileInfo, string) {
	t.Helper()
	fi, err := os.Stat(object)
	if err != nil {
		t.Fatalf("stat the exclusion object: %v", err)
	}
	body, err := os.ReadFile(object) // #nosec G304 -- the path is the harness's own worker workspace.
	if err != nil {
		t.Fatalf("read the exclusion object: %v", err)
	}
	return fi, strings.TrimSpace(string(body))
}

// The swap FR-031 names, staged rather than approximated: a regular file that
// the `lstat` admits and that is a writer-less FIFO by the time the open runs
// must expire the open-and-verify deadline instead of blocking forever.
//
// The pause point is the watchdog-pid probe, `rexec_self=$(exec sh -c 'echo
// $PPID')`, which is the one PATH-resolvable command the shipped rule runs
// between its `lstat` and its open. Pausing a `sh` shim there stops the
// acquirer with the classification already behind it and the open still ahead,
// which is exactly the interval the case needs; the swap then happens while the
// acquirer is stopped, so nothing here is raced.
//
// Cross-file contract with rexec_exclusion_open in
// [remote.ExclusionShellFunctions]: the matched argv is that probe's. If the
// probe is removed or reshaped — it was introduced to make the expiry unwind the
// process that armed the trap, so that a subshell remover survives it — this
// shim stops matching and the case fails at the gate rather than passing
// vacuously.
func TestContainmentBoundsARegularFileSwappedForAFifoAfterTheLstat(t *testing.T) {
	requireCustodyTooling(t)
	if _, err := exec.LookPath("mkfifo"); err != nil {
		t.Skipf("mkfifo is unavailable here: %v", err)
	}

	root := t.TempDir()
	dir := stageExclusionWorkspace(t, root, "ws-swapped-fifo", []byte(validExclusionToken+"\n"))
	object := remote.ExclusionObjectPath(dir)

	g := newGate(t)
	stubDir := t.TempDir()
	realSh := mustLookPath(t, "sh")
	writeStubAt(t, stubDir, "sh", "#!/bin/sh\ncase \"$*\" in\n\"-c echo \\$PPID\")\n"+g.shell()+";;\nesac\n"+
		"exec "+shellQuote(realSh)+" \"$@\"\n")

	cmd, _ := startHolderProcess(t, root, dir, stubDir)
	g.await(t)

	if fi, err := os.Lstat(object); err != nil || !fi.Mode().IsRegular() {
		t.Fatalf("the object is not the regular file the acquirer classified: %v", err)
	}
	if err := os.Remove(object); err != nil {
		t.Fatalf("unlink the classified regular file: %v", err)
	}
	if err := exec.Command("mkfifo", "--", object).Run(); err != nil { // #nosec G204 -- the operand is this test's own fixture path.
		t.Fatalf("swap in the writer-less FIFO: %v", err)
	}

	start := time.Now()
	g.release(t)
	code := awaitExit(t, cmd, "the span holder")
	elapsed := time.Since(start)

	if code != remote.ExclusionExitUnusable {
		t.Errorf("holder status = %d, want the unusable status %d", code, remote.ExclusionExitUnusable)
	}
	if elapsed < remote.ExclusionOpenVerifyDeadline {
		t.Errorf("the acquirer gave up after %v, before the %v deadline, so it never reached the blocking open",
			elapsed, remote.ExclusionOpenVerifyDeadline)
	}
	if elapsed > 3*remote.ExclusionOpenVerifyDeadline {
		t.Errorf("the acquirer ran for %v: the deadline did not bound the blocked open", elapsed)
	}
	if fi, err := os.Lstat(object); err != nil || fi.Mode()&os.ModeNamedPipe == 0 {
		t.Errorf("the swapped-in FIFO was replaced or removed by the acquirer: %v", err)
	}
	if probeLocked(t, dir) {
		t.Error("the workspace directory is locked after an expiry, so the expiry did not unwind cleanly")
	}
}
