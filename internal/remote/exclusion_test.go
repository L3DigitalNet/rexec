package remote

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The script-contract cases below read the emitted worker script as text. They
// exist because the properties FR-031 makes normative are properties of the
// *order* of the worker's steps, and the order is only observable on a real
// worker as a race no unit test can stage. Asserting the emitted text pins the
// order that the real-filesystem cases further down then exercise end to end.

// indexOf fails the case when needle is missing, so an ordering assertion can
// never silently pass on two absent steps.
func indexOf(t *testing.T, script, needle string) int {
	t.Helper()
	i := strings.Index(script, needle)
	if i < 0 {
		t.Fatalf("the emitted script contains no %q", needle)
	}
	return i
}

// captureDebugLog redirects the default logger for one case and returns what
// was written so far. Debug level is deliberate: cmd/rexec attaches a
// debug-level file handler on every run, so anything this package logs at that
// level is persisted to .rexec/diagnostics.log.
func captureDebugLog(t *testing.T) func() string {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	t.Cleanup(func() { slog.SetDefault(prev) })
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	return buf.String
}

// formatSeconds renders a duration for `sleep`, whose GNU implementation the
// worker baseline provides and which accepts a fractional argument.
func formatSeconds(d time.Duration) string {
	return strconv.FormatFloat(d.Seconds(), 'f', 3, 64)
}

func requireWorkerTools(t *testing.T) {
	t.Helper()
	requireShell(t)
	for _, tool := range []string{"flock", "timeout", "stat", "readlink", "od"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("worker baseline tool %s is not available here", tool)
		}
	}
	if _, err := os.Stat("/proc/self/fd"); err != nil {
		t.Skip("/proc/self/fd is not available here")
	}
}

// PV-T2-001: classification is lstat-first, the open is read-only, exactly the
// open and the descriptor verification are bounded by the open-and-verify
// deadline, and the flock is taken outside that bound.
func TestExclusionContainmentIsLstatFirstAndLocksOutsideTheDeadline(t *testing.T) {
	script := ExclusionShellFunctions

	lstat := indexOf(t, script, `[ -L "$rexec_object" ] || [ ! -f "$rexec_object" ]`)
	deadline := indexOf(t, script, `timeout "$rexec_deadline"`)
	open := indexOf(t, script, `exec 7<"$rexec_object"`)
	fdcheck := indexOf(t, script, `readlink /proc/self/fd/7`)
	fstat := indexOf(t, script, `[ ! -f /proc/self/fd/7 ]`)
	notLink := indexOf(t, script, `|| [ -L "$rexec_object" ]`)
	// The deadline ends at the LAST guard release: the earlier ones are the
	// rejection paths, which must also leave no watchdog behind.
	indexOf(t, script, `kill "$rexec_guard"`)
	release := strings.LastIndex(script, `kill "$rexec_guard"`)

	if lstat > deadline || deadline > open || open > fdcheck || fdcheck > fstat || fstat > notLink || notLink > release {
		t.Fatalf("containment steps are out of order: lstat=%d deadline=%d open=%d fd=%d fstat=%d notlink=%d release=%d",
			lstat, deadline, open, fdcheck, fstat, notLink, release)
	}

	if strings.Contains(script, `exec 7>"$rexec_object"`) || strings.Contains(script, `exec 7<>"$rexec_object"`) {
		t.Fatal("the acquisition opens the object for writing; it must open read-only")
	}
	// No lock may be taken anywhere in the containment sequence: the flock
	// belongs to the caller, outside the deadline.
	if strings.Contains(script[deadline:release], "flock") {
		t.Fatal("a flock is taken inside the bounded open-and-verify sequence")
	}

	holder := ExclusionHolderScript()
	lock := indexOf(t, holder, "flock -s 7")
	verify := indexOf(t, holder, "rexec_exclusion_open")
	if verify > lock {
		t.Fatalf("the holder locks (at %d) before it verifies the descriptor (at %d)", lock, verify)
	}
}

// PV-T2-001: the object's path is an operand rather than a basename the worker
// re-derives, so the worker and internal/remote cannot disagree about it
// (D-006).
func TestExclusionObjectPathIsAPassedOperand(t *testing.T) {
	if got := ExclusionObjectPath("/w/abc"); got != "/w/abc/"+ExclusionObjectName {
		t.Fatalf("ExclusionObjectPath = %q", got)
	}
	if strings.Contains(ExclusionHolderScript(), ExclusionObjectName) {
		t.Fatalf("the holder script embeds the literal %q instead of taking the path as an operand", ExclusionObjectName)
	}
	if !strings.Contains(ExclusionHolderScript(), "object=$5") {
		t.Fatal("the holder script does not take the object path as an operand")
	}
}

