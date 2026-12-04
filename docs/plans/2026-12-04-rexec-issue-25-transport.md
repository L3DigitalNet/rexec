---
plan_format: 3
title: 'Rexec GitHub #25 SSH Multiplexing and Batched Pull Implementation Plan'
slug: 'rexec-issue-25-transport'
status: active
revision: 1
revises_revision: 0
revision_reason: 'initial plan'
pause_reason: ''
source: 'spec:docs/specs/rexec-tool.md revision 0.16 (SPEC-IUFN), GitHub #25 transport correction'
spec_ref: 'docs/specs/rexec-tool.md'
created: 2026-12-04
updated: 2026-12-04
owners:
  - 'Chris Purcell'
---

# Rexec GitHub #25 SSH Multiplexing and Batched Pull Implementation Plan

> **Definition, not state.** Authoring drafts live in `.project-pipeline/2026-12-04-rexec-issue-25-transport/authoring/`; generated execution status and evidence pointers live in `.project-pipeline/2026-12-04-rexec-issue-25-transport/execution/`.

## 1. Objective

Deliver the GitHub #25 transport correction specified by SPEC-IUFN revision 0.16: FR-038 through FR-041, NFR-007, ERR-014, and IR-004's multiplexing clause. Today every remote step of a run or `sync` opens a fresh, sequential SSH connection, and every `--pull` path costs a resolution session plus an rsync (four sessions when a symlink renames it). The 2026-12-04 profile attributes the control-plane cost of small workloads to that connection setup: 41.3 s for a zero-pull repeat run and about 3.6 s per pulled path at 134–210 ms RTT.

After this plan, each run and `sync` invocation owns one OpenSSH multiplexing master in a private control directory, routes every worker session through it with no direct fallback, and tears it down on every exit path; and an explicit retrieval resolves all requested paths in one round trip and transfers every direct path in one rsync. No worker contract, configuration key, schema, exit status, reason token, or record format changes.

The principal invariant is that **multiplexing and batching change cost, never meaning**: every per-phase classification, the FR-031 protected span and its release-by-process-exit, confinement, explicit pull ownership, no-delete retrieval, and one `PullError` per failed path hold exactly as released, and the parts where a multiplexed channel behaves differently from a connection — killing a session's client closes a channel, not a connection — are re-proven against a real OpenSSH client and server, not assumed.

## 2. Authority and Source Map

| Source | Source Role | Authority / Use | Version / Date | Affected Plan Surface |
| --- | --- | --- | --- | --- |
| `spec:docs/specs/rexec-tool.md` | normative | FR-038, FR-039, FR-040, FR-041, NFR-007, IR-004, ERR-014, D-021 through D-024, EC-034 through EC-044, A-005 through A-008, NG-010, WH-005, WH-006, OQ-006, OQ-007, §8.5, §10.4, §12.2, §12.3, §13.5, §17.1 GitHub #25 items, §17.3, §18.3, §18.5 receipt method, §18.7 deliverables; and as preserved behavior FR-010 through FR-013, FR-031, FR-037, NFR-002, IR-005, ERR-002, ERR-006 through ERR-009, ERR-012, ERR-013, DEV-003 | revision 0.16, 2026-12-04 | §§1–13, every task |
| `request` | normative | Authorizes this plan for GitHub #25 only, records the owner's settled decisions (scope is multiplexing plus batched pull; master lifetime is per invocation with no sharing and no lingering master; no fallback to local execution and no weakening of any safety contract), and excludes Git-context session collapsing and any worker-contract change | 2026-12-04 | §1, §3, §11.3 |
| `repo:internal/remote/remote.go::SSHArgs` | current-state evidence | The single owner of `ssh` argv; emits `BatchMode`, `ConnectTimeout`, `ServerAlive*`, then `--`, alias, command. Its package comment claims `~/.ssh/config` stays authoritative for multiplexing, which FR-040 changes for run and `sync` | `rev-110` | §4, §5, T4 |
| `repo:cmd/rexec/app.go::remoteShell` | current-state evidence | Derives rsync's `--rsh` from `SSHArgs`, so every option added there reaches every rsync transfer | `rev-110` | §5, T4 |
| `repo:internal/sync/args.go::remoteShellArg` | current-state evidence | Drops any `--rsh` token containing whitespace; a control path with whitespace would silently lose its option, which FR-039's character set forbids | `rev-110` | T2, T4 |
| `repo:internal/remote/ops.go::TerminateGroup` | current-state evidence | Best-effort remote group kill over its own connection with a detached 20 s timeout after cancellation or transport loss (DEV-003) | `rev-110` | T4 |
| `repo:internal/remote/ops.go::ResolveUnderRoot` | current-state evidence | One `realpath -e` containment round trip per path | `rev-110` | T6 |
| `repo:internal/remote/ops.go::ArtifactIsDirUnderRoot` | current-state evidence | Re-runs `ResolveUnderRoot` and then a type probe, so a renamed path costs two extra sessions | `rev-110` | T6, T7 |
| `repo:internal/sync/pull.go::Pull` | current-state evidence | Per-path loop: validate, resolve, prepare destination, optional type probe, one rsync; every path attempted; one `PullError` per failure; non-zero rsync is failure | `rev-110` | T7 |
| `repo:internal/sync/args.go::BuildPullArgs` | current-state evidence | Per-path argv `rsync -rlptD -s --rsh=… -- SRC DEST`, no deletion; parent pairing or exact type-aware destination | `rev-110` | T7 |
| `repo:internal/remote/session.go::StartSession` | current-state evidence | Long-lived holder session over the same `SSHArgs`; release is process exit only | `rev-110` | T4, T8 |
| `repo:internal/remote/exclusion.go::StartExclusionHolder` | current-state evidence | The span holder exits when its stdin reaches end-of-file (`while read -r …; do :; done`), which is the mechanism a killed multiplexed session must still trigger | `rev-110` | T8 |
| `repo:cmd/rexec/run.go::lifecycle` | current-state evidence | Phase order compatibility → convergence → lock → layout (span) → sync → Git context → execute → pull; first worker contact is `worker.Probe` | `rev-110` | T5 |
| `repo:cmd/rexec/run.go::execute` | current-state evidence | Command transport classification around the go-ahead: `20` before it, `23` after it, `terminateRemoteGroup` on loss or cancellation | `rev-110` | T5, T8 |
| `repo:cmd/rexec/manage.go::cmdSyncTarget` | current-state evidence | Standalone `sync` path through `runManaged`, holding the same span | `rev-110` | T5 |
| `repo:cmd/rexec/main.go::run` | current-state evidence | `SIGINT`/`SIGTERM` cancel the root context; `SIGHUP` is not handled | `rev-110` | T5 |
| `repo:internal/exec/process_unix.go::setProcessGroup` | current-state evidence | Children share the caller's process group only when stdin is the foreground terminal; otherwise `Setpgid` | `rev-110` | T3 |
| `repo:internal/exec/exec.go::Start` | current-state evidence | Asynchronous child with `TERM` then `KILL` after `terminateGrace` (2 s) on context cancellation | `rev-110` | T3 |
| `repo:internal/worker/converge.go::cold` | current-state evidence | Client-side convergence deadline is a backstop behind the worker's watchdog; it kills the local ssh process | `rev-110` | T8 |
| `repo:cmd/rexec/harness_test.go::fakeSSH` | current-state evidence | Hermetic fake `ssh` that `eval`s the last argument; it has no master or `-O` mode, so a master argv would be misread as a command | `rev-110` | T5 |
| `repo:docs/usage.md` | current-state evidence | EXECUTION MODEL, ARTIFACT PULL, and PREREQUISITES sections that describe the transport and retrieval | `rev-110` | T11 |
| `repo:docs/handoff/architecture.md` | current-state evidence | Component map naming the transport | `rev-110` | T11 |
| `repo:docs/handoff/specs-plans.md` | current-state evidence | The specification and plan index this plan's records update | `rev-110` | T12 |

Conflict precedence: SPEC-IUFN revision 0.16 controls every behavioral obligation; the request controls scope only. Repository sources describe the starting state, never the target. The issue's statement that a renamed pull path costs "a third session" is superseded by the source: `ArtifactIsDirUnderRoot` re-resolves before probing, so it costs two more; the spec records the corrected count.

## 3. Scope, Boundaries, and Constraints

### 3.1 In Scope

- The control directory: candidate selection, character-set and 90-byte budget, exclusive creation, ownership and mode verification, and the stale-residue sweep (FR-039).
- The per-invocation master: argv, new session without a controlling terminal, parent-death binding, readiness through `-O check`, teardown on every controlled exit path, and ERR-014 classification (FR-038).
- Session routing for run and `sync`: rexec-owned connection-sharing options before the alias, the fallback guard, replacement before the protected span only, the standalone group-termination exception, and master-exit diagnostics (FR-040, IR-004).
- Batched retrieval: one resolution round trip, one shared transfer for direct paths, per-path transfers for aliased and overlapping paths, and the attribution pass (FR-041).
- Re-proof against a real OpenSSH client and an unprivileged loopback `sshd` of cancellation, channel loss, the convergence backstop, span-holder and workspace-lock release, and the go-ahead boundary; live repetition and NFR-007 receipts on the reference worker.
- Documentation and §17.3/§17.1 records for the above.

### 3.2 Out of Scope and Deferred

- Collapsing the Git-context phase's sequential guard and transfer sessions (WH-005); it benefits from FR-040 automatically.
- Multiplexing `setup`, `doctor`, `clean`, or `reclaim` (WH-006, OQ-006).
- A configuration opt-out for multiplexing (OQ-007): no key is added.
- Any SPEC-8T82 worker change, including an `sshd` `MaxSessions` floor (A-005).
- Release, tagging, and deployment of the candidate; they need separate authorization after this plan's records land.
- Handling `SIGHUP` in the client; an unhandled `SIGHUP` terminates rexec without cleanup today and is covered by the parent-death binding rather than changed.

### 3.3 Ownership and Preserved Behavior

| Boundary | Owner / Responsibility |
| --- | --- |
| Plan owns | `internal/remote` multiplexing, control-directory, and batched-resolution code; the `internal/exec` session/parent-death option; `internal/sync` batched retrieval; run and `sync` lifecycle wiring; the loopback test harness; the GitHub #25 evidence directory; the documentation and records named in T11 and T12 |
| Depends on | System OpenSSH client and server binaries for the loopback proofs; the reference worker reachable as the `rexec` alias for T10; rsync on both ends (A-008) |
| Does not own | SPEC-8T82 and the worker baseline; the user's `~/.ssh/config`; management operations other than `sync`; Git-context session structure; releases |
| Must preserve | Every exit status and reason token; the go-ahead boundary and its `20`/`23` split; FR-031 release by process exit; ERR-012 and ERR-013 observation semantics; FR-012/FR-013 pull semantics and partial-artifact retention; FR-037 progress privacy and scoping; the history and diagnostics formats; every management operation's direct-connection behavior |

### 3.4 Constraints and Authorization

- Go work uses the module and toolchain declared in `go.mod`; run `make go-format` for fixes and `make go-check` before reporting Go changes complete (repository instructions).
- Moderate or heavy CPU workloads — test suites, builds, linters — run through `rexec --` followed by the command; cheap single-file checks may run locally.
- No local-execution fallback, no weakened verification or confinement, and no new exit status or reason (request; spec §8.5).
- Live acceptance in T10 is ordinary client use of the reference worker through a disposable local clone and its own workspace; it is authorized by this plan. Any step that would change worker configuration, the baseline, or another repository's workspace is out of scope and stops the task for owner direction.
- Other work may be in flight in this checkout: every task preserves unrelated edits and stages only its own files.

## 4. Current State and Target State

### 4.1 Current State

