package worker

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	osexec "os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/L3DigitalNet/rexec/internal/config"
)

// The fixtures in this file stand in for a worker without SSH, a network or a
// real mise. They deliberately execute the production scripts from protocol.go
// through a POSIX shell against a temporary filesystem, because the properties
// under proof — advisory locking, atomic publication, process-group termination,
// residue after interruption — live in those scripts and cannot be demonstrated
// by a Go mock that merely returns canned strings.

// requireWorkerPrimitives skips when the host lacks the baseline commands the
// worker contract assumes. The gate host is Linux with GNU coreutils and
// util-linux; a developer on another platform gets a skip rather than a
// misleading failure.
func requireWorkerPrimitives(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skipf("worker transaction fixtures require a POSIX worker baseline; GOOS=%s", runtime.GOOS)
	}
	for _, cmd := range []string{"sh", "flock", "setsid", "base64", "df", "grep", "mv", "sed", "awk"} {
		if _, err := osexec.LookPath(cmd); err != nil {
			t.Skipf("worker baseline command %q is unavailable", cmd)
		}
	}
}

// fakeWorker is a temporary worker filesystem plus a fake mise on PATH.
type fakeWorker struct {
	t      *testing.T
	root   string
	binDir string
	layout Layout
}

func newFakeWorker(t *testing.T) *fakeWorker {
	t.Helper()
	requireWorkerPrimitives(t)

	// A short root keeps the generated socket-free paths well inside PATH_MAX
	// even when the test name is long.
	root, err := os.MkdirTemp("", "rexec-worker")
	if err != nil {
		t.Fatalf("temp worker root: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })

	scratch := newCompactFixtureScratchRoot(t)
	w := &fakeWorker{
		t:      t,
		root:   root,
		binDir: filepath.Join(root, "bin"),
		layout: Layout{
			Workspaces: filepath.Join(root, "workspaces"),
			Scratch:    scratch,
			Tools:      filepath.Join(root, StoreSchema, "tools"),
			Receipts:   filepath.Join(root, StoreSchema, "receipts"),
			Cache:      filepath.Join(root, "cache"),
			Temp:       filepath.Join(root, StoreSchema, "tmp"),
			LockPath:   filepath.Join(root, "locks", "cold-install.lock"),
		},
	}
	for _, dir := range []string{w.binDir, w.layout.Workspaces, w.layout.Scratch, w.layout.Tools, w.layout.Receipts, w.layout.Cache, w.layout.Temp, filepath.Dir(w.layout.LockPath)} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatalf("create %s: %v", dir, err)
		}
	}
	w.writeFakeMise()
	w.configureMise(nil)
	return w
}

func newCompactFixtureScratchRoot(t *testing.T) string {
	t.Helper()
	var token [3]byte
	for range 100 {
		if _, err := rand.Read(token[:]); err != nil {
			t.Fatalf("generate compact fixture scratch token: %v", err)
		}
		root := "/tmp/w" + hex.EncodeToString(token[:])
		if err := os.Mkdir(root, 0o700); err == nil {
			t.Cleanup(func() { _ = os.RemoveAll(root) })
			return root
		} else if !errors.Is(err, os.ErrExist) {
			t.Fatalf("create compact fixture scratch root: %v", err)
		}
	}
	t.Fatal("create compact fixture scratch root: exhausted collision retries")
	return ""
}

