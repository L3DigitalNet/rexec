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

// Fedora provisions a Fedora host through dnf and rpm.
//
// Every privileged invocation it can emit is one of exactly two fixed shapes,
// `sudo dnf install -y -- <pkgs...>` and `sudo dnf upgrade -y -- <pkgs...>`,
// with names that passed [ValidateName]. Presence checks (rpm, tool probes) and
// directory creation are unprivileged.
type Fedora struct {
	runner Runner
}

// NewFedora returns a Fedora provider that issues its remote commands through
// runner.
func NewFedora(runner Runner) *Fedora {
	return &Fedora{runner: runner}
}

var _ Provider = (*Fedora)(nil)

// Detect reads /etc/os-release on the remote host and reports the distribution.
// It never mutates and never prompts.
func (f *Fedora) Detect(ctx context.Context) (OSInfo, error) {
	out, code, err := f.capture(ctx, []string{"cat", "--", "/etc/os-release"})
	if err != nil {
		return OSInfo{}, err
	}
	if code != 0 {
		return OSInfo{}, fmt.Errorf("%w: reading /etc/os-release exited %d", ErrOSReleaseUnreadable, code)
	}
	return ParseOSRelease(out)
}

// Plan computes the package and tool delta for req.
//
// It runs one batched `rpm -q` for all declared packages and one probe per
// declared tool, all unprivileged, and refuses a non-Fedora host up front so
// --check on the wrong distribution reports the real problem rather than a wall
// of failed probes.
func (f *Fedora) Plan(ctx context.Context, req Requirements, opts PlanOptions) (Plan, error) {
	if err := validateRequirements(req); err != nil {
		return Plan{}, err
	}
	info, err := f.Detect(ctx)
	if err != nil {
		return Plan{}, err
	}
	if info.ID != FedoraID {
		return Plan{}, fmt.Errorf("%w: %s (the Fedora provider requires ID=%s)", ErrUnsupportedOS, info, FedoraID)
	}

	plan := Plan{
		OS:          info,
		Directories: append([]string(nil), req.Directories...),
		Tools:       append([]Tool(nil), req.Tools...),
	}

	plan.SatisfiedPackages, plan.MissingPackages, err = f.queryPackages(ctx, req.Packages)
	if err != nil {
		return Plan{}, err
	}
	for _, tool := range req.Tools {
		ok, _, err := f.probeTool(ctx, tool)
		if err != nil {
			return Plan{}, err
		}
		if ok {
			plan.SatisfiedTools = append(plan.SatisfiedTools, tool.Name)
			continue
		}
		plan.MissingTools = append(plan.MissingTools, tool.Name)
	}

	// Upgrade covers the declared baseline only: a plan may never carry a
	// package the configuration did not name (spec §6.3).
	if opts.Upgrade && len(req.Packages) > 0 {
		plan.UpgradePackages = append([]string(nil), req.Packages...)
	}
	return plan, nil
}

