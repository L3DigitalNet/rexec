package provision

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
)

// Provider is the typed provisioning interface (spec §27.6). Implementations
// describe a host family; there is no generic "run this shell" member, and
// adding one would reintroduce the escape hatch §14.3 rules out.
type Provider interface {
	// Detect identifies the remote distribution. It is read-only.
	Detect(ctx context.Context) (OSInfo, error)

	// Plan computes the delta between req and the observed host. It is
	// read-only and noninteractive, and its result is pure data.
	Plan(ctx context.Context, req Requirements, opts PlanOptions) (Plan, error)

	// Apply performs exactly the changes the plan lists.
	Apply(ctx context.Context, plan Plan, opts ApplyOptions) error

	// Verify re-probes every declared requirement and reports the outcome.
	Verify(ctx context.Context, req Requirements) ([]CheckResult, error)
}

// DetectOS reads /etc/os-release through runner and reports the remote
// distribution.
//
// It exists as a package-level function because provider selection is a
// chicken-and-egg problem: the CLI must know the OS before it can choose a
// provider, so it calls DetectOS and then [ProviderFor].
func DetectOS(ctx context.Context, runner Runner) (OSInfo, error) {
	h := host{runner: runner}
	out, code, err := h.capture(ctx, []string{"cat", "--", "/etc/os-release"})
	if err != nil {
		return OSInfo{}, err
	}
	if code != 0 {
		return OSInfo{}, fmt.Errorf("%w: reading /etc/os-release exited %d", ErrOSReleaseUnreadable, code)
	}
	return ParseOSRelease(out)
}

// ProviderFor returns the provider matching the detected OS: Fedora for
// ID=fedora, Debian for ID=debian or any distribution whose ID_LIKE contains
// "debian" (Ubuntu, Linux Mint, Raspberry Pi OS), and ErrUnsupportedOS
// otherwise.
//
// Refusing an unknown host is the point: a provisioner that guessed a package
// manager would run privileged commands whose semantics it does not know.
func ProviderFor(os OSInfo, runner Runner) (Provider, error) {
	family, err := FamilyFor(os)
	if err != nil {
		return nil, err
	}
	switch family {
	case FamilyFedora:
		return NewFedora(runner), nil
	case FamilyDebian:
		return NewDebian(runner), nil
	default:
		return nil, fmt.Errorf("%w: %s", ErrUnsupportedOS, os)
	}
}

// packageManager is the family-specific half of a provider: how to ask the
// host which packages are installed, and which privileged commands converge it.
//
// Every method is pure. The privileged command shapes are therefore data that
// tests can assert exactly, and the I/O lives entirely in host.
type packageManager interface {
	// family reports which host family this manager provisions.
	family() Family

	// queryArgv builds the unprivileged presence-check command for packages.
	queryArgv(packages []string) []string

	// parseQuery splits requested into installed and missing, given the
	// stdout of queryArgv.
	parseQuery(out string, requested []string) (satisfied, missing []string)

	// commands returns the complete, ordered privileged command sequence that
	// applies plan. An empty result means the host is already converged.
	commands(plan Plan, interactive bool) [][]string
}

// host holds the machinery shared by every provider: the remote runner and the
// family-agnostic Detect/Plan/Apply/Verify flow. Fedora and Debian embed it and
// differ only in their packageManager.
type host struct {
	runner Runner
	pm     packageManager
}

// Detect identifies the remote distribution. It never mutates and never
// prompts.
func (h host) Detect(ctx context.Context) (OSInfo, error) {
	return DetectOS(ctx, h.runner)
}

// Plan computes the package and tool delta for req.
//
// It runs one batched package query and one probe per declared tool, all
// unprivileged, and refuses a host of the wrong family up front so --check on
// the wrong distribution reports the real problem rather than a wall of failed
// probes.
func (h host) Plan(ctx context.Context, req Requirements, opts PlanOptions) (Plan, error) {
	if err := validateRequirements(req); err != nil {
		return Plan{}, err
	}
	info, err := h.Detect(ctx)
	if err != nil {
		return Plan{}, err
	}
	if err := h.checkFamily(info); err != nil {
		return Plan{}, err
	}

	packages, skipped := req.PackagesFor(h.pm.family())
	plan := Plan{
		OS:              info,
		Family:          h.pm.family(),
		SkippedPackages: skipped,
		Directories:     slices.Clone(req.Directories),
		Tools:           slices.Clone(req.Tools),
	}

	plan.SatisfiedPackages, plan.MissingPackages, err = h.queryPackages(ctx, packages)
	if err != nil {
		return Plan{}, err
	}
	for _, tool := range req.Tools {
		ok, _, err := h.probeTool(ctx, tool)
		if err != nil {
			return Plan{}, err
		}
		if ok {
			plan.SatisfiedTools = append(plan.SatisfiedTools, tool.Name)
			continue
		}
		plan.MissingTools = append(plan.MissingTools, tool.Name)
	}

	// Upgrade covers the declared baseline for this family only: a plan may
	// never carry a package the configuration did not name (spec §6.3).
	if opts.Upgrade && len(packages) > 0 {
		plan.UpgradePackages = slices.Clone(packages)
	}
	return plan, nil
}

