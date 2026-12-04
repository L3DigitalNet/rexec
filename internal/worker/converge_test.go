package worker

import (
	"context"
	"errors"
	"io"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/L3DigitalNet/rexec/internal/config"
)

func newRequest(t *testing.T, w *fakeWorker, tools ...config.Tool) Request {
	t.Helper()
	req, err := NewRequest(w.compatibility(), tools, "repo-abc123.host", "req-test")
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	return req
}

func TestGitRequestBindsRuntimeIdentitiesAndInstallsThemFirst(t *testing.T) {
	w := newFakeWorker(t)
	py := coreTool("python", "3.14.0")
	uv := config.Tool{Backend: config.BackendGitHub, Name: "astral-sh/uv", Version: "0.12.3", Checksum: "sha256:" + strings.Repeat("a", 64), Mechanism: config.MechanismDeclaredChecksum}
	git := config.Tool{Backend: config.BackendPipx, Name: "git+https://example.invalid/tools/example-cli.git", Version: strings.Repeat("b", 40), Mechanism: config.MechanismGitCommit, Package: "example-cli", PackageVersion: "5.29.0", Executable: "example-cli", PythonRef: py.Canonical(), UVRef: uv.Canonical()}
	req := newRequest(t, w, git, uv, py)
	if len(req.Identities) != 3 || req.Identities[2].Installer != "uv" || req.Identities[2].Schema != GitIdentitySchema {
		t.Fatalf("identity order = %+v, want Git last", req.Identities)
	}
	id := req.Identities[2]
	if id.PythonDigest != IdentityFor(py, req.Platform).Digest() || id.UVDigest != IdentityFor(uv, req.Platform).Digest() {
		t.Fatalf("Git runtime digests = (%s,%s), want declared identities", id.PythonDigest, id.UVDigest)
	}
	changed := git
	changed.PackageVersion = "5.29.1"
	other := newRequest(t, w, changed, uv, py).Identities[2]
	if id.Digest() == other.Digest() {
		t.Fatal("package metadata expectation did not affect Git store address")
	}
	uv.Checksum = "sha256:" + strings.Repeat("c", 64)
	git.UVRef = uv.Canonical()
	other = newRequest(t, w, git, uv, py).Identities[2]
	if id.Digest() == other.Digest() {
		t.Fatal("uv artifact identity did not affect Git store address")
	}
}

func (w *fakeWorker) installCount(t *testing.T) int {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(w.root, "install-count"))
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatalf("read install count: %v", err)
	}
	return len(strings.Fields(string(raw)))
}

// The compatibility probe must reject a worker whose live mise release differs
// from the manifest's claims: the manifest is documentation, the running binary
// is truth.
func TestCompatibilityProbeReadsLiveWorkerFacts(t *testing.T) {
	w := newFakeWorker(t)
	manifest := w.writeManifest(nil)
	transport := w.transport()

	var stdout strings.Builder
	code, err := transport.Run(t.Context(), Op{Name: "compatibility", Argv: CompatibilityArgv(manifest), Stdout: &stdout})
	if err != nil || code != 0 {
		t.Fatalf("probe: code=%d err=%v out=%q", code, err, stdout.String())
	}
	compat, err := ParseCompatibility([]byte(stdout.String()))
	if err != nil {
		t.Fatalf("parse: %v\n%s", err, stdout.String())
	}
	if err := compat.Validate([]string{"core"}); err != nil {
		t.Fatalf("validate: %v", err)
	}
	if compat.Layout != w.layout {
		t.Fatalf("probe reported roots %+v, want %+v", compat.Layout, w.layout)
	}
	if compat.CPUOnline < 1 || compat.FreeBytes <= 0 {
		t.Fatalf("probe reported no live capacity facts: %+v", compat)
	}

	w.configureMise(map[string]string{"FAKE_VERSION": "2026.9.0"})
	stdout.Reset()
	if _, err := transport.Run(t.Context(), Op{Name: "compatibility", Argv: CompatibilityArgv(manifest), Stdout: &stdout}); err != nil {
		t.Fatalf("probe: %v", err)
	}
	drifted, err := ParseCompatibility([]byte(stdout.String()))
	if err != nil {
		t.Fatalf("parse drifted: %v", err)
	}
	if got := ReasonOf(drifted.Validate(nil)); got != ReasonCompatibilityMismatch {
		t.Fatalf("drifted pin reason = %q", got)
	}
}

