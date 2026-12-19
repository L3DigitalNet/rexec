package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/L3DigitalNet/rexec/internal/config"
	"github.com/L3DigitalNet/rexec/internal/lock"
	"github.com/L3DigitalNet/rexec/internal/remote"
	"github.com/L3DigitalNet/rexec/internal/runlog"
	"github.com/L3DigitalNet/rexec/internal/shell"
	"github.com/L3DigitalNet/rexec/internal/worker"
)

// Lifecycle fixtures.
//
// The worker protocol is answered in process rather than over the fake ssh
// script, because the compatibility probe reads an operator-owned manifest at a
// compiled absolute path that a test cannot create. Answering at the transport
// seam still exercises the real internal/worker parsing, validation, receipt
// handling and activation — only the shell scripts are stood in for, and
// internal/worker owns their proof. Everything after activation (layout,
// locking, rsync, execution, pull) runs through the ordinary fake transports.

// rootConfig writes a schema-1 root configuration into the sandbox repository.
// extra is appended verbatim so a test can add sections.
func (p *inproc) rootConfig(t *testing.T, extra string) {
	t.Helper()
	body := "schema = 1\n\n[remote]\nhost = \"" + fakeHost + "\"\n\n[ssh]\nconnect_timeout_seconds = 1\n" + extra
	if err := os.WriteFile(filepath.Join(p.repo, config.RootFileName), []byte(body), 0o600); err != nil {
		t.Fatalf("write root config: %v", err)
	}
}

// fakeWorker answers the client protocol from an in-memory receipt store backed
// by a temporary directory that stands in for the worker's owned roots.
type fakeWorker struct {
	t      *testing.T
	root   string
	layout worker.Layout

	mu sync.Mutex
	// receipts holds published receipts by identity digest, which is what makes
	// a second invocation warm.
	receipts map[string]string
	// installs counts cold transactions, so a test can prove that a warm
	// invocation reinstalls nothing (NFR-006).
	installs int
	ops      []string

	// layouts overrides the store shape a cold transaction reports, keyed by the
	// identity's mise key; anything absent gets defaultStoreLayout.
	layouts map[string]storeLayout
	// entries records the PATH entry each cold transaction materialized, in
	// convergence order, so a test can assert on the activated PATH without
	// recomputing identity digests.
	entries []string

	// compatOverrides replaces individual record fields to simulate a drifted
	// or hostile baseline.
	compatOverrides map[string]string
	// failOp fails one named operation at the transport level.
	failOp string
	// abortConverge makes every cold transaction report an install failure.
	abortConverge bool
	// blockConverge is closed by the test to release a stalled transaction; a
	// nil channel never blocks.
	blockConverge chan struct{}
}

// installFakeWorker redirects the run lifecycle at an in-process worker for the
// rest of the test.
func installFakeWorker(t *testing.T) *fakeWorker {
	t.Helper()

	root := t.TempDir()
	w := &fakeWorker{
		t:        t,
		root:     root,
		receipts: map[string]string{},
		layout: worker.Layout{
			Workspaces: filepath.Join(root, "workspaces"),
			Scratch:    testScratchRoot,
			Tools:      filepath.Join(root, worker.StoreSchema, "tools"),
			Receipts:   filepath.Join(root, worker.StoreSchema, "receipts"),
			Cache:      filepath.Join(root, "cache"),
			Temp:       filepath.Join(root, worker.StoreSchema, "tmp"),
			LockPath:   filepath.Join(root, "locks", "cold-install.lock"),
		},
	}
	// The workspaces root exists before any invocation, exactly as it does on a
	// provisioned worker: FR-031's arbitration lock is a flock on that
	// directory's own inode, so the holder's bootstrap path fails closed rather
	// than creating a root it was supposed to arbitrate under.
	for _, dir := range []string{w.layout.Workspaces, w.layout.Scratch} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatalf("create the fake worker root %s: %v", dir, err)
		}
	}

	previous := newWorkerTransport
	newWorkerTransport = func(*remote.Client) worker.Transport { return w }
	t.Cleanup(func() { newWorkerTransport = previous })
	return w
}

func (w *fakeWorker) compatRecord() string {
	fields := map[string]string{
		"record":          worker.CompatibilityRecord,
		"baseline_schema": worker.BaselineSchema,
		"protocol_schema": worker.ProtocolSchema,
		"store_schema":    worker.StoreSchema,
		"receipt_schema":  worker.ReceiptSchema,
		"layout_schema":   worker.LayoutSchema,
		"mise_version":    config.MiseVersion,
		"platform":        "linux-x86_64",
		"backends":        "aqua,cargo,core,gem,github,go,http,npm,pipx",
		"root_workspaces": w.layout.Workspaces,
		"root_scratch":    w.layout.Scratch,
		"root_tools":      w.layout.Tools,
		"root_receipts":   w.layout.Receipts,
		"root_cache":      w.layout.Cache,
		"root_temp":       w.layout.Temp,
		"lock_path":       w.layout.LockPath,
		"cpu_online":      "8",
		"cpu_affinity":    "8",
		"cpu_quota":       "0",
		"free_bytes":      "1099511627776",
	}
	maps.Copy(fields, w.compatOverrides)
	var b strings.Builder
	for name, value := range fields {
		fmt.Fprintf(&b, "%s=%s\n", name, value)
	}
	return b.String()
}

func (w *fakeWorker) Run(ctx context.Context, op worker.Op) (int, error) {
	w.mu.Lock()
	w.ops = append(w.ops, op.Name)
	failOp, abort, block := w.failOp, w.abortConverge, w.blockConverge
	w.mu.Unlock()

	if failOp == op.Name {
		return 0, errors.New("fake worker: channel lost")
	}
	switch op.Name {
	case "activation-bins-validate":
		for _, bin := range op.Argv[4:] {
			info, err := os.Stat(bin)
			if err != nil || !info.IsDir() {
				return 1, nil
			}
		}
		return 0, nil
	case "compatibility":
		_, _ = io.WriteString(op.Stdout, w.compatRecord())
		return 0, nil
	case "warm":
		return w.warm(op)
	case "converge":
		if block != nil {
			select {
			case <-block:
			case <-ctx.Done():
				return 0, ctx.Err()
			}
		}
		if abort {
			return 4, nil // statusInstallFail
		}
		return w.converge(op)
	default:
		return 0, fmt.Errorf("unexpected protocol op %q", op.Name)
	}
}

// warm answers the read-only receipt lookup. The digests are the trailing argv
// elements of the operation internal/worker built.
func (w *fakeWorker) warm(op worker.Op) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, digest := range op.Argv[5:] {
		if payload, ok := w.receipts[digest]; ok {
			writef(op.Stdout, "rexec-receipt %s %s\n", digest, payload)
			continue
		}
		writef(op.Stdout, "rexec-absent %s\n", digest)
	}
	return 0, nil
}

// storeLayout is the on-disk shape one identity takes in the fixture store.
//
// Both shapes seen on a real worker are expressible. mise's own installs put
// the executables in a bin/ directory, which the receipt records as has_bin;
// aqua- and github-backed installs leave the executable at the install root
// with no bin/ at all (observed on the worker, 2026-08-10:
// installs/aqua-mikefarah-yq/4.53.3/yq and the same shape for fd). exe, when
// set, is materialized inside the resulting PATH entry so a test can invoke the
// tool for real through the fake transport.
type storeLayout struct {
	rel    string
	hasBin bool
	exe    string
}

// defaultStoreLayout is the mise-style layout every identity gets unless a test
// declares otherwise.
var defaultStoreLayout = storeLayout{rel: "installs/tool/1.0", hasBin: true}

func (w *fakeWorker) layoutFor(miseKey string) storeLayout {
	if l, ok := w.layouts[miseKey]; ok {
		return l
	}
	return defaultStoreLayout
}

// materialize creates the identity's install tree and returns the single PATH
// entry that identity is expected to contribute.
func (w *fakeWorker) materialize(digest string, l storeLayout) string {
	w.t.Helper()
	root, err := w.layout.ToolPath(digest)
	if err != nil {
		w.t.Fatalf("tool path for %s: %v", digest, err)
	}
	entry := filepath.Join(root, filepath.FromSlash(l.rel))
	if l.hasBin {
		entry = filepath.Join(entry, "bin")
	}
	if err := os.MkdirAll(entry, 0o700); err != nil {
		w.t.Fatalf("create install tree: %v", err)
	}
	if l.exe != "" {
		body := "#!/bin/sh\nprintf '%s ran\\n' " + l.exe + "\n"
		if err := os.WriteFile(filepath.Join(entry, l.exe), []byte(body), 0o700); err != nil { // #nosec G306 -- the fixture tool must be executable by the test's own user.
			w.t.Fatalf("install fixture tool %s: %v", l.exe, err)
		}
	}
	return entry
}

// pathEntries returns the PATH entries the fixture materialized, in the order
// the identities converged.
func (w *fakeWorker) pathEntries() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.entries)
}

// converge performs the cold handshake exactly as the production script does:
// consume the generated configuration, report the install location, ask the
// client to author a receipt, then publish whatever it returns.
func (w *fakeWorker) converge(op worker.Op) (int, error) {
	digest := op.Argv[9]
	// Argv positions mirror worker.ConvergeArgv: the digest is element 9 and the
	// identity's mise key element 14.
	layout := w.layoutFor(op.Argv[14])
	reader := newLineReader(op.Stdin)
	if _, err := reader.line(); err != nil {
		return 7, nil // statusProtocol
	}
	w.materialize(digest, layout)
	toolRoot, err := w.layout.ToolPath(digest)
	if err != nil {
		w.t.Fatalf("tool path for contribution %s: %v", digest, err)
	}
	// The fake publishes the same fixed final address as protocol v2. Reporting
	// mise's resolved install path here would mint a receipt production refuses
	// and make lifecycle tests fail before reaching the behavior they exercise.
	const contribution = ".rexec-contribution"
	if err := os.Symlink(filepath.FromSlash(layout.rel), filepath.Join(toolRoot, contribution)); err != nil {
		w.t.Fatalf("publish fake contribution for %s: %v", digest, err)
	}
	entry := filepath.Join(toolRoot, contribution)
	if layout.hasBin {
		entry = filepath.Join(entry, "bin")
	}
	rel := base64.StdEncoding.EncodeToString([]byte(contribution))
	writef(op.Stdout, "rexec-install %s %t\n", rel, layout.hasBin)
	writef(op.Stdout, "rexec-ready %s\n", digest)

	payload, err := reader.line()
	if err != nil {
		return 7, nil
	}
	if payload == "ABORT" {
		return 8, nil // statusAborted
	}
	w.mu.Lock()
	w.receipts[digest] = payload
	w.installs++
	w.entries = append(w.entries, entry)
	w.mu.Unlock()
	writef(op.Stdout, "rexec-status installed\n")
	writef(op.Stdout, "rexec-receipt %s %s\n", digest, payload)
	return 0, nil
}

func (w *fakeWorker) coldInstalls() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.installs
}

func (w *fakeWorker) sawOp(name string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Contains(w.ops, name)
}

// writef writes one protocol line. A failed write means the client already
// abandoned the operation, which the exit status this fixture returns already
// reports, so nothing here can act on the error.
func writef(w io.Writer, format string, a ...any) {
	_, _ = fmt.Fprintf(w, format, a...)
}

// lineReader reads the newline-delimited protocol requests one at a time.
// bufio.Scanner cannot be used across the handshake because it reads ahead,
// which would consume the receipt line before it was written.
type lineReader struct{ r io.Reader }

func newLineReader(r io.Reader) *lineReader { return &lineReader{r: r} }

func (l *lineReader) line() (string, error) {
	if l.r == nil {
		return "", io.EOF
	}
	var b strings.Builder
	buf := make([]byte, 1)
	for {
		n, err := l.r.Read(buf)
		if n == 1 {
			if buf[0] == '\n' {
				return b.String(), nil
			}
			b.WriteByte(buf[0])
			continue
		}
		if err != nil {
			if b.Len() > 0 {
				return b.String(), nil
			}
			return "", err
		}
	}
}

// canary installs a sentinel executable that appends to a marker file whenever
// it is executed, and returns a function reporting whether it ever ran.
//
// It is the local-start negative control: FR-006 makes "zero local starts"
// observable, and the only way to observe it is to make an execution leave
// evidence behind. The sentinel is reachable on PATH, so any code path that
// decided to run the requested command locally would find it.
func canary(t *testing.T, p *inproc) (name string, started func() bool) {
	t.Helper()
	marker := filepath.Join(t.TempDir(), "canary-started")
	p.script(t, "rexec-local-canary", "#!/bin/sh\nprintf 'started\\n' >> "+marker+"\n")
	return "rexec-local-canary", func() bool {
		_, err := os.Stat(marker)
		return err == nil
	}
}

// ---- lifecycle: success path ----

func TestRemoteRunCompletesTheLifecycle(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "\n[tools]\ngo = \"1.26.5\"\n")
	w := installFakeWorker(t)

	if code := run([]string{"--", "sh", "-c", "echo streamed; exit 7"}); code != 7 {
		t.Fatalf("exit status = %d, want the command's 7", code)
	}
	stdout, _ := p.output()
	if !strings.Contains(stdout, "streamed") {
		t.Errorf("stdout = %q, want the command's streamed output", stdout)
	}
	for _, op := range []string{"compatibility", "warm", "converge"} {
		if !w.sawOp(op) {
			t.Errorf("protocol op %q never ran; ops = %v", op, w.ops)
		}
	}
	if !strings.Contains(p.rsyncCommands(t), "--delete") {
		t.Errorf("the workspace was not synchronized: %q", p.rsyncCommands(t))
	}
	if !strings.Contains(p.sshCommands(t), "exit 7") {
		t.Errorf("the command never reached the transport: %q", p.sshCommands(t))
	}

	rec := onlyRecord(t, p)
	if rec.Outcome != string(reasonCommandExit) || rec.ExitCode != 7 {
		t.Errorf("record = %+v, want a command_exit outcome with status 7", rec)
	}
	if rec.RemoteExecution != "started" || rec.CommandExitCode == nil || *rec.CommandExitCode != 7 {
		t.Errorf("record = %+v, want an observed remote completion", rec)
	}
}

// The command runs under the converged tools' PATH, and the worker-reported
// roots are what the [env] placeholders expand to.
func TestRemoteRunActivatesTheConvergedEnvironment(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "\n[tools]\ngo = \"1.26.5\"\n\n[env]\nCACHE = \"{remote_cache}/uv\"\nSTATE = \"{remote_state}\"\n")
	w := installFakeWorker(t)

	code := run([]string{"--jobs", "3", "--env", "FORWARDED=yes", "--",
		"sh", "-c", `printf '%s|%s|%s|%s\n' "$REXEC_JOBS" "$FORWARDED" "$CACHE" "$PATH"`})
	if code != 0 {
		t.Fatalf("exit status = %d, want 0", code)
	}
	stdout, _ := p.output()
	if !strings.Contains(stdout, "3|yes|") {
		t.Errorf("stdout = %q, want the job count and forwarded value", stdout)
	}
	if !strings.Contains(stdout, w.layout.Cache+"/uv") {
		t.Errorf("stdout = %q, want the worker-reported cache root expanded", stdout)
	}
	if !strings.Contains(stdout, filepath.Join(w.layout.Tools)) {
		t.Errorf("stdout = %q, want the converged tool bin directory on PATH", stdout)
	}
}

// The github-backed declaration the binless-layout tests converge, modelled on
// the fd install observed on the worker. A declared checksum resolves it to the
// declared_checksum mechanism, so the fixture publishes its receipt without
// having to emit verification evidence.
const (
	binlessToolConfig  = "\"github:sharkdp/fd\" = { version = \"10.2.0\", checksum = \"sha256:" + binlessChecksumHex + "\" }\n"
	binlessToolMiseKey = "github:sharkdp/fd"
	binlessChecksumHex = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
)

// Every converged receipt contributes exactly one PATH entry, whichever store
// layout it recorded — the bin directory when the receipt records has_bin, the
// install directory itself otherwise.
//
// This pins the worker regression: yq and fd converged and were receipted, the
// run reported one activated tool, and both remained unusable because
// activation kept only bin paths.
func TestActivationCoversEveryReceiptLayout(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "\n[tools]\ngo = \"1.26.5\"\n"+binlessToolConfig)
	w := installFakeWorker(t)
	w.layouts = map[string]storeLayout{
		binlessToolMiseKey: {rel: "installs/github-sharkdp-fd/10.2.0", exe: "fd"},
	}

	if code := run([]string{"--shell", `printf '%s\n' "$PATH"`}); code != 0 {
		t.Fatalf("exit status = %d, want 0", code)
	}
	stdout, _ := p.output()
	remotePath, _, _ := strings.Cut(strings.TrimSpace(stdout), "\n")

	want := w.pathEntries()
	if len(want) != 2 {
		t.Fatalf("the fixture converged %d identities, want 2: %v", len(want), want)
	}
	// The whole prepended prefix is compared, not just membership: it proves
	// both that no receipt was dropped and that the entries keep the result's
	// deterministic order.
	if prefix := strings.Join(want, ":") + ":"; !strings.HasPrefix(remotePath, prefix) {
		t.Errorf("remote PATH = %q, want it to start with %q", remotePath, prefix)
	}
}

// A tool whose executable sits at the install root is invocable in the
// activated environment, end to end through the transport.
func TestBinlessToolIsInvocableRemotely(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "\n[tools]\n"+binlessToolConfig)
	w := installFakeWorker(t)
	w.layouts = map[string]storeLayout{
		// The name is deliberately not a real command: nothing on the developer's
		// PATH can answer for it, so only activation can make the run succeed.
		binlessToolMiseKey: {rel: "installs/github-sharkdp-fd/10.2.0", exe: "rexec-binless-fixture"},
	}

	if code := run([]string{"--", "rexec-binless-fixture"}); code != 0 {
		_, stderr := p.output()
		t.Fatalf("exit status = %d, want 0 (stderr %q)", code, stderr)
	}
	stdout, _ := p.output()
	if !strings.Contains(stdout, "rexec-binless-fixture ran") {
		t.Errorf("stdout = %q, want the binless tool's own output", stdout)
	}
}

