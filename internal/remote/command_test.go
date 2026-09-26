package remote

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	iexec "github.com/L3DigitalNet/rexec/internal/exec"
)

func TestBuildCommand(t *testing.T) {
	tests := []struct {
		name string
		cmd  Command
		want string
	}{
		{
			name: "argv only",
			cmd:  Command{Argv: []string{"make", "test"}},
			want: `make test`,
		},
		{
			name: "directory prefix",
			cmd:  Command{Dir: "/srv/rexec/ws/repo", Argv: []string{"ls"}},
			want: `cd /srv/rexec/ws/repo && ls`,
		},
		{
			name: "environment is sorted for stable output",
			cmd: Command{
				Dir:  "/w",
				Env:  map[string]string{"UV_CACHE_DIR": "/c/uv", "REXEC_JOBS": "16"},
				Argv: []string{"uv", "run", "pytest"},
			},
			want: `cd /w && REXEC_JOBS=16 UV_CACHE_DIR=/c/uv uv run pytest`,
		},
		{
			name: "empty argument survives",
			cmd:  Command{Argv: []string{"echo", ""}},
			want: `echo ''`,
		},
		{
			name: "metacharacters in arguments are inert",
			cmd:  Command{Argv: []string{"echo", "a; rm -rf /", "$(id)", "`id`", "x|y", "*"}},
			want: `echo 'a; rm -rf /' '$(id)' '` + "`id`" + `' 'x|y' '*'`,
		},
		{
			name: "embedded single quote in argument",
			cmd:  Command{Argv: []string{"echo", "it's"}},
			want: `echo 'it'\''s'`,
		},
		{
			name: "environment value with metacharacters is quoted",
			cmd: Command{
				Env:  map[string]string{"X": "a b; rm -rf / '$(id)'"},
				Argv: []string{"env"},
			},
			want: `X='a b; rm -rf / '\''$(id)'\''' env`,
		},
		{
			name: "empty environment value",
			cmd:  Command{Env: map[string]string{"X": ""}, Argv: []string{"env"}},
			want: `X='' env`,
		},
		{
			name: "directory with spaces and quotes",
			cmd:  Command{Dir: "/srv/it's here", Argv: []string{"pwd"}},
			want: `cd '/srv/it'\''s here' && pwd`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := BuildCommand(tc.cmd)
			if err != nil {
				t.Fatalf("BuildCommand() error = %v", err)
			}
			if got != tc.want {
				t.Errorf("BuildCommand() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestBuildCommandRejects(t *testing.T) {
	tests := []struct {
		name string
		cmd  Command
	}{
		{name: "empty argv", cmd: Command{Dir: "/w"}},
		{name: "empty env name", cmd: Command{Env: map[string]string{"": "v"}, Argv: []string{"x"}}},
		{name: "env name with equals", cmd: Command{Env: map[string]string{"A=B": "v"}, Argv: []string{"x"}}},
		{name: "env name with space", cmd: Command{Env: map[string]string{"A B": "v"}, Argv: []string{"x"}}},
		{name: "env name starting with digit", cmd: Command{Env: map[string]string{"1A": "v"}, Argv: []string{"x"}}},
		{name: "env name with metacharacter", cmd: Command{Env: map[string]string{"A;id": "v"}, Argv: []string{"x"}}},
		{name: "env name with dash", cmd: Command{Env: map[string]string{"A-B": "v"}, Argv: []string{"x"}}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := BuildCommand(tc.cmd)
			if !errors.Is(err, ErrInvalidCommand) {
				t.Fatalf("BuildCommand() = %q, %v; want ErrInvalidCommand", got, err)
			}
		})
	}
}

func TestBuildCommandAcceptsUnderscoreNames(t *testing.T) {
	got, err := BuildCommand(Command{
		Env:  map[string]string{"_X9": "v"},
		Argv: []string{"x"},
	})
	if err != nil {
		t.Fatalf("BuildCommand() error = %v", err)
	}
	if got != `_X9=v x` {
		t.Errorf("BuildCommand() = %q", got)
	}
}

// shRunner stands in for the ssh transport: it drops the ssh options and host
// and executes the generated remote command string with the local /bin/sh, so
// quoting and environment scoping are verified against a real POSIX shell.
type shRunner struct{}

func (s shRunner) argv(c iexec.Cmd) []string {
	return []string{"sh", "-c", c.Argv[len(c.Argv)-1]}
}

func (s shRunner) Run(ctx context.Context, c iexec.Cmd) (int, error) {
	c.Argv = s.argv(c)
	return iexec.Run(ctx, c)
}

func (s shRunner) Output(ctx context.Context, c iexec.Cmd) (string, int, error) {
	c.Argv = s.argv(c)
	return iexec.Output(ctx, c)
}

func (s shRunner) Start(ctx context.Context, c iexec.Cmd) (iexec.Process, error) {
	c.Argv = s.argv(c)
	return iexec.Start(ctx, c)
}

func TestRunThroughRealShell(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no POSIX shell available")
	}

	tests := []struct {
		name string
		cmd  Command
		want string
	}{
		{
			name: "argument boundaries and metacharacters preserved",
			cmd:  Command{Argv: []string{"printf", "[%s]", "a b", "$(id)", "it's", ""}},
			want: `[a b][$(id)][it's][]`,
		},
		{
			name: "environment reaches the command",
			cmd: Command{
				Env:  map[string]string{"REXEC_JOBS": "16", "ODD": "a b'c"},
				Argv: []string{"sh", "-c", `printf '%s|%s' "$REXEC_JOBS" "$ODD"`},
			},
			want: `16|a b'c`,
		},
		{
			name: "working directory applied",
			cmd:  Command{Dir: "/", Argv: []string{"pwd"}},
			want: "/\n",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var out, errOut strings.Builder
			tc.cmd.Stdout = &out
			tc.cmd.Stderr = &errOut
			c := testClient(shRunner{})
			code, err := c.Run(context.Background(), tc.cmd)
			if err != nil {
				t.Fatalf("Run() = %v (stderr %q)", err, errOut.String())
			}
			if code != 0 {
				t.Fatalf("exit code = %d (stderr %q)", code, errOut.String())
			}
			if out.String() != tc.want {
				t.Errorf("stdout = %q, want %q", out.String(), tc.want)
			}
		})
	}
}

func TestRunThroughRealShellPropagatesExitCode(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no POSIX shell available")
	}
	var out, errOut strings.Builder
	code, err := testClient(shRunner{}).Run(context.Background(), Command{
		Argv:   []string{"sh", "-c", "exit 7"},
		Stdout: &out,
		Stderr: &errOut,
	})
	if err != nil {
		t.Fatalf("Run() = %v", err)
	}
	if code != 7 {
		t.Errorf("code = %d, want 7", code)
	}
}

