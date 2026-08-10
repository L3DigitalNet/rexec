package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/L3DigitalNet/remote-execution/internal/config"
	"github.com/L3DigitalNet/remote-execution/internal/remote"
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
// It is deliberately a mode check rather than an isatty(3) call through a new
// dependency: a character device is exactly the condition that distinguishes an
// operator sitting at a prompt from a pipe, a file or a CI runner, and rexec
// only needs the answer to decide whether a password prompt could be answered
// at all. An unreadable stdin is treated as non-interactive, because failing
// fast is the safe direction.
func stdinIsTerminal() bool {
	info, err := os.Stdin.Stat()
	if err != nil {
		return false
	}
	return info.Mode()&os.ModeCharDevice != 0
}
