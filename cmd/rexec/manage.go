package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	osexec "os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/L3DigitalNet/remote-execution/internal/lock"
	"github.com/L3DigitalNet/remote-execution/internal/provision"
	"github.com/L3DigitalNet/remote-execution/internal/remote"
	"github.com/L3DigitalNet/remote-execution/internal/runlog"
	"github.com/L3DigitalNet/remote-execution/internal/sync"
)

// cmdSync populates the remote mirror without executing anything (spec §17.2).
// It takes the same lock as a run, because it moves the same mirror.
func cmdSync(ctx context.Context, inv invocation) (int, error) {
	return runRecorded(ctx, inv, runlog.ModeSync, func(ctx context.Context, a *app, rec *runRecorder) (int, error) {
		return syncWorkspace(ctx, a, inv, rec)
	})
}

func syncWorkspace(ctx context.Context, a *app, inv invocation, rec *runRecorder) (int, error) {
	if err := managementPreflight(ctx, a, rec); err != nil {
		return classify(err), err
	}

	rec.enterPhase("lock")
	lockStart := time.Now()
	release, err := a.holdLock(ctx, inv.opts.noWait)
	rec.observeLockWait(time.Since(lockStart))
	if err != nil {
		return classify(err), err
	}
	defer release()

	paths, err := a.paths(ctx)
	if err != nil {
		return classify(err), err
	}
	if err := a.client.EnsureDirs(ctx, paths.Worktree, paths.CacheDir); err != nil {
		return classify(err), err
	}

	syncer, err := sync.New(a.cfg, a.ws.Root, paths.Worktree)
	if err != nil {
		return remote.ExitClientFailure, err
	}
	syncer.ResolveRemotePath = a.client.ResolveUnderRoot
	syncer.Stderr = os.Stderr
	passes, err := syncer.Converge(ctx)
	if err != nil {
		return classify(err), fmt.Errorf("synchronization failed after %d pass(es): %w", passes, err)
	}
	fmt.Printf("synchronized %s:%s in %d pass(es)\n", a.cfg.Host, paths.Worktree, passes)
	return 0, nil
}

// cmdPath prints the remote workspace path (spec §17.3).
//
// It deliberately performs no SSH: `rexec path` is used in editor tasks and
// shell prompts where a five-second connection timeout would be unacceptable,
// and the path is fully determined by local information. The one consequence is
// that a configured root of the form "~/..." cannot be expanded, so the tilde is
// printed literally with a note naming the account it belongs to.
func cmdPath(_ context.Context, _ invocation) (int, error) {
	a, err := newApp()
	if err != nil {
		return remote.ExitClientFailure, err
	}
	paths, err := buildRemotePaths(a.cfg.RemoteStateRoot, a.cfg.RemoteCacheRoot, a.sourceHost, a.id, a.ws.RelDir)
	if err != nil {
		return remote.ExitClientFailure, err
	}

	fmt.Println(paths.Worktree)
	if hasTilde(paths.Worktree) {
		fmt.Fprintf(os.Stderr, "rexec: `~` is the home directory of the ssh user for host %s\n", a.cfg.Host)
	}
	slog.Info("workspace paths",
		"workspace_id", a.id,
		"worktree", paths.Worktree,
		"workdir", paths.WorkDir,
		"cache", paths.CacheDir,
	)
	return 0, nil
}

// cmdClean removes remote workspace state (spec §17.4).
//
// Every removal is validated against its configured root by
// internal/remote.RemoveUnderRoot before any command is built, and the exact
// path is printed before it is removed.
func cmdClean(ctx context.Context, inv invocation) (int, error) {
	return runRecorded(ctx, inv, runlog.ModeClean, func(ctx context.Context, a *app, rec *runRecorder) (int, error) {
		return cleanWorkspace(ctx, a, inv, rec)
	})
}

func cleanWorkspace(ctx context.Context, a *app, inv invocation, rec *runRecorder) (int, error) {
	if err := managementPreflight(ctx, a, rec); err != nil {
		return classify(err), err
	}

	rec.enterPhase("lock")
	lockStart := time.Now()
	release, err := a.holdLock(ctx, inv.opts.noWait)
	rec.observeLockWait(time.Since(lockStart))
	if err != nil {
		return classify(err), err
	}
	defer release()

	paths, err := a.paths(ctx)
	if err != nil {
		return classify(err), err
	}

	type target struct{ root, path string }
	var targets []target
	switch {
	case inv.opts.cleanAll:
		targets = []target{
			{paths.StateRoot, paths.Worktree},
			{paths.CacheRoot, paths.CacheDir},
		}
	case inv.opts.cleanCache:
		targets = []target{{paths.CacheRoot, paths.CacheDir}}
	default:
		targets = []target{{paths.StateRoot, paths.Worktree}}
	}

	for _, t := range targets {
		fmt.Printf("removing %s:%s\n", a.cfg.Host, t.path)
		if err := a.client.RemoveUnderRoot(ctx, t.root, t.path); err != nil {
			return classify(err), err
		}
	}
	return 0, nil
}

