package worker

import (
	"encoding/hex"
	"encoding/json"
	"io"
	"path"
	"slices"
	"strings"
)

// Receipt is the versioned proof that one exact identity completed installation
// and post-install validation (SPEC-8T82 DR-002).
//
// It is authored by this client rather than by the worker, because pinned mise
// persists no verification receipt and generates no lockfile: the only evidence
// of what actually verified exists in one install's debug stderr, which the
// client captures. The receipt is written last and published by a single atomic
// rename, so its existence — and nothing else — is what makes an installation
// selectable (FR-007).
//
// A receipt is immutable after publication. Nothing in this package rewrites
// one; a change of any identity field is a different digest and therefore a
// different receipt.
type Receipt struct {
	Schema         string   `json:"schema"`
	ProtocolSchema string   `json:"protocol_schema"`
	Identity       Identity `json:"identity"`

	// IdentityDigest is the store address recomputed at publish time. It is
	// stored rather than merely implied so that an edited receipt can be
	// detected: recomputing the digest from the embedded identity and comparing
	// catches any post-publication edit to either half.
	IdentityDigest string `json:"identity_digest"`

	// Mechanism is the verification that actually ran, restricted to the
	// admitted vocabulary. Evidence is the
	// sanitized marker that justified it.
	Mechanism string `json:"mechanism"`
	Evidence  string `json:"evidence"`
	// LauncherSHA256 detects a changed executable on warm reuse. It is set
	// only for the Git path, whose venv must stay at its final absolute address.
	LauncherSHA256 string `json:"launcher_sha256,omitempty"`

	// InstallRelPath is the fixed final contribution address relative to the
	// identity's store directory. HasBin records whether the physically resolved
	// contribution carries a bin directory, so warm activation can build a PATH
	// without a second remote round trip.
	InstallRelPath string `json:"install_rel_path"`
	HasBin         bool   `json:"has_bin"`

	// PublishedAtUnix is the publish time in seconds. It is diagnostic only:
	// nothing in activation compares times, because a clock is not an integrity
	// control.
	PublishedAtUnix int64 `json:"published_at_unix"`

	// RequestID correlates the receipt with the convergence request that
	// produced it (SPEC-IUFN DR-003).
	RequestID string `json:"request_id"`
}

// Encode serializes the receipt for publication.
//
// Publication uses this exact byte sequence: the receipt travels to the worker
// as base64 of these bytes, so no shell quoting, newline or non-ASCII byte in a
// tool name can alter what lands on disk.
func (r Receipt) Encode() ([]byte, error) {
	out, err := json.Marshal(r)
	if err != nil {
		return nil, failf(ReasonProtocolMalformed, "receipt", r.Identity.Canonical(), "receipt could not be encoded")
	}
	return out, nil
}

// DecodeReceipt parses stored receipt bytes.
//
// Unknown fields are refused. A receipt written by a different generation of
// this client must fail as malformed rather than be partially understood, since
// the fields this parser would ignore are exactly the ones that would carry a
// new integrity rule (FR-016, ERR-007).
func DecodeReceipt(raw []byte) (Receipt, error) {
	var r Receipt
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		return Receipt{}, failf(ReasonReceiptMalformed, "receipt", "", "receipt is not a valid %s document", ReceiptSchema)
	}
	// Decode accepts a stream of JSON values; a published receipt must contain
	// exactly one document so appended data cannot escape integrity validation.
	var trailing json.RawMessage
	if err := dec.Decode(&trailing); err != io.EOF {
		return Receipt{}, failf(ReasonReceiptMalformed, "receipt", "", "receipt is not a valid %s document", ReceiptSchema)
	}
	return r, nil
}

// Validate reports whether this receipt may activate want.
//
// Every check below is a reuse gate, in the order that produces the most
// accurate reason: structural validity, then tamper detection, then identity
// equality. FR-008 requires that a receipt whose platform, source options or
// verification metadata conflicts with the request is refused rather than
// reused, which falls out of comparing the full identity digest.
func (r Receipt) Validate(want Identity) error {
	tool := want.Canonical()
	switch {
	case r.Schema != ReceiptSchema:
		return failf(ReasonReceiptMismatch, "receipt", tool,
			"receipt schema %q is not %q", r.Schema, ReceiptSchema)
	case r.ProtocolSchema != ProtocolSchema:
		return failf(ReasonReceiptMismatch, "receipt", tool,
			"receipt protocol schema %q is not %q", r.ProtocolSchema, ProtocolSchema)
	case r.Identity.StoreSchema != StoreSchema:
		return failf(ReasonStoreSchemaMismatch, "receipt", tool,
			"receipt was written under store schema %q, not %q", r.Identity.StoreSchema, StoreSchema)
	case want.Installer == "uv" && r.Identity.Schema != GitIdentitySchema:
		return failf(ReasonReceiptMismatch, "receipt", tool, "Git receipt has a foreign identity schema")
	}
	if r.IdentityDigest != r.Identity.Digest() {
		return failf(ReasonReceiptTampered, "receipt", tool,
			"receipt digest does not match the identity it records")
	}
	if r.IdentityDigest != want.Digest() {
		return failf(ReasonReceiptMismatch, "receipt", tool,
			"receipt records a different exact identity than the request")
	}
	if !admittedMechanisms[r.Mechanism] {
		return failf(ReasonReceiptMalformed, "receipt", tool,
			"receipt claims unknown verification mechanism %q", r.Mechanism)
	}
	if want.Mechanism == MechanismGitCommit && (r.Mechanism != MechanismGitCommit || r.Evidence != EvidenceGitCommit) {
		return failf(ReasonReceiptMismatch, "receipt", tool, "Git receipt lacks observed commit evidence")
	}
	if want.Mechanism == MechanismGitCommit {
		decoded, err := hex.DecodeString(r.LauncherSHA256)
		if err != nil || len(decoded) != 32 || strings.ToLower(r.LauncherSHA256) != r.LauncherSHA256 {
			return failf(ReasonReceiptMalformed, "receipt", tool, "Git launcher digest is missing or invalid")
		}
	}
	if err := validateInstallRelPath(r.InstallRelPath, tool); err != nil {
		return err
	}
	if r.InstallRelPath != contributionRelPath {
		return failf(ReasonReceiptMalformed, "receipt", tool,
			"receipt install path is not the store's final contribution address")
	}
	return nil
}

// validateInstallRelPath keeps a receipt from steering activation outside its
// own identity directory. The path originates on the worker, so it is treated
// as untrusted input: absolute, traversing, unclean or control-bearing values
// are refused rather than cleaned, since a receipt that needs cleaning is
// already not one this client published.
func validateInstallRelPath(rel, tool string) error {
	switch {
	case rel == "":
		return failf(ReasonReceiptMalformed, "receipt", tool, "receipt records no install path")
	case path.IsAbs(rel), hasControlBytes(rel), path.Clean(rel) != rel:
		return failf(ReasonReceiptMalformed, "receipt", tool, "receipt install path is not a clean relative path")
	}
	if slices.Contains(strings.Split(rel, "/"), "..") {
		return failf(ReasonReceiptMalformed, "receipt", tool, "receipt install path escapes its identity directory")
	}
	return nil
}

// admittedMechanisms is the closed vocabulary a receipt may claim. It mirrors
// verification-evidence-policy-v1 exactly; widening it requires new observed
// mise behavior, not a code change (plan D-007).
var admittedMechanisms = map[string]bool{
	MechanismNative:           true,
	MechanismDeclaredChecksum: true,
	MechanismBackendRegistry:  true,
	MechanismGitCommit:        true,
}