`remote.Client.SSHArgs` is the single `ssh` argv builder; `Run`, `Output`, `RunControl`, `RunProtocol`, `StartSession`, the exclusion holder, `TerminateGroup`, and rsync's `--rsh` (through `runContext.remoteShell`) all derive from it, and each starts its own connection. `rexec sync` and run share `runContext`. The span holder is a long-lived session whose worker process exits on stdin end-of-file. `TerminateGroup` reconnects after loss with a detached 20 s budget. Retrieval loops per path with `ResolveUnderRoot` and, for a renamed basename, `ArtifactIsDirUnderRoot` (two more sessions). The hermetic harness fakes `ssh` by evaluating its last argument and has no master mode. There is no real-OpenSSH test anywhere in the repository.

### 4.2 Target State

Run and `sync` hold one master per invocation; every session they start carries `ControlMaster=no`, the invocation's `ControlPath`, `ControlPersist=no`, and the fallback guard before the alias; the master is replaced only before the span; group termination uses the master or one standalone connection; teardown runs on every controlled exit path and the parent-death signal covers the rest. Retrieval is one resolution session plus one shared transfer plus one transfer per aliased path. A build-tagged loopback suite proves the OpenSSH-dependent behavior; the live receipts show one connection per invocation and before/after improvement with byte-identical outputs.

### 4.3 Delta Summary

| Area | Current | Target | Must Preserve |
| --- | --- | --- | --- |
| Connections per run or `sync` | One per session (25 for a zero-pull Git-context repeat run) | One master; sessions are channels | Classification of every session failure by phase |
| User SSH configuration | Authoritative for multiplexing | rexec options win for run and `sync` only | Management operations unchanged |
| Client exit | ssh children orphaned on `SIGKILL` until their pipes break | Master bound by parent-death signal; nothing remains | Workspace lock and span released by process exit |
| Retrieval sessions | 2 per path, 4 per renamed path | 1 resolution + 1 shared transfer + 1 per aliased path | Destinations, types, no-delete, per-path errors |
| Group termination | Fresh connection | Master when live, else one standalone connection | Best-effort, classification-neutral, 20 s bound |
| Tests | Fake `ssh` only | Fake `ssh` with master mode plus real-OpenSSH loopback suite | Every released test's assertion, updated only where argv shape changes |

## 5. Change Surface and Architecture

### 5.1 Components and Ownership

| Component / Surface | Current Responsibility | Planned Responsibility | Paths / Contracts | Owning Task |
| --- | --- | --- | --- | --- |
| Loopback OpenSSH harness | None | Start an unprivileged `sshd` on loopback with private host and user keys, a `-F` user configuration, and a connection log | `internal/sshtest/` (`loopback-harness-v1`) | T1 |
| Control directory | None | Select, create, verify, sweep, remove | `internal/remote/muxdir.go` (`control-dir-v1`) | T2 |
| Process start options | `Setpgid` by terminal rule | Add new-session and Linux parent-death options for one child | `internal/exec` (`exec-detached-v1`) | T3 |
| Master | None | Start, readiness, exit observation, replacement, teardown | `internal/remote/mux.go` (`mux-master-v1`) | T3 |
| Session argv | `SSHArgs` without sharing options | Multiplexed-session and standalone argv; replacement hook; seal | `internal/remote/remote.go`, `internal/remote/ops.go` (`mux-session-argv-v1`) | T4 |
| Run and `sync` lifecycle | Direct sessions | Own the master, seal at span, tear down, classify | `cmd/rexec/run.go`, `cmd/rexec/manage.go`, `cmd/rexec/app.go` | T5 |
| Batched resolution | Per-path resolver and type probe | One round trip for all paths | `internal/remote/ops.go` (`pull-resolution-v1`) | T6 |
| Batched transfer | Per-path rsync | Shared `--files-from` transfer, per-path aliased transfers, attribution pass | `internal/sync/pull.go`, `internal/sync/args.go`, `internal/sync/sync.go` (`pull-batch-argv-v1`) | T7 |

### 5.2 Control / Data / State Flow

The master starts at the first worker contact — before `worker.Probe` in run and before `openWorker` in `sync` — after the control directory is created. Every `Client` session start passes one choke point that, while the invocation is unsealed, replaces a master already observed exited; after `acquireSpan` succeeds the lifecycle seals the binding and no replacement happens again. rsync's `--rsh` is computed once from the same binding; because a replacement master reuses the same `ControlPath` (after rexec unlinks the dead socket inside its private directory), the computed `--rsh` stays valid, and no rsync runs before the span anyway. On every exit path, the lifecycle returns (releasing the span holder and running any group termination first), then the outer function tears the master down, logs the result to diagnostics, and only then finishes the history record.

Trust boundaries: the control directory is private local state; nothing in it is read back except the socket by OpenSSH. Batched resolution output is untrusted worker output and is parsed fail-closed. The shared transfer names only paths whose canonical relative path equals the requested one.

### 5.3 Change-Surface Matrix

| Surface | Applies? | Invariant / Required Change | Proof | Task |
| --- | --- | --- | --- | --- |
| Behavior | yes | Connections and retrieval sessions shrink; outcomes do not change | PV-T5-001, PV-T7-001, PV-T8-001 | T5, T7, T8 |
| Architecture / dependency direction | yes | `internal/remote` owns multiplexing; `cmd/rexec` owns lifetime; `internal/sync` consumes a resolver hook only | PV-T4-001, PV-T7-001 | T4, T7 |
| Public / cross-task interface | yes | `control-dir-v1`, `mux-master-v1`, `mux-session-argv-v1`, `pull-resolution-v1`, `pull-batch-argv-v1` (Appendix A) | PV-T2-001, PV-T3-001, PV-T4-001, PV-T6-001, PV-T7-001 | T2, T3, T4, T6, T7 |
| Data / state | yes | One ephemeral local control directory per invocation; no history, diagnostics schema, or worker state change | PV-T2-001, PV-T5-002 | T2, T5 |
| Configuration | no | No key added (OQ-007); `[ssh]` options apply to the master unchanged | PV-T4-001 | T4 |
| Security / trust | yes | Private control directory, precedence over user configuration, fallback guard, batched containment | PV-T1-001, PV-T2-001, PV-T6-001, PV-T8-001 | T1, T2, T6, T8 |
| Compatibility / migration | yes | Client-only; rollback is a binary restore; management operations unchanged | PV-T5-002, PV-T9-001 | T5, T9 |
| Operations / deployment | yes | Live acceptance and receipts on the reference worker; no release | PV-T10-001 | T10 |
| Documentation | yes | Usage, help, handoff architecture, irreducible costs | PV-T11-001 | T11 |
| Durable evidence | yes | Loopback proof summary, gate record, receipts, live acceptance | EV-001, EV-002, EV-003, EV-004 | T8, T9, T10 |

### 5.4 Binding Decisions

| ID | Decision | Rationale | Source | Affected Task(s) |
| --- | --- | --- | --- | --- |
| D-001 | The FR-040 fallback guard is `-o ProxyCommand=false` on every multiplexed session and never on the master or a standalone connection. | A mux client consults `ProxyCommand` only when it falls back to connecting; `false` then fails at once and ssh exits `255`. Command-line `-o` precedes user configuration, so it also overrides a user `ProxyJump` for the guarded session only, while the master keeps the user's real proxy settings. Observed on this workstation on 2026-12-04 with OpenSSH 10.6: an absent control socket plus this guard exits `255` in about 20 ms. T1 proves the positive path against a live master before T4 depends on it; if T1 refutes it, stop and reopen spec D-022. | spec D-022, FR-040 | T1, T4 |
| D-002 | The master argv is `ssh` + the schema-1 options + `-o ControlMaster=yes -o ControlPath=P -o ControlPersist=no -N -- ALIAS`, stdin `/dev/null`, stdout discarded, stderr captured to a bounded buffer for the ERR-014 diagnostic. | Exactly the FR-038 option set; `-N` opens no session channel; a bounded stderr keeps OpenSSH's own failure text available without unbounded growth. | spec FR-038, ERR-014 | T3 |
| D-003 | Readiness is a loop of `ssh -o ControlPath=P -O check -- ALIAS` at a short fixed interval until it exits `0`, the master exits, or the context is cancelled; no new timeout is introduced. | OpenSSH creates the control socket only after authentication, and `-O check` is local; the spec adds no deadline, and `ConnectTimeout` plus cancellation already bound the connect phase as they bound a direct session today. | spec FR-038, D-021 | T3 |
| D-004 | The master runs with `Setsid` and, on Linux, `Pdeathsig: SIGTERM`, started from a goroutine that holds `runtime.LockOSThread` for the master's whole life; its context is detached from the caller's and cancelled only by teardown. | Linux delivers the parent-death signal when the creating thread exits, not the process, so the thread must outlive the master; a detached context keeps caller cancellation from killing the master before group termination runs. Non-Linux builds compile without the parent-death option (Darwin is build-only, NFR-005). | spec FR-038, D-021 | T3 |
| D-005 | `remote.Client` gains an optional multiplexing binding; a nil binding reproduces today's argv byte for byte. Only run and `sync` set it. | Keeps `SSHArgs` the single argv owner and makes "management operations unchanged" a structural property. | spec FR-038, WH-006 | T4, T5 |
| D-006 | Replacement is a pre-session hook inside `Client` that runs only while the binding is unsealed; the lifecycle seals it immediately after `acquireSpan` succeeds. Before re-binding, rexec unlinks the dead socket inside its own verified directory so the replacement reuses the same `ControlPath`. | One choke point; the rsync `--rsh` computed later stays valid; OpenSSH refuses to bind over an existing socket path. | spec FR-040, D-022 | T4, T5 |
| D-007 | `TerminateGroup` uses the multiplexed argv when the master is live and otherwise a standalone argv with `-o ControlMaster=no -o ControlPath=none` and no guard. | FR-040's only permitted standalone connection; `ControlPath=none` keeps it off any user master. | spec FR-040, DEV-003 | T4 |
| D-008 | Teardown runs in the outer run and `sync` functions after the lifecycle body returns and before the history record is finished: `ssh -O exit`, then context cancellation (`TERM`, then `KILL` after `terminateGrace`), reap, unlink socket, remove directory; every failure is a diagnostic line only. | The lifecycle body already releases the span holder and runs group termination before returning; diagnostics are still open; the status is already decided. | spec FR-038, ERR-014 | T5 |
| D-009 | Batched resolution sends the root and every validated absolute target as argv to one `sh -c` script and reads one header line — the token `root`, a tab, and the canonical root — plus exactly one line per target: the token `ok`, a tab, `d` or `f`, a tab, and the canonical path; or the token `err`, a tab, and a reason. The canonical path is the remainder of its line. Any count, order, or token mismatch fails every path as a control failure. | Paths are already validated newline-free; per-target records keep per-path attribution; a fail-closed parse treats worker output as untrusted. | spec FR-041 | T6 |
| D-010 | The shared transfer is `rsync -rlptD -s --rsh=… --no-implied-dirs --from0 --files-from=LIST -- HOST:CANONICAL_ROOT/ DEST_ROOT/`, with LIST holding the direct paths' requested relative paths. | Reproduces per-path placement exactly for direct paths; `--files-from` implies `--relative`, and `--no-implied-dirs` keeps local ancestor attributes untouched; no `--delete`. Whether LIST is stdin or a private temporary file is executor discretion. | spec FR-041, D-024 | T7 |
| D-011 | A request is aliased when its canonical path differs from canonical root plus requested path, or when its cleaned requested path equals, or is a component-wise prefix of or prefixed by, another request's. | Local destinations are always the requested path and local symlinked parents are rejected, so lexical comparison is exact; excluding every overlap removes any order dependence from the shared transfer. | spec FR-041, EC-041 | T7 |
| D-012 | The loopback suite is build-tagged `loopback`, skips with an explicit reason only when the OpenSSH server binary is absent, and is a required command in T8 and T9 rather than part of `make go-check`. | Keeps the default gate hermetic while making the real-OpenSSH proofs mandatory where this plan requires them; a silent skip cannot pass T8 because PV-T8-001 asserts the case count. | spec §17.1, §17.2 | T1, T8, T9 |