// managementPreflight preserves caller cancellation as a client-side
// interruption. Client.Preflight otherwise classifies every failed probe as an
// unavailable host, which is useful for run fallback but wrong for management
// commands that never fall back.
func managementPreflight(ctx context.Context, a *app, rec *runRecorder) error {
	rec.enterPhase("preflight")
	start := time.Now()
	err := a.client.Preflight(ctx)
	rec.observePreflight(time.Since(start))
	if err == nil {
		return nil
	}
	if cancelErr := cancellationError(ctx.Err(), a.cfg.Host, "preflight"); cancelErr != nil {
		return cancelErr
	}
	return err
}

// holdLock acquires the workspace lock and returns a release function suitable
// for defer. It centralizes the busy diagnostic so every locking command names
// the same remedy.
func (a *app) holdLock(ctx context.Context, noWait bool) (func(), error) {
	path, err := a.lockPath()
	if err != nil {
		return nil, err
	}
	held, err := lock.Acquire(ctx, path, a.cfg.LockWait && !noWait)
	if err != nil {
		if errors.Is(err, lock.ErrBusy) {
			return nil, fmt.Errorf("workspace %s is busy: another rexec invocation holds %s", a.id, path)
		}
		return nil, err
	}
	return func() {
		if err := held.Release(); err != nil {
			slog.Warn("releasing workspace lock", "path", path, "error", err)
		}
	}, nil
}

// checklist accumulates the doctor report. It records whether any check failed
// so the command's exit status reflects the whole run rather than the last line.
type checklist struct {
	out    io.Writer
	failed bool
}

// write emits one report line. A failure to write the report is not actionable
// — the report is the whole output of the command — so it is deliberately
// dropped rather than turned into a second, equally unprintable error.
func (c *checklist) write(format string, a ...any) {
	_, _ = fmt.Fprintf(c.out, format, a...)
}

func (c *checklist) ok(format string, a ...any) {
	c.write("[ok] %s\n", fmt.Sprintf(format, a...))
}

func (c *checklist) fail(format string, a ...any) {
	c.failed = true
	c.write("[fail] %s\n", fmt.Sprintf(format, a...))
}

func (c *checklist) skip(format string, a ...any) {
	c.write("[skip] %s\n", fmt.Sprintf(format, a...))
}

func (c *checklist) report(label string, err error, detail string) {
	if err != nil {
		c.fail("%s: %v", label, err)
		return
	}
	c.ok("%s%s", label, detail)
}

// cmdDoctor runs the spec §16 checklist in order.
//
// It degrades rather than aborts: a failed local check still lets the remaining
// local checks run, and a failed SSH connection short-circuits every remote
// check with an explicit [skip] line, so the report always shows why the later
// answers are missing.
func cmdDoctor(ctx context.Context, inv invocation) (int, error) {
	c := &checklist{out: os.Stdout}

	a, err := newApp()
	if err != nil {
		if a != nil {
			rec := newManageRecorder(a, inv, runlog.ModeDoctor)
			rec.enterPhase("configuration")
			rec.finish(remote.ExitClientFailure, err)
			rec.close()
		}
		c.fail("local workspace: %v", err)
		c.write("\nnot ready\n")
		return remote.ExitClientFailure, nil
	}

	rec := newManageRecorder(a, inv, runlog.ModeDoctor)
	defer rec.close()
	rec.enterPhase(runlog.ModeDoctor)
	code, err := doctorChecks(ctx, a, c, rec)
	if code != 0 && err == nil {
		rec.observeReportedFailure("doctor", "client-failure", "environment checklist reported not ready")
	}
	rec.finish(code, err)
	return code, err
}

