package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/L3DigitalNet/rexec/internal/config"
	"github.com/L3DigitalNet/rexec/internal/remote"
	"github.com/L3DigitalNet/rexec/internal/runlog"
	"github.com/L3DigitalNet/rexec/internal/workspace"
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

	client   *remote.Client
	progress *progressReporter

	// mux is the invocation's SSH multiplexing state, set by openMux for run
	// and sync only and released by closeMux (see invocationMux).
	mux *invocationMux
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

// ── SSH multiplexing lifecycle (FR-038 to FR-040, ERR-014; mux-lifecycle-v1) ──
//
// Run and sync, and nothing else, give their invocation one OpenSSH
// multiplexing master and route every session through it. The order is a
// contract with three fixed points, and each call site states which one it is:
//
//  1. openMux runs at first worker contact — before worker.Probe in run and
//     before openWorker in sync — so not one worker session, the compatibility
//     probe included, opens a connection of its own.
//  2. sealMux runs immediately after acquireSpan succeeds. Until then a session
//     that finds the master exited first starts a replacement (EC-037); after
//     it never, because the span holder rode the lost master and its loss is
//     ERR-012/ERR-013's to classify (EC-038, plan D-006).
//  3. closeMux runs in the outer run or sync function after the lifecycle body
//     has returned — so after the span holder's release and any remote group
//     termination, both of which may still need the master — and before
//     rec.finish, while diagnostics are still open (plan D-008).
//
// SCOPE: every other operation (setup, doctor, clean, reclaim, path, status)
// keeps an unbound Client and therefore the released argv byte for byte
// (WH-006, plan D-005); nothing here is reachable from them.

// controlDirOptions supplies the FR-039 control-directory inputs. It is a
// variable only so that a test can make every candidate base unusable, which
// the real /tmp fallback never is; production always uses the real
// environment.
var controlDirOptions = remote.DefaultControlDirOptions

// muxOp names the multiplexing master in a remote.Error.
const muxOp = "ssh multiplexing master"

// masterExitSettle bounds how long closeMux waits to observe a master exit
// that has not been reaped yet when the invocation failed. A master's death and
// its sessions' exit 255 are near-simultaneous and observed on different
// goroutines, so a failure can reach closeMux a moment before the master's
// exit does. The wait only decides whether the diagnostic carries the
// master-exit clause; it never changes a status, and a successful invocation
// never waits.
const masterExitSettle = 100 * time.Millisecond

// invocationMux is what closeMux must release, which depends on how far
// openMux got: only a control directory, a started master that never became
// ready (or whose readiness wait was cancelled), or a bound, ready master.
type invocationMux struct {
	dir     *remote.ControlDir
	master  *remote.Master
	binding *remote.MuxBinding
}

// openMux creates the control directory, starts the master and waits for it
// to be ready, then binds the client to it.
//
// The returned error is classified by failMux under ERR-014. Whatever was
// created before a failure stays recorded on rc.mux, so closeMux tears it down
// on the failure path too: a master whose readiness wait was cancelled is
// still running, and the control directory exists from the first step.
func (rc *runContext) openMux(ctx context.Context) error {
	dir, err := remote.CreateControlDir(controlDirOptions())
	if err != nil {
		return &remote.Error{Kind: remote.ClientFailure, Op: muxOp, Host: rc.client.Host, Err: err}
	}
	rc.mux = &invocationMux{dir: dir}
	for _, line := range dir.Diagnostics {
		slog.Info("ssh multiplexing control directory", "detail", line)
	}
	slog.Info("ssh multiplexing control directory created", "base", dir.Base, "path", dir.Path)

	start := time.Now()
	master, err := rc.client.StartMaster(dir)
	if err != nil {
		return &remote.Error{Kind: remote.ClientFailure, Op: muxOp, Host: rc.client.Host, Err: err}
	}
	rc.mux.master = master
	slog.Info("ssh multiplexing master started", "control_path", dir.SocketPath)
	if err := master.WaitReady(ctx); err != nil {
		if _, exited := errors.AsType[*remote.MasterExitError](err); exited {
			// A connection, host-key or authentication failure: the worker
			// could not be reached, exactly as a direct session's 255 at first
			// contact would have said.
			slog.Info("ssh multiplexing master exited before it was ready", "elapsed_ms", time.Since(start).Milliseconds())
			return &remote.Error{Kind: remote.RemoteUnavailable, Op: muxOp, Host: rc.client.Host, Err: err}
		}
		// Caller cancellation is returned unchanged for failMux to recognise;
		// anything else is a readiness check that could not even start.
		if ctx.Err() != nil {
			return err
		}
		return &remote.Error{Kind: remote.ClientFailure, Op: muxOp, Host: rc.client.Host, Err: err}
	}
	slog.Info("ssh multiplexing master ready", "latency_ms", time.Since(start).Milliseconds())
	rc.mux.binding = remote.NewMuxBinding(dir, master)
	rc.client.Mux = rc.mux.binding
	return nil
}