// PV-T2-002: the publication sequence is exactly D-004's order, the stamp
// refresh falls under the exclusive hold, and the downgrade is a
// release-then-acquire pair rather than a lock conversion.
func TestExclusionPublicationOrderIsExactlyTheSpecifiedSequence(t *testing.T) {
	script := ExclusionHolderScript()

	steps := []string{
		`flock -x 6`,                 // 1. arbitration lock, exclusively
		`exec 7>"$object"`,           // 2. O_EXCL create of the object
		`flock -x 7`,                 // 3. exclusive lock on the new descriptor
		`printf '%s\n' "$token"`,     // 4. write and flush the token
		`touch -- "$stamp"`,          // 5. refresh the last-used stamp
		`flock -u 7`,                 // 6a. release the exclusive lock
		`flock -s 7`,                 // 6b. take a shared lock on that descriptor
		`rexec_exclusion_revalidate`, // 7. revalidate the path
		`exec 6<&-`,                  // 8. release the arbitration lock
	}
	// The create is guarded by noclobber, which is what makes it O_EXCL.
	if i, j := indexOf(t, script, "set -C"), indexOf(t, script, `exec 7>"$object"`); i > j {
		t.Fatal("the object is created without noclobber, so the create is not exclusive")
	}

	prev := -1
	for _, step := range steps {
		at := strings.Index(script[prev+1:], step)
		if at < 0 {
			t.Fatalf("publication step %q does not appear after the step before it", step)
		}
		prev += 1 + at
	}
}

// PV-T2-003: the arbitration lock is a read-only descriptor on the workspaces
// root directory, creates nothing, and is taken only on the absent-object path.
func TestExclusionArbitrationTakesTheRootDirectoryOnlyWhenTheObjectIsAbsent(t *testing.T) {
	script := ExclusionHolderScript()

	if !strings.Contains(script, `exec 6<"$root"`) {
		t.Fatal("the arbitration lock is not taken on a read-only descriptor of the workspaces root")
	}
	if strings.Contains(script, `exec 6>"$root"`) || strings.Contains(script, `"$root"/`) {
		t.Fatal("the arbitration path creates or writes state below the workspaces root")
	}
	// The root open lives in the bootstrap function alone, and that function is
	// reached only when the object is absent or a revalidation failed.
	bootstrap := indexOf(t, script, "bootstrap_hold() {")
	root := indexOf(t, script, `exec 6<"$root"`)
	present := indexOf(t, script, "present_hold() {")
	if root < bootstrap || root > indexOf(t, script, "# end bootstrap_hold") {
		t.Fatal("the arbitration lock is taken outside the absent-object bootstrap path")
	}
	if present > bootstrap {
		t.Fatal("present_hold is expected before bootstrap_hold in the script")
	}
}

// PV-T2-004: the token grammar is exactly 32 lowercase hex characters, and
// nothing else is a token.
func TestExclusionTokenGrammarRejectsAnythingButThirtyTwoLowercaseHex(t *testing.T) {
	valid := strings.Repeat("0a1f", 8)
	if !ValidGenerationToken(valid) {
		t.Fatalf("ValidGenerationToken(%q) = false", valid)
	}
	for name, bad := range map[string]string{
		"empty":     "",
		"truncated": valid[:31],
		"long":      valid + "0",
		"uppercase": strings.ToUpper(valid),
		"non-hex":   strings.Repeat("z", 32),
		"spaced":    valid[:31] + " ",
	} {
		if ValidGenerationToken(bad) {
			t.Errorf("ValidGenerationToken accepted the %s token %q", name, bad)
		}
	}
	// The worker enforces the same grammar under the held lock, so the two
	// definitions cannot drift apart silently.
	if !strings.Contains(ExclusionShellFunctions, `[ "${#1}" -eq 32 ]`) {
		t.Error("the worker script does not enforce the fixed token length")
	}
	if !strings.Contains(ExclusionShellFunctions, `*[!0-9a-f]*`) {
		t.Error("the worker script does not enforce the lowercase-hex token alphabet")
	}
	if !strings.Contains(ExclusionHolderScript(), "/dev/urandom") {
		t.Error("the token is not drawn from the worker's cryptographic random source")
	}
}

// PV-T2-004: identity is the whole triple, because device and inode alone are
// reusable by a replacement object at the same path (EC-033).
func TestExclusionIdentityTripleEqualityRequiresAllThreeComponents(t *testing.T) {
	base := IdentityTriple{Device: 66, Inode: 1234, Token: strings.Repeat("ab", 16)}
	if !base.Equal(base) {
		t.Fatal("a triple is not equal to itself")
	}
	for name, other := range map[string]IdentityTriple{
		"device": {Device: 67, Inode: base.Inode, Token: base.Token},
		"inode":  {Device: base.Device, Inode: 9, Token: base.Token},
		"token":  {Device: base.Device, Inode: base.Inode, Token: strings.Repeat("cd", 16)},
	} {
		if base.Equal(other) {
			t.Errorf("triples differing in the %s compared equal", name)
		}
	}
}

// holderTree lays out a workspaces root with one workspace and returns the
// paths the holder takes as operands.
func holderTree(t *testing.T) (root, workspace, worktree string) {
	t.Helper()
	root = t.TempDir()
	workspace = filepath.Join(root, "repo-abc123")
	if err := os.MkdirAll(workspace, 0o750); err != nil {
		t.Fatalf("MkdirAll() = %v", err)
	}
	return root, workspace, filepath.Join(workspace, "tree")
}

// startHolder runs the real holder script through the local shell against a
// real filesystem: the script's behavior is the contract, and a canned runner
// could only replay an assumption about it.
func startHolder(t *testing.T, ctx context.Context, root, workspace, worktree string) (*Session, IdentityTriple, error) {
	t.Helper()
	return testClient(shRunner{}).StartExclusionHolder(ctx, ExclusionSpec{
		Root:      root,
		Workspace: workspace,
		Worktree:  worktree,
	})
}

