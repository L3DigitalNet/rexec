package remote

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The FR-039 case table. Every base is a private directory under t.TempDir(),
// and the invoking uid and pid liveness are injected through
// ControlDirOptions, so a foreign owner is simulated by claiming a uid that
// does not own the fixture rather than by needing root to chown it.

const (
	testControlPID     = 4242
	testControlLivePID = 1000
	testControlDeadPID = 77
)

func testControlOptions(runtimeDir, fallback string) ControlDirOptions {
	return ControlDirOptions{
		RuntimeDir:   runtimeDir,
		FallbackBase: fallback,
		UID:          os.Getuid(),
		PID:          testControlPID,
		PIDAlive:     func(pid int) bool { return pid == testControlLivePID || pid == testControlPID },
	}
}

// mkdirMode creates dir with exactly mode, which a plain Mkdir cannot promise
// under an arbitrary umask.
func mkdirMode(t *testing.T, dir string, mode os.FileMode) string {
	t.Helper()
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatalf("Mkdir(%q) = %v", dir, err)
	}
	if err := os.Chmod(dir, mode); err != nil {
		t.Fatalf("Chmod(%q, %o) = %v", dir, mode, err)
	}
	return dir
}

// testRoot returns a short private fixture root directly under /tmp.
// t.TempDir() is not used: it lives under $TMPDIR and embeds the test name,
// which on the remote worker already exceeds the 90-byte socket budget, so
// every candidate would be rejected for length instead of the planted reason.
func testRoot(t *testing.T) string {
	t.Helper()
	root, err := os.MkdirTemp("/tmp", "rxcd")
	if err != nil {
		t.Fatalf("MkdirTemp(/tmp) = %v", err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(root); err != nil {
			t.Errorf("RemoveAll(%q) = %v", root, err)
		}
	})
	return root
}

// baseOfLength returns a private 0700 directory whose absolute path is exactly
// n bytes long.
func baseOfLength(t *testing.T, n int) string {
	t.Helper()
	root := testRoot(t)
	pad := n - len(root) - 1
	if pad < 1 {
		t.Fatalf("fixture root %q is %d bytes, too long to build a %d-byte base", root, len(root), n)
	}
	return mkdirMode(t, filepath.Join(root, strings.Repeat("p", pad)), 0o700)
}

// makeSocket leaves a socket inode at path, as a killed master would.
func makeSocket(t *testing.T, path string) {
	t.Helper()
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatalf("ListenUnix(%q) = %v", path, err)
	}
	l.SetUnlinkOnClose(false)
	if err := l.Close(); err != nil {
		t.Fatalf("Close(%q) = %v", path, err)
	}
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// The worst-case rendered socket path is base + "/rexec-mux-4242-" + a
// ten-digit random component + "/s": 16 + 10 + 2 = 28 bytes after the base.
func TestControlDirSocketBudgetBoundary(t *testing.T) {
	const overhead = len("/rexec-mux-4242-") + 10 + len("/s")
	for _, tc := range []struct {
		name        string
		socketLen   int
		wantRuntime bool
	}{
		{name: "90 bytes accepted", socketLen: 90, wantRuntime: true},
		{name: "91 bytes falls through", socketLen: 91, wantRuntime: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runtimeDir := baseOfLength(t, tc.socketLen-overhead)
			fallback := mkdirMode(t, filepath.Join(testRoot(t), "fb"), 0o700)
			opts := testControlOptions(runtimeDir, fallback)

			got, _, err := selectControlBase(opts)
			if err != nil {
				t.Fatalf("selectControlBase(%d-byte socket path) error = %v", tc.socketLen, err)
			}
			want := fallback
			if tc.wantRuntime {
				want = runtimeDir
			}
			if got != want {
				t.Errorf("selectControlBase(%d-byte socket path) = %q, want %q", tc.socketLen, got, want)
			}

			dir, err := CreateControlDir(opts)
			if err != nil {
				t.Fatalf("CreateControlDir(%d-byte socket path) error = %v", tc.socketLen, err)
			}
			t.Cleanup(func() { _ = dir.Remove() })
			if n := len(dir.SocketPath); n > ControlSocketMaxBytes {
				t.Errorf("CreateControlDir().SocketPath = %q (%d bytes), want at most %d", dir.SocketPath, n, ControlSocketMaxBytes)
			}
		})
	}
}

