package worker

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"github.com/L3DigitalNet/rexec/internal/config"
)

// Identity is one exact tool identity: everything that can affect which bytes
// end up installed (SPEC-8T82 DR-001).
//
// The field set is the contract. Anything that changes the artifact must appear
// here, because [Identity.Digest] is the shared store's address: a field left
// out would let two different artifacts collide on one directory and silently
// alias each other (EC-003). MiseVersion and StoreSchema are included for the
// same reason — the installer and the layout generation are as much a part of
// "which bytes" as the version is.
//
// JSON field order is significant: the digest is taken over encoding/json's
// output, which follows struct field order, so reordering fields re-keys the
// entire store. Add new fields at the end and only alongside a schema bump.
type Identity struct {
	Schema         string `json:"schema"`
	Backend        string `json:"backend"`
	Name           string `json:"name"`
	Version        string `json:"version"`
	Platform       string `json:"platform"`
	URL            string `json:"url,omitempty"`
	Verify         string `json:"verify,omitempty"`
	Checksum       string `json:"checksum,omitempty"`
	Mechanism      string `json:"mechanism"`
	MiseVersion    string `json:"mise_version"`
	StoreSchema    string `json:"store_schema"`
	Package        string `json:"package,omitempty"`
	PackageVersion string `json:"package_version,omitempty"`
	Executable     string `json:"executable,omitempty"`
	PythonDigest   string `json:"python_digest,omitempty"`
	UVDigest       string `json:"uv_digest,omitempty"`
	Installer      string `json:"installer,omitempty"`
}

// IdentityFor resolves one frozen configuration declaration into the exact
// identity the worker converges on the given platform.
//
// It performs no validation of the declaration itself: internal/config already
// rejected floating versions, unsupported backends and unobservable
// verification before this point, and duplicating those rules here would let
// the two copies drift.
func IdentityFor(t config.Tool, platform string) Identity {
	id := Identity{
		Schema:         IdentitySchema,
		Backend:        t.Backend,
		Name:           t.Name,
		Version:        t.Version,
		Platform:       platform,
		URL:            t.URL,
		Verify:         t.Verify,
		Checksum:       t.Checksum,
		Mechanism:      t.Mechanism,
		MiseVersion:    config.MiseVersion,
		StoreSchema:    StoreSchema,
		Package:        t.Package,
		PackageVersion: t.PackageVersion,
		Executable:     t.Executable,
	}
	if t.IsGitPipx() {
		id.Schema = GitIdentitySchema
		id.Installer = "uv"
	}
	return id
}

// Canonical returns the human-facing identity "<backend>:<name>@<version>". It
// is for diagnostics and ordering only; it is deliberately NOT the store key,
// because it omits platform, source options and verification metadata.
func (i Identity) Canonical() string {
	return i.Backend + ":" + i.Name + "@" + i.Version
}

// Digest returns the hex SHA-256 over the identity's canonical JSON encoding.
//
// This is the shared store address for both the installed tree and its receipt.
// Addressing by digest rather than by name has a second, security-relevant
// effect: no byte a repository authored ever becomes a path component, so a
// tool name containing "..", a slash or a newline cannot traverse out of the
// worker's owned roots (NFR-001).
func (i Identity) Digest() string {
	// encoding/json cannot fail for this struct: every field is a string.
	encoded, _ := json.Marshal(i)
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

// MiseKey returns the key this identity uses in the generated mise
// configuration: an unqualified core name, or "<backend>:<name>" otherwise.
//
// Core tools must stay unqualified because the pinned release's own grammar
// spells them that way, and "core:" is rejected rather than normalized by the
// frozen configuration contract.
func (i Identity) MiseKey() string {
	if i.Backend == config.BackendCore {
		return i.Name
	}
	return i.Backend + ":" + i.Name
}

// MiseOptions returns the tool-table options rexec emits for this identity.
//
// Only options with observed pinned-mise behavior are emitted. `checksum` was
// empirically confirmed to be enforced by the github and http backends, and
// `url` is the http backend's required source field. The rexec-owned `verify`
// declaration is deliberately NOT emitted: this client has no evidence that
// pinned mise accepts a per-tool verification option, and passing an option
// mise ignores would look like a control while providing none. `verify` is
// instead honored as an expectation that the captured install evidence must
// satisfy before a receipt may be authored (see evidence.go), which fails
// closed rather than open.
func (i Identity) MiseOptions() map[string]string {
	opts := map[string]string{"version": i.Version}
	if i.URL != "" {
		opts["url"] = i.URL
	}
	if i.Checksum != "" {
		opts["checksum"] = i.Checksum
	}
	if i.Package != "" {
		opts["package_name"] = i.Package
	}
	return opts
}
