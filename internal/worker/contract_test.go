package worker

import (
	"context"
	"errors"
	"os"
	osexec "os/exec"
	"path"
	"path/filepath"
	"strings"
	"testing"

	"github.com/L3DigitalNet/rexec/internal/config"
)

// The converge transaction creates the install's process group with setsid, and
// without it the per-identity deadline cannot terminate anything. A worker that
// lacks setsid must therefore be refused by the compatibility probe with the
// distinct baseline status, before any mutation — failing mid-transaction would
// report an install failure and hide the real cause.
func TestCompatibilityProbeRequiresSetsid(t *testing.T) {
	requireWorkerPrimitives(t)

	// A PATH holding every other probed command isolates the one under test:
	// the probe can fail for no other reason.
	binDir := t.TempDir()
	link := func(cmd string, required bool) {
		t.Helper()
		resolved, err := osexec.LookPath(cmd)
		if err != nil {
			if required {
				t.Skipf("worker baseline command %q is unavailable", cmd)
			}
			return
		}
		if err := os.Symlink(resolved, filepath.Join(binDir, cmd)); err != nil {
			t.Fatalf("link %s: %v", cmd, err)
		}
	}
	for _, cmd := range []string{"sh", "flock", "base64", "df", "mkdir", "mv", "rm", "sed", "awk", "uname", "tr", "head", "cat"} {
		link(cmd, true)
	}
	for _, cmd := range []string{"getconf", "nproc"} {
		link(cmd, false)
	}
	if err := os.WriteFile(filepath.Join(binDir, "mise"), []byte(fakeMiseScript), 0o755); err != nil { //nolint:gosec // fixture helper must be executable
		t.Fatalf("write fake mise: %v", err)
	}
	// The manifest is never reached while a command is missing; it only has to
	// exist for the run that proves the probe gets past the command loop.
	rootScratch := t.TempDir()
	manifest := filepath.Join(t.TempDir(), "manifest")
	if err := os.WriteFile(manifest, []byte("record="+CompatibilityRecord+"\nroot_scratch="+rootScratch+"\n"), 0o600); err != nil {
		t.Fatalf("write manifest: %v", err)
	}

	probe := func() (int, string) {
		t.Helper()
		argv := CompatibilityArgv(manifest)
		cmd := osexec.Command(argv[0], argv[1:]...) //nolint:gosec // fixture executes this package's own script
		cmd.Env = []string{"PATH=" + binDir}
		var stderr strings.Builder
		cmd.Stderr = &stderr
		err := cmd.Run()
		var exitErr *osexec.ExitError
		switch {
		case err == nil:
			return 0, stderr.String()
		case errors.As(err, &exitErr):
			return exitErr.ExitCode(), stderr.String()
		default:
			t.Fatalf("run probe: %v", err)
			return 0, ""
		}
	}

	code, stderr := probe()
	if code != statusBaseline {
		t.Fatalf("probe without setsid exited %d, want the baseline status %d (stderr=%q)", code, statusBaseline, stderr)
	}
	if !strings.Contains(stderr, "setsid") {
		t.Fatalf("the diagnostic does not name the missing command: %q", stderr)
	}

	link("setsid", true)
	if code, stderr = probe(); code != 0 {
		t.Fatalf("probe with setsid present exited %d (stderr=%q)", code, stderr)
	}
}

func validLayout() Layout {
	return Layout{
		Workspaces: "/srv/rexec/workspaces",
		Scratch:    "/srv/rexec/s",
		Tools:      "/srv/rexec/" + StoreSchema + "/tools",
		Receipts:   "/srv/rexec/" + StoreSchema + "/receipts",
		Cache:      "/srv/rexec/cache",
		Temp:       "/srv/rexec/" + StoreSchema + "/tmp",
		LockPath:   "/srv/rexec/locks/cold-install.lock",
	}
}

