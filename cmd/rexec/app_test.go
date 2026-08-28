package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/L3DigitalNet/remote-execution/internal/remote"
)

func TestNewAppDiscoversWorkspace(t *testing.T) {
	p := newInproc(t)

	a, err := newApp()
	if err != nil {
		t.Fatalf("newApp: %v", err)
	}
	if a.ws.Root != p.repo {
		t.Errorf("repository root = %q, want %q", a.ws.Root, p.repo)
	}
	if a.ws.RelDir != "." {
		t.Errorf("relative directory = %q, want %q", a.ws.RelDir, ".")
	}
	if a.cfg.Host != fakeHost {
		t.Errorf("host = %q, want %q", a.cfg.Host, fakeHost)
	}
	if a.id == "" || a.sourceHost == "" || a.client == nil {
		t.Errorf("app is incompletely assembled: %+v", a)
	}
}

func TestNewAppFailsOutsideGitRepository(t *testing.T) {
	newInproc(t)
	t.Chdir(t.TempDir())

	if _, err := newApp(); err == nil {
		t.Fatal("newApp outside a Git repository succeeded, want an error")
	}
}

func TestNewAppFailsOnMalformedConfig(t *testing.T) {
	p := newInproc(t)
	p.writeConfig(t, "this is not TOML =\n")

	if _, err := newApp(); err == nil {
		t.Fatal("newApp with a malformed configuration succeeded, want an error")
	}
}

func TestUserConfigPathFollowsXDG(t *testing.T) {
	p := newInproc(t)

	got, err := userConfigPath()
	if err != nil {
		t.Fatalf("userConfigPath: %v", err)
	}
	if want := filepath.Join(p.config, "rexec", "config.toml"); got != want {
		t.Errorf("userConfigPath = %q, want %q", got, want)
	}
}

func TestLockPathFollowsXDG(t *testing.T) {
	p := newInproc(t)
	a := newTestApp(t)

	got, err := a.lockPath()
	if err != nil {
		t.Fatalf("lockPath: %v", err)
	}
	if want := filepath.Join(p.cache, "rexec", "locks", a.id+".lock"); got != want {
		t.Errorf("lockPath = %q, want %q", got, want)
	}
}

func TestResolveRemoteHome(t *testing.T) {
	p := newInproc(t)
	a := newTestApp(t)

	home, err := a.resolveRemoteHome(context.Background())
	if err != nil {
		t.Fatalf("resolveRemoteHome: %v", err)
	}
	if home != p.home {
		t.Errorf("remote home = %q, want %q", home, p.home)
	}
}

// A relative $HOME cannot be handed to internal/safety, so it is rejected at
// the probe rather than being joined into a path that only looks absolute.
func TestResolveRemoteHomeRejectsRelativeAnswer(t *testing.T) {
	newInproc(t)
	t.Setenv("REXEC_TEST_BAD_HOME", "1")
	a := newTestApp(t)

	_, err := a.resolveRemoteHome(context.Background())
	if err == nil {
		t.Fatal("a relative remote $HOME was accepted")
	}
	if !strings.Contains(err.Error(), "not an absolute path") {
		t.Errorf("err = %v, want it to name the absolute-path requirement", err)
	}
}

func TestResolveRemoteHomeReportsTransportFailure(t *testing.T) {
	newInproc(t)
	a := newTestApp(t)
	t.Setenv("REXEC_TEST_SSH_FAIL", "1")

	if _, err := a.resolveRemoteHome(context.Background()); err == nil {
		t.Fatal("resolveRemoteHome succeeded with a failing transport")
	}
}

func TestPathsProbesHomeOnlyForTildeRoots(t *testing.T) {
	for _, tc := range []struct {
		name      string
		config    string
		wantProbe bool
	}{
		{"tilde roots probe home", "", true},
		{
			name:      "absolute roots skip the probe",
			config:    "remote_state_root = \"/srv/state\"\nremote_cache_root = \"/srv/cache\"\n",
			wantProbe: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newInproc(t)
			if tc.config != "" {
				p.writeConfig(t, "[default]\nhost = \""+fakeHost+"\"\n"+tc.config)
			}
			a := newTestApp(t)

			paths, err := a.paths(context.Background())
			if err != nil {
				t.Fatalf("paths: %v", err)
			}
			if !strings.HasSuffix(paths.Worktree, "/worktree") {
				t.Errorf("worktree = %q, want it to end in /worktree", paths.Worktree)
			}
			if !strings.Contains(paths.CacheDir, a.id) {
				t.Errorf("cache dir = %q, want it to contain the workspace id %q", paths.CacheDir, a.id)
			}
			probed := strings.Contains(p.sshCommands(t), "$HOME")
			if probed != tc.wantProbe {
				t.Errorf("probed remote $HOME = %v, want %v", probed, tc.wantProbe)
			}
		})
	}
}

func TestPathsRejectsUnsupportedTildeForm(t *testing.T) {
	p := newInproc(t)
	p.writeConfig(t, "[default]\nhost = \""+fakeHost+"\"\nremote_state_root = \"~other/state\"\n")
	a := newTestApp(t)

	_, err := a.paths(context.Background())
	if err == nil {
		t.Fatal("a ~user remote root was accepted")
	}
	if !strings.Contains(err.Error(), "remote_state_root") {
		t.Errorf("err = %v, want it to name the offending setting", err)
	}
}