func TestControlDirRuntimeDirRejectionsFallThrough(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, root string) string
		uid   func() int
	}{
		{name: "unset", setup: func(*testing.T, string) string { return "" }},
		{name: "relative", setup: func(t *testing.T, root string) string {
			mkdirMode(t, filepath.Join(root, "rel"), 0o700)
			t.Chdir(root)
			return "rel"
		}},
		{name: "missing", setup: func(_ *testing.T, root string) string { return filepath.Join(root, "absent") }},
		{name: "not a directory", setup: func(t *testing.T, root string) string {
			p := filepath.Join(root, "file")
			if err := os.WriteFile(p, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			return p
		}},
		{name: "symlink", setup: func(t *testing.T, root string) string {
			target := mkdirMode(t, filepath.Join(root, "real"), 0o700)
			link := filepath.Join(root, "link")
			if err := os.Symlink(target, link); err != nil {
				t.Fatal(err)
			}
			return link
		}},
		{
			name:  "foreign-owned",
			setup: func(t *testing.T, root string) string { return mkdirMode(t, filepath.Join(root, "x"), 0o700) },
			uid:   func() int { return os.Getuid() + 1 },
		},
		{name: "group-accessible", setup: func(t *testing.T, root string) string {
			return mkdirMode(t, filepath.Join(root, "x"), 0o750)
		}},
		{name: "other-accessible", setup: func(t *testing.T, root string) string {
			return mkdirMode(t, filepath.Join(root, "x"), 0o705)
		}},
		{name: "contains a space", setup: func(t *testing.T, root string) string {
			return mkdirMode(t, filepath.Join(root, "a b"), 0o700)
		}},
		{name: "contains a percent", setup: func(t *testing.T, root string) string {
			return mkdirMode(t, filepath.Join(root, "a%b"), 0o700)
		}},
		{name: "renders too long", setup: func(t *testing.T, _ string) string {
			return baseOfLength(t, 90-len("/rexec-mux-4242-")-10-len("/s")+1)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := testRoot(t)
			runtimeDir := tc.setup(t, root)
			fallback := mkdirMode(t, filepath.Join(root, "fb"), 0o700)
			opts := testControlOptions(runtimeDir, fallback)
			if tc.uid != nil {
				opts.UID = tc.uid()
			}

			got, rejected, err := selectControlBase(opts)
			if err != nil {
				t.Fatalf("selectControlBase(RuntimeDir=%q) error = %v, want fallback %q", runtimeDir, err, fallback)
			}
			if got != fallback {
				t.Errorf("selectControlBase(RuntimeDir=%q) = %q, want fallback %q", runtimeDir, got, fallback)
			}
			if len(rejected) != 1 || !strings.Contains(rejected[0], "XDG_RUNTIME_DIR") {
				t.Errorf("selectControlBase(RuntimeDir=%q) rejections = %q, want one $XDG_RUNTIME_DIR reason", runtimeDir, rejected)
			}
		})
	}
}

func TestControlDirFallbackStickyRule(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mode   os.FileMode
		usable bool
	}{
		{name: "private", mode: 0o700, usable: true},
		{name: "other-writable sticky", mode: 0o777 | os.ModeSticky, usable: true},
		{name: "other-writable without sticky", mode: 0o777, usable: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fallback := mkdirMode(t, filepath.Join(testRoot(t), "fb"), tc.mode)
			got, _, err := selectControlBase(testControlOptions("", fallback))
			if tc.usable && (err != nil || got != fallback) {
				t.Errorf("selectControlBase(fallback mode %v) = %q, %v; want %q, nil", tc.mode, got, err, fallback)
			}
			if !tc.usable && !errors.Is(err, ErrNoControlBase) {
				t.Errorf("selectControlBase(fallback mode %v) = %q, %v; want ErrNoControlBase", tc.mode, got, err)
			}
		})
	}
}

func TestControlDirNoUsableCandidateFailsClosed(t *testing.T) {
	root := testRoot(t)
	fallback := mkdirMode(t, filepath.Join(root, "fb"), 0o777)
	opts := testControlOptions("relative/path", fallback)

	dir, err := CreateControlDir(opts)
	if !errors.Is(err, ErrNoControlBase) {
		t.Fatalf("CreateControlDir(no usable candidate) = %+v, %v; want ErrNoControlBase", dir, err)
	}
	if entries, _ := os.ReadDir(fallback); len(entries) != 0 {
		t.Errorf("CreateControlDir(no usable candidate) left %d entries in %q, want none", len(entries), fallback)
	}
}

var controlDirName = regexp.MustCompile(`^rexec-mux-4242-[0-9]{1,10}$`)