// Apply performs exactly what plan lists: it creates the rexec roots and runs
// the family's privileged convergence commands.
//
// It is idempotent by construction: a plan computed against a converged host
// lists no package work, so packageManager.commands returns nothing and no
// privileged command is issued at all (AC-25). A plan not produced by Plan is
// rejected rather than applied, since only Plan establishes the host's family.
func (h host) Apply(ctx context.Context, plan Plan, opts ApplyOptions) error {
	if plan.OS.ID == "" {
		return ErrPlanRequired
	}
	if err := h.checkFamily(plan.OS); err != nil {
		return err
	}
	if err := ValidateNames(plan.MissingPackages); err != nil {
		return err
	}
	if err := ValidateNames(plan.UpgradePackages); err != nil {
		return err
	}

	if err := h.makeDirectories(ctx, plan.Directories, opts); err != nil {
		return err
	}
	for _, argv := range h.pm.commands(plan, opts.Interactive) {
		if err := h.mutate(ctx, argv, opts); err != nil {
			return err
		}
	}

	missing := make(map[string]bool, len(plan.MissingTools))
	for _, name := range plan.MissingTools {
		missing[name] = true
	}
	// Tools are re-probed rather than trusted from the plan: a tool that was
	// missing may be provided by a package just installed. Whatever remains has
	// no typed install recipe, which the caller must report rather than paper
	// over with root shell.
	var unresolved []string
	for _, tool := range plan.Tools {
		if !missing[tool.Name] {
			continue
		}
		ok, _, err := h.probeTool(ctx, tool)
		if err != nil {
			return err
		}
		if !ok {
			unresolved = append(unresolved, tool.Name)
		}
	}
	if len(unresolved) > 0 {
		return &UnsatisfiedToolsError{Tools: unresolved}
	}
	return nil
}

// Verify re-probes every declared requirement after convergence and reports the
// structured outcome (spec §6.3 step 7). It is read-only and noninteractive.
//
// Packages declared for another family are reported as not-applicable rather
// than omitted, so a shared configuration's unused half stays visible.
func (h host) Verify(ctx context.Context, req Requirements) ([]CheckResult, error) {
	if err := validateRequirements(req); err != nil {
		return nil, err
	}
	packages, skipped := req.PackagesFor(h.pm.family())
	results := make([]CheckResult, 0, len(packages)+len(skipped)+len(req.Tools))

	satisfied, _, err := h.queryPackages(ctx, packages)
	if err != nil {
		return nil, err
	}
	installed := make(map[string]bool, len(satisfied))
	for _, pkg := range satisfied {
		installed[pkg] = true
	}
	for _, pkg := range packages {
		result := CheckResult{Kind: CheckPackage, Name: pkg, Satisfied: installed[pkg]}
		if result.Satisfied {
			result.Detail = "installed"
		} else {
			result.Detail = "not installed"
		}
		results = append(results, result)
	}
	for _, pkg := range skipped {
		results = append(results, CheckResult{
			Kind:      CheckPackage,
			Name:      pkg,
			Satisfied: true,
			Detail:    "not applicable to " + string(h.pm.family()),
		})
	}

	for _, tool := range req.Tools {
		ok, out, err := h.probeTool(ctx, tool)
		if err != nil {
			return nil, err
		}
		result := CheckResult{Kind: CheckTool, Name: tool.Name, Satisfied: ok}
		switch {
		case ok && strings.TrimSpace(out) != "":
			result.Detail = firstLine(out)
		case ok:
			result.Detail = "probe succeeded"
		default:
			result.Detail = "probe failed"
		}
		results = append(results, result)
	}
	return results, nil
}

// checkFamily refuses a host this provider does not provision.
func (h host) checkFamily(info OSInfo) error {
	family, err := FamilyFor(info)
	if err != nil {
		return err
	}
	if family != h.pm.family() {
		return fmt.Errorf("%w: %s (the %s provider requires a %s host)",
			ErrUnsupportedOS, info, h.pm.family(), h.pm.family())
	}
	return nil
}

// queryPackages runs one batched, unprivileged presence check for all packages.
func (h host) queryPackages(ctx context.Context, packages []string) (satisfied, missing []string, err error) {
	if len(packages) == 0 {
		return nil, nil, nil
	}
	out, _, err := h.capture(ctx, h.pm.queryArgv(packages))
	if err != nil {
		return nil, nil, err
	}
	// The exit code is intentionally ignored: both rpm and dpkg-query exit
	// non-zero whenever any queried package is absent, which is an expected
	// observation, not a failure. The parsed output is the authority.
	satisfied, missing = h.pm.parseQuery(out, packages)
	return satisfied, missing, nil
}