// Apply performs exactly what plan lists: it creates the rexec roots, installs
// the missing packages, and — in upgrade mode — upgrades the declared ones.
//
// It is idempotent by construction: a plan computed against a converged host
// has no missing packages, so no dnf invocation is issued at all (AC-25). A
// plan not produced by Plan is rejected rather than applied, since only Plan
// establishes that the host is Fedora.
func (f *Fedora) Apply(ctx context.Context, plan Plan, opts ApplyOptions) error {
	if plan.OS.ID == "" {
		return ErrPlanRequired
	}
	if plan.OS.ID != FedoraID {
		return fmt.Errorf("%w: %s (the Fedora provider requires ID=%s)", ErrUnsupportedOS, plan.OS, FedoraID)
	}
	if err := ValidateNames(plan.MissingPackages); err != nil {
		return err
	}
	if err := ValidateNames(plan.UpgradePackages); err != nil {
		return err
	}

	if err := f.makeDirectories(ctx, plan.Directories, opts); err != nil {
		return err
	}
	if len(plan.MissingPackages) > 0 {
		argv := append(f.sudoDNF(opts.Interactive, "install"), plan.MissingPackages...)
		if err := f.mutate(ctx, argv, opts); err != nil {
			return err
		}
	}
	if len(plan.UpgradePackages) > 0 {
		argv := append(f.sudoDNF(opts.Interactive, "upgrade"), plan.UpgradePackages...)
		if err := f.mutate(ctx, argv, opts); err != nil {
			return err
		}
	}

	// Tools are re-probed rather than trusted from the plan: a tool that was
	// missing may be provided by a package just installed. Whatever remains has
	// no typed install recipe, which the caller must report rather than paper
	// over with root shell.
	var unresolved []string
	for _, tool := range plan.Tools {
		if !slices.Contains(plan.MissingTools, tool.Name) {
			continue
		}
		ok, _, err := f.probeTool(ctx, tool)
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
func (f *Fedora) Verify(ctx context.Context, req Requirements) ([]CheckResult, error) {
	if err := validateRequirements(req); err != nil {
		return nil, err
	}
	results := make([]CheckResult, 0, len(req.Packages)+len(req.Tools))

	satisfied, _, err := f.queryPackages(ctx, req.Packages)
	if err != nil {
		return nil, err
	}
	for _, pkg := range req.Packages {
		result := CheckResult{Kind: CheckPackage, Name: pkg, Satisfied: slices.Contains(satisfied, pkg)}
		if result.Satisfied {
			result.Detail = "installed"
		} else {
			result.Detail = "not installed"
		}
		results = append(results, result)
	}

	for _, tool := range req.Tools {
		ok, out, err := f.probeTool(ctx, tool)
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

// queryPackages runs one batched, unprivileged rpm query for all packages.
func (f *Fedora) queryPackages(ctx context.Context, packages []string) (satisfied, missing []string, err error) {
	if len(packages) == 0 {
		return nil, nil, nil
	}
	argv := append([]string{"rpm", "-q", "--qf", "%{NAME}\\n", "--"}, packages...)
	out, _, err := f.capture(ctx, argv)
	if err != nil {
		return nil, nil, err
	}
	// The exit code is intentionally ignored: rpm exits non-zero whenever any
	// queried package is absent, which is an expected observation, not a
	// failure. The parsed output is the authority.
	satisfied, missing = ParsePackageQuery(out, packages)
	return satisfied, missing, nil
}

// probeTool runs a tool's presence check unprivileged in a remote login shell.
//
// A login shell is used so tools installed under the remote user's own prefix
// (~/.local/bin, ~/.cargo/bin) are on PATH exactly as they will be for real
// rexec commands.
func (f *Fedora) probeTool(ctx context.Context, tool Tool) (satisfied bool, out string, err error) {
	if err := ValidateName(tool.Name); err != nil {
		return false, "", err
	}
	probe := strings.TrimSpace(tool.Probe)
	if probe == "" {
		probe = "command -v " + tool.Name
	}
	out, code, err := f.capture(ctx, []string{"bash", "-lc", probe})
	if err != nil {
		return false, "", err
	}
	return code == 0, out, nil
}

// makeDirectories creates the rexec state/cache roots unprivileged. mkdir -p
// makes this safe to repeat, so it runs on every Apply regardless of drift.
func (f *Fedora) makeDirectories(ctx context.Context, dirs []string, opts ApplyOptions) error {
	if len(dirs) == 0 {
		return nil
	}
	resolved, err := f.resolveDirectories(ctx, dirs)
	if err != nil {
		return err
	}
	argv := append([]string{"mkdir", "-p", "--"}, resolved...)
	code, err := f.runner.Run(ctx, Command{Argv: argv, Stdout: opts.Stdout, Stderr: opts.Stderr})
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
func (f *Fedora) resolveDirectories(ctx context.Context, dirs []string) ([]string, error) {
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
			out, code, err := f.capture(ctx, []string{"sh", "-c", `printf '%s\n' "$HOME"`})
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

// sudoDNF returns the fixed privileged command prefix for a dnf action.
//
// This function is the complete allow-list of privileged invocations in rexec:
// action is a compile-time constant supplied by Apply, and the trailing "--"
// guarantees that the appended package names are treated as operands even
// though [ValidateName] has already excluded option-like values.
//
// Without interactive stdin, sudo runs with -n so a host that would prompt for
// a password fails immediately instead of blocking a noninteractive run
// forever.
func (f *Fedora) sudoDNF(interactive bool, action string) []string {
	argv := []string{"sudo"}
	if !interactive {
		argv = append(argv, "-n")
	}
	return append(argv, "dnf", action, "-y", "--")
}

// mutate runs a privileged command, streaming its output to the caller.
func (f *Fedora) mutate(ctx context.Context, argv []string, opts ApplyOptions) error {
	code, err := f.runner.Run(ctx, Command{
		Argv:        argv,
		Interactive: opts.Interactive,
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
// stderr is discarded: probes such as rpm -q report absent packages there, and
// that is an expected observation rather than something the user must see.
func (f *Fedora) capture(ctx context.Context, argv []string) (string, int, error) {
	var buf strings.Builder
	code, err := f.runner.Run(ctx, Command{Argv: argv, Stdout: &buf, Stderr: io.Discard})
	return buf.String(), code, err
}

func validateRequirements(req Requirements) error {
	if err := ValidateNames(req.Packages); err != nil {
		return err
	}
	for _, tool := range req.Tools {
		if err := ValidateName(tool.Name); err != nil {
			return err
		}
	}
	return nil
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return line
}