// doctorChecks is cmdDoctor's body, separated so the recorder wraps every exit
// path exactly once.
func doctorChecks(ctx context.Context, a *app, c *checklist, rec *runRecorder) (int, error) {
	for _, tool := range []string{"git", "rsync", "ssh"} {
		if p, err := osexec.LookPath(tool); err != nil {
			c.fail("%s available locally: %v", tool, err)
		} else {
			c.ok("%s available locally (%s)", tool, p)
		}
	}

	var req provision.Requirements
	if a.cfg.Provision.Enabled {
		var err error
		req, err = provision.RequirementsFrom(a.cfg.Provision, a.cfg.RemoteStateRoot, a.cfg.RemoteCacheRoot)
		if err != nil {
			c.fail("provisioning requirements: %v", err)
			c.skip("remaining remote checks (invalid provisioning declaration)")
			return doctorResult(c)
		}
	}

	rec.enterPhase("preflight")
	preflightStart := time.Now()
	preflightErr := a.client.Preflight(ctx)
	rec.observePreflight(time.Since(preflightStart))
	if preflightErr != nil {
		c.fail("ssh host %s reachable: %v", a.cfg.Host, preflightErr)
		c.skip("remaining remote checks (no usable ssh connection to %s)", a.cfg.Host)
		return doctorResult(c)
	}
	c.ok("ssh host %s reachable", a.cfg.Host)
	// Preflight runs with BatchMode=yes, so reaching this point proves the host
	// authenticates without a prompt (spec §15).
	c.ok("noninteractive ssh (BatchMode) works")

	doctorRemote(ctx, a, c, req)
	return doctorResult(c)
}

func doctorResult(c *checklist) (int, error) {
	if c.failed {
		c.write("\nnot ready\n")
		return remote.ExitClientFailure, nil
	}
	c.write("\nready\n")
	return 0, nil
}

// doctorRemote runs checks 6-16 of spec §16. Each check reports its own outcome;
// a transport error inside one is reported and the checklist continues, because
// a partial report is more useful than an early exit.
func doctorRemote(ctx context.Context, a *app, c *checklist, req provision.Requirements) {
	for _, tool := range []string{"rsync", "bash"} {
		code, out, err := a.remoteStatus(ctx, []string{"command", "-v", tool})
		switch {
		case err != nil:
			c.fail("%s available on %s: %v", tool, a.cfg.Host, err)
		case code != 0:
			c.fail("%s available on %s: not found", tool, a.cfg.Host)
		default:
			c.ok("%s available on %s (%s)", tool, a.cfg.Host, out)
		}
	}

	paths, err := a.paths(ctx)
	if err != nil {
		c.fail("resolve remote layout: %v", err)
		c.skip("remaining remote checks")
		return
	}

	err = a.client.EnsureDirs(ctx, paths.Worktree, paths.CacheDir)
	c.report("remote state and cache directories exist", err, "")

	for _, check := range []struct{ label, dir string }{
		{"state", paths.WorkspaceState},
		{"cache", paths.CacheDir},
	} {
		code, _, err := a.remoteStatus(ctx, []string{"test", "-w", check.dir})
		switch {
		case err != nil:
			c.fail("remote %s root writable: %v", check.label, err)
		case code != 0:
			c.fail("remote %s root writable: %s is not writable", check.label, check.dir)
		default:
			c.ok("remote %s root writable (%s)", check.label, check.dir)
		}
	}

	if avail, err := remoteFreeSpace(ctx, a, paths.StateRoot); err != nil {
		c.fail("remote disk space for %s: %v", paths.StateRoot, err)
	} else {
		c.ok("remote disk space for %s: %s", paths.StateRoot, avail)
	}

	// /etc/os-release is read and parsed rather than sourced with `.`, matching
	// internal/provision.DetectOS. The file is data, and sourcing it would make
	// this the one place rexec evaluates remote file content as shell — a rule the
	// provisioner states explicitly and doctor should not quietly contradict.
	if out, err := a.remoteOutput(ctx, []string{"cat", "--", "/etc/os-release"}); err != nil {
		c.fail("remote OS: %v", err)
	} else if info, parseErr := provision.ParseOSRelease(out); parseErr != nil {
		c.fail("remote OS: %v", parseErr)
	} else {
		c.ok("remote OS: %s", info)
	}
	if out, err := a.remoteOutput(ctx, []string{"uname", "-m"}); err != nil {
		c.fail("remote arch: %v", err)
	} else {
		c.ok("remote arch: %s", strings.TrimSpace(out))
	}
	if cpus, err := a.client.DetectCPUs(ctx); err != nil {
		c.fail("remote logical CPUs: %v", err)
	} else {
		c.ok("remote logical CPUs: %d", cpus)
	}

	doctorProvisioning(ctx, a, c, req)
}