// NFR-006: a repeated unchanged invocation reuses published receipts and
// installs nothing.
func TestWarmInvocationReinstallsNothing(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "\n[tools]\ngo = \"1.26.5\"\n")
	w := installFakeWorker(t)

	if code := run([]string{"--", "true"}); code != 0 {
		t.Fatalf("cold run exit status = %d, want 0", code)
	}
	if got := w.coldInstalls(); got != 1 {
		t.Fatalf("cold installs = %d, want 1", got)
	}
	if code := run([]string{"--", "true"}); code != 0 {
		t.Fatalf("warm run exit status = %d, want 0", code)
	}
	if got := w.coldInstalls(); got != 1 {
		t.Errorf("cold installs after the warm run = %d, want the receipt reused", got)
	}

	records := readHistory(t, p)
	if len(records) != 2 {
		t.Fatalf("history holds %d records, want 2", len(records))
	}
	if records[0].ToolsInstalled != 1 || records[0].ToolsWarm != 0 {
		t.Errorf("cold record = %+v, want one installed tool", records[0])
	}
	if records[1].ToolsInstalled != 0 || records[1].ToolsWarm != 1 {
		t.Errorf("warm record = %+v, want one reused tool and no install", records[1])
	}
}

// ---- local-start canary across every fault class ----

func TestNoFaultEverStartsTheCommandLocally(t *testing.T) {
	for _, tc := range []struct {
		name       string
		args       []string
		wantStatus int
		wantReason outcomeReason
		arrange    func(t *testing.T, p *inproc, w *fakeWorker)
	}{
		{
			name:       "removed local flag",
			args:       []string{"--local"},
			wantStatus: statusUsage,
		},
		{
			name:       "removed remote-only flag",
			args:       []string{"--remote-only"},
			wantStatus: statusUsage,
		},
		{
			name:       "missing root configuration",
			wantStatus: statusClientOrCancelled,
			wantReason: reasonClientConfig,
			arrange: func(t *testing.T, p *inproc, _ *fakeWorker) {
				if err := os.Remove(filepath.Join(p.repo, config.RootFileName)); err != nil {
					t.Fatalf("remove root config: %v", err)
				}
			},
		},
		{
			name:       "unmigrated .rexecignore",
			wantStatus: statusClientOrCancelled,
			wantReason: reasonClientConfig,
			arrange: func(t *testing.T, p *inproc, _ *fakeWorker) {
				if err := os.WriteFile(filepath.Join(p.repo, config.IgnoreFileName), []byte("secrets/\n"), 0o600); err != nil {
					t.Fatalf("write .rexecignore: %v", err)
				}
			},
		},
		{
			name:       "incompatible worker baseline",
			wantStatus: statusWorkerUnavailable,
			wantReason: reasonWorkerUnavailable,
			arrange: func(_ *testing.T, _ *inproc, w *fakeWorker) {
				w.compatOverrides = map[string]string{"store_schema": "store-v0"}
			},
		},
		{
			name:       "worker channel lost during compatibility",
			wantStatus: statusWorkerUnavailable,
			wantReason: reasonWorkerUnavailable,
			arrange:    func(_ *testing.T, _ *inproc, w *fakeWorker) { w.failOp = "compatibility" },
		},
		{
			name:       "convergence cannot satisfy the declared environment",
			wantStatus: statusSetupUnsatisfied,
			wantReason: reasonSetupUnsatisfied,
			arrange:    func(_ *testing.T, _ *inproc, w *fakeWorker) { w.abortConverge = true },
		},
		{
			name:       "synchronization fails",
			wantStatus: statusSyncFailure,
			wantReason: reasonSyncFailure,
			arrange:    func(t *testing.T, _ *inproc, _ *fakeWorker) { t.Setenv("REXEC_TEST_RSYNC_EXIT", "12") },
		},
		{
			name:       "source tree never quiesces",
			wantStatus: statusSyncFailure,
			wantReason: reasonSyncFailure,
			arrange:    func(t *testing.T, _ *inproc, _ *fakeWorker) { t.Setenv("REXEC_TEST_RSYNC_CHURN", "1") },
		},
		{
			name:       "synchronization killed mid-flight",
			wantStatus: statusSyncFailure,
			wantReason: reasonSyncFailure,
			arrange:    func(t *testing.T, _ *inproc, _ *fakeWorker) { t.Setenv("REXEC_TEST_RSYNC_KILL", "1") },
		},
		{
			name:       "transport dies before wrapper go-ahead",
			wantStatus: statusWorkerUnavailable,
			wantReason: reasonWorkerUnavailable,
			arrange:    func(t *testing.T, _ *inproc, _ *fakeWorker) { t.Setenv("REXEC_TEST_SSH_KILL_MATCH", "cd *") },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newInproc(t)
			p.rootConfig(t, "\n[tools]\ngo = \"1.26.5\"\n")
			w := installFakeWorker(t)
			name, started := canary(t, p)
			if tc.arrange != nil {
				tc.arrange(t, p, w)
			}

			args := append(append([]string{}, tc.args...), "--", name)
			if code := run(args); code != tc.wantStatus {
				t.Errorf("exit status = %d, want %d", code, tc.wantStatus)
			}
			if started() {
				t.Fatal("the requested command was started despite a pre-command or transport fault")
			}
			if tc.wantReason == "" {
				return
			}
			rec := onlyRecord(t, p)
			if rec.Outcome != string(tc.wantReason) {
				t.Errorf("outcome = %q, want %q (record %+v)", rec.Outcome, tc.wantReason, rec)
			}
		})
	}
}

// A rejected command line must not reach the transport at all, which is the
// pre-transport half of FR-003.
func TestRemovedFlagsNeverReachTheWorker(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "")
	installFakeWorker(t)

	if code := run([]string{"--local", "--", "true"}); code != statusUsage {
		t.Errorf("exit status = %d, want %d", code, statusUsage)
	}
	_, stderr := p.output()
	if !strings.Contains(stderr, "removed in rexec v0.2") {
		t.Errorf("stderr = %q, want the removal guidance", stderr)
	}
	if got := p.sshCommands(t); got != "" {
		t.Errorf("a removed flag reached the transport: %q", got)
	}
}

// ---- stdin, streams and status ----

func TestStdinReachesTheCommandUnchanged(t *testing.T) {
	binary := make([]byte, 0, 70000)
	for i := range 70000 {
		binary = append(binary, byte(i%251))
	}
	for _, tc := range []struct {
		name  string
		args  []string
		input []byte
	}{
		{name: "small argv", args: []string{"--", "sh", "-c", "cat > stdin.out"}, input: []byte("hello\n")},
		// One unterminated byte is the case a wrapper that reads past its own
		// go-ahead line loses: the caller's first byte follows that newline
		// immediately, with nothing after it to hide the loss (FR-031 D-002).
		{name: "first byte after the preamble", args: []string{"--", "sh", "-c", "cat > stdin.out"}, input: []byte("x")},
		{name: "small shell", args: []string{"--shell", "cat > stdin.out"}, input: []byte("hello\n")},
		{name: "large argv", args: []string{"--", "sh", "-c", "cat > stdin.out"}, input: []byte(strings.Repeat("payload-", 40000))},
		{name: "binary shell", args: []string{"--shell", "cat > stdin.out"}, input: binary},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newInproc(t)
			p.rootConfig(t, "")
			w := installFakeWorker(t)
			feedStdin(t, tc.input)

			if code := run(tc.args); code != 0 {
				t.Fatalf("exit status = %d, want 0", code)
			}
			// The fake transport executes the remote command in the worker
			// worktree, so the bytes land there.
			got, err := os.ReadFile(filepath.Join(worktreeFor(w, t), "stdin.out")) // #nosec G304 -- test sandbox path.
			if err != nil {
				t.Fatalf("read forwarded stdin: %v", err)
			}
			if len(got) != len(tc.input) {
				t.Fatalf("forwarded %d bytes, want %d (truncation)", len(got), len(tc.input))
			}
			if string(got) != string(tc.input) {
				t.Error("forwarded stdin bytes differ from the input")
			}
		})
	}
}

// The process-group preamble the run wrapper writes ahead of the command must
// leave the caller's stdout holding exactly the command's own bytes (FR-010).
//
// The payload deliberately imitates the preamble and ends without a newline: the
// wrapper's line is already consumed by the time the command writes, so a
// command line that looks identical to it must still arrive intact, and the
// filter must never withhold a final unterminated line.
func TestCommandStdoutKeepsExactlyItsOwnBytes(t *testing.T) {
	payload := runGroupSentinel + "4242\nplain output, unterminated"
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{name: "argv", args: []string{"--", "printf", "%s", payload}, want: payload},
		{name: "shell", args: []string{"--shell", "printf '%s' '" + payload + "'"}, want: payload},
		{name: "silent", args: []string{"--", "true"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newInproc(t)
			p.rootConfig(t, "")
			installFakeWorker(t)

			if code := run(tc.args); code != 0 {
				t.Fatalf("exit status = %d, want 0", code)
			}
			stdout, _ := p.output()
			if stdout != tc.want {
				t.Errorf("stdout = %q, want exactly the command's %q", stdout, tc.want)
			}
		})
	}
}

// The run wrapper must keep the command's own exit status even when the shell
// that runs it is a process-group leader (IR-005, FR-010).
//
// That is the production position, not a corner case: sshd's session shell is a
// session leader, and dash execs the last command of the remote command string
// in place, so the wrapper's shell inherits leadership. setsid forks instead of
// exec'ing when it is already a group leader, and its parent then exits
// immediately — a wrapper that ran setsid last would report that parent's 0 for
// every command. Observed live on the worker before the fix:
// `rexec -- sh -c 'exit 7'` returned 0.
//
// `setsid sh -c '<one simple command>'` reproduces the position exactly, because
// a shell execs a lone simple command in -c form rather than forking for it.
func TestRunWrapperKeepsCommandStatusUnderASessionLeader(t *testing.T) {
	workspace := t.TempDir()
	scratch := filepath.Join(workspace, "scratch", "rexec-inv-1")
	stamp := filepath.Join(workspace, remote.WorkspaceStampName)
	f := stageWrapperFixture(t, workspace)
	wrapped := shell.QuoteCommand(groupedArgv([]string{"sh", "-c", `test -d "$TMPDIR"; printf 'out\n'; exit 7`}, scratch, stamp, f.hold))

	var out strings.Builder
	preamble := &groupPreamble{dst: &out}
	cmd := exec.Command("setsid", "sh", "-c", wrapped) // #nosec G204 -- the argv is built by the code under test.
	// The wrapper proves its hold before it runs anything, so every direct
	// launch supplies the two-line preamble the client would have sent.
	cmd.Stdin = f.preamble("")
	cmd.Stdout = preamble
	err := cmd.Run()
	if flushErr := preamble.flush(); flushErr != nil {
		t.Fatalf("flush: %v", flushErr)
	}

	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("wrapped command returned %v, want the command's own exit 7", err)
	}
	if exitErr.ExitCode() != 7 {
		t.Errorf("exit status = %d, want the command's 7", exitErr.ExitCode())
	}
	if out.String() != "out\n" {
		t.Errorf("stdout = %q, want exactly %q", out.String(), "out\n")
	}
	if preamble.groupID() <= 1 {
		t.Errorf("reported process group = %d, want a real group", preamble.groupID())
	}
	if _, err := os.Stat(scratch); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("scratch directory after groupedArgv(..., %q) = %v, want removed", scratch, err)
	}
}

// The requested command's status is returned unchanged even when it collides
// with a rexec failure status; the correlated reason is the discriminator
// (IR-005, EC-003).
func TestCollidingCommandStatusesPassThrough(t *testing.T) {
	for _, status := range []int{2, 3, 20, 21, 22, 23, 24, 25, 127} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			p := newInproc(t)
			p.rootConfig(t, "")
			installFakeWorker(t)

			if code := run([]string{"--", "sh", "-c", "exit " + strconv.Itoa(status)}); code != status {
				t.Errorf("exit status = %d, want the command's %d", code, status)
			}
			rec := onlyRecord(t, p)
			if rec.Outcome != string(reasonCommandExit) {
				t.Errorf("outcome = %q, want %q", rec.Outcome, reasonCommandExit)
			}
			if rec.FailureKind != "" {
				t.Errorf("failure_kind = %q, want it empty for a completed command", rec.FailureKind)
			}
		})
	}
}

// ---- cancellation ----

func TestPreCommandCancellationNeverStartsTheCommand(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "\n[tools]\ngo = \"1.26.5\"\n")
	w := installFakeWorker(t)
	name, started := canary(t, p)

	// The transaction stalls until the context is cancelled, which is the
	// cold-install wait ERR-008 requires to remain interruptible.
	w.blockConverge = make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(50 * time.Millisecond)
		cancel()
	}()

	code, err := cmdRunTarget(ctx, targetInvocation{argv: []string{name}})
	if code != statusClientOrCancelled {
		t.Errorf("exit status = %d, want %d", code, statusClientOrCancelled)
	}
	if err == nil {
		t.Fatal("a cancelled convergence reported no diagnostic")
	}
	if started() {
		t.Error("a cancelled pre-command phase started the requested command")
	}
	rec := onlyRecord(t, p)
	if rec.Outcome != string(reasonPreCommandCancelled) {
		t.Errorf("outcome = %q, want %q (record %+v)", rec.Outcome, reasonPreCommandCancelled, rec)
	}
}

// Once the command may have started, cancellation is completion-unknown: no
// pull, no retry, and the remote process group is terminated (ERR-009).
func TestCancellationAfterPossibleStartTerminatesTheProcessGroup(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "")
	installFakeWorker(t)

	testDir := t.TempDir()
	pidFile := filepath.Join(testDir, "grandchild.pid")
	tmpdirFile := filepath.Join(testDir, "tmpdir")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		waitForFile(pidFile)
		cancel()
	}()

	// The remote command forks a grandchild and waits: only a signal delivered
	// to the whole process group reaches it.
	expr := "sh -c 'printf %s \"$TMPDIR\" > " + tmpdirFile + "; sleep 30 & printf %s $! > " + pidFile + "; wait' "
	code, err := cmdRunTarget(ctx, targetInvocation{
		opts: targetOptions{shell: expr, shellSet: true, pull: []string{"dist"}},
	})
	if code != statusCompletionUnknown {
		t.Errorf("exit status = %d, want %d", code, statusCompletionUnknown)
	}
	if err == nil {
		t.Fatal("a cancelled command reported no diagnostic")
	}
	if got := retrievalTransfers(t, p); len(got) != 0 {
		t.Errorf("artifacts were pulled after an unknown completion: %q", got)
	}
	if pid := readPID(t, pidFile); pid > 0 && processAlive(pid) {
		t.Errorf("remote process %d survived cancellation; the process group was not terminated", pid)
	}
	// #nosec G304 -- tmpdirFile is created under this test's private t.TempDir.
	scratchBytes, readErr := os.ReadFile(tmpdirFile)
	if readErr != nil {
		t.Fatalf("read command TMPDIR: %v", readErr)
	}
	if scratch := string(scratchBytes); scratch == "" {
		t.Error("command TMPDIR is empty, want invocation-scoped scratch")
		// #nosec G703 -- scratch is rexec's own TMPDIR value, captured from the fake worker.
	} else if _, statErr := os.Stat(scratch); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("scratch directory after cancellation = %v, want removed", statErr)
	}
	rec := onlyRecord(t, p)
	if rec.Outcome != string(reasonCompletionUnknownCancelled) || rec.RemoteExecution != "possibly-started" {
		t.Errorf("record = %+v, want a completion-unknown cancellation", rec)
	}
}

// detachedSSH is the fake transport that mirrors OpenSSH without a PTY: the
// remote command runs in a session of its own, so killing this client — which
// is all that closing the channel does — never signals the command or anything
// it forked.
//
// The default fakeSSH cannot express that defect. It evaluates the remote
// command as an ordinary child, so it shares the local ssh process group and
// dies with it, which is precisely why the fixture proof of "the remote group is
// terminated" passed while `rexec -- sleep 300` left an orphan on worker
// (2026-08-10). Only a transport that refuses to relay the death can prove the
// client drives the kill itself.
const detachedSSH = `#!/bin/sh
set -u
for cmd; do :; done
printf '%s\n' "$cmd" >> "$REXEC_TEST_SSH_LOG"
# fd 3 carries this transport's own stdin into the background job, and the
# save is not decorative: POSIX redirects an asynchronous command's standard
# input to /dev/null before any explicit redirection, so a plain
# re-dup of fd 0 would only re-dup that /dev/null. Without the forward the run
# wrapper never receives the identity line of its stdin preamble, and every
# detached case would fail the handshake instead of reaching the execute phase.
# A real ssh forwards stdin to the remote command.
exec 3<&0
setsid sh -c 'eval "$1"' rexec-fake-sshd "$cmd" <&3 &
wait $!
`