func TestControlDirCreatesVerifiedPrivateDirectory(t *testing.T) {
	runtimeDir := mkdirMode(t, filepath.Join(testRoot(t), "run"), 0o700)
	opts := testControlOptions(runtimeDir, "/nonexistent-fallback")

	dir, err := CreateControlDir(opts)
	if err != nil {
		t.Fatalf("CreateControlDir() error = %v", err)
	}
	if dir.Base != runtimeDir {
		t.Errorf("CreateControlDir().Base = %q, want %q", dir.Base, runtimeDir)
	}
	if filepath.Dir(dir.Path) != runtimeDir || !controlDirName.MatchString(filepath.Base(dir.Path)) {
		t.Errorf("CreateControlDir().Path = %q, want %s/rexec-mux-4242-{random}", dir.Path, runtimeDir)
	}
	if dir.SocketPath != dir.Path+"/s" {
		t.Errorf("CreateControlDir().SocketPath = %q, want %q", dir.SocketPath, dir.Path+"/s")
	}
	info, err := os.Lstat(dir.Path)
	if err != nil {
		t.Fatalf("Lstat(%q) = %v", dir.Path, err)
	}
	if !info.IsDir() || info.Mode()&(os.ModePerm|os.ModeSticky|os.ModeSetuid|os.ModeSetgid) != 0o700 {
		t.Errorf("control directory mode = %v, want a 0700 directory", info.Mode())
	}

	second, err := CreateControlDir(opts)
	if err != nil {
		t.Fatalf("second CreateControlDir() error = %v", err)
	}
	if second.Path == dir.Path {
		t.Errorf("two CreateControlDir() calls with one pid both returned %q, want distinct exclusive names", dir.Path)
	}

	makeSocket(t, dir.SocketPath)
	makeSocket(t, dir.SocketPath+".AbCdEf0123")
	for _, d := range []*ControlDir{dir, second} {
		if err := d.Remove(); err != nil {
			t.Errorf("Remove(%q) = %v, want nil", d.Path, err)
		}
		if exists(d.Path) {
			t.Errorf("Remove(%q) left the directory behind", d.Path)
		}
		if err := d.Remove(); err != nil {
			t.Errorf("second Remove(%q) = %v, want nil for an already removed directory", d.Path, err)
		}
	}
}

func TestControlDirRemoveRefusesUnexpectedContent(t *testing.T) {
	runtimeDir := mkdirMode(t, filepath.Join(testRoot(t), "run"), 0o700)
	dir, err := CreateControlDir(testControlOptions(runtimeDir, ""))
	if err != nil {
		t.Fatalf("CreateControlDir() error = %v", err)
	}
	stray := filepath.Join(dir.Path, "notes")
	if err := os.WriteFile(stray, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := dir.Remove(); err == nil {
		t.Errorf("Remove(%q with a regular file child) = nil, want an error", dir.Path)
	}
	if !exists(stray) {
		t.Errorf("Remove(%q) deleted the unexpected child %q", dir.Path, stray)
	}
}

// Creation succeeds through the fallback (which carries no ownership rule),
// but the new directory is owned by the real uid, not the claimed one, so
// verification must reject it and leave nothing behind.
func TestControlDirVerificationRejectsWrongOwner(t *testing.T) {
	fallback := mkdirMode(t, filepath.Join(testRoot(t), "fb"), 0o700)
	opts := testControlOptions("", fallback)
	opts.UID = os.Getuid() + 1

	dir, err := CreateControlDir(opts)
	if !errors.Is(err, ErrControlDirUnverified) {
		t.Fatalf("CreateControlDir(foreign uid) = %+v, %v; want ErrControlDirUnverified", dir, err)
	}
	if entries, _ := os.ReadDir(fallback); len(entries) != 0 {
		t.Errorf("CreateControlDir(foreign uid) left %d entries in %q, want none", len(entries), fallback)
	}
}

func TestControlDirVerificationRejectsWrongModeAndType(t *testing.T) {
	root := testRoot(t)
	good := mkdirMode(t, filepath.Join(root, "good"), 0o700)
	link := filepath.Join(root, "link")
	if err := os.Symlink(good, link); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		path string
		ok   bool
	}{
		{name: "0700 directory", path: good, ok: true},
		{name: "0755 directory", path: mkdirMode(t, filepath.Join(root, "wide"), 0o755)},
		{name: "0750 directory", path: mkdirMode(t, filepath.Join(root, "group"), 0o750)},
		{name: "0600 directory", path: mkdirMode(t, filepath.Join(root, "noexec"), 0o600)},
		{name: "sticky 0700 directory", path: mkdirMode(t, filepath.Join(root, "sticky"), 0o700|os.ModeSticky)},
		{name: "symlink to 0700 directory", path: link},
		{name: "regular file", path: file},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := verifyControlDir(tc.path, os.Getuid())
			if tc.ok && err != nil {
				t.Errorf("verifyControlDir(%q) = %v, want nil", tc.path, err)
			}
			if !tc.ok && !errors.Is(err, ErrControlDirUnverified) {
				t.Errorf("verifyControlDir(%q) = %v, want ErrControlDirUnverified", tc.path, err)
			}
		})
	}
}