func TestColdConvergeThenWarmReuse(t *testing.T) {
	w := newFakeWorker(t)
	c := w.converger()
	req := newRequest(t, w, coreTool("node", "22.11.0"))
	id := req.Identities[0]

	result, err := c.Converge(t.Context(), req)
	if err != nil {
		t.Fatalf("cold converge: %v", err)
	}
	if len(result.Entries) != 1 || result.Entries[0].Status != StatusInstalled {
		t.Fatalf("entries = %+v", result.Entries)
	}
	if result.Entries[0].Mechanism != MechanismBackendRegistry {
		t.Fatalf("mechanism = %q", result.Entries[0].Mechanism)
	}
	if _, err := os.Stat(w.receiptPath(id)); err != nil {
		t.Fatalf("receipt was not published: %v", err)
	}
	binPath := result.Entries[0].BinPath
	if binPath == "" {
		t.Fatal("no bin path recorded")
	}
	if _, err := os.Stat(binPath); err != nil {
		t.Fatalf("published bin directory missing: %v", err)
	}
	if got := w.installCount(t); got != 1 {
		t.Fatalf("install count = %d, want 1", got)
	}

	before, err := os.Stat(w.receiptPath(id))
	if err != nil {
		t.Fatalf("stat receipt: %v", err)
	}
	warmResult, err := c.Converge(t.Context(), req)
	if err != nil {
		t.Fatalf("warm converge: %v", err)
	}
	if warmResult.Entries[0].Status != StatusWarm {
		t.Fatalf("warm status = %q", warmResult.Entries[0].Status)
	}
	if got := w.installCount(t); got != 1 {
		t.Fatalf("warm path mutated the store: install count = %d", got)
	}
	after, err := os.Stat(w.receiptPath(id))
	if err != nil {
		t.Fatalf("stat receipt: %v", err)
	}
	if !before.ModTime().Equal(after.ModTime()) {
		t.Fatal("warm path rewrote a published receipt")
	}

	activation, err := c.Activate(req, warmResult)
	if err != nil {
		t.Fatalf("activate: %v", err)
	}
	if len(activation.PathEntries) != 1 || activation.PathEntries[0] != binPath {
		t.Fatalf("activation = %+v", activation)
	}
	env := activation.ExpandEnv(map[string]string{"CACHE": "{remote_cache}/npm", "STATE": "{remote_state}"})
	if !strings.HasPrefix(env["CACHE"], w.layout.Cache) || env["STATE"] != activation.WorkspaceDir {
		t.Fatalf("placeholder expansion = %+v", env)
	}
}

func TestHTTPArchiveContributionSurvivesTransactionCleanup(t *testing.T) {
	testArchiveContributionSurvivesTransactionCleanup(t, "1")
}

func TestRelativeSymlinkContributionSurvivesTransactionCleanup(t *testing.T) {
	testArchiveContributionSurvivesTransactionCleanup(t, "2")
}

func testArchiveContributionSurvivesTransactionCleanup(t *testing.T, linkMode string) {
	t.Helper()
	w := newFakeWorker(t)
	w.configureMise(map[string]string{"FAKE_ARCHIVE_LINK": linkMode})
	c := w.converger()
	tool := config.Tool{
		Backend:   config.BackendHTTP,
		Name:      "archive-tool",
		Version:   "1.0.0",
		URL:       "https://example.invalid/archive-tool.tgz",
		Checksum:  "sha256:" + strings.Repeat("a", 64),
		Mechanism: config.MechanismDeclaredChecksum,
	}
	req := newRequest(t, w, tool)

	result, err := c.Converge(t.Context(), req)
	if err != nil {
		t.Fatalf("Converge() error = %v, want nil", err)
	}
	entry := result.Entries[0]
	resolved, err := filepath.EvalSymlinks(entry.InstallPath)
	if err != nil {
		t.Fatalf("EvalSymlinks(%q) error = %v, want nil", entry.InstallPath, err)
	}
	if !strings.HasPrefix(resolved, w.toolPath(req.Identities[0])+string(os.PathSeparator)) {
		t.Fatalf("EvalSymlinks(%q) = %q, want a path under %q", entry.InstallPath, resolved, w.toolPath(req.Identities[0]))
	}
	if _, err := os.Stat(filepath.Join(entry.BinPath, "tool")); err != nil {
		t.Fatalf("Stat(published executable) error = %v, want nil", err)
	}
}