## 6. Requirements and Acceptance

| ID | Requirement | Source | Priority | Owner Task | Task(s) | Proof(s) |
| --- | --- | --- | --- | --- | --- | --- |
| REQ-001 | The OpenSSH behaviors A-007 names hold on the supported client: a 90-byte `ControlPath` binds and a 91-byte one fails through the temporary bind name; an absent control socket makes an unguarded mux client connect directly; the D-001 guard makes it exit `255` with no new connection; command-line connection-sharing options beat a `-F` user configuration declaring its own master | `spec:docs/specs/rexec-tool.md` A-007, FR-039, FR-040, D-022 | Must | T1 | T1 | PV-T1-001 |
| REQ-002 | The control directory is selected, named, budgeted, created, verified, swept, and removed exactly as FR-039 states | `spec:docs/specs/rexec-tool.md` FR-039, D-023, EC-035, EC-036 | Must | T2 | T2 | PV-T2-001 |
| REQ-003 | A master starts with the FR-038 options in a new session bound by the parent-death signal, becomes ready only on a passing `-O check`, reports its exit, and tears down within the termination grace | `spec:docs/specs/rexec-tool.md` FR-038, D-021 | Must | T3 | T3 | PV-T3-001 |
| REQ-004 | Every session of a bound client carries the FR-040 options and guard before the alias; an unbound client's argv is unchanged; replacement happens only while unsealed; group termination uses the master or one standalone connection | `spec:docs/specs/rexec-tool.md` FR-040, IR-004, D-022 | Must | T4 | T4 | PV-T4-001 |
| REQ-005 | Run and `sync` own, seal, and tear down the master on every controlled exit path and classify master failures and loss exactly as ERR-014 and FR-040 state, with history unchanged | `spec:docs/specs/rexec-tool.md` FR-038, FR-040, ERR-014, EC-037, EC-038 | Must | T5 | T5 | PV-T5-001, PV-T5-002 |
| REQ-006 | One round trip resolves and classifies every requested path with the existing containment rule and fails closed on a malformed response | `spec:docs/specs/rexec-tool.md` FR-041 | Must | T6 | T6 | PV-T6-001 |
| REQ-007 | Retrieval uses one shared transfer for direct paths and per-path transfers for aliased paths, attributes failures per path, and preserves every destination, type, and no-delete property | `spec:docs/specs/rexec-tool.md` FR-041, FR-012, FR-013, EC-041, EC-042, EC-043 | Must | T7 | T7 | PV-T7-001 |
| REQ-008 | Against a real OpenSSH client and server: teardown on every exit path including client `SIGKILL`, precedence over a user master, the fallback guard, concurrent isolation, span-holder release on a killed multiplexed session, per-phase master-kill parity, cold-lock replacement, convergence backstop parity, local workspace-lock release, and exit-status parity | `spec:docs/specs/rexec-tool.md` FR-038, FR-040, NFR-002, EC-034, EC-039, EC-040, §17.1 | Must | T8 | T8, T13 | PV-T8-001, PV-T13-001 |
| REQ-009 | The full repository gate, the loopback suite, and the spec and Markdown checks pass on the integrated tree | `spec:docs/specs/rexec-tool.md` §17.1 | Must | T9 | T9 | PV-T9-001 |
| REQ-010 | Live reference-worker acceptance records NFR-007 receipts with byte-identical outputs and repeats the cancellation, master-loss, and client-`SIGKILL` cases | `spec:docs/specs/rexec-tool.md` NFR-007, §18.5, §17.1 | Must | T10 | T10 | PV-T10-001 |
| REQ-011 | Usage, help, and handoff architecture describe the multiplexed transport, batched retrieval, and the irreducible costs with the receipts as evidence | `spec:docs/specs/rexec-tool.md` §18.7, §17.1 | Must | T11 | T11, T14 | PV-T11-001, PV-T14-001 |
| REQ-012 | §17.3 rows and §17.1 items for the GitHub #25 requirements record their proofs, and the handoff index points at this plan | `spec:docs/specs/rexec-tool.md` §17.1, §17.3 | Must | T12 | T12, T15 | PV-T12-001, PV-T15-001 |

## 7. Verification and Evidence Strategy

- **Authoritative commands:** `rexec -- make go-check`; `rexec -- go test ./internal/remote/ ./internal/sync/ ./internal/exec/ ./cmd/rexec/`; `rexec -- go test -tags loopback ./internal/sshtest/ ./internal/remote/ ./cmd/rexec/ -run Loopback`; `legacy spec checker validate --strict docs/specs/rexec-tool.md`; the repository's Prettier and markdownlint commands over Git-tracked Markdown.
- **Oracles:** SPEC-IUFN revision 0.16 tables and acceptance criteria; the released per-path retrieval as the placement and byte oracle (run side by side on the same fixture); the server's own connection log as the connection-count oracle; `pgrep`/process-table and filesystem inspection from outside the client for teardown; the worker-side `flock` state probed by an independent process for span release; the IR-005 status table.
- **Negative controls:** an unguarded mux client that does connect (proving the guard test is not vacuous); a user `ControlPersist` that would background a master if rexec's option were missing; a planted symlink, foreign-owned, and wrong-mode control directory; a live concurrent invocation's directory; a renamed symlink that a naive `--files-from` batch would misplace; a vanished file inside a shared batch; a malformed resolution record; a direct-transport kill per phase as the parity baseline.
- **Test layers:** unit (control directory, argv, framing), adapter with the fake `ssh` (classification, lifecycle, session counts), real-OpenSSH loopback integration (multiplexing semantics), live operational acceptance (receipts and live repetition), documentation inspection.
- **External environments:** a Linux host with OpenSSH client and server binaries for the loopback suite (the workstation, or the worker when run through rexec); the reference worker for T10.
- **Evidence:** ordinary command output is ephemeral; EV-001 through EV-004 in Appendix C are durable.
- **Late failure:** a failing verification task stays blocked; append a correction task with `corrects:` and `discovered_from:`, complete it, and rerun from the failing proof.

## 8. Execution Summary

| Task | Title | Disposition | Work Type | Phase | Depends On | Requirement(s) | Primary Proof | Parallel / Conflict |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| T1 | Loopback OpenSSH harness and A-007 proofs | active | behavior | P1 | None | REQ-001 | PV-T1-001 | yes / none |
| T2 | Control directory | active | behavior | P1 | None | REQ-002 | PV-T2-001 | yes / none |
| T3 | Master lifecycle primitive | active | behavior | P1 | T2 | REQ-003 | PV-T3-001 | no / `internal/exec` |
| T4 | Multiplexed session routing | active | behavior | P1 | T1, T3 | REQ-004 | PV-T4-001 | no / `internal/remote/ops.go` with T6 |
| T5 | Run and sync lifecycle integration | active | behavior | P2 | T4 | REQ-005 | PV-T5-001 | no / `cmd/rexec/run.go` with T7 |
| T6 | Batched pull resolution | active | behavior | P3 | T4 | REQ-006 | PV-T6-001 | no / `internal/remote/ops.go` with T4 |
| T7 | Batched pull transfer and wiring | active | behavior | P3 | T5, T6 | REQ-007 | PV-T7-001 | no / `cmd/rexec/run.go` with T5 |
| T8 | Real-OpenSSH re-proof matrix | active | verification | P4 | T1, T5, T7 | REQ-008 | PV-T8-001 | no / none |
| T9 | Integration and gate verification | active | verification | P4 | T8 | REQ-009 | PV-T9-001 | no / none |
| T10 | Live acceptance and receipts | active | verification | P5 | T9 | REQ-010 | PV-T10-001 | no / none |
| T11 | Documentation | active | documentation | P5 | T10 | REQ-011 | PV-T11-001 | no / none |
| T12 | Specification records and handoff index | active | documentation | P5 | T11 | REQ-012 | PV-T12-001 | no / none |
| T13 | Real-OpenSSH cancellation parity in the remaining phases | active | verification | P5 | T5, T8, T12 | REQ-008 | PV-T13-001 | yes / none |
| T14 | Remaining-cost documentation | active | documentation | P5 | T11, T12 | REQ-011 | PV-T14-001 | yes / none |
| T15 | Specification records for the corrections | active | documentation | P5 | T12, T13, T14 | REQ-012 | PV-T15-001 | no / none |

## 9. Implementation Tasks

### Phase P1: Transport foundation

#### T1: Loopback OpenSSH harness and A-007 proofs

