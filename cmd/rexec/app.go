package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/L3DigitalNet/remote-execution/internal/config"
	"github.com/L3DigitalNet/remote-execution/internal/remote"
	"github.com/L3DigitalNet/remote-execution/internal/runlog"
	"github.com/L3DigitalNet/remote-execution/internal/workspace"
)

// app is the resolved local context every command works from: where the caller
// is, which workspace that is, and what configuration applies.
type app struct {
	cwd        string
	sourceHost string
	ws         workspace.Workspace
	cfg        config.Config
	id         string
	client     *remote.Client
}

// newApp discovers the workspace and loads configuration.
//
// It is required even for --local runs: the repository root determines which
// .rexec.toml applies, and v1 has no execution root outside a Git repository
// (spec §8), so failing here is better than silently running with a different
// configuration than a remote run would use.
func newApp() (*app, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return nil, fmt.Errorf("determine working directory: %w", err)
	}

	ws, err := workspace.Discover(cwd)
	if err != nil {
		return nil, err
	}

	host, err := os.Hostname()
	if err != nil {
		return nil, fmt.Errorf("determine local hostname: %w", err)
	}
	sourceHost := workspace.SanitizeHostname(host)
	if sourceHost == "" {
		return nil, fmt.Errorf("local hostname %q sanitizes to an empty path segment", host)
	}

	a := &app{
		cwd:        cwd,
		sourceHost: sourceHost,
		ws:         ws,
		// Defaults give a configuration failure enough safe local context to
		// append its diagnostic. Invalid configuration cannot reliably tell us
		// whether logging was disabled, so the default best-effort policy owns
		// that failure path.
		cfg: config.Defaults(),
		// The path segment is sanitized, but the identity hash must retain the
		// raw hostname. Otherwise distinct hosts such as "build_agent" and
		// "build-agent" would share both a remote mirror and its local lock.
		id: workspace.ID(host, ws.Root),
	}

	userConfig, err := userConfigPath()
	if err != nil {
		return a, err
	}
	cfg, err := config.Load(userConfig, ws.Root)
	if err != nil {
		return a, err
	}
	a.cfg = cfg
	a.client = remote.New(cfg)

	slog.Info("workspace",
		"host", cfg.Host,
		"repo_root", ws.Root,
		"rel_dir", ws.RelDir,
		"workspace_id", a.id,
		"source_host", sourceHost,
	)
	return a, nil
}

// runContext is the resolved local authority for one target run invocation:
// where the caller is, which repository that is, what the root configuration
// declares, and how to reach the worker.
//
// It deliberately does not embed [app]. The legacy app carries the layered v0.1
// configuration, which DR-001 excludes from the target release entirely: one
// regular schema-1 root file plus compiled defaults is the whole of effective
// configuration, so the run path must have no field through which a user-level
// or parent value could arrive.
type runContext struct {
	cwd string
	ws  workspace.Workspace

	// root is the validated schema-1 configuration. It is the zero value when
	// loading failed, in which case only the record-writing path may run.
	root config.Root

	// workspaceID is the contained single path segment the worker joins onto
	// its reported workspaces root (SPEC-8T82 IR-004).
	workspaceID string

	// invocationID correlates the history record, the diagnostics stream and
	// the worker convergence request (DR-003).
	invocationID string

	// cpus is the worker's effective logical CPU count, 0 until compatibility
	// reports it or when no source was positive.
	cpus int

	client *remote.Client
}

// newRunContext discovers the repository and loads its root configuration.
//
// A failure still returns a usable context whenever the Git root was
// discovered, so the caller can write the correlated configuration-failure
// record that ERR-001 requires. Nothing here contacts the worker: FR-003 makes
// every rejection a pre-transport event.
func newRunContext() (*runContext, error) {
	rc := &runContext{invocationID: runlog.NewInvocationID()}

	cwd, err := os.Getwd()
	if err != nil {
		return rc, fmt.Errorf("determine working directory: %w", err)
	}
	rc.cwd = cwd

	ws, err := workspace.Discover(cwd)
	if err != nil {
		return rc, err
	}
	rc.ws = ws

	host, err := os.Hostname()
	if err != nil {
		return rc, fmt.Errorf("determine local hostname: %w", err)
	}
	// The identity hash must retain the raw hostname: the path sanitizer is
	// intentionally many-to-one, so hashing its output would let "build_agent"
	// and "build-agent" share one worker workspace and one local lock (FR-007).
	rc.workspaceID = workerWorkspaceID(workspace.ID(host, ws.Root))

	root, err := config.LoadRoot(ws.Root)
	if err != nil {
		return rc, err
	}
	rc.root = root
	rc.client = &remote.Client{
		Host: root.Remote.Host,
		SSH: config.SSHConfig{
			BatchMode:                  root.SSH.BatchMode,
			ConnectTimeoutSeconds:      root.SSH.ConnectTimeoutSeconds,
			ServerAliveIntervalSeconds: root.SSH.ServerAliveIntervalSeconds,
			ServerAliveCountMax:        root.SSH.ServerAliveCountMax,
		},
	}

	slog.Info("workspace",
		"host", root.Remote.Host,
		"repo_root", ws.Root,
		"rel_dir", ws.RelDir,
		"workspace_id", rc.workspaceID,
	)
	return rc, nil
}