func TestEnsureDirsAndRemoveThroughRealShell(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no POSIX shell available")
	}
	if _, err := exec.LookPath("realpath"); err != nil {
		t.Skip("no realpath available")
	}
	root := t.TempDir()
	c := testClient(shRunner{})

	target := root + "/ws/repo abc"
	if err := c.EnsureDirs(context.Background(), target); err != nil {
		t.Fatalf("EnsureDirs() = %v", err)
	}
	if err := c.RemoveUnderRoot(context.Background(), root, "ws/repo abc"); err != nil {
		t.Fatalf("RemoveUnderRoot() = %v", err)
	}
	if _, err := exec.Command("test", "-d", target).Output(); err == nil { // #nosec G204 -- test intentionally runs a generated command string through sh.
		t.Errorf("%q still exists after removal", target)
	}
	// The root itself must survive: only the validated subtree is removed.
	if err := exec.Command("test", "-d", root+"/ws").Run(); err != nil { // #nosec G204 -- test intentionally runs a generated command string through sh.
		t.Errorf("parent directory %q was removed", root+"/ws")
	}
}

func TestRemoveUnderRootRefusesAncestorSymlinkEscape(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no POSIX shell available")
	}
	if _, err := exec.LookPath("realpath"); err != nil {
		t.Skip("no realpath available")
	}

	root := t.TempDir()
	external := t.TempDir()
	victim := external + "/must-survive"
	if err := os.WriteFile(victim, []byte("sentinel"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(external, root+"/escape"); err != nil {
		t.Fatal(err)
	}

	err := testClient(shRunner{}).RemoveUnderRoot(context.Background(), root, "escape/must-survive")
	if KindOf(err) != RemoteExit {
		t.Fatalf("RemoveUnderRoot() = %v (kind %v), want remote refusal", err, KindOf(err))
	}
	if got, readErr := os.ReadFile(victim); readErr != nil || string(got) != "sentinel" { // #nosec G304 -- victim is inside the test sandbox.
		t.Fatalf("outside victim changed: content %q, err %v", got, readErr)
	}
	if err := testClient(shRunner{}).RemoveUnderRoot(context.Background(), root, "escape/missing"); KindOf(err) != RemoteExit {
		t.Fatalf("missing target through outside symlink = %v (kind %v), want remote refusal", err, KindOf(err))
	}
}

func TestRemoveUnderRootMissingPathSemantics(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no POSIX shell available")
	}
	if _, err := exec.LookPath("realpath"); err != nil {
		t.Skip("no realpath available")
	}

	root := t.TempDir()
	if err := testClient(shRunner{}).RemoveUnderRoot(context.Background(), root, "missing"); err != nil {
		t.Fatalf("missing target below existing root = %v, want idempotent success", err)
	}
	missingRoot := root + "/missing-root"
	if err := testClient(shRunner{}).RemoveUnderRoot(context.Background(), missingRoot, "target"); err != nil {
		t.Fatalf("missing root = %v, want idempotent success", err)
	}
}