// probeTool runs a tool's presence check unprivileged in a remote login shell.
//
// The argv comes from [Tool.ProbeArgv], which is the only permitted way to turn
// a declared tool into a command: it re-validates the declaration and keeps the
// repository-provided words out of the shell's source text.
func (h host) probeTool(ctx context.Context, tool Tool) (satisfied bool, out string, err error) {
	argv, err := tool.ProbeArgv()
	if err != nil {
		return false, "", err
	}
	out, code, err := h.capture(ctx, argv)
	if err != nil {
		return false, "", err
	}
	return code == 0, out, nil
}

// makeDirectories creates the rexec state/cache roots unprivileged. mkdir -p
// makes this safe to repeat, so it runs on every Apply regardless of drift.
func (h host) makeDirectories(ctx context.Context, dirs []string, opts ApplyOptions) error {
	if len(dirs) == 0 {
		return nil
	}
	resolved, err := h.resolveDirectories(ctx, dirs)
	if err != nil {
		return err
	}
	argv := append([]string{"mkdir", "-p", "--"}, resolved...)
	code, err := h.runner.Run(ctx, Command{Argv: argv, Stdout: opts.Stdout, Stderr: opts.Stderr})
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("%w: mkdir -p exited %d", ErrRemoteCommand, code)
	}
	return nil
}

// resolveDirectories expands a leading "~" against the remote home directory.
//
// The tilde cannot survive quoting (shell.Quote deliberately makes every byte
// literal), so it is resolved here with a single fixed probe rather than by
// leaving a path fragment unquoted on the command line.
func (h host) resolveDirectories(ctx context.Context, dirs []string) ([]string, error) {
	var home string
	resolved := make([]string, 0, len(dirs))
	for _, dir := range dirs {
		if dir == "" {
			return nil, fmt.Errorf("%w: empty directory path", ErrRemoteCommand)
		}
		if dir != "~" && !strings.HasPrefix(dir, "~/") {
			resolved = append(resolved, dir)
			continue
		}
		if home == "" {
			out, code, err := h.capture(ctx, []string{"sh", "-c", `printf '%s\n' "$HOME"`})
			if err != nil {
				return nil, err
			}
			home = strings.TrimSpace(out)
			if code != 0 || home == "" {
				return nil, fmt.Errorf("%w: cannot resolve remote home directory", ErrRemoteCommand)
			}
		}
		resolved = append(resolved, strings.TrimSuffix(home, "/")+strings.TrimPrefix(dir, "~"))
	}
	return resolved, nil
}

// mutate runs a privileged command, streaming its output to the caller.
func (h host) mutate(ctx context.Context, argv []string, opts ApplyOptions) error {
	code, err := h.runner.Run(ctx, Command{
		Argv:        argv,
		Interactive: opts.Interactive,
		Privileged:  true,
		Stdout:      opts.Stdout,
		Stderr:      opts.Stderr,
	})
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("%w: %s exited %d", ErrRemoteCommand, strings.Join(argv, " "), code)
	}
	return nil
}

// capture runs a read-only, noninteractive command and returns its stdout.
// stderr is discarded: probes such as rpm -q and dpkg-query report absent
// packages there, and that is an expected observation rather than something the
// user must see.
func (h host) capture(ctx context.Context, argv []string) (string, int, error) {
	var buf strings.Builder
	code, err := h.runner.Run(ctx, Command{Argv: argv, Stdout: &buf, Stderr: io.Discard})
	return buf.String(), code, err
}

// sudoArgv builds a privileged command from a fixed, caller-supplied shape.
//
// It is the single chokepoint for privilege escalation in rexec. Without
// interactive stdin, sudo runs with -n so a host that would prompt for a
// password fails immediately instead of blocking a noninteractive run forever.
func sudoArgv(interactive bool, rest ...string) []string {
	argv := make([]string, 0, len(rest)+2)
	argv = append(argv, "sudo")
	if !interactive {
		argv = append(argv, "-n")
	}
	return append(argv, rest...)
}

func validateRequirements(req Requirements) error {
	if err := ValidateNames(req.FedoraPackages); err != nil {
		return err
	}
	if err := ValidateNames(req.DebianPackages); err != nil {
		return err
	}
	for _, tool := range req.Tools {
		// A hand-built Requirements never passed through RequirementsFrom, so
		// the probe is validated here too: Plan and Verify must refuse a hostile
		// declaration before issuing any remote command.
		if _, err := tool.ProbeArgv(); err != nil {
			return err
		}
	}
	return nil
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return line
}