func TestRemoteOutputTreatsNonZeroExitAsFailure(t *testing.T) {
	newInproc(t)
	a := newTestApp(t)

	_, err := a.remoteOutput(context.Background(), []string{"sh", "-c", "echo boom >&2; exit 3"})
	if err == nil {
		t.Fatal("a probe that exited 3 was reported as success")
	}
	var re *remote.Error
	if !errors.As(err, &re) || re.Kind != remote.RemoteExit {
		t.Fatalf("err = %v, want a remote.Error of kind RemoteExit", err)
	}
	if !strings.Contains(re.Error(), "boom") {
		t.Errorf("err = %v, want it to carry the probe's stderr", re)
	}
}

// remoteStatus is the opposite contract: the exit status is the answer, so a
// non-zero probe is data rather than an error.
func TestRemoteStatusReturnsExitStatusAsData(t *testing.T) {
	newInproc(t)
	a := newTestApp(t)

	code, out, err := a.remoteStatus(context.Background(), []string{"sh", "-c", "echo detail; exit 1"})
	if err != nil {
		t.Fatalf("remoteStatus: %v", err)
	}
	if code != 1 {
		t.Errorf("code = %d, want 1", code)
	}
	if out != "detail" {
		t.Errorf("out = %q, want %q", out, "detail")
	}
}

func TestRemoteStatusFallsBackToStderr(t *testing.T) {
	newInproc(t)
	a := newTestApp(t)

	_, out, err := a.remoteStatus(context.Background(), []string{"sh", "-c", "echo problem >&2; exit 2"})
	if err != nil {
		t.Fatalf("remoteStatus: %v", err)
	}
	if out != "problem" {
		t.Errorf("out = %q, want the captured stderr %q", out, "problem")
	}
}

func TestRemoteStatusReportsTransportFailure(t *testing.T) {
	newInproc(t)
	a := newTestApp(t)
	t.Setenv("PATH", t.TempDir()) // no ssh at all: the client cannot start

	if _, _, err := a.remoteStatus(context.Background(), []string{"true"}); err == nil {
		t.Fatal("remoteStatus succeeded with no ssh on PATH")
	}
}

func TestSSHBaseExcludesTheRemoteCommand(t *testing.T) {
	newInproc(t)
	a := newTestApp(t)

	base := a.sshBase(false)
	if len(base) == 0 || base[0] != "ssh" {
		t.Fatalf("sshBase = %v, want it to start with ssh", base)
	}
	if base[len(base)-1] != fakeHost {
		t.Errorf("sshBase = %v, want it to end with the host alias", base)
	}
	if !strings.Contains(strings.Join(base, " "), "BatchMode=yes") {
		t.Errorf("sshBase = %v, want BatchMode enabled", base)
	}
	if slices.Contains(base, "-t") {
		t.Errorf("sshBase(false) = %v, want no tty request", base)
	}
}

// An interactive provisioning run needs a tty on the remote side: without one
// sudo has nowhere to print its password prompt and the run appears to hang.
func TestSSHBaseAllocatesATTYOnlyWhenInteractive(t *testing.T) {
	newInproc(t)
	a := newTestApp(t)

	base := a.sshBase(true)
	if len(base) < 2 || base[0] != "ssh" || base[1] != "-t" {
		t.Fatalf("sshBase(true) = %v, want ssh -t first", base)
	}
	if base[len(base)-1] != fakeHost {
		t.Errorf("sshBase(true) = %v, want it to end with the host alias", base)
	}
	// Everything the non-interactive base carries must survive the insertion.
	plain := a.sshBase(false)
	if got := slices.Delete(slices.Clone(base), 1, 2); !slices.Equal(got, plain) {
		t.Errorf("sshBase(true) without -t = %v, want %v", got, plain)
	}
}

// The terminal test drives the tty request, the Interactive flag handed to
// internal/provision, and — destructively — whether `rexec reclaim` may prompt
// instead of demanding --yes. /dev/null is the case that matters: it is a
// character device but not a terminal, and the mode-bit test this replaced said
// yes to it, so an unattended `reclaim </dev/null` prompted nobody and exited 0
// (M9).
func TestStdinIsTerminal(t *testing.T) {
	charDevice, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatalf("open %s: %v", os.DevNull, err)
	}
	t.Cleanup(func() { _ = charDevice.Close() })

	// A pty master is the only terminal a test can rely on having: the test
	// binary's own stdin is a pipe or a file under `go test`.
	terminal, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	if err != nil {
		t.Skipf("no pty available to prove the positive case: %v", err)
	}
	t.Cleanup(func() { _ = terminal.Close() })

	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	t.Cleanup(func() {
		_ = reader.Close()
		_ = writer.Close()
	})

	closed, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatalf("open %s: %v", os.DevNull, err)
	}
	if err := closed.Close(); err != nil {
		t.Fatalf("close %s: %v", os.DevNull, err)
	}

	for _, tc := range []struct {
		name  string
		stdin *os.File
		want  bool
	}{
		{name: "terminal", stdin: terminal, want: true},
		// A character device that is not a terminal. Nobody can answer a
		// prompt on it, so it must not be treated as an operator.
		{name: "character device", stdin: charDevice, want: false},
		{name: "pipe", stdin: reader, want: false},
		{name: "unusable descriptor", stdin: closed, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			previous := os.Stdin
			os.Stdin = tc.stdin
			t.Cleanup(func() { os.Stdin = previous })

			if got := stdinIsTerminal(); got != tc.want {
				t.Errorf("stdinIsTerminal() = %v, want %v", got, tc.want)
			}
		})
	}
}

// newTestApp builds the app the harness's configuration describes, failing the
// test rather than returning an error, since every caller needs a usable app.
func newTestApp(t *testing.T) *app {
	t.Helper()
	a, err := newApp()
	if err != nil {
		t.Fatalf("newApp: %v", err)
	}
	return a
}
