package main

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// rexecBinary is the path to the binary built once for the whole package.
var rexecBinary string

// testScratchRoot is process-private but retains the production 12-byte path
// bound, so parallel packages and stale runner state cannot share `/tmp/rexec-s`.
var testScratchRoot string

// unreachableHost is a name that cannot resolve. Every test that exercises the
// unavailable-host paths points the configuration at it, so no test ever
// contacts a real worker host.
const unreachableHost = "rexec-invalid-host-for-tests"

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "rexec-build")
	if err != nil {
		panic(err)
	}
	// Cleanup is explicit on every path out of this function rather than
	// deferred: os.Exit does not run deferred functions, so a defer here would
	// leak the ~5 MB build directory on every `go test` invocation forever.
	testScratchRoot, err = newCompactTestScratchRoot()
	if err != nil {
		_ = os.RemoveAll(dir)
		panic(err)
	}
	cleanup := func() {
		_ = os.RemoveAll(dir)
		_ = os.RemoveAll(testScratchRoot)
	}

	rexecBinary = filepath.Join(dir, "rexec")
	build := osexec.Command("go", "build", "-o", rexecBinary, ".") // #nosec G204 -- the test builds the package under test into its own temporary directory.
	build.Stdout = os.Stderr
	build.Stderr = os.Stderr
	if err := build.Run(); err != nil {
		cleanup()
		panic("building cmd/rexec: " + err.Error())
	}

	code := m.Run()
	cleanup()
	os.Exit(code)
}

func newCompactTestScratchRoot() (string, error) {
	var token [3]byte
	for range 100 {
		if _, err := rand.Read(token[:]); err != nil {
			return "", fmt.Errorf("generate compact test scratch token: %w", err)
		}
		root := "/tmp/r" + hex.EncodeToString(token[:])
		if err := os.Mkdir(root, 0o700); err == nil {
			return root, nil
		} else if !errors.Is(err, os.ErrExist) {
			return "", fmt.Errorf("create compact test scratch root: %w", err)
		}
	}
	return "", errors.New("create compact test scratch root: exhausted collision retries")
}

// sandbox is one hermetic invocation environment: a Git repository plus private
// HOME, config and cache directories, so a test can never read the developer's
// rexec configuration, ssh configuration or workspace locks.
type sandbox struct {
	repo   string
	home   string
	config string
	cache  string
}

func newSandbox(t *testing.T) sandbox {
	t.Helper()
	if _, err := osexec.LookPath("git"); err != nil {
		t.Skip("git is required for cmd/rexec integration tests")
	}

	base := t.TempDir()
	// The path is canonicalized because workspace.Discover does the same, and
	// the workspace id is derived from the canonical root.
	base, err := filepath.EvalSymlinks(base)
	if err != nil {
		t.Fatalf("canonicalize temporary directory: %v", err)
	}

	s := sandbox{
		repo:   filepath.Join(base, "repo"),
		home:   filepath.Join(base, "home"),
		config: filepath.Join(base, "config"),
		cache:  filepath.Join(base, "cache"),
	}
	for _, dir := range []string{s.repo, s.home, s.config, s.cache} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatalf("create %s: %v", dir, err)
		}
	}

	init := osexec.Command("git", "init", "--quiet")
	init.Dir = s.repo
	init.Env = append(os.Environ(), "HOME="+s.home, "GIT_CONFIG_GLOBAL="+filepath.Join(s.home, "gitconfig"))
	if out, err := init.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	return s
}

// writeConfig installs a user configuration file at the location rexec resolves
// through os.UserConfigDir, which XDG_CONFIG_HOME redirects into the sandbox.
func (s sandbox) writeConfig(t *testing.T, body string) {
	t.Helper()
	dir := filepath.Join(s.config, "rexec")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatalf("create config directory: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(body), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
}

type result struct {
	stdout string
	stderr string
	code   int
}

// runRexec executes the built binary inside the sandbox.
func (s sandbox) run(t *testing.T, args ...string) result {
	t.Helper()

	cmd := osexec.Command(rexecBinary, args...) // #nosec G204 -- the binary is the one this test just built; args come from the test table.
	cmd.Dir = s.repo
	cmd.Env = []string{
		"HOME=" + s.home,
		"XDG_CONFIG_HOME=" + s.config,
		"XDG_CACHE_HOME=" + s.cache,
		"PATH=" + os.Getenv("PATH"),
	}
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		var exitErr *osexec.ExitError
		if !errors.As(err, &exitErr) {
			t.Fatalf("running rexec %v: %v (stderr: %s)", args, err, stderr.String())
		}
	}
	return result{stdout: stdout.String(), stderr: stderr.String(), code: cmd.ProcessState.ExitCode()}
}