// ERR-009 on a transport that does not relay the client's death: cancelling
// after the command may have started still has to terminate the remote command's
// process group, and the invocation still reports completion-unknown.
func TestPostStartCancellationTerminatesTheDetachedRemoteGroup(t *testing.T) {
	p := newInproc(t)
	p.script(t, "ssh", detachedSSH)
	p.rootConfig(t, "")
	installFakeWorker(t)

	pidFile := filepath.Join(t.TempDir(), "grandchild.pid")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		waitForFile(pidFile)
		cancel()
	}()

	// The grandchild is a separate process in the command's group that never
	// touches stdio, so nothing but a signal addressed to that group can end it.
	expr := "sh -c 'sleep 30 & printf %s $! > " + pidFile + "; wait' "
	code, err := cmdRunTarget(ctx, targetInvocation{
		opts: targetOptions{shell: expr, shellSet: true, pull: []string{"dist"}},
	})

	pid := readPID(t, pidFile)
	if pid == 0 {
		t.Fatal("the remote command never reported its grandchild; the fixture did not reach the execute phase")
	}
	// Reaping the leak matters even when the assertion below fails: a surviving
	// `sleep 30` outlives the whole test binary otherwise.
	t.Cleanup(func() {
		_ = syscall.Kill(pid, syscall.SIGKILL)
	})

	if processAlive(pid) {
		t.Errorf("remote process %d survived cancellation; the client never terminated the remote command group", pid)
	}
	if code != statusCompletionUnknown {
		t.Errorf("exit status = %d, want %d", code, statusCompletionUnknown)
	}
	if err == nil {
		t.Fatal("a cancelled command reported no diagnostic")
	}
	if got := retrievalTransfers(t, p); len(got) != 0 {
		t.Errorf("artifacts were pulled after an unknown completion: %q", got)
	}
	rec := onlyRecord(t, p)
	if rec.Outcome != string(reasonCompletionUnknownCancelled) || rec.RemoteExecution != "possibly-started" {
		t.Errorf("record = %+v, want a completion-unknown cancellation", rec)
	}
}

// ---- transport, SSH options and synchronization ----

// IR-004: the effective schema-1 SSH options reach direct SSH and both rsync
// directions. Their absence on any one of the three is the negative control.
func TestEffectiveSSHOptionsReachEveryTransport(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "\n[sync]\nexclude = [\"custom/\"]\n")
	installFakeWorker(t)

	if code := run([]string{"--pull", "reports/cov.xml", "--", "sh", "-c", "mkdir -p reports; : > reports/cov.xml"}); code != 0 {
		t.Fatalf("exit status = %d, want 0", code)
	}

	sshArgv := p.sshArgvs(t)
	for _, want := range []string{"BatchMode=yes", "ConnectTimeout=1", "ServerAliveInterval=15", "ServerAliveCountMax=3"} {
		if !strings.Contains(sshArgv, want) {
			t.Errorf("ssh argv = %q, want %q", sshArgv, want)
		}
	}

	var pushes, pulls int
	for line := range strings.SplitSeq(strings.TrimSpace(p.rsyncCommands(t)), "\n") {
		if line == "" {
			continue
		}
		if !strings.Contains(line, "--rsh=ssh ") {
			t.Errorf("rsync argv %q carries no remote shell", line)
			continue
		}
		for _, want := range []string{"BatchMode=yes", "ConnectTimeout=1", "ServerAliveInterval=15", "ServerAliveCountMax=3"} {
			if !strings.Contains(line, want) {
				t.Errorf("rsync argv %q is missing SSH option %q", line, want)
			}
		}
		if strings.Contains(line, "--delete") {
			pushes++
		} else {
			pulls++
		}
	}
	if pushes == 0 || pulls == 0 {
		t.Errorf("rsync log covered %d push(es) and %d pull(s); want both directions", pushes, pulls)
	}
}

// FR-008: the mandatory exclusions can never be dropped, both record files stay
// out of the mirror, and `[sync].exclude` is the only configured authority.
func TestSynchronizationExclusionsAreMandatoryAndOrdered(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "\n[sync]\nexclude = [\"custom/\"]\n")
	installFakeWorker(t)

	if code := run([]string{"--", "true"}); code != 0 {
		t.Fatalf("exit status = %d, want 0", code)
	}
	push := ""
	for line := range strings.SplitSeq(strings.TrimSpace(p.rsyncCommands(t)), "\n") {
		if strings.Contains(line, "--delete") {
			push = line
			break
		}
	}
	if push == "" {
		t.Fatal("no rsync push was recorded")
	}
	// The trailing space anchors the match to the whole argument: the rule is
	// the slash-less ".git", so a bare prefix search would also accept a future
	// ".gitattributes" exclusion sitting in its place.
	//
	// The rules are `--filter=-p PATTERN`, not `--exclude=`: an ordinary
	// exclude also protects matching mirror content from --delete, which is
	// what left orphan directories on the worker forever (issues #10, #11).
	gitAt := strings.Index(push, "--filter=-p .git ")
	recAt := strings.Index(push, "--filter=-p .rexec/")
	customAt := strings.Index(push, "--filter=-p custom/")
	if gitAt < 0 || recAt < 0 || customAt < 0 {
		t.Fatalf("push argv %q is missing a required exclusion", push)
	}
	if gitAt >= recAt || recAt >= customAt {
		t.Errorf("push argv %q does not apply mandatory rules before configured ones", push)
	}
	if !strings.Contains(push, "--delete-delay") {
		t.Errorf("push argv %q does not propagate local deletions", push)
	}
}

// addNestedWorktree registers a linked git worktree at rel under the sandbox
// repository and returns rel.
//
// The empty commit is not incidental: `git worktree add` needs a commit to
// check out, and a repository with no HEAD reports no linked worktrees at all,
// so the discovery this fixture exists to exercise would silently find nothing.
// The identity is supplied through the environment because the sandbox HOME
// holds no git configuration.
func (p *inproc) addNestedWorktree(t *testing.T, rel string) string {
	t.Helper()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", p.repo}, args...)...) // #nosec G204 -- fixed arguments over the test's own temporary repository.
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=rexec test", "GIT_AUTHOR_EMAIL=test@invalid",
			"GIT_COMMITTER_NAME=rexec test", "GIT_COMMITTER_EMAIL=test@invalid")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	git("commit", "--allow-empty", "--quiet", "-m", "base")
	git("worktree", "add", "--detach", "--quiet", filepath.Join(p.repo, rel), "HEAD")
	return rel
}

// Issues #9/#10/#11: the mirror-repair hook must be wired on every path that
// synchronizes, not just on `rexec run`. With sync.Syncer.RemoveRemote left nil
// the purge is silently skipped, so a sibling checkout already on the worker
// survives every future run — the defect this asserts against. The nested
// worktree's removal reaching the transport is the observable proof, because
// nothing else in the pipeline issues a removal.
func TestMirrorRemovalIsWiredForRunAndSync(t *testing.T) {
	const nested = ".claude/worktrees/leg-a"

	for _, tc := range []struct {
		name string
		args []string
	}{
		{name: "run", args: []string{"--", "true"}},
		{name: "sync", args: []string{"sync"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newInproc(t)
			p.rootConfig(t, "")
			w := installFakeWorker(t)
			workerDirs(t, w)
			p.addNestedWorktree(t, nested)

			if code := run(tc.args); code != 0 {
				stdout, stderr := p.output()
				t.Fatalf("exit status = %d, want 0\nstdout: %s\nstderr: %s", code, stdout, stderr)
			}

			// The removal is one remote command whose script spans several
			// lines, and the harness logs it line by line, so the assertion is
			// over the whole log rather than a single line. The target is
			// matched as the absolute path under this workspace's mirror: the
			// bare relative path also appears in the transfer's filter rules,
			// and only the joined form proves the removal was rooted where the
			// Syncer says it is.
			ssh := p.sshCommands(t)
			if !strings.Contains(ssh, "rm -rf") {
				t.Fatalf("no mirror removal reached the transport; ssh log = %q", ssh)
			}
			target := filepath.Join(worktreeFor(w, t), nested)
			if !strings.Contains(ssh, target) {
				t.Errorf("ssh log %q does not name the nested worktree %q for removal", ssh, target)
			}
		})
	}
}

// FR-009: a nested invocation runs in the worker directory matching the
// caller's own position under the repository root.
func TestNestedWorkingDirectoryIsPreserved(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "")
	w := installFakeWorker(t)
	nested := filepath.Join(p.repo, "packages", "api")
	if err := os.MkdirAll(nested, 0o750); err != nil {
		t.Fatalf("create nested directory: %v", err)
	}
	t.Chdir(nested)
	// The fake rsync transfers nothing, so the mirror subdirectory a real
	// transfer would have created is seeded here; the assertion is about which
	// remote directory the command runs in, not about rsync.
	remoteNested := filepath.Join(worktreeFor(w, t), "packages", "api")
	if err := os.MkdirAll(remoteNested, 0o750); err != nil {
		t.Fatalf("seed remote nested directory: %v", err)
	}

	if code := run([]string{"--", "true"}); code != 0 {
		_, stderr := p.output()
		t.Fatalf("exit status = %d, want 0 (stderr: %s)", code, stderr)
	}
	want := "cd " + remoteNested
	if !strings.Contains(p.sshCommands(t), want) {
		t.Errorf("remote commands = %q, want %q", p.sshCommands(t), want)
	}
}

// ---- artifact pull ----

func TestArtifactRetrieval(t *testing.T) {
	for _, tc := range []struct {
		name        string
		pullExit    string
		command     string
		wantCode    int
		wantOutcome outcomeReason
		wantPull    outcomeReason
	}{
		{
			name:        "successful pull keeps the command status",
			pullExit:    "0",
			command:     "mkdir -p reports; : > reports/cov.xml",
			wantCode:    0,
			wantOutcome: reasonCommandExit,
		},
		{
			name:        "failed pull after a successful command",
			pullExit:    "5",
			command:     "mkdir -p reports; : > reports/cov.xml",
			wantCode:    statusPullOnly,
			wantOutcome: reasonPullFailure,
			wantPull:    reasonPullFailure,
		},
		{
			name:        "failed pull after a failed command keeps the command status",
			pullExit:    "5",
			command:     "mkdir -p reports; : > reports/cov.xml; exit 4",
			wantCode:    4,
			wantOutcome: reasonCommandExit,
			wantPull:    reasonPullFailure,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newInproc(t)
			p.rootConfig(t, "")
			installFakeWorker(t)
			t.Setenv("REXEC_TEST_RSYNC_PULL_EXIT", tc.pullExit)

			// A partial artifact written before the failure must survive: FR-013
			// forbids rexec from deleting bytes it already placed locally.
			partial := filepath.Join(p.repo, "reports", "cov.xml")
			if err := os.MkdirAll(filepath.Dir(partial), 0o750); err != nil {
				t.Fatalf("seed partial artifact: %v", err)
			}
			if err := os.WriteFile(partial, []byte("partial"), 0o600); err != nil {
				t.Fatalf("seed partial artifact: %v", err)
			}

			code := run([]string{"--pull", "reports/cov.xml", "--", "sh", "-c", tc.command})
			if code != tc.wantCode {
				t.Errorf("exit status = %d, want %d", code, tc.wantCode)
			}
			if _, err := os.Stat(partial); err != nil {
				t.Errorf("a partially retrieved artifact was removed: %v", err)
			}
			rec := onlyRecord(t, p)
			if rec.Outcome != string(tc.wantOutcome) {
				t.Errorf("outcome = %q, want %q", rec.Outcome, tc.wantOutcome)
			}
			if rec.PullOutcome != string(tc.wantPull) {
				t.Errorf("pull_outcome = %q, want %q", rec.PullOutcome, tc.wantPull)
			}
		})
	}
}

// A traversing artifact is rejected before it can reach rsync (FR-012).
func TestPullEscapeIsRejectedBeforeTransfer(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "")
	installFakeWorker(t)

	if code := run([]string{"--pull", "../escape", "--", "true"}); code != exitUsage {
		t.Errorf("exit status = %d, want %d", code, exitUsage)
	}
	if got := p.rsyncCommands(t); got != "" {
		t.Errorf("a traversing --pull reached rsync: %q", got)
	}
}

// retrievalTransfers returns the logged rsync invocations that retrieved
// artifacts: those whose destination, the final operand, is local. Pushes and
// the Git-context materialization both write to HOST:PATH, so the destination
// tells the directions apart without depending on any artifact name — the
// shared retrieval transfer names only the canonical root in its argv.
func retrievalTransfers(t *testing.T, p *inproc) []string {
	t.Helper()
	var pulls []string
	for line := range strings.SplitSeq(strings.TrimSpace(p.rsyncCommands(t)), "\n") {
		fields := strings.Fields(line)
		if len(fields) > 0 && !strings.HasPrefix(fields[len(fields)-1], fakeHost+":") {
			pulls = append(pulls, line)
		}
	}
	return pulls
}

// PV-T7-001 end to end (spec FR-041): run resolves every --pull path in one
// batched worker session — never the single-path resolver or type probe — and
// retrieves the direct paths in one shared rsync plus one per-path transfer
// per renamed symlink, so retrieval costs two sessions at N = 1, 5, and 25.
func TestPullBatchedRetrievalSessions(t *testing.T) {
	for _, tc := range []struct{ direct, aliased int }{{1, 0}, {5, 0}, {25, 0}, {5, 2}} {
		t.Run(fmt.Sprintf("direct=%d/aliased=%d", tc.direct, tc.aliased), func(t *testing.T) {
			p := newInproc(t)
			p.rootConfig(t, "")
			installFakeWorker(t)

			script := "mkdir -p reports build"
			args := []string{}
			for i := range tc.direct {
				script += fmt.Sprintf("; : > reports/r%02d.txt", i)
				args = append(args, "--pull", fmt.Sprintf("reports/r%02d.txt", i))
			}
			for i := range tc.aliased {
				script += fmt.Sprintf("; : > build/v%02d.txt; ln -s build/v%02d.txt latest%02d", i, i, i)
				args = append(args, "--pull", fmt.Sprintf("latest%02d", i))
			}
			if code := run(append(args, "--", "sh", "-c", script)); code != 0 {
				t.Fatalf("exit status = %d, want 0", code)
			}

			var batched, single int
			for _, argv := range p.sessionArgvs(t) {
				switch {
				case strings.Contains(argv, "rexec-resolve-many"):
					batched++
				case strings.Contains(argv, "rexec-resolve "), strings.Contains(argv, "rexec-artifact-type"):
					single++
				}
			}
			if batched != 1 || single != 0 {
				t.Errorf("resolution sessions: batched = %d, single-path = %d; want 1 and 0", batched, single)
			}
			pulls := retrievalTransfers(t, p)
			var shared int
			for _, line := range pulls {
				if strings.Contains(line, "--files-from=-") {
					shared++
				}
			}
			if shared != 1 || len(pulls) != 1+tc.aliased {
				t.Errorf("retrieval transfers = %q; want one shared transfer plus %d per-path", pulls, tc.aliased)
			}
		})
	}
}

// ---- concurrency and jobs ----

func TestBusyWorkspaceFailsFastWithNoWait(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "")
	installFakeWorker(t)
	holdTargetWorkspaceLock(t)

	if code := run([]string{"--no-wait", "--", "true"}); code != statusClientOrCancelled {
		t.Errorf("exit status = %d, want %d", code, statusClientOrCancelled)
	}
	_, stderr := p.output()
	if !strings.Contains(stderr, "is busy") {
		t.Errorf("stderr = %q, want the busy-workspace diagnostic", stderr)
	}
	rec := onlyRecord(t, p)
	if rec.Phase != phaseLock || rec.Outcome != string(reasonClientConfig) || rec.LockWaitMS < 0 {
		t.Errorf("lock failure record = %+v, want actionable exit-21 evidence", rec)
	}
}

// holdTargetWorkspaceLock takes the run lifecycle's workspace lock for the rest
// of the test, so the invocation under test observes a busy workspace. flock is
// held per open file description, so a second acquisition from this same
// process is refused exactly as another process's would be.
//
// It returns the holder and the lock path for tests that release the lock early
// to exercise the waiting path; Release is idempotent, so the cleanup below
// stays correct after such a release.
func holdTargetWorkspaceLock(t *testing.T) (*lock.Lock, string) {
	t.Helper()

	rc, err := newRunContext()
	if err != nil {
		t.Fatalf("newRunContext: %v", err)
	}
	path, err := rc.lockPath()
	if err != nil {
		t.Fatalf("lockPath: %v", err)
	}
	// Acquired the way a real invocation does, holder record and all, so the
	// waiter under test sees a named holder rather than the unattributed
	// fallback wording.
	holder := lock.NewHolder("held-by-test", "run", "argv", []string{"sleep", "<1 arguments redacted>"})
	held, err := lock.AcquireNotify(context.Background(), path, false, holder, nil)
	if err != nil {
		t.Fatalf("acquire workspace lock: %v", err)
	}
	t.Cleanup(func() {
		if err := held.Release(); err != nil {
			t.Errorf("release workspace lock: %v", err)
		}
	})
	return held, path
}

// Finding 1 of the 2026-08-26 fleet review: a queued invocation used to wait in
// complete silence, which under `timeout` is indistinguishable from a hung
// command. The notice must appear once, on the contended path only.
func TestWaitingForTheWorkspaceLockAnnouncesItselfOnce(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "")
	installFakeWorker(t)
	held, lockFile := holdTargetWorkspaceLock(t)

	// The lock is released only after the invocation is already polling, so
	// the notice is proven on the genuinely contended path rather than by an
	// acquisition that never had to wait.
	go func() {
		time.Sleep(200 * time.Millisecond)
		_ = held.Release()
	}()

	if code := run([]string{"--", "true"}); code != 0 {
		_, stderr := p.output()
		t.Fatalf("exit status = %d, want 0 (stderr: %s)", code, stderr)
	}
	_, stderr := p.output()
	prefix := fmt.Sprintf("rexec: waiting for the workspace lock %s held by ", lockFile)
	if got := strings.Count(stderr, prefix); got != 1 {
		t.Errorf("stderr contained the lock-wait notice %d time(s), want exactly 1: %q", got, stderr)
	}
	// Review recommendation 12: the notice is only actionable if it names the
	// holder, which is what tells a queued caller whether to keep waiting.
	if !strings.Contains(stderr, "held by invocation held-by-test since ") {
		t.Errorf("stderr = %q, want the holding invocation named", stderr)
	}
	if !strings.Contains(stderr, "--no-wait") {
		t.Errorf("stderr = %q, want the --no-wait alternative offered", stderr)
	}
}