// Issue #26: the core rust tool must install inside the identity and activate
// the real toolchain binaries, not rustup proxies that would consult the worker
// user's own ~/.rustup at run time.
func TestCoreRustPublishesContainedToolchain(t *testing.T) {
	w := newFakeWorker(t)
	c := w.converger()
	req := newRequest(t, w, coreTool("rust", "1.96.0"))

	result, err := c.Converge(t.Context(), req)
	if err != nil {
		t.Fatalf("Converge() error = %v, want nil", err)
	}
	entry := result.Entries[0]
	if entry.Status != StatusInstalled || entry.BinPath == "" {
		t.Fatalf("entry = %+v, want installed with a bin path", entry)
	}
	resolved, err := filepath.EvalSymlinks(entry.InstallPath)
	if err != nil {
		t.Fatalf("EvalSymlinks(%q) error = %v, want nil", entry.InstallPath, err)
	}
	want := filepath.Join(w.toolPath(req.Identities[0]), "rustup", "toolchains", "1.96.0-x86_64-unknown-linux-gnu")
	if resolved != want {
		t.Fatalf("contribution resolves to %q, want toolchain %q", resolved, want)
	}
	out, err := osexec.Command(filepath.Join(entry.BinPath, "rustc")).Output() // #nosec G204 -- the fixture-written toolchain binary under the test worker root.
	if err != nil {
		t.Fatalf("run activated rustc: %v", err)
	}
	if got := strings.TrimSpace(string(out)); got != "rustc 1.96.0" {
		t.Fatalf("activated rustc printed %q, want the toolchain binary, not a rustup proxy", got)
	}
	if _, err := os.Stat(filepath.Join(w.root, "home")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Stat(default rustup homes) error = %v, want not-exist: the install escaped the identity", err)
	}
}

// Declaration bytes must survive the whole protocol as data: through TOML
// generation, argv, the shell, and the base64 install-path response.
func TestConvergeRoundTripsSpecialCharacters(t *testing.T) {
	w := newFakeWorker(t)
	c := w.converger()
	tool := config.Tool{
		Backend:   config.BackendHTTP,
		Name:      `od d"name with $(spaces)`,
		Version:   "1.0.0",
		URL:       "https://example.invalid/a%20b.tgz?x=1&y=2",
		Checksum:  "sha256:" + strings.Repeat("a", 64),
		Mechanism: config.MechanismDeclaredChecksum,
	}
	req := newRequest(t, w, tool)
	result, err := c.Converge(t.Context(), req)
	if err != nil {
		t.Fatalf("converge: %v", err)
	}
	entry := result.Entries[0]
	if entry.Status != StatusInstalled || entry.Mechanism != MechanismDeclaredChecksum {
		t.Fatalf("entry = %+v", entry)
	}
	if filepath.Base(entry.InstallPath) != contributionRelPath {
		t.Fatalf("install path = %q, want final contribution address %q", entry.InstallPath, contributionRelPath)
	}
	if _, err := os.Stat(entry.InstallPath); err != nil {
		t.Fatalf("install path does not exist: %v", err)
	}
}

// An aqua/GitHub declaration whose native verification cannot be observed must
// leave nothing active, even though the install itself succeeded.
func TestNativeVerificationFailsClosedOnTheWorker(t *testing.T) {
	w := newFakeWorker(t)
	c := w.converger()
	tool := config.Tool{
		Backend: config.BackendAqua, Name: "cli/cli", Version: "2.62.0",
		Verify: config.VerifyCosign, Mechanism: config.MechanismNative,
	}
	req := newRequest(t, w, tool)
	id := req.Identities[0]

	result, err := c.Converge(t.Context(), req)
	if got := ReasonOf(err); got != ReasonVerificationUnobserved {
		t.Fatalf("reason = %q (err=%v)", got, err)
	}
	if result.Entries[0].Status != StatusFailed {
		t.Fatalf("entry = %+v", result.Entries[0])
	}
	if _, statErr := os.Stat(w.receiptPath(id)); !os.IsNotExist(statErr) {
		t.Fatalf("a receipt was published without observed verification: %v", statErr)
	}
	if _, statErr := os.Stat(w.toolPath(id)); !os.IsNotExist(statErr) {
		t.Fatalf("an unverified tree was published: %v", statErr)
	}
	if _, err := c.Activate(req, result); err == nil {
		t.Fatal("an incomplete environment must not activate")
	}

	// With the mechanism actually observed, the same declaration publishes a
	// native receipt.
	w.configureMise(map[string]string{"FAKE_EVIDENCE": "✓ Cosign verified"})
	result, err = c.Converge(t.Context(), req)
	if err != nil {
		t.Fatalf("verified converge: %v", err)
	}
	if result.Entries[0].Mechanism != MechanismNative || result.Entries[0].Evidence != EvidenceCosign {
		t.Fatalf("entry = %+v", result.Entries[0])
	}
	raw, err := os.ReadFile(w.receiptPath(id))
	if err != nil {
		t.Fatalf("read receipt: %v", err)
	}
	receipt, err := DecodeReceipt(raw)
	if err != nil {
		t.Fatalf("decode published receipt: %v", err)
	}
	if err := receipt.Validate(id); err != nil {
		t.Fatalf("published receipt is invalid: %v", err)
	}
}

