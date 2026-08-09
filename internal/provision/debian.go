package provision

import "slices"

// Debian provisions a Debian-family host (Debian, Ubuntu, and any distribution
// declaring ID_LIKE=debian) through apt-get and dpkg-query.
//
// Every privileged invocation it can emit is one of exactly three fixed shapes,
// `sudo apt-get update`, `sudo apt-get install -y <pkgs...>` and
// `sudo apt-get install -y --only-upgrade <pkgs...>`, with names that passed
// [ValidateName]. Presence checks (dpkg-query, tool probes) and directory
// creation are unprivileged.
type Debian struct {
	host
}

// NewDebian returns a Debian provider that issues its remote commands through
// runner.
func NewDebian(runner Runner) *Debian {
	return &Debian{host: host{runner: runner, pm: aptManager{}}}
}

var _ Provider = (*Debian)(nil)

// debianFrontend makes apt-get's own prompting impossible on a noninteractive
// apply: debconf falls back to defaults instead of opening a dialog that no one
// can answer over a non-tty SSH channel.
const debianFrontend = "DEBIAN_FRONTEND=noninteractive"

// aptManager is the Debian half of the provider: dpkg-query for presence,
// apt-get for convergence. It is pure data plus argv construction; all I/O
// lives in host.
type aptManager struct{}

func (aptManager) family() Family { return FamilyDebian }

// queryArgv builds the unprivileged batched presence check.
//
// The format asks for the plain package name plus the status word.
// `${Package}` (not `${binary:Package}`) is deliberate: the latter appends an
// architecture qualifier for Multi-Arch: same packages, which would never match
// the requested name. The status word is required for correctness — dpkg keeps
// records for removed-but-not-purged packages, which `-W` still lists.
//
// No "--" separator is used; operand safety comes from [ValidateName], whose
// charset also excludes every dpkg glob metacharacter (`*`, `?`, `[`), so a
// declared name can never expand to match packages the user did not name.
func (aptManager) queryArgv(packages []string) []string {
	return append([]string{"dpkg-query", "-W", "-f=${Package} ${db:Status-Status}\\n"}, packages...)
}

func (aptManager) parseQuery(out string, requested []string) (satisfied, missing []string) {
	return ParseDpkgQuery(out, requested)
}

// commands returns the privileged convergence sequence for plan.
//
// This function, with [sudoArgv], is the complete allow-list of privileged
// Debian invocations in rexec: the verbs and flags are compile-time constants
// and every appended operand has passed [ValidateName] at three layers
// (RequirementsFrom, Plan and Apply). apt-get parses options GNU-style, so a
// leading '-' would be read as a flag — which is exactly what ValidateName
// rejects, and no legitimate Debian package name begins with one.
//
// `apt-get update` runs first and only when there is package work to do, so a
// converged host is touched by nothing at all. Upgrades use
// `install --only-upgrade`, which the apt-get(8) manual defines as "install
// upgrades for already installed packages only and ignore requests to install
// new packages" — the declared-packages-only semantics spec §6.3 requires.
func (aptManager) commands(plan Plan, interactive bool) [][]string {
	if len(plan.MissingPackages) == 0 && len(plan.UpgradePackages) == 0 {
		return nil
	}

	// A noninteractive apply carries the frontend setting through sudo with
	// env(1): sudoers resets the environment by default, so exporting the
	// variable on the local side would never reach apt-get.
	prefix := []string{"apt-get"}
	if !interactive {
		prefix = append([]string{"env", debianFrontend}, prefix...)
	}
	command := func(args ...string) []string {
		return sudoArgv(interactive, append(slices.Clone(prefix), args...)...)
	}

	cmds := [][]string{command("update")}
	if len(plan.MissingPackages) > 0 {
		cmds = append(cmds, command(append([]string{"install", "-y"}, plan.MissingPackages...)...))
	}
	if len(plan.UpgradePackages) > 0 {
		cmds = append(cmds, command(append([]string{"install", "-y", "--only-upgrade"}, plan.UpgradePackages...)...))
	}
	return cmds
}