func validRecord() map[string]string {
	l := validLayout()
	return map[string]string{
		"record":          CompatibilityRecord,
		"baseline_schema": BaselineSchema,
		"protocol_schema": ProtocolSchema,
		"store_schema":    StoreSchema,
		"receipt_schema":  ReceiptSchema,
		"layout_schema":   LayoutSchema,
		"mise_version":    config.MiseVersion,
		"platform":        "linux-x86_64",
		"backends":        "aqua,cargo,core,gem,github,go,http,npm,pipx",
		"root_workspaces": l.Workspaces,
		"root_scratch":    l.Scratch,
		"root_tools":      l.Tools,
		"root_receipts":   l.Receipts,
		"root_cache":      l.Cache,
		"root_temp":       l.Temp,
		"lock_path":       l.LockPath,
		"cpu_online":      "40",
		"cpu_affinity":    "40",
		"cpu_quota":       "0",
		"free_bytes":      "107374182400",
	}
}

// The standalone installer ships without Go. Check its static fields against
// the client constants and add only the live facts the SSH probe would supply.
func TestInstallerManifest(t *testing.T) {
	if _, err := osexec.LookPath("bash"); err != nil {
		t.Skip("the Debian installer requires Bash")
	}
	const installer = "../../scripts/install-worker.sh"
	script, err := os.ReadFile(installer)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(script), "\nmise_version="+config.MiseVersion+"\n") {
		t.Fatalf("installer must pin mise %s", config.MiseVersion)
	}
	out, err := osexec.Command("bash", installer, "--manifest").Output()
	if err != nil {
		t.Fatal(err)
	}
	fields := validRecord()
	live := make(map[string]string)
	for _, key := range []string{"mise_version", "platform", "cpu_online", "cpu_affinity", "cpu_quota", "free_bytes"} {
		live[key] = fields[key]
	}
	c, err := ParseCompatibility(append(out, renderRecord(live)...))
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Validate(RequiredBackends(goldenTools(t))); err != nil {
		t.Fatal(err)
	}
	if c.Layout != validLayout() {
		t.Fatalf("unexpected installer layout: %+v", c.Layout)
	}
}

func renderRecord(fields map[string]string) []byte {
	var b strings.Builder
	for key, value := range fields {
		b.WriteString(key)
		b.WriteString("=")
		b.WriteString(value)
		b.WriteString("\n")
	}
	return []byte(b.String())
}

func TestParseCompatibilityAcceptsCompleteRecord(t *testing.T) {
	c, err := ParseCompatibility(renderRecord(validRecord()))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if err := c.Validate([]string{"core", "aqua"}); err != nil {
		t.Fatalf("validate: %v", err)
	}
	if c.CPUOnline != 40 || c.FreeBytes != 107374182400 {
		t.Fatalf("live facts lost: %+v", c)
	}
	if c.Layout != validLayout() {
		t.Fatalf("layout mismatch: %+v", c.Layout)
	}
}

func TestParseCompatibilityRejectsMalformedRecords(t *testing.T) {
	cases := map[string]func(map[string]string) []byte{
		"missing key": func(f map[string]string) []byte {
			delete(f, "root_scratch")
			return renderRecord(f)
		},
		"unknown key": func(f map[string]string) []byte {
			f["unexpected_field"] = "1"
			return renderRecord(f)
		},
		"duplicate key": func(f map[string]string) []byte {
			return append(renderRecord(f), []byte("store_schema=store-v2\n")...)
		},
		"not key=value": func(f map[string]string) []byte {
			return append(renderRecord(f), []byte("garbage line\n")...)
		},
		"non-numeric cpu": func(f map[string]string) []byte {
			f["cpu_online"] = "many"
			return renderRecord(f)
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := ParseCompatibility(mutate(validRecord()))
			if got := ReasonOf(err); got != ReasonCompatibilityMalformed {
				t.Fatalf("reason = %q, want %q (err=%v)", got, ReasonCompatibilityMalformed, err)
			}
		})
	}
}