// A failed install must publish nothing and must classify as an install failure
// rather than as a verification or protocol defect.
func TestFailedInstallPublishesNothing(t *testing.T) {
	w := newFakeWorker(t)
	w.configureMise(map[string]string{"FAKE_RC": "7"})
	c := w.converger()
	req := newRequest(t, w, coreTool("node", "22.11.0"))

	_, err := c.Converge(t.Context(), req)
	if got := ReasonOf(err); got != ReasonInstallFailed {
		t.Fatalf("reason = %q (err=%v)", got, err)
	}
	if _, statErr := os.Stat(w.receiptPath(req.Identities[0])); !os.IsNotExist(statErr) {
		t.Fatal("a receipt was published for a failed install")
	}
}

// Each exact identity carries its own deadline: a timed-out identity must not
// invalidate receipts already published in the same request, and the retry must
// resume incrementally.
func TestPerIdentityTimeoutKeepsEarlierReceiptsAndRetriesIncrementally(t *testing.T) {
	w := newFakeWorker(t)
	c := w.converger()
	fast := coreTool("node", "22.11.0")
	slow := coreTool("python", "3.13.0")
	req := newRequest(t, w, fast, slow)

	// The fast identity is converged on its own first, so that the two-identity
	// request below has exactly one warm entry and one identity whose install
	// will exceed the deadline, independent of how the identities sort.
	firstReq := newRequest(t, w, fast)
	if _, err := c.Converge(t.Context(), firstReq); err != nil {
		t.Fatalf("first identity: %v", err)
	}
	firstReceipt := w.receiptPath(firstReq.Identities[0])
	before, err := os.Stat(firstReceipt)
	if err != nil {
		t.Fatalf("stat first receipt: %v", err)
	}

	// The fake install runs an order of magnitude longer than the deadline, so
	// the elapsed time distinguishes an install that was *terminated* at the
	// deadline from one that merely ran to completion and was classified as a
	// timeout afterwards. Observed live on the dash worker on 2026-08-10: the
	// second form took 30.04s against a 2s deadline, because `set -m` is inert
	// in a non-interactive dash and every group-directed kill found no group.
	w.configureMise(map[string]string{"FAKE_SLEEP": "30"})
	started := time.Now()
	result, err := c.Converge(t.Context(), req)
	elapsed := time.Since(started)
	if got := ReasonOf(err); got != ReasonTimeout {
		t.Fatalf("reason = %q (err=%v)", got, err)
	}
	params := testParams()
	// The margin covers the fixture's own process startup and the poll loops,
	// while staying far below the 30s install it must not wait for.
	bound := time.Duration(params.DeadlineSeconds+params.GraceSeconds)*time.Second + 5*time.Second
	if elapsed > bound {
		t.Fatalf("the deadline did not terminate the install: converge took %s, want at most %s", elapsed, bound)
	}
	var sawWarm, sawFailed bool
	for _, e := range result.Entries {
		switch e.Status {
		case StatusWarm:
			sawWarm = true
		case StatusFailed:
			sawFailed = true
			if e.Reason != ReasonTimeout {
				t.Fatalf("failed entry reason = %q", e.Reason)
			}
		}
	}
	if !sawWarm || !sawFailed {
		t.Fatalf("expected one warm and one timed-out entry: %+v", result.Entries)
	}

	after, err := os.Stat(firstReceipt)
	if err != nil {
		t.Fatalf("completed receipt did not survive the timeout: %v", err)
	}
	if !before.ModTime().Equal(after.ModTime()) {
		t.Fatal("the timeout rewrote a completed receipt")
	}
	assertGrandchildTerminated(t, w)

	// Retry resumes incrementally: the warm identity is not reinstalled and the
	// previously timed-out one converges.
	w.configureMise(nil)
	countBefore := w.installCount(t)
	retry, err := c.Converge(t.Context(), req)
	if err != nil {
		t.Fatalf("retry: %v", err)
	}
	if !retry.Succeeded() {
		t.Fatalf("retry did not converge: %+v", retry.Entries)
	}
	if got := w.installCount(t) - countBefore; got != 1 {
		t.Fatalf("retry performed %d installs, want exactly the missing one", got)
	}
}