// The counterpart to the notice: an uncontended acquisition stays silent, so
// ordinary runs gain no new output.
func TestUncontendedLockAcquisitionIsSilent(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "")
	installFakeWorker(t)

	if code := run([]string{"--", "true"}); code != 0 {
		t.Fatalf("exit status = %d, want 0", code)
	}
	if _, stderr := p.output(); strings.Contains(stderr, "waiting for the workspace lock") {
		t.Errorf("stderr = %q, want no lock-wait notice for an uncontended run", stderr)
	}
}

// FR-022: the notice belongs to the lock lifecycle, not to `rexec run`, so a
// queued `rexec sync` — which takes the same per-workspace lock through
// holdWorkspaceLock — must announce its wait too. Nothing else in the suite
// covers the manage.go acquisition site, so a notice deleted from there alone
// would still pass every other lock test.
func TestWaitingForTheWorkspaceLockIsAnnouncedBySync(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "")
	w := installFakeWorker(t)
	workerDirs(t, w)
	held, lockFile := holdTargetWorkspaceLock(t)

	// Released only after the sync invocation is already polling, so the
	// notice is proven on the genuinely contended path.
	go func() {
		time.Sleep(200 * time.Millisecond)
		_ = held.Release()
	}()

	if code := run([]string{"sync"}); code != 0 {
		stdout, stderr := p.output()
		t.Fatalf("exit status = %d, want 0\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}
	_, stderr := p.output()
	prefix := fmt.Sprintf("rexec: waiting for the workspace lock %s held by ", lockFile)
	if got := strings.Count(stderr, prefix); got != 1 {
		t.Errorf("stderr contained the lock-wait notice %d time(s), want exactly 1: %q", got, stderr)
	}
	if !strings.Contains(stderr, "held by invocation held-by-test since ") {
		t.Errorf("stderr = %q, want the holding invocation named", stderr)
	}
	if !strings.Contains(stderr, "--no-wait") {
		t.Errorf("stderr = %q, want the --no-wait alternative offered", stderr)
	}
}

// DR-005/NFR-004: the holder sidecar is the one persistent record written
// while a run is in flight, and it is world-readable beside the lock, so it is
// held to the same redaction bar as history.jsonl (TestRunLogsDoNotPersistSecretMarkers
// covers the after-the-fact records). The published bytes are read here from
// inside the running command itself, which is the only moment the sidecar
// describes this invocation rather than a leftover.
func TestLockHolderSidecarPublishedDuringARunCarriesNoSecretMarkers(t *testing.T) {
	const argSecret = "holder-marker-should-not-persist" // #nosec G101 -- synthetic redaction marker.

	p := newInproc(t)
	p.rootConfig(t, "")
	installFakeWorker(t)

	rc, err := newRunContext()
	if err != nil {
		t.Fatalf("newRunContext: %v", err)
	}
	lockFile, err := rc.lockPath()
	if err != nil {
		t.Fatalf("lockPath: %v", err)
	}
	capture := filepath.Join(t.TempDir(), "holder-during-run.json")

	// The marker travels as $0 of the requested command, so it is a caller
	// argument value on the very invocation whose sidecar is being copied; the
	// paths are passed as arguments rather than interpolated into the script
	// so no quoting accident can turn the copy into a no-op that trivially
	// passes.
	code := run([]string{"--", "sh", "-c", `cat "$1" > "$2"`, argSecret, lockFile + holderSidecarSuffix, capture})
	if code != 0 {
		_, stderr := p.output()
		t.Fatalf("exit status = %d, want 0 (stderr: %s)", code, stderr)
	}

	published, err := os.ReadFile(capture) // #nosec G304 -- the path is the test's own temporary file.
	if err != nil {
		t.Fatalf("read the sidecar captured during the run: %v", err)
	}
	var holder lock.Holder
	if err := json.Unmarshal(published, &holder); err != nil {
		t.Fatalf("the captured bytes are not a holder record (%q): %v", published, err)
	}
	if holder.InvocationID == "" || holder.Subcommand != "run" {
		t.Fatalf("captured holder = %+v, want the live run's own record", holder)
	}
	if strings.Contains(string(published), argSecret) {
		t.Errorf("the published holder sidecar retained the marker %q: %s", argSecret, published)
	}
	if want := []string{"sh", "-c", "<shell expression redacted>"}; !slices.Equal(holder.Argv, want) {
		t.Errorf("published holder argv = %q, want %q", holder.Argv, want)
	}
}

// holderSidecarSuffix mirrors internal/lock's unexported holderSuffix: the
// sidecar name is a published diagnostic contract, and this test reads it from
// outside the package. A rename there must be mirrored here or this test stops
// reading anything.
const holderSidecarSuffix = ".holder"

// FR-018: --jobs outranks [execution].jobs, which outranks the worker's
// reported CPUs; a worker that reports none leaves REXEC_JOBS unset.
func TestJobPrecedenceAndProbeDegradation(t *testing.T) {
	for _, tc := range []struct {
		name     string
		extra    string
		args     []string
		noCPUs   bool
		wantJobs string
	}{
		{name: "worker cpus", wantJobs: "8"},
		{name: "configured count", extra: "\n[execution]\njobs = 5\n", wantJobs: "5"},
		{name: "explicit flag wins", extra: "\n[execution]\njobs = 5\n", args: []string{"--jobs", "2"}, wantJobs: "2"},
		{name: "no usable worker cpu count", noCPUs: true, wantJobs: ""},
		{name: "explicit flag survives a degraded probe", noCPUs: true, args: []string{"--jobs", "4"}, wantJobs: "4"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newInproc(t)
			p.rootConfig(t, tc.extra)
			w := installFakeWorker(t)
			// The fake transport executes remote commands as local children, so
			// they inherit this process's environment; clearing REXEC_JOBS keeps
			// an outer rexec invocation from answering for the worker.
			t.Setenv("REXEC_JOBS", "")
			if tc.noCPUs {
				w.compatOverrides = map[string]string{"cpu_online": "0", "cpu_affinity": "0", "cpu_quota": "0"}
			}

			args := append(append([]string{}, tc.args...), "--", "sh", "-c", `printf 'jobs=[%s]\n' "$REXEC_JOBS"`)
			if code := run(args); code != 0 {
				t.Fatalf("exit status = %d, want 0", code)
			}
			stdout, _ := p.output()
			if want := "jobs=[" + tc.wantJobs + "]"; !strings.Contains(stdout, want) {
				t.Errorf("stdout = %q, want %q", stdout, want)
			}
		})
	}
}

// A cgroup quota narrower than the online count is a hard ceiling.
func TestWorkerCPUCeilingIsTheNarrowestSource(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		given worker.Compatibility
		want  int
	}{
		{name: "online only", given: worker.Compatibility{CPUOnline: 16}, want: 16},
		{name: "affinity narrows", given: worker.Compatibility{CPUOnline: 16, CPUAffinity: 4}, want: 4},
		{name: "quota narrows", given: worker.Compatibility{CPUOnline: 16, CPUAffinity: 16, CPUQuota: 2}, want: 2},
		{name: "nothing positive", given: worker.Compatibility{}, want: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := effectiveWorkerCPUs(tc.given); got != tc.want {
				t.Errorf("effectiveWorkerCPUs(%+v) = %d, want %d", tc.given, got, tc.want)
			}
		})
	}
}

// A shell expression is never rewritten: rexec does not parse shell syntax, so
// it cannot know which command the expression will run.
func TestShellExpressionsAreNeverRewritten(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "")
	installFakeWorker(t)
	p.script(t, "pytest", "#!/bin/sh\nprintf 'pytest args: %s\\n' \"$*\"\n")

	if code := run([]string{"--jobs", "4", "--shell", "pytest tests"}); code != 0 {
		t.Fatalf("exit status = %d, want 0", code)
	}
	stdout, _ := p.output()
	if strings.Contains(stdout, "-n") {
		t.Errorf("stdout = %q, want the shell expression passed through unchanged", stdout)
	}
}

// Automatic parallelism for pytest depends on xdist being importable in the
// environment the pytest command would use (FR-018).
func TestPytestParallelismFollowsTheXdistProbe(t *testing.T) {
	for _, tc := range []struct {
		name       string
		hasXdist   bool
		wantInject bool
	}{
		{"xdist present", true, true},
		{"xdist absent", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newInproc(t)
			p.rootConfig(t, "")
			installFakeWorker(t)
			p.script(t, "pytest", xdistStubPytest(tc.hasXdist))

			if code := run([]string{"--jobs", "4", "--", "pytest", "tests"}); code != 0 {
				t.Fatalf("exit status = %d, want 0", code)
			}
			stdout, _ := p.output()
			if injected := strings.Contains(stdout, "pytest args: -n"); injected != tc.wantInject {
				t.Errorf("pytest invocation %q: injected -n = %v, want %v", stdout, injected, tc.wantInject)
			}
		})
	}
}

// xdistStubPytest is a pytest that answers the --help probe the way an
// installation with, or without, pytest-xdist would, and otherwise echoes the
// argv it was given so a test can see what rexec injected.
func xdistStubPytest(withXdist bool) string {
	help := ""
	if withXdist {
		help = `printf -- '  -n numprocesses, --numprocesses=numprocesses\n'`
	}
	return `#!/bin/sh
case "$1" in
-p)
	` + help + `
	exit 0
	;;
esac
printf 'pytest args: %s\n' "$*"
`
}

// ---- diagnostics ----

// Exit 127 passes through unchanged, augmented with a diagnostic that reports
// only what the status proves and points at the declared tool when the command
// named one.
//
// The forbidden strings pin the worker misreport: a shell expression that ran
// fine and exited 127 from an inner lookup was reported as `"sh" was not found`,
// which sent the operator after the one program that demonstrably existed.
func TestExit127IsReportedWithoutBlamingTheWrongProgram(t *testing.T) {
	for _, tc := range []struct {
		name       string
		extra      string
		args       []string
		shim       string
		wantAdvice bool
		forbidden  []string
	}{
		{
			name:      "undeclared tool",
			args:      []string{"--", "rexec-absent-tool"},
			shim:      "rexec-absent-tool",
			forbidden: []string{"was not found on"},
		},
		{
			name:       "declared tool",
			extra:      "\n[tools]\ngo = \"1.26.5\"\n",
			args:       []string{"--", "go"},
			shim:       "go",
			wantAdvice: true,
			forbidden:  []string{"was not found on"},
		},
		{
			name: "shell expression whose inner lookup failed",
			args: []string{"--shell", "rexec-absent-tool --version"},
			shim: "rexec-absent-tool",
			// The shell itself ran: naming it, in any phrasing, is the defect.
			forbidden: []string{`"sh"`, "was not found on"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newInproc(t)
			p.rootConfig(t, tc.extra)
			installFakeWorker(t)
			restrictCommand(t, p, tc.shim)

			if code := run(tc.args); code != exitCommandNotFound {
				t.Errorf("exit status = %d, want %d", code, exitCommandNotFound)
			}
			_, stderr := p.output()
			if !strings.Contains(stderr, "exited 127 on "+fakeHost) {
				t.Errorf("stderr = %q, want the exit-127 diagnostic", stderr)
			}
			for _, forbidden := range tc.forbidden {
				if strings.Contains(stderr, forbidden) {
					t.Errorf("stderr = %q, must not claim %q", stderr, forbidden)
				}
			}
			if advised := strings.Contains(stderr, "declared in [tools]"); advised != tc.wantAdvice {
				t.Errorf("stderr = %q: declared-tool advice = %v, want %v", stderr, advised, tc.wantAdvice)
			}
		})
	}
}

// ---- helpers ----

// onlyRecord returns the single history record the invocation left behind.
func onlyRecord(t *testing.T, p *inproc) runlog.Record {
	t.Helper()
	records := readHistory(t, p)
	if len(records) != 1 {
		t.Fatalf("history holds %d records, want 1: %+v", len(records), records)
	}
	return records[0]
}

// worktreeFor reports the worker mirror path this sandbox's workspace maps to.
func worktreeFor(w *fakeWorker, t *testing.T) string {
	t.Helper()
	rc, err := newRunContext()
	if err != nil {
		t.Fatalf("newRunContext: %v", err)
	}
	return filepath.Join(w.layout.Workspaces, rc.workspaceID, worktreeDirName)
}

// feedStdin points os.Stdin at a regular file holding data for the rest of the
// test. A file rather than a pipe keeps a large payload from deadlocking the
// test against its own writer.
func feedStdin(t *testing.T, data []byte) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "stdin")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write stdin fixture: %v", err)
	}
	f, err := os.Open(path) // #nosec G304 -- test sandbox path.
	if err != nil {
		t.Fatalf("open stdin fixture: %v", err)
	}
	t.Cleanup(func() { _ = f.Close() })
	setStdin(t, f)
}

// restrictCommand shadows one command name with a script that reports the
// shell's "command not found" status, so a tool present on the developer's
// machine cannot make the test pass for the wrong reason.
func restrictCommand(t *testing.T, p *inproc, name string) {
	t.Helper()
	p.script(t, name, "#!/bin/sh\nexit 127\n")
}

func waitForFile(path string) {
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if info, err := os.Stat(path); err == nil && info.Size() > 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func readPID(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path) // #nosec G304 -- test sandbox path.
	if err != nil {
		return 0
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		return 0
	}
	return pid
}

// processAlive reports whether pid still exists, retrying briefly because
// termination is asynchronous.
func processAlive(pid int) bool {
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, 0); err != nil {
			return false
		}
		time.Sleep(20 * time.Millisecond)
	}
	return true
}

// Production always drives convergence through internal/worker's SSH adapter;
// the test seam must not be able to hide a second transport implementation.
func TestProductionWorkerTransportIsTheSSHAdapter(t *testing.T) {
	t.Parallel()

	client := &remote.Client{Host: "worker"}
	transport, ok := newWorkerTransport(client).(worker.SSHTransport)
	if !ok {
		t.Fatalf("newWorkerTransport returned %T, want worker.SSHTransport", newWorkerTransport(client))
	}
	if transport.Runner != worker.ProtocolRunner(client) {
		t.Error("the SSH adapter does not carry the validated client")
	}
}

// The converged tools reach the command through a PATH prefix joined onto the
// worker's own PATH; an entry that would split into two directories is refused
// before command start rather than cleaned (NFR-001).
func TestActivatedArgv(t *testing.T) {
	t.Parallel()

	if got, err := activatedArgv(nil, []string{"make", "-j4"}); err != nil || len(got) != 2 {
		t.Errorf("activatedArgv(no tools) = (%q, %v), want the argv unchanged", got, err)
	}

	got, err := activatedArgv([]string{"/store/a/bin", "/store/b/bin"}, []string{"make", "-j4"})
	if err != nil {
		t.Fatalf("activatedArgv: %v", err)
	}
	want := []string{"sh", "-c", activationScript, "rexec-activate", "/store/a/bin:/store/b/bin", "make", "-j4"}
	if !slices.Equal(got, want) {
		t.Errorf("activatedArgv = %q, want %q", got, want)
	}

	for _, hostile := range []string{"/store/a:b/bin", "/store/a\nbin"} {
		if _, err := activatedArgv([]string{hostile}, []string{"make"}); err == nil {
			t.Errorf("activatedArgv accepted the unusable PATH entry %q", hostile)
		}
	}
}

// FR-007: the worker receives one contained path segment, and two repositories
// that sanitize to the same name still map to different mirrors because the
// identity hash survives.
func TestWorkerWorkspaceID(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		given string
		want  string
	}{
		{name: "already safe", given: "repo-0123456789ab", want: "repo-0123456789ab"},
		{name: "hostile characters", given: "my repo/../x-0123456789ab", want: "my-repo-..-x-0123456789ab"},
		{name: "leading punctuation", given: "..-abc", want: "abc"},
		{name: "empty", given: "", want: "workspace"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := workerWorkspaceID(tc.given); got != tc.want {
				t.Errorf("workerWorkspaceID(%q) = %q, want %q", tc.given, got, tc.want)
			}
		})
	}

	long := strings.Repeat("x", 200) + "-0123456789ab"
	got := workerWorkspaceID(long)
	if len(got) != maxWorkspaceSegment {
		t.Errorf("workerWorkspaceID(long) length = %d, want %d", len(got), maxWorkspaceSegment)
	}
	if !strings.HasSuffix(got, "-0123456789ab") {
		t.Errorf("workerWorkspaceID(long) = %q, want the collision-resistant suffix retained", got)
	}
}

// NFR-002: a transport failure once the command may have started produces
// exactly one execution attempt. A retry would risk duplicating side effects
// the worker has already had.
func TestTransportLossNeverRetriesTheCommand(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "")
	installFakeWorker(t)
	// A normal ssh exit 255 is deliberately ambiguous, even after the
	// wrapper's go-ahead. Rejecting the wrapper itself would be pre-start.
	if code := run([]string{"--", "sh", "-c", "exit 255"}); code != statusCompletionUnknown {
		t.Fatalf("exit status = %d, want %d", code, statusCompletionUnknown)
	}
	attempts := 0
	for line := range strings.SplitSeq(strings.TrimSpace(p.sshCommands(t)), "\n") {
		if strings.HasPrefix(line, "cd ") {
			attempts++
		}
	}
	if attempts != 1 {
		t.Errorf("the command reached the transport %d times, want exactly 1", attempts)
	}
	rec := onlyRecord(t, p)
	if rec.Outcome != string(reasonCompletionUnknown) || rec.RemoteExecution != "possibly-started" {
		t.Errorf("record = %+v, want a completion-unknown outcome", rec)
	}
}

