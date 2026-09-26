// Package worker owns rexec's client-driven worker protocol: the versioned
// compatibility and layout contracts, the exact-tool identity and receipt
// schemas, and the bounded transaction that converges a repository's declared
// tools into the worker's immutable shared store.
//
// # Why the client drives everything
//
// There is no worker helper binary, no uploaded executable and no daemon
// (SPEC-8T82 C-007/D-007). Every remote operation in this package is one fixed,
// client-owned POSIX shell program from protocol.go, invoked over ordinary SSH
// with its variable inputs supplied as separate argv elements or as base64
// lines on stdin. Nothing a repository writes ever becomes part of a command,
// and no JSON is ever assembled by string interpolation: structured payloads
// are produced here with encoding/json and the TOML encoder, then transported
// as opaque data (SPEC-8T82 IR-003).
//
// # Where the trust boundaries sit
//
//   - Compatibility is exact equality. A worker whose baseline, protocol,
//     store, receipt or layout schema differs by one character, or whose mise
//     release is not the pinned one, is rejected before any mutation
//     (FR-002, ERR-001).
//   - Paths come from the worker, never from a repository. The client appends
//     only a validated, contained workspace identity (IR-004).
//   - Shared state is content-addressed by the full exact identity, so two
//     declarations that differ in any artifact-affecting field can never alias
//     one another's bytes (DR-001, EC-003).
//   - A receipt is the sole activation authority, and it is published by one
//     atomic rename after validation. An interrupted transaction therefore
//     leaves reclaimable residue but never an active invalid identity
//     (FR-007, NFR-002).
//
// # Honesty of verification claims
//
// Pinned mise v2026.8.3 keeps no on-disk verification receipt and writes no
// lockfile, and it prints the mechanism that actually ran only to
// MISE_LOG_LEVEL=debug stderr at install time. Receipts are therefore authored
// here, by the client, from evidence captured during that one install (see
// evidence.go), and they may claim only a mechanism that evidence supports.
package worker

// Contract identifiers. Each is a wire value compared for exact equality by
// both ends. StoreSchema alone owns the shared-store generation; the other
// contracts may advance while retaining that generation when its bytes and
// receipt semantics remain unchanged (FR-016).
const (
	// CompatibilityRecord names the machine-readable record a worker returns
	// from the fixed compatibility probe.
	CompatibilityRecord = "worker-compatibility-v2"

	// LayoutSchema names the owned-roots contract inside that record.
	LayoutSchema = "worker-layout-v2"

	// ProtocolSchema names this package's fixed client-driven operation set:
	// the scripts in protocol.go, their argv order, and their stdin/stdout
	// handshake.
	ProtocolSchema = "client-protocol-v2"

	// StoreSchema names the shared-store layout generation. It appears as a
	// path component of every owned store root, which is what makes a schema
	// change a new root rather than a reinterpretation of existing bytes.
	StoreSchema = "store-v2"

	// ReceiptSchema names the receipt document this client writes and accepts.
	ReceiptSchema = "receipt-v1"

	// IdentitySchema names the exact-tool identity whose digest addresses
	// shared bytes.
	IdentitySchema = "exact-tool-identity-v1"
	// GitIdentitySchema extends the identity with installed package and complete
	// runtime digests while leaving existing registry store addresses intact.
	GitIdentitySchema = "exact-tool-identity-git-v1"

	// BaselineSchema is the operator-owned worker baseline generation this
	// client requires. Operations publishes it in the baseline manifest; a
	// mismatch means the deployed baseline and this binary are not one
	// release unit (D-005).
	BaselineSchema = "worker-baseline-v2"

	// RequestSchema and ResultSchema name the convergence documents.
	RequestSchema = "convergence-request-v1"
	ResultSchema  = "convergence-result-v1"
)

// BaselineManifestPath is the single well-known path through which an operator
// baseline publishes its schemas and owned roots.
//
// It is the one worker path this client may know a priori, and it exists so
// that every other path can be worker-reported rather than client-guessed
// (IR-004). The baseline owns the file's contents; this client only parses and
// validates them.
const BaselineManifestPath = "/opt/rexec/worker/manifest"

// SupportedPlatforms are the worker platforms this release converges for.
// The value is recorded in every identity, so a platform change re-keys the
// whole store rather than silently reusing foreign bytes (DR-001).
var SupportedPlatforms = map[string]bool{
	"linux-x86_64":  true,
	"linux-aarch64": true,
}