// assertGrandchildTerminated proves the whole remote process tree died, not
// just the direct child: a surviving downloader would keep working after the
// lock was released.
func assertGrandchildTerminated(t *testing.T, w *fakeWorker) {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(w.layout.Temp, "*", "grandchild.pid"))
	if err != nil || len(matches) == 0 {
		t.Fatalf("no grandchild pid recorded (err=%v)", err)
	}
	raw, err := os.ReadFile(matches[0])
	if err != nil {
		t.Fatalf("read grandchild pid: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatalf("parse grandchild pid %q: %v", raw, err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, 0); err != nil {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("grandchild %d survived termination", pid)
}

// A SIGHUP to the transaction's group must stop the whole remote process group.
// The test delivers it directly: a pty session or another sshd configuration may
// send it on channel loss, but the reference worker's sshd does not (see the
// HUP comment above convergeScript in protocol.go).
func TestChannelLossTerminatesRemoteProcessGroup(t *testing.T) {
	w := newFakeWorker(t)
	w.configureMise(map[string]string{"FAKE_SLEEP": "30"})
	transport := w.transport()
	c := &Converger{Transport: transport, Layout: w.layout, Params: ConvergeParams{DeadlineSeconds: 120, GraceSeconds: 1, MinFreeKiB: 1}}
	req := newRequest(t, w, coreTool("node", "22.11.0"))

	type outcome struct {
		result Result
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		result, err := c.Converge(context.Background(), req)
		done <- outcome{result, err}
	}()

	waitFor(t, 5*time.Second, func() bool {
		matches, _ := filepath.Glob(filepath.Join(w.layout.Temp, "*", "grandchild.pid"))
		return len(matches) > 0
	})
	pgid := transport.lastPGID()
	if pgid == 0 {
		t.Fatal("no transaction process group observed")
	}
	if err := syscall.Kill(-pgid, syscall.SIGHUP); err != nil {
		t.Fatalf("deliver SIGHUP: %v", err)
	}

	select {
	case got := <-done:
		if reason := ReasonOf(got.err); reason != ReasonTransportLost && reason != ReasonProtocolMalformed {
			t.Fatalf("reason = %q (err=%v)", reason, got.err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("convergence did not return after channel loss")
	}
	assertGrandchildTerminated(t, w)
	if _, err := os.Stat(w.receiptPath(req.Identities[0])); !os.IsNotExist(err) {
		t.Fatal("a receipt was published after channel loss")
	}
}

// lockHolders names every live process that still has the cold-install lock
// file open, with its command line. The lock is released only when the last
// descriptor on that open file description is closed, so a background process
// that merely inherited the transaction's descriptor keeps the whole worker
// serialized even after the transaction exits. Naming the holder is what lets
// the assertion below distinguish a real leak from a fixture that never ran.
func lockHolders(t *testing.T, lockPath string) []string {
	t.Helper()
	target, err := filepath.EvalSymlinks(lockPath)
	if err != nil {
		target = lockPath
	}
	matches, err := filepath.Glob("/proc/[0-9]*/fd/*")
	if err != nil {
		t.Fatalf("scan open descriptors: %v", err)
	}
	var holders []string
	for _, fd := range matches {
		if resolved, err := os.Readlink(fd); err != nil || resolved != target {
			continue
		}
		pid := filepath.Base(filepath.Dir(filepath.Dir(fd)))
		raw, err := os.ReadFile(filepath.Join("/proc", pid, "cmdline")) //nolint:gosec // /proc path built from a scanned pid
		if err != nil {
			continue
		}
		cmdline := strings.TrimSpace(strings.ReplaceAll(string(raw), "\x00", " "))
		if len(cmdline) > 120 {
			cmdline = cmdline[:120] + "..."
		}
		holders = append(holders, "pid "+pid+" ("+strings.TrimPrefix(fd, "/proc/"+pid+"/fd/")+"): "+cmdline)
	}
	return holders
}

// coldLockIsFree answers the question the next identity's transaction asks: can
// the lock be taken right now? A non-blocking flock is the direct observation,
// and it is checked alongside the holder scan because either one alone can miss
// a leak — an inherited descriptor with no flock call of its own still pins the
// lock, and a holder can appear between the two probes.
func coldLockIsFree(t *testing.T, lockPath string) bool {
	t.Helper()
	f, err := os.OpenFile(lockPath, os.O_RDWR|os.O_CREATE, 0o600) //nolint:gosec // the fixture's own lock path
	if err != nil {
		t.Fatalf("open lock: %v", err)
	}
	defer func() { _ = f.Close() }()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return false
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return true
}

func assertColdLockReleased(t *testing.T, w *fakeWorker, within time.Duration) {
	t.Helper()
	deadline := time.Now().Add(within)
	var holders []string
	for {
		holders = lockHolders(t, w.layout.LockPath)
		if len(holders) == 0 && coldLockIsFree(t, w.layout.LockPath) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the cold-install lock was still held %s after the transaction ended; holders: %v", within, holders)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// A finished transaction must leave the cold-install lock takeable at once.
// Observed live on 2026-08-10: the deadline watchdog's `sleep` inherited the
// lock descriptor and outlived the transaction, so consecutive cold installs
// queued behind an already-published identity for the rest of its deadline.
// The deadline here is far longer than the fake install, so a surviving
// watchdog is unambiguous rather than a timing artifact.
func TestCompletedConvergeReleasesColdInstallLock(t *testing.T) {
	w := newFakeWorker(t)
	c := &Converger{Transport: w.transport(), Layout: w.layout,
		Params: ConvergeParams{DeadlineSeconds: 60, GraceSeconds: 5, MinFreeKiB: 1}}
	req := newRequest(t, w, coreTool("node", "22.11.0"))

	result, err := c.Converge(t.Context(), req)
	if err != nil {
		// A watchdog that outlives the transaction inherits the shell's stdout
		// pipe as well as the lock descriptor, so the transport can lose the
		// channel before this assertion is ever reached. Reporting the holders
		// here keeps that failure attributable to the leak rather than to the
		// transport.
		t.Fatalf("converge: %v; lock holders: %v", err, lockHolders(t, w.layout.LockPath))
	}
	if result.Entries[0].Status != StatusInstalled {
		t.Fatalf("fixture did not install: %+v", result.Entries)
	}
	assertColdLockReleased(t, w, 2*time.Second)

	// The next identity must acquire without waiting, which is the observable
	// the live regression broke.
	second := newRequest(t, w, coreTool("go", "1.26.5"))
	done := make(chan error, 1)
	go func() {
		_, convErr := c.Converge(context.Background(), second)
		done <- convErr
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("consecutive cold converge: %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the next identity queued behind the completed transaction's lock")
	}
}

// A SIGHUP to the transaction must release the lock within the termination
// grace, not hold it for the remainder of the deadline: the client is gone, and
// the next request arrives on a new connection that would otherwise block. This
// proves the trap's behavior once the signal arrives; on the reference worker a
// lost channel delivers no signal, so the deadline watchdog bounds that case.
func TestChannelLossReleasesColdInstallLock(t *testing.T) {
	w := newFakeWorker(t)
	w.configureMise(map[string]string{"FAKE_SLEEP": "30"})
	transport := w.transport()
	c := &Converger{Transport: transport, Layout: w.layout,
		Params: ConvergeParams{DeadlineSeconds: 120, GraceSeconds: 1, MinFreeKiB: 1}}
	req := newRequest(t, w, coreTool("node", "22.11.0"))

	done := make(chan error, 1)
	go func() {
		_, err := c.Converge(context.Background(), req)
		done <- err
	}()
	waitFor(t, 5*time.Second, func() bool {
		matches, _ := filepath.Glob(filepath.Join(w.layout.Temp, "*", "grandchild.pid"))
		return len(matches) > 0
	})
	pgid := transport.lastPGID()
	if pgid == 0 {
		t.Fatal("no transaction process group observed")
	}
	if err := syscall.Kill(-pgid, syscall.SIGHUP); err != nil {
		t.Fatalf("deliver SIGHUP: %v", err)
	}
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("convergence reported success after channel loss")
		}
	case <-time.After(20 * time.Second):
		t.Fatal("convergence did not return after channel loss")
	}
	assertColdLockReleased(t, w, 5*time.Second)
}

func waitFor(t *testing.T, limit time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(limit)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("condition was not met within the limit")
}

func TestCapacityPreconditionBlocksMutation(t *testing.T) {
	w := newFakeWorker(t)
	c := w.converger()
	c.Params = ConvergeParams{DeadlineSeconds: 5, GraceSeconds: 1, MinFreeKiB: 1 << 60}
	req := newRequest(t, w, coreTool("node", "22.11.0"))

	_, err := c.Converge(t.Context(), req)
	if got := ReasonOf(err); got != ReasonCapacity {
		t.Fatalf("reason = %q (err=%v)", got, err)
	}
	if w.installCount(t) != 0 {
		t.Fatal("acquisition began below the capacity floor")
	}
	if _, statErr := os.Stat(w.receiptPath(req.Identities[0])); !os.IsNotExist(statErr) {
		t.Fatal("a receipt was published below the capacity floor")
	}
}

// Two concurrent cold requests for the same identity must serialize on the
// worker lock, install once, and agree on the published receipt.
func TestConcurrentColdRequestsSerializeAndReuse(t *testing.T) {
	w := newFakeWorker(t)
	req := newRequest(t, w, coreTool("node", "22.11.0"))

	var wg sync.WaitGroup
	results := make([]Result, 2)
	errs := make([]error, 2)
	for i := range results {
		wg.Go(func() {
			c := &Converger{Transport: w.transport(), Layout: w.layout, Params: testParams()}
			results[i], errs[i] = c.Converge(context.Background(), req)
		})
	}
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("converger %d: %v", i, err)
		}
	}
	if got := w.installCount(t); got != 1 {
		t.Fatalf("install count = %d, want exactly one cold install", got)
	}
	if results[0].Entries[0].InstallPath != results[1].Entries[0].InstallPath {
		t.Fatalf("concurrent requests disagreed: %q vs %q",
			results[0].Entries[0].InstallPath, results[1].Entries[0].InstallPath)
	}
	statuses := []string{results[0].Entries[0].Status, results[1].Entries[0].Status}
	installed := 0
	for _, s := range statuses {
		if s == StatusInstalled {
			installed++
		}
	}
	if installed != 1 {
		t.Fatalf("statuses = %v, want exactly one installed and one reused", statuses)
	}
}

// A warm activation must not queue behind a held cold-install lock.
func TestWarmActivationDoesNotWaitForColdLock(t *testing.T) {
	w := newFakeWorker(t)
	c := w.converger()
	req := newRequest(t, w, coreTool("node", "22.11.0"))
	if _, err := c.Converge(t.Context(), req); err != nil {
		t.Fatalf("prime: %v", err)
	}

	release := holdColdLock(t, w)
	defer release()

	done := make(chan error, 1)
	go func() {
		_, _, err := c.Warm(context.Background(), req)
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("warm lookup: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("warm activation blocked on the cold-install lock")
	}
}

// Many concurrent warm activations must be read-only and race-free.
func TestConcurrentWarmActivationsAreReadOnly(t *testing.T) {
	w := newFakeWorker(t)
	c := w.converger()
	req := newRequest(t, w, coreTool("node", "22.11.0"), coreTool("go", "1.26.5"))
	if _, err := c.Converge(t.Context(), req); err != nil {
		t.Fatalf("prime: %v", err)
	}
	countBefore := w.installCount(t)

	var wg sync.WaitGroup
	errs := make([]error, 8)
	counts := make([]int, len(errs))
	for i := range errs {
		wg.Go(func() {
			warm := &Converger{Transport: w.transport(), Layout: w.layout, Params: testParams()}
			found, _, err := warm.Warm(context.Background(), req)
			errs[i] = err
			counts[i] = len(found)
		})
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("warm %d: %v", i, err)
		}
		if counts[i] != 2 {
			t.Fatalf("warm %d resolved %d receipts, want 2", i, counts[i])
		}
	}
	if w.installCount(t) != countBefore {
		t.Fatal("a warm activation mutated the shared store")
	}
}

// holdColdLock takes the worker's advisory lock from an independent process,
// the way another client's transaction would.
func holdColdLock(t *testing.T, w *fakeWorker) func() {
	t.Helper()
	release := make(chan struct{})
	held := make(chan struct{})
	transport := w.transport()
	go func() {
		script := `set -u
exec 9>"$1"
flock 9
: > "$1.held"
while [ -e "$2" ]; do sleep 0.05; done`
		sentinel := filepath.Join(w.root, "lock-sentinel")
		if err := os.WriteFile(sentinel, nil, 0o600); err != nil {
			t.Errorf("sentinel: %v", err)
			close(held)
			return
		}
		go func() {
			<-release
			_ = os.Remove(sentinel)
		}()
		close(held)
		_, _ = transport.Run(context.Background(), Op{
			Name: "converge",
			Argv: []string{"sh", "-c", script, "rexec-holder", w.layout.LockPath, sentinel},
		})
	}()
	<-held
	waitFor(t, 5*time.Second, func() bool {
		_, err := os.Stat(w.layout.LockPath + ".held")
		return err == nil
	})
	var once sync.Once
	return func() { once.Do(func() { close(release) }) }
}

// The production transport seam must be satisfiable by the real SSH client and
// must not reshape the argv the protocol built.
func TestSSHTransportForwardsArgvUnchanged(t *testing.T) {
	var seen struct {
		op   string
		argv []string
	}
	transport := SSHTransport{Runner: runnerFunc(func(_ context.Context, op string, argv []string, _ io.Reader, _, _ io.Writer) (int, error) {
		seen.op, seen.argv = op, argv
		return 0, nil
	})}

	argv := WarmArgv(validLayout(), []string{strings.Repeat("a", 64)})
	if _, err := transport.Run(t.Context(), Op{Name: "warm", Argv: argv}); err != nil {
		t.Fatalf("run: %v", err)
	}
	if seen.op != "warm" || len(seen.argv) != len(argv) {
		t.Fatalf("op=%q argv=%v", seen.op, seen.argv)
	}
	for i := range argv {
		if seen.argv[i] != argv[i] {
			t.Fatalf("argv[%d] = %q, want %q", i, seen.argv[i], argv[i])
		}
	}
}

type runnerFunc func(ctx context.Context, op string, argv []string, stdin io.Reader, stdout, stderr io.Writer) (int, error)

func (f runnerFunc) RunProtocol(ctx context.Context, op string, argv []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	return f(ctx, op, argv, stdin, stdout, stderr)
}

// Probe is the pre-mutation gate: an incomplete baseline and a malformed record
// must both stop the invocation before any transaction starts.
func TestProbeRejectsIncompleteBaseline(t *testing.T) {
	cases := map[string]struct {
		code   int
		out    string
		reason Reason
	}{
		"baseline incomplete": {code: statusBaseline, reason: ReasonCompatibilityMismatch},
		"unparseable record":  {code: statusOK, out: "nonsense\n", reason: ReasonCompatibilityMalformed},
		"unexpected status":   {code: 42, reason: ReasonCompatibilityMalformed},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			transport := SSHTransport{Runner: runnerFunc(func(_ context.Context, _ string, _ []string, _ io.Reader, stdout, _ io.Writer) (int, error) {
				if tc.out != "" && stdout != nil {
					_, _ = io.WriteString(stdout, tc.out)
				}
				return tc.code, nil
			})}
			_, err := Probe(t.Context(), transport, []string{"core"})
			if got := ReasonOf(err); got != tc.reason {
				t.Fatalf("reason = %q (err=%v)", got, err)
			}
		})
	}
}

