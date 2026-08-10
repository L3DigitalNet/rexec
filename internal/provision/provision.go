// Package provision converges the remote host to rexec's declared baseline:
// system packages, shared developer tools, and the rexec state/cache roots
// (spec §6.3, §6.4, §27.6).
//
// Two host families are supported, selected from the detected OS by
// [ProviderFor]: Fedora (dnf/rpm) and Debian (apt-get/dpkg). Configuration
// declares packages per family, so one shared config can provision both, and a
// host of an unrecognized family is refused rather than guessed at.
//
// This is the only rexec code path permitted to run privileged commands on the
// remote host, so its central invariant is that no repository-provided string
// can ever become part of a privileged invocation. Two independent mechanisms
// enforce that:
//
//  1. Every package and tool name is validated against the RPM name charset
//     before it is used, so a value carrying whitespace or shell metacharacters
//     is rejected with a diagnostic naming it — never quoted and executed.
//  2. Privileged commands are built from a fixed per-family argv allow-list —
//     `sudo dnf {install,upgrade} -y` on Fedora; `sudo apt-get update` and
//     `sudo apt-get install -y [--only-upgrade]` on Debian — with validated
//     names appended as separate argv words. There is deliberately no generic
//     `sudo_command` escape hatch (spec §14.3), and configured tool probes run
//     unprivileged only.
//
// The same invariant governs the unprivileged read-only path, because Plan runs
// during `setup --check` and `doctor`: a configured tool probe is a validated
// argv, never shell source. The only shell text rexec ever evaluates is a
// compile-time constant script, and repository-provided words reach it as
// positional parameters, which bash never re-parses (see [Tool.ProbeArgv]).
//
// Detect, Plan and Verify are strictly read-only and noninteractive; only Apply
// may escalate privilege, and only it may pass the caller's stdin through for
// an interactive sudo password prompt (spec §6.3).
package provision

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/L3DigitalNet/remote-execution/internal/config"
)

// Validation and precondition failures. Callers may match these with
// [errors.Is].
var (
	// ErrInvalidName reports a package or tool name that is not a plain RPM
	// name. It is the defense-in-depth check that runs before shell quoting.
	ErrInvalidName = errors.New("provision: invalid requirement name")

	// ErrInvalidProbe reports a configured tool probe that is not a plain
	// command word list. Because a probe comes from a repository's .rexec.toml,
	// it is validated before it can reach the remote host at all.
	ErrInvalidProbe = errors.New("provision: invalid tool probe")

	// ErrUnsupportedOS reports a remote host belonging to no supported family,
	// or one handed to a provider of a different family. Providers refuse to
	// mutate such a host.
	ErrUnsupportedOS = errors.New("provision: unsupported remote OS")

	// ErrOSReleaseUnreadable reports that /etc/os-release could not be read or
	// carried no ID field, so the remote distribution is unknown.
	ErrOSReleaseUnreadable = errors.New("provision: cannot identify remote OS")

	// ErrPlanRequired reports an Apply call with a Plan that was not produced
	// by Plan (no detected OS). Apply never re-detects: refusing is safer than
	// silently mutating a host whose identity was never established.
	ErrPlanRequired = errors.New("provision: plan was not produced by Plan")

	// ErrRemoteCommand reports a remote command that failed in a way that
	// leaves convergence undefined (non-zero exit of an install or mkdir).
	ErrRemoteCommand = errors.New("provision: remote command failed")
)

// FedoraID is the /etc/os-release ID value the Fedora provider requires.
const FedoraID = "fedora"

// DebianID is the /etc/os-release ID value of Debian proper. Derivatives such
// as Ubuntu carry their own ID and declare ID_LIKE=debian instead.
const DebianID = "debian"

// Family is the host family a provider knows how to provision. It is derived
// from the detected OS, never configured: a user cannot assert that a host is
// Debian and thereby aim apt-get at it.
type Family string