// failMux classifies an openMux failure under ERR-014: caller cancellation is
// `21`/pre_command_cancelled and outranks the rest, as it does for every
// pre-command failure (failWorker); a master that exited before it was ready
// is `20`/worker_unavailable; no usable control directory, or an ssh that
// cannot be started, is `21`/client_config. Nothing was transferred and no
// command started in any of them.
func (rc *runContext) failMux(ctx context.Context, rec *runRecorder, phase string, err error) (int, error) {
	if cancelled := rc.cancellation(ctx, rec, phase); cancelled != nil {
		return rc.fail(rec, reasonPreCommandCancelled, cancelled)
	}
	if remote.KindOf(err) == remote.RemoteUnavailable {
		return rc.fail(rec, reasonWorkerUnavailable, err)
	}
	return rc.fail(rec, reasonClientConfig, err)
}

// sealMux ends master replacement for the rest of the invocation. Its one
// call site per operation is immediately after acquireSpan succeeds.
func (rc *runContext) sealMux() {
	if rc.mux != nil && rc.mux.binding != nil {
		rc.mux.binding.Seal()
	}
}

// closeMux tears the invocation's master down and returns the outcome it was
// given, its diagnostic extended with the FR-040 master-exit clause when the
// invocation failed after its master had exited.
//
// The status is never changed: by the time this runs it is decided (ERR-014),
// so every teardown failure — a master that ignored `-O exit`, a socket or
// directory that could not be removed — is a diagnostic line and nothing more.
func (rc *runContext) closeMux(code int, err error) (int, error) {
	m := rc.mux
	if m == nil {
		return code, err
	}
	rc.mux = nil
	if m.binding != nil {
		for _, line := range m.binding.TakeDiagnostics() {
			slog.Info("ssh multiplexing", "event", line)
		}
		if err != nil {
			err = withMasterExit(err, m.binding.Master())
		}
	}

	var diags []string
	switch {
	case m.binding != nil:
		diags = m.binding.Teardown()
	case m.master != nil:
		diags = m.master.Teardown()
	default:
		if rmErr := m.dir.Remove(); rmErr != nil {
			diags = append(diags, rmErr.Error())
		}
	}
	for _, line := range diags {
		slog.Warn("ssh multiplexing teardown", "detail", line)
	}
	slog.Info("ssh multiplexing master torn down", "control_dir", m.dir.Path, "clean", len(diags) == 0)
	return code, err
}

// withMasterExit appends the clause FR-040 and EC-038 require on the
// diagnostic of a session lost with the master: which master exit the loss
// followed. The classification already happened by the existing per-phase
// rules, which is why the error is wrapped rather than replaced — every
// errors.As and errors.Is the history record and the caller apply still see
// the original.
func withMasterExit(err error, master *remote.Master) error {
	res, exited := master.Exit()
	if !exited {
		timer := time.NewTimer(masterExitSettle)
		defer timer.Stop()
		select {
		case <-master.Done():
			res, _ = master.Exit()
		case <-timer.C:
			return err
		}
	}
	cause := fmt.Sprintf("exit %d", res.Code)
	if res.Err != nil {
		cause += ": " + res.Err.Error()
	}
	if tail := strings.TrimSpace(master.Stderr()); tail != "" {
		cause += ": " + tail
	}
	return fmt.Errorf("%w; the invocation's ssh multiplexing master had exited (%s)", err, cause)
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