// PV-T2-001, PV-T2-004: bootstrap creates the object once, at the workspace
// root beside the mirror, carrying exactly one well-formed token; a second
// invocation creates nothing and reuses the same inode and the same token.
func TestExclusionBootstrapCreatesTheObjectExactlyOnce(t *testing.T) {
	requireWorkerTools(t)

	ctx := t.Context()
	root, workspace, worktree := holderTree(t)

	s, triple, err := startHolder(t, ctx, root, workspace, worktree)
	if err != nil {
		t.Fatalf("StartExclusionHolder() = %v", err)
	}

	object := ExclusionObjectPath(workspace)
	body, err := os.ReadFile(object) // #nosec G304 -- the path is inside the test sandbox.
	if err != nil {
		t.Fatalf("the bootstrap created no exclusion object: %v", err)
	}
	if got := strings.TrimSuffix(string(body), "\n"); got != triple.Token || !ValidGenerationToken(got) {
		t.Fatalf("object content = %q, want the reported %d-character token", got, ExclusionTokenLength)
	}
	if !ValidGenerationToken(triple.Token) || triple.Inode == 0 {
		t.Fatalf("reported triple is not complete: inode=%d", triple.Inode)
	}
	if _, err := os.Stat(worktree); err != nil {
		t.Fatalf("the bootstrap did not create the mirror directory: %v", err)
	}
	if _, err := os.Stat(filepath.Join(workspace, WorkspaceStampName)); err != nil {
		t.Fatalf("the bootstrap did not refresh the last-used stamp: %v", err)
	}
	first, err := os.Stat(object)
	if err != nil {
		t.Fatalf("Stat() = %v", err)
	}
	if res := s.Close(); res.Err != nil || res.Code != 0 {
		t.Fatalf("Close() = %+v, want a clean release", res)
	}

	s2, triple2, err := startHolder(t, ctx, root, workspace, worktree)
	if err != nil {
		t.Fatalf("second StartExclusionHolder() = %v", err)
	}
	defer s2.Close()
	if !triple2.Equal(triple) {
		t.Fatal("the second acquisition reports a different identity for the same object")
	}
	second, err := os.Stat(object)
	if err != nil {
		t.Fatalf("Stat() = %v", err)
	}
	if !os.SameFile(first, second) {
		t.Fatal("the second bootstrap replaced the exclusion object instead of reusing it")
	}
}

// PV-T2-004: two workspaces bootstrapped on one worker carry distinct tokens,
// which a token derived from the path, the identity or the pid could not.
func TestExclusionTokensAreDistinctAcrossTwoWorkspaces(t *testing.T) {
	requireWorkerTools(t)

	ctx := t.Context()
	root := t.TempDir()

	tokens := make([]string, 0, 2)
	for _, name := range []string{"repo-aaa", "repo-bbb"} {
		ws := filepath.Join(root, name)
		if err := os.MkdirAll(ws, 0o750); err != nil {
			t.Fatalf("MkdirAll() = %v", err)
		}
		s, triple, err := startHolder(t, ctx, root, ws, filepath.Join(ws, "tree"))
		if err != nil {
			t.Fatalf("StartExclusionHolder(%s) = %v", name, err)
		}
		defer s.Close()
		tokens = append(tokens, triple.Token)
	}
	if tokens[0] == tokens[1] {
		t.Fatalf("both workspaces carry the token %q", tokens[0])
	}
}

// PV-T2-002: a shared acquirer that meets a transient exclusive hold waits for
// it rather than failing, and the wait is outside the open-and-verify deadline
// — it outlasts that deadline without expiring.
func TestExclusionPublicationSharedAcquirerWaitsOnAnExclusiveHold(t *testing.T) {
	requireWorkerTools(t)

	ctx := t.Context()
	root, workspace, worktree := holderTree(t)

	// Bootstrap the object first, so the contended acquisition takes the
	// ordinary object-present path.
	s, _, err := startHolder(t, ctx, root, workspace, worktree)
	if err != nil {
		t.Fatalf("StartExclusionHolder() = %v", err)
	}
	if res := s.Close(); res.Err != nil {
		t.Fatalf("Close() = %+v", res)
	}
	object := ExclusionObjectPath(workspace)

	// A fixture holds the object exclusively for longer than the deadline; the
	// acquirer's own open and verification complete before it starts waiting,
	// so the wait must not be cut short by that deadline.
	hold := ExclusionOpenVerifyDeadline + 2*time.Second
	fixture := exec.CommandContext(ctx, "flock", "-x", object, "sleep", formatSeconds(hold)) // #nosec G204 -- every operand is a test-sandbox path or a constant.
	if err := fixture.Start(); err != nil {
		t.Fatalf("fixture flock: %v", err)
	}
	defer func() {
		_ = fixture.Process.Kill()
		_ = fixture.Wait()
	}()

	start := time.Now()
	held, triple, err := startHolder(t, ctx, root, workspace, worktree)
	if err != nil {
		t.Fatalf("the shared acquirer failed against a transient exclusive hold: %v", err)
	}
	defer held.Close()
	if waited := time.Since(start); waited < ExclusionOpenVerifyDeadline {
		t.Fatalf("the acquirer reported after %v, so it did not wait out the exclusive hold", waited)
	}
	if !ValidGenerationToken(triple.Token) {
		t.Fatalf("the acquirer reported the malformed token %q", triple.Token)
	}
}