const (
	// FamilyFedora is provisioned with dnf and rpm.
	FamilyFedora Family = "fedora"

	// FamilyDebian is provisioned with apt-get and dpkg-query.
	FamilyDebian Family = "debian"
)

// FamilyFor maps a detected OS onto the provider family that owns it.
//
// Debian derivatives are recognized through ID_LIKE, which is how Ubuntu, Linux
// Mint and Raspberry Pi OS identify themselves; matching on ID alone would
// refuse hosts whose package manager rexec fully understands. An OS matching
// neither family yields ErrUnsupportedOS.
func FamilyFor(info OSInfo) (Family, error) {
	switch info.ID {
	case FedoraID:
		return FamilyFedora, nil
	case DebianID:
		return FamilyDebian, nil
	}
	if slices.Contains(info.IDLike, DebianID) {
		return FamilyDebian, nil
	}
	if slices.Contains(info.IDLike, FedoraID) {
		return FamilyFedora, nil
	}
	return "", fmt.Errorf("%w: %s", ErrUnsupportedOS, info)
}

// OSInfo describes the remote distribution as reported by /etc/os-release.
type OSInfo struct {
	// ID is the machine-readable distribution id (e.g. "fedora").
	ID string

	// VersionID is the machine-readable release (e.g. "44"). It may be empty
	// on rolling distributions.
	VersionID string

	// IDLike lists the distributions this one is derived from, from the
	// ID_LIKE field (e.g. ["debian"] on Ubuntu). It is how derivatives are
	// matched to a provider family.
	IDLike []string

	// PrettyName is the human-readable name used in reports.
	PrettyName string
}

// String renders the OS for diagnostics, preferring the pretty name.
func (o OSInfo) String() string {
	switch {
	case o.PrettyName != "":
		return o.PrettyName
	case o.VersionID != "":
		return o.ID + " " + o.VersionID
	default:
		return o.ID
	}
}

// Tool is a declared shared developer CLI requirement.
type Tool struct {
	// Name is the executable name. It is validated as an RPM-style name so it
	// can be embedded in a probe command safely.
	Name string

	// Probe is the optional configured presence check, run UNPRIVILEGED on the
	// remote host. Empty means "is Name on PATH".
	//
	// It is a whitespace-separated command word list — NOT a shell fragment.
	// `uv --version` is a valid probe; `touch /tmp/x; command -v uv` is
	// rejected. See [Tool.ProbeArgv] for why the distinction is load-bearing.
	//
	// A probe is never combined with sudo: configuration may describe how to
	// observe the host, never how to change it as root (spec §14.3).
	Probe string
}

// Remote probe shape. The script text is a compile-time constant and the only
// varying part is the trailing argv, which bash exposes as "$@" and never
// re-parses as source.
//
// bash -l is required, not cosmetic: tools installed under the remote user's own
// prefix (~/.local/bin, ~/.cargo/bin) are on PATH only once the login profile
// has run, so a probe that skipped it would report such a tool missing.
const (
	// probeLookupScript answers the default question — is "$1" on PATH — using
	// a shell builtin, since `command` has no standalone executable.
	probeLookupScript = `command -v -- "$1"`

	// probeExecScript runs a configured probe. exec replaces the shell rather
	// than interpreting anything further, so the tool's own exit status is the
	// probe result.
	probeExecScript = `exec "$@"`

	// probeArg0 is the $0 the probe shell reports in its own diagnostics. It is
	// never the tool name, so a bash error message cannot be mistaken for the
	// probed tool's output.
	probeArg0 = "rexec-probe"
)

