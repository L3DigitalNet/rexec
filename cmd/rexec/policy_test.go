package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/L3DigitalNet/remote-execution/internal/config"
	"github.com/L3DigitalNet/remote-execution/internal/exec"
	"github.com/L3DigitalNet/remote-execution/internal/lock"
	"github.com/L3DigitalNet/remote-execution/internal/provision"
	"github.com/L3DigitalNet/remote-execution/internal/remote"
	"github.com/L3DigitalNet/remote-execution/internal/sync"
)

func TestBuildRemotePaths(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		relDir      string
		wantWorkDir string
	}{
		{name: "repository root", relDir: ".", wantWorkDir: "/state/workspaces/mac/foo-abc123/worktree"},
		{name: "nested directory", relDir: "packages/api", wantWorkDir: "/state/workspaces/mac/foo-abc123/worktree/packages/api"},
		{name: "empty relative directory", relDir: "", wantWorkDir: "/state/workspaces/mac/foo-abc123/worktree"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p, err := buildRemotePaths("/state", "/cache", "mac", "foo-abc123", tc.relDir)
			if err != nil {
				t.Fatalf("buildRemotePaths(%q): %v", tc.relDir, err)
			}

			if p.Worktree != "/state/workspaces/mac/foo-abc123/worktree" {
				t.Errorf("Worktree = %q", p.Worktree)
			}
			if p.WorkspaceState != "/state/workspaces/mac/foo-abc123" {
				t.Errorf("WorkspaceState = %q", p.WorkspaceState)
			}
			if p.CacheDir != "/cache/foo-abc123" {
				t.Errorf("CacheDir = %q", p.CacheDir)
			}
			if p.WorkDir != tc.wantWorkDir {
				t.Errorf("WorkDir = %q, want %q", p.WorkDir, tc.wantWorkDir)
			}
		})
	}
}

// The remote working directory is handed to the remote shell as a `cd` target,
// so a relative directory that leaves the repository root must be refused rather
// than normalized into a path outside the mirror.
func TestBuildRemotePathsRejectsEscapingRelDir(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		relDir string
	}{
		{name: "parent", relDir: ".."},
		{name: "escape below", relDir: "../escape"},
		{name: "escape after cleaning", relDir: "packages/../../escape"},
		{name: "absolute", relDir: "/etc"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p, err := buildRemotePaths("/state", "/cache", "mac", "foo-abc123", tc.relDir)
			if err == nil {
				t.Fatalf("buildRemotePaths(%q) = %+v, want an error", tc.relDir, p)
			}
			if p != (remotePaths{}) {
				t.Errorf("buildRemotePaths(%q) returned %+v alongside its error, want the zero layout", tc.relDir, p)
			}
		})
	}
}

func TestExpandRemoteHome(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		in      string
		home    string
		want    string
		wantErr bool
	}{
		{name: "tilde root", in: "~", home: "/home/dev", want: "/home/dev"},
		{name: "tilde prefix", in: "~/.local/state/rexec", home: "/home/dev", want: "/home/dev/.local/state/rexec"},
		{name: "absolute passes through", in: "/srv/rexec", home: "/home/dev", want: "/srv/rexec"},
		{name: "absolute needs no home", in: "/srv/rexec", home: "", want: "/srv/rexec"},
		{name: "other user home rejected", in: "~build/rexec", home: "/home/dev", wantErr: true},
		{name: "tilde without home rejected", in: "~/x", home: "", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := expandRemoteHome(tc.in, tc.home)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expandRemoteHome(%q, %q) = %q, want error", tc.in, tc.home, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("expandRemoteHome(%q, %q): %v", tc.in, tc.home, err)
			}
			if got != tc.want {
				t.Errorf("expandRemoteHome(%q, %q) = %q, want %q", tc.in, tc.home, got, tc.want)
			}
		})
	}
}