// PV-T2-005: a shared acquirer fails closed on an unusable object and repairs
// nothing — the malformed bytes and a planted symlink's target are both left
// exactly as they were, and the target is never locked.
// plantUnusableBytes writes body at the object path and returns the check that
// the acquirer neither repaired nor replaced it — the D-009 half of every
// fail-closed case: an object a shared party refuses must still be exactly the
// bytes the refusal was made against.
func plantUnusableBytes(t *testing.T, object, body string) func(*testing.T) {
	t.Helper()
	if err := os.WriteFile(object, []byte(body), 0o600); err != nil {
		t.Fatalf("WriteFile() = %v", err)
	}
	return func(t *testing.T) {
		got, err := os.ReadFile(object) // #nosec G304 -- the path is inside the test sandbox.
		if err != nil || string(got) != body {
			t.Fatalf("the acquirer repaired or replaced the object: %q, %v", got, err)
		}
	}
}

func TestExclusionTokenFailsClosedOnAnUnusableObject(t *testing.T) {
	requireWorkerTools(t)

	cases := map[string]func(t *testing.T, object string) (check func(t *testing.T)){
		"malformed": func(t *testing.T, object string) func(*testing.T) {
			if err := os.WriteFile(object, []byte("not-a-token\n"), 0o600); err != nil {
				t.Fatalf("WriteFile() = %v", err)
			}
			return func(t *testing.T) {
				body, err := os.ReadFile(object) // #nosec G304 -- the path is inside the test sandbox.
				if err != nil || string(body) != "not-a-token\n" {
					t.Fatalf("the acquirer repaired or replaced the malformed object: %q, %v", body, err)
				}
			}
		},
		// #17: the object's bytes are exactly one token and EOF, so a valid
		// token with anything appended is malformed. A reader that validated
		// only the first line accepted this object and reported a hold on it,
		// which let a requested command that can write the workspace annotate
		// the descriptor a later acquirer authenticates itself against. Both
		// framings are staged, because they fail differently in shell: a
		// further newline-terminated line is found by a read that SUCCEEDS,
		// while unterminated trailing bytes are found only by inspecting what a
		// FAILED read still assigned.
		"trailing line": func(t *testing.T, object string) func(*testing.T) {
			return plantUnusableBytes(t, object, strings.Repeat("ab", 16)+"\nappended\n")
		},
		"trailing bytes without a newline": func(t *testing.T, object string) func(*testing.T) {
			return plantUnusableBytes(t, object, strings.Repeat("ab", 16)+"\nappended")
		},
		"truncated": func(t *testing.T, object string) func(*testing.T) {
			half := strings.Repeat("ab", 8)
			if err := os.WriteFile(object, []byte(half), 0o600); err != nil {
				t.Fatalf("WriteFile() = %v", err)
			}
			return func(t *testing.T) {
				body, err := os.ReadFile(object) // #nosec G304 -- the path is inside the test sandbox.
				if err != nil || string(body) != half {
					t.Fatalf("the acquirer completed the truncated token: %q, %v", body, err)
				}
			}
		},
		"symlink": func(t *testing.T, object string) func(*testing.T) {
			target := filepath.Join(t.TempDir(), "outside")
			if err := os.WriteFile(target, []byte(strings.Repeat("cd", 16)+"\n"), 0o600); err != nil {
				t.Fatalf("WriteFile() = %v", err)
			}
			before, err := os.Stat(target)
			if err != nil {
				t.Fatalf("Stat() = %v", err)
			}
			if err := os.Symlink(target, object); err != nil {
				t.Fatalf("Symlink() = %v", err)
			}
			return func(t *testing.T) {
				after, err := os.Stat(target)
				if err != nil {
					t.Fatalf("the symlink target was removed: %v", err)
				}
				if before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) {
					t.Fatal("the symlink target was written or modified")
				}
				// Never locked: an exclusive probe of the target succeeds at
				// once while the acquirer has already failed.
				probe := exec.Command("flock", "-n", "-x", target, "true") // #nosec G204 -- every operand is a test-sandbox path or a constant.
				if err := probe.Run(); err != nil {
					t.Fatalf("the symlink target is locked: %v", err)
				}
			}
		},
		// A FIFO is the case lstat-first exists for: opening it first would
		// block forever with no writer, so the rejection must happen without any
		// open at all — which is what completing this case at once proves.
		"fifo": func(t *testing.T, object string) func(*testing.T) {
			mk := exec.Command("mkfifo", "--", object) // #nosec G204 -- the operand is a test-sandbox path.
			if err := mk.Run(); err != nil {
				t.Skipf("mkfifo is unavailable: %v", err)
			}
			return func(t *testing.T) {
				fi, err := os.Lstat(object)
				if err != nil || fi.Mode()&os.ModeNamedPipe == 0 {
					t.Fatalf("the acquirer replaced the FIFO at the object path: %v", err)
				}
			}
		},
		"directory": func(t *testing.T, object string) func(*testing.T) {
			if err := os.Mkdir(object, 0o750); err != nil {
				t.Fatalf("Mkdir() = %v", err)
			}
			return func(t *testing.T) {
				if fi, err := os.Lstat(object); err != nil || !fi.IsDir() {
					t.Fatalf("the acquirer replaced the directory at the object path: %v", err)
				}
			}
		},
	}

	for name, plant := range cases {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			root, workspace, worktree := holderTree(t)
			check := plant(t, ExclusionObjectPath(workspace))

			s, _, err := startHolder(t, ctx, root, workspace, worktree)
			if err == nil {
				s.Close()
				t.Fatal("the shared acquirer accepted an unusable exclusion object")
			}
			check(t)
		})
	}
}

