package config

import (
	"net/url"
	"regexp"
	"sort"
	"strings"
)

// Exact tool declarations for pinned mise (SPEC-IUFN FR-004, IR-003; plan
// D-002 and D-007).
//
// MiseVersion is compared for exact equality against the worker's reported
// release. The grammar below is the subset of that release rexec validates: it
// is deliberately narrower than mise's own, because every widening is a promise
// about artifacts and verification that this client would then have to keep.

// MiseVersion is the pinned mise release whose core names and backend
// semantics this grammar is frozen against.
const MiseVersion = "2026.8.3"

// Backends this release validates. Core is not spelled in configuration: core
// tools are declared by unqualified name and only normalize to a "core:"
// canonical identity.
const (
	BackendCore   = "core"
	BackendAqua   = "aqua"
	BackendGitHub = "github"
	BackendCargo  = "cargo"
	BackendNPM    = "npm"
	BackendPipx   = "pipx"
	BackendGo     = "go"
	BackendGem    = "gem"
	BackendHTTP   = "http"
)

// coreTools are the pinned release's core tool names, declared unqualified.
// The set is closed: a name outside it is either a qualified identity or a
// registry shorthand, and shorthand is rejected because the registry it
// resolves through is not pinned with the release.
var coreTools = map[string]bool{
	"bun":    true,
	"deno":   true,
	"elixir": true,
	"erlang": true,
	"go":     true,
	"java":   true,
	"node":   true,
	"python": true,
	"ruby":   true,
	"rust":   true,
	"swift":  true,
	"zig":    true,
}

