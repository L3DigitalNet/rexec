# EV-004 — Worker contract, integrity, containment, fault, and concurrency proof

Sanitized summary of the committed evidence for plan task T2 (`docs/plans/2026-08-09-rexec-v0-2.md`), proof `PV-T2-001`, requirements REQ-002, REQ-003, REQ-009 and REQ-014.

This document records what was proven and where the proof lives. It contains no artifact bytes, no credentials, no environment contents, and no worker endpoint identity.

## Scope

| Item | Value |
| --- | --- |
| Producing task | T2 — worker protocol and exact-tool transaction |
| Contracts frozen | `worker-compatibility-v1`, `worker-layout-v1`, `client-protocol-v1`, `convergence-request-v1`, `convergence-result-v1`, `exact-tool-identity-v1`, `receipt-v1`, `store-v1` |
| Client packages | `internal/worker`, targeted `internal/remote` protocol transport |
| Golden corpus | `testdata/worker-contract/` |
| Environment | Isolated temporary worker filesystem plus a fake installer; no SSH, no network, no live worker |

## How the proofs are run

Contract, integrity and concurrency behavior is exercised against the production protocol scripts themselves, executed by a POSIX shell over a temporary directory tree with a stand-in installer on `PATH`. The properties under test — advisory locking, atomic publication, process-group termination, residue after interruption — live in those scripts, so a Go-level mock would have proven nothing about them. The transport seam is an interface, which is what keeps the whole suite free of SSH and of network access.

## Contract proofs

- Compatibility is exact equality. Each of `record`, `baseline_schema`, `protocol_schema`, `store_schema`, `receipt_schema`, `layout_schema` and `mise_version` is proven to reject a single differing value, in both the older and newer direction, before any mutation.
- Malformed compatibility records fail closed: missing key, unknown key, duplicate key, non-`key=value` line, and non-numeric numeric fields.
- The probe reads live worker facts rather than trusting the operator manifest: a worker whose running installer release differs from the manifest's claims is rejected as a pin mismatch.
- A declaration requiring a backend the worker does not report fails before mutation.
- The golden corpus pins the compatibility record, the convergence request and result documents, the receipt document, the full identity digest table, and the three protocol scripts, so client and worker baseline compare against one committed source.
- The identity fixture covers all twelve pinned core names and one identity for each of the eight qualified backend classes, all distinct.

## Integrity proofs

- Every artifact-affecting identity field participates in the store address: changing any one of schema, backend, name, version, platform, url, verify, checksum, mechanism, installer version or store schema produces a different digest, and no two mutations collide.
- Verification claims are honest and fail closed. A declaration that asked for a named native mechanism publishes no receipt unless that exact mechanism appears in the install's captured debug evidence; a different native mechanism does not satisfy it. Progress labels printed before an attempt are explicitly proven not to count as evidence.
- Declared-checksum declarations record `declared_checksum`; registry-backed declarations record `backend_registry`, upgraded to `native` only when a stronger mechanism was actually observed.
- Receipts are tamper-evident: an edited identity is detected by the recorded digest, an unknown mechanism claim is refused, a foreign identity or receipt schema is refused, and an unknown field from a future generation fails closed.
- Captured install text never reaches a receipt or a diagnostic; only closed-vocabulary evidence tokens are persisted, and evidence collection is bounded.

## Containment proofs

- Shared state is addressed by identity digest, so no repository-authored byte becomes a path component.
- The client contributes exactly one path component — the workspace identity — and it is restricted to a single conservative segment; traversal, absolute, empty, spaced, control-bearing and over-long values are refused.
- Worker-reported roots must be absolute, clean, control-free and non-root, and the store-scoped roots must carry the current store schema, which is what keeps a schema change in a new root.
- A receipt cannot steer activation outside its identity directory: absolute, traversing, unclean and control-bearing install paths are refused.
- Every value a repository can influence reaches the worker as one argument. A hostile argv containing command separators, substitutions, quotes, tabs, newlines, leading dashes, an empty element and non-ASCII text round-trips as data, and the protocol transport rejects an empty vector or a NUL-bearing argument before it can reach the transport.
- Protocol operations carry no environment assignments and no remote directory change.
- Diagnostics are classified and redacted: a transport error carrying a full command line is replaced by its classification, and a source credential embedded in a declaration does not appear in a rejection message.

## Fault proofs

- Publication is atomic and validated first. An interruption at the narrowest window — installed tree in place, receipt not yet renamed — leaves no receipt, no visible staged receipt, and no activatable identity; the moved tree remains inert reclaimable residue, and the next request converges idempotently.
- A failed acquisition publishes nothing and classifies as an install failure.
- Capacity is a precondition: below the floor, acquisition never begins and no receipt is published.
- Each exact identity carries its own deadline. A timed-out identity terminates the whole remote process group — proven by asserting a grandchild process is gone — while receipts published earlier survive byte-identically, and the retry reinstalls only what is missing.
- Channel loss reaches the transaction as a hangup and terminates the owned process group; nothing is published.
- Caller cancellation is classified before publication and publishes nothing.
- A tampered or prior-schema receipt forces reconvergence rather than activation, and prior-schema bytes are left byte-identical.
- Malformed protocol responses — an unrequested digest, a non-zero lookup status, an undecodable payload — are classified, and an undecodable receipt degrades to a reconvergence rather than a hard failure.

## Concurrency proofs

All concurrency proofs run under the race detector.

- Two concurrent cold requests for one identity serialize on the worker's advisory lock, perform exactly one acquisition, and agree on the published result; the loser reports reuse rather than claiming an install it did not perform.
- A warm activation completes while another process holds the cold-install lock, proving the read-only path never waits on mutation.
- Eight concurrent warm activations resolve the same receipts with no mutation of the shared store.

## Commands

| Command                                                      | Result |
| ------------------------------------------------------------ | ------ |
| `rexec -- go test -race ./internal/worker ./internal/remote` | pass   |
| `rexec -- make go-check`                                     | pass   |

## Residual risk

- Registry-backed backends rely on their package registry and authenticated transport; that residual supply-chain exposure is accepted by the worker specification and is recorded truthfully as `backend_registry` rather than being overstated.
- The installer's own behavior is represented here by a stand-in. Live confirmation against the pinned release on the reference worker belongs to task T7 and its evidence, not to this document.
