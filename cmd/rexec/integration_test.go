package main

import (
	"errors"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/L3DigitalNet/remote-execution/internal/workspace"
)

// rexecBinary is the path to the binary built once for the whole package.
var rexecBinary string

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
	cleanup := func() { _ = os.RemoveAll(dir) }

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

// unreachableConfig points rexec at a host that cannot resolve, with the
// shortest connection timeout the configuration allows.
func (s sandbox) unreachableConfig(t *testing.T) {
	t.Helper()
	s.writeConfig(t, "[default]\nhost = \""+unreachableHost+"\"\n\n[ssh]\nconnect_timeout_seconds = 1\n")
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

func TestLocalExecutionPropagatesExitStatus(t *testing.T) {
	s := newSandbox(t)

	got := s.run(t, "--local", "--", "sh", "-c", "exit 37")
	if got.code != 37 {
		t.Errorf("exit status = %d, want 37 (stderr: %s)", got.code, got.stderr)
	}
}

func TestLocalExecutionStreamsStdout(t *testing.T) {
	s := newSandbox(t)

	got := s.run(t, "--local", "--", "sh", "-c", "echo out")
	if got.code != 0 {
		t.Fatalf("exit status = %d, want 0 (stderr: %s)", got.code, got.stderr)
	}
	if !strings.Contains(got.stdout, "out") {
		t.Errorf("stdout = %q, want it to contain %q", got.stdout, "out")
	}
}

func TestLocalShellMode(t *testing.T) {
	s := newSandbox(t)

	got := s.run(t, "--local", "--shell", "echo one && exit 5")
	if got.code != 5 {
		t.Fatalf("exit status = %d, want 5 (stderr: %s)", got.code, got.stderr)
	}
	if !strings.Contains(got.stdout, "one") {
		t.Errorf("stdout = %q, want it to contain %q", got.stdout, "one")
	}
}

func TestPathPrintsWorkspacePath(t *testing.T) {
	s := newSandbox(t)

	got := s.run(t, "path")
	if got.code != 0 {
		t.Fatalf("exit status = %d, want 0 (stderr: %s)", got.code, got.stderr)
	}

	host, err := os.Hostname()
	if err != nil {
		t.Fatalf("hostname: %v", err)
	}
	id := workspace.ID(workspace.SanitizeHostname(host), s.repo)

	line := strings.TrimSpace(got.stdout)
	if !strings.Contains(line, id) {
		t.Errorf("path = %q, want it to contain workspace id %q", line, id)
	}
	if !strings.HasSuffix(line, "/worktree") {
		t.Errorf("path = %q, want it to end in /worktree", line)
	}
}

func TestUnavailableHostFallsBackLocally(t *testing.T) {
	s := newSandbox(t)
	s.unreachableConfig(t)

	got := s.run(t, "--", "sh", "-c", "echo ran > ran.txt; exit 7")

	if want := "rexec: " + unreachableHost + " unavailable; running locally\n"; !strings.Contains(got.stderr, want) {
		t.Errorf("stderr = %q, want it to contain %q", got.stderr, want)
	}
	if got.code != 7 {
		t.Errorf("exit status = %d, want the local command's 7", got.code)
	}
	if _, err := os.Stat(filepath.Join(s.repo, "ran.txt")); err != nil {
		t.Errorf("the command did not run locally: %v", err)
	}
}

func TestRemoteOnlyDoesNotRunLocally(t *testing.T) {
	s := newSandbox(t)
	s.unreachableConfig(t)

	got := s.run(t, "--remote-only", "--", "sh", "-c", "echo ran > ran.txt")

	if got.code != 20 {
		t.Errorf("exit status = %d, want 20 (ExitRemoteUnavailable); stderr: %s", got.code, got.stderr)
	}
	if _, err := os.Stat(filepath.Join(s.repo, "ran.txt")); !os.IsNotExist(err) {
		t.Errorf("--remote-only executed the command locally (stat error: %v)", err)
	}
	if strings.Contains(got.stderr, "running locally") {
		t.Errorf("stderr = %q, want no fallback diagnostic", got.stderr)
	}
}

func TestFallbackDoesNotInjectParallelism(t *testing.T) {
	s := newSandbox(t)
	s.unreachableConfig(t)

	// `printenv REXEC_JOBS` exits non-zero when the variable is unset, which is
	// exactly the assertion AC-23 needs: a fallback must not synthesize one.
	got := s.run(t, "--jobs", "8", "--", "printenv", "REXEC_JOBS")
	if got.code == 0 {
		t.Errorf("REXEC_JOBS was exported to the local fallback command: %q", got.stdout)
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