// doctorProvisioning covers checks 13-16: the declared baseline, the declared
// shared tools, this repository's contribution to them, and whether `rexec
// setup` would change the host. It uses the same Plan the setup command does,
// so the report cannot drift from what setup would actually do.
func doctorProvisioning(ctx context.Context, a *app, c *checklist, req provision.Requirements) {
	if !a.cfg.Provision.Enabled {
		c.ok("provisioning disabled ([provision] enabled = false)")
		return
	}

	provider, info, err := selectProvider(ctx, a, false)
	if err != nil {
		c.fail("provisioning provider: %v", err)
		return
	}
	family, err := provision.FamilyFor(info)
	if err != nil {
		c.fail("provisioning provider: %v", err)
		return
	}

	// The count is the family-appropriate list, not the cross-family union:
	// Requirements.Packages exists for reporting across families, and quoting it
	// here would tell a Debian host it needs the Fedora package names too.
	packages, skipped := req.PackagesFor(family)
	c.ok("declared requirements: %d package(s), %d tool(s) for %s", len(packages), len(req.Tools), family)
	if len(skipped) > 0 {
		c.ok("not applicable on this host family: %s", strings.Join(skipped, ", "))
	}

	plan, err := provider.Plan(ctx, req, provision.PlanOptions{})
	if err != nil {
		c.fail("provisioning plan: %v", err)
		return
	}

	if len(plan.MissingPackages) == 0 {
		c.ok("baseline system packages installed (%d)", len(plan.SatisfiedPackages))
	} else {
		c.fail("baseline system packages missing: %s", strings.Join(plan.MissingPackages, ", "))
	}
	if len(plan.MissingTools) == 0 {
		c.ok("shared toolchain commands present (%d)", len(plan.SatisfiedTools))
	} else {
		c.fail("shared toolchain commands missing: %s", strings.Join(plan.MissingTools, ", "))
	}
	if plan.ChangesHost() {
		c.fail("`rexec setup` would change %s", a.cfg.Host)
	} else {
		c.ok("`rexec setup` would make no changes")
	}
}

// selectProvider detects the remote distribution and returns the provider that
// owns it, together with the detected OS for reporting.
//
// Detection is a separate step from provisioning because rexec supports more
// than one host family: choosing a package manager before knowing the OS would
// mean aiming privileged commands at a host whose semantics rexec has not
// confirmed. An unsupported distribution is refused by name rather than guessed
// at (internal/provision.ProviderFor).
// interactive is threaded down to the ssh base rather than decided here: only
// the caller knows whether the commands it is about to run may prompt for a
// sudo password, and doctor's read-only probes never do.
func selectProvider(ctx context.Context, a *app, interactive bool) (provision.Provider, provision.OSInfo, error) {
	runner := provision.NewSSHRunner(a.sshBase(interactive))
	info, err := provision.DetectOS(ctx, runner)
	if err != nil {
		return nil, provision.OSInfo{}, err
	}
	provider, err := provision.ProviderFor(info, runner)
	if err != nil {
		return nil, info, fmt.Errorf("%w (detected ID=%q on %s)", err, info.ID, a.cfg.Host)
	}
	return provider, info, nil
}

// remoteFreeSpace reports the space available on the filesystem holding dir.
//
// `df -Pk` is used because the POSIX output format is stable and its unit is
// fixed at 1 KiB blocks; the human-readable -h output varies between coreutils
// versions and locales. The value is reported in binary GiB.
func remoteFreeSpace(ctx context.Context, a *app, dir string) (string, error) {
	out, err := a.remoteOutput(ctx, []string{"df", "-Pk", "--", dir})
	if err != nil {
		return "", err
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) < 2 {
		return "", fmt.Errorf("unexpected df output: %q", out)
	}
	fields := strings.Fields(lines[len(lines)-1])
	if len(fields) < 4 {
		return "", fmt.Errorf("unexpected df output: %q", lines[len(lines)-1])
	}
	kib, err := strconv.ParseFloat(fields[3], 64)
	if err != nil {
		return "", fmt.Errorf("unexpected df available field %q: %w", fields[3], err)
	}
	return fmt.Sprintf("%.1f GiB available", kib/(1024*1024)), nil
}

// cmdSetup converges the remote host to the declared baseline (spec §17.1).
//
// It is the only command allowed to install anything, and it never runs when
// provisioning is disabled. --check is strictly non-mutating (AC-26) and
// reports drift through exitSetupDrift rather than a failure code.
func cmdSetup(ctx context.Context, inv invocation) (int, error) {
	return runRecorded(ctx, inv, runlog.ModeSetup, func(ctx context.Context, a *app, rec *runRecorder) (int, error) {
		return setupHost(ctx, a, inv, rec)
	})
}

