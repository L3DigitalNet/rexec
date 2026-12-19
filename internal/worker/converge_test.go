package worker

import (
	"context"
	"encoding/base64"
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
// send it on channel loss, but the reference worker's sshd does not, which is
// why TestClientLossDuringInstallReleasesColdInstallLock proves the request
// stream path separately.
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
// proves the trap's behavior once a signal arrives; on the reference worker a
// lost channel delivers none, and the channel watcher raises it instead.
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

// syncBuffer is a transaction's stdout that a test may read while the
// transaction is still writing to it.
type syncBuffer struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// rawTransaction is one production converge script run with a request stream
// the test owns. Converger.cold keeps that stream open for the transaction's
// whole life, so only a test that holds the write end itself can take the
// client away at a chosen moment, which is what the client-loss proofs need.
type rawTransaction struct {
	request *os.File
	done    chan rawOutcome
}

type rawOutcome struct {
	code int
	err  error
}

// startRawTransaction starts the script for id with its configuration line
// already written and the request stream left open. A nil stdout is discarded.
func startRawTransaction(t *testing.T, w *fakeWorker, id Identity, p ConvergeParams, stdout io.Writer) *rawTransaction {
	t.Helper()
	argv, err := ConvergeArgv(w.layout, id, p, false)
	if err != nil {
		t.Fatalf("ConvergeArgv: %v", err)
	}
	return startRawTransactionArgv(t, w, id, argv, stdout)
}

// startRawTransactionArgv is startRawTransaction for a caller that built the
// transaction's argv itself, such as a forced replacement.
func startRawTransactionArgv(t *testing.T, w *fakeWorker, id Identity, argv []string, stdout io.Writer) *rawTransaction {
	t.Helper()
	cfg, err := MiseConfig(id)
	if err != nil {
		t.Fatalf("MiseConfig: %v", err)
	}
	input, request, err := os.Pipe()
	if err != nil {
		t.Fatalf("request pipe: %v", err)
	}
	t.Cleanup(func() {
		_ = input.Close()
		_ = request.Close()
	})
	if _, err := request.WriteString(base64.StdEncoding.EncodeToString(cfg) + "\n"); err != nil {
		t.Fatalf("write the configuration line: %v", err)
	}
	if stdout == nil {
		stdout = io.Discard
	}
	tx := &rawTransaction{request: request, done: make(chan rawOutcome, 1)}
	// The transaction is stopped with the test, so a failed proof never leaves
	// a holder behind to block the next one's lock.
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() {
		code, runErr := w.transport().Run(ctx, Op{Name: "converge", Argv: argv, Stdin: input, Stdout: stdout, Stderr: io.Discard})
		tx.done <- rawOutcome{code, runErr}
	}()
	return tx
}

// loseClient ends the request stream exactly as a vanished client does: the
// write end closes and nothing signals the transaction.
func (tx *rawTransaction) loseClient(t *testing.T) {
	t.Helper()
	if err := tx.request.Close(); err != nil {
		t.Fatalf("close the request stream: %v", err)
	}
}

func (tx *rawTransaction) wait(t *testing.T, limit time.Duration) rawOutcome {
	t.Helper()
	select {
	case got := <-tx.done:
		return got
	case <-time.After(limit):
		t.Fatalf("the transaction was still running %s after its client was lost", limit)
		return rawOutcome{}
	}
}

// killRecordedGrandchild stops the fake installer's sleeper if a failed proof
// left it running: it sits in its own session, so cancelling the transaction's
// process group does not reach it.
func killRecordedGrandchild(w *fakeWorker) {
	matches, _ := filepath.Glob(filepath.Join(w.layout.Temp, "*", "grandchild.pid"))
	for _, path := range matches {
		raw, err := os.ReadFile(path) //nolint:gosec // fixture path beneath the private fake-worker root
		if err != nil {
			continue
		}
		if pid, err := strconv.Atoi(strings.TrimSpace(string(raw))); err == nil && pid > 1 {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}
}

func waitForInstaller(t *testing.T, w *fakeWorker) {
	t.Helper()
	waitFor(t, 5*time.Second, func() bool {
		matches, _ := filepath.Glob(filepath.Join(w.layout.Temp, "*", "grandchild.pid"))
		return len(matches) > 0
	})
}

// assertNoTransactionScratch proves the transaction's exit cleanup ran. Its
// private bookkeeping files (deadline marker, phase group record, the client's
// handed-over reply) are removed only by that cleanup, so one left behind means
// the holder died before reaching it.
func assertNoTransactionScratch(t *testing.T, w *fakeWorker) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		matches, err := filepath.Glob(filepath.Join(w.layout.Temp, ".*.deadline.*"))
		if err != nil {
			t.Fatalf("scan transaction scratch: %v", err)
		}
		if len(matches) == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("transaction scratch survived the exit cleanup: %v", matches)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// A client that vanishes mid-install is observed as end-of-input on the request
// stream and nothing else: the reference worker's sshd signals nothing on
// channel or connection loss (GitHub #27). That alone must stop the whole
// install tree and free the lock within the termination grace, long before the
// transaction deadline, and must publish nothing.
func TestClientLossDuringInstallReleasesColdInstallLock(t *testing.T) {
	w := newFakeWorker(t)
	w.configureMise(map[string]string{"FAKE_SLEEP": "30"})
	t.Cleanup(func() { killRecordedGrandchild(w) })
	req := newRequest(t, w, coreTool("node", "22.11.0"))
	id := req.Identities[0]
	var output syncBuffer
	tx := startRawTransaction(t, w, id, ConvergeParams{DeadlineSeconds: 120, GraceSeconds: 1, MinFreeKiB: 1}, &output)

	waitForInstaller(t, w)
	tx.loseClient(t)

	got := tx.wait(t, 10*time.Second)
	if got.err != nil || got.code != statusSignalled {
		t.Fatalf("after client loss: code=%d err=%v output=%q, want code %d", got.code, got.err, output.String(), statusSignalled)
	}
	if !strings.Contains(output.String(), markerStatus+"signalled") {
		t.Errorf("after client loss: output=%q, want a signalled status", output.String())
	}
	assertGrandchildTerminated(t, w)
	if _, err := os.Stat(w.receiptPath(id)); !os.IsNotExist(err) {
		t.Errorf("a receipt was published after client loss: %v", err)
	}
	assertColdLockReleased(t, w, 5*time.Second)
	assertNoTransactionScratch(t, w)
}

// A client lost after the install, while the transaction waits for its receipt
// reply, is the same abandonment and reports the same class. Before the watcher
// owned the request stream this was a protocol error, which blamed the payload
// for a transport event.
func TestClientLossAtReceiptStepIsSignalled(t *testing.T) {
	w := newFakeWorker(t)
	req := newRequest(t, w, coreTool("node", "22.11.0"))
	id := req.Identities[0]
	var output syncBuffer
	tx := startRawTransaction(t, w, id, ConvergeParams{DeadlineSeconds: 120, GraceSeconds: 1, MinFreeKiB: 1}, &output)

	waitFor(t, 10*time.Second, func() bool { return strings.Contains(output.String(), markerReady) })
	tx.loseClient(t)

	got := tx.wait(t, 10*time.Second)
	if got.err != nil || got.code != statusSignalled {
		t.Fatalf("after client loss at the receipt step: code=%d err=%v output=%q, want code %d", got.code, got.err, output.String(), statusSignalled)
	}
	if _, err := os.Stat(w.receiptPath(id)); !os.IsNotExist(err) {
		t.Errorf("a receipt was published after client loss: %v", err)
	}
	assertColdLockReleased(t, w, 5*time.Second)
	assertNoTransactionScratch(t, w)
}

// End-of-input after a complete reply line is a finished exchange, not a lost
// client: the watcher has already handed the reply over, and the short
// publication that follows must complete. The reply here is not a receipt this
// client would author; the script publishes whatever bytes it is handed, which
// is all this case needs.
func TestRequestStreamClosedAfterReplyStillPublishes(t *testing.T) {
	w := newFakeWorker(t)
	req := newRequest(t, w, coreTool("node", "22.11.0"))
	id := req.Identities[0]
	var output syncBuffer
	tx := startRawTransaction(t, w, id, ConvergeParams{DeadlineSeconds: 120, GraceSeconds: 1, MinFreeKiB: 1}, &output)

	waitFor(t, 10*time.Second, func() bool { return strings.Contains(output.String(), markerReady) })
	const reply = `{"published":"by the test"}`
	if _, err := tx.request.WriteString(base64.StdEncoding.EncodeToString([]byte(reply)) + "\n"); err != nil {
		t.Fatalf("write the reply line: %v", err)
	}
	tx.loseClient(t)

	got := tx.wait(t, 10*time.Second)
	if got.err != nil || got.code != statusOK {
		t.Fatalf("stream closed after the reply: code=%d err=%v output=%q, want code %d", got.code, got.err, output.String(), statusOK)
	}
	published, err := os.ReadFile(w.receiptPath(id))
	if err != nil || string(published) != reply {
		t.Fatalf("published receipt = %q, %v; want %q", published, err, reply)
	}
	assertColdLockReleased(t, w, 5*time.Second)
	assertNoTransactionScratch(t, w)
}

// End-of-input before the configuration line is a malformed request, as it was
// before the watcher existed: nothing has been asked for yet, so there is no
// transaction to abandon and the class must stay a protocol error.
func TestRequestStreamClosedBeforeConfigurationIsProtocolError(t *testing.T) {
	w := newFakeWorker(t)
	req := newRequest(t, w, coreTool("node", "22.11.0"))
	argv, err := ConvergeArgv(w.layout, req.Identities[0], ConvergeParams{DeadlineSeconds: 120, GraceSeconds: 1, MinFreeKiB: 1}, false)
	if err != nil {
		t.Fatalf("ConvergeArgv: %v", err)
	}
	var output strings.Builder
	code, err := w.transport().Run(t.Context(), Op{Name: "converge", Argv: argv, Stdin: strings.NewReader(""), Stdout: &output, Stderr: io.Discard})
	if err != nil || code != statusProtocol {
		t.Fatalf("empty request stream: code=%d err=%v output=%q, want code %d", code, err, output.String(), statusProtocol)
	}
	if got := w.installCount(t); got != 0 {
		t.Errorf("a malformed request ran %d installs, want 0", got)
	}
}

// transactionProcesses lists every live process still running this worker's
// transaction script. The holder's subshells are forks of it, so they share its
// command line, which names the fixture's private roots.
func transactionProcesses(t *testing.T, w *fakeWorker) []string {
	t.Helper()
	matches, err := filepath.Glob("/proc/[0-9]*/cmdline")
	if err != nil {
		t.Fatalf("scan processes: %v", err)
	}
	var found []string
	for _, path := range matches {
		raw, err := os.ReadFile(path) //nolint:gosec // /proc path from a scanned pid
		if err != nil {
			continue
		}
		cmdline := string(raw)
		if strings.Contains(cmdline, "rexec-converge") && strings.Contains(cmdline, w.layout.LockPath) {
			found = append(found, "pid "+filepath.Base(filepath.Dir(path)))
		}
	}
	return found
}

// The watcher blocks on a request stream that the client keeps open, so
// nothing but the holder's own cleanup ever ends it. One left behind would sit
// on the stream until the client went away and then send TERM to the holder's
// pid, which by then may belong to an unrelated process. Each case exits the
// transaction by a different route while the stream is still open.
func TestWatcherDoesNotOutliveTheTransaction(t *testing.T) {
	long := ConvergeParams{DeadlineSeconds: 120, GraceSeconds: 1, MinFreeKiB: 1}
	cases := []struct {
		name     string
		knobs    map[string]string
		params   ConvergeParams
		replace  bool
		wantCode int
	}{
		{name: "failed install", knobs: map[string]string{"FAKE_RC": "1"}, params: long, wantCode: statusInstallFail},
		{name: "deadline", knobs: map[string]string{"FAKE_SLEEP": "30"}, params: ConvergeParams{DeadlineSeconds: 1, GraceSeconds: 1, MinFreeKiB: 1}, wantCode: statusTimeout},
		// A forced replacement with no receipt on disk exits after the lock
		// without calling fail, so only the exit trap is left to stop the watcher.
		{name: "stale replacement", params: long, replace: true, wantCode: statusStale},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := newFakeWorker(t)
			w.configureMise(tc.knobs)
			t.Cleanup(func() { killRecordedGrandchild(w) })
			id := newRequest(t, w, coreTool("node", "22.11.0")).Identities[0]
			var argv []string
			var err error
			if tc.replace {
				argv, err = ConvergeArgv(w.layout, id, tc.params, true, "a2VlcA==")
			} else {
				argv, err = ConvergeArgv(w.layout, id, tc.params, false)
			}
			if err != nil {
				t.Fatalf("ConvergeArgv: %v", err)
			}
			var output syncBuffer
			tx := startRawTransactionArgv(t, w, id, argv, &output)

			got := tx.wait(t, 15*time.Second)
			if got.err != nil || got.code != tc.wantCode {
				t.Fatalf("code=%d err=%v output=%q, want code %d", got.code, got.err, output.String(), tc.wantCode)
			}
			var left []string
			deadline := time.Now().Add(3 * time.Second)
			for {
				if left = transactionProcesses(t, w); len(left) == 0 || time.Now().After(deadline) {
					break
				}
				time.Sleep(20 * time.Millisecond)
			}
			if len(left) != 0 {
				t.Errorf("transaction processes outlived the holder with the request stream still open: %v", left)
			}
			assertColdLockReleased(t, w, 5*time.Second)
			assertNoTransactionScratch(t, w)
		})
	}
}