// TestReportMissingToolShapes pins the wording of every exit-127 diagnostic
// shape.
//
// The `mustNot` column is the worker guard restated per shape: whatever rexec
// says about argv[0], it must never assert that argv[0] is the program that was
// missing, because a 127 can come from a lookup made several levels inside a
// program that ran perfectly well.
func TestReportMissingToolShapes(t *testing.T) {
	const worktree = "/w/ws/repo-abc/worktree"
	paths := runPaths{workspace: "/w/ws/repo-abc", worktree: worktree, workDir: worktree}

	probeAnswering := func(found bool) func(context.Context, string) (bool, error) {
		return func(context.Context, string) (bool, error) { return found, nil }
	}
	probeFailing := func(context.Context, string) (bool, error) {
		return false, errors.New("the probe exited 7")
	}

	for _, tc := range []struct {
		name      string
		tools     []config.Tool
		argv      []string
		shellMode bool
		probe     toolProbe
		want      []string
		mustNot   []string
	}{
		{
			name:  "mirror path present",
			argv:  []string{".tools/bin/golangci-lint"},
			probe: toolProbe{executable: probeAnswering(true)},
			want: []string{
				`rexec: checked ".tools/bin/golangci-lint": it names ` + worktree +
					`/.tools/bin/golangci-lint inside the mirrored worktree on ` + fakeHost +
					", where an executable file does exist, so the 127 came from a lookup the command made itself\n",
			},
			mustNot: []string{"was not found"},
		},
		{
			name:  "mirror path absent",
			argv:  []string{".tools/bin/golangci-lint"},
			probe: toolProbe{executable: probeAnswering(false)},
			want: []string{
				`rexec: checked ".tools/bin/golangci-lint": it names ` + worktree +
					`/.tools/bin/golangci-lint inside the mirrored worktree on ` + fakeHost +
					", where no executable file exists\n",
				"rexec: the mirror carries only what rexec synchronized from this checkout, so a repository-local build artifact has to be committed or produced on the worker\n",
			},
			mustNot: []string{"was not found"},
		},
		{
			name:  "mirror path unverifiable",
			argv:  []string{"./script"},
			probe: toolProbe{executable: probeFailing},
			want: []string{
				`rexec: checked "./script": it names ` + worktree + `/script inside the mirrored worktree on ` + fakeHost +
					", but rexec could not verify whether an executable file is there: the probe exited 7\n",
			},
			mustNot: []string{"was not found", "no executable file exists"},
		},
		{
			name:  "absolute path absent claims nothing about the mirror",
			argv:  []string{"/opt/tools/bin/shellcheck"},
			probe: toolProbe{executable: probeAnswering(false)},
			want: []string{
				`rexec: checked "/opt/tools/bin/shellcheck": it names the absolute worker path /opt/tools/bin/shellcheck on ` +
					fakeHost + ", where no executable file exists\n",
			},
			mustNot: []string{"mirror carries only"},
		},
		{
			name:  "relative path escaping the mirror gets no existence claim",
			argv:  []string{"../outside/bin/tool"},
			probe: toolProbe{executable: probeAnswering(false)},
			want: []string{
				`rexec: checked "../outside/bin/tool": it is a relative path that leaves the mirrored worktree on ` +
					fakeHost + ", so rexec cannot say what it resolves to there\n",
			},
			mustNot: []string{"no executable file exists"},
		},
		{
			name:  "bare name declared in tools",
			tools: []config.Tool{{Name: "go"}},
			argv:  []string{"go"},
			// A declared tool asks the worker nothing: a nil probe would panic
			// if this branch ever started probing.
			probe: toolProbe{},
			want: []string{
				"rexec: \"go\" is declared in [tools]; run `rexec doctor` to inspect the converged environment\n",
			},
			mustNot: []string{"was not found", "checked"},
		},
		{
			name:  "bare name undeclared and absent from the worker PATH",
			argv:  []string{"golangci-lint"},
			probe: toolProbe{onPath: probeAnswering(false)},
			want: []string{
				`rexec: checked "golangci-lint": no [tools] entry declares it and it is not on the worker's default PATH on ` +
					fakeHost + "; declaring it in [tools] is what makes a tool available to every rexec command\n",
			},
			mustNot: []string{"was not found"},
		},
		{
			name:  "bare name undeclared but on the worker PATH",
			argv:  []string{"jq"},
			probe: toolProbe{onPath: probeAnswering(true)},
			want: []string{
				`rexec: checked "jq": no [tools] entry declares it, though a program of that name is on the worker's default PATH on ` +
					fakeHost + "; an undeclared tool is whatever that worker happens to have, so declaring it in [tools] is what pins the version\n",
			},
			mustNot: []string{"was not found"},
		},
		{
			name:  "bare name undeclared with an unverifiable PATH",
			argv:  []string{"jq"},
			probe: toolProbe{onPath: probeFailing},
			want: []string{
				`rexec: checked "jq": no [tools] entry declares it, and rexec could not check the worker's default PATH on ` +
					fakeHost + ": the probe exited 7; declaring it in [tools] is what makes a tool available to every rexec command\n",
			},
			mustNot: []string{"is not on the worker's default PATH"},
		},
		{
			name:      "shell mode says nothing about argv[0]",
			argv:      []string{"sh", "-c", "golangci-lint run"},
			shellMode: true,
			probe:     toolProbe{},
			mustNot:   []string{`"sh"`, "checked", "[tools]"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			output := captureStdio(t)
			rc := &runContext{root: config.Root{
				Remote: config.RemoteSection{Host: fakeHost},
				Tools:  tc.tools,
			}}

			rc.reportMissingTool(context.Background(), tc.argv, tc.shellMode, paths, tc.probe)

			_, stderr := output()
			if !strings.Contains(stderr, "exited 127 on "+fakeHost) {
				t.Errorf("stderr = %q, want the exit-127 header", stderr)
			}
			for _, want := range tc.want {
				if !strings.Contains(stderr, want) {
					t.Errorf("stderr = %q, want it to contain %q", stderr, want)
				}
			}
			for _, forbidden := range tc.mustNot {
				if strings.Contains(stderr, forbidden) {
					t.Errorf("stderr = %q, must not contain %q", stderr, forbidden)
				}
			}
		})
	}
}

// The invocation scratch root lives on the workspace volume, never on the
// worker's /tmp. The worker's /tmp is a tmpfs, so scratch written there was
// charged to container memory and a runaway test suite OOM-killed the whole
// worker container on 2026-08-27 (GitHub #12). This pins the placement that
// makes the same runaway produce ENOSPC instead.
func TestWorkerPathsPlacesScratchInCompactNamespace(t *testing.T) {
	t.Parallel()

	paths, err := workerPaths(worker.Activation{WorkspaceDir: "/srv/rexec/workspaces/repo-abc", CacheDir: "/srv/rexec/cache"}, "sub", "/srv/rexec/s/0123456789/abcdef01")
	if err != nil {
		t.Fatalf("workerPaths: %v", err)
	}
	if want := "/srv/rexec/s/0123456789"; paths.scratch != want {
		t.Errorf("scratch = %q, want %q", paths.scratch, want)
	}
	if want := "abcdef01"; paths.scratchLeaf != want {
		t.Errorf("scratch leaf = %q, want %q", paths.scratchLeaf, want)
	}
	if strings.HasPrefix(paths.scratch, paths.workspace+"/") {
		t.Errorf("scratch %q remains under workspace %q", paths.scratch, paths.workspace)
	}
}

func TestCompactTMPDIRLeavesTheLinuxUnixSocketBudget(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skipf("Linux AF_UNIX pathname semantics required; GOOS=%s", runtime.GOOS)
	}
	l := worker.Layout{Scratch: testScratchRoot}
	tmpdir, err := l.ScratchPath("repo-socket-budget.pc", "invocation-socket-budget")
	if err != nil {
		t.Fatalf("ScratchPath(): %v", err)
	}
	if len(tmpdir) > 32 {
		t.Fatalf("TMPDIR length = %d, want at most 32 bytes (%q)", len(tmpdir), tmpdir)
	}
	t.Cleanup(func() { _ = os.RemoveAll(filepath.Dir(tmpdir)) })
	pytestParent := filepath.Join(tmpdir, "pytest-of-user", "pytest-0")
	if err := os.MkdirAll(pytestParent, 0o700); err != nil {
		t.Fatalf("create pytest socket parent: %v", err)
	}
	representative := filepath.Join(pytestParent, "popen-gw0.sock")
	listener, err := net.Listen("unix", representative)
	if err != nil {
		t.Fatalf("bind representative pytest socket %q: %v", representative, err)
	}
	if err := listener.Close(); err != nil {
		t.Fatalf("close representative socket: %v", err)
	}

	for length, wantOK := range map[int]bool{107: true, 108: false} {
		name := strings.Repeat("s", length-len(tmpdir)-1)
		socket := filepath.Join(tmpdir, name)
		got, listenErr := net.Listen("unix", socket)
		if got != nil {
			_ = got.Close()
		}
		if (listenErr == nil) != wantOK {
			t.Errorf("net.Listen(unix, path length %d) error = %v, want success = %v", length, listenErr, wantOK)
		}
	}
}

func TestRunWrapperRefusesWorkspaceTokenOwnershipCollision(t *testing.T) {
	workspace := t.TempDir()
	f := stageWrapperFixture(t, workspace)
	scratchRoot := t.TempDir()
	parent := filepath.Join(scratchRoot, "0123456789")
	if err := os.Mkdir(parent, 0o700); err != nil {
		t.Fatalf("create scratch namespace: %v", err)
	}
	if err := os.WriteFile(filepath.Join(parent, worker.ScratchOwnerFileName), []byte("another-workspace\n"), 0o600); err != nil {
		t.Fatalf("write conflicting owner: %v", err)
	}
	marker := filepath.Join(workspace, "command-ran")
	argv := groupedArgv([]string{"sh", "-c", `printf ran > "$0"`, marker}, filepath.Join(parent, "abcdef01"), filepath.Join(workspace, remote.WorkspaceStampName), f.hold)
	cmd := exec.Command(argv[0], argv[1:]...) // #nosec G204 -- production wrapper over test-owned paths.
	cmd.Stdin = f.preamble("")
	if err := cmd.Run(); err == nil {
		t.Fatal("wrapper accepted a scratch token owned by another workspace")
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("requested command ran across ownership collision: %v", err)
	}
}

// The scratch parent is workspace state that no earlier phase creates and that
// `clean` may have removed, so the wrapper has to build the whole chain and
// still leave nothing behind.
func TestRunWrapperCreatesTheScratchParentAndRemovesTheInvocationDirectory(t *testing.T) {
	workspace := t.TempDir()
	scratchParent := filepath.Join(workspace, "scratch")
	scratch := filepath.Join(scratchParent, "rexec-inv-1")
	probe := filepath.Join(workspace, "seen")

	f := stageWrapperFixture(t, workspace)
	argv := groupedArgv([]string{"sh", "-c", `printf '%s\n%s' "$TMPDIR" "$(stat -c %a "$TMPDIR")" > "$0"; test -d "$TMPDIR"`, probe}, scratch, filepath.Join(workspace, remote.WorkspaceStampName), f.hold)
	cmd := exec.Command(argv[0], argv[1:]...) // #nosec G204 -- the argv is built by the code under test.
	cmd.Stdin = f.preamble("")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("wrapped command failed: %v (output %q)", err, out)
	}

	seen, err := os.ReadFile(probe) // #nosec G304 -- path is this test's own temp directory.
	if err != nil {
		t.Fatalf("read observed TMPDIR: %v", err)
	}
	pathSeen, modeSeen, ok := strings.Cut(string(seen), "\n")
	if !ok {
		t.Fatalf("TMPDIR probe = %q, want path and mode", seen)
	}
	if pathSeen != scratch {
		t.Errorf("command TMPDIR = %q, want %q", pathSeen, scratch)
	}
	if modeSeen != "700" {
		t.Errorf("command TMPDIR mode = %q, want %q", modeSeen, "700")
	}
	if _, err := os.Stat(scratch); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("invocation scratch directory = %v, want removed by the wrapper's trap", err)
	}
	mustExist(t, scratchParent, "the wrapper removed the shared scratch parent instead of its own directory")
}

func TestRunWrapperRefusesPreexistingInvocationLeaf(t *testing.T) {
	workspace := t.TempDir()
	f := stageWrapperFixture(t, workspace)
	root := t.TempDir()
	parent := filepath.Join(root, "0123456789")
	leaf := filepath.Join(parent, "abcdef01")
	if err := os.MkdirAll(leaf, 0o700); err != nil {
		t.Fatalf("create colliding leaf: %v", err)
	}
	if err := os.WriteFile(filepath.Join(parent, worker.ScratchOwnerFileName), []byte(filepath.Base(workspace)+"\n"), 0o600); err != nil {
		t.Fatalf("write scratch owner: %v", err)
	}
	canary := filepath.Join(leaf, "keep")
	if err := os.WriteFile(canary, []byte("keep"), 0o600); err != nil {
		t.Fatalf("write collision canary: %v", err)
	}
	argv := groupedArgv([]string{"true"}, leaf, filepath.Join(workspace, remote.WorkspaceStampName), f.hold)
	cmd := exec.Command(argv[0], argv[1:]...) // #nosec G204 -- production wrapper over test-owned paths.
	cmd.Stdin = f.preamble("")
	if err := cmd.Run(); err == nil {
		t.Fatal("wrapper adopted a pre-existing invocation leaf")
	}
	mustExist(t, canary, "collision refusal removed the pre-existing invocation leaf")
}

// The wrapper leases the workspace for as long as the command runs, and dates
// the stamp by the command's end rather than its start.
//
// Without the lease a workspace ages while a long command is still working, so
// `reclaim` can delete the mirror out from under it; the exclusive probe below
// is exactly the one cmd/rexec/reclaim.go's removal script must make.
func TestRunWrapperLeasesTheWorkspaceWhileTheCommandRuns(t *testing.T) {
	workspace := t.TempDir()
	scratch := filepath.Join(workspace, scratchDirName, "rexec-inv-1")
	stamp := filepath.Join(workspace, remote.WorkspaceStampName)
	probe := filepath.Join(workspace, "seen")

	f := stageWrapperFixture(t, workspace)
	if err := os.WriteFile(stamp, nil, 0o600); err != nil {
		t.Fatalf("create stamp: %v", err)
	}
	stale := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(stamp, stale, stale); err != nil {
		t.Fatalf("age stamp: %v", err)
	}
	start := time.Now()

	argv := groupedArgv([]string{
		"sh", "-c",
		`flock -n -x "$0" true && printf UNLOCKED > "$1" || printf LEASED > "$1"`,
		stamp, probe,
	}, scratch, stamp, f.hold)
	cmd := exec.Command(argv[0], argv[1:]...) // #nosec G204 -- the argv is built by the code under test.
	cmd.Stdin = f.preamble("")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("wrapped command failed: %v (output %q)", err, out)
	}

	seen, err := os.ReadFile(probe) // #nosec G304 -- path is this test's own temp directory.
	if err != nil {
		t.Fatalf("read lease probe: %v", err)
	}
	if string(seen) != "LEASED" {
		t.Errorf("exclusive probe of %s during the run = %q, want LEASED", stamp, seen)
	}

	info, err := os.Stat(stamp)
	if err != nil {
		t.Fatalf("stat stamp: %v", err)
	}
	if info.ModTime().Before(start) {
		t.Errorf("stamp mtime = %v, want refreshed by the EXIT trap (at or after %v)", info.ModTime(), start)
	}

	if err := exec.Command("flock", "-n", "-x", stamp, "true").Run(); err != nil { // #nosec G204 -- fixed argv over this test's temp path.
		t.Errorf("lease still held after the wrapper exited: %v", err)
	}
}

// A hostile or stale `<workspace>/scratch` must never be written through or
// removed through. The parent is refused when it is a symlink, and a
// pre-existing leaf fails closed because the invocation directory is created
// without -p — either way the symlink target keeps its contents, which is what
// stops the wrapper's `rm -rf` from deleting an unrelated worker directory.
func TestRunWrapperRefusesSymlinkedScratchPaths(t *testing.T) {
	for _, tc := range []struct {
		name string
		// link is the scratch path component replaced by a symlink to victim.
		link func(t *testing.T, workspace, victim string) (scratch string)
	}{
		{
			name: "parent",
			link: func(t *testing.T, workspace, victim string) string {
				t.Helper()
				parent := filepath.Join(workspace, scratchDirName)
				if err := os.Symlink(victim, parent); err != nil {
					t.Fatalf("symlink scratch parent: %v", err)
				}
				return filepath.Join(parent, "rexec-inv-1")
			},
		},
		{
			name: "leaf",
			link: func(t *testing.T, workspace, victim string) string {
				t.Helper()
				parent := filepath.Join(workspace, scratchDirName)
				if err := os.MkdirAll(parent, 0o700); err != nil {
					t.Fatalf("create scratch parent: %v", err)
				}
				scratch := filepath.Join(parent, "rexec-inv-1")
				if err := os.Symlink(victim, scratch); err != nil {
					t.Fatalf("symlink scratch leaf: %v", err)
				}
				return scratch
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			workspace := t.TempDir()
			victim := t.TempDir()
			keep := filepath.Join(victim, "keep")
			if err := os.WriteFile(keep, []byte("precious"), 0o600); err != nil {
				t.Fatalf("seed victim: %v", err)
			}
			scratch := tc.link(t, workspace, victim)
			stamp := filepath.Join(workspace, remote.WorkspaceStampName)

			f := stageWrapperFixture(t, workspace)
			argv := groupedArgv([]string{"sh", "-c", "exit 0"}, scratch, stamp, f.hold)
			cmd := exec.Command(argv[0], argv[1:]...) // #nosec G204 -- the argv is built by the code under test.
			cmd.Stdin = f.preamble("")
			out, err := cmd.CombinedOutput()

			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) {
				t.Fatalf("wrapped command returned %v (output %q), want the scratch refusal", err, out)
			}
			if exitErr.ExitCode() != 70 {
				t.Errorf("exit status = %d, want 70 (output %q)", exitErr.ExitCode(), out)
			}
			mustExist(t, keep, "the wrapper wrote or cleaned through the scratch symlink")
			mustExist(t, victim, "the wrapper removed the scratch symlink's target directory")
		})
	}
}