// workerWorkspaceSegment is the alphabet the worker accepts for the one path
// component a client contributes. It mirrors internal/worker's own check, which
// stays the authority; sanitizing here means a repository directory name with a
// space or a non-ASCII character produces a usable identity instead of a
// rejected invocation.
var workerWorkspaceSegment = regexp.MustCompile(`[^A-Za-z0-9._-]`)

// maxWorkspaceSegment matches internal/worker's bound.
const maxWorkspaceSegment = 128

// workerWorkspaceID renders a local workspace identity as one contained worker
// path segment.
//
// Truncation keeps the tail rather than the head: workspace.ID appends the
// collision-resistant hash, so trimming from the front preserves uniqueness
// while trimming from the back would merge two long-named repositories onto one
// mirror.
func workerWorkspaceID(id string) string {
	safe := workerWorkspaceSegment.ReplaceAllString(id, "-")
	if len(safe) > maxWorkspaceSegment {
		safe = safe[len(safe)-maxWorkspaceSegment:]
	}
	safe = strings.TrimLeft(safe, "._-")
	if safe == "" {
		return "workspace"
	}
	return safe
}

// lockPath is the per-workspace lock file. The lock is local because it
// serializes this workstation's invocations against one mirror; a different
// source host owns a different workspace id and a different mirror (NFR-003).
func (rc *runContext) lockPath() (string, error) {
	dir, err := os.UserCacheDir()
	if err != nil {
		return "", fmt.Errorf("locate user cache directory: %w", err)
	}
	return filepath.Join(dir, "rexec", "locks", rc.workspaceID+".lock"), nil
}

// remoteShell is the ssh invocation rsync must use, carrying the same effective
// schema-1 options the direct SSH path applies (IR-004).
//
// It is derived from [remote.Client.SSHArgs] rather than rebuilt, so SSH option
// policy has exactly one owner. SSHArgs ends with "--", the host alias and the
// remote command; the remote shell is everything before that triple, because
// rsync appends the destination itself.
func (rc *runContext) remoteShell() []string {
	if rc.client == nil {
		return nil
	}
	argv := rc.client.SSHArgs("")
	if len(argv) < 3 {
		return nil
	}
	return argv[:len(argv)-3]
}

// userConfigPath resolves ~/.config/rexec/config.toml (spec §14.1) through
// os.UserConfigDir, so XDG_CONFIG_HOME is honoured on Linux and the correct
// per-platform location is used elsewhere.
func userConfigPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("locate user configuration directory: %w", err)
	}
	return filepath.Join(dir, "rexec", "config.toml"), nil
}

// lockPath is the per-workspace lock file (spec §12.1). The lock is local
// because it serializes this workstation's invocations against one mirror;
// a different source host owns a different workspace id and a different mirror.
func (a *app) lockPath() (string, error) {
	dir, err := os.UserCacheDir()
	if err != nil {
		return "", fmt.Errorf("locate user cache directory: %w", err)
	}
	return filepath.Join(dir, "rexec", "locks", a.id+".lock"), nil
}

// resolveRemoteHome asks the remote host for $HOME.
//
// It is probed once per invocation and reused for every path, because the
// configured state and cache roots default to "~/..." while internal/safety
// requires absolute roots before any containment check or destructive
// operation. Resolving per-path would multiply round trips and could, in
// principle, mix answers from two different logins.
func (a *app) resolveRemoteHome(ctx context.Context) (string, error) {
	out, err := a.remoteOutput(ctx, []string{"sh", "-c", `printf %s "$HOME"`})
	if err != nil {
		return "", err
	}
	home := strings.TrimSpace(out)
	if !strings.HasPrefix(home, "/") {
		return "", &remote.Error{
			Kind: remote.ClientFailure,
			Op:   "home",
			Host: a.cfg.Host,
			Err:  fmt.Errorf("remote $HOME is not an absolute path: %q", home),
		}
	}
	slog.Debug("resolved remote home", "host", a.cfg.Host, "home", home)
	return home, nil
}