// A client lost while its transaction is still queued for the lock must leave
// the queue. Otherwise the abandoned waiter later takes the lock and runs a full
// install that nobody is waiting for.
func TestClientLossWhileQueuedAbandonsLockWait(t *testing.T) {
	w := newFakeWorker(t)
	req := newRequest(t, w, coreTool("node", "22.11.0"))

	lock, err := os.OpenFile(w.layout.LockPath, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatalf("open the worker lock: %v", err)
	}
	t.Cleanup(func() { _ = lock.Close() })
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatalf("hold the worker lock: %v", err)
	}

	var output syncBuffer
	tx := startRawTransaction(t, w, req.Identities[0], ConvergeParams{DeadlineSeconds: 120, GraceSeconds: 1, MinFreeKiB: 1}, &output)
	waitFor(t, 5*time.Second, func() bool { return strings.Contains(output.String(), markerLock+"waiting") })
	tx.loseClient(t)

	got := tx.wait(t, 10*time.Second)
	if got.err != nil || got.code != statusSignalled {
		t.Fatalf("after client loss in the queue: code=%d err=%v output=%q, want code %d", got.code, got.err, output.String(), statusSignalled)
	}
	if strings.Contains(output.String(), markerLock+"acquired") {
		t.Errorf("the abandoned waiter acquired the lock: output=%q", output.String())
	}

	// A waiter left in the queue would take the lock as soon as this test lets
	// go, so it has to be looked for while the lock is still held here.
	self := "pid " + strconv.Itoa(os.Getpid()) + " "
	var waiters []string
	waitFor(t, 5*time.Second, func() bool {
		waiters = waiters[:0]
		for _, holder := range lockHolders(t, w.layout.LockPath) {
			if !strings.HasPrefix(holder, self) {
				waiters = append(waiters, holder)
			}
		}
		return len(waiters) == 0
	})
	if err := lock.Close(); err != nil {
		t.Fatalf("release the worker lock: %v", err)
	}
	assertColdLockReleased(t, w, 5*time.Second)
	if got := w.installCount(t); got != 0 {
		t.Errorf("the abandoned waiter ran %d installs, want 0", got)
	}
	assertNoTransactionScratch(t, w)
}

