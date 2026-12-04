package worker

import (
	"errors"
	"fmt"
	"strings"
)

// Reason is the stable machine classification of a worker-protocol failure.
// Callers branch on Reason and never on message text (SPEC-8T82 NFR-006).
type Reason string

// Failure reasons. Every reason below is safe to persist: none of them is ever
// constructed from command output, environment contents, or artifact bytes.
const (
	// ReasonCompatibilityMalformed means the compatibility record could not be
	// parsed as the fixed record format (missing, duplicated, unknown, or
	// unsafe fields).
	ReasonCompatibilityMalformed Reason = "worker_compatibility_malformed"

	// ReasonCompatibilityMismatch means the record parsed but one exactly
	// compared value (schema, pin, platform) differs from what this client
	// requires (ERR-001).
	ReasonCompatibilityMismatch Reason = "worker_compatibility_mismatch"

	// ReasonBackendUnsupported means a declared tool needs a backend the worker
	// does not report as a capability, which must fail before mutation
	// (FR-004).
	ReasonBackendUnsupported Reason = "worker_backend_unsupported"

	// ReasonLayoutInvalid means a worker-reported root is not an absolute,
	// clean, control-character-free path.
	ReasonLayoutInvalid Reason = "worker_layout_invalid"

	// ReasonStoreSchemaMismatch means an owned store root does not carry the
	// store schema this client writes. Reusing such a root would reinterpret
	// another schema's bytes, which FR-016 forbids.
	ReasonStoreSchemaMismatch Reason = "worker_store_schema_mismatch"

	// ReasonWorkspaceUnsafe means the client-supplied workspace identity is not
	// a single contained path segment (IR-004, DR-004).
	ReasonWorkspaceUnsafe Reason = "worker_workspace_unsafe"

	// ReasonProtocolMalformed means a protocol response violated the fixed
	// grammar: an unexpected marker, an undecodable payload, or a truncated
	// handshake.
	ReasonProtocolMalformed Reason = "worker_protocol_malformed"

	// ReasonReceiptMalformed means a stored receipt is not a valid receipt-v1
	// document.
	ReasonReceiptMalformed Reason = "worker_receipt_malformed"

	// ReasonReceiptMismatch means a well-formed receipt describes a different
	// exact identity or schema generation than the request (FR-008).
	ReasonReceiptMismatch Reason = "worker_receipt_mismatch"

	// ReasonReceiptTampered means a receipt's recorded digest does not match the
	// identity it carries, so its bytes were edited after publication.
	ReasonReceiptTampered Reason = "worker_receipt_tampered"

	// ReasonVerificationUnobserved means the install completed but its captured
	// evidence does not show the verification mechanism the declaration
	// requires, so no receipt may be authored (FR-005, plan D-007).
	ReasonVerificationUnobserved Reason = "worker_verification_unobserved"

	// ReasonInstallFailed means the backend acquisition or post-install
	// validation failed; state stays inactive (ERR-003, ERR-004).
	ReasonInstallFailed Reason = "worker_install_failed"

	// ReasonLockUnavailable means the worker-wide mutation lock could not be
	// acquired or held (ERR-002).
	ReasonLockUnavailable Reason = "worker_lock_unavailable"

	// ReasonTimeout means this identity's bounded transaction expired. Receipts
	// published earlier in the same request remain valid (D-003, R-006).
	ReasonTimeout Reason = "worker_transaction_timeout"

	// ReasonCapacity means free space was below the pre-mutation threshold, or
	// ran out mid-install, so no receipt was published (FR-013, ERR-006).
	ReasonCapacity Reason = "worker_capacity_exhausted"

	// ReasonTransportLost means the SSH channel died during the transaction.
	// The remote process group is terminated and nothing is published
	// (EC-007).
	ReasonTransportLost Reason = "worker_transport_lost"

	// ReasonCancelled means the caller cancelled before or during convergence.
	ReasonCancelled Reason = "worker_cancelled"

	// ReasonRequestInvalid means the client refused to build a request from the
	// given declarations.
	ReasonRequestInvalid Reason = "worker_request_invalid"
)

// Error is a classified worker-protocol failure.
//
// Detail is deliberately restricted to values this package produced itself —
// canonical identities, reasons, schema names, worker-reported paths and exit
// codes. Command output, environment contents and artifact bytes never reach
// it, because these errors are surfaced in diagnostics that persist
// (SPEC-IUFN NFR-004, SPEC-8T82 NFR-006).
type Error struct {
	Reason Reason

	// Op names the protocol operation ("compatibility", "warm", "converge").
	Op string

	// Tool is the canonical identity involved, when the failure is scoped to
	// one declaration.
	Tool string

	// Detail is safe context. Use [Errorf] rather than assembling it from
	// untrusted text.
	Detail string
}

func (e *Error) Error() string {
	var b strings.Builder
	b.WriteString("worker: ")
	if e.Op != "" {
		b.WriteString(e.Op)
		b.WriteString(": ")
	}
	if e.Tool != "" {
		b.WriteString(e.Tool)
		b.WriteString(": ")
	}
	b.WriteString(string(e.Reason))
	if e.Detail != "" {
		b.WriteString(": ")
		b.WriteString(e.Detail)
	}
	return b.String()
}

// ReasonOf reports the Reason carried by err, or an empty Reason when err is
// not a worker-protocol failure.
func ReasonOf(err error) Reason {
	if we, ok := errors.AsType[*Error](err); ok {
		return we.Reason
	}
	return ""
}

func failf(reason Reason, op, tool, format string, a ...any) *Error {
	return &Error{Reason: reason, Op: op, Tool: tool, Detail: fmt.Sprintf(format, a...)}
}