// Exact equality is the compatibility contract: this table asserts that a
// single differing character in any compared field blocks mutation, including
// the case where the worker is *newer* than the client.
func TestCompatibilityRequiresExactEquality(t *testing.T) {
	cases := map[string]string{
		"record":          "worker-compatibility-v1",
		"baseline_schema": BaselineSchema + "x",
		"protocol_schema": "client-protocol-v1",
		"store_schema":    "store-v1",
		"receipt_schema":  "receipt-v2",
		"layout_schema":   "worker-layout-v0",
		"mise_version":    "2026.8.4",
	}
	for field, value := range cases {
		t.Run(field, func(t *testing.T) {
			fields := validRecord()
			fields[field] = value
			c, err := ParseCompatibility(renderRecord(fields))
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			err = c.Validate(nil)
			if got := ReasonOf(err); got != ReasonCompatibilityMismatch {
				t.Fatalf("reason = %q, want %q (err=%v)", got, ReasonCompatibilityMismatch, err)
			}
			if !strings.Contains(err.Error(), field) {
				t.Fatalf("diagnostic does not name the field: %v", err)
			}
		})
	}
}

func TestCompatibilityProbeRejectsUnusableScratchRoots(t *testing.T) {
	w := newFakeWorker(t)
	target := t.TempDir()
	file := filepath.Join(t.TempDir(), "scratch-file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatalf("write scratch file: %v", err)
	}
	link := filepath.Join(t.TempDir(), "scratch-link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatalf("symlink scratch root: %v", err)
	}
	for name, root := range map[string]string{
		"missing":       filepath.Join(t.TempDir(), "missing"),
		"regular file":  file,
		"symbolic link": link,
	} {
		t.Run(name, func(t *testing.T) {
			manifest := w.writeManifest(map[string]string{"root_scratch": root})
			transport := &localTransport{worker: w}
			var stdout, stderr strings.Builder
			code, err := transport.Run(context.Background(), Op{
				Name: "compatibility", Argv: CompatibilityArgv(manifest), Stdout: &stdout, Stderr: &stderr,
			})
			if err != nil {
				t.Fatalf("compatibility probe transport: %v", err)
			}
			if code != statusBaseline {
				t.Errorf("compatibility probe with %s scratch root exited %d, want %d", name, code, statusBaseline)
			}
			if !strings.Contains(stderr.String(), "scratch root") {
				t.Errorf("compatibility probe stderr = %q, want scratch-root diagnostic", stderr.String())
			}
		})
	}
}

func TestCompatibilityRejectsUnsupportedPlatformAndBackend(t *testing.T) {
	fields := validRecord()
	fields["platform"] = "plan9-386"
	c, _ := ParseCompatibility(renderRecord(fields))
	if got := ReasonOf(c.Validate(nil)); got != ReasonCompatibilityMismatch {
		t.Fatalf("platform reason = %q", got)
	}

	fields = validRecord()
	fields["backends"] = "core,npm"
	c, _ = ParseCompatibility(renderRecord(fields))
	err := c.Validate([]string{"core", "http"})
	if got := ReasonOf(err); got != ReasonBackendUnsupported {
		t.Fatalf("backend reason = %q (err=%v)", got, err)
	}
}

// A worker whose store roots belong to another schema generation must be
// refused outright: reinterpreting those bytes is what FR-016 forbids, and it
// is also how a rollback would be corrupted.
func TestLayoutRejectsForeignStoreSchemaRoots(t *testing.T) {
	l := validLayout()
	l.Receipts = "/srv/rexec/store-v0/receipts"
	if got := ReasonOf(l.Validate()); got != ReasonStoreSchemaMismatch {
		t.Fatalf("reason = %q", got)
	}
}