// ProbeArgv returns the complete, shell-free remote argv that tests for this
// tool's presence, or an error if the declaration is not usable.
//
// This is the security boundary for repository-controlled configuration on the
// read-only path. A `.rexec.toml` probe is executed during Plan, which runs for
// `setup`, the documented non-mutating `setup --check` (AC-26) and `doctor`, so
// a probe that reached a shell as source would be remote code execution as the
// SSH user merely from cloning a repository. Two independent mechanisms prevent
// that:
//
//  1. By construction: every configured word is a positional parameter of a
//     constant script. A word containing `;`, `$(`, a backtick, `|` or `&` is
//     inert data to bash — it is passed to execve, never evaluated.
//  2. By validation: the words are checked anyway ([ValidateName] for the
//     command, [validateProbeArg] for its arguments), so a hostile declaration
//     is refused with a diagnostic naming it instead of silently running.
//
// Callers must not build a probe command any other way.
func (t Tool) ProbeArgv() ([]string, error) {
	if err := ValidateName(t.Name); err != nil {
		return nil, err
	}
	words, err := probeWords(t.Probe)
	if err != nil {
		return nil, err
	}
	if len(words) == 0 {
		return []string{"bash", "-lc", probeLookupScript, probeArg0, t.Name}, nil
	}
	return append([]string{"bash", "-lc", probeExecScript, probeArg0}, words...), nil
}

// probeWords splits a configured probe into validated argv words, returning nil
// for an empty probe (the caller then falls back to the default lookup).
//
// Splitting on whitespace with no quote handling is deliberate: a probe needing
// quoting is a probe needing a shell, which this package does not offer. Such a
// declaration is rejected below rather than mis-split.
func probeWords(probe string) ([]string, error) {
	// A line break is refused rather than treated as a word separator: a
	// multi-line probe is a script, and silently flattening it into one command's
	// arguments would run something the author did not write.
	if strings.ContainsAny(probe, "\n\r") {
		return nil, fmt.Errorf("%w: %q spans multiple lines", ErrInvalidProbe, probe)
	}
	words := strings.Fields(probe)
	if len(words) == 0 {
		return nil, nil
	}
	if err := ValidateName(words[0]); err != nil {
		return nil, fmt.Errorf("%w: %q is not a plain command name: %w", ErrInvalidProbe, words[0], err)
	}
	for _, arg := range words[1:] {
		if err := validateProbeArg(arg); err != nil {
			return nil, err
		}
	}
	return words, nil
}

// validateProbeArg accepts an argument of a configured probe.
//
// The charset is the name charset plus the bytes real CLI flags and operands
// need (`=`, `:`, `,`, `/`, `@`); a leading '-' is allowed here, unlike in a
// name, because `--version` is the whole point. Everything else — whitespace,
// quotes and every shell metacharacter — is refused.
func validateProbeArg(arg string) error {
	for i := range len(arg) {
		if !isProbeArgByte(arg[i]) {
			return fmt.Errorf("%w: argument %q contains disallowed character %q", ErrInvalidProbe, arg, string(arg[i]))
		}
	}
	return nil
}

func isProbeArgByte(c byte) bool {
	if isNameByte(c) {
		return true
	}
	return c == '=' || c == ':' || c == ',' || c == '/' || c == '@'
}

// Requirements is the declared desired state of the remote host: the merged
// user and repository provisioning configuration (spec §6.4) plus the rexec
// directory roots that setup must create.
type Requirements struct {
	// Packages is every declared package across all families, in first-seen
	// order. It exists for reporting ("N package(s) declared") and is NOT what
	// planning consumes: use PackagesFor, which selects the list matching the
	// detected host family. RequirementsFrom derives it; a hand-built
	// Requirements may leave it nil.
	Packages []string

	// FedoraPackages are dnf package names, in declaration order.
	FedoraPackages []string

	// DebianPackages are apt package names, in declaration order.
	DebianPackages []string

	// Tools are shared CLI requirements, ordered by name.
	Tools []Tool

	// Directories are rexec state/cache roots to create. A leading "~" is
	// expanded against the remote user's home directory by Apply; the paths
	// are created unprivileged.
	Directories []string
}