// paths resolves the remote layout for this workspace, probing $HOME only when
// a configured root actually needs it.
func (a *app) paths(ctx context.Context) (remotePaths, error) {
	var home string
	if hasTilde(a.cfg.RemoteStateRoot) || hasTilde(a.cfg.RemoteCacheRoot) {
		resolved, err := a.resolveRemoteHome(ctx)
		if err != nil {
			return remotePaths{}, err
		}
		home = resolved
	}

	stateRoot, err := expandRemoteHome(a.cfg.RemoteStateRoot, home)
	if err != nil {
		return remotePaths{}, fmt.Errorf("remote_state_root %q: %w", a.cfg.RemoteStateRoot, err)
	}
	cacheRoot, err := expandRemoteHome(a.cfg.RemoteCacheRoot, home)
	if err != nil {
		return remotePaths{}, fmt.Errorf("remote_cache_root %q: %w", a.cfg.RemoteCacheRoot, err)
	}

	p, err := buildRemotePaths(stateRoot, cacheRoot, a.sourceHost, a.id, a.ws.RelDir)
	if err != nil {
		return remotePaths{}, err
	}
	slog.Info("remote layout", "worktree", p.Worktree, "cache", p.CacheDir, "workdir", p.WorkDir)
	return p, nil
}

// remoteOutput runs a small probe remotely and returns its standard output.
// A non-zero exit is an error here: probes have no user-visible result to
// propagate, unlike the requested command.
func (a *app) remoteOutput(ctx context.Context, argv []string) (string, error) {
	var stdout, stderr strings.Builder
	code, err := a.client.RunControl(ctx, "probe", remote.Command{
		Argv:   argv,
		Stdout: &stdout,
		Stderr: &stderr,
	})
	if err != nil {
		return "", err
	}
	if code != 0 {
		return stdout.String(), &remote.Error{
			Kind: remote.RemoteExit,
			Op:   "probe",
			Host: a.cfg.Host,
			Err:  fmt.Errorf("%q exited %d: %s", strings.Join(argv, " "), code, strings.TrimSpace(stderr.String())),
		}
	}
	return stdout.String(), nil
}

// remoteStatus runs a probe whose exit status is the answer (`command -v`,
// `test -w`). Only a transport or client failure is an error.
func (a *app) remoteStatus(ctx context.Context, argv []string) (int, string, error) {
	var stdout, stderr strings.Builder
	code, err := a.client.RunControl(ctx, "probe", remote.Command{
		Argv:   argv,
		Stdout: &stdout,
		Stderr: &stderr,
	})
	if err != nil {
		return 0, "", err
	}
	out := strings.TrimSpace(stdout.String())
	if out == "" {
		out = strings.TrimSpace(stderr.String())
	}
	return code, out, nil
}

// sshBase is the local ssh argv up to but excluding the remote command, which
// is what internal/provision's SSHRunner expects. It is derived from
// Client.SSHArgs so SSH option policy stays owned by internal/remote.
//
// interactive adds -t, which is what makes a remote sudo password prompt
// readable: without a tty sudo has nowhere to prompt, so an interactive setup
// would appear to hang. It is requested only when rexec's own stdin is a
// terminal (spec §6.3.2); an unattended run keeps the plain base, and
// internal/provision then adds sudo -n so a host that would prompt fails fast
// instead of blocking forever (spec §27.6).
func (a *app) sshBase(interactive bool) []string {
	argv := a.client.SSHArgs("")
	argv = argv[:len(argv)-1]
	if !interactive {
		return argv
	}
	// After "ssh" and before the options, so the flag can never be mistaken for
	// an operand of the -o pair that follows it.
	base := make([]string, 0, len(argv)+1)
	base = append(base, argv[0], "-t")
	return append(base, argv[1:]...)
}

// stdinIsTerminal reports whether this process's standard input is attached to
// a terminal.
//
// Two decisions ride on it: whether to ask ssh for a tty so a remote sudo
// password prompt is readable, and whether `rexec reclaim` may prompt for
// confirmation instead of demanding --yes. The second is destructive, which is
// why this is a real isatty(3) ([isTerminal]) rather than the character-device
// mode test it used to be: /dev/null is a character device, so `</dev/null`
// counted as an operator, reached the prompt, read EOF and exited 0 where the
// documented answer is to refuse with exit 2 (M9). A closed or unusable stdin
// answers false for the same reason — failing towards "nobody is watching" is
// the safe direction.
func stdinIsTerminal() bool {
	if os.Stdin == nil {
		return false
	}
	return isTerminal(os.Stdin.Fd())
}