func TestClassify(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		err  error
		want int
	}{
		{"no error", nil, 0},
		{"usage", usagef("bad flag"), exitUsage},
		{"remote unavailable", &remote.Error{Kind: remote.RemoteUnavailable}, remote.ExitRemoteUnavailable},
		{"client failure", &remote.Error{Kind: remote.ClientFailure}, remote.ExitClientFailure},
		{"transport after start", &remote.Error{Kind: remote.TransportAfterStart}, remote.ExitTransportAfterStart},
		{"remote exit carries no reserved code", &remote.Error{Kind: remote.RemoteExit}, remote.ExitClientFailure},
		{"wrapped remote error", fmt.Errorf("context: %w", &remote.Error{Kind: remote.RemoteUnavailable}), remote.ExitRemoteUnavailable},
		{"unstable tree", fmt.Errorf("sync: %w", sync.ErrUnstableTree), remote.ExitSyncFailure},
		{"rsync failure", &sync.RsyncError{Code: 23}, remote.ExitSyncFailure},
		{"pull failure", &sync.PullError{Path: "dist/", Err: errors.New("boom")}, remote.ExitArtifactFailure},
		{"lock busy", fmt.Errorf("busy: %w", lock.ErrBusy), remote.ExitClientFailure},
		{"unsatisfied tools", &provision.UnsatisfiedToolsError{Tools: []string{"uv"}}, exitSetupUnsatisfied},
		{"unclassified", errors.New("something else"), remote.ExitClientFailure},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := classify(tc.err); got != tc.want {
				t.Errorf("classify(%v) = %d, want %d", tc.err, got, tc.want)
			}
		})
	}
}

func TestSyncFailureAllowsFallback(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"ssh transport status", &sync.RsyncError{Code: 255}, true},
		{"socket io error", &sync.RsyncError{Code: 10}, true},
		// 12 is also what rsync reports when the remote rsync binary is missing,
		// so it must fail hard rather than hide a configuration defect
		// (spec §18.2, §18.4).
		{"protocol stream error", &sync.RsyncError{Code: 12}, false},
		{"io timeout", &sync.RsyncError{Code: 30}, true},
		{"bad exclude rule", &sync.RsyncError{Code: 1}, false},
		{"remote permission or disk error", &sync.RsyncError{Code: 11}, false},
		{"unstable tree is never availability", sync.ErrUnstableTree, false},
		{"rsync could not start", errors.New("exec: rsync: not found"), false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := syncFailureAllowsFallback(tc.err); got != tc.want {
				t.Errorf("syncFailureAllowsFallback(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

func TestXdistProbeArgv(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		argv  []string
		want  []string
		found bool
	}{
		// A bare pytest has no nameable interpreter, so the probe asks that exact
		// executable whether it offers xdist's option instead of guessing at a
		// Python that may not be the one pytest runs under.
		{
			name:  "bare pytest",
			argv:  []string{"pytest", "tests"},
			want:  []string{"sh", "-c", "pytest -p no:cacheprovider --help 2>/dev/null | grep -q -- --numprocesses"},
			found: true,
		},
		{
			name:  "pytest by path",
			argv:  []string{"/srv/venv/bin/py.test", "tests"},
			want:  []string{"sh", "-c", "/srv/venv/bin/py.test -p no:cacheprovider --help 2>/dev/null | grep -q -- --numprocesses"},
			found: true,
		},
		{name: "python -m pytest", argv: []string{"python", "-m", "pytest"}, want: []string{"python", "-c", "import xdist"}, found: true},
		{name: "python3 -m pytest", argv: []string{"/usr/bin/python3", "-m", "pytest"}, want: []string{"/usr/bin/python3", "-c", "import xdist"}, found: true},
		{name: "uv run pytest", argv: []string{"uv", "run", "pytest"}, want: []string{"uv", "run", "python", "-c", "import xdist"}, found: true},
		{name: "uv by path", argv: []string{"/opt/uv/bin/uv", "run", "pytest"}, want: []string{"/opt/uv/bin/uv", "run", "python", "-c", "import xdist"}, found: true},
		{name: "uv run python -m pytest", argv: []string{"uv", "run", "python3", "-m", "pytest"}, want: []string{"uv", "run", "python3", "-c", "import xdist"}, found: true},
		{name: "make is not pytest", argv: []string{"make"}},
		{name: "python without -m pytest", argv: []string{"python", "script.py"}},
		{name: "uv build is not pytest", argv: []string{"uv", "build"}},
		{name: "empty argv", argv: nil},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, ok := xdistProbeArgv(tc.argv)
			if ok != tc.found {
				t.Fatalf("xdistProbeArgv(%q) recognized = %v, want %v", tc.argv, ok, tc.found)
			}
			if ok && !slices.Equal(got, tc.want) {
				t.Errorf("xdistProbeArgv(%q) = %q, want %q", tc.argv, got, tc.want)
			}
		})
	}
}