// The cleanup re-checks the invocation directory instead of trusting the path
// it created: the command runs as a writer of that directory's parent, so it
// can replace its own TMPDIR with a symlink and, without the check, make the
// EXIT trap's `rm -rf` delete the target instead.
func TestRunWrapperCleanupDoesNotRemoveThroughASwappedSymlink(t *testing.T) {
	workspace := t.TempDir()
	scratch := filepath.Join(workspace, scratchDirName, "rexec-inv-1")
	stamp := filepath.Join(workspace, remote.WorkspaceStampName)
	victim := t.TempDir()
	keep := filepath.Join(victim, "keep")
	if err := os.WriteFile(keep, []byte("precious"), 0o600); err != nil {
		t.Fatalf("seed victim: %v", err)
	}

	f := stageWrapperFixture(t, workspace)
	argv := groupedArgv([]string{"sh", "-c", `rmdir "$TMPDIR" && ln -s "$0" "$TMPDIR"`, victim}, scratch, stamp, f.hold)
	cmd := exec.Command(argv[0], argv[1:]...) // #nosec G204 -- the argv is built by the code under test.
	cmd.Stdin = f.preamble("")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("wrapped command failed: %v (output %q)", err, out)
	}

	mustExist(t, keep, "the wrapper's cleanup removed the swapped symlink's target")
}

// H4: swapping an ANCESTOR of the invocation directory defeats every check that
// only looks at the leaf. The command moves the real scratch parent aside and
// puts a symlink in its place, so at cleanup time `<workspace>/scratch/rexec-…`
// is a genuine directory, is not itself a symlink, and resolves cleanly — it
// simply resolves somewhere else entirely.
//
// The victim is staged with a directory of that exact leaf name so the resolved
// path really does exist: without it the `[ -d ]` check would refuse for the
// wrong reason and the test would pass against the bug. Re-resolving the parent
// at cleanup, which is what the code did before, made the swapped link its own
// authority and deleted the victim's contents.
func TestRunWrapperCleanupDoesNotRemoveThroughASwappedAncestor(t *testing.T) {
	workspace := t.TempDir()
	scratch := filepath.Join(workspace, scratchDirName, "rexec-inv-1")
	stamp := filepath.Join(workspace, remote.WorkspaceStampName)

	victim := t.TempDir()
	decoy := filepath.Join(victim, "rexec-inv-1")
	if err := os.MkdirAll(decoy, 0o700); err != nil {
		t.Fatalf("stage the victim's decoy leaf: %v", err)
	}
	keep := filepath.Join(decoy, "keep")
	if err := os.WriteFile(keep, []byte("precious"), 0o600); err != nil {
		t.Fatalf("seed victim: %v", err)
	}

	swap := `cd "$0" && mv ` + scratchDirName + ` ` + scratchDirName + `.real && ln -s "$1" ` + scratchDirName
	f := stageWrapperFixture(t, workspace)
	argv := groupedArgv([]string{"sh", "-c", swap, workspace, victim}, scratch, stamp, f.hold)
	cmd := exec.Command(argv[0], argv[1:]...) // #nosec G204 -- the argv is built by the code under test.
	cmd.Stdin = f.preamble("")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("wrapped command failed: %v (output %q)", err, out)
	}

	mustExist(t, keep, "the wrapper's cleanup removed through a swapped scratch ancestor")
	mustExist(t, decoy, "the wrapper's cleanup removed a directory outside the workspace")
}

// Scratch left behind by an untrapped termination is reclaimed by the same rule
// as any other mutable state beside the mirror: `clean --cache` and `--all`
// remove it, a default `clean` (mirror only) keeps it.
func TestCleanVariantsTreatLeakedScratchAsWorkspaceState(t *testing.T) {
	for _, tc := range []struct {
		name        string
		args        []string
		wantScratch bool
	}{
		{name: "default", args: []string{"clean"}, wantScratch: true},
		{name: "cache", args: []string{"clean", "--cache"}},
		{name: "all", args: []string{"clean", "--all"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newInproc(t)
			p.rootConfig(t, "")
			w := installFakeWorker(t)
			workerDirs(t, w)
			f := newCleanFixture(t, w)
			leaked := filepath.Join(f.workspace, scratchDirName, "rexec-leaked")
			if err := os.MkdirAll(leaked, 0o700); err != nil {
				t.Fatalf("create leaked scratch: %v", err)
			}
			compact, err := w.layout.ScratchWorkspacePath(filepath.Base(f.workspace))
			if err != nil {
				t.Fatalf("compact scratch path: %v", err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(compact) })
			if err := os.MkdirAll(filepath.Join(compact, "deadbeef"), 0o700); err != nil {
				t.Fatalf("create compact leaked scratch: %v", err)
			}
			if err := os.WriteFile(filepath.Join(compact, worker.ScratchOwnerFileName), []byte(filepath.Base(f.workspace)+"\n"), 0o600); err != nil {
				t.Fatalf("write compact scratch owner: %v", err)
			}

			if code := run(tc.args); code != 0 {
				stdout, stderr := p.output()
				t.Fatalf("exit status = %d, want 0\nstdout: %s\nstderr: %s", code, stdout, stderr)
			}

			if tc.wantScratch {
				mustExist(t, leaked, "default clean removed scratch, which is not the mirror")
				mustExist(t, compact, "default clean removed the compact scratch namespace")
			} else {
				mustBeGone(t, leaked, tc.name+" clean left leaked scratch behind")
				mustBeGone(t, compact, tc.name+" clean left compact leaked scratch behind")
			}
		})
	}
}

// ---- FR-031 T4: the wrapper's execution hold and the proven-hold handshake ----
//
// The wrapper is exercised at two levels, and the split is deliberate. The
// cases below that drive a whole invocation prove the client half — what the
// caller's exit status and record say — while the cases that launch the wrapper
// directly prove the worker half against a real filesystem, with util-linux
// `flock(1)` from a second process as the oracle, exactly as a concurrent
// `reclaim` would observe it.

// wrapperFixture is a staged workspace the wrapper can prove custody of: a
// well-formed exclusion object, the hold operands the client derives, and the
// two-line stdin preamble the client sends.
type wrapperFixture struct {
	workspace string
	object    string
	hold      wrapperHold
	triple    remote.IdentityTriple
}

// stageWrapperFixture prepares a workspace carrying a valid exclusion object
// and reads back the identity triple a live span holder would have reported for
// it. The triple is read here rather than invented because the wrapper compares
// all three components against what it finds under its own lock, so a fabricated
// device or inode would fail the case for the wrong reason.
func stageWrapperFixture(t *testing.T, workspace string) wrapperFixture {
	t.Helper()
	object := stageExclusionObject(t, workspace)
	info, err := os.Stat(object)
	if err != nil {
		t.Fatalf("stat the staged exclusion object: %v", err)
	}
	sys, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		t.Skip("the exclusion identity needs a POSIX stat")
	}
	bytes, err := os.ReadFile(object) // #nosec G304 -- the test's own staged object.
	if err != nil {
		t.Fatalf("read the staged token: %v", err)
	}
	return wrapperFixture{
		workspace: workspace,
		object:    object,
		hold:      wrapperHold{workspace: workspace, object: object},
		triple: remote.IdentityTriple{
			Device: uint64(sys.Dev),
			Inode:  sys.Ino,
			Token:  strings.TrimSpace(string(bytes)),
		},
	}
}

// identityLine is line one of the wrapper's stdin preamble.
func (f wrapperFixture) identityLine() string {
	return fmt.Sprintf("%d %d %s\n", f.triple.Device, f.triple.Inode, f.triple.Token)
}

// preamble is the complete two-line preamble followed by caller bytes, which is
// what a client that answered the report sends.
func (f wrapperFixture) preamble(caller string) io.Reader {
	return strings.NewReader(f.identityLine() + runGoAheadLine + "\n" + caller)
}

// The wrapper's status text is spliced into the leader script as a literal
// because a const expression cannot call strconv; the two must agree or a
// no-proven-hold wrapper would exit with a status nothing recognizes.
func TestWrapperExitStatusTextMatchesItsNumber(t *testing.T) {
	if got := strconv.Itoa(wrapperExitNoProvenHold); got != wrapperExitNoProvenHoldText {
		t.Errorf("wrapperExitNoProvenHoldText = %q, want %q", wrapperExitNoProvenHoldText, got)
	}
}

// ---- PV-T4-001: the wrapper's own hold covers its whole lifetime ----

// The wrapper holds the exclusion object shared for as long as it lives, with
// no separate span holder in existence at all (REQ-009).
//
// No holder is the strongest form of the claim the proof needs: execution must
// not depend on a separate holder that can die under a live command, so the
// probe that fails here fails because of the wrapper's own hold and nothing
// else. It is the same `flock -n -x` probe `reclaim` makes.
func TestWrapperHoldExcludesRemovalForItsWholeLifetime(t *testing.T) {
	flockBin := exclusionFlock(t)
	workspace := t.TempDir()
	f := stageWrapperFixture(t, workspace)
	scratch := filepath.Join(workspace, scratchDirName, "rexec-inv-1")
	stamp := filepath.Join(workspace, remote.WorkspaceStampName)
	probe := filepath.Join(workspace, "probe")

	argv := groupedArgv([]string{
		"sh", "-c",
		flockBin + ` -n -x "$0" -c true >/dev/null 2>&1 && printf 'acquired' > "$1" || printf 'excluded' > "$1"`,
		f.object, probe,
	}, scratch, stamp, f.hold)
	cmd := exec.Command(argv[0], argv[1:]...) // #nosec G204 -- the argv is built by the code under test.
	cmd.Stdin = f.preamble("")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("wrapped command failed: %v (output %q)", err, out)
	}

	seen, err := os.ReadFile(probe) // #nosec G304 -- the test's own temp directory.
	if err != nil {
		t.Fatalf("read the exclusion probe: %v", err)
	}
	if string(seen) != "excluded" {
		t.Errorf("exclusive probe of %s while the command ran = %q, want excluded", f.object, seen)
	}
	if !probeExclusive(t, flockBin, f.object) {
		t.Error("the wrapper's hold survived its own exit")
	}
}

// A requested command may leave a daemon behind after its foreground shell
// exits. That descendant remains a live workspace participant: inherited fd 7
// prevents current-client removal, and fd 9 preserves the older stamp lease.
// Both holds disappear when the descendant exits, without a cleanup protocol.
func TestDetachedDescendantRetainsWorkspaceCustody(t *testing.T) {
	flockBin := exclusionFlock(t)
	workspace := t.TempDir()
	f := stageWrapperFixture(t, workspace)
	scratch := filepath.Join(workspace, scratchDirName, "rexec-inv-1")
	stamp := filepath.Join(workspace, remote.WorkspaceStampName)
	ready := filepath.Join(t.TempDir(), "ready")
	stop := filepath.Join(t.TempDir(), "stop")
	t.Cleanup(func() {
		if err := os.WriteFile(stop, nil, 0o600); err != nil {
			t.Errorf("release detached descendant: %v", err)
		}
	})

	const command = `sh -c 'printf ready > "$1"; while [ ! -e "$2" ]; do sleep 0.05; done' descendant "$1" "$2" </dev/null >/dev/null 2>&1 &
i=0
while [ ! -f "$1" ] && [ "$i" -lt 100 ]; do i=$((i+1)); sleep 0.05; done
test -f "$1"`
	argv := groupedArgv([]string{"sh", "-c", command, "foreground", ready, stop}, scratch, stamp, f.hold)
	cmd := exec.Command(argv[0], argv[1:]...) // #nosec G204 -- production wrapper over test-owned paths.
	cmd.Stdin = f.preamble("")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("foreground wrapper failed: %v (output %q)", err, out)
	}
	if probeExclusive(t, flockBin, f.object) {
		t.Error("exclusive exclusion probe succeeded while the detached descendant was alive")
	}
	if err := exec.Command(flockBin, "-n", "-x", stamp, "true").Run(); err == nil { // #nosec G204 -- fixed argv over the test's stamp.
		t.Error("exclusive stamp probe succeeded while the detached descendant was alive")
	}
	if err := os.WriteFile(stop, nil, 0o600); err != nil {
		t.Fatalf("release detached descendant: %v", err)
	}
	if !waitForRelease(t, flockBin, f.object) {
		t.Error("exclusion hold survived the detached descendant's exit")
	}
	if err := exec.Command(flockBin, "-n", "-x", stamp, "true").Run(); err != nil { // #nosec G204 -- fixed argv over the test's stamp.
		t.Errorf("stamp lease survived the detached descendant's exit: %v", err)
	}
}

// ---- PV-T4-002: the report, and that nothing starts before the go-ahead ----

// Only a matching triple is reported, and a reported wrapper starts nothing
// until the go-ahead arrives (REQ-010).
//
// The withheld-go-ahead case ends the stdin stream after line one, which is how
// a client refuses: the wrapper reads end of stream where the answer would be
// and exits having started nothing.
func TestProvenHoldWaitsForTheGoAhead(t *testing.T) {
	exclusionFlock(t)
	for _, tc := range []struct {
		name     string
		stdin    func(f wrapperFixture) io.Reader
		wantRun  bool
		wantCode int
	}{
		{
			name:     "go-ahead sent",
			stdin:    func(f wrapperFixture) io.Reader { return f.preamble("") },
			wantRun:  true,
			wantCode: 0,
		},
		{
			name:     "go-ahead withheld",
			stdin:    func(f wrapperFixture) io.Reader { return strings.NewReader(f.identityLine()) },
			wantCode: wrapperExitNoProvenHold,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			workspace := t.TempDir()
			f := stageWrapperFixture(t, workspace)
			marker := filepath.Join(workspace, "command-ran")

			argv := groupedArgv([]string{"sh", "-c", `printf 'ran' > "$0"`, marker},
				filepath.Join(workspace, scratchDirName, "rexec-inv-1"),
				filepath.Join(workspace, remote.WorkspaceStampName), f.hold)
			var out strings.Builder
			preamble := &groupPreamble{dst: &out}
			cmd := exec.Command(argv[0], argv[1:]...) // #nosec G204 -- the argv is built by the code under test.
			cmd.Stdin = tc.stdin(f)
			cmd.Stdout = preamble
			err := cmd.Run()
			if flushErr := preamble.flush(); flushErr != nil {
				t.Fatalf("flush: %v", flushErr)
			}

			if code := wrapperStatus(t, err); code != tc.wantCode {
				t.Errorf("wrapper status = %d, want %d (stdout %q)", code, tc.wantCode, out.String())
			}
			if _, statErr := os.Stat(marker); (statErr == nil) != tc.wantRun {
				t.Errorf("requested command ran = %v, want %v", statErr == nil, tc.wantRun)
			}
			// The report is protocol traffic on the filtered stream: a matching
			// wrapper reports, and the caller's stdout never sees the line.
			if got := preamble.provenHold(); got != true {
				t.Errorf("proven hold reported = %v, want true", got)
			}
			if strings.Contains(out.String(), runHoldSentinel) {
				t.Errorf("the proven-hold report reached the caller's stdout: %q", out.String())
			}
		})
	}
}

// wrapperStatus reports the wrapper's exit status from a direct exec.
func wrapperStatus(t *testing.T, err error) int {
	t.Helper()
	if err == nil {
		return 0
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("the wrapper failed to run: %v", err)
	}
	return exitErr.ExitCode()
}

// ---- PV-T4-003: every no-proven-hold class ----

// mutatingRsyncScript is the harness's fake rsync with one hook: the first
// transfer of an invocation runs a shell snippet against the workspace.
//
// The synchronization phase is the one moment that lies between the span
// holder's acquisition and the wrapper's own open, so it is where a test stages
// what the wrapper will find — the same window in which a real requested
// command, a `reclaim`, or a crashed bootstrap could leave exactly these
// residues.
const mutatingRsyncScript = `#!/bin/sh
set -u
printf '%s\n' "$*" >> "$REXEC_TEST_RSYNC_LOG"
if [ -n "${REXEC_TEST_OBJECT_MUTATION:-}" ] && [ ! -f "$REXEC_TEST_MUTATION_DONE" ]; then
	: > "$REXEC_TEST_MUTATION_DONE"
	sh -c "$REXEC_TEST_OBJECT_MUTATION"
fi
exit 0
`

// A wrapper that cannot prove a hold reports nothing, starts nothing, and ends
// the invocation before the command with the pre-command status (REQ-010,
// ERR-012).
//
// Each mutation is applied during synchronization, after the span holder has
// acquired and revalidated: the holder therefore succeeds and the wrapper is
// the party that fails, which is exactly the case the handshake exists for.
func TestProvenHoldFailuresNeverStartTheCommand(t *testing.T) {
	flockBin := exclusionFlock(t)
	for _, tc := range []struct {
		name string
		// mutation is a shell snippet run with $OBJECT set to the exclusion
		// object's path.
		mutation string
	}{
		{name: "object removed", mutation: `rm -f "$OBJECT"`},
		{name: "object replaced by a directory", mutation: `rm -f "$OBJECT" && mkdir -p "$OBJECT"`},
		{name: "token replaced by another well-formed token", mutation: `printf '%s\n' cdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcd > "$OBJECT"`},
		{name: "token truncated", mutation: `printf 'abcd\n' > "$OBJECT"`},
		{name: "shared lock refused", mutation: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newInproc(t)
			p.rootConfig(t, "")
			w := installFakeWorker(t)
			name, started := canary(t, p)

			workspace := workspaceFor(w, t)
			object := filepath.Join(workspace, remote.ExclusionObjectName)
			stageExclusionObject(t, workspace)
			p.script(t, "rsync", mutatingRsyncScript)
			t.Setenv("REXEC_TEST_MUTATION_DONE", filepath.Join(t.TempDir(), "mutated"))
			if tc.mutation != "" {
				t.Setenv("REXEC_TEST_OBJECT_MUTATION", "OBJECT="+object+"; "+tc.mutation)
			} else {
				// The lock class needs no residue: a shim refuses the wrapper's
				// own `flock -s 7` while letting the span holder's identical
				// first call through, so the two parties differ only in whether
				// the lock could be taken.
				p.script(t, "flock", refusingSecondFlockShim(flockBin, filepath.Join(t.TempDir(), "flock-seen")))
			}

			code := run([]string{"--", name})
			if code != statusClientOrCancelled {
				_, stderr := p.output()
				t.Errorf("exit status = %d, want %d (stderr %q)", code, statusClientOrCancelled, stderr)
			}
			if started() {
				t.Error("a wrapper that proved no hold started the requested command")
			}
			rec := onlyRecord(t, p)
			if rec.Outcome == string(reasonCommandExit) {
				t.Errorf("outcome = %q, want a pre-command failure", rec.Outcome)
			}
		})
	}
}

