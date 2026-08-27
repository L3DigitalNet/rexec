package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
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
	"github.com/L3DigitalNet/remote-execution/internal/worker"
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
		{"mirror divergence", fmt.Errorf("sync: %w", &sync.MirrorError{Passes: 4, Paths: []string{"pkg"}}), remote.ExitSyncFailure},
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

// Spec 0.7 OQ-005: a diverged mirror and an unstable tree share exit 22 but
// must not share a history classification, because they send the reader to
// different remedies — `rexec clean` against the worker's copy versus an
// exclusion against the local tree. Reporting both as sync_failure is what made
// issues #9/#10/#11 look like an editor race.
func TestFailureKindSeparatesMirrorDivergenceFromLocalChurn(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		err  error
		want string
	}{
		{"mirror divergence", &sync.MirrorError{Passes: 4, Paths: []string{"pkg"}}, failureKindMirrorDivergence},
		{"wrapped mirror divergence", fmt.Errorf("synchronization failed after 4 pass(es): %w",
			&sync.MirrorError{Passes: 4}), failureKindMirrorDivergence},
		{"unstable tree", fmt.Errorf("sync: %w", sync.ErrUnstableTree), remote.SyncFailure.String()},
		{"rsync failure", &sync.RsyncError{Code: 23}, remote.SyncFailure.String()},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := failureKind(tc.err); got != tc.want {
				t.Errorf("failureKind(%v) = %q, want %q", tc.err, got, tc.want)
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
		{
			name:  "coverage run -m pytest",
			argv:  []string{"coverage", "run", "-m", "pytest"},
			want:  []string{"sh", "-c", "coverage run -m pytest -p no:cacheprovider --help 2>/dev/null | grep -q -- --numprocesses"},
			found: true,
		},
		{name: "python -m coverage run -m pytest", argv: []string{"python", "-m", "coverage", "run", "-m", "pytest"}, want: []string{"python", "-c", "import xdist"}, found: true},
		{name: "python3 -m coverage run -m pytest", argv: []string{"/usr/bin/python3", "-m", "coverage", "run", "-m", "pytest"}, want: []string{"/usr/bin/python3", "-c", "import xdist"}, found: true},
		{name: "uv run coverage run -m pytest", argv: []string{"uv", "run", "coverage", "run", "-m", "pytest"}, want: []string{"uv", "run", "python", "-c", "import xdist"}, found: true},
		{name: "uv run python -m coverage run -m pytest", argv: []string{"uv", "run", "python", "-m", "coverage", "run", "-m", "pytest"}, want: []string{"uv", "run", "python", "-c", "import xdist"}, found: true},
		{name: "coverage run with intervening option is not recognized", argv: []string{"coverage", "run", "--branch", "-m", "pytest"}},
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

func TestCommandEnv(t *testing.T) {
	t.Parallel()

	rc := &runContext{invocationID: "inv-1", root: config.Root{Env: map[string]string{
		"UV_CACHE_DIR":           "{remote_cache}/uv",
		"UV_PROJECT_ENVIRONMENT": "{remote_cache}/python-env",
		"REXEC_STATE":            "{remote_state}",
		"OVERRIDDEN":             "from-config",
	}}}
	paths := runPaths{
		workspace: "/w/ws/repo-abc",
		worktree:  "/w/ws/repo-abc/worktree",
		cache:     "/w/cache",
		scratch:   "/w/ws/repo-abc/scratch",
	}

	env, err := rc.commandEnv(worker.Activation{}, paths, jobsDecision{Count: 24, ExportJobs: true}, []string{"OVERRIDDEN=from-flag", "EXTRA=1", "TMPDIR=/caller/tmp"})
	if err != nil {
		t.Fatalf("commandEnv: %v", err)
	}

	want := map[string]string{
		"REXEC_JOBS":             "24",
		"UV_CACHE_DIR":           "/w/cache/uv",
		"UV_PROJECT_ENVIRONMENT": "/w/cache/python-env",
		"REXEC_STATE":            "/w/ws/repo-abc",
		"OVERRIDDEN":             "from-flag",
		"EXTRA":                  "1",
		// Scratch is a sibling of the mirror inside the workspace, never
		// worker /tmp: that root is tmpfs on the worker and filling it killed
		// the container (GitHub #12).
		"TMPDIR": "/w/ws/repo-abc/scratch/rexec-inv-1",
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

// Nothing from the caller's own process environment may be forwarded
// implicitly, and REXEC_JOBS stays unset when no count could be established.
func TestCommandEnvOmitsJobsWhenUnknown(t *testing.T) {
	t.Parallel()

	rc := &runContext{invocationID: "inv-2"}
	paths := runPaths{workspace: "/w/ws/repo-abc", scratch: "/w/ws/repo-abc/scratch"}
	env, err := rc.commandEnv(worker.Activation{}, paths, jobsDecision{}, nil)
	if err != nil {
		t.Fatalf("commandEnv: %v", err)
	}
	if want := map[string]string{"TMPDIR": "/w/ws/repo-abc/scratch/rexec-inv-2"}; !maps.Equal(env, want) {
		t.Errorf("env = %v, want %v", env, want)
	}
}

func TestCommandArgv(t *testing.T) {
	t.Parallel()

	argv := commandArgv(targetInvocation{argv: []string{"make", "-j4"}})
	if !slices.Equal(argv, []string{"make", "-j4"}) {
		t.Errorf("commandArgv(argv form) = %q", argv)
	}

	argv = commandArgv(targetInvocation{opts: targetOptions{shell: "a && b", shellSet: true}})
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