func TestBuildEnv(t *testing.T) {
	t.Parallel()

	cfg := config.Defaults()
	cfg.Env = map[string]string{
		"UV_CACHE_DIR":           "{remote_cache}/uv",
		"UV_PROJECT_ENVIRONMENT": "{remote_cache}/python-env",
		"REXEC_STATE":            "{remote_state}",
		"OVERRIDDEN":             "from-config",
	}
	paths, err := buildRemotePaths("/state", "/cache", "mac", "foo-abc", "pkg")
	if err != nil {
		t.Fatalf("buildRemotePaths: %v", err)
	}

	env := buildEnv(cfg, paths, 24, []string{"OVERRIDDEN=from-flag", "EXTRA=1"})

	want := map[string]string{
		"REXEC_JOBS":             "24",
		"UV_CACHE_DIR":           "/cache/foo-abc/uv",
		"UV_PROJECT_ENVIRONMENT": "/cache/foo-abc/python-env",
		"REXEC_STATE":            "/state/workspaces/mac/foo-abc",
		"OVERRIDDEN":             "from-flag",
		"EXTRA":                  "1",
	}
	for name, value := range want {
		if env[name] != value {
			t.Errorf("env[%q] = %q, want %q", name, env[name], value)
		}
	}
	if len(env) != len(want) {
		t.Errorf("env = %v, want exactly %d entries", env, len(want))
	}
}

func TestBuildEnvOmitsJobsWhenUnknown(t *testing.T) {
	t.Parallel()

	paths, err := buildRemotePaths("/state", "/cache", "mac", "foo-abc", ".")
	if err != nil {
		t.Fatalf("buildRemotePaths: %v", err)
	}

	env := buildEnv(config.Defaults(), paths, 0, nil)
	if _, ok := env["REXEC_JOBS"]; ok {
		t.Error("REXEC_JOBS must not be exported when no job count could be established")
	}
}

func TestCommandArgv(t *testing.T) {
	t.Parallel()

	argv := commandArgv(invocation{argv: []string{"make", "-j4"}})
	if !slices.Equal(argv, []string{"make", "-j4"}) {
		t.Errorf("commandArgv(argv form) = %q", argv)
	}

	argv = commandArgv(invocation{opts: options{shell: "a && b", shellSet: true}})
	if !slices.Equal(argv, []string{"sh", "-c", "a && b"}) {
		t.Errorf("commandArgv(shell form) = %q", argv)
	}
}

func TestCancellationError(t *testing.T) {
	t.Parallel()

	if err := cancellationError(nil, "worker", "preflight"); err != nil {
		t.Fatalf("cancellationError(nil, ...) = %v, want nil for a live context", err)
	}

	for _, ctxErr := range []error{context.Canceled, context.DeadlineExceeded} {
		err := cancellationError(ctxErr, "worker", "preflight")
		if err == nil {
			t.Fatalf("cancellationError(%v, ...) = nil, want an error", ctxErr)
		}
		if !errors.Is(err, ctxErr) {
			t.Errorf("cancellationError(%v, ...) = %v, want it to wrap the context error", ctxErr, err)
		}
		// An interrupted run is a client-side condition, never the reserved
		// unavailability code that would suggest the host was down.
		if got := classify(err); got != remote.ExitClientFailure {
			t.Errorf("classify(%v) = %d, want %d", err, got, remote.ExitClientFailure)
		}
		if strings.Contains(err.Error(), "unavailable") {
			t.Errorf("cancellation diagnostic %q must not claim the host is unavailable", err)
		}
	}
}

// A killed rsync reaches cmd/rexec as a bare *exec.SignalError, which classify
// alone would read as a client fault. The synchronization call site keeps it a
// synchronization failure; every other error still classifies normally.
func TestSyncExitCode(t *testing.T) {
	signaled := &exec.SignalError{Argv: []string{"rsync"}, Signal: syscall.SIGKILL, Code: 137}

	tests := []struct {
		name string
		err  error
		want int
	}{
		{"signalled rsync", fmt.Errorf("sync: rsync push: %w", signaled), remote.ExitSyncFailure},
		{"rsync exit status", &sync.RsyncError{Argv: []string{"rsync"}, Code: 23}, remote.ExitSyncFailure},
		{"unstable tree", sync.ErrUnstableTree, remote.ExitSyncFailure},
		{"unrecognized", errors.New("boom"), remote.ExitClientFailure},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := syncExitCode(tc.err); got != tc.want {
				t.Errorf("syncExitCode(%v) = %d, want %d", tc.err, got, tc.want)
			}
		})
	}
}