// RequirementsFrom converts merged configuration into Requirements, validating
// every package and tool name up front so an invalid declaration is reported
// before any remote command is built.
//
// dirs are the rexec state/cache roots (config.RemoteStateRoot,
// config.RemoteCacheRoot); they are paths rather than names and are not subject
// to the RPM-name charset.
func RequirementsFrom(cfg config.ProvisionConfig, dirs ...string) (Requirements, error) {
	req := Requirements{
		FedoraPackages: slices.Clone(cfg.Fedora.Packages),
		DebianPackages: slices.Clone(cfg.Debian.Packages),
		Directories:    slices.Clone(dirs),
	}
	if err := ValidateNames(req.FedoraPackages); err != nil {
		return Requirements{}, err
	}
	if err := ValidateNames(req.DebianPackages); err != nil {
		return Requirements{}, err
	}
	req.Packages = unionPackages(req.FedoraPackages, req.DebianPackages)

	// Tool order follows the sorted key set: the configuration is a map, and
	// unstable ordering would make plans, reports and tests nondeterministic.
	names := make([]string, 0, len(cfg.Tools))
	for name := range cfg.Tools {
		names = append(names, name)
	}
	slices.Sort(names)
	if err := ValidateNames(names); err != nil {
		return Requirements{}, err
	}
	for _, name := range names {
		tool := Tool{Name: name, Probe: cfg.Tools[name].Probe}
		// Building the argv here discards it: the point is to refuse a hostile
		// or unusable probe at the configuration boundary, before any remote
		// command exists to carry it.
		if _, err := tool.ProbeArgv(); err != nil {
			return Requirements{}, err
		}
		req.Tools = append(req.Tools, tool)
	}
	return req, nil
}

// DebianRequirements builds the requirements a schema-1 root configuration
// declares.
//
// Schema 1 has exactly one package table, `[provision.debian]`, because the
// worker specification defines one Debian worker baseline; there is no tool
// probe table and no rexec-owned directory creation any more, since the worker
// reports its own roots and the operator owns their creation (SPEC-8T82 IR-004,
// FR-011). Names are validated here so an unusable declaration is refused
// before any command that could carry it exists.
func DebianRequirements(packages []string) (Requirements, error) {
	req := Requirements{DebianPackages: slices.Clone(packages)}
	if err := ValidateNames(req.DebianPackages); err != nil {
		return Requirements{}, err
	}
	req.Packages = unionPackages(req.DebianPackages)
	return req, nil
}

// PackagesFor selects the package list that applies to family, and reports the
// declared packages belonging to the other families.
//
// Skipped packages are returned rather than dropped so that callers can report
// them: a configuration shared between a Fedora and a Debian host declares both
// lists, and silently ignoring half of it would hide a typo in the unused half.
func (r Requirements) PackagesFor(family Family) (selected, skipped []string) {
	switch family {
	case FamilyFedora:
		return slices.Clone(r.FedoraPackages), slices.Clone(r.DebianPackages)
	case FamilyDebian:
		return slices.Clone(r.DebianPackages), slices.Clone(r.FedoraPackages)
	default:
		return nil, unionPackages(r.FedoraPackages, r.DebianPackages)
	}
}

// unionPackages concatenates package lists, preserving first-seen order and
// dropping duplicates that families declare in common (e.g. "rsync").
func unionPackages(lists ...[]string) []string {
	var out []string
	seen := map[string]struct{}{}
	for _, list := range lists {
		for _, pkg := range list {
			if _, ok := seen[pkg]; ok {
				continue
			}
			seen[pkg] = struct{}{}
			out = append(out, pkg)
		}
	}
	return out
}