// A lost client usually takes the response stream with it. The transaction's
// own status line then raises SIGPIPE, and a holder that died of it would skip
// its exit cleanup and leave its bookkeeping behind in the shared temp root.
func TestClientLossWithClosedOutputStillCleansUp(t *testing.T) {
	w := newFakeWorker(t)
	w.configureMise(map[string]string{"FAKE_SLEEP": "30"})
	t.Cleanup(func() { killRecordedGrandchild(w) })
	req := newRequest(t, w, coreTool("node", "22.11.0"))
	id := req.Identities[0]

	// An OS pipe, not a buffer: os/exec hands the write end straight to the
	// shell, so closing the read end here gives the script a real broken pipe.
	response, responseW, err := os.Pipe()
	if err != nil {
		t.Fatalf("response pipe: %v", err)
	}
	t.Cleanup(func() {
		_ = response.Close()
		_ = responseW.Close()
	})
	tx := startRawTransaction(t, w, id, ConvergeParams{DeadlineSeconds: 120, GraceSeconds: 1, MinFreeKiB: 1}, responseW)

	waitForInstaller(t, w)
	if err := response.Close(); err != nil {
		t.Fatalf("close the response stream: %v", err)
	}
	tx.loseClient(t)

	got := tx.wait(t, 10*time.Second)
	if got.err != nil || got.code != statusSignalled {
		t.Fatalf("after losing both streams: code=%d err=%v, want a clean exit with code %d", got.code, got.err, statusSignalled)
	}
	assertGrandchildTerminated(t, w)
	if _, err := os.Stat(w.receiptPath(id)); !os.IsNotExist(err) {
		t.Errorf("a receipt was published after client loss: %v", err)
	}
	assertColdLockReleased(t, w, 5*time.Second)
	assertNoTransactionScratch(t, w)
}