// PV-T2-004: the token reaches no log record. The holder's start is the one
// place a token could leak into the debug argv record ops.go persists under
// .rexec/, so the whole log is captured across a real bootstrap.
func TestExclusionTokenNeverReachesALogRecord(t *testing.T) {
	requireWorkerTools(t)

	ctx := t.Context()
	root, workspace, worktree := holderTree(t)

	logged := captureDebugLog(t)
	s, triple, err := startHolder(t, ctx, root, workspace, worktree)
	if err != nil {
		t.Fatalf("StartExclusionHolder() = %v", err)
	}
	defer s.Close()

	if got := logged(); strings.Contains(got, triple.Token) {
		t.Fatalf("the generation token appears in a log record:\n%s", got)
	}
}

// requireUnprivileged refuses the cases that plant a mode-000 object: a
// privileged reader opens it regardless, so the EACCES rejection they assert
// would be vacuous rather than merely unexercised.
func requireUnprivileged(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("running as root: mode 000 does not deny a privileged reader")
	}
}

// unreadableObject plants a well-formed but mode-000 exclusion object, the
// deterministic reproducer for an open failure whose errno the preceding lstat
// cannot classify: lstat calls it an ordinary regular file, and only the open
// itself fails.
func unreadableObject(t *testing.T, workspace string) string {
	t.Helper()
	object := ExclusionObjectPath(workspace)
	if err := os.WriteFile(object, []byte(strings.Repeat("ab", 16)+"\n"), 0o600); err != nil {
		t.Fatalf("WriteFile() = %v", err)
	}
	if err := os.Chmod(object, 0); err != nil {
		t.Fatalf("Chmod() = %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(object, 0o600) })
	return object
}

// runAcquisitionSnippet runs the real ExclusionShellFunctions plus one caller
// shape through the local shell and returns what that shell reported. The
// shell's own stderr is captured rather than discarded: a redirection
// diagnostic escaping to it is one of the failures under test.
func runAcquisitionSnippet(t *testing.T, body string, args ...string) (stdout, stderr string, status int) {
	t.Helper()
	return runAcquisitionSnippetWithPath(t, "", body, args...)
}

// runAcquisitionSnippetWithPath is runAcquisitionSnippet with stubDir prepended
// to PATH, so a case can shadow one of the tools the rules call and control how
// long a step inside the deadline takes.
//
// A death by signal is reported as 128+N, the status a shell -- and therefore
// the client reading the worker's exit -- would report for it. Go's own
// ExitCode() collapses every signal to -1, which would hide exactly the
// distinction the deadline cases assert.
func runAcquisitionSnippetWithPath(t *testing.T, stubDir, body string, args ...string) (stdout, stderr string, status int) {
	t.Helper()
	return runAcquisitionSnippetWithFunctions(t, stubDir, ExclusionShellFunctions, body, args...)
}

// runAcquisitionSnippetWithFunctions is the same runner over a caller-supplied
// rule set, so a case can run a deliberate MUTANT of the shipped functions --
// see acquiringOpenReachedDirectly for why one case must.
func runAcquisitionSnippetWithFunctions(t *testing.T, stubDir, functions, body string, args ...string) (stdout, stderr string, status int) {
	t.Helper()
	script := functions + "\n" + body
	cmd := exec.Command("sh", "-c", script, "rexec-acquisition-case") // #nosec G304,G204 -- the script is this package's own text and every operand is a test-sandbox path.
	cmd.Args = append(cmd.Args, args...)
	if stubDir != "" {
		cmd.Env = append(os.Environ(), "PATH="+stubDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	}
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	err := cmd.Run()
	var exitErr *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &exitErr):
		status = exitErr.ExitCode()
		if ws, ok := exitErr.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			status = 128 + int(ws.Signal())
		}
	default:
		t.Fatalf("running the acquisition snippet: %v", err)
	}
	return out.String(), errb.String(), status
}

// PV-T2-005, PV-T9-006: an open failure the lstat did not classify — EACCES is
// the reproducer — is a containment rejection like every other, for every
// party. The probe in front of the acquiring open must therefore fail as an
// ordinary command: an in-shell probe runs on a POSIX special builtin, and a
// redirection error on one terminates the shell it runs in. The acquirer then
// exits a bare status 1 — neither party's rejection convention — leaking
// "Permission denied: <object path>" to stderr, and an exclusive remover
// reports the workspace failed forever, the "unusable, never unremovable"
// outcome FR-031 and D-009 forbid.
func TestExclusionOpenRejectsAnUnreadableObjectWithoutKillingTheShell(t *testing.T) {
	requireWorkerTools(t)
	requireUnprivileged(t)

	deadline := strconv.Itoa(int(ExclusionOpenVerifyDeadline.Seconds()))
	unusable := strconv.Itoa(ExclusionExitUnusable)

	// Each shape is the caller shape one party really uses: the holder calls
	// the rules directly and exits its own rejection status, while a remover
	// iterating over candidates calls them in a subshell and must survive to
	// classify the next name.
	cases := map[string]struct {
		body   string
		want   int
		stdout string
	}{
		"holder": {
			body: `object=$1
workspace=$2
canonical=$(rexec_exclusion_canonical "$workspace" "$object") || exit 90
rexec_exclusion_open "$object" "$canonical" "$3" ` + unusable + ` || exit ` + unusable + `
printf 'accepted\n'
exit 0`,
			want: ExclusionExitUnusable,
		},
		// 66 is the removal's "no usable object here" convention, its signal to
		// take the objectless custody instead; anything else strands the
		// workspace.
		"remover": {
			body: `object=$1
workspace=$2
canonical=$(rexec_exclusion_canonical "$workspace" "$object") || exit 90
( rexec_exclusion_open "$object" "$canonical" "$3" 66 || exit 66 )
printf 'rc=%s survived\n' "$?"
exit 0`,
			want:   0,
			stdout: "rc=66 survived\n",
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, workspace, _ := holderTree(t)
			object := unreadableObject(t, workspace)

			stdout, stderr, status := runAcquisitionSnippet(t, tc.body, object, workspace, deadline)
			if status != tc.want {
				t.Fatalf("the %s shape exited %d, want %d (stdout %q, stderr %q)", name, status, tc.want, stdout, stderr)
			}
			if tc.stdout != "" && stdout != tc.stdout {
				t.Fatalf("the %s shape printed %q, want %q", name, stdout, tc.stdout)
			}
			if stderr != "" {
				t.Fatalf("the %s shape leaked to stderr: %q", name, stderr)
			}
			if strings.Contains(stdout, "accepted") {
				t.Fatalf("the %s shape accepted an unopenable object", name)
			}
		})
	}
}

