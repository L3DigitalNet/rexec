package provision

// Fedora provisions a Fedora host through dnf and rpm.
//
// Every privileged invocation it can emit is one of exactly two fixed shapes,
// `sudo dnf install -y <pkgs...>` and `sudo dnf upgrade -y <pkgs...>`, with
// names that passed [ValidateName]. Presence checks (rpm, tool probes) and
// directory creation are unprivileged.
type Fedora struct {
	host
}

// NewFedora returns a Fedora provider that issues its remote commands through
// runner.
func NewFedora(runner Runner) *Fedora {
	return &Fedora{host: host{runner: runner, pm: rpmManager{}}}
}

var _ Provider = (*Fedora)(nil)

// rpmManager is the Fedora half of the provider: rpm for presence, dnf for
// convergence. It is pure data plus argv construction; all I/O lives in host.
type rpmManager struct{}

func (rpmManager) family() Family { return FamilyFedora }

// queryArgv builds the unprivileged batched presence check.
//
// The query format is what makes the result parseable: an installed package
// emits its name as the only token on a line. "--" is kept here because rpm
// accepts it (unlike dnf5), giving a second layer of operand protection on the
// read-only path.
func (rpmManager) queryArgv(packages []string) []string {
	return append([]string{"rpm", "-q", "--qf", "%{NAME}\\n", "--"}, packages...)
}

func (rpmManager) parseQuery(out string, requested []string) (satisfied, missing []string) {
	return ParseRPMQuery(out, requested)
}

// commands returns the privileged convergence sequence for plan.
//
// This function, with [sudoArgv], is the complete allow-list of privileged
// Fedora invocations in rexec: the verbs are compile-time constants and every
// appended operand has passed [ValidateName] at three layers (RequirementsFrom,
// Plan and Apply). That validation — which rejects a leading '-' outright,
// along with every byte outside the RPM name charset — is what guarantees an
// operand can never be parsed as an option.
//
// There is deliberately no "--" end-of-options separator: dnf5 (Fedora 41+,
// the target platform) rejects it with `Unknown argument "--" for command
// "install"` and exits 2, so adding it breaks setup on every supported host.
func (rpmManager) commands(plan Plan, interactive bool) [][]string {
	var cmds [][]string
	if len(plan.MissingPackages) > 0 {
		cmds = append(cmds, append(sudoArgv(interactive, "dnf", "install", "-y"), plan.MissingPackages...))
	}
	if len(plan.UpgradePackages) > 0 {
		cmds = append(cmds, append(sudoArgv(interactive, "dnf", "upgrade", "-y"), plan.UpgradePackages...))
	}
	return cmds
}