// ValidateName reports whether name is usable as a package or tool name.
//
// The accepted charset is the RPM name charset ([A-Za-z0-9._+-]) with a leading
// '-' additionally rejected, so a name can never be mistaken for an option by
// `dnf`, `rpm` or `command -v`. Everything else — whitespace, quotes, `;`,
// `$(`, backticks, and every non-ASCII byte including Unicode look-alikes — is
// refused. This runs before shell.Quote, not instead of it: quoting makes a
// hostile value inert, while this check makes it impossible to declare.
func ValidateName(name string) error {
	if name == "" {
		return fmt.Errorf("%w: empty name", ErrInvalidName)
	}
	if name[0] == '-' {
		return fmt.Errorf("%w: %q must not start with '-'", ErrInvalidName, name)
	}
	for i := range len(name) {
		if !isNameByte(name[i]) {
			return fmt.Errorf("%w: %q contains disallowed character %q", ErrInvalidName, name, string(name[i]))
		}
	}
	return nil
}

// ValidateNames validates every name, reporting the first offending value.
func ValidateNames(names []string) error {
	for _, name := range names {
		if err := ValidateName(name); err != nil {
			return err
		}
	}
	return nil
}

func isNameByte(c byte) bool {
	switch {
	case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		return true
	}
	return c == '.' || c == '_' || c == '+' || c == '-'
}

// Plan is the computed, purely descriptive delta between the declared
// requirements and the observed remote host. It performs no I/O of its own and
// is what --check reports (spec §6.3, AC-26).
type Plan struct {
	// OS is the distribution observed during planning. Apply refuses a Plan
	// whose OS does not belong to the applying provider's family.
	OS OSInfo

	// Family is the provider family that produced this plan.
	Family Family

	// SkippedPackages are declared packages belonging to another family, which
	// this host neither needs nor can install. They are reported, never
	// silently dropped.
	SkippedPackages []string

	// MissingPackages are declared packages that `rpm -q` did not find.
	MissingPackages []string

	// SatisfiedPackages are declared packages already installed.
	SatisfiedPackages []string

	// MissingTools are declared tools whose probe failed.
	MissingTools []string

	// SatisfiedTools are declared tools whose probe succeeded.
	SatisfiedTools []string

	// UpgradePackages are the declared packages that --upgrade would move to
	// newer allowed versions. It is empty unless upgrade mode was requested,
	// and never contains anything not declared (spec §6.3).
	UpgradePackages []string

	// Directories are the rexec roots Apply will create (mkdir -p, so listing
	// them implies no drift detection: creation is idempotent).
	Directories []string

	// Tools carries the declared tool requirements so Apply can re-probe the
	// missing ones after package installation.
	Tools []Tool
}

// ChangesHost reports whether the remote host differs from the declared state.
// Missing tools count as drift even when no package recipe can install them:
// setup --check must not call such a host converged. Directory creation is
// excluded because mkdir -p on an existing root is not a detectable change.
func (p Plan) ChangesHost() bool {
	return len(p.MissingPackages) > 0 || len(p.UpgradePackages) > 0 || len(p.MissingTools) > 0
}

// PlanOptions selects the planning mode.
type PlanOptions struct {
	// Upgrade requests `setup --upgrade` semantics: every declared package is
	// listed for upgrade, in addition to installing missing ones.
	Upgrade bool
}

// ApplyOptions controls how a plan is applied.
type ApplyOptions struct {
	// Interactive permits an interactive sudo password prompt by passing the
	// caller's stdin through to the remote command. It is honoured only by
	// Apply; Detect, Plan and Verify are always noninteractive. When false,
	// sudo is invoked with -n so a host that would prompt fails fast instead
	// of hanging.
	Interactive bool

	// Stdout and Stderr receive the streamed output of privileged commands so
	// the user can see what dnf is doing. Nil means the runner's default.
	Stdout, Stderr io.Writer
}

// CheckKind distinguishes the two requirement classes in a CheckResult.
type CheckKind string

const (
	// CheckPackage is a system package requirement.
	CheckPackage CheckKind = "package"

	// CheckTool is a shared developer CLI requirement.
	CheckTool CheckKind = "tool"
)

