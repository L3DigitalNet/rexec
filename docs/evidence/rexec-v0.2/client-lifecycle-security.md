# EV-005 — Client lifecycle, local-start, transport-loss, pull-containment, race, and release-build proof

Sanitized summary of the committed evidence for plan task T4 (`docs/plans/2026-08-09-rexec-v0-2.md`), proof `PV-T4-001`, requirements REQ-004, REQ-005, REQ-006, REQ-008, REQ-010 and REQ-019.

This document records what was proven and where the proof lives. It contains no command contents, no repository file contents, no credentials, no environment values, and no worker endpoint identity.

## Scope

| Item | Value |
| --- | --- |
| Producing task | T4 — remote-only run lifecycle cutover |
| Contracts consumed | `schema-1-config-v1`, `target-cli-v1`, `exit-reason-map-v1`, `worker-compatibility-v1`, `worker-layout-v1`, `client-protocol-v1`, `convergence-request-v1`, `convergence-result-v1` |
| Client surface | `cmd/rexec/{app,run,policy,runlog}.go`, targeted `internal/{sync,runlog}` |
| Environment | Hermetic sandbox: private `HOME`, config and cache directories, a Git repository per test, fake `ssh` and `rsync` on `PATH`, and an in-process worker transport. No network and no live worker. |

## How the proofs are run

The lifecycle is exercised end to end inside the test binary. Two seams make that hermetic without weakening the proof:

- `ssh` and `rsync` are resolved through `PATH`, so a temporary directory holding two shell scripts intercepts every transport call and records the exact argv each one received.
- The worker protocol is answered at the transport interface rather than over the fake `ssh` script, because the compatibility probe reads an operator-owned manifest at a compiled absolute path a test cannot create. The real `internal/worker` parsing, exact-equality validation, receipt authoring, receipt validation and activation still run; only the remote shell scripts are stood in for, and EV-004 owns their proof.

A supplementary end-to-end suite executes the built binary in a sandboxed Git repository against a host name that cannot resolve, so the released artifact — not only the in-process pipeline — is proven to have no local execution path.

## Local-start proofs (REQ-004, FR-006)

A sentinel executable is placed on `PATH` and named as the requested command. It appends to a marker file whenever it is executed, so "zero local starts" becomes an observable property rather than an assertion about code shape. The marker is proven absent across every fault class:

- removed `--local` and `--remote-only` intent, which is rejected with the migration guidance and never reaches the transport;
- missing root configuration, and an unmigrated `.rexecignore` at the root;
- an incompatible worker baseline, and a worker channel lost during the compatibility probe;
- a convergence that cannot satisfy the declared environment;
- a synchronization failure, a source tree that never quiesces, and a synchronization killed mid-flight;
- a transport that dies once the command may have started.

The same canary runs against the built binary for removed flags, an unreachable worker, and a missing root configuration.

There is no local execution path in the run lifecycle at all: the fallback branch, the `--local` branch and the local runner were deleted rather than guarded.

## Phase and outcome proofs (REQ-004, REQ-006)

- Each fault class above produces its specified status and correlated reason: `21`/`client_config`, `20`/`worker_unavailable`, `25`/`setup_unsatisfied`, `22`/`sync_failure`, `23`/`completion_unknown`.
- A completed command's status is returned unchanged for every value that collides with a rexec failure status — `2`, `3`, `20`, `21`, `22`, `23`, `24`, `25` and `127` — each carrying reason `command_exit` and no failure classification. The reason, not the number, is the discriminator.
- Cancellation before command start returns `21`/`pre_command_cancelled` with the command never started, proven while a cold transaction is deliberately stalled.
- Cancellation after possible command start returns `23`/`completion_unknown_cancelled`, pulls nothing, and terminates the remote process group: the remote command forks a grandchild that records its pid, and the test asserts that pid is gone after cancellation.
- Transport loss after possible start reaches the transport exactly once. No retry exists.
- A missing executable passes `127` through with a diagnostic that names the declared tool when the configuration declares one.

## Source-authority and synchronization proofs (REQ-005)

- The push carries `--delete` and `--delete-delay`, so a local deletion reaches the mirror and a moved file is never removed before its replacement arrives.
- Against the real `rsync`, the schema-1 syncer mirrors saved dirty content and untracked files and propagates a local deletion, while `.git/`, the record directory and configured exclusions stay local.
- Exclusion order is proven: mandatory rules precede the built-in defaults, which precede `[sync].exclude`. `.rexecignore` contributes nothing — schema-1 loading rejects the file, and the schema-1 exclusion builder never reads it.
- A nested invocation runs in the worker directory matching the caller's position under the repository root.
- The workspace lock spans synchronization, execution and pull; a busy workspace with `--no-wait` fails fast at the lock phase with `21`.
- The client contributes exactly one contained worker path segment. Hostile repository directory names sanitize to a single segment, and the collision-resistant identity suffix survives truncation.