// PV-T9-006: the whole holder, end to end, reports the classified unusable
// status for an unreadable object rather than the bare status a killed shell
// leaves behind.
func TestExclusionHolderReportsUnusableForAnUnreadableObject(t *testing.T) {
	requireWorkerTools(t)
	requireUnprivileged(t)

	root, workspace, worktree := holderTree(t)
	unreadableObject(t, workspace)

	s, _, err := startHolder(t, t.Context(), root, workspace, worktree)
	if err == nil {
		s.Close()
		t.Fatal("the holder acquired an unopenable exclusion object")
	}
	want := "status " + strconv.Itoa(ExclusionExitUnusable)
	if !strings.Contains(err.Error(), want) {
		t.Fatalf("StartExclusionHolder() = %v, want a report carrying %q", err, want)
	}
}

// acquiringOpenLine returns the index of the emitted statement that performs the
// acquiring open, so the cases below assert against the shipped text rather than
// against a copy of it that an editor can leave stale.
func acquiringOpenLine(t *testing.T, lines []string) int {
	t.Helper()
	for i, line := range lines {
		if strings.Contains(line, `exec 7<"$rexec_object"`) {
			return i
		}
	}
	t.Fatal("the emitted script contains no acquiring open")
	return -1
}

// acquiringOpenGuard returns the BOUNDED probe that precedes the acquiring open:
// located structurally as the nearest conditional above the open's own line, so
// a future editor who reshapes it gets this case's verdict on the new shape.
//
// The open's own guard (`command exec`, which classifies an immediate failure)
// is deliberately skipped by starting the search one line above it: what the
// caller of this helper times is the bound, and only the probe carries one.
func acquiringOpenGuard(t *testing.T) string {
	t.Helper()
	lines := strings.Split(ExclusionShellFunctions, "\n")
	for i := acquiringOpenLine(t, lines) - 1; i >= 0; i-- {
		if strings.HasPrefix(strings.TrimSpace(lines[i]), "if ! ") {
			return lines[i]
		}
	}
	t.Fatal("the acquiring open is not preceded by a bounded probe")
	return ""
}

// PV-T9-007: the guard in front of the acquiring open is bounded by the
// open-and-verify deadline on its own, and does not depend on the ALRM watchdog
// to unblock it. A POSIX shell defers a caught signal's trap until the
// foreground command completes, so a guard that opens the object in a plain
// subshell cannot be interrupted by the watchdog at all: an lstat-admitted
// regular file swapped to a writer-less FIFO before the guard runs hangs the
// acquirer indefinitely (observed at 8m33s against the 10s deadline), and
// FR-031's Bounded open and verification stops binding even though fail-closed
// still holds.
//
// The guard is exercised against a FIFO directly, because the swap it must
// survive cannot be staged deterministically: an inode is one type at a time,
// so no single path both lstats as a regular file and blocks on open. The
// deadline is seconds rather than the real ten so the case is cheap; the
// property under test is that the bound is the guard's own.
func TestExclusionAcquiringOpenGuardIsBoundedWithoutTheWatchdog(t *testing.T) {
	requireWorkerTools(t)

	dir := t.TempDir()
	fifo := filepath.Join(dir, "blocking-object")
	if err := exec.Command("mkfifo", "--", fifo).Run(); err != nil { // #nosec G204 -- the operand is a test-sandbox path.
		t.Skipf("mkfifo is unavailable: %v", err)
	}

	deadline := 2 * time.Second
	script := "rexec_object=$1\nrexec_deadline=$2\n" +
		acquiringOpenGuard(t) + "\n  printf 'rejected\\n'\nfi\nprintf 'survived\\n'\n"

	// The wall is the failure detector, not the assertion: without a bound of
	// its own the guard never returns, and this is what stops the case from
	// hanging the package's test run alongside it.
	wall := 15 * time.Second
	ctx, cancel := context.WithTimeout(t.Context(), wall)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sh", "-c", script, "rexec-guard-case", fifo, strconv.Itoa(int(deadline.Seconds()))) // #nosec G204 -- the script is this package's own text and every operand is a test-sandbox path.
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	// WaitDelay matters here: the context kill reaches the shell, but a probe
	// still blocked in its open holds the output pipes, and Run would wait on
	// them forever -- the very hang under test, relocated into the harness.
	cmd.WaitDelay = time.Second
	start := time.Now()
	err := cmd.Run()
	elapsed := time.Since(start)

	if ctx.Err() != nil {
		t.Fatalf("the acquiring open guard never returned: still blocked on a writer-less FIFO after %v", elapsed)
	}
	if err != nil {
		t.Fatalf("the guard case exited %v (stdout %q, stderr %q)", err, out.String(), errb.String())
	}
	if got := out.String(); got != "rejected\nsurvived\n" {
		t.Fatalf("the guard printed %q, want a rejection the shell survived", got)
	}
	if errb.Len() != 0 {
		t.Fatalf("the guard leaked to stderr: %q", errb.String())
	}
	// Slack, not precision: the assertion is that the guard returns on its own
	// deadline rather than on the wall above.
	if elapsed > deadline+5*time.Second {
		t.Fatalf("the guard returned after %v, want its own %v deadline", elapsed, deadline)
	}
}