// CheckResult is the post-convergence status of one declared requirement,
// produced by Verify (spec §6.3 step 7).
type CheckResult struct {
	Kind      CheckKind
	Name      string
	Satisfied bool

	// Detail carries the observed evidence: the resolved executable path for a
	// satisfied tool, or a short failure reason.
	Detail string
}

// UnsatisfiedToolsError reports declared tools that are still absent after a
// successful package convergence.
//
// It is not a failure of Apply's own actions: typed configuration declares only
// how to *probe* for a tool, never how to install it as root, so a tool that no
// declared package provides cannot be converged automatically. Callers surface
// it as a "install these yourself, or declare the providing package"
// diagnostic.
type UnsatisfiedToolsError struct {
	Tools []string
}

func (e *UnsatisfiedToolsError) Error() string {
	return "provision: declared tools not present after convergence: " + strings.Join(e.Tools, ", ")
}

// ParseOSRelease parses the contents of /etc/os-release.
//
// The format is shell-like `KEY=value` with optionally quoted values; only the
// three fields rexec reports are extracted. A missing ID is an error, because
// "unknown distribution" must never be treated as a supported one.
func ParseOSRelease(content string) (OSInfo, error) {
	var info OSInfo
	for line := range strings.SplitSeq(content, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		value = unquoteOSReleaseValue(strings.TrimSpace(value))
		switch strings.TrimSpace(key) {
		case "ID":
			info.ID = value
		case "VERSION_ID":
			info.VersionID = value
		case "ID_LIKE":
			// ID_LIKE is a space-separated list, ordered most-similar first.
			info.IDLike = strings.Fields(value)
		case "PRETTY_NAME":
			info.PrettyName = value
		}
	}
	if info.ID == "" {
		return OSInfo{}, fmt.Errorf("%w: no ID field in /etc/os-release", ErrOSReleaseUnreadable)
	}
	return info, nil
}

func unquoteOSReleaseValue(v string) string {
	if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
		return v[1 : len(v)-1]
	}
	return v
}

// ParseRPMQuery interprets the stdout of
// `rpm -q --qf '%{NAME}\n' -- <packages...>` and splits requested into the
// installed and missing sets, preserving request order.
//
// The query format is what makes the parse safe: an installed package emits its
// name as the only token on a line, while rpm's failure line for an absent
// package ("package foo is not installed") contains spaces and therefore never
// matches a requested name.
func ParseRPMQuery(out string, requested []string) (satisfied, missing []string) {
	present := make(map[string]bool, len(requested))
	for line := range strings.SplitSeq(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.ContainsAny(line, " \t") {
			continue
		}
		present[line] = true
	}
	for _, pkg := range requested {
		if present[pkg] {
			satisfied = append(satisfied, pkg)
			continue
		}
		missing = append(missing, pkg)
	}
	return satisfied, missing
}

// ParseDpkgQuery interprets the stdout of
// `dpkg-query -W -f='${Package} ${db:Status-Status}\n' <packages...>` and
// splits requested into the installed and missing sets, preserving request
// order.
//
// The contract mirrors ParseRPMQuery, with one Debian-specific trap handled
// explicitly: dpkg keeps a record for a package that was removed but not
// purged, and `-W` still lists it. Only the status word "installed" counts as
// present; "config-files", "half-installed" and the rest are drift that must be
// reinstalled. Lines for unknown packages go to stderr and never reach this
// parser, and dpkg-query's non-zero exit for them is an expected observation
// rather than a failure.
func ParseDpkgQuery(out string, requested []string) (satisfied, missing []string) {
	present := make(map[string]bool, len(requested))
	for line := range strings.SplitSeq(out, "\n") {
		name, status, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok {
			continue
		}
		present[name] = strings.TrimSpace(status) == "installed"
	}
	for _, pkg := range requested {
		if present[pkg] {
			satisfied = append(satisfied, pkg)
			continue
		}
		missing = append(missing, pkg)
	}
	return satisfied, missing
}