## Transport and containment proofs (REQ-006, NFR-001)

- The effective validated schema-1 SSH options reach direct SSH and both rsync directions. Push and pull argv are asserted to carry the remote shell with `BatchMode`, `ConnectTimeout`, `ServerAliveInterval` and `ServerAliveCountMax`; their absence on any one of the three fails the test, which is the negative control.
- A remote-shell token that `rsync` would word-split is dropped rather than silently becoming two arguments.
- Standard input reaches the command byte-identically in both argv and `--shell` mode, for a small payload, a payload well past a pipe buffer, and a binary payload spanning all byte values. Length is asserted separately from content, so truncation cannot pass as success.
- A traversing `--pull` is rejected before rsync is invoked.
- The converged tools reach the command as a PATH prefix joined onto the worker's own PATH by an exec wrapper, so argument boundaries and standard input are untouched. A PATH entry containing `:` or a control byte is refused before command start rather than cleaned.

## Artifact-retrieval proofs (REQ-006, FR-013)

- A successful pull keeps the command status.
- A pull failure after a successful command returns `24` with reason `pull_failure`.
- A pull failure after a failed command returns the command status with reason `command_exit` and the pull reason recorded separately, so both conditions are visible.
- Bytes already written locally are never removed: a partially retrieved artifact survives every pull outcome for explicit inspection.

## Concurrency and job proofs (REQ-008)

- `--jobs` outranks `[execution].jobs`, which outranks the worker's reported CPUs.
- The effective worker CPU count is the narrowest positive source among online, affinity and quota, so a cgroup ceiling is never oversubscribed.
- A worker reporting no positive CPU source degrades the probe, not the invocation: `REXEC_JOBS` stays unset unless the caller or the configuration named a count, and an explicit `--jobs` still applies.
- `pytest` receives `-n` only when the xdist probe confirms the plugin in the command's own activated environment; a shell expression is never rewritten.

## Record proofs (REQ-019)

- Every run record carries the full §18.5 inventory: correlation id, start and completion times, duration, version, workspace identity, remote alias, mode, command mode, redacted argv, relative directory, sync passes and duration, convergence duration, warm and installed tool counts, detected CPUs, effective jobs, phase, remote-execution boundary, command status, exit status, outcome reason and requested artifacts. An argv run and a `--shell` run are both covered.
- `history.jsonl` rotates at the configured bound, which is the same value `config show` publishes, and one previous generation is retained.
- `diagnostics.log` is append-only with no automatic bound: a later invocation grows the file and every prior correlation id remains readable.
- Both record files live under the mandatory `.rexec/` exclusion, so no configuration can push them into the mirror.
- Distinctive markers placed in a caller argument, a `--env` value, a `--shell` expression and the command's own output appear in neither persistent record. Argv is reduced to executable identity plus a redaction count, and shell source is fully opaque.
- A configuration failure still leaves a correlated record and diagnostic, so the earliest failure class is diagnosable.

## Warm-path proof (REQ-010)

A cold invocation performs exactly one acquisition and records one installed tool. The immediately following unchanged invocation performs zero acquisitions and records one reused tool, proving that a warm run reuses published receipts and reinstalls nothing while still synchronizing its delta.

## Commands

| Command | Result |
| --- | --- |
| `rexec -- go test -race ./cmd/rexec ./internal/sync ./internal/lock ./internal/parallel ./internal/safety ./internal/exec ./internal/runlog` | pass |
| `rexec -- go test -race ./...` | pass |
| `rexec -- make go-check` | pass |
| `make go-release-build VERSION=v0.2.0-rc1` (local) | pass |

Release artifacts produced locally under `dist/` and deliberately not committed:

| Artifact | SHA-256 |
| --- | --- |
| `rexec-v0.2.0-rc1-linux-amd64` | `2ca785d0c6ad7ec6472d668528ad66aa1d0d2927b5562650df4da26fb2487252` |
| `rexec-v0.2.0-rc1-darwin-arm64` | `3c3b0236e987ab4b75c04a780027312baf925b82086161fd7c8c391dc57d8f00` |

The digests above bind these artifacts to the T4 source commit. T6 rebuilds the candidate from the final client and management surfaces and records its own identities; T8 owns the released artifact identity and the per-architecture smoke contract.

## Residual risk

- The worker protocol is answered at the transport interface in this suite. The shell scripts, the advisory lock, atomic publication and worker-side process-group termination are proven in EV-004, and live confirmation against the reference worker belongs to T7.
- The `darwin/arm64` artifact is built but not started here; NFR-005 requires it to be smoke-tested on its named architecture, which is T8's obligation.
- Convergence quiescence is bounded by `rsync`'s size-plus-second quick check, as it was before this task: a rewrite that changes neither size nor whole-second timestamp can pass as stable. The specification accepts that bound.