// A Git-source transaction installs straight into its final tree, so an
// abandoned one has more to undo than a core tool's: it must remove that tree
// and its work directory before it lets go of the lock, and must leave the
// runtime identities it only borrowed alone. FR-006 carves this removal out of
// the plain termination grace, so it needs its own proof.
func TestClientLossDuringGitSourceInstallRemovesItsOwnTree(t *testing.T) {
	w := newFakeWorker(t)
	w.configureMise(map[string]string{"FAKE_SLEEP": "30"})
	id := IdentityFor(config.Tool{Backend: config.BackendPipx, Name: "git+https://example.invalid/tools/example-cli.git", Version: strings.Repeat("a", 40), Mechanism: config.MechanismGitCommit, Package: "example-cli", PackageVersion: "5.29.0", Executable: "example-cli"}, "linux-x86_64")
	id.PythonDigest = strings.Repeat("b", 64)
	id.UVDigest = strings.Repeat("c", 64)

	// The transaction refuses to start without both runtimes published, so each
	// gets the executable and the receipt its preflight looks for.
	runtimes := map[string]string{id.PythonDigest: "python3", id.UVDigest: "uv"}
	if err := os.MkdirAll(w.layout.Receipts, 0o700); err != nil {
		t.Fatalf("create the receipt directory: %v", err)
	}
	for digest, name := range runtimes {
		bin := filepath.Join(w.layout.Tools, digest, ".rexec-contribution", "bin")
		if err := os.MkdirAll(bin, 0o700); err != nil {
			t.Fatalf("stage runtime %s: %v", name, err)
		}
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil { //nolint:gosec // a fixture runtime must be executable
			t.Fatalf("stage runtime %s: %v", name, err)
		}
		if err := os.WriteFile(filepath.Join(w.layout.Receipts, digest+".json"), []byte("{}"), 0o600); err != nil {
			t.Fatalf("stage the %s receipt: %v", name, err)
		}
	}

	// The fake installer records its child beside its data directory, which for
	// a Git-source install is the store itself, not the temporary root the
	// core-tool helpers scan.
	pidFile := filepath.Join(w.layout.Tools, "grandchild.pid")
	installerChild := func() int {
		raw, err := os.ReadFile(pidFile) //nolint:gosec // fixture path beneath the private fake-worker root
		if err != nil {
			return 0
		}
		pid, _ := strconv.Atoi(strings.TrimSpace(string(raw)))
		return pid
	}
	t.Cleanup(func() {
		if pid := installerChild(); pid > 1 {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})

	var output syncBuffer
	tx := startRawTransaction(t, w, id, ConvergeParams{DeadlineSeconds: 120, GraceSeconds: 1, MinFreeKiB: 1}, &output)
	waitFor(t, 5*time.Second, func() bool { return installerChild() > 1 })
	// Present before the loss, so its absence afterwards is the cleanup's doing.
	if _, err := os.Stat(w.toolPath(id)); err != nil {
		t.Fatalf("the Git-source tree was not in place during the install: %v", err)
	}
	pid := installerChild()
	tx.loseClient(t)

	got := tx.wait(t, 10*time.Second)
	if got.err != nil || got.code != statusSignalled {
		t.Fatalf("after client loss: code=%d err=%v output=%q, want code %d", got.code, got.err, output.String(), statusSignalled)
	}
	waitFor(t, 5*time.Second, func() bool { return syscall.Kill(pid, 0) != nil })
	if _, err := os.Stat(w.toolPath(id)); !os.IsNotExist(err) {
		t.Errorf("the abandoned Git-source tree remained in the store: %v", err)
	}
	if work, _ := filepath.Glob(filepath.Join(w.layout.Temp, id.Digest()+".*")); len(work) != 0 {
		t.Errorf("the abandoned work directory remained: %v", work)
	}
	if _, err := os.Stat(w.receiptPath(id)); !os.IsNotExist(err) {
		t.Errorf("a receipt was published after client loss: %v", err)
	}
	for digest, name := range runtimes {
		if _, err := os.Stat(filepath.Join(w.layout.Tools, digest, ".rexec-contribution", "bin", name)); err != nil {
			t.Errorf("the borrowed %s runtime was disturbed: %v", name, err)
		}
	}
	assertColdLockReleased(t, w, 5*time.Second)
	assertNoTransactionScratch(t, w)
}

// sigpipeIgnored reports whether a /proc status SigIgn line has SIGPIPE set.
func sigpipeIgnored(t *testing.T, statusLine string) bool {
	t.Helper()
	fields := strings.Fields(statusLine)
	if len(fields) != 2 || fields[0] != "SigIgn:" {
		t.Fatalf("unexpected SigIgn line %q", statusLine)
	}
	mask, err := strconv.ParseUint(fields[1], 16, 64)
	if err != nil {
		t.Fatalf("parse SigIgn mask %q: %v", fields[1], err)
	}
	return mask&(1<<(uint(syscall.SIGPIPE)-1)) != 0
}

// The holder outlives a broken response stream by catching SIGPIPE. Ignoring it
// instead would be inherited by every installer, where a pipeline's writer is
// expected to die quietly when its reader exits, so the installer must see the
// same disposition a command started outside the transaction sees.
func TestInstallPhaseKeepsDefaultSIGPIPE(t *testing.T) {
	w := newFakeWorker(t)
	record := filepath.Join(w.root, "install-sigign")
	modified := strings.Replace(fakeMiseScript, "  install)\n",
		"  install)\n    grep '^SigIgn:' \"/proc/$$/status\" >\"$(dirname \"$0\")/../install-sigign\"\n", 1)
	if modified == fakeMiseScript {
		t.Fatal("the fake installer has no install branch to instrument")
	}
	if err := os.WriteFile(filepath.Join(w.binDir, "mise"), []byte(modified), 0o755); err != nil { //nolint:gosec // fixture helper must be executable
		t.Fatalf("write the instrumented fake mise: %v", err)
	}
	baseline, err := osexec.CommandContext(t.Context(), "sh", "-c", `grep '^SigIgn:' "/proc/$$/status"`).Output() //nolint:gosec // fixed command with no external input
	if err != nil {
		t.Fatalf("read the baseline signal dispositions: %v", err)
	}

	result, err := w.converger().Converge(t.Context(), newRequest(t, w, coreTool("node", "22.11.0")))
	if err != nil || !result.Succeeded() {
		t.Fatalf("converge: err=%v entries=%+v", err, result.Entries)
	}
	observed, err := os.ReadFile(record) //nolint:gosec // fixture path beneath the private fake-worker root
	if err != nil {
		t.Fatalf("read the installer's signal dispositions: %v", err)
	}
	want := sigpipeIgnored(t, strings.TrimSpace(string(baseline)))
	if got := sigpipeIgnored(t, strings.TrimSpace(string(observed))); got != want {
		t.Errorf("installer SIGPIPE ignored = %v, want %v as outside the transaction", got, want)
	}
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

func TestBaselineRemedies(t *testing.T) {
	for diagnostic, want := range map[string]string{
		"rexec: unreadable worker baseline manifest":                           BaselineManifestPath,
		"rexec: worker scratch root is missing, a symlink, or not a directory": "root_scratch",
		"rexec: worker baseline is missing required command: setsid":           "missing setsid",
		"rexec: worker baseline is missing required command: mise":             "missing mise " + config.MiseVersion,
		"rexec: worker baseline is missing required command: untrusted":        "baseline incomplete",
		"rexec: unreadable worker baseline manifest\nuntrusted":                "baseline incomplete",
		"": "mise --version",
	} {
		transport := SSHTransport{Runner: runnerFunc(func(_ context.Context, _ string, _ []string, _ io.Reader, _ io.Writer, stderr io.Writer) (int, error) {
			_, _ = io.WriteString(stderr, diagnostic+"\n")
			return statusBaseline, nil
		})}
		_, err := Probe(t.Context(), transport, nil)
		if ReasonOf(err) != ReasonCompatibilityMismatch || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "untrusted") {
			t.Errorf("diagnostic %q: got %v, want compatibility mismatch containing %q", diagnostic, err, want)
		}
	}
}