// dropShellBlock returns text with the `if` block whose header contains marker
// removed, matched by its own indentation so a nested block cannot end it early.
// It is the mutation primitive the case below needs and nothing more.
func dropShellBlock(t *testing.T, text, marker string) string {
	t.Helper()
	lines := strings.Split(text, "\n")
	start := -1
	for i, line := range lines {
		if strings.Contains(line, marker) {
			start = i
			break
		}
	}
	if start < 0 {
		t.Fatalf("the emitted script contains no line matching %q", marker)
	}
	indent := lines[start][:len(lines[start])-len(strings.TrimLeft(lines[start], " "))]
	for i := start + 1; i < len(lines); i++ {
		if lines[i] == indent+"fi" {
			return strings.Join(append(append([]string{}, lines[:start]...), lines[i+1:]...), "\n")
		}
	}
	t.Fatalf("the block matching %q is never closed", marker)
	return ""
}

// acquiringOpenReachedDirectly returns [ExclusionShellFunctions] with both
// classifications that stand in front of the acquiring open removed -- the lstat
// and the bounded probe -- so that the open itself runs on a path whose open
// fails immediately.
//
// Why a mutant rather than a fixture, for the same reason lstatlessOpen in
// cmd/rexec is one: the shipped rules run no PATH-resolvable command between the
// probe and the open, so nothing can revoke the object in that window on demand,
// and any "unlink it now" attempt would be a race whose losing side is silent.
// The state under test -- the acquiring open failing after the probe accepted
// the path, which is exactly what an unlink or chmod between them produces -- is
// what this mutant reaches deterministically.
func acquiringOpenReachedDirectly(t *testing.T) string {
	t.Helper()
	functions := dropShellBlock(t, ExclusionShellFunctions, `[ -L "$rexec_object" ] || [ ! -f "$rexec_object" ]`)
	return dropShellBlock(t, functions, "rexec-exclusion-probe")
}

// 2026-08-31 Codex verification, F6: an acquiring open that fails outright is a
// classified containment rejection for every party, not a dead shell.
//
// The released form left this open as a bare special builtin, whose failed
// redirection kills a non-interactive shell with a bare status before any trap
// runs -- so an object unlinked or chmod'd between the probe and the open
// escaped the protocol's own rejection statuses entirely, and an exclusive
// remover that saw it reported the workspace failed forever ("unusable, never
// unremovable", FR-031 Containment and D-009).
func TestExclusionAcquiringOpenFailureIsAClassifiedRejection(t *testing.T) {
	requireWorkerTools(t)

	deadline := strconv.Itoa(int(ExclusionOpenVerifyDeadline.Seconds()))
	unusable := strconv.Itoa(ExclusionExitUnusable)

	// Each shape is the caller shape one party really uses: the holder exits its
	// own rejection status, while a remover iterating over candidates calls the
	// rules in a subshell and must survive to classify the next name.
	cases := map[string]struct {
		body   string
		want   int
		stdout string
	}{
		"holder": {
			body: `rexec_exclusion_open "$1" "$2" "$3" ` + unusable + ` || exit ` + unusable + `
printf 'accepted\n'`,
			want: ExclusionExitUnusable,
		},
		"remover": {
			body: `( rexec_exclusion_open "$1" "$2" "$3" 66 || exit 66 )
printf 'rc=%s survived\n' "$?"
exit 0`,
			want:   0,
			stdout: "rc=66 survived\n",
		},
	}

	// The object's parent does not exist, so the open fails with ENOENT the
	// instant it is attempted: no timing, no stub, no race.
	object := filepath.Join(t.TempDir(), "absent-workspace", ExclusionObjectName)

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			stdout, stderr, status := runAcquisitionSnippetWithFunctions(
				t, "", acquiringOpenReachedDirectly(t), tc.body, object, object, deadline)
			if status != tc.want {
				t.Fatalf("the %s shape exited %d, want %d (a bare 1 or 2 is a shell killed by the redirection; stdout %q, stderr %q)",
					name, status, tc.want, stdout, stderr)
			}
			if tc.stdout != "" && stdout != tc.stdout {
				t.Fatalf("the %s shape printed %q, want %q", name, stdout, tc.stdout)
			}
			if strings.Contains(stdout, "accepted") {
				t.Fatalf("the %s shape accepted an object it never opened", name)
			}
			if stderr != "" {
				t.Fatalf("the %s shape leaked the open's diagnostic to stderr: %q", name, stderr)
			}
		})
	}

	// The shipped rules on the same fixture: the classification the mutant
	// removed rejects the path before any open, and this half is what says the
	// mutant tests the guard rather than replacing the design.
	t.Run("shipped", func(t *testing.T) {
		stdout, stderr, status := runAcquisitionSnippet(t,
			`rexec_exclusion_open "$1" "$2" "$3" `+unusable+` || exit `+unusable+`
printf 'accepted\n'`, object, object, deadline)
		if status != ExclusionExitUnusable {
			t.Fatalf("the shipped rules exited %d, want %d (stdout %q, stderr %q)", status, ExclusionExitUnusable, stdout, stderr)
		}
		if stderr != "" {
			t.Fatalf("the shipped rules leaked to stderr: %q", stderr)
		}
	})
}