// sweepFixture plants one entry per FR-039 sweep rule under a fresh base and
// reports which paths the sweep must remove and which it must leave.
type sweepFixture struct {
	base    string
	removed []string
	kept    []string
}

func plantSweepFixture(t *testing.T) sweepFixture {
	t.Helper()
	root := testRoot(t)
	base := mkdirMode(t, filepath.Join(root, "base"), 0o700)
	f := sweepFixture{base: base}
	entry := func(name string) string { return filepath.Join(base, name) }

	// Residue of a SIGKILLed invocation: the socket and an OpenSSH temporary
	// bind name, under a dead pid.
	dead := mkdirMode(t, entry("rexec-mux-77-1234567890"), 0o700)
	makeSocket(t, filepath.Join(dead, "s"))
	makeSocket(t, filepath.Join(dead, "s.Xy12"))
	f.removed = append(f.removed, dead)

	// A killed invocation that died before its master bound anything.
	empty := mkdirMode(t, entry("rexec-mux-77-5"), 0o700)
	f.removed = append(f.removed, empty)

	live := mkdirMode(t, entry("rexec-mux-1000-42"), 0o700)
	makeSocket(t, filepath.Join(live, "s"))
	f.kept = append(f.kept, live, filepath.Join(live, "s"))

	// The symlink target looks exactly like dead residue; only following the
	// link could reach it.
	target := mkdirMode(t, filepath.Join(root, "target"), 0o700)
	makeSocket(t, filepath.Join(target, "s"))
	link := entry("rexec-mux-77-43")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	f.kept = append(f.kept, link, target, filepath.Join(target, "s"))

	wide := mkdirMode(t, entry("rexec-mux-77-44"), 0o755)
	makeSocket(t, filepath.Join(wide, "s"))
	f.kept = append(f.kept, wide, filepath.Join(wide, "s"))

	unexpected := mkdirMode(t, entry("rexec-mux-77-45"), 0o700)
	makeSocket(t, filepath.Join(unexpected, "s"))
	if err := os.WriteFile(filepath.Join(unexpected, "notes"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	f.kept = append(f.kept, unexpected, filepath.Join(unexpected, "s"), filepath.Join(unexpected, "notes"))

	// A child named like a socket but holding its own socket: the sweep must
	// not descend into it, so the whole entry survives.
	nested := mkdirMode(t, entry("rexec-mux-77-46"), 0o700)
	sub := mkdirMode(t, filepath.Join(nested, "s"), 0o700)
	makeSocket(t, filepath.Join(sub, "s"))
	f.kept = append(f.kept, nested, filepath.Join(sub, "s"))

	fileNamedS := mkdirMode(t, entry("rexec-mux-77-47"), 0o700)
	if err := os.WriteFile(filepath.Join(fileNamedS, "s"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	f.kept = append(f.kept, filepath.Join(fileNamedS, "s"))

	socketNamedOther := mkdirMode(t, entry("rexec-mux-77-48"), 0o700)
	makeSocket(t, filepath.Join(socketNamedOther, "sx"))
	f.kept = append(f.kept, filepath.Join(socketNamedOther, "sx"))

	for _, name := range []string{
		"rexec-mux-77", "rexec-mux-77-", "rexec-mux-77-12x", "rexec-mux-abc-1",
		"rexec-mux-077-1", "rexec-mux-0-1", "rexec-mux-77-12345678901", "xrexec-mux-77-1", "other",
	} {
		d := mkdirMode(t, entry(name), 0o700)
		f.kept = append(f.kept, d)
	}
	return f
}

func (f sweepFixture) check(t *testing.T, removed, kept []string) {
	t.Helper()
	for _, p := range removed {
		if exists(p) {
			t.Errorf("sweep left %q, want it removed", p)
		}
	}
	for _, p := range kept {
		if !exists(p) {
			t.Errorf("sweep removed %q, want it untouched", p)
		}
	}
}

func TestControlDirSweepRemovesOnlyDeadResidue(t *testing.T) {
	f := plantSweepFixture(t)
	diags := sweepControlResidue(f.base, testControlOptions("", ""))
	if len(diags) != 0 {
		t.Errorf("sweepControlResidue() diagnostics = %q, want none", diags)
	}
	f.check(t, f.removed, f.kept)
}

func TestControlDirSweepLeavesForeignOwnedResidue(t *testing.T) {
	f := plantSweepFixture(t)
	opts := testControlOptions("", "")
	opts.UID = os.Getuid() + 1
	sweepControlResidue(f.base, opts)
	f.check(t, nil, append(f.removed, f.kept...))
}

func TestControlDirSweepRemovalFailureIsDiagnostic(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores the directory permission this case relies on")
	}
	base := mkdirMode(t, filepath.Join(testRoot(t), "base"), 0o700)
	dead := mkdirMode(t, filepath.Join(base, "rexec-mux-77-9"), 0o700)
	makeSocket(t, filepath.Join(dead, "s"))
	// Without write permission on the base the residue's rmdir must fail.
	if err := os.Chmod(base, 0o500); err != nil { //nolint:gosec // the fault under test is an unwritable base directory
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(base, 0o700) }) //nolint:gosec // restores the fixture directory so cleanup can remove it

	diags := sweepControlResidue(base, testControlOptions("", ""))
	if len(diags) != 1 || !strings.Contains(diags[0], dead) {
		t.Errorf("sweepControlResidue(unwritable base) diagnostics = %q, want one naming %q", diags, dead)
	}
}

func TestControlDirCreateSweepsTheChosenBase(t *testing.T) {
	runtimeDir := mkdirMode(t, filepath.Join(testRoot(t), "run"), 0o700)
	dead := mkdirMode(t, filepath.Join(runtimeDir, "rexec-mux-77-1"), 0o700)
	makeSocket(t, filepath.Join(dead, "s"))
	live := mkdirMode(t, filepath.Join(runtimeDir, "rexec-mux-1000-1"), 0o700)

	dir, err := CreateControlDir(testControlOptions(runtimeDir, ""))
	if err != nil {
		t.Fatalf("CreateControlDir() error = %v", err)
	}
	t.Cleanup(func() { _ = dir.Remove() })
	if exists(dead) {
		t.Errorf("CreateControlDir() left dead residue %q", dead)
	}
	if !exists(live) {
		t.Errorf("CreateControlDir() removed live directory %q", live)
	}
}

// $TMPDIR is never a candidate (D-023): the production options read only
// $XDG_RUNTIME_DIR and fix the fallback at /tmp.
func TestControlDirDefaultOptionsIgnoreTMPDIR(t *testing.T) {
	tmpdir := testRoot(t)
	t.Setenv("TMPDIR", tmpdir)
	t.Setenv("XDG_RUNTIME_DIR", "/run/user/example")

	opts := DefaultControlDirOptions()
	if opts.RuntimeDir != "/run/user/example" || opts.FallbackBase != "/tmp" {
		t.Errorf("DefaultControlDirOptions() = RuntimeDir %q, FallbackBase %q; want %q, %q",
			opts.RuntimeDir, opts.FallbackBase, "/run/user/example", "/tmp")
	}
	if opts.UID != os.Getuid() || opts.PID != os.Getpid() || opts.PIDAlive == nil {
		t.Errorf("DefaultControlDirOptions() = UID %d, PID %d, PIDAlive set %t; want %d, %d, true",
			opts.UID, opts.PID, opts.PIDAlive != nil, os.Getuid(), os.Getpid())
	}

	t.Setenv("XDG_RUNTIME_DIR", "")
	if got, _, err := selectControlBase(DefaultControlDirOptions()); err == nil && got == tmpdir {
		t.Errorf("selectControlBase(default options) = %q, the $TMPDIR value", got)
	}
}

func TestControlDirProcessAlive(t *testing.T) {
	if !processAlive(os.Getpid()) {
		t.Errorf("processAlive(own pid %d) = false, want true", os.Getpid())
	}
	// Above Linux's pid_max ceiling of 2^22, so no process can hold it.
	if processAlive(1 << 30) {
		t.Errorf("processAlive(%d) = true, want false", 1<<30)
	}
}