func TestArtifactIsDirUnderRoot(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "directory"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "file"), []byte("payload"), 0o600); err != nil {
		t.Fatal(err)
	}
	client := testClient(shRunner{})
	rootAlias := filepath.Join(t.TempDir(), "root-alias")
	if err := os.Symlink(root, rootAlias); err != nil {
		t.Fatal(err)
	}
	if got, err := client.ArtifactIsDirUnderRoot(t.Context(), rootAlias, "directory"); err != nil || !got {
		t.Errorf("ArtifactIsDirUnderRoot(aliased root, directory) = (%t, %v), want (true, nil)", got, err)
	}
	for relative, want := range map[string]bool{"directory": true, "file": false} {
		got, err := client.ArtifactIsDirUnderRoot(t.Context(), root, filepath.Join(root, relative))
		if err != nil || got != want {
			t.Errorf("ArtifactIsDirUnderRoot(%s) = (%t, %v), want (%t, nil)", relative, got, err, want)
		}
	}
	if _, err := client.ArtifactIsDirUnderRoot(t.Context(), root, filepath.Join(root, "missing")); KindOf(err) != RemoteExit {
		t.Errorf("ArtifactIsDirUnderRoot(missing) error = %v, want RemoteExit", err)
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "outside")); err != nil {
		t.Fatal(err)
	}
	if _, err := client.ArtifactIsDirUnderRoot(t.Context(), root, filepath.Join(root, "outside")); KindOf(err) != RemoteExit {
		t.Errorf("ArtifactIsDirUnderRoot(outside) error = %v, want RemoteExit", err)
	}
}

func TestResolveUnderRootUsesCanonicalContainment(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no POSIX shell available")
	}
	if _, err := exec.LookPath("realpath"); err != nil {
		t.Skip("no realpath available")
	}

	root := t.TempDir()
	inside := root + "/inside"
	if err := os.Mkdir(inside, 0o700); err != nil {
		t.Fatal(err)
	}
	resolved, err := testClient(shRunner{}).ResolveUnderRoot(context.Background(), root, "inside")
	if err != nil {
		t.Fatalf("ResolveUnderRoot(inside) = %v", err)
	}
	want, err := filepath.EvalSymlinks(inside)
	if err != nil {
		t.Fatal(err)
	}
	if resolved != want {
		t.Fatalf("resolved = %q, want %q", resolved, want)
	}

	external := t.TempDir()
	if err := os.Symlink(external, root+"/escape"); err != nil {
		t.Fatal(err)
	}
	if _, err := testClient(shRunner{}).ResolveUnderRoot(context.Background(), root, "escape"); KindOf(err) != RemoteExit {
		t.Fatalf("ResolveUnderRoot(escape) = %v (kind %v), want remote refusal", err, KindOf(err))
	}
}

// killedRunner stands in for an ssh client that is killed locally mid-run: it
// discards the remote command and dies of SIGKILL instead, exercising the real
// internal/exec signal path rather than a canned response.
type killedRunner struct{}

func (killedRunner) Run(ctx context.Context, c iexec.Cmd) (int, error) {
	c.Argv = []string{"sh", "-c", "kill -KILL $$"}
	return iexec.Run(ctx, c)
}

func (killedRunner) Output(ctx context.Context, c iexec.Cmd) (string, int, error) {
	c.Argv = []string{"sh", "-c", "kill -KILL $$"}
	return iexec.Output(ctx, c)
}

func (killedRunner) Start(ctx context.Context, c iexec.Cmd) (iexec.Process, error) {
	c.Argv = []string{"sh", "-c", "kill -KILL $$"}
	return iexec.Start(ctx, c)
}

// Killing the local ssh process must not be reported as the remote program
// exiting 137: the remote side is still running and its completion is unknown
// (spec §18.6, AC-13).
func TestRunReportsLocallyKilledSSHAsTransportFailure(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no POSIX shell available")
	}

	code, err := testClient(killedRunner{}).Run(context.Background(), Command{
		Dir:  "/remote/ws",
		Argv: []string{"make", "test"},
	})
	if code != ExitTransportAfterStart {
		t.Errorf("code = %d, want %d (ExitTransportAfterStart)", code, ExitTransportAfterStart)
	}
	if !IsTransportFailure(err) {
		t.Fatalf("err = %v (kind %v), want TransportAfterStart", err, KindOf(err))
	}
	if !strings.Contains(err.Error(), "completion is unknown") {
		t.Errorf("message = %q, want it to state that completion is unknown", err.Error())
	}
	if !iexec.IsSignaled(err) {
		t.Errorf("err = %v, want it to wrap the signal cause", err)
	}
}