// fakeMiseScript emulates only the three mise behaviors the transaction depends
// on: consuming the generated configuration, reporting where the tool landed,
// and reporting its version. Its knobs come from a file beside the worker root
// so that one script serves every case without the transport having to forward
// test-specific environment.
const fakeMiseScript = `#!/bin/sh
set -u
# The knob file sits beside this script's own bin directory, so it is
# found even for probes that set no MISE_* environment at all.
knobs="$(dirname "$0")/../fake-mise.env"
FAKE_RC=0
FAKE_SLEEP=0
FAKE_EVIDENCE=""
FAKE_VERSION="2026.8.3"
FAKE_WHERE_ESCAPE=""
FAKE_ARCHIVE_LINK=0
[ -r "$knobs" ] && . "$knobs"

case "${1:-}" in
  --version)
    printf 'mise %s linux-x64\n' "$FAKE_VERSION"
    exit 0
    ;;
  where)
    # The install location is derived from the query, not from the generated
    # configuration: a real mise resolves both from the same declaration, and
    # deriving it here keeps the fixture honest for names that TOML escapes.
    spec="$2"
    name=${spec%@*}
    name=${name##*:}
    version=${spec##*@}
    if [ -n "$FAKE_WHERE_ESCAPE" ]; then printf '%s\n' "$FAKE_WHERE_ESCAPE"; exit 0; fi
    dir="$MISE_DATA_DIR/installs/$name/$version"
    if [ "$name" = rust ]; then
      # The observed mise 2026.8.3 rust layout: rustup homes default outside the
      # data dir, the install entry is an absolute link to $CARGO_HOME/bin
      # holding proxies, and the real binaries sit in a triple-suffixed
      # toolchain directory.
      home="$(dirname "$0")/../home"
      cargo="${CARGO_HOME:-$home/.cargo}"
      rustup="${RUSTUP_HOME:-$home/.rustup}"
      toolchain="$rustup/toolchains/$version-x86_64-unknown-linux-gnu"
      mkdir -p "$cargo/bin" "$toolchain/bin" "$(dirname "$dir")"
      printf '#!/bin/sh\necho rustup-proxy\n' > "$cargo/bin/rustc"
      printf '#!/bin/sh\necho rustc %s\n' "$version" > "$toolchain/bin/rustc"
      chmod +x "$cargo/bin/rustc" "$toolchain/bin/rustc"
      ln -s "$cargo/bin" "$dir"
      printf '%s\n' "$dir"
      exit 0
    fi
    if [ "$FAKE_ARCHIVE_LINK" -ne 0 ]; then
      archive="$MISE_DATA_DIR/http-tarballs/$name-$version"
      mkdir -p "$archive/bin" "$(dirname "$dir")"
      printf '#!/bin/sh\necho %s\n' "$version" > "$archive/bin/tool"
      chmod +x "$archive/bin/tool"
      target="$archive"
      [ "$FAKE_ARCHIVE_LINK" -eq 2 ] && target="../../http-tarballs/$name-$version"
      ln -s "$target" "$dir"
      printf '%s\n' "$dir"
      exit 0
    fi
    mkdir -p "$dir/bin"
    printf '#!/bin/sh\necho %s\n' "$version" > "$dir/bin/tool"
    chmod +x "$dir/bin/tool"
    printf '%s\n' "$dir"
    exit 0
    ;;
  install)
    printf 'x\n' >> "$MISE_CACHE_DIR/../install-count"
    # The generated configuration is the only input: parse the single tool key
    # and version out of it exactly as a real install would consume it.
    [ -s "$MISE_CONFIG_FILE" ] || { printf 'fake mise: empty configuration\n' >&2; exit 2; }
    if [ "$FAKE_SLEEP" -gt 0 ]; then
      sleep "$FAKE_SLEEP" &
      child=$!
      printf '%s\n' "$child" > "$MISE_DATA_DIR/../grandchild.pid"
      wait "$child"
    fi
    [ -n "$FAKE_EVIDENCE" ] && printf '%s\n' "$FAKE_EVIDENCE" >&2
    if [ "$FAKE_RC" -ne 0 ]; then
      printf 'fake mise: install failed\n' >&2
      exit "$FAKE_RC"
    fi
    exit 0
    ;;
esac
exit 0
`

func (w *fakeWorker) writeFakeMise() {
	w.t.Helper()
	path := filepath.Join(w.binDir, "mise")
	if err := os.WriteFile(path, []byte(fakeMiseScript), 0o755); err != nil { //nolint:gosec // fixture helper must be executable
		w.t.Fatalf("write fake mise: %v", err)
	}
}

// configureMise sets the fake installer's knobs for the next invocation.
func (w *fakeWorker) configureMise(knobs map[string]string) {
	w.t.Helper()
	var b strings.Builder
	for name, value := range knobs {
		fmt.Fprintf(&b, "%s='%s'\n", name, value)
	}
	if err := os.WriteFile(filepath.Join(w.root, "fake-mise.env"), []byte(b.String()), 0o600); err != nil {
		w.t.Fatalf("write fake mise knobs: %v", err)
	}
}

// writeManifest publishes an operator-style baseline manifest for the
// compatibility probe. Overrides replace individual declarations so a test can
// simulate a drifted baseline.
func (w *fakeWorker) writeManifest(overrides map[string]string) string {
	w.t.Helper()
	fields := map[string]string{
		"record":          CompatibilityRecord,
		"baseline_schema": BaselineSchema,
		"protocol_schema": ProtocolSchema,
		"store_schema":    StoreSchema,
		"receipt_schema":  ReceiptSchema,
		"layout_schema":   LayoutSchema,
		"backends":        "aqua,cargo,core,gem,github,go,http,npm,pipx",
		"root_workspaces": w.layout.Workspaces,
		"root_scratch":    w.layout.Scratch,
		"root_tools":      w.layout.Tools,
		"root_receipts":   w.layout.Receipts,
		"root_cache":      w.layout.Cache,
		"root_temp":       w.layout.Temp,
		"lock_path":       w.layout.LockPath,
	}
	maps.Copy(fields, overrides)
	var b strings.Builder
	for _, key := range []string{
		"record", "baseline_schema", "protocol_schema", "store_schema", "receipt_schema",
		"layout_schema", "backends", "root_workspaces", "root_scratch", "root_tools", "root_receipts",
		"root_cache", "root_temp", "lock_path",
	} {
		fmt.Fprintf(&b, "%s=%s\n", key, fields[key])
	}
	path := filepath.Join(w.root, "manifest")
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		w.t.Fatalf("write manifest: %v", err)
	}
	return path
}