func TestLayoutRejectsUnsafeRoots(t *testing.T) {
	cases := map[string]func(*Layout){
		"relative":                          func(l *Layout) { l.Tools = "relative/" + StoreSchema + "/tools" },
		"unclean":                           func(l *Layout) { l.Cache = "/srv/rexec/../rexec/cache" },
		"newline":                           func(l *Layout) { l.Workspaces = "/srv/rexec/work\nspaces" },
		"empty":                             func(l *Layout) { l.LockPath = "" },
		"root only":                         func(l *Layout) { l.Cache = "/" },
		"scratch over byte bound":           func(l *Layout) { l.Scratch = "/srv/rexec/ss" },
		"multibyte scratch over byte bound": func(l *Layout) { l.Scratch = "/srv/réxec/s" },
		"scratch overlaps workspaces":       func(l *Layout) { l.Scratch = "/srv/rexec/workspaces/s" },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			l := validLayout()
			mutate(&l)
			err := l.Validate()
			if r := ReasonOf(err); r != ReasonLayoutInvalid && r != ReasonStoreSchemaMismatch {
				t.Fatalf("reason = %q (err=%v)", r, err)
			}
		})
	}
}

func TestScratchPathUsesBoundedOpaqueIdentityTokens(t *testing.T) {
	l := validLayout()
	workspace := "repo-abc0123456789.client-a"
	invocation := "invocation-0123456789abcdef"
	got, err := l.ScratchPath(workspace, invocation)
	if err != nil {
		t.Fatalf("ScratchPath(%q, %q): %v", workspace, invocation, err)
	}
	if want := "/srv/rexec/s/301b90a189/7ed6e73b"; got != want {
		t.Errorf("ScratchPath(%q, %q) = %q, want %q", workspace, invocation, got, want)
	}
	if len(got) > 32 {
		t.Errorf("len(ScratchPath(%q, %q)) = %d, want at most 32 bytes", workspace, invocation, len(got))
	}
	other, err := l.ScratchPath(workspace+"-other", invocation)
	if err != nil {
		t.Fatalf("ScratchPath(other workspace): %v", err)
	}
	if path.Dir(other) == path.Dir(got) {
		t.Errorf("distinct workspaces share scratch namespace %q", path.Dir(got))
	}
}

func TestScratchPathCountsMultibyteRootsInBytes(t *testing.T) {
	l := validLayout()
	l.Scratch = "/srv/réxe/s"
	if err := l.Validate(); err != nil {
		t.Fatalf("Validate() rejected a 12-byte multibyte scratch root: %v", err)
	}
	got, err := l.ScratchPath("repo-multibyte.pc", "invocation-multibyte")
	if err != nil {
		t.Fatalf("ScratchPath(): %v", err)
	}
	if len(got) != 32 {
		t.Errorf("len(ScratchPath()) = %d bytes, want the exact 32-byte maximum (%q)", len(got), got)
	}
}

// The workspace identity is the only path component a client contributes, so
// every escape shape must fail before it can be joined onto a worker root.
func TestWorkspacePathContainment(t *testing.T) {
	l := validLayout()
	good, err := l.WorkspacePath("repo-a1b2c3.host")
	if err != nil {
		t.Fatalf("valid identity rejected: %v", err)
	}
	if want := path.Join(l.Workspaces, "repo-a1b2c3.host"); good != want {
		t.Fatalf("path = %q, want %q", good, want)
	}
	for _, bad := range []string{"", "..", ".", "../escape", "a/b", "/abs", "with space", "nul\x00", "new\nline", strings.Repeat("x", 200)} {
		if _, err := l.WorkspacePath(bad); ReasonOf(err) != ReasonWorkspaceUnsafe {
			t.Fatalf("identity %q was accepted or misclassified: %v", bad, err)
		}
	}
}

func TestToolAndReceiptPathsRejectMalformedDigest(t *testing.T) {
	l := validLayout()
	for _, bad := range []string{"", "../etc", strings.Repeat("g", 64), strings.Repeat("a", 63)} {
		if _, err := l.ToolPath(bad); ReasonOf(err) != ReasonProtocolMalformed {
			t.Fatalf("tool digest %q accepted", bad)
		}
		if _, err := l.ReceiptPath(bad); ReasonOf(err) != ReasonProtocolMalformed {
			t.Fatalf("receipt digest %q accepted", bad)
		}
	}
}