// refusingSecondFlockShim lets the first `flock -s 7` of a test succeed and
// refuses every later one.
//
// Cross-file contract with internal/remote's ExclusionShellFunctions and with
// the wrapper's own call site: both take the object's shared lock with exactly
// `flock -s 7`, the holder first and the wrapper second, so counting that argv
// separates them without either script knowing it is being observed.
func refusingSecondFlockShim(flockBin, counter string) string {
	return `#!/bin/sh
case "$*" in
"-s 7")
	if [ -f ` + counter + ` ]; then
		exit 1
	fi
	: > ` + counter + `
	;;
esac
exec ` + flockBin + ` "$@"
`
}

// ---- PV-T4-005: neither the token nor the triple reaches an argv or a log ----

// The generation token and the identity triple travel on the wrapper's stdin
// and appear in no argv the transport records and no persisted record
// (REQ-028).
//
// The token is the fixture's own staged value, so the search is for a string
// this test knows is in play rather than for a pattern: passing it as an
// operand instead would make the same search find it in the recorded ssh argv
// and in diagnostics.log, which is what keeps the assertion from being vacuous.
func TestTokenNeverInArgvOrPersistedRecords(t *testing.T) {
	exclusionFlock(t)
	p := newInproc(t)
	p.rootConfig(t, "")
	w := installFakeWorker(t)

	workspace := workspaceFor(w, t)
	stageExclusionObject(t, workspace)
	f := stageWrapperFixture(t, workspace)

	if code := run([]string{"--", "true"}); code != 0 {
		_, stderr := p.output()
		t.Fatalf("exit status = %d, want 0 (stderr %q)", code, stderr)
	}

	stdout, stderr := p.output()
	surfaces := map[string]string{
		"local ssh argv":  p.sshArgvs(t),
		"remote commands": p.sshCommands(t),
		"history.jsonl":   readLog(t, filepath.Join(p.repo, runlog.DirName, runlog.HistoryName)),
		"diagnostics.log": readLog(t, filepath.Join(p.repo, runlog.DirName, runlog.DiagnosticsName)),
		"stdout":          stdout,
		"stderr":          stderr,
	}
	secrets := map[string]string{
		"token":  f.triple.Token,
		"device": strconv.FormatUint(f.triple.Device, 10),
		"inode":  strconv.FormatUint(f.triple.Inode, 10),
	}
	for surface, text := range surfaces {
		if strings.Contains(text, secrets["token"]) {
			t.Errorf("the generation token reached %s: %q", surface, text)
		}
	}
	// Device and inode are searched only where a whole triple would have been
	// written as one field: a bare decimal number is too common to search for
	// across every surface without producing accidental matches.
	identity := secrets["device"] + " " + secrets["inode"]
	for surface, text := range surfaces {
		if strings.Contains(text, identity) {
			t.Errorf("the identity triple reached %s: %q", surface, text)
		}
	}
}

// ---- PV-T4-006: cancellation while the wrapper is blocked in its own wait ----