func (w *fakeWorker) receiptPath(id Identity) string {
	return filepath.Join(w.layout.Receipts, id.Digest()+".json")
}

func (w *fakeWorker) toolPath(id Identity) string {
	return filepath.Join(w.layout.Tools, id.Digest())
}

// localTransport runs a protocol Op in a local shell instead of over SSH. It is
// the adapter seam the production transport also implements, so the scripts and
// the client handshake are exercised exactly as deployed.
type localTransport struct {
	worker *fakeWorker

	mu    sync.Mutex
	pgids []int
}

func (t *localTransport) Run(ctx context.Context, op Op) (int, error) {
	if len(op.Argv) == 0 {
		return 0, errors.New("empty argv")
	}
	cmd := osexec.CommandContext(ctx, op.Argv[0], op.Argv[1:]...) //nolint:gosec // fixture executes this package's own scripts
	cmd.Env = append(os.Environ(), "PATH="+t.worker.binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	cmd.Stdin = op.Stdin
	cmd.Stdout = op.Stdout
	cmd.Stderr = op.Stderr
	// The shell gets its own process group just as sshd would give it a session,
	// so the channel-loss proofs can deliver SIGHUP to the whole transaction the
	// way sshd does without signalling the test binary itself.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second

	if err := cmd.Start(); err != nil {
		return 0, err
	}
	t.mu.Lock()
	t.pgids = append(t.pgids, cmd.Process.Pid)
	t.mu.Unlock()

	err := cmd.Wait()
	var exitErr *osexec.ExitError
	switch {
	case err == nil:
		return 0, nil
	case errors.As(err, &exitErr):
		if status, ok := exitErr.Sys().(syscall.WaitStatus); ok && status.Signaled() {
			return 0, fmt.Errorf("shell killed by %v", status.Signal())
		}
		return exitErr.ExitCode(), nil
	default:
		return 0, err
	}
}

// lastPGID reports the process group of the most recently started operation,
// used by the channel-loss proof to deliver SIGHUP the way sshd would.
func (t *localTransport) lastPGID() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.pgids) == 0 {
		return 0
	}
	return t.pgids[len(t.pgids)-1]
}

func (w *fakeWorker) transport() *localTransport { return &localTransport{worker: w} }

func (w *fakeWorker) converger() *Converger {
	return &Converger{
		Transport: w.transport(),
		Layout:    w.layout,
		Params:    testParams(),
		Now:       func() time.Time { return time.Unix(1_770_000_000, 0) },
	}
}

// testParams keeps the production bounds' shape while shrinking the deadline so
// that timeout behavior is provable in seconds rather than in half an hour.
func testParams() ConvergeParams {
	return ConvergeParams{DeadlineSeconds: 2, GraceSeconds: 1, MinFreeKiB: 1}
}

// scriptedTransport answers protocol operations from canned lines. It covers
// the malformed and hostile responses a real worker script cannot be made to
// produce.
type scriptedTransport struct {
	warmOut    string
	warmCode   int
	convergeFn func(op Op) (int, error)
}

func (s *scriptedTransport) Run(_ context.Context, op Op) (int, error) {
	switch op.Name {
	case "activation-bins-validate":
		return statusOK, nil
	case "warm":
		if op.Stdout != nil {
			_, _ = io.WriteString(op.Stdout, s.warmOut)
		}
		return s.warmCode, nil
	case "converge":
		if s.convergeFn == nil {
			return statusInstallFail, nil
		}
		return s.convergeFn(op)
	default:
		return 0, fmt.Errorf("unexpected op %q", op.Name)
	}
}

// testCompatibility is a validated record matching the fake worker.
func (w *fakeWorker) compatibility() Compatibility {
	return Compatibility{
		Record:         CompatibilityRecord,
		BaselineSchema: BaselineSchema,
		ProtocolSchema: ProtocolSchema,
		StoreSchema:    StoreSchema,
		ReceiptSchema:  ReceiptSchema,
		LayoutSchema:   LayoutSchema,
		MiseVersion:    config.MiseVersion,
		Platform:       "linux-x86_64",
		Backends:       []string{"aqua", "cargo", "core", "gem", "github", "go", "http", "npm", "pipx"},
		Layout:         w.layout,
		CPUOnline:      8,
		CPUAffinity:    8,
		FreeBytes:      1 << 40,
	}
}

// coreTool builds a frozen core declaration for tests.
func coreTool(name, version string) config.Tool {
	return config.Tool{
		Key:       name,
		Backend:   config.BackendCore,
		Name:      name,
		Version:   version,
		Mechanism: config.MechanismBackendRegistry,
	}
}