// TestConvergeLockOpenFailureIsClassified pins the guarded retained lock open:
// when descriptor 9 cannot be opened at all, the transaction must report the
// protocol's own lock_error classification on stdout and exit 6, not die on the
// special-builtin redirection failure and leak the shell's diagnostic naming
// the lock path.
func TestConvergeLockOpenFailureIsClassified(t *testing.T) {
	base := t.TempDir()
	lock := filepath.Join(base, "lockdir", "converge.lock")
	if err := os.MkdirAll(filepath.Dir(lock), 0o750); err != nil {
		t.Fatalf("stage the lock directory: %v", err)
	}
	tools := filepath.Join(base, "tools")
	receipts := filepath.Join(base, "receipts")
	tmp := filepath.Join(base, "tmp")
	cache := filepath.Join(base, "cache")

	cmd := osexec.Command("sh", "-c", // #nosec G204 -- the script is the package's own constant over this test's fixture paths.
		`ulimit -n 9 || exit 99; exec sh -c "$1" rexec-converge "$2" "$3" "$4" "$5" "$6" "$7" "$8" "$9" "${10}" "${11}" "${12}" "${13}"`,
		"rexec-fd-limit", convergeScript,
		lock, tools, receipts, tmp, cache, "dg-test",
		"30", "5", "1", "0", "key-test", "1.0.0")
	cmd.Stdin = strings.NewReader("aGVsbG8=\n")
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()

	var exitErr *osexec.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("converge with an unopenable lock exited %v, want the classified failure (stdout %q, stderr %q)", err, stdout.String(), stderr.String())
	}
	if got := exitErr.ExitCode(); got != 6 {
		t.Errorf("converge exit status for an unretainable lock descriptor = %d, want 6", got)
	}
	if !strings.Contains(stdout.String(), "rexec-status lock_error") {
		t.Errorf("converge did not classify the lock failure on its own protocol stream: %q", stdout.String())
	}
	if stderr.String() != "" {
		t.Errorf("the converge leaked a shell diagnostic naming the lock path: %q", stderr.String())
	}
}