// unreachableRootConfig writes a schema-1 root configuration pointing at a host
// that cannot resolve, with the shortest connection timeout the schema allows.
func (s sandbox) unreachableRootConfig(t *testing.T) {
	t.Helper()
	body := "schema = 1\n\n[remote]\nhost = \"" + unreachableHost + "\"\n\n[ssh]\nconnect_timeout_seconds = 1\n"
	if err := os.WriteFile(filepath.Join(s.repo, ".rexec.toml"), []byte(body), 0o600); err != nil {
		t.Fatalf("write root config: %v", err)
	}
}

// The released binary must have no local execution path at all. This is the
// end-to-end form of the local-start canary: the requested command would create
// ran.txt if anything ever executed it, and no fault class may.
func TestBuiltBinaryNeverExecutesLocally(t *testing.T) {
	for _, tc := range []struct {
		name       string
		args       []string
		configure  func(t *testing.T, s sandbox)
		wantStatus int
	}{
		{
			name:       "removed --local",
			args:       []string{"--local", "--", "sh", "-c", "echo ran > ran.txt"},
			configure:  func(t *testing.T, s sandbox) { s.unreachableRootConfig(t) },
			wantStatus: exitUsage,
		},
		{
			name:       "removed --remote-only",
			args:       []string{"--remote-only", "--", "sh", "-c", "echo ran > ran.txt"},
			configure:  func(t *testing.T, s sandbox) { s.unreachableRootConfig(t) },
			wantStatus: exitUsage,
		},
		{
			name:       "unreachable worker",
			args:       []string{"--", "sh", "-c", "echo ran > ran.txt"},
			configure:  func(t *testing.T, s sandbox) { s.unreachableRootConfig(t) },
			wantStatus: statusWorkerUnavailable,
		},
		{
			name:       "missing root configuration",
			args:       []string{"--", "sh", "-c", "echo ran > ran.txt"},
			configure:  func(*testing.T, sandbox) {},
			wantStatus: statusClientOrCancelled,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSandbox(t)
			tc.configure(t, s)

			got := s.run(t, tc.args...)
			if got.code != tc.wantStatus {
				t.Errorf("exit status = %d, want %d (stderr: %s)", got.code, tc.wantStatus, got.stderr)
			}
			if _, err := os.Stat(filepath.Join(s.repo, "ran.txt")); !os.IsNotExist(err) {
				t.Errorf("the requested command ran locally (stat error: %v)", err)
			}
			if strings.Contains(got.stderr, "running locally") {
				t.Errorf("stderr = %q, want no fallback diagnostic", got.stderr)
			}
		})
	}
}

// The worker owns its layout, so the released binary must not be able to print a
// workspace path it has not been told: with no reachable worker there is no
// answer, and inventing one from local configuration is exactly the authority
// schema 1 removed (IR-004).
func TestPathRequiresAWorkerForItsAnswer(t *testing.T) {
	s := newSandbox(t)
	s.unreachableRootConfig(t)

	got := s.run(t, "path")
	if got.code != statusWorkerUnavailable {
		t.Fatalf("exit status = %d, want %d (stderr: %s)", got.code, statusWorkerUnavailable, got.stderr)
	}
	if strings.TrimSpace(got.stdout) != "" {
		t.Errorf("stdout = %q, want no path when the worker never answered", got.stdout)
	}
}

func TestUsageErrors(t *testing.T) {
	s := newSandbox(t)

	for _, args := range [][]string{
		{},
		{"make"},
		{"--remote-only", "--local", "--", "make"},
		{"--jobs", "0", "--", "make"},
		{"deploy"},
	} {
		got := s.run(t, args...)
		if got.code != exitUsage {
			t.Errorf("rexec %v exit status = %d, want %d", args, got.code, exitUsage)
		}
		if !strings.Contains(got.stderr, "usage:") {
			t.Errorf("rexec %v stderr = %q, want usage text", args, got.stderr)
		}
	}
}

func TestVersion(t *testing.T) {
	s := newSandbox(t)

	got := s.run(t, "--version")
	if got.code != 0 {
		t.Fatalf("exit status = %d, want 0", got.code)
	}
	if !strings.HasPrefix(got.stdout, "rexec ") {
		t.Errorf("stdout = %q, want it to start with %q", got.stdout, "rexec ")
	}
}