- **disposition:** active
- **outcome:** A reusable test harness starts an unprivileged loopback `sshd` with private keys, logs each accepted connection, and supplies a `-F` user configuration; with it, the four OpenSSH behaviors the design depends on are proven on the supported client before any dependent code exists.
- **work_type:** behavior
- **checkpoint:** one green commit with task, requirement, proof IDs, and the required `Plan-*` checkpoint trailers
- **boundary:** cross-task
- **depends_on:** []
- **dependency_reason:** none
- **requirements:** [REQ-001]
- **proof:** [PV-T1-001]
- **source_refs:** [spec:docs/specs/rexec-tool.md#33-assumptions, spec:docs/specs/rexec-tool.md#83-design-decisions, repo:internal/remote/remote.go::SSHArgs]
- **consumes:** [system `ssh`, `sshd`, and `ssh-keygen` binaries]
- **produces:** [loopback-harness-v1]
- **preserves:** [`make go-check` stays hermetic: nothing here builds without the `loopback` tag]
- **invariants:** [the harness never reads or writes the developer's `~/.ssh`, binds only to loopback on an ephemeral port, runs as the invoking user, and tears its `sshd` down on test cleanup; a missing server binary yields an explicit skip reason, never a pass; because OpenSSH reads the user configuration from the password-database home directory rather than `$HOME`, tests that drive rexec's own argv reach the harness through a `PATH` `ssh` shim that only prepends the harness `-F` file and then executes the real client, so every OpenSSH behavior under test is the real one]
- **executor_discretion:** [package layout under `internal/sshtest/`, how the connection log is parsed, port selection, key types]
- **files:** [`internal/sshtest/loopback.go` (create; owner T1), `internal/sshtest/assumptions_loopback_test.go` (test; owner T1)]
- **parallel_safe:** yes
- **conflicts_with:** []
- **supersedes:** []
- **superseded_by:** []
- **evidence:** [ephemeral]
- **recovery:** restore the last green checkpoint; the task adds test-only code
- **acceptance:** PV-T1-001 proves that a 90-byte control path binds and a 91-byte one fails at bind; that an unguarded `ControlMaster=no` client with an absent socket opens a new server connection (positive control) while the D-001 guarded one exits `255` and the server logs no new connection; and that command-line `ControlMaster`, `ControlPath`, and `ControlPersist=no` win over a `-F` file declaring `ControlMaster auto`, another `ControlPath`, and `ControlPersist 10m`, leaving no background master after the foreground master exits
- **sub-tasks:**
  - **T1.1 RED** — add `assumptions_loopback_test.go` with the four cases against a harness stub that cannot start a server; expected failure: no harness.
  - **T1.2 Verify RED** — run `rexec -- go test -tags loopback ./internal/sshtest/` and confirm the failures are the missing harness.
  - **T1.3 GREEN** — implement `loopback-harness-v1`.
  - **T1.4 Verify GREEN** — rerun; if any A-007 case fails, stop, record the observed behavior, and raise it against spec A-007 and D-022 rather than adapting the design.
  - **T1.5 REFACTOR** — comment the harness's isolation invariants; assess and record any other refactor as none.
  - **T1.6 Verify Task** — run PV-T1-001 and `rexec -- make go-check`; commit with the required `Plan-*` trailers.

#### T2: Control directory

- **disposition:** active
- **outcome:** `internal/remote` can select a control-directory base, render and budget the socket path, create and verify a private directory, sweep stale residue conservatively, and remove its own directory.
- **work_type:** behavior
- **checkpoint:** one green commit with task, requirement, proof IDs, and the required `Plan-*` checkpoint trailers
- **boundary:** cross-task
- **depends_on:** []
- **dependency_reason:** none
- **requirements:** [REQ-002]
- **proof:** [PV-T2-001]
- **source_refs:** [spec:docs/specs/rexec-tool.md#71-functional-requirements, spec:docs/specs/rexec-tool.md#83-design-decisions, repo:internal/sync/args.go::remoteShellArg]
- **consumes:** [process id, `$XDG_RUNTIME_DIR`, `/tmp`]
- **produces:** [control-dir-v1]
- **preserves:** [no file outside the created directory and the swept residue is touched]
- **invariants:** [candidates are tried in the order `$XDG_RUNTIME_DIR`, `/tmp`, and `$TMPDIR` is never read; the character set is `A-Za-z0-9._/-`; the socket path is at most 90 bytes; creation is exclusive with mode `0700` and verification uses `lstat`; the sweep never follows a symlink, never recurses, removes only sockets named `s` or `s.*` and then the directory, and only when the embedded pid is not alive; every sweep failure is returned as a diagnostic, never as an error]
- **executor_discretion:** [type and function names, how ownership and liveness are injected for tests, whether the sweep runs inside create]
- **files:** [`internal/remote/muxdir.go` (create; owner T2), `internal/remote/muxdir_test.go` (test; owner T2)]
- **parallel_safe:** yes
- **conflicts_with:** []
- **supersedes:** []
- **superseded_by:** []
- **evidence:** [ephemeral]
- **recovery:** restore the last green checkpoint; the code is not yet reachable from any command
- **acceptance:** PV-T2-001 proves FR-039's acceptance at unit level: the 90/91-byte boundary; every `$XDG_RUNTIME_DIR` rejection reason falling through to `/tmp`; no usable candidate as an error; exclusive `0700` creation and verification rejecting a wrong mode or owner; and the sweep removing dead-pid residue while leaving a live-pid directory, a planted symlink, a foreign-owned or `0755` directory, an unexpected child, and a non-matching name untouched
- **sub-tasks:**
  - **T2.1 RED** — add `muxdir_test.go` with the full FR-039 case table using temporary bases and injected ownership and liveness; expected failure: missing package code.
  - **T2.2 Verify RED** — run `rexec -- go test ./internal/remote/ -run ControlDir` and confirm the failures are missing behavior.
  - **T2.3 GREEN** — implement `control-dir-v1`.
  - **T2.4 Verify GREEN** — rerun the targeted tests and `rexec -- go test ./internal/remote/`.
  - **T2.5 REFACTOR** — comment the 90-byte derivation (107 − 17), the rejected bases (D-023), and why liveness uses the embedded pid.
  - **T2.6 Verify Task** — run PV-T2-001 and `rexec -- make go-check`; commit with the required `Plan-*` trailers.

#### T3: Master lifecycle primitive

- **disposition:** active
- **outcome:** `internal/remote` can start a multiplexing master in a verified control directory, wait for readiness, observe its exit, and tear it down; `internal/exec` can start one child in a new session with the Linux parent-death signal from a thread that outlives it.
- **work_type:** behavior
- **checkpoint:** one green commit with task, requirement, proof IDs, and the required `Plan-*` checkpoint trailers
- **boundary:** cross-task
- **depends_on:** [T2]
- **dependency_reason:** the master's `ControlPath` comes from `control-dir-v1`
- **requirements:** [REQ-003]
- **proof:** [PV-T3-001]
- **source_refs:** [spec:docs/specs/rexec-tool.md#71-functional-requirements, repo:internal/exec/exec.go::Start, repo:internal/exec/process_unix.go::setProcessGroup, repo:internal/remote/remote.go::Runner]
- **consumes:** [control-dir-v1, the `Runner` seam, schema-1 SSH options]
- **produces:** [exec-detached-v1, mux-master-v1]
- **preserves:** [every existing child's process-group rule and termination escalation; the `Runner` contract that a start failure is never an exit status]
- **invariants:** [D-002 argv; D-003 readiness; D-004 new session, parent-death signal, locked creating thread, detached context; teardown order `-O exit`, cancellation with `terminateGrace` escalation, reap, unlink, remove; a master that exits before readiness is reported with its bounded stderr and never as ready]
- **executor_discretion:** [type names, poll interval, stderr bound, how exit is published, whether the locked-thread start lives in `internal/exec` or `internal/remote`]
- **files:** [`internal/exec/exec.go` (modify; owner T3), `internal/exec/process_unix.go` (modify; owner T3), `internal/exec/process_other.go` (modify; owner T3), `internal/exec/exec_test.go` (test; owner T3), `internal/remote/mux.go` (create; owner T3), `internal/remote/mux_test.go` (test; owner T3)]
- **parallel_safe:** no
- **conflicts_with:** []
- **supersedes:** []
- **superseded_by:** []
- **evidence:** [ephemeral]
- **recovery:** restore the last green checkpoint; no command uses the master yet
- **acceptance:** PV-T3-001 proves with a fake `ssh` that the master argv is exactly D-002 with the schema options first; readiness waits for a passing `-O check`, fails when the master exits first carrying its stderr, and returns on cancellation; teardown issues `-O exit`, escalates a master that ignores it, reaps it, and removes the socket and directory; and, on Linux, a child started with the detached option is in a new session and receives `SIGTERM` when a helper parent process is `SIGKILL`ed
- **sub-tasks:**
  - **T3.1 RED** — add `mux_test.go` and an `exec_test.go` parent-death case using a helper re-exec of the test binary; expected failure: missing API.
  - **T3.2 Verify RED** — run `rexec -- go test ./internal/remote/ ./internal/exec/ -run 'Mux|Detached'`.
  - **T3.3 GREEN** — implement `exec-detached-v1` and `mux-master-v1`.
  - **T3.4 Verify GREEN** — rerun and run `rexec -- go test ./internal/exec/ ./internal/remote/`.
  - **T3.5 REFACTOR** — comment the locked-thread requirement (Linux delivers the parent-death signal on creating-thread exit) and why the master's context is detached.
  - **T3.6 Verify Task** — run PV-T3-001 and `rexec -- make go-check`; commit with the required `Plan-*` trailers.

#### T4: Multiplexed session routing

- **disposition:** active
- **outcome:** A `remote.Client` bound to a master emits the FR-040 options and the D-001 guard before the alias for every session and for rsync's remote shell, replaces a dead master only while unsealed, and routes group termination to the master or one standalone connection; an unbound client is byte-for-byte unchanged.
- **work_type:** behavior
- **checkpoint:** one green commit with task, requirement, proof IDs, and the required `Plan-*` checkpoint trailers
- **boundary:** cross-task
- **depends_on:** [T1, T3]
- **dependency_reason:** T1 proves the guard mechanism D-001 relies on; T3 produces `mux-master-v1`
- **requirements:** [REQ-004]
- **proof:** [PV-T4-001]
- **source_refs:** [spec:docs/specs/rexec-tool.md#73-interface-requirements, repo:internal/remote/remote.go::SSHArgs, repo:internal/remote/ops.go::TerminateGroup, repo:internal/remote/session.go::StartSession, repo:cmd/rexec/app.go::remoteShell]
- **consumes:** [mux-master-v1, loopback-harness-v1]
- **produces:** [mux-session-argv-v1]
- **preserves:** [nil-binding argv identical to `rev-110` for every operation; the `--` terminator before the alias; `remoteShellArg`'s whitespace guard]
- **invariants:** [the sharing options and the guard precede `--` and the alias; the master never carries the guard; the standalone termination argv carries `ControlMaster=no` and `ControlPath=none` and no guard; replacement runs in one pre-session choke point used by `Run`, `Output`, `RunControl`, `RunProtocol`, and `StartSession`, only while unsealed; the package comment no longer claims `~/.ssh/config` owns multiplexing for run and `sync`]
- **executor_discretion:** [binding type and method names, seal API, whether replacement is attempted once per session start]
- **files:** [`internal/remote/remote.go` (modify; owner T4), `internal/remote/remote_test.go` (test; owner T4), `internal/remote/ops.go` (modify; owner T4), `internal/remote/ops_test.go` (test; owner T4), `internal/remote/session.go` (modify; owner T4), `internal/remote/mux_routing_loopback_test.go` (test; owner T4)]
- **parallel_safe:** no
- **conflicts_with:** [T6]
- **supersedes:** []
- **superseded_by:** []
- **evidence:** [ephemeral]
- **recovery:** restore the last green checkpoint; the binding is unset by every command until T5
- **acceptance:** PV-T4-001 proves the bound argv for each session kind and for the derived `--rsh`; the unbound argv equals the released golden argv; replacement occurs for an exited master while unsealed and never after sealing; group termination uses the master when live and the standalone argv otherwise; and, over the loopback server, two sessions of one bound client produce one server connection
- **sub-tasks:**
  - **T4.1 RED** — add golden-argv tests for bound and unbound clients, replacement and seal tests with a fake master, and a loopback one-connection case; expected failure: no binding.
  - **T4.2 Verify RED** — run `rexec -- go test ./internal/remote/ -run 'Mux|SSHArgs|Terminate'`.
  - **T4.3 GREEN** — implement `mux-session-argv-v1`.
  - **T4.4 Verify GREEN** — rerun, plus `rexec -- go test -tags loopback ./internal/remote/ -run Loopback`.
  - **T4.5 REFACTOR** — rewrite the `internal/remote` package comment's multiplexing sentence to state the FR-040 contract.
  - **T4.6 Verify Task** — run PV-T4-001 and `rexec -- make go-check`; commit with the required `Plan-*` trailers.

### Phase P2: Lifecycle integration

#### T5: Run and sync lifecycle integration

- **disposition:** active
- **outcome:** Run and `sync` create the control directory and master at first worker contact, seal at span acquisition, tear down on every controlled exit path before the history record is finished, and classify every master failure and loss per ERR-014 and FR-040; the hermetic harness understands master and `-O` invocations.
- **work_type:** behavior
- **checkpoint:** one green commit with task, requirement, proof IDs, and the required `Plan-*` checkpoint trailers
- **boundary:** cross-task
- **depends_on:** [T4]
- **dependency_reason:** consumes `mux-session-argv-v1`
- **requirements:** [REQ-005]
- **proof:** [PV-T5-001, PV-T5-002]
- **source_refs:** [spec:docs/specs/rexec-tool.md#121-expected-failures, spec:docs/specs/rexec-tool.md#103-edge-cases, repo:cmd/rexec/run.go::lifecycle, repo:cmd/rexec/run.go::execute, repo:cmd/rexec/manage.go::cmdSyncTarget, repo:cmd/rexec/harness_test.go::fakeSSH, repo:cmd/rexec/main.go::run]
- **consumes:** [mux-session-argv-v1, control-dir-v1, mux-master-v1]
- **produces:** [mux-lifecycle-v1]
- **preserves:** [every IR-005 status and reason; the go-ahead `20`/`23` split; ERR-012/ERR-013 observation order; history fields; management operations' argv; local workspace lock release]
- **invariants:** [the master starts before `worker.Probe` in run and before `openWorker` in `sync`; sealing happens immediately after `acquireSpan` returns success; teardown follows span release and group termination and precedes `rec.finish`; ERR-014's `21`/`client_config`, `20`/`worker_unavailable`, and `21`/`pre_command_cancelled` mapping; master-exit clause on every diagnostic of a session lost with the master; no new reason token]
- **executor_discretion:** [where the binding is stored on `runContext`, helper names, how the fake harness simulates master death]
- **files:** [`cmd/rexec/run.go` (modify; owner T5), `cmd/rexec/manage.go` (modify; owner T5), `cmd/rexec/app.go` (modify; owner T5), `cmd/rexec/harness_test.go` (test; owner T5), `cmd/rexec/mux_lifecycle_test.go` (test; owner T5)]
- **parallel_safe:** no
- **conflicts_with:** [T7]
- **supersedes:** []
- **superseded_by:** []
- **evidence:** [ephemeral]
- **recovery:** restore the last green checkpoint; a partial integration never reaches a commit
- **acceptance:** PV-T5-001 proves, with the fake harness, the ERR-014 mapping for each first-contact failure, replacement before the span and none after it, the per-phase classification of a master death (sync `22`, Git context `22`, before go-ahead `20`, after go-ahead `23`, retrieval ERR-007 or ERR-013 precedence) each with the master-exit clause, and teardown on success, failure, and cancellation; PV-T5-002 proves exactly one master invocation per run and `sync`, no master for any other operation, and byte-identical `history.jsonl` field sets before and after
- **sub-tasks:**
  - **T5.1 RED** — extend `fakeSSH` with master, `-O check`, and `-O exit` handling and a switch that kills the fake master at a named phase; add `mux_lifecycle_test.go`; expected failure: no lifecycle wiring.
  - **T5.2 Verify RED** — run `rexec -- go test ./cmd/rexec/ -run Mux`.
  - **T5.3 GREEN** — wire the lifecycle per D-005, D-006, and D-008.
  - **T5.4 Verify GREEN** — rerun and run `rexec -- go test ./cmd/rexec/` to catch any released test whose argv expectation changed; update only argv-shape expectations and record each in the commit body.
  - **T5.5 REFACTOR** — comment the seal point and the teardown order with their spec references.
  - **T5.6 Verify Task** — run PV-T5-001, PV-T5-002, and `rexec -- make go-check`; commit with the required `Plan-*` trailers.

### Phase P3: Batched retrieval

#### T6: Batched pull resolution

- **disposition:** active
- **outcome:** `internal/remote` resolves and classifies every requested path in one round trip with the existing containment rule and returns per-path records or one fail-closed error.
- **work_type:** behavior
- **checkpoint:** one green commit with task, requirement, proof IDs, and the required `Plan-*` checkpoint trailers
- **boundary:** cross-task
- **depends_on:** [T4]
- **dependency_reason:** ordering-only: shares `internal/remote/ops.go` with T4, which owns that file, and must start from T4's checkpoint
- **requirements:** [REQ-006]
- **proof:** [PV-T6-001]
- **source_refs:** [spec:docs/specs/rexec-tool.md#71-functional-requirements, repo:internal/remote/ops.go::ResolveUnderRoot, repo:internal/remote/ops.go::ArtifactIsDirUnderRoot]
- **consumes:** [validated relative artifact paths]
- **produces:** [pull-resolution-v1]
- **preserves:** [the `realpath -e` root-and-target existence rule and the strictly-below check; newline rejection before any remote call]
- **invariants:** [D-009 framing; one session regardless of path count; per-path failures never fail siblings; any framing mismatch fails all paths]
- **executor_discretion:** [function and record type names, reason tokens, whether the single-path functions are removed once T7 no longer calls them]
- **files:** [`internal/remote/ops.go` (modify; owner T4), `internal/remote/resolve_many_test.go` (test; owner T6)]
- **parallel_safe:** no
- **conflicts_with:** [T4]
- **supersedes:** []
- **superseded_by:** []
- **evidence:** [ephemeral]
- **recovery:** restore the last green checkpoint; nothing calls the new function until T7
- **acceptance:** PV-T6-001 proves, executing the real script against a local tree through the fake `ssh`, one session for 1, 5, and 25 paths; correct canonical path and type for files, directories, a renamed final-component symlink, and an ancestor symlink inside the root; per-path failures for a missing path and an escaping symlink with siblings resolved; and fail-closed handling of a short, reordered, or malformed response
- **sub-tasks:**
  - **T6.1 RED** — add `resolve_many_test.go`; expected failure: missing function.
  - **T6.2 Verify RED** — run `rexec -- go test ./internal/remote/ -run ResolveMany`.
  - **T6.3 GREEN** — implement `pull-resolution-v1`.
  - **T6.4 Verify GREEN** — rerun and `rexec -- go test ./internal/remote/`.
  - **T6.5 REFACTOR** — comment why worker output is parsed fail-closed.
  - **T6.6 Verify Task** — run PV-T6-001 and `rexec -- make go-check`; commit with the required `Plan-*` trailers.

#### T7: Batched pull transfer and wiring

- **disposition:** active
- **outcome:** `Syncer.Pull` resolves through one hook call, transfers direct paths in one shared rsync and aliased paths individually, runs the attribution pass after a failed shared transfer, and run wires the new hook in place of the two single-path hooks.
- **work_type:** behavior
- **checkpoint:** one green commit with task, requirement, proof IDs, and the required `Plan-*` checkpoint trailers
- **boundary:** cross-task
- **depends_on:** [T5, T6]
- **dependency_reason:** consumes `pull-resolution-v1` from T6 and `mux-lifecycle-v1` from T5, whose `cmd/rexec/run.go` it modifies after T5's checkpoint
- **requirements:** [REQ-007]
- **proof:** [PV-T7-001]
- **source_refs:** [spec:docs/specs/rexec-tool.md#71-functional-requirements, repo:internal/sync/pull.go::Pull, repo:internal/sync/args.go::BuildPullArgs, repo:cmd/rexec/run.go::execute]
- **consumes:** [pull-resolution-v1, mux-lifecycle-v1]
- **produces:** [pull-batch-argv-v1]
- **preserves:** [`PullError` type and one-per-failed-path joining; `preparePullDestination` per path before any transfer; no `--delete`; partial transfer is failure; local-mode parity; FR-037 progress scope labelling and privacy; ERR-013 abort through the span watcher]
- **invariants:** [D-010 argv; D-011 classification; transfers ordered shared-then-aliased with aliased in request order; the attribution pass runs only after a non-zero shared transfer not caused by cancellation or span loss, and at most once per path]
- **executor_discretion:** [hook name and signature, list delivery by stdin or private temporary file, internal decomposition]
- **files:** [`internal/sync/pull.go` (modify; owner T7), `internal/sync/args.go` (modify; owner T7), `internal/sync/sync.go` (modify; owner T7), `internal/sync/pull_test.go` (test; owner T7), `internal/sync/pull_batch_test.go` (test; owner T7), `cmd/rexec/run.go` (modify; owner T5), `cmd/rexec/run_test.go` (test; owner T7)]
- **parallel_safe:** no
- **conflicts_with:** [T5]
- **supersedes:** []
- **superseded_by:** []
- **evidence:** [ephemeral]
- **recovery:** restore the last green checkpoint
- **acceptance:** PV-T7-001 proves, with real local rsync and a reference tree pulled side by side through the released per-path code and the batched code, byte-, type-, and placement-identical results for every FR-041 acceptance shape; exactly two sessions for 1, 5, and 25 direct paths and one more per aliased path; one `PullError` only for a vanished file inside a shared batch after the attribution pass; every path failed on a malformed resolution; no attribution pass on cancellation; and unchanged mode and modification time on a pre-existing local ancestor
- **sub-tasks:**
  - **T7.1 RED** — add `pull_batch_test.go` with the parity matrix, session counts, and failure cases; update `pull_test.go` expectations that pinned the per-path argv to the new shape while keeping their semantic assertions; expected failure: per-path behavior.
  - **T7.2 Verify RED** — run `rexec -- go test ./internal/sync/ -run Pull`.
  - **T7.3 GREEN** — implement `pull-batch-argv-v1` and the hook wiring in `run.go`.
  - **T7.4 Verify GREEN** — rerun and `rexec -- go test ./internal/sync/ ./cmd/rexec/`.
  - **T7.5 REFACTOR** — comment why aliased and overlapping paths bypass the shared transfer (D-024) and why the attribution pass exists.
  - **T7.6 Verify Task** — run PV-T7-001 and `rexec -- make go-check`; commit with the required `Plan-*` trailers.

### Phase P4: Proof and integration

#### T8: Real-OpenSSH re-proof matrix

- **disposition:** active
- **outcome:** The multiplexing semantics the spec says must be re-proven are proven end to end against the loopback server with the real worker-side scripts, and a sanitized proof summary is committed.
- **work_type:** verification
- **checkpoint:** one green commit with task, requirement, proof IDs, and the required `Plan-*` checkpoint trailers
- **boundary:** cross-task
- **depends_on:** [T1, T5, T7]
- **dependency_reason:** needs the harness, the integrated lifecycle, and batched retrieval
- **requirements:** [REQ-008]
- **proof:** [PV-T8-001]
- **source_refs:** [spec:docs/specs/rexec-tool.md#171-definition-of-done, repo:internal/remote/exclusion.go::StartExclusionHolder, repo:internal/worker/converge.go::cold, repo:cmd/rexec/run.go::execute]
- **consumes:** [loopback-harness-v1, mux-lifecycle-v1, pull-batch-argv-v1]
- **produces:** [EV-003]
- **preserves:** [no production code change; a failing case becomes a correction task against its owning task]
- **invariants:** [each parity case runs the same scenario with an unbound (direct) client as its oracle; process and socket absence is inspected from outside the client; span release is observed by an independent `flock -n` probe]
- **executor_discretion:** [test file layout, helper processes, timing barriers]
- **files:** [`cmd/rexec/mux_loopback_test.go` (test; owner T8), `docs/evidence/issue-25-transport/loopback-proof-summary.md` (create; owner T8)]
- **parallel_safe:** no
- **conflicts_with:** []
- **supersedes:** []
- **superseded_by:** []
- **evidence:** [EV-003]
- **recovery:** a failing case blocks T8 and appends a correction task against the owning task; the summary is written only from a passing run
- **acceptance:** PV-T8-001 proves every REQ-008 case, each against its direct-transport oracle where one exists, and asserts the expected case count so a skip cannot pass; EV-003 records the OpenSSH client and server versions, each case, its oracle, and its negative control
- **sub-tasks:**
  - **T8.1 CASES** — implement the matrix: teardown after success, failure, `SIGINT`, `SIGTERM`, and client `SIGKILL` under a user configuration with its own `ControlPersist` master; concurrent isolation; killed-session channel close with holder release; master kill per phase against the direct-kill oracle; cold-lock-wait replacement; convergence backstop lock-release timing against direct; workspace lock release; exit-status parity for `0`, `1`, `255`, and a signal death.
  - **T8.2 RUN** — run `rexec -- go test -tags loopback ./cmd/rexec/ -run Loopback -count=1` and confirm the case count.
  - **T8.3 TRIAGE** — for any divergence from the direct oracle, stop and append a correction task with `corrects:` naming the owning task; never relax the assertion.
  - **T8.4 RECORD** — write EV-003 from the passing run.
  - **T8.5 Verify Task** — rerun PV-T8-001; commit with the required `Plan-*` trailers.

#### T9: Integration and gate verification

- **disposition:** active
- **outcome:** The integrated tree passes every repository gate, the loopback suite, the specification checks, and the Markdown checks.
- **work_type:** verification
- **checkpoint:** one green commit with task, requirement, proof IDs, and the required `Plan-*` checkpoint trailers, or an evidence-only checkpoint when no file changes
- **boundary:** cross-task
- **depends_on:** [T8]
- **dependency_reason:** ordering-only: verifies the integrated tree only after T8's real-OpenSSH matrix has passed
- **requirements:** [REQ-009]
- **proof:** [PV-T9-001]
- **source_refs:** [spec:docs/specs/rexec-tool.md#171-definition-of-done]
- **consumes:** [the integrated tree]
- **produces:** [green gate record]
- **preserves:** [no behavior change]
- **invariants:** [the release build still produces the build-only Darwin/arm64 artifact (NFR-005)]
- **executor_discretion:** [order of gate commands]
- **files:** [`docs/evidence/issue-25-transport/gate-results.md` (create; owner T9)]
- **parallel_safe:** no
- **conflicts_with:** []
- **supersedes:** []
- **superseded_by:** []
- **evidence:** [EV-004]
- **recovery:** a red gate appends a correction task against the owning task and reruns this task
- **acceptance:** PV-T9-001 proves that `make go-check`, `go test -race` over the changed packages, the loopback suite with its full case count, `make go-release-build` with both release-platform artifacts and their checksums, `legacy spec checker validate --strict docs/specs/rexec-tool.md`, and the repository's Prettier and markdownlint commands each exit `0` on the integrated tree, recorded in EV-004
- **sub-tasks:**
  - **T9.1 ANCHOR** — record the integrated tree's commit and confirm it contains every checkpoint T1 through T8 produced.
  - **T9.2 VERIFY PREREQUISITES** — confirm the OpenSSH server binary is present where the loopback suite will run.
  - **T9.3 RUN** — run `rexec -- make go-check`, `rexec -- go test -race ./internal/remote/ ./internal/sync/ ./internal/exec/ ./cmd/rexec/`, `rexec -- go test -tags loopback ./internal/sshtest/ ./internal/remote/ ./cmd/rexec/ -run Loopback -count=1`, `rexec --pull dist -- make go-release-build`, the spec validation, and the repository's Markdown checks.
  - **T9.4 TRIAGE** — a red result appends a correction task against the owning task; never edit an assertion here.
  - **T9.5 RERUN** — rerun every command after any correction lands.
  - **T9.6 CAPTURE EVIDENCE** — write EV-004 and checkpoint with the required `Plan-*` trailers.

### Phase P5: Live acceptance, documentation, and records

#### T10: Live acceptance and receipts

- **disposition:** active
- **outcome:** The reference worker shows one connection per invocation, before/after improvement with byte-identical outputs under the §18.5 method, and live repetition of cancellation, master loss, and client `SIGKILL`.
- **work_type:** verification
- **checkpoint:** one green evidence commit with task, requirement, proof IDs, and the required `Plan-*` checkpoint trailers
- **boundary:** deployment
- **depends_on:** [T9]
- **dependency_reason:** ordering-only: live acceptance runs only on a gate-green candidate
- **requirements:** [REQ-010]
- **proof:** [PV-T10-001]
- **source_refs:** [spec:docs/specs/rexec-tool.md#185-observability, spec:docs/specs/rexec-tool.md#72-non-functional-requirements]
- **consumes:** [the candidate build, the installed released client as baseline, worker through the `rexec` alias]
- **produces:** [EV-001, EV-002, `docs/evidence/issue-25-transport/receipts.md`, `docs/evidence/issue-25-transport/live-acceptance.md`]
- **preserves:** [worker configuration and every other workspace; the installed client is not replaced]
- **invariants:** [the candidate runs from its build path, never installed over the released client; the disposable clone's workspace is cleaned with `rexec clean --all` at the end; no host address or credential enters evidence]
- **executor_discretion:** [shim implementation, run scheduling within the §18.5 rules]
- **files:** [`docs/evidence/issue-25-transport/receipts.md` (create; owner T10), `docs/evidence/issue-25-transport/live-acceptance.md` (create; owner T10)]
- **parallel_safe:** no
- **conflicts_with:** []
- **supersedes:** []
- **superseded_by:** []
- **evidence:** [EV-001, EV-002]
- **recovery:** a failed live case is recorded as failed, blocks the task, and appends a correction task; `rexec clean --all` in the disposable clone restores the worker side
- **acceptance:** PV-T10-001 proves NFR-007: candidate median total below baseline for 0, 5, and 25 paths and median retrieval below baseline for 5 and 25; every pulled file's SHA-256 equal across builds and to the worker-side hash; one network connection per candidate invocation and two retrieval sessions for direct paths in the shim log; and, live, Ctrl-C and `SIGTERM` in synchronization and execution classify as without multiplexing, a killed master yields the FR-040 outcome with the master-exit clause, and after client `SIGKILL` no local ssh process remains and an independent `reclaim --dry-run` no longer reports the workspace in use once the span holder has exited
- **sub-tasks:**
  - **T10.1 ANCHOR** — record the candidate commit and the installed baseline's `rexec --version`.
  - **T10.2 VERIFY PREREQUISITES** — confirm the alias reaches worker, record client and worker identities, create the disposable clone with `[sync].git_context = true`, and build the candidate.
  - **T10.3 RUN** — run the §18.5 method with both builds interleaved, recording RTT samples, initial-setup runs separately, and medians; then run the live cancellation, master-kill, and client-`SIGKILL` cases.
  - **T10.4 TRIAGE** — a failed live case is recorded as failed and appends a correction task; then `rexec clean --all` in the clone and confirm no local ssh process or control directory remains.
  - **T10.5 RERUN** — after any correction, rerun the affected cases and the receipts for both builds.
  - **T10.6 CAPTURE EVIDENCE** — write EV-001 and EV-002, sanitized, check them against PV-T10-001, and commit with the required `Plan-*` trailers.

#### T11: Documentation

- **disposition:** active
- **outcome:** Users and operators can read how run and `sync` reach the worker, what the control directory is, why rexec overrides their own multiplexing for those operations, how batched retrieval treats aliased paths, and which costs remain and why.
- **work_type:** documentation
- **checkpoint:** one green commit with task, requirement, proof IDs, and the required `Plan-*` checkpoint trailers
- **boundary:** cross-task
- **depends_on:** [T10]
- **dependency_reason:** the irreducible-cost documentation cites EV-001 (`docs/evidence/issue-25-transport/receipts.md`) and EV-002 (`docs/evidence/issue-25-transport/live-acceptance.md`), which T10 produces
- **requirements:** [REQ-011]
- **proof:** [PV-T11-001]
- **source_refs:** [spec:docs/specs/rexec-tool.md#187-documentation-deliverables, repo:docs/usage.md, repo:docs/handoff/architecture.md]
- **consumes:** [`docs/evidence/issue-25-transport/receipts.md`, `docs/evidence/issue-25-transport/live-acceptance.md`]
- **produces:** [updated user and operator documentation]
- **preserves:** [every unrelated section; the help output's existing topic inventory]
- **invariants:** [no document claims a duration as a guarantee; every cost statement cites EV-001]
- **executor_discretion:** [wording, section placement, which help topics change after inspecting them]
- **files:** [`docs/usage.md` (modify; owner T11), `cmd/rexec/help.go` (modify; owner T11), `cmd/rexec/help_test.go` (test; owner T11), `README.md` (modify; owner T11), `docs/handoff/architecture.md` (modify; owner T11)]
- **parallel_safe:** no
- **conflicts_with:** []
- **supersedes:** []
- **superseded_by:** []
- **evidence:** [ephemeral]
- **recovery:** restore the last green checkpoint
- **acceptance:** PV-T11-001 proves that each §18.7 GitHub #25 deliverable appears in `docs/usage.md` and in every help topic the T11.1 inventory lists, that the handoff architecture names the per-invocation master and batched retrieval, that every cost statement cites EV-001, that the help tests assert the new transport text, and that the Markdown checks exit `0`
- **sub-tasks:**
  - **T11.1 INVENTORY** — list every help topic and document section that describes the transport or `--pull`.
  - **T11.2 UPDATE** — update each, citing EV-001 for costs, and extend the help tests to assert the new text.
  - **T11.3 VERIFY REFERENCES** — run `rexec -- go test ./cmd/rexec/ -run Help` and the Markdown checks, and confirm every cited evidence path exists.
  - **T11.4 Verify Task** — run PV-T11-001; commit with the required `Plan-*` trailers.

#### T12: Specification records and handoff index

- **disposition:** active
- **outcome:** SPEC-IUFN §17.3 rows for FR-038 through FR-041, NFR-007, ERR-014, and IR-004's multiplexing clause name their proofs and are marked `Recorded`, the §17.1 GitHub #25 items that the evidence satisfies are ticked, and the handoff index records this plan as executed.
- **work_type:** documentation
- **checkpoint:** one green commit with task, requirement, proof IDs, and the required `Plan-*` checkpoint trailers
- **boundary:** cross-task
- **depends_on:** [T11]
- **dependency_reason:** ordering-only: the records cite tests and evidence that exist only after T11
- **requirements:** [REQ-012]
- **proof:** [PV-T12-001]
- **source_refs:** [spec:docs/specs/rexec-tool.md#173-requirement-to-test-traceability, repo:docs/handoff/specs-plans.md]
- **consumes:** [test names from T1 through T8, EV-001 through EV-003]
- **produces:** [SPEC-IUFN revision 0.16 records]
- **preserves:** [every requirement, decision, and edge case text; no scope change]
- **invariants:** [a row is marked `Recorded` only when its named tests and evidence exist; an unmet item stays unticked with its owner named]
- **executor_discretion:** [wording of the revision row]
- **files:** [`docs/specs/rexec-tool.md` (modify; owner T12), `docs/handoff/specs-plans.md` (modify; owner T12)]
- **parallel_safe:** no
- **conflicts_with:** []
- **supersedes:** []
- **superseded_by:** []
- **evidence:** [ephemeral]
- **recovery:** restore the last green checkpoint
- **acceptance:** PV-T12-001 proves every named test exists by `go test -list` and every evidence path exists, that `legacy spec checker validate --strict` and `spec lint --strict` pass, and that the Markdown checks pass
- **sub-tasks:**
  - **T12.1 INVENTORY** — list every §17.3 row and §17.1 item this plan's proofs and evidence now satisfy, and those still open.
  - **T12.2 UPDATE** — update §17.3 and §17.1, add a revision 0.16 row recording traceability only, and update the handoff index entry for this plan and the spec revision.
  - **T12.3 VERIFY REFERENCES** — run the `go test -list` existence check, the spec checks, and the Markdown checks.
  - **T12.4 Verify Task** — run PV-T12-001; commit with the required `Plan-*` trailers.

#### T13: Real-OpenSSH cancellation parity in the remaining phases

- **disposition:** active
- **outcome:** Cancellation by Ctrl-C and `SIGTERM` classifies the same under the multiplexed transport as under the released direct transport, against a real OpenSSH client and server, during Git-context materialization, at the pre-command go-ahead boundary, and during retrieval; a master that never becomes ready and a failed teardown are proven end to end.
- **work_type:** verification
- **checkpoint:** one green commit with task, requirement, proof IDs, and the required `Plan-*` checkpoint trailers
- **boundary:** cross-task
- **depends_on:** [T5, T8, T12]
- **dependency_reason:** ordering-only: extends the T5 and T8 test files and EV-003 after T12's inventory discovered that T8 proved cancellation parity only in synchronization and execution
- **discovered_from:** [T12]
- **corrects:** [T8]
- **requirements:** [REQ-008]
- **proof:** [PV-T13-001]
- **source_refs:** [spec:docs/specs/rexec-tool.md#171-definition-of-done, spec:docs/specs/rexec-tool.md#71-functional-requirements]
- **consumes:** [the T1 loopback harness, the T8 matrix and its staging helpers]
- **produces:** [additional loopback matrix cases, an end-to-end teardown-failure case, an updated EV-003]
- **preserves:** [the existing 21 cases and their assertions; no production code change]
- **invariants:** [each new case runs the real client in a child process with the released direct transport as its oracle; the matrix still fails unless every case completes]
- **executor_discretion:** [how each phase is held open for the signal; whether the teardown-failure case uses the loopback server or the in-process fake ssh]
- **files:** [`cmd/rexec/mux_loopback_test.go` (test; owner T8), `cmd/rexec/mux_lifecycle_test.go` (test; owner T5), `docs/evidence/issue-25-transport/loopback-proof-summary.md` (modify; owner T8)]
- **parallel_safe:** yes
- **conflicts_with:** []
- **supersedes:** []
- **superseded_by:** []
- **evidence:** [EV-003]
- **recovery:** a divergence from the direct oracle blocks this task and appends a correction task against the owning implementation task (T4, T5, or T7)
- **acceptance:** PV-T13-001 proves that SIGINT to the process group and `SIGTERM` during Git-context materialization, at the go-ahead boundary, and during retrieval each produce the direct oracle's exit status and reason; that a master which never becomes ready against the loopback server maps per ERR-014; that a teardown failure leaves the invocation's exit status unchanged and surfaces only as a diagnostic; and that the matrix's case-count assertion covers the new cases
- **sub-tasks:**
  - **T13.1 STAGE** — add the cancellation cases for the three phases, the never-ready master case, and the teardown-failure case.
  - **T13.2 RUN** — run `rexec -- go test -tags loopback ./cmd/rexec/ -run Loopback -count=1 -v` and `rexec -- go test ./cmd/rexec/ -count=1`.
  - **T13.3 CAPTURE EVIDENCE** — update EV-003 with the new cases; the orchestrator checkpoints with the required `Plan-*` trailers.

#### T14: Remaining-cost documentation

- **disposition:** active
- **outcome:** `docs/usage.md` and `rexec help` name every irreducible cost §18.7 lists, including the Git-context phase's sequential sessions (WH-005) and the worker-side work itself, with EV-001 as their evidence.
- **work_type:** documentation
- **checkpoint:** one green commit with task, requirement, proof IDs, and the required `Plan-*` checkpoint trailers
- **boundary:** cross-task
- **depends_on:** [T11, T12]
- **dependency_reason:** ordering-only: extends T11's documentation after T12's inventory discovered the two omitted costs
- **discovered_from:** [T12]
- **corrects:** [T11]
- **requirements:** [REQ-011]
- **proof:** [PV-T14-001]
- **source_refs:** [spec:docs/specs/rexec-tool.md#187-documentation-deliverables]
- **consumes:** [`docs/evidence/issue-25-transport/receipts.md`]
- **produces:** [updated remaining-cost text and help assertions]
- **preserves:** [every other T11 section; the help topic inventory]
- **invariants:** [no document claims a duration as a guarantee; every cost statement cites EV-001]
- **executor_discretion:** [wording]
- **files:** [`docs/usage.md` (modify; owner T11), `cmd/rexec/help.go` (modify; owner T11), `cmd/rexec/help_test.go` (test; owner T11)]
- **parallel_safe:** yes
- **conflicts_with:** []
- **supersedes:** []
- **superseded_by:** []
- **evidence:** [ephemeral]
- **recovery:** restore the last green checkpoint
- **acceptance:** PV-T14-001 proves that `docs/usage.md` and the help `TRANSPORT` section name all five §18.7 irreducible costs, that the help tests assert the two added costs, and that the Markdown checks exit `0`
- **sub-tasks:**
  - **T14.1 UPDATE** — add the two costs to `docs/usage.md` and the help `TRANSPORT` section and extend the help test.
  - **T14.2 VERIFY** — run `rexec -- go test ./cmd/rexec/ -run Help -count=1` and the Markdown checks; checkpoint with the required `Plan-*` trailers.

#### T15: Specification records for the corrections

- **disposition:** active
- **outcome:** SPEC-IUFN §17.1's second and fourth GitHub #25 items and the FR-038 and ERR-014 §17.3 clauses reflect T13 and T14, and the handoff index records the final spec revision.
- **work_type:** documentation
- **checkpoint:** one green commit with task, requirement, proof IDs, and the required `Plan-*` checkpoint trailers
- **boundary:** cross-task
- **depends_on:** [T12, T13, T14]
- **dependency_reason:** ordering-only: extends T12's records; the records cite the tests and text T13 and T14 produce
- **discovered_from:** [T12]
- **corrects:** []
- **requirements:** [REQ-012]
- **proof:** [PV-T15-001]
- **source_refs:** [spec:docs/specs/rexec-tool.md#171-definition-of-done, spec:docs/specs/rexec-tool.md#173-requirement-to-test-traceability, repo:docs/handoff/specs-plans.md]
- **consumes:** [T13 test names, the updated EV-003, T14 documentation]
- **produces:** [SPEC-IUFN revision 0.18 records]
- **preserves:** [every requirement, decision, and edge-case text; no scope change]
- **invariants:** [an item is ticked only when its named tests and evidence exist]
- **executor_discretion:** [wording of the revision row]
- **files:** [`docs/specs/rexec-tool.md` (modify; owner T12), `docs/handoff/specs-plans.md` (modify; owner T12)]
- **parallel_safe:** no
- **conflicts_with:** []
- **supersedes:** []
- **superseded_by:** []
- **evidence:** [ephemeral]
- **recovery:** restore the last green checkpoint
- **acceptance:** PV-T15-001 proves every newly named test exists by `go test -list` with and without the `loopback` tag, and that the spec, handoff, and Markdown checks pass
- **sub-tasks:**
  - **T15.1 UPDATE** — tick the met items, update the status notes and §17.3 clauses, add revision 0.18, and update the handoff index.
  - **T15.2 VERIFY** — run the existence check and the spec, handoff, and Markdown checks; checkpoint with the required `Plan-*` trailers.

## 10. Integration, Migration, and Recovery

### 10.1 Integration Sequence

1. T1 and T2 land independently; T1 is the go/no-go for D-001 and the 90-byte budget.
2. T3 then T4 build the master and routing with every command still unbound; the released behavior is unchanged at each checkpoint.
3. T5 binds run and `sync`; from this checkpoint the candidate multiplexes.
4. T6 then T7 batch retrieval on top of the multiplexed lifecycle.
5. T8 and T9 prove the integrated tree; T10 proves it live; T11 and T12 document and record it.
6. T13 and T14 correct the gaps T12's inventory discovered in T8's cancellation coverage and T11's cost list; T15 records them.

### 10.2 Migration / State / Configuration Transition

- Required: no. The change is client-only with no configuration, schema, record, or worker change.
- Compatibility period: none needed; released and candidate clients may operate on one workspace, because the workspace lock and the FR-031 protocol are unchanged.
- Idempotency: each invocation creates and removes its own control directory; a repeated invocation is independent.
- Point of no return: none.
- Rollback / forward repair: restore the previously released binary (§12.3); leftover control directories are inert and swept by a later candidate run or the host's runtime-directory cleanup.
- Recovery proof: PV-T9-001's release build plus PV-T5-002's unchanged history fields and management argv.

### 10.3 Late Failure and Correction

A failure in T8, T9, or T10 blocks that task. The executor appends a correction task with a new permanent ID, `corrects:` naming the task whose output is wrong, and `discovered_from:` naming the failing proof, completes it from a green checkpoint, runs `sync`, and reruns the blocked task. Completed tasks are never reopened. A failure that contradicts the specification — for example an A-007 behavior that does not hold — stops execution and is raised against the specification through the pause, revise, and replace transaction.

## 11. Risks, Assumptions, and Open Questions

### 11.1 Risks

| ID | Risk | Likelihood | Impact | Treatment | Owner / Task |
| --- | --- | --- | --- | --- | --- |
| R-001 | An unprivileged loopback `sshd` cannot run in the gate environment, for example because an OpenSSH 10 split binary refuses a non-root start | medium | high | T1 establishes it first; if it cannot run anywhere available, stop and ask the owner whether the real-OpenSSH proofs may move entirely to the reference worker | Chris Purcell / T1 |
| R-002 | The parent-death signal is delivered early because the creating thread exits | medium | high | D-004 locks the thread for the master's life; PV-T3-001 and PV-T8-001 kill the parent and also exercise a long-lived invocation | executor / T3 |
| R-003 | A multiplexed session whose client is killed does not deliver end-of-file to the worker process promptly, so the span holder outlives its client | low | high | PV-T8-001 asserts release against the direct oracle; a divergence becomes a correction task and may require the holder to watch its channel differently | executor / T8 |
| R-004 | Mux clients add output on stderr (for example a shared-connection notice) that changes what callers see | low | medium | PV-T8-001 exit-status parity cases also compare stdout bytes exactly and record stderr differences | executor / T8 |
| R-005 | The `--files-from` shared transfer behaves differently on the worker's rsync version | low | medium | PV-T10-001 byte-identity on the real worker; A-008 makes the per-path form the fallback design | executor / T10 |
| R-006 | Concurrent edits in this checkout touch the same documentation files | medium | low | Tasks stage only their own files and rebase their edits onto the current file content | executor / T11, T12 |

### 11.2 Assumptions

| ID | Assumption | Impact if False |
| --- | --- | --- |
| A-001 | The worker's `sshd` keeps OpenSSH's default `MaxSessions` (spec A-005). | T10 fails with refused sessions; the owner decides whether SPEC-8T82 gains a floor. |
| A-002 | Adopting repositories authenticate non-interactively (spec A-006); the schema-1 loader enforces this by rejecting `batch_mode = false`. | Only a later schema admitting `batch_mode = false` could reach a terminal prompt, which would fail ERR-014 at `20` and require revising FR-038. |
| A-003 | The installed released client at execution time is a suitable baseline for the receipts. | T10 records the baseline version actually used; if it differs from `v0.9.0`, the comparison remains valid because both builds run in one session. |

### 11.3 Open Questions

- OQ-006 (answered 2026-12-04): management operations other than `sync` stay on direct connections; revisit under WH-006 with measured latency.
- OQ-007 (answered 2026-12-04): no opt-out configuration key is added; an opt-out would be a configured direct fallback.

## 12. Final Verification

- Every Must requirement maps to a completed task and a passing Appendix B proof.
- `rexec -- make go-check`, the race run, the loopback suite, the release build, the spec checks, and the Markdown checks pass on the final tree.
- Appendix A contracts hold as implemented.
- EV-001 through EV-004 exist, are sanitized, and are cited by §17.3.
- No blocker, unapproved deviation, or unresolved correction task remains, and OQ-006 and OQ-007 are answered or carried forward explicitly.

## 13. Close-out

- **Completed:** 2026-12-04. T1 through T15 are done with `Plan-*` checkpoints on `main`. T13 to T15 were appended during execution, because T12's inventory found that T8 had proven cancellation parity only in synchronization and execution, and that T11 had omitted two §18.7 costs. Final verification ran at `rev-197`: `make go-check`, the race run, the full loopback suite (30 of 30 matrix cases), the release build for both platforms with checksums, the spec checks, the Markdown checks, and plan validation all exited `0`. The race run first failed on a pre-existing timing flake in `TestProgressStreamsLocalRsync`, which this plan did not touch. It was fixed in `rev-287` and then passed.
- **Decisions / deviations harvested:**
  - The loopback harness is tagged `loopback && linux`.
  - The control-directory budget assumes the 10-digit maximum `MkdirTemp` suffix.
  - Every session argv is built through `sessionArgv`, the single replacement choke point. `rsync --rsh` inherits it, so `remoteShell` did not change.
  - Retrieval goes only through `ResolveManyUnderRoot`. The single-path resolvers remain as a parity reference with no production caller (`rev-316`).
  - SPEC-IUFN revisions 0.16 to 0.18 record the owner's answers to OQ-006 and OQ-007 and the traceability. The Deviations Log has no entry.
- **Plan defects found:**
  - REQ-008 shortened the spec's "cancellation and channel-loss parity in every phase" to "per-phase master-kill parity". T13 corrected the resulting proof gap.
  - PV-T9-001's `-run Loopback` filter selects no `internal/sshtest` test, so that package was also run in full (EV-004).
- **Risks closed / accepted:**
  - A-007 held on OpenSSH 10.0p2 and 10.6p1.
  - NFR-007 held live on the reference worker (EV-001).
  - Accepted residuals:
    - Batched-resolution records carry no index, so a swapped pair of well-formed records is undetectable. Containment still holds per path.
    - Cancelling during master readiness can take up to the termination grace (about 2 s), because a master that is not ready ignores `-O exit`.
    - Teardown waits up to 100 ms on failure to attach the master-exit clause.
    - The go-ahead cancellation case holds the worker wrapper just before it reports the lock. No production hook can hold the instant between that report and the go-ahead.
- **Deferred/discovered work filed:**
  - GitHub #27: the reference worker's sshd sends no SIGHUP to a non-pty command on channel loss, so an abandoned cold install holds its lock until its own deadline. This is worker scope, under SPEC-8T82 FR-007.
  - The comment that claimed otherwise was corrected in `rev-382`.
  - WH-005 (Git-context round trips, about 8.7 s median, the largest remaining phase) and WH-006 (management commands) remain the known follow-ups.
- **Source/ADR/handoff reconciliation:**
  - SPEC-IUFN 0.18 ticks every GitHub #25 §17.1 item.
  - `docs/handoff/specs-plans.md` records the plan as executed.
  - The session's maintainer handoff close-out records state.
  - The change is unreleased. Release and the build host re-copy follow OPS-004.
- **Scratch teardown:** the execution state under `.project-pipeline/` is removed after this harvest. All evidence is committed under `docs/evidence/issue-25-transport/`.

## Appendix A. Interface and State Contracts

| Contract | Owner / Producer Task | Consumer(s) | Current | Planned / States | Errors / Limits | Compatibility / Invariant | Source |
| --- | --- | --- | --- | --- | --- | --- | --- |
| loopback-harness-v1 | T1 | T4, T8 | None | Start loopback `sshd`; client argv prefix with private keys and `-F` config; a `PATH` `ssh` shim that prepends only that `-F` file; connection log; cleanup | Explicit skip when the server binary is absent | Never touches the developer's `~/.ssh`; loopback only | spec §17.2 |
| control-dir-v1 | T2 | T3, T4, T5 | None | Select base, render `{base}/rexec-mux-{pid}-{random}/s`, create, verify, sweep, remove | No usable base; creation or verification failure; sweep failures are diagnostics | 90-byte path; `0700`; no `$TMPDIR` | spec FR-039, D-023 |
| exec-detached-v1 | T3 | T3 | `Setpgid` by terminal rule | New session plus Linux parent-death `SIGTERM` for one child, started on a locked thread | Unsupported platform compiles without the parent-death option | Existing children unchanged | spec FR-038, D-021 |
| mux-master-v1 | T3 | T4, T5 | None | Start → ready → live → exited; replace while unsealed; teardown | Exit before ready with bounded stderr; cancellation | `ControlPersist=no`; never backgrounded | spec FR-038, ERR-014 |
| mux-session-argv-v1 | T4 | T5, T6, T7 | `SSHArgs` without sharing options | Bound: sharing options and guard before `--`; standalone termination argv; unbound unchanged | Guarded fallback exits `255` | Nil binding is byte-identical to `rev-110` | spec FR-040, IR-004 |
| pull-resolution-v1 | T6 | T7 | One `ResolveUnderRoot` per path plus type probe | One session: header plus one record per target | Per-path `err`; whole-batch control failure on framing mismatch | Same containment rule | spec FR-041 |
| pull-batch-argv-v1 | T7 | T7 | Per-path `BuildPullArgs` | Shared `--files-from` transfer for direct paths; per-path for aliased; attribution pass | Non-zero shared exit triggers attribution unless cancelled or span lost | No `--delete`; `--no-implied-dirs`; per-path `PullError` | spec FR-041, D-024 |

## Appendix B. Requirement-to-Proof Traceability

| Proof ID | Requirement(s) | Task | Method | Oracle | Command / Procedure | Expected Result | Negative Control | Environment | Evidence |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| PV-T1-001 | REQ-001 | T1 | real-OpenSSH integration | The loopback server's connection log and the bind result | `rexec -- go test -tags loopback ./internal/sshtest/ -count=1` | 90 bytes binds, 91 fails; guarded fallback exits `255` with no logged connection; command-line options beat the `-F` master and nothing persists | The unguarded client must log a new connection, proving the guard case is not vacuous | Linux with OpenSSH client and server | ephemeral |
| PV-T2-001 | REQ-002 | T2 | unit | FR-039's rules and acceptance | `rexec -- go test ./internal/remote/ -run ControlDir -count=1` | Every case in FR-039's acceptance behaves as stated | A planted symlink, foreign-owned, `0755`, live-pid, unexpected-child, and non-matching entry must survive the sweep | local | ephemeral |
| PV-T3-001 | REQ-003 | T3 | unit and process | D-002 argv; process-table inspection | `rexec -- go test ./internal/remote/ ./internal/exec/ -run 'Mux\|Detached' -count=1` | Argv, readiness, failure, cancellation, and teardown behave as D-002 to D-004 state; the detached child gets `SIGTERM` when its parent is killed | A master that ignores `-O exit` must still be gone after the grace; a child without the option must survive its parent's death | Linux | ephemeral |
| PV-T4-001 | REQ-004 | T4 | unit and real-OpenSSH integration | Golden argv captured at `rev-110`; server connection log | `rexec -- go test ./internal/remote/ -count=1` and `rexec -- go test -tags loopback ./internal/remote/ -run Loopback -count=1` | Bound argv carries the FR-040 options and guard before `--`; unbound argv equals golden; replacement only while unsealed; two sessions make one connection | A sealed binding with a dead master must not replace it | local and Linux with OpenSSH | ephemeral |
| PV-T5-001 | REQ-005 | T5 | integration | IR-005 table and ERR-014 | `rexec -- go test ./cmd/rexec/ -run Mux -count=1` | Each first-contact failure and each per-phase master death maps to the listed status and reason with the master-exit clause; teardown runs on every path | A master death after the go-ahead must yield `23`, not `20` | local | ephemeral |
| PV-T5-002 | REQ-005 | T5 | integration | Fake `ssh` argv log; `history.jsonl` field set at `rev-110` | `rexec -- go test ./cmd/rexec/ -count=1` | One master per run and `sync`; none for other operations; history field set unchanged | `doctor` and `clean` argv must equal released argv | local | ephemeral |
| PV-T6-001 | REQ-006 | T6 | integration | The released single-path resolver's results on the same tree | `rexec -- go test ./internal/remote/ -run ResolveMany -count=1` | One session for 1, 5, 25 paths; per-path records equal the single-path resolver's | A short, reordered, or malformed response must fail every path | local | ephemeral |
| PV-T7-001 | REQ-007 | T7 | integration with real rsync | The released per-path retrieval run on the same fixture | `rexec -- go test ./internal/sync/ ./cmd/rexec/ -run Pull -count=1` | Byte-, type-, and placement-identical results; two sessions for direct paths plus one per aliased path; exact per-path errors | A naive `--files-from` of a renamed symlink must be shown to misplace it and be excluded; a vanished file in a batch must fail only its own path | local | ephemeral |
| PV-T8-001 | REQ-008 | T8 | real-OpenSSH integration | The same scenario over an unbound direct client; outside process and `flock` inspection | `rexec -- go test -tags loopback ./cmd/rexec/ -run Loopback -count=1` | Every REQ-008 case matches its oracle and the case count equals the matrix size | A user `ControlPersist` master must be shown to persist when rexec's options are omitted | Linux with OpenSSH client and server | EV-003 |
| PV-T9-001 | REQ-009 | T9 | regression | Repository gates and the loopback case count | The T9.3 commands | Every command exits `0` and the loopback case count equals the matrix size | A deliberately skipped loopback suite must fail the case-count assertion | local and worker | EV-004 |
| PV-T10-001 | REQ-010 | T10 | live operational | §18.5 method; worker-side SHA-256; independent `reclaim --dry-run` | The T10 sub-task procedure | NFR-007 comparative and structural criteria hold; live cases classify as specified | The baseline build's per-session connection count must appear in the shim log, proving the counter works | worker reference worker | EV-001, EV-002 |
| PV-T11-001 | REQ-011 | T11 | documentation inspection | §18.7 GitHub #25 deliverables | `rexec -- go test ./cmd/rexec/ -run Help -count=1` plus the Markdown checks | Each deliverable is present and cites EV-001 for costs | A topic that describes `--pull` and was left unchanged must be caught by the T11.1 inventory | local | ephemeral |
| PV-T12-001 | REQ-012 | T12 | documentation inspection | Test and evidence existence | `rexec -- go test -list . ./internal/... ./cmd/...` plus the spec and Markdown checks | Every named test and evidence path exists; checks pass | A row citing a nonexistent test must fail the existence check | local | ephemeral |
| PV-T13-001 | REQ-008 | T13 | real-OpenSSH integration | The released direct transport's exit status and reason for the same signal in the same phase | `rexec -- go test -tags loopback ./cmd/rexec/ -run Loopback -count=1 -v` and `rexec -- go test ./cmd/rexec/ -count=1` | Every new case matches its oracle and the matrix reports all cases passed | The case-count assertion must fail if a new case is skipped | worker with OpenSSH client and server | EV-003 |
| PV-T14-001 | REQ-011 | T14 | documentation inspection | §18.7 irreducible-cost list | `rexec -- go test ./cmd/rexec/ -run Help -count=1` plus the Markdown checks | All five costs are named and cite EV-001 | Removing either added cost must fail the help test | local | ephemeral |
| PV-T15-001 | REQ-012 | T15 | documentation inspection | Test and evidence existence | `rexec -- go test -list . ./internal/... ./cmd/...` and the same with `-tags loopback`, plus the spec, handoff, and Markdown checks | Every named test exists; checks pass | A record citing a nonexistent test must fail the existence check | local | ephemeral |

## Appendix C. Durable Evidence

| Evidence ID | Producing Task | Path | Contents / Provenance | Retention Reason | Privacy Exclusions |
| --- | --- | --- | --- | --- | --- |
| EV-001 | T10 | `docs/evidence/issue-25-transport/receipts.md` | Baseline and candidate versions, worker baseline identity, client OS and OpenSSH and rsync versions, RTT samples, workload, initial-setup runs, per-case per-build phase medians and raw samples, connection and session counts, and SHA-256 equality | NFR-007 requires comparable before/after evidence that cannot be regenerated identically; retain until superseded by a later transport change | Host addresses, alias resolution, usernames, keys, and command output beyond hashes |
| EV-002 | T10 | `docs/evidence/issue-25-transport/live-acceptance.md` | Each live cancellation, master-loss, and client-`SIGKILL` case with observed status, reason, diagnostic clause, and post-run process and workspace checks | Live behavior on the reference worker is not reproducible by tests; retain with EV-001 | Host addresses, keys, and full logs |
| EV-004 | T9 | `docs/evidence/issue-25-transport/gate-results.md` | Integrated commit, each gate command and exit status, the loopback case count, and the release-build artifact checksums | The gate record that §17.1 and the later release acceptance cite; retain with EV-001 | Full logs, host addresses, and keys |
| EV-003 | T8 | `docs/evidence/issue-25-transport/loopback-proof-summary.md` | OpenSSH client and server versions, each loopback case with its oracle and negative control, and the case count | The multiplexing semantics depend on the OpenSSH version; retain as the §17.3 record for FR-038 and FR-040 | Generated keys, ports, and full test logs |

## Appendix D. Deferred Work

| Item | Reason Deferred | Follow-up / Reopen Trigger |
| --- | --- | --- |
| Collapse Git-context guard and transfer sessions (WH-005) | Owner scoped GitHub #25 to multiplexing and batched retrieval | EV-001 shows Git context still dominates a repeat invocation |
| Multiplex management operations (WH-006, OQ-006) | Unmeasured; FR-028 and `setup` semantics would need restating | Owner answers OQ-006 otherwise, or measured latency justifies it |
| Opt-out configuration key (OQ-007) | Would be a configured direct fallback | An environment that cannot multiplex is found in the fleet |