// slowDescriptorReadlinkStub shadows readlink so that exactly the descriptor
// comparison inside the open-and-verify deadline takes longer than the deadline
// the case passes. The /proc/self/fd guard keeps rexec_exclusion_canonical's
// readlink -f -- which runs before the watchdog is armed -- at full speed, so
// the delay lands where the expiry must be observed and nowhere else.
//
// A shim is the only way to stage an expiry deterministically: the real
// blocking case is a pathname swapped to a writer-less FIFO between the lstat
// and the open, and an inode is one type at a time, so no fixture makes one
// path both lstat as a regular file and block on open.
func slowDescriptorReadlinkStub(t *testing.T, delay time.Duration) string {
	t.Helper()
	real, err := exec.LookPath("readlink")
	if err != nil {
		t.Skipf("readlink is not available here: %v", err)
	}
	dir := t.TempDir()
	body := "#!/bin/sh\ncase \"$1\" in /proc/self/fd/*) sleep " + formatSeconds(delay) + " ;; esac\nexec " + real + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "readlink"), []byte(body), 0o700); err != nil { // #nosec G306 -- the stub must be executable by the test's own user.
		t.Fatalf("write readlink stub: %v", err)
	}
	return dir
}

// PV-T2-001, #17: an expiry of the open-and-verify deadline unwinds the process
// that armed the trap, with the reject status its caller passed, and touches no
// other process.
//
// The watchdog signals by pid, and $$ is the wrong pid: POSIX fixes it to the
// invoking shell and keeps it unchanged in a subshell. Every removal calls the
// rules in a subshell, so an expiry used to signal the outer loop instead --
// which has no ALRM trap, died of the default action (128+SIGALRM = 142), and
// took every remaining candidate with it, while no party ever saw the rejection
// convention the contract promises.
func TestExclusionDeadlineExpiryUnwindsTheProcessThatArmedTheTrap(t *testing.T) {
	requireWorkerTools(t)

	// The delay must outlast the deadline: the expiry's ALRM arrives while the
	// shell waits on the shimmed readlink, and a POSIX shell defers a caught
	// signal's trap until that foreground command completes.
	deadline := "1"
	stub := slowDescriptorReadlinkStub(t, 3*time.Second)

	// The wrapper's own no-proven-hold status is cmd/rexec's (see run.go); what
	// this package owns is that whatever a caller passes as REJECT_STATUS is
	// what the expiry produces, so the wrapper shape carries a status distinct
	// from the holder's on purpose.
	const wrapperReject = 75

	cases := map[string]struct {
		body   string
		want   int
		stdout string
	}{
		"holder": {
			body: `rexec_exclusion_open "$1" "$2" "$3" ` + strconv.Itoa(ExclusionExitUnusable) +
				` || exit ` + strconv.Itoa(ExclusionExitUnusable) + `
printf 'accepted\n'`,
			want: ExclusionExitUnusable,
		},
		"wrapper": {
			body: `rexec_exclusion_open "$1" "$2" "$3" ` + strconv.Itoa(wrapperReject) +
				` || exit ` + strconv.Itoa(wrapperReject) + `
printf 'accepted\n'`,
			want: wrapperReject,
		},
		"remover": {
			body: `( rexec_exclusion_open "$1" "$2" "$3" 66 || exit 66 )
printf 'rc=%s survived\n' "$?"
exit 0`,
			want:   0,
			stdout: "rc=66 survived\n",
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, workspace, _ := holderTree(t)
			object := ExclusionObjectPath(workspace)
			if err := os.WriteFile(object, []byte(strings.Repeat("ab", 16)+"\n"), 0o600); err != nil {
				t.Fatalf("WriteFile() = %v", err)
			}
			canonical, err := filepath.EvalSymlinks(workspace)
			if err != nil {
				t.Fatalf("EvalSymlinks() = %v", err)
			}

			stdout, stderr, status := runAcquisitionSnippetWithPath(t, stub, tc.body,
				object, filepath.Join(canonical, ExclusionObjectName), deadline)
			if status != tc.want {
				t.Fatalf("the %s shape exited %d, want %d (128+N is a death by signal N; stdout %q, stderr %q)",
					name, status, tc.want, stdout, stderr)
			}
			if tc.stdout != "" && stdout != tc.stdout {
				t.Fatalf("the %s shape printed %q, want %q", name, stdout, tc.stdout)
			}
			if strings.Contains(stdout, "accepted") {
				t.Fatalf("the %s shape reported a hold it never verified in time", name)
			}
			if stderr != "" {
				t.Fatalf("the %s shape leaked to stderr: %q", name, stderr)
			}
		})
	}
}