// CoreTools returns the pinned core tool names in sorted order.
func CoreTools() []string {
	names := make([]string, 0, len(coreTools))
	for name := range coreTools {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// qualifiedBackends are the backend prefixes accepted in a tool key.
var qualifiedBackends = map[string]bool{
	BackendAqua:   true,
	BackendGitHub: true,
	BackendCargo:  true,
	BackendNPM:    true,
	BackendPipx:   true,
	BackendGo:     true,
	BackendGem:    true,
	BackendHTTP:   true,
}

// runtimeDependency maps a backend to the core tool that must also be declared
// for its artifacts to be executable. A npm tool without node converges into an
// environment that cannot run it, which FR-004 requires to fail at validation
// rather than as a "command not found" after synchronization.
var runtimeDependency = map[string]string{
	BackendNPM:   "node",
	BackendPipx:  "python",
	BackendGem:   "ruby",
	BackendCargo: "rust",
	BackendGo:    "go",
}

// Verification mechanisms recorded on a resolved declaration. They name what
// the worker may honestly claim in a receipt, so the vocabulary is closed.
const (
	// MechanismNative means the backend performs its own artifact
	// verification and mise reports the mechanism that actually ran.
	MechanismNative = "native"

	// MechanismDeclaredChecksum means rexec supplies the digest and the
	// backend enforces it.
	MechanismDeclaredChecksum = "declared_checksum"

	// MechanismBackendRegistry means the artifact's integrity rests on the
	// authenticated package registry it is fetched from, with no
	// rexec-observable per-artifact check.
	MechanismBackendRegistry = "backend_registry"
	// MechanismGitCommit means installed distribution metadata names the
	// declared HTTPS repository and full commit.
	MechanismGitCommit = "git_commit_observed"
)

// Declared native verification mechanisms (the `verify` option).
const (
	VerifyCosign             = "cosign"
	VerifyGitHubAttestation  = "github_attestation"
	verifyMechanismGuidance  = `verify must be "cosign" or "github_attestation"`
	checksumFormatGuidance   = `checksum must be "sha256:<64 hex characters>"`
	checksumBackendGuidance  = "only the github and http backends enforce a declared checksum"
	nativeVerifyBackendsHint = "only the aqua and github backends declare a native verification mechanism"
)

// verification-evidence-policy-v1 (plan D-007, OQ-004).
//
// Pinned mise v2026.8.3 was observed in isolation: the mechanism that actually
// ran during an install is visible only in MISE_LOG_LEVEL=debug stderr captured
// at install time, normal-verbosity output prints "verify ..." progress labels
// even when nothing verifies, and no on-disk verification receipt or lockfile is
// produced. In the same preflight, a declared checksum was enforced by the
// github and http backends and silently ignored by aqua.
//
// The grammar therefore fails closed in both directions rather than letting a
// declaration claim integrity it cannot demonstrate:
//
//   - aqua must declare a native mechanism (which the worker confirms from
//     debug stderr) and must NOT declare a checksum, because accepting an
//     ignored checksum would record integrity that never ran;
//   - http must declare a checksum, since it has no native mechanism at all;
//   - github must declare exactly one of the two, both of which it enforces;
//   - core and the registry backends accept neither option and resolve to
//     backend_registry, so no receipt can overstate them.
//
// Widening any of these requires new observed evidence, not a code change
// alone: T2 receipts may claim only the mechanism this policy admits.
var checksumEnforcingBackends = map[string]bool{
	BackendGitHub: true,
	BackendHTTP:   true,
}

var nativeVerifyBackends = map[string]bool{
	BackendAqua:   true,
	BackendGitHub: true,
}

// Tool is one resolved exact declaration.
type Tool struct {
	// Key is the declaration exactly as written in [tools].
	Key string

	// Backend is one of the Backend* constants; core declarations resolve to
	// BackendCore even though their key is unqualified.
	Backend string

	// Name is the backend-specific identity (core tool name, "owner/repo",
	// package name, or module path).
	Name string

	// Version is the exact immutable version.
	Version string

	// URL is the artifact source required by the http backend.
	URL string

	// Verify and Checksum are the declared integrity inputs; Mechanism is the
	// single resolved claim derived from them by
	// verification-evidence-policy-v1.
	Verify         string
	Checksum       string
	Mechanism      string
	Package        string
	PackageVersion string
	Executable     string
	// PythonRef and UVRef identify exact declarations whose complete worker
	// identities are bound into a Git tool's digest before installation.
	PythonRef string
	UVRef     string
}

// Canonical returns the identity used for requests, receipts and fixtures:
// "<backend>:<name>@<version>". Core tools normalize to a "core:" prefix that
// configuration is forbidden to spell, so the wire identity is unambiguous
// while the declaration grammar stays as documented for the pinned release.
func (t Tool) Canonical() string {
	return t.Backend + ":" + t.Name + "@" + t.Version
}

// floatingVersions are selectors that name a moving target rather than an
// artifact. They are matched case-insensitively against the whole value.
var floatingVersions = map[string]bool{
	"latest":  true,
	"lts":     true,
	"stable":  true,
	"current": true,
	"nightly": true,
	"system":  true,
	"dev":     true,
	"head":    true,
	"main":    true,
	"master":  true,
}

// floatingPrefixes and floatingSuffixes are mise selector forms that resolve at
// install time ("ref:main", "21-latest", "3.12.x", "sub-1:20").
var (
	floatingPrefixes = []string{"ref:", "prefix:", "sub-", "lts-", "latest-"}
	floatingSuffixes = []string{"-latest", "-lts", "-stable", ".x", ".*"}
)

// rangeOperators make a value a constraint rather than a version.
const rangeOperators = "^~><=*|,!&"

var checksumPattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// pipx registry names are the only pipx sources covered by backend_registry.
// A Git URL or owner/repo key would otherwise receive that claim despite
// lacking supported immutable source verification.
var pipxRegistryNamePattern = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9._-]*[A-Za-z0-9])?$`)
var gitCommitPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)
var executablePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// IsGitPipx identifies the supported immutable Git source form.
func (t Tool) IsGitPipx() bool {
	return t.Backend == BackendPipx && strings.HasPrefix(t.Name, "git+")
}

// ValidateGitPipx confines the new source form to a credential-free HTTPS
// repository, a full commit, and exact installed package/command expectations.
func ValidateGitPipx(t Tool) error {
	key := t.Key
	if !t.IsGitPipx() {
		return nil
	}
	source := strings.TrimPrefix(t.Name, "git+")
	u, err := url.Parse(source)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" || !strings.HasSuffix(u.Path, ".git") || strings.Contains(u.Path, "..") || strings.ContainsAny(source, " \t\r\n") {
		return errorf(ReasonToolVerificationUnobservable, key, "pipx Git source must be a credential-free HTTPS .git URL without query or fragment")
	}
	if !gitCommitPattern.MatchString(t.Version) {
		return errorf(ReasonToolVersionFloating, key, "pipx Git version must be a full lowercase 40-hex commit")
	}
	if !pipxRegistryNamePattern.MatchString(t.Package) || t.PackageVersion == "" || !executablePattern.MatchString(t.Executable) {
		return errorf(ReasonToolIncomplete, key, "pipx Git requires package, package_version, and executable")
	}
	if err := validateVersion(key, t.PackageVersion); err != nil {
		return err
	}
	return nil
}

// validateVersion enforces exactness. The rule is deliberately a rejection
// list plus a "must contain a digit" floor rather than a strict semver
// pattern: real exact versions in this ecosystem include "1.26.5",
// "temurin-21.0.2+13" and "v2.62.0", and a semver-only pattern would reject
// valid pins while doing nothing extra against floating ones.
func validateVersion(key, version string) error {
	if strings.TrimSpace(version) == "" {
		return errorf(ReasonToolIncomplete, key, "version is required and must be an exact version")
	}
	if version != strings.TrimSpace(version) || strings.ContainsAny(version, " \t\n\r") {
		return errorf(ReasonToolVersionFloating, key, "version %q must be a single exact version without whitespace", version)
	}
	if strings.ContainsAny(version, rangeOperators) {
		return errorf(ReasonToolVersionFloating, key, "version %q is a range or channel; declare one exact version", version)
	}
	lower := strings.ToLower(version)
	if floatingVersions[lower] {
		return errorf(ReasonToolVersionFloating, key, "version %q is a floating channel; declare one exact version", version)
	}
	for _, p := range floatingPrefixes {
		if strings.HasPrefix(lower, p) {
			return errorf(ReasonToolVersionFloating, key, "version %q resolves at install time; declare one exact version", version)
		}
	}
	for _, s := range floatingSuffixes {
		if strings.HasSuffix(lower, s) {
			return errorf(ReasonToolVersionFloating, key, "version %q resolves at install time; declare one exact version", version)
		}
	}
	if !strings.ContainsAny(version, "0123456789") {
		return errorf(ReasonToolVersionFloating, key, "version %q contains no version number; declare one exact version", version)
	}
	return nil
}

// splitToolKey resolves a [tools] key to its backend and backend-specific name.
func splitToolKey(key string) (backend, name string, err error) {
	trimmed := strings.TrimSpace(key)
	if trimmed == "" {
		return "", "", errorf(ReasonToolIncomplete, key, "tool key must not be empty")
	}
	prefix, rest, qualified := strings.Cut(trimmed, ":")
	if !qualified {
		if coreTools[trimmed] {
			return BackendCore, trimmed, nil
		}
		return "", "", errorf(ReasonToolKeyShorthand, key,
			"%q is not a pinned mise %s core tool; declare a backend-qualified identity such as \"aqua:%s\" (core tools: %s)",
			trimmed, MiseVersion, trimmed, strings.Join(CoreTools(), ", "))
	}
	// "go" names both a core tool and the Go-module backend, so the backend
	// table is consulted first and the core rule is applied to the identity
	// rather than to the prefix: "go:golang.org/x/tools/cmd/goimports" is a
	// module, while "aqua:go" is an attempt to source a core tool elsewhere.
	if !qualifiedBackends[prefix] {
		if prefix == BackendCore {
			return "", "", errorf(ReasonToolKeyQualifiedCore, key,
				"core tools are declared by unqualified name; use %q", rest)
		}
		return "", "", errorf(ReasonToolBackendUnsupported, key,
			"backend %q is not supported; supported backends: %s", prefix, strings.Join(supportedBackends(), ", "))
	}
	if strings.TrimSpace(rest) == "" {
		return "", "", errorf(ReasonToolIncomplete, key, "backend %q requires an identity after the colon", prefix)
	}
	if coreTools[rest] {
		return "", "", errorf(ReasonToolKeyQualifiedCore, key,
			"%q is a pinned mise core tool and is declared by unqualified name; use %q", rest, rest)
	}
	if prefix == BackendPipx && !strings.HasPrefix(rest, "git+") && !pipxRegistryNamePattern.MatchString(rest) {
		return "", "", errorf(ReasonToolVerificationUnobservable, key,
			"pipx identity %q must be a registry package name; Git and URL sources lack supported immutable source verification", rest)
	}
	return prefix, rest, nil
}

func supportedBackends() []string {
	names := make([]string, 0, len(qualifiedBackends))
	for name := range qualifiedBackends {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// resolveVerification applies verification-evidence-policy-v1 to a declaration
// that has already passed key and version validation.
func resolveVerification(t *Tool) error {
	key := t.Key
	if t.IsGitPipx() {
		if t.Verify != "" || t.Checksum != "" {
			return errorf(ReasonToolVerificationInvalid, key, "pipx Git source uses observed commit metadata; verify and checksum are unsupported")
		}
		t.Mechanism = MechanismGitCommit
		return nil
	}
	if t.Verify != "" && t.Verify != VerifyCosign && t.Verify != VerifyGitHubAttestation {
		return errorf(ReasonToolVerificationInvalid, key, "%s", verifyMechanismGuidance)
	}
	if t.Checksum != "" && !checksumPattern.MatchString(t.Checksum) {
		return errorf(ReasonToolVerificationInvalid, key, "%s", checksumFormatGuidance)
	}
	if t.Verify != "" && !nativeVerifyBackends[t.Backend] {
		return errorf(ReasonToolVerificationInvalid, key,
			"backend %q declares no native verification mechanism; %s", t.Backend, nativeVerifyBackendsHint)
	}
	if t.Checksum != "" && !checksumEnforcingBackends[t.Backend] {
		return errorf(ReasonToolChecksumUnsupported, key,
			"the %s backend silently ignores a declared checksum, so rexec cannot claim it; %s",
			t.Backend, checksumBackendGuidance)
	}

	switch t.Backend {
	case BackendAqua:
		if t.Verify == "" {
			return errorf(ReasonToolVerificationUnobservable, key,
				"aqua installs expose no rexec-observable verification unless one is declared; add verify = %q or %q, or declare this tool through the github backend with a checksum",
				VerifyCosign, VerifyGitHubAttestation)
		}
		t.Mechanism = MechanismNative
	case BackendHTTP:
		if t.Checksum == "" {
			return errorf(ReasonToolVerificationUnobservable, key,
				"an http artifact has no native verification; declare checksum = \"sha256:<64 hex characters>\"")
		}
		t.Mechanism = MechanismDeclaredChecksum
	case BackendGitHub:
		switch {
		case t.Verify != "" && t.Checksum != "":
			return errorf(ReasonToolVerificationInvalid, key,
				"declare either verify or checksum, not both: a receipt records one observed mechanism")
		case t.Verify != "":
			t.Mechanism = MechanismNative
		case t.Checksum != "":
			t.Mechanism = MechanismDeclaredChecksum
		default:
			return errorf(ReasonToolVerificationUnobservable, key,
				"declare verify = %q or %q, or checksum = \"sha256:<64 hex characters>\"",
				VerifyCosign, VerifyGitHubAttestation)
		}
	default:
		t.Mechanism = MechanismBackendRegistry
	}
	return nil
}