// Cancelling the caller while the wrapper is blocked in its shared `flock` wait
// ends the invocation at the pre-command status, not as a lost hold and not as
// completion-unknown (REQ-009, ERR-008, NFR-002).
//
// The staging is a focused wrapper integration rather than a whole invocation,
// and that is forced rather than chosen: a live span holder's shared hold would
// make the fixture's exclusive acquisition impossible, and a shared hold
// compatible with the wrapper's own could never block it. No other party
// contends here — the fixture takes its exclusive hold first, and the wrapper
// is launched through the same transport seam the lifecycle uses, with the
// identity line and no go-ahead.
func TestWrapperExclusionSharedLockCancellation(t *testing.T) {
	flockBin := exclusionFlock(t)
	p := newInproc(t)
	p.rootConfig(t, "")
	name, started := canary(t, p)

	workspace := filepath.Join(t.TempDir(), "workspace")
	f := stageWrapperFixture(t, workspace)
	releaseFixture := holdExclusive(t, f.object)

	marker := filepath.Join(t.TempDir(), "blocked")
	p.script(t, "flock", blockedFlockShim(flockBin, marker))

	rc, err := newRunContext()
	if err != nil {
		t.Fatalf("newRunContext: %v", err)
	}
	inv := targetInvocation{argv: []string{name}}
	rec := rc.newRecorder(inv, inv.argv)
	paths := runPaths{
		workspace: workspace,
		worktree:  filepath.Join(workspace, worktreeDirName),
		workDir:   filepath.Join(workspace, worktreeDirName),
		scratch:   filepath.Join(workspace, scratchDirName),
	}
	if err := os.MkdirAll(paths.worktree, 0o700); err != nil {
		t.Fatalf("stage the mirror: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		waitForFile(marker)
		// The blocked state is established from the wrapper's own report plus
		// the fixture's hold still being in force — never from a sleep.
		if probeExclusive(t, flockBin, f.object) {
			t.Error("the fixture's exclusive hold was not in force when the caller was cancelled")
		}
		cancel()
	}()

	// The span holder is absent by construction; only the triple it would have
	// reported is needed, and the fixture carries it.
	span := &spanHolder{triple: f.triple, workspace: workspace}
	code, runErr := rc.execute(ctx, inv, inv.argv, worker.Activation{}, paths, nil, span, rec)
	rec.finish(code, runErr)
	rec.close()

	// (a) The wrapper really reached the shared wait.
	blocked := readLog(t, marker)
	if blocked == "" {
		t.Fatal("the wrapper never reported entering the shared flock wait")
	}

	// (c) ERR-008, not ERR-012: the wrapper failed to prove nothing, because it
	// was never asked for a report.
	if code != statusClientOrCancelled {
		t.Errorf("exit status = %d, want %d", code, statusClientOrCancelled)
	}
	if runErr == nil {
		t.Error("a cancelled wrapper wait reported no diagnostic")
	}
	rec2 := onlyRecord(t, p)
	if rec2.Outcome != string(reasonPreCommandCancelled) {
		t.Errorf("outcome = %q, want %q", rec2.Outcome, reasonPreCommandCancelled)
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
		t.Errorf("a cancelled wrapper wait transferred something: %q", rsyncs)
	}
	if started() {
		t.Error("a cancelled wrapper wait started the requested command")
	}

	// (e) The wrapper shell and the flock process it was blocked in are reaped.
	fields := strings.Fields(blocked)
	if len(fields) != 2 {
		t.Fatalf("malformed progress report %q", blocked)
	}
	for i, label := range []string{"wrapper shell", "flock wait"} {
		pid, convErr := strconv.Atoi(fields[i])
		if convErr != nil {
			t.Fatalf("malformed %s pid in %q: %v", label, blocked, convErr)
		}
		if processAlive(pid) {
			t.Errorf("the %s (pid %d) survived the cancellation", label, pid)
		}
	}

	// (f), (g) The wrapper's descriptor and lock are gone: once the fixture
	// drops its own hold, an independent exclusive probe succeeds first try.
	releaseFixture()
	if !probeExclusive(t, flockBin, f.object) {
		t.Error("an exclusive probe failed on its first attempt after the fixture released")
	}
}

// ---- FR-031 holder loss: the two reason tokens (PV-T5-001 … PV-T5-005) ----
//
// Staging a holder loss needs the holder's own process, so these cases install
// an ssh shim that records it. The kill is always followed by a wait for the
// pid to disappear, which is the reap by this test binary rather than the death
// itself: only after the reap can the client's non-blocking drain observe the
// loss at all, so waiting for it is what makes the case deterministic instead
// of timing-dependent.

// holderPidSSH is the harness ssh with one addition: it records its own pid
// whenever it is asked to run the exclusion holder.
//
// The recorded pid is the root of the holder's process tree rather than the
// holder shell itself, and [killHolderShell] kills the whole tree from it. The
// distinction is the mechanism, not pedantry: the harness ssh runs the remote
// command with `eval`, so the shell that actually holds the exclusion object is
// a descendant of this script and inherits the session's stdout. Killing only
// the recorded pid leaves that descendant alive holding the write end open, so
// the client sees neither a closed channel nor a published exit and the loss
// becomes unobservable — the case would then assert nothing.
//
// Rejected alternatives, both of which cost a gate run: exec'ing the remote
// command so the holder becomes this pid works under bash and not under the
// worker's dash, which leaves a grandchild; and running it under `setsid` with
// a TERM trap that kills the process group did not survive the same shell
// difference either. Walking /proc in the killer depends on no shell behavior
// at all.
func holderPidSSH() string {
	return `#!/bin/sh
for rexec_last; do :; done
case "$rexec_last" in
*rexec-exclusion-holder*) printf '%s\n' "$$" > "$REXEC_TEST_HOLDER_PID" ;;
esac
` + strings.TrimPrefix(fakeSSH, "#!/bin/sh\n")
}

// killHolderShell is the shell fragment every staging step uses: kill the
// recorded holder's whole process tree and return only once every one of those
// pids has been reaped.
//
// Waiting for the reap, not merely for the kill, is what makes each case
// deterministic: the client's drain can only observe a loss once the session's
// stdout has reached EOF and its exit has been published, and both follow the
// reap. The wait is bounded so that a staging that stops working fails its case
// in seconds rather than hanging the package until the test binary's own
// timeout, which is how one earlier break was found only after ten minutes.
//
// The tree is enumerated from /proc before anything is killed, because a
// descendant's parent link is rewritten the moment its parent dies.
const killHolderShell = `rexec_holder=$(cat "$REXEC_TEST_HOLDER_PID")
rexec_ppid_of() {
	while read -r rexec_key rexec_value rexec_rest; do
		if [ "$rexec_key" = "PPid:" ]; then
			printf '%s' "$rexec_value"
			return 0
		fi
	done < "/proc/$1/status" 2>/dev/null
}
rexec_tree=$rexec_holder
rexec_frontier=$rexec_holder
while [ -n "$rexec_frontier" ]; do
	rexec_next=''
	for rexec_status in /proc/[0-9]*/status; do
		rexec_pid=${rexec_status#/proc/}
		rexec_pid=${rexec_pid%/status}
		rexec_parent=$(rexec_ppid_of "$rexec_pid")
		for rexec_seen in $rexec_frontier; do
			if [ "$rexec_parent" = "$rexec_seen" ]; then
				rexec_next="$rexec_next $rexec_pid"
				rexec_tree="$rexec_tree $rexec_pid"
			fi
		done
	done
	rexec_frontier=$rexec_next
done
kill -KILL $rexec_tree 2>/dev/null || :
for rexec_target in $rexec_tree; do
	rexec_waited=0
	while kill -0 "$rexec_target" 2>/dev/null; do
		rexec_waited=$((rexec_waited + 1))
		if [ "$rexec_waited" -gt 400 ]; then
			printf 'staging failure: exclusion holder process %s outlived its kill\n' "$rexec_target" >&2
			exit 90
		fi
		sleep 0.05
	done
done
`

// stageHolderLoss installs the pid-recording ssh and returns the file it
// records into.
func stageHolderLoss(t *testing.T, p *inproc) string {
	t.Helper()
	pidFile := filepath.Join(t.TempDir(), "holder.pid")
	t.Setenv("REXEC_TEST_HOLDER_PID", pidFile)
	p.script(t, "ssh", holderPidSSH())
	return pidFile
}

// PV-T5-001: a hold already observed lost when the client answers withholds the
// go-ahead, and a loss observed inside synchronization ends the invocation
// there (REQ-011, ERR-012, EC-032).
func TestExclusionLostPreStartWithholdsTheGoAhead(t *testing.T) {
	t.Run("observed inside synchronization", func(t *testing.T) {
		exclusionFlock(t)
		p := newInproc(t)
		p.rootConfig(t, "")
		w := installFakeWorker(t)
		name, started := canary(t, p)
		stageExclusionObject(t, workspaceFor(w, t))
		stageHolderLoss(t, p)
		// The holder dies during the first transfer, so the loss is observed
		// while the client is inside synchronization: the `22` side of the
		// ERR-012 split.
		p.script(t, "rsync", `#!/bin/sh
set -u
printf '%s\n' "$*" >> "$REXEC_TEST_RSYNC_LOG"
`+killHolderShell+`
exit 0
`)

		code := run([]string{"--", name})
		_, stderr := p.output()
		if code != statusSyncFailure {
			t.Errorf("exit status = %d, want %d (stderr %q)", code, statusSyncFailure, stderr)
		}
		rec := onlyRecord(t, p)
		if rec.Outcome != string(reasonExclusionLost) {
			t.Errorf("outcome = %q, want %q", rec.Outcome, reasonExclusionLost)
		}
		if rec.Phase != phaseSync {
			t.Errorf("phase = %q, want %q", rec.Phase, phaseSync)
		}
		if started() {
			t.Error("a lost span started the requested command")
		}
		// Nothing further: the run wrapper was never launched at all, so no
		// command wrapper, no Git context and no retrieval followed the loss.
		if cmds := p.sshCommands(t); strings.Contains(cmds, runGroupSentinel) {
			t.Errorf("the command wrapper was launched after the span was lost: %q", cmds)
		}
	})

	t.Run("observed at the answer", func(t *testing.T) {
		exclusionFlock(t)
		p := newInproc(t)
		p.rootConfig(t, "")
		name, started := canary(t, p)

		workspace := filepath.Join(t.TempDir(), "workspace")
		f := stageWrapperFixture(t, workspace)
		paths := runPaths{
			workspace: workspace,
			worktree:  filepath.Join(workspace, worktreeDirName),
			workDir:   filepath.Join(workspace, worktreeDirName),
			scratch:   filepath.Join(workspace, scratchDirName),
		}
		if err := os.MkdirAll(paths.worktree, 0o700); err != nil {
			t.Fatalf("stage the mirror: %v", err)
		}

		rc, err := newRunContext()
		if err != nil {
			t.Fatalf("newRunContext: %v", err)
		}
		// A real session, killed and reaped before the answer: the client has
		// therefore already observed the loss when the wrapper reports, which is
		// EC-032 rather than EC-029. Cancel returns only after the reap, so the
		// observation is a fact and not a race.
		session, err := rc.client.StartSession(context.Background(), remote.Command{
			Argv: []string{"sh", "-c", "while read -r ignored; do :; done"},
		})
		if err != nil {
			t.Fatalf("start the stand-in holder: %v", err)
		}
		session.Cancel()
		span := &spanHolder{session: session, triple: f.triple, workspace: workspace}

		inv := targetInvocation{argv: []string{name}}
		rec := rc.newRecorder(inv, inv.argv)
		code, runErr := rc.execute(context.Background(), inv, inv.argv, worker.Activation{}, paths, nil, span, rec)
		rec.finish(code, runErr)
		rec.close()

		if code != statusClientOrCancelled {
			t.Errorf("exit status = %d, want %d", code, statusClientOrCancelled)
		}
		if runErr == nil {
			t.Fatal("a withheld go-ahead reported no diagnostic")
		}
		if started() {
			t.Error("the requested command ran although the go-ahead was withheld")
		}
		record := onlyRecord(t, p)
		if record.Outcome != string(reasonExclusionLost) {
			t.Errorf("outcome = %q, want %q", record.Outcome, reasonExclusionLost)
		}
		// Nothing retrieved and nothing left behind by a command that never
		// started: the wrapper exits before it creates its own scratch.
		if _, statErr := os.Stat(paths.scratch); statErr == nil {
			t.Error("the wrapper created invocation scratch although it started nothing")
		}
	})
}

// PV-T5-002: a loss observed only after the go-ahead neither cancels the
// command nor makes the invocation completion-unknown; the command's own status
// passes through, warned and recorded (REQ-012, ERR-013, EC-029).
func TestExclusionLostPostStartPassesTheStatusThrough(t *testing.T) {
	exclusionFlock(t)
	p := newInproc(t)
	p.rootConfig(t, "")
	w := installFakeWorker(t)
	stageExclusionObject(t, workspaceFor(w, t))
	stageHolderLoss(t, p)
	// The requested command kills the holder itself and exits 7: the loss is
	// therefore strictly after the go-ahead, with the command's own status
	// already produced.
	p.script(t, "rexec-loses-the-span", "#!/bin/sh\n"+killHolderShell+"exit 7\n")

	code := run([]string{"--", "rexec-loses-the-span"})
	_, stderr := p.output()
	if code != 7 {
		t.Errorf("exit status = %d, want the command's own 7 (stderr %q)", code, stderr)
	}
	rec := onlyRecord(t, p)
	if rec.Outcome != string(reasonCommandExit) {
		t.Errorf("outcome = %q, want %q", rec.Outcome, reasonCommandExit)
	}
	if rec.CommandExitCode == nil || *rec.CommandExitCode != 7 {
		t.Errorf("recorded command status = %v, want 7", rec.CommandExitCode)
	}
	// Never completion-unknown, and never a cancellation: the command ran to
	// completion under the wrapper's own hold.
	if rec.RemoteExecution != "started" {
		t.Errorf("remote_execution = %q, want started", rec.RemoteExecution)
	}
	if rec.ExitCode != 7 {
		t.Errorf("recorded exit status = %d, want 7", rec.ExitCode)
	}
	if !strings.Contains(stderr, "exclusion span ended") {
		t.Errorf("no stderr warning reported the lost span: %q", stderr)
	}
	if !strings.Contains(stderr, "exited 7") {
		t.Errorf("the warning does not state the observed command status: %q", stderr)
	}
}

// PV-T5-003: a requested retrieval is refused before it begins or aborted in
// flight, at ERR-007's precedence and with the bytes already written left in
// place (REQ-012, ERR-013, EC-030, EC-031).
func TestPullRefusedExclusionLost(t *testing.T) {
	// pullingRsync writes one artifact byte into the destination, kills the
	// holder, and then blocks: the retrieval is in flight and can only end by
	// being aborted, which is EC-031 and not a transfer that failed on its own.
	const pullingRsync = `#!/bin/sh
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
		name string
		// command is the requested command's script body after the shebang.
		command string
		// rsync, when set, replaces the harness rsync for the whole run.
		rsync    string
		wantCode int
		// wantPartial asserts that the aborted retrieval's bytes survived.
		wantPartial bool
	}{
		{
			name:     "refused before it begins after a successful command",
			command:  killHolderShell + "exit 0\n",
			wantCode: statusPullOnly,
		},
		{
			name:     "failing command status is preserved",
			command:  killHolderShell + "exit 3\n",
			wantCode: 3,
		},
		{
			name: "aborted in flight",
			// The command runs in the mirror, so it is what makes the
			// requested artifact path exist: a retrieval can only be aborted in
			// flight if it had something to retrieve.
			command:     "mkdir -p artifacts\nexit 0\n",
			rsync:       pullingRsync,
			wantCode:    statusPullOnly,
			wantPartial: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exclusionFlock(t)
			p := newInproc(t)
			p.rootConfig(t, "")
			w := installFakeWorker(t)
			stageExclusionObject(t, workspaceFor(w, t))
			stageHolderLoss(t, p)
			partial := filepath.Join(p.repo, "artifacts-partial")
			t.Setenv("REXEC_TEST_PARTIAL", partial)
			p.script(t, "rexec-loses-the-span", "#!/bin/sh\n"+tc.command)
			if tc.rsync != "" {
				p.script(t, "rsync", tc.rsync)
			}

			code := run([]string{"--pull", "artifacts", "--", "rexec-loses-the-span"})
			_, stderr := p.output()
			if code != tc.wantCode {
				t.Errorf("exit status = %d, want %d (stderr %q)", code, tc.wantCode, stderr)
			}
			rec := onlyRecord(t, p)
			if rec.PullOutcome != string(reasonPullRefusedExclusionLost) {
				t.Errorf("pull_outcome = %q, want %q", rec.PullOutcome, reasonPullRefusedExclusionLost)
			}
			// The observed command status survives the refusal in both the
			// record and the diagnostic, which is the whole reason ERR-013
			// requires it printed: the process status is no longer it.
			wantCommand := 0
			if tc.wantCode != statusPullOnly {
				wantCommand = tc.wantCode
			}
			if rec.CommandExitCode == nil || *rec.CommandExitCode != wantCommand {
				t.Errorf("recorded command status = %v, want %d", rec.CommandExitCode, wantCommand)
			}
			if !strings.Contains(stderr, fmt.Sprintf("exited %d", wantCommand)) {
				t.Errorf("the diagnostic does not state the observed command status: %q", stderr)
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

// PV-T5-005: neither the generation token nor the identity triple reaches
// history.jsonl or diagnostics.log on either holder-loss path (REQ-028).
//
// Both paths are exercised in one repository, because the two write different
// records: the fail-closed one names the loss as the invocation's outcome and
// the pass-through one names it in a warning, and a leak on either would be a
// leak in the released surface.
func TestTokenNeverPersistedAfterHolderLoss(t *testing.T) {
	exclusionFlock(t)
	p := newInproc(t)
	p.rootConfig(t, "")
	w := installFakeWorker(t)
	workspace := workspaceFor(w, t)
	f := stageWrapperFixture(t, workspace)
	stageHolderLoss(t, p)
	p.script(t, "rexec-loses-the-span", "#!/bin/sh\n"+killHolderShell+"exit 0\n")

	// Pass-through first: the command runs and loses the span under itself.
	if code := run([]string{"--", "rexec-loses-the-span"}); code != 0 {
		_, stderr := p.output()
		t.Fatalf("pass-through exit status = %d, want 0 (stderr %q)", code, stderr)
	}
	// Then fail-closed: the holder dies inside synchronization instead.
	p.script(t, "rsync", `#!/bin/sh
set -u
printf '%s\n' "$*" >> "$REXEC_TEST_RSYNC_LOG"
`+killHolderShell+`
exit 0
`)
	if code := run([]string{"--", "true"}); code != statusSyncFailure {
		_, stderr := p.output()
		t.Fatalf("fail-closed exit status = %d, want %d (stderr %q)", code, statusSyncFailure, stderr)
	}

	history := readLog(t, filepath.Join(p.repo, runlog.DirName, runlog.HistoryName))
	diagnostics := readLog(t, filepath.Join(p.repo, runlog.DirName, runlog.DiagnosticsName))
	surfaces := map[string]string{"history.jsonl": history, "diagnostics.log": diagnostics}
	identity := strconv.FormatUint(f.triple.Device, 10) + " " + strconv.FormatUint(f.triple.Inode, 10)
	for surface, text := range surfaces {
		if strings.Contains(text, f.triple.Token) {
			t.Errorf("the generation token reached %s", surface)
		}
		if strings.Contains(text, identity) {
			t.Errorf("the identity triple reached %s", surface)
		}
		// Positive control: the search reaches both files, so the two negative
		// assertions above are about the values and not about an empty read.
		if !strings.Contains(text, "exclusion") {
			t.Errorf("%s carries no record of the span at all: %q", surface, text)
		}
	}
}

// PV-T4-007, #17: the wrapper's stamp-lease probe used to be
// `: >>"$stamp" 2>/dev/null`, a POSIX special builtin carrying a fallible
// redirection. A redirection failure on a special builtin is fatal to the
// non-interactive shell running it, and the wrapper reaches this probe only
// AFTER reporting its hold and reading the go-ahead: an unopenable `last-used`
// therefore killed the wrapper before "$@" ran, while the client -- which had
// already committed to starting the command -- recorded the dead shell's own
// status as the requested command's `command_exit` with execution marked
// started.
//
// A stamp path that is a directory is the deterministic reproducer: the append
// open fails EISDIR for every user, root included, so no privilege guard is
// needed. What the case pins is that the failure is CATCHABLE -- the wrapper
// exits with its own setup status 70, explains which path was unusable, and
// the requested command leaves no side effect.
func TestRunWrapperLeaseProbeFailureIsCatchableAndStartsNothing(t *testing.T) {
	requireShellTooling(t)
	workspace := t.TempDir()
	f := stageWrapperFixture(t, workspace)
	marker := filepath.Join(workspace, "command-ran")
	// The stamp operand names a DIRECTORY, so the wrapper's own append open is
	// the step that fails; every earlier step -- the hold, the report, the
	// go-ahead -- succeeds exactly as it does in a healthy invocation.
	stamp := filepath.Join(workspace, remote.WorkspaceStampName)
	if err := os.Mkdir(stamp, 0o700); err != nil {
		t.Fatalf("stage an unopenable stamp: %v", err)
	}

	argv := groupedArgv([]string{"sh", "-c", `printf 'ran' > "$0"`, marker},
		filepath.Join(workspace, scratchDirName, "rexec-inv-1"), stamp, f.hold)
	cmd := exec.Command(argv[0], argv[1:]...) // #nosec G204 -- the argv is built by the code under test.
	cmd.Stdin = f.preamble("")
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()

	if code := wrapperStatus(t, err); code != 70 {
		t.Errorf("wrapper status = %d, want 70 (stderr %q)", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "cannot open the workspace lease") {
		t.Errorf("stderr = %q, want the wrapper's own lease diagnostic", stderr.String())
	}
	if _, statErr := os.Stat(marker); statErr == nil {
		t.Error("the requested command ran although the wrapper could not lease the workspace")
	}
	// The wrapper reported its hold before the probe, so the client had already
	// answered: without the fix this stream ends with the shell's own
	// "Is a directory" diagnostic instead of the wrapper's explanation.
	if strings.Contains(stderr.String(), "Is a directory") {
		t.Errorf("the shell's own redirection diagnostic escaped to the client: %q", stderr.String())
	}
}

// PV-T4-008, #17: the wrapper's token read validated only the first line of the
// exclusion object, so an object whose bytes are a valid token FOLLOWED BY
// ANYTHING was accepted and reported as a proven hold. The workspace is
// writable by the requested command, which is precisely the party that can
// append to the descriptor a later acquirer authenticates itself against, so
// the framing rule is "exactly one token and EOF" and anything else is
// malformed (FR-031 Publication).
//
// Both framings are staged because they fail differently in shell: a further
// newline-terminated line is found by a read that SUCCEEDS, while unterminated
// trailing bytes are found only by inspecting what a FAILED read still
// assigned. The propagated triple deliberately carries the object's real device
// and inode and the token on its first line, so a refusal can only come from
// the framing and never from a mismatch.
func TestWrapperRefusesATokenWithTrailingBytes(t *testing.T) {
	requireShellTooling(t)
	for name, body := range map[string]string{
		"trailing line":                    validExclusionToken + "\nappended\n",
		"trailing bytes without a newline": validExclusionToken + "\nappended",
	} {
		t.Run(name, func(t *testing.T) {
			workspace := t.TempDir()
			object := remote.ExclusionObjectPath(workspace)
			if err := os.WriteFile(object, []byte(body), 0o600); err != nil {
				t.Fatalf("stage the appended object: %v", err)
			}
			info, err := os.Stat(object)
			if err != nil {
				t.Fatalf("stat the staged object: %v", err)
			}
			sys, ok := info.Sys().(*syscall.Stat_t)
			if !ok {
				t.Skip("the exclusion identity needs a POSIX stat")
			}
			triple := remote.IdentityTriple{Device: uint64(sys.Dev), Inode: sys.Ino, Token: validExclusionToken}
			marker := filepath.Join(t.TempDir(), "started")

			res := runWrapper(t, runGroupLeaderScript, triple, workspace, object, true,
				"sh", "-c", "printf 'started\\n' >> "+shellQuote(marker))

			if res.provenHold() || res.code != wrapperExitNoProvenHold {
				t.Errorf("wrapper status = %d, stdout %q, want a refusal at %d", res.code, res.out, wrapperExitNoProvenHold)
			}
			if _, statErr := os.Stat(marker); statErr == nil {
				t.Error("the wrapper started the requested command on an object with trailing bytes")
			}
			// Fail-closed never means repaired (D-009): the refusing party
			// leaves the bytes it refused exactly as it found them.
			if got, readErr := os.ReadFile(object); readErr != nil || string(got) != body { // #nosec G304 -- the test's own staged object.
				t.Errorf("the wrapper rewrote the object it refused: %q, %v", got, readErr)
			}
		})
	}
}

// runWrapperWithPath is [runWrapper] with stubDir prepended to PATH, so a case
// can shadow one tool the wrapper calls and stage a race against the wrapper's
// own sequence rather than against a sleep.
func runWrapperWithPath(t *testing.T, stubDir string, triple remote.IdentityTriple, workspace, object string, argv ...string) wrapperResult {
	t.Helper()
	scratch := filepath.Join(workspace, scratchDirName, "run-1")
	args := append([]string{
		"-c", runGroupLeaderScript, "rexec-group", runGroupSentinel, scratch,
		filepath.Join(workspace, remote.WorkspaceStampName), workspace, object,
		runHoldSentinel, runGoAheadLine,
		strconv.Itoa(int(remote.ExclusionOpenVerifyDeadline.Seconds())),
	}, argv...)
	cmd := exec.Command("sh", args...) // #nosec G204 -- the script is this package's own constant and every operand is this test's fixture.
	cmd.Env = append(os.Environ(), "PATH="+stubDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	cmd.Stdin = strings.NewReader(fmt.Sprintf("%d %d %s\n", triple.Device, triple.Inode, triple.Token) + runGoAheadLine + "\n")
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil && cmd.ProcessState == nil {
		t.Fatalf("run the wrapper: %v", err)
	}
	return wrapperResult{code: cmd.ProcessState.ExitCode(), out: stdout.String(), err: stderr.String()}
}

// PV-T4-009, #17: the workspace can disappear between the wrapper's open of the
// exclusion object and its shared lock on it, and the identity triple alone
// cannot see that. Device, inode and token are properties of the DESCRIPTOR and
// keep matching after the last link is gone, so a wrapper that compared only
// the triple reported a proven hold on an unlinked object -- a lock no other
// party can observe -- and ran the requested command inside a workspace an
// exclusive remover had already renamed away.
//
// The race is staged, never timed: a `flock` shim fires on exactly the wrapper's
// own `-s 7`, which happens after its descriptor exists and before its report,
// removes the workspace's object there, and then execs the real flock. Two
// successors are staged because they defeat different checks -- an object that
// is simply gone, and a replacement bootstrapped at the same path, which a
// path-existence check would accept.
//
// Cross-file contract with internal/remote's ExclusionShellFunctions and with
// [runGroupLeaderScript]: the exclusion hold is taken with exactly `flock -s 7`.
// A change to that call site silently disarms this staging.
func TestWrapperRefusesAProvenHoldOnAnUnlinkedObject(t *testing.T) {
	flockBin := exclusionFlock(t)
	requireCustodyTooling(t)
	for name, successor := range map[string]string{
		"object unlinked":           "",
		"replaced at the same path": "printf '%s\\n' cdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcd > \"$REXEC_TEST_OBJECT\"\n",
	} {
		t.Run(name, func(t *testing.T) {
			workspace := t.TempDir()
			f := stageWrapperFixture(t, workspace)
			marker := filepath.Join(t.TempDir(), "started")
			stubDir := t.TempDir()
			shim := "#!/bin/sh\ncase \"$*\" in\n\"-s 7\")\nrm -f -- \"$REXEC_TEST_OBJECT\"\n" + successor +
				";;\nesac\nexec " + shellQuote(flockBin) + " \"$@\"\n"
			if err := os.WriteFile(filepath.Join(stubDir, "flock"), []byte(shim), 0o700); err != nil { // #nosec G306 -- the shim must be executable by the test's own user.
				t.Fatalf("write the flock shim: %v", err)
			}
			t.Setenv("REXEC_TEST_OBJECT", f.object)

			res := runWrapperWithPath(t, stubDir, f.triple, workspace, f.object,
				"sh", "-c", "printf 'started\\n' >> "+shellQuote(marker))

			if res.provenHold() || res.code != wrapperExitNoProvenHold {
				t.Errorf("wrapper status = %d, stdout %q, want a refusal at %d", res.code, res.out, wrapperExitNoProvenHold)
			}
			if _, err := os.Stat(marker); err == nil {
				t.Error("the wrapper ran the requested command holding an unlinked exclusion object")
			}
		})
	}
}

// PV-T4-011, #17: the descriptor the wrapper RETAINS is opened under `command`,
// and no bare special-builtin open of the stamp survives.
//
// The released wrapper probed the stamp in a subshell and then opened the
// descriptor it keeps with a bare `exec 9>>"$stamp"`. Two different opens, so an
// entry replaced between them -- a concurrent shared holder's command swapping
// `last-used` for a directory -- passed the probe and then failed the open that
// mattered, which POSIX makes fatal to the non-interactive shell running a
// special builtin (2026-08-31 Codex re-review, F6). The wrapper had by then
// reported its hold and read the go-ahead, so the client recorded the dead
// shell's status as the command's own.
//
// This case is structural on purpose. The behavior is already pinned by
// TestRunWrapperLeaseProbeFailureIsCatchableAndStartsNothing, which now
// exercises the RETAINED open directly because the probe is gone; what no test
// process can stage is the swap window itself -- two adjacent shell builtins,
// with no external command in between to synchronize against, and no fd-limit
// substitute either, since every limit low enough to refuse fd 9 also refuses
// the descriptors the hold needs under dash. The property that removes the
// window is therefore asserted where it lives: one guarded open, no second one.
func TestRunWrapperRetainsItsLeaseThroughAGuardedOpen(t *testing.T) {
	t.Parallel()

	argv := groupedArgv([]string{"true"}, "/ws/scratch/inv", "/ws/last-used",
		wrapperHold{workspace: "/ws", object: "/ws/" + remote.ExclusionObjectName})
	script := strings.Join(argv, "\n")
	if !strings.Contains(script, `command exec 9>>"$stamp"`) {
		t.Errorf("the wrapper's retained lease open is not guarded by command:\n%s", script)
	}
	for _, bare := range []string{"\nexec 9>>\"$stamp\"", `( exec 3>>"$stamp" )`} {
		if strings.Contains(script, bare) {
			t.Errorf("the wrapper still carries the unguarded open %q:\n%s", bare, script)
		}
	}
}

func TestWrapperScratchLockFailureReportsRemedyWithoutRunningCommand(t *testing.T) {
	requireCustodyTooling(t)
	workspace := t.TempDir()
	f := stageWrapperFixture(t, workspace)
	marker := filepath.Join(workspace, "started")
	stubDir := t.TempDir()
	// Fail only the scratch lock. Directory permissions alone cannot force a
	// denial when the test runs as root.
	shim := "#!/bin/sh\nif [ \"$*\" = \"-x 8\" ]; then exit 1; fi\nexec " + shellQuote(exclusionFlock(t)) + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(stubDir, "flock"), []byte(shim), 0o700); err != nil { // #nosec G306 -- only the test user can execute this shim.
		t.Fatal(err)
	}
	res := runWrapperWithPath(t, stubDir, f.triple, workspace, f.object, "touch", marker)
	if res.code != 70 || !strings.Contains(res.err, "scratch root") || !strings.Contains(res.err, "--check") {
		t.Errorf("scratch lock failure = %d %q, want status 70 and installer remedy", res.code, res.err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Errorf("expected no command marker, got %v", err)
	}
}