func setupHost(ctx context.Context, a *app, inv invocation, rec *runRecorder) (int, error) {
	if !a.cfg.Provision.Enabled {
		return remote.ExitClientFailure, errors.New("provisioning is disabled ([provision] enabled = false); no host changes were attempted")
	}

	req, err := provision.RequirementsFrom(a.cfg.Provision, a.cfg.RemoteStateRoot, a.cfg.RemoteCacheRoot)
	if err != nil {
		return remote.ExitClientFailure, err
	}
	if err := managementPreflight(ctx, a, rec); err != nil {
		return classify(err), err
	}

	// --check never mutates, so it can never prompt; anything else may reach a
	// sudo password prompt, which is answerable only when a human is attached to
	// this process's stdin (spec §6.3.2, §27.6). The tty that -t allocates makes
	// the remote probes report CRLF line endings, which every parser in
	// internal/provision already tolerates by trimming each line.
	interactive := !inv.opts.setupCheck && stdinIsTerminal()

	provider, _, err := selectProvider(ctx, a, interactive)
	if err != nil {
		return classify(err), err
	}

	plan, err := provider.Plan(ctx, req, provision.PlanOptions{Upgrade: inv.opts.setupUpgrade})
	if err != nil {
		return classify(err), err
	}
	printPlan(os.Stdout, a.cfg.Host, plan)

	if inv.opts.setupCheck {
		if plan.ChangesHost() {
			fmt.Println("drift: `rexec setup` would change this host")
			return exitSetupDrift, nil
		}
		fmt.Println("converged")
		return 0, nil
	}

	applyErr := provider.Apply(ctx, plan, provision.ApplyOptions{
		Interactive: interactive,
		Stdout:      os.Stdout,
		Stderr:      os.Stderr,
	})
	var unsatisfied *provision.UnsatisfiedToolsError
	switch {
	case errors.As(applyErr, &unsatisfied):
		// Packages converged; what remains has no typed install recipe, which is
		// a configuration gap rather than a failed operation.
		fmt.Fprintf(os.Stderr,
			"rexec: package convergence succeeded, but these declared tools are still absent on %s: %s\n",
			a.cfg.Host, strings.Join(unsatisfied.Tools, ", "))
		fmt.Fprintln(os.Stderr,
			"rexec: install them manually, or declare a package that provides them under [provision.<family>].")
		return exitSetupUnsatisfied, nil
	case applyErr != nil:
		return classify(applyErr), applyErr
	}

	results, err := provider.Verify(ctx, req)
	if err != nil {
		return classify(err), err
	}
	unresolved := 0
	for _, r := range results {
		if r.Satisfied {
			fmt.Printf("[ok] %s %s: %s\n", r.Kind, r.Name, r.Detail)
			continue
		}
		unresolved++
		fmt.Printf("[fail] %s %s: %s\n", r.Kind, r.Name, r.Detail)
	}
	if unresolved > 0 {
		return exitSetupUnsatisfied, fmt.Errorf("%d declared requirement(s) remain unsatisfied on %s", unresolved, a.cfg.Host)
	}
	fmt.Printf("%s is converged\n", a.cfg.Host)
	return 0, nil
}

// printPlan renders what setup would do, before it does it.
func printPlan(w io.Writer, host string, plan provision.Plan) {
	_, _ = fmt.Fprintf(w, "host %s: %s (%s family)\n", host, plan.OS, plan.Family)
	// Declared packages belonging to another family are reported rather than
	// dropped: a user who declared them deserves to see that this host does not
	// need them, not to wonder why they never appear.
	printPlanList(w, "not applicable on this host family", plan.SkippedPackages)
	printPlanList(w, "install packages", plan.MissingPackages)
	printPlanList(w, "upgrade packages", plan.UpgradePackages)
	printPlanList(w, "already installed", plan.SatisfiedPackages)
	printPlanList(w, "missing tools", plan.MissingTools)
	printPlanList(w, "present tools", plan.SatisfiedTools)
	printPlanList(w, "directories", plan.Directories)
}

func printPlanList(w io.Writer, label string, items []string) {
	if len(items) == 0 {
		return
	}
	_, _ = fmt.Fprintf(w, "  %s: %s\n", label, strings.Join(items, ", "))
}
