---
plan_format: 3
title: 'Rexec GitHub #27 Cold-Transaction Client-Loss Abandonment Implementation Plan'
slug: 'rexec-issue-27-channel-loss'
status: active
revision: 1
revises_revision: 0
revision_reason: 'initial plan'
pause_reason: ''
source: 'spec:docs/specs/rexec-worker-lxc.md revision 0.9 (SPEC-8T82), GitHub #27 client-loss abandonment'
spec_ref: 'docs/specs/rexec-worker-lxc.md'
created: 2026-12-13
updated: 2026-12-13
owners:
  - 'Chris Purcell'
---

# Rexec GitHub #27 Cold-Transaction Client-Loss Abandonment Implementation Plan

> **Definition, not state.** Authoring drafts live in `.project-pipeline/2026-12-13-rexec-issue-27-channel-loss/authoring/`; generated execution status and evidence pointers live in `.project-pipeline/2026-12-13-rexec-issue-27-channel-loss/execution/`.

## 1. Objective

Deliver the GitHub #27 correction specified by SPEC-8T82 revision 0.9: FR-006's abandonment rule, FR-007's interruption clause, IR-003's request-stream liveness contract, EC-013, and EC-014. Today a client lost during a cold install leaves the worker's converge transaction holding the worker-wide mutation lock until the orphaned install finishes or the 30-minute deadline expires. The reference worker's sshd signals nothing to a non-pty command on channel or connection loss, and the transaction script blocks in `wait` without touching its channel. A transaction queued in `flock` has the same gap.

After this plan, end-of-input on the transaction's request stream before the receipt reply ends the transaction: an installing holder terminates its install group, publishes nothing, and frees the lock within the 30-second termination grace, and a queued waiter leaves the queue without installing. Proof ends at a live run on the reference worker from a source build. There is no release or deployment, and GitHub #27 stays open.

The principal invariant is that **abandonment changes when the lock is freed, never what is published**: no wire framing, protocol line, status word, exit code, receipt, identity, store, baseline, or layout changes. The one observable classification change is that end-of-input where the receipt reply was expected reports `signalled` (exit 75) instead of a protocol error (exit 7).

## 2. Authority and Source Map

| Source | Source Role | Authority / Use | Version / Date | Affected Plan Surface |
| --- | --- | --- | --- | --- |
| `spec:docs/specs/rexec-worker-lxc.md` | normative | FR-006, FR-007, FR-016, IR-003, EC-007, EC-013, EC-014, ERR-002, D-011, A-005, §17.3, §18.2, §18.3; preserved: FR-013, FR-015, FR-020, FR-021, NFR-002, NFR-003, DR-003, DEV-003 | revision 0.9, 2026-12-13 | §§1–13, every task |
| `request` | normative | Owner decisions of 2026-12-13: detection by end-of-input on the request stream, no stdout heartbeat; a waiter lost while queued leaves the queue and never installs; the job ends at live proof from a source build with no release or deployment, and #27 stays open; SPEC-8T82 0.9 plus this compact plan | 2026-12-13 | §1, §3, every task |
| `repo:internal/worker/protocol.go::convergeScript` | current-state evidence | Reads the configuration line before the lock, then blocks in a foreground `flock 9`, then in `wait` on the install job; reads the receipt reply with `read` after `rexec-ready`, where end-of-input exits `protocol_error 7`; HUP/INT/TERM traps run `terminate_install` and `fail signalled 75` | `rev-026` | §4, T2 |
| `repo:internal/worker/converge.go::cold` | current-state evidence | Passes the read end of an OS pipe as stdin and closes the write end only after the transport returns, so the client already holds the request stream open for the transaction's life | `rev-026` | §4, T2 |
| `repo:internal/worker/converge_test.go::TestChannelLossReleasesColdInstallLock` | current-state evidence | Existing lock-release proof that injects `SIGHUP` itself; its comment says the deadline watchdog bounds real channel loss, which revision 0.9 makes false | `rev-026` | T2 |
| `repo:internal/worker/golden_test.go::checkGolden` | current-state evidence | Pins `testdata/worker-contract/client-protocol-v2-converge.sh` to the script bytes; regenerated with `REXEC_UPDATE_GOLDEN=1` | `rev-026` | T2 |
| `repo:cmd/rexec/mux_loopback_test.go::TestLoopbackMuxProofMatrix` | current-state evidence | Real-OpenSSH loopback matrix (`loopback && linux`) asserting a fixed case count, 30 at `rev-026` | `rev-026` | T3, T4 |
| `repo:cmd/rexec/mux_loopback_test.go::lbConvergenceBackstop` | current-state evidence | Case 17: the real converge script over a real session with a staged sleeping installer and an independent `flock` probe; its comments attribute release without a signal to the worker deadline | `rev-026` | T3 |
| `repo:docs/evidence/issue-25-transport/live-acceptance.md` | operational evidence | 2026-12-04 probe: no signal reached a non-pty command on any client-loss shape on the reference worker | 2026-12-04 | §4, T1 |
| `spec:docs/specs/rexec-tool.md` | informative | SPEC-IUFN FR-031 and FR-040 already rely on end-of-file reaching a worker process's stdin when a session client dies; its "worker contract unchanged" statements are scoped to GitHub #25 and need no change | revision 0.19 | §5.4, T4 |
| `repo:docs/handoff/specs-plans.md` | current-state evidence | Specification and plan index updated in T6 | `rev-026` | T6 |
| `repo:docs/TODO.md` | current-state evidence | Carries the GitHub #27 follow-up entry that T6 reconciles | `rev-026` | T6 |
| `repo:docs/handoff/bugs/INDEX.md` | current-state evidence | Bug-record index; the next record is 026 | `rev-026` | T6 |

Conflict precedence: SPEC-8T82 revision 0.9 controls behavior; the request controls scope and ceremony. Repository sources describe the starting state only. The 2026-12-13 probe (EV-001) is the authority for A-005 once T1 commits it.

## 3. Scope, Boundaries, and Constraints

### 3.1 In Scope

- The client-loss probe that establishes A-005 (executed 2026-12-13).
- `convergeScript`: a request-stream watcher, an interruptible lock wait, the receipt step reading the reply through the watcher, survival of a closed response stream, watcher teardown on every exit path, and comments restating the liveness contract; the matching comment at the stdin pipe in `Converger.cold`.
- The reviewed golden fixture, four unit tests, and one real-OpenSSH loopback case.
- Gates, an independent verifier read, live acceptance on the reference worker from a source build, and the records: §17.3, bug record 026, handoff documents, and an evidence comment on GitHub #27.

### 3.2 Out of Scope and Deferred

- Release, tag, or deployment of the candidate: owner decision 3; needs separate authorization.
- Closing GitHub #27: owner decision 3; it stays open after the evidence comment.
- Worker sshd keepalive (`ClientAlive*`) configuration: operations-owned operational configuration that bounds only the silent-partition residual (EC-007).
- Per-tool install locks (SPEC-8T82 WH-001): deferred by the spec; they narrow contention but do not end an abandoned install.
- WH-005 in both specifications: SPEC-8T82 WH-005 (stronger VM isolation) and SPEC-IUFN WH-005 (collapsing Git-context sessions) are unrelated to this change.
- A stdout heartbeat or any new protocol line: rejected by owner decision 1 and spec D-011.

### 3.3 Ownership and Preserved Behavior

| Boundary | Owner / Responsibility |
| --- | --- |
| Plan owns | `convergeScript` and its comments in `internal/worker/protocol.go`; the stdin-pipe comment in `internal/worker/converge.go`; the four new tests and comment corrections in `internal/worker/converge_test.go`; the golden fixture; the client-loss case in `cmd/rexec/mux_loopback_test.go`; `docs/evidence/issue-27-channel-loss/`; the T6 records |
| Depends on | System OpenSSH client and server for the loopback case; the reference worker reachable as the `rexec` alias for T1 and T5; the installed v0.10.0 client at `bin/rexec` |
| Does not own | The worker baseline, its sshd configuration, and its shared store; SPEC-IUFN; any other workspace on the worker; releases |
| Must preserve | Every argv position, printed protocol line, status word, and exit code except the one IR-003 reclassification; `client-protocol-v2` and `store-v2`; the 30-minute deadline and its timeout classification; FR-007 atomic publication; FR-013 capacity order; FR-020 and FR-021 publication and validation; NFR-003 warm bypass; DEV-003 explicit `setsid` groups and descriptor-9 hygiene; the default `SIGPIPE` disposition every install process inherits |

### 3.4 Constraints and Authorization

- Go work uses the module and toolchain in `go.mod`; `make go-format` fixes formatting and `make go-check` gates Go changes (repository instructions).
- Moderate or heavy CPU work runs through `rexec --`; targeted single-package test runs may run locally.
- T1 and T5 are ordinary client use of the reference worker plus read-only inspection over plain `ssh`, authorized by this plan. Changing worker configuration, the baseline, sshd, or another repository's workspace stops the task for owner direction.
- The candidate is built at a gitignored scratch path and run from there. `make build` is never used, because `bin/rexec` is the installed v0.10.0 client.
- Other work may be in flight in this checkout: each task stages only its own files and preserves unrelated edits.

## 4. Current State and Target State

### 4.1 Current State

`convergeScript` reads the base64 configuration line, opens descriptor 9, prints `rexec-lock waiting`, and blocks in a foreground `flock 9`; no trap can run until that external command returns. After acquisition it installs the HUP/INT/TERM trap and the deadline watchdog, then blocks in `wait` on the install job, which `setsid` places in its own group. Nothing reads the request stream again until the receipt step, where end-of-input yields `fail protocol_error 7`. The reference worker's sshd sends no signal on client loss (probes of 2026-12-04 and 2026-12-13), so a lost client's transaction runs until the install finishes, then waits at the receipt read or the deadline. Unit tests prove the trap only by injecting `SIGHUP`, and loopback case 17 observed release by the worker deadline after client loss.

### 4.2 Target State

A watcher owns the request stream from the configuration line until it delivers a complete reply line to the holder. End-of-input before that signals the holder, which takes its existing signal path: stop the lock wait or terminate the install group (TERM, then KILL after the grace), publish nothing, report `signalled` where output is still writable, and release the lock. The holder survives a closed response stream long enough to clean up, while install processes keep the default `SIGPIPE`. Unit, loopback, and live proofs show the release within the grace for every client-loss shape.

### 4.3 Delta Summary

| Area | Current | Target | Must Preserve |
| --- | --- | --- | --- |
| Client lost during install | Lock held until install completion or the 30-minute deadline | Install group terminated; lock free within the 30-second grace | No receipt; inactive residue only (DR-003, FR-015) |
| Client lost while queued | Waiter stays queued, later acquires and installs | Waiter leaves the queue; never acquires or installs | Holder and later waiters unaffected |
| End-of-input at receipt reply | `protocol_error`, exit 7 | `signalled`, exit 75 (`ReasonTransportLost` in the client) | All other statuses and exit codes |
| End-of-input after a complete reply | Normal | Normal | Atomic publication under the deadline |
| Response stream closed | Holder can die of `SIGPIPE` at its next write | Holder survives, cleans up, releases the lock | Default `SIGPIPE` for install processes |
| Proof of client loss | Injected `SIGHUP` only | Closed request stream in unit tests; real client kills on loopback OpenSSH and live | Existing `SIGHUP` proofs keep passing |

## 5. Change Surface and Architecture

### 5.1 Components and Ownership

| Component / Surface | Current Responsibility | Planned Responsibility | Paths / Contracts | Owning Task |
| --- | --- | --- | --- | --- |
| Transaction script | Lock, install, validate, publish; signal and deadline paths | Adds the request-stream watcher, interruptible lock wait, watcher-delivered reply, and closed-output survival | `internal/worker/protocol.go::convergeScript` (`request-stream-liveness-v1`) | T2 |
| Client request pipe | Holds stdin open until the transport returns | Unchanged code; comment states the liveness contract | `internal/worker/converge.go::cold` | T2 |
| Script fixture | Pins script bytes | Regenerated and reviewed by hand | `testdata/worker-contract/client-protocol-v2-converge.sh` | T2 |
| Unit proofs | Injected-signal proofs | Closed-request-stream proofs and a `SIGPIPE` preservation guard | `internal/worker/converge_test.go` | T2 |
| Loopback proof | 30-case matrix | Adds a client-loss case; the expected count rises accordingly | `cmd/rexec/mux_loopback_test.go` | T3 |

### 5.2 Control / Data / State Flow

The client writes the configuration line and holds the pipe. The script reads that line itself, as today, and then starts the watcher, which reads the next line from the request stream. The lock wait, capacity check, install, validation, and evidence reporting proceed in the holder. After `rexec-ready`, the holder waits for the watcher and reads the reply the watcher saved in a transaction-private file. If the watcher hits end-of-input first, it sends `TERM` to the holder. The holder's trap stops the lock wait or the install group and the deadline watchdog, then fails `signalled`. The `EXIT` cleanup stops the watcher, removes scratch files, and closes descriptor 9. Once the reply is delivered the watcher has exited, so later end-of-input is never abandonment.

Trust boundary: the request stream is client-supplied input that is already parsed fail-closed; the watcher relays one line and never interprets it.

### 5.3 Change-Surface Matrix

| Surface | Applies? | Invariant / Required Change | Proof | Task |
| --- | --- | --- | --- | --- |
| Behavior | yes | Abandonment frees the lock within the grace; a queued waiter leaves; one reclassification | PV-T2-002, PV-T3-001, PV-T5-001 | T2, T3, T5 |
| Public / cross-task interface | yes | `request-stream-liveness-v1` (Appendix A); no wire change | PV-T2-002, PV-T2-003 | T2 |
| Data / state | yes | Nothing published on abandonment; residue as today; one transaction-private scratch file, removed on exit | PV-T2-002 | T2 |
| Compatibility / migration | yes | `client-protocol-v2` and `store-v2` retained under FR-016; older clients keep deadline-only behavior; no worker deployment | PV-T2-003 | T2 |
| Operations / deployment | yes | Live proof from a scratch-path build; no release | PV-T5-001 | T5 |
| Documentation | yes | Script and pipe comments; §17.3; bug record 026; handoff documents; issue comment | PV-T2-002, PV-T6-001 | T2, T6 |
| Durable evidence | yes | EV-001 through EV-004 (Appendix C) | PV-T1-001, PV-T3-001, PV-T4-001, PV-T5-001 | T1, T3, T4, T5 |

### 5.4 Binding Decisions

| ID | Decision | Rationale | Source | Affected Task(s) |
| --- | --- | --- | --- | --- |
| D-001 | One watcher subshell becomes the request stream's only reader immediately after the configuration line is read. It reads one more line. A complete line is saved to a transaction-private file beside the existing `$timeoutbase` records, and the watcher exits without signalling. End-of-input before a complete line sends `TERM` to the holder. | The holder is blocked in `wait` and cannot read, and two readers on one pipe would race for the reply bytes. Rejected: a stdout heartbeat (owner decision 1, spec D-011). | spec FR-006, IR-003, D-011 | T2 |
| D-002 | Abandonment reuses the existing signal path. The HUP/INT/TERM trap is installed before the lock wait and stops whichever of the lock wait or install group is live, then the deadline watchdog, then fails `signalled 75`; the timeout record still selects `timeout 3`. | One cleanup path for injected signals and abandonment; no new status word or exit code (IR-003). | spec FR-006, IR-003 | T2 |
| D-003 | The lock wait runs `flock` on the inherited descriptor 9 as a background job, and the holder waits for it with the `wait` builtin. Abandonment terminates that job, and the holder exits without acquiring. | A shell defers a trap until a foreground command returns, so a foreground `flock` cannot be interrupted; the lock belongs to the shared open file description, so acquisition is unchanged. Rejected: `flock -w` polling, which adds timeout semantics the spec does not have. | spec FR-006, EC-014 | T2 |
| D-004 | The holder survives a closed response stream through a no-op `PIPE` trap, not an ignored `PIPE`. | A caught signal resets to default in every exec'd child, while an ignored one is inherited, so `trap '' PIPE` would change how every installer reacts to a broken pipe. `TestInstallPhaseKeepsDefaultSIGPIPE` pins this. | spec FR-006, request | T2 |
| D-005 | The watcher holds neither descriptor 9 nor the response stream: its stdout and stderr go to `/dev/null`, it starts before the lock file is opened or closes descriptor 9 first, and it is stopped (`TERM`, then `wait`) on every exit path. The `EXIT` cleanup removes its scratch file. | DEV-003 and the convergeScript header record a watchdog that inherited the lock descriptor and stdout pipe and stalled the next transaction for the rest of its 1800-second deadline. | spec DEV-003, repo convergeScript | T2 |
| D-006 | The golden fixture is regenerated with `REXEC_UPDATE_GOLDEN=1 go test ./internal/worker -run Golden` and reviewed by hand. Its diff may contain only the watcher, trap placement, lock wait, receipt step, `PIPE` trap, and cleanup. | FR-016's review clause for invariant repairs that retain `client-protocol-v2`; any argv, line-format, status, or exit-code change fails the review. | spec FR-016 | T2 |
| D-007 | The loopback case kills real OpenSSH client processes and never signals the remote shell. Its worker deadline is at least ten times its grace plus slack, so a release caused by the deadline cannot pass. | FR-007 now requires proof by real client loss, and case 17 showed that a deadline release can pass for one. | spec FR-007 | T3 |
| D-008 | The live candidate is built through `rexec --pull` into a gitignored scratch path and run from there. `bin/rexec` stays the installed v0.10.0, and nothing is deployed. | Owner decision 3. The script is client-supplied, so there is no worker step (§18.3). | request, spec §18.3 | T5 |

## 6. Requirements and Acceptance

| ID | Requirement | Source | Priority | Owner Task | Task(s) | Proof(s) |
| --- | --- | --- | --- | --- | --- | --- |
| REQ-001 | On the reference worker, killing a direct client, a multiplexed session client with its master alive, or the master a session rides delivers end-of-input to a non-pty command's stdin promptly and no signal | `spec:docs/specs/rexec-worker-lxc.md` A-005 | Must | T1 | T1 | PV-T1-001 |
| REQ-002 | A client lost during install or any later pre-publication phase leaves the install group terminated, nothing published, and the lock free within the termination grace | `spec:docs/specs/rexec-worker-lxc.md` FR-006, FR-007, EC-013 | Must | T2 | T2, T9 | PV-T2-001, PV-T2-002, PV-T9-001 |
| REQ-003 | A client lost while queued leaves the queue without acquiring the lock or installing, and the holder still completes | `spec:docs/specs/rexec-worker-lxc.md` FR-006, EC-014 | Must | T2 | T2 | PV-T2-001, PV-T2-002 |
| REQ-004 | End-of-input at the receipt reply reports `signalled` (75); after a complete reply, publication proceeds; before the configuration line, the protocol error (7) is unchanged | `spec:docs/specs/rexec-worker-lxc.md` IR-003 | Must | T2 | T2 | PV-T2-002 |
| REQ-005 | With the response stream closed, an abandoned transaction still terminates its install, stops the watcher, removes its scratch files, and frees the lock; install processes keep the default `SIGPIPE` disposition | `spec:docs/specs/rexec-worker-lxc.md` FR-006, FR-007; `request` | Must | T2 | T2, T7, T8 | PV-T2-001, PV-T2-002, PV-T7-001, PV-T8-001 |
| REQ-006 | `client-protocol-v2` and `store-v2` are retained; the reviewed fixture diff changes no argv, line format, status word, or exit code beyond REQ-004 | `spec:docs/specs/rexec-worker-lxc.md` FR-016, IR-003 | Must | T2 | T2 | PV-T2-003 |
| REQ-007 | Over a real OpenSSH client and loopback server, killing a direct session client, a multiplexed session client, and the master during install each free the lock within the grace, far inside the worker deadline | `spec:docs/specs/rexec-worker-lxc.md` FR-007 | Must | T3 | T3 | PV-T3-001 |
| REQ-008 | The integrated tree passes the repository gate under dash and the targeted tests under bash, the loopback matrix, the spec, plan, and Markdown checks, and an independent verifier read against FR-006 and FR-007 | `spec:docs/specs/rexec-worker-lxc.md` FR-006, FR-007, §17.3 | Must | T4 | T4 | PV-T4-001 |
| REQ-009 | On the reference worker, a candidate client killed during install over `run` (multiplexed) and `setup` (direct), and one killed while queued, each behave as REQ-002 and REQ-003 state, and a rerun rechecks, converges, and activates | `spec:docs/specs/rexec-worker-lxc.md` FR-007, EC-013, EC-014 | Must | T5 | T5 | PV-T5-001 |
| REQ-010 | §17.3, bug record 026, the handoff documents, and an evidence comment on GitHub #27 record the verification, and the issue stays open | `spec:docs/specs/rexec-worker-lxc.md` §17.3; `request` | Must | T6 | T6 | PV-T6-001 |

## 7. Verification and Evidence Strategy

- **Authoritative commands:** `rexec -- make go-check` (worker, dash `/bin/sh`); `go test ./internal/worker/ -run 'ClientLoss|SIGPIPE|ChannelLoss|Golden' -count=1` locally (bash `/bin/sh`); `rexec -- go test -tags loopback ./cmd/rexec/ -run TestLoopbackMuxProofMatrix -count=1 -v`; `legacy spec checker validate --strict` and `legacy spec checker lint --strict`; the plan helper's `validate`; `legacy handoff checker validate --repo .`; the repository's Prettier and markdownlint commands over Git-tracked Markdown.
- **Oracles:** SPEC-8T82 revision 0.9 FR-006, FR-007, IR-003, EC-013, and EC-014; an independent non-blocking `flock` probe of the lock file plus a scan for descriptors open on it; process-table checks for the install group; receipt and store absence; the pre-change script as the RED oracle.
- **Negative controls:** the pre-change script must fail the three client-loss unit tests and the loopback case, with the lock still held past the bound or the waiter installing. An ignored-`PIPE` variant must fail the `SIGPIPE` guard. A stream closed after a complete reply must still publish, which shows the watcher does not abandon a finished exchange.
- **Test layers:** unit tests with the fake worker transport, under dash and bash; real-OpenSSH loopback integration; live operational acceptance; documentation inspection.
- **External environments:** Linux with OpenSSH client and server for the loopback suite; the reference worker for T1 and T5.
- **Evidence:** ordinary command output is ephemeral; EV-001 through EV-004 in Appendix C are durable.
- **Late failure:** a failing verification task stays blocked; append a correction task with `corrects:` and `discovered_from:`, complete it, and rerun from the failing proof.

## 8. Execution Summary

| Task | Title | Disposition | Work Type | Phase | Depends On | Requirement(s) | Primary Proof | Parallel / Conflict |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| T1 | Client-loss probe gate | active | verification | P1 | None | REQ-001 | PV-T1-001 | yes / none |
| T2 | Client-loss tests first, then abandonment in the transaction script | active | behavior | P1 | T1 | REQ-002, REQ-003, REQ-004, REQ-005, REQ-006 | PV-T2-002 | no / none |
| T3 | Real-OpenSSH client-loss case | active | verification | P2 | T2 | REQ-007 | PV-T3-001 | no / none |
| T4 | Gates and independent verification | active | verification | P2 | T3 | REQ-008 | PV-T4-001 | no / none |
| T7 | Correction: single-shot signal trap and watcher lifetime | active | behavior | P2 | T2 | REQ-005 | PV-T7-001 | no / none |
| T8 | Correction: ignore signals ahead of every remaining exit | active | refactor | P2 | T2, T7 | REQ-005 | PV-T8-001 | no / none |
| T9 | Correction: prove abandonment of a Git-source install | active | behavior | P2 | T2 | REQ-002 | PV-T9-001 | no / none |
| T5 | Live acceptance on the reference worker | active | verification | P3 | T4 | REQ-009 | PV-T5-001 | no / none |
| T6 | Specification, bug, handoff, and issue records | active | documentation | P3 | T5 | REQ-010 | PV-T6-001 | no / none |

## 9. Implementation Tasks

### Phase P1: Probe and script correction

#### T1: Client-loss probe gate

- **disposition:** active
- **outcome:** A-005 is established on the reference worker before any script change depends on it. Executed 2026-12-13 and passed: a non-pty `sh` read stdin through a background `read` while a 15 s foreground `sleep` ran. For a direct client, a multiplexed session client with its master alive, and the master itself, each killed with `SIGKILL` 4 s in, end-of-input arrived about 0.07 s after the kill, no signal arrived, and the foreground command ran its full 15 s.
- **work_type:** verification
- **checkpoint:** the commit that adds EV-001, carrying the required `Plan-*` checkpoint trailers
- **boundary:** deployment
- **depends_on:** []
- **dependency_reason:** none
- **requirements:** [REQ-001]
- **proof:** [PV-T1-001]
- **source_refs:** [spec:docs/specs/rexec-worker-lxc.md#33-assumptions, repo:docs/evidence/issue-25-transport/live-acceptance.md]
- **consumes:** [worker through the `rexec` alias, plain OpenSSH with no rexec involved]
- **produces:** [EV-001 (`docs/evidence/issue-27-channel-loss/probe.md`)]
- **preserves:** [worker configuration and every workspace; probe files are removed]
- **invariants:** [non-pty sessions only; the kill timestamp is local and the end-of-input timestamp is taken on the worker, and both clocks are recorded; no host address or credential enters evidence]
- **executor_discretion:** [evidence layout]
- **files:** [`docs/evidence/issue-27-channel-loss/probe.md` (create; owner T1)]
- **parallel_safe:** yes
- **conflicts_with:** []
- **supersedes:** []
- **superseded_by:** []
- **evidence:** [EV-001]
- **recovery:** a refuted A-005 stops the plan and is raised against spec D-011 through pause, revise, and replace
- **acceptance:** PV-T1-001 shows, for all three shapes, end-of-input within 1 s of the kill, no signal recorded, and the foreground command running its full duration; EV-001 records the worker OS, OpenSSH, and `/bin/sh` identities
- **sub-tasks:**
  - **T1.1 RUN** — done 2026-12-13: run the three kill shapes with plain `ssh`.
  - **T1.2 CAPTURE EVIDENCE** — write EV-001 from the observed run; confirm the worker probe files are gone and no local ssh process remains.
  - **T1.3 Verify Task** — check EV-001 against PV-T1-001; commit with the required `Plan-*` trailers.

#### T2: Client-loss tests first, then abandonment in the transaction script

- **disposition:** active
- **outcome:** Four unit tests are written first, and three of them are proven to fail for the missing behavior. `convergeScript` then implements `request-stream-liveness-v1` under D-001 through D-006, the tests pass, and the comments in `protocol.go` and at the stdin pipe in `converge.go` restate the liveness contract.
- **work_type:** behavior
- **checkpoint:** one green commit with task, requirement, proof IDs, and the required `Plan-*` checkpoint trailers
- **boundary:** cross-task
- **depends_on:** [T1]
- **dependency_reason:** the tests and the watcher rely on EV-001: client loss reaches the script as end-of-input, not as a signal
- **requirements:** [REQ-002, REQ-003, REQ-004, REQ-005, REQ-006]
- **proof:** [PV-T2-001, PV-T2-002, PV-T2-003]
- **source_refs:** [spec:docs/specs/rexec-worker-lxc.md#71-functional-requirements, spec:docs/specs/rexec-worker-lxc.md#73-interface-requirements, spec:docs/specs/rexec-worker-lxc.md#103-edge-cases, spec:docs/specs/rexec-worker-lxc.md#83-design-decisions, repo:internal/worker/protocol.go::convergeScript, repo:internal/worker/converge.go::cold, repo:internal/worker/converge_test.go::TestChannelLossReleasesColdInstallLock, repo:internal/worker/golden_test.go::checkGolden]
- **consumes:** [EV-001 (`docs/evidence/issue-27-channel-loss/probe.md`), the fake worker transport and lock probes in `internal/worker`]
- **produces:** [request-stream-liveness-v1 (`internal/worker/protocol.go`), `TestClientLossDuringInstallReleasesColdInstallLock`, `TestClientLossWhileQueuedAbandonsLockWait`, `TestClientLossWithClosedOutputStillCleansUp`, `TestInstallPhaseKeepsDefaultSIGPIPE`, the regenerated `client-protocol-v2-converge.sh` fixture]
- **preserves:** [the configuration line is read before the lock; the warm fast path never reads stdin; capacity, install, validation, and publication order; the timeout path and `timeout 3`; `setsid` group creation and descriptor-9 hygiene; publication after a complete reply; every existing test's assertion]
- **invariants:** [D-001 to D-006; tests simulate client loss by closing the request stream's write end, never by signalling the transaction; test deadlines far exceed the grace, so a deadline release cannot pass; the watcher never signals after delivering the reply; no exit path leaves the watcher or its scratch file behind; comments claiming the deadline bounds real channel loss — in the convergeScript header and above the existing `SIGHUP` tests — are corrected]
- **executor_discretion:** [driving `ConvergeArgv` directly or through `Converger`; staging of the queued case's holder; how the guard observes a child's disposition; shell structure within D-001 to D-005; scratch-file naming; helper names]
- **files:** [`internal/worker/converge_test.go` (test; owner T2), `internal/worker/protocol.go` (modify; owner T2), `internal/worker/converge.go` (modify, comment only; owner T2), `testdata/worker-contract/client-protocol-v2-converge.sh` (modify; owner T2)]
- **parallel_safe:** no
- **conflicts_with:** []
- **supersedes:** []
- **superseded_by:** []
- **evidence:** [ephemeral]
- **recovery:** restore the T1 checkpoint; the script is client-supplied, so no worker state needs repair
- **acceptance:** PV-T2-001 shows the three client-loss tests failing on the missing behavior before the script changes, and the `SIGPIPE` guard passing on the unchanged script and failing on an ignored-`PIPE` variant. PV-T2-002 shows all `internal/worker` tests passing, including the four new tests, the existing `SIGHUP` proofs, the fault tests, and assertions for REQ-004's three end-of-input positions. PV-T2-003 shows a hand-reviewed fixture diff within D-006.
- **sub-tasks:**
  - **T2.1 RED** — add the four tests to `converge_test.go`.
  - **T2.2 Verify RED** — run `go test ./internal/worker/ -run 'ClientLoss|SIGPIPE' -count=1` against the unchanged script and confirm each failure is the missing behavior — lock still held past the bound, waiter acquiring or installing, holder dying before cleanup — not a fixture, harness, or syntax failure.
  - **T2.3 GREEN** — implement D-001 to D-005 in `convergeScript`.
  - **T2.4 Verify GREEN** — run `go test ./internal/worker/ -count=1` locally under bash.
  - **T2.5 REFACTOR** — regenerate and review the fixture under D-006; restate the liveness contract in the convergeScript header and at the stdin pipe in `cold`; correct the stale comments.
  - **T2.6 Verify Task** — run PV-T2-002 and PV-T2-003 and `make go-format`; commit with the required `Plan-*` trailers.

### Phase P2: Real-transport proof and gates

#### T3: Real-OpenSSH client-loss case

- **disposition:** active
- **outcome:** `TestLoopbackMuxProofMatrix` gains a client-loss case that proves REQ-007 against a real OpenSSH client and loopback server, its expected case count rises by exactly the number of cases added, and a sanitized proof summary is committed.
- **work_type:** verification
- **checkpoint:** one green commit with task, requirement, proof IDs, and the required `Plan-*` checkpoint trailers
- **boundary:** cross-task
- **depends_on:** [T2]
- **dependency_reason:** proves the T2 script over a real channel
- **requirements:** [REQ-007]
- **proof:** [PV-T3-001]
- **source_refs:** [spec:docs/specs/rexec-worker-lxc.md#71-functional-requirements, repo:cmd/rexec/mux_loopback_test.go::TestLoopbackMuxProofMatrix, repo:cmd/rexec/mux_loopback_test.go::lbConvergenceBackstop]
- **consumes:** [request-stream-liveness-v1 (`internal/worker/protocol.go`)]
- **produces:** [EV-003]
- **preserves:** [every existing case and assertion; case 17 keeps its comparative assertion]
- **invariants:** [D-007; the staged installer sleeps while holding the lock and is observed running before the kill; release is judged by an independent `flock` probe]
- **executor_discretion:** [one case with three shapes or three cases; staging reuse from case 17; process discovery]
- **files:** [`cmd/rexec/mux_loopback_test.go` (test; owner T3), `docs/evidence/issue-27-channel-loss/loopback-proof-summary.md` (create; owner T3)]
- **parallel_safe:** no
- **conflicts_with:** []
- **supersedes:** []
- **superseded_by:** []
- **evidence:** [EV-003]
- **recovery:** a failing shape blocks T3 and appends a correction task against T2; the bound is never relaxed
- **acceptance:** PV-T3-001 shows each shape freeing the lock within the grace plus 5 s with the worker deadline at least ten times larger, the install group gone, no receipt, and the full matrix count passing; case 17's comments no longer attribute release to the deadline
- **sub-tasks:**
  - **T3.1 CASES** — add the direct-session-client, multiplexed-session-client, and master `SIGKILL` shapes during install.
  - **T3.2 NEGATIVE CONTROL** — run the new case once against the pre-change script and record that it fails on the held lock.
  - **T3.3 RUN** — run `rexec -- go test -tags loopback ./cmd/rexec/ -run TestLoopbackMuxProofMatrix -count=1 -v` and confirm the case count.
  - **T3.4 CAPTURE EVIDENCE** — correct case 17's comments; write EV-003 from the passing run; commit with the required `Plan-*` trailers.

#### T4: Gates and independent verification

- **disposition:** active
- **outcome:** The integrated tree passes every gate under both worker shells, and an independent verifier has read the diff against revised FR-006 and FR-007 with no unresolved finding.
- **work_type:** verification
- **checkpoint:** one green commit with task, requirement, proof IDs, and the required `Plan-*` checkpoint trailers
- **boundary:** cross-task
- **depends_on:** [T3]
- **dependency_reason:** ordering-only: gates the integrated tree after the loopback proof
- **requirements:** [REQ-008]
- **proof:** [PV-T4-001]
- **source_refs:** [spec:docs/specs/rexec-worker-lxc.md#173-requirement-to-test-traceability, spec:docs/specs/rexec-tool.md#71-functional-requirements]
- **consumes:** [the integrated tree]
- **produces:** [EV-004]
- **preserves:** [no behavior change]
- **invariants:** [the verifier is not the implementer and reads FR-006, FR-007, IR-003, EC-013, and EC-014 before the diff]
- **executor_discretion:** [gate order]
- **files:** [`docs/evidence/issue-27-channel-loss/gate-results.md` (create; owner T4)]
- **parallel_safe:** no
- **conflicts_with:** []
- **supersedes:** []
- **superseded_by:** []
- **evidence:** [EV-004]
- **recovery:** a red gate or verifier finding appends a correction task against the owning task and reruns this task
- **acceptance:** PV-T4-001 shows every §7 authoritative command exiting `0`, the loopback count equal to the matrix size, and a verifier report with no open finding, recorded in EV-004
- **sub-tasks:**
  - **T4.1 ANCHOR** — record the integrated commit.
  - **T4.2 RUN** — run the §7 commands.
  - **T4.3 TRIAGE** — dispatch the independent read; resolve findings or append corrections, then rerun.
  - **T4.4 CAPTURE EVIDENCE** — write EV-004; commit with the required `Plan-*` trailers.

#### T7: Correction: single-shot signal trap and watcher lifetime

- **disposition:** active
- **outcome:** The transaction's signal trap runs once, its exit cleanup and failure path ignore further signals before they stop their helpers, and a test proves the watcher never outlives the holder on a non-success exit.
- **work_type:** behavior
- **checkpoint:** one green commit with task, requirement, proof IDs, and the required `Plan-*` checkpoint trailers
- **boundary:** cross-task
- **depends_on:** [T2]
- **dependency_reason:** corrects the T2 script, whose liveness contract it consumes; the loopback matrix reruns under T4
- **discovered_from:** [T4]
- **corrects:** [T2]
- **requirements:** [REQ-005]
- **proof:** [PV-T7-001]
- **source_refs:** [spec:docs/specs/rexec-worker-lxc.md#71-functional-requirements, repo:internal/worker/protocol.go::convergeScript, repo:internal/worker/converge_test.go::TestClientLossWithClosedOutputStillCleansUp]
- **consumes:** [request-stream-liveness-v1 (`internal/worker/protocol.go`)]
- **produces:** [`TestWatcherDoesNotOutliveTheTransaction`]
- **preserves:** [every T2 and T3 assertion; `timeout 3` and `signalled 75` classification; the order of the transaction's phases; D-001 to D-006]
- **invariants:** [the trap ignores HUP, INT, and TERM before it does anything else, so a second signal cannot restart the termination grace; the exit cleanup and the failure path ignore those signals before stopping the watchdog and the watcher; the test exits the transaction with the request stream still open, so only the holder's own cleanup can end the watcher]
- **executor_discretion:** [which non-success exits the test drives; how leftover processes are found]
- **files:** [`internal/worker/protocol.go` (modify; owner T2), `internal/worker/converge_test.go` (test; owner T2), `testdata/worker-contract/client-protocol-v2-converge.sh` (modify; owner T2)]
- **parallel_safe:** no
- **conflicts_with:** []
- **supersedes:** []
- **superseded_by:** []
- **evidence:** [ephemeral]
- **recovery:** revert the T7 commit; T2 and T3 remain green without it
- **acceptance:** PV-T7-001 shows `TestWatcherDoesNotOutliveTheTransaction` failing when the failure path and the exit cleanup no longer stop the watcher, and passing with the correction, together with every other `internal/worker` test
- **sub-tasks:**
  - **T7.1 RED** — add `TestWatcherDoesNotOutliveTheTransaction`.
  - **T7.2 Verify RED** — run it against a variant whose failure path and exit cleanup never stop the watcher, and confirm each case fails on a surviving transaction process, not on a fixture or harness error.
  - **T7.3 GREEN** — make the trap single-shot and move the signal-ignore ahead of the helper stops.
  - **T7.4 Verify GREEN** — run `go test ./internal/worker/ -count=1` locally under bash.
  - **T7.5 Verify Task** — regenerate and review the fixture; commit with the required `Plan-*` trailers.

#### T8: Correction: ignore signals ahead of every remaining exit

- **disposition:** active
- **outcome:** Every exit the holder takes once its traps are installed is reached with `HUP`, `INT`, and `TERM` already ignored, so no signal can first be handled inside the exit cleanup and cut it short.
- **work_type:** refactor
- **checkpoint:** one green commit with task, requirement, proof IDs, and the required `Plan-*` checkpoint trailers
- **boundary:** cross-task
- **depends_on:** [T2, T7]
- **dependency_reason:** corrects the T2 script, whose liveness contract it consumes, after T7's signal-ignore ordering, which it completes on the exits T7 left bare; the gates and the loopback matrix rerun under T4
- **discovered_from:** [T4]
- **corrects:** [T7]
- **requirements:** [REQ-005]
- **proof:** [PV-T8-001]
- **source_refs:** [spec:docs/specs/rexec-worker-lxc.md#71-functional-requirements, repo:internal/worker/protocol.go::convergeScript, repo:internal/worker/converge_test.go::TestWatcherDoesNotOutliveTheTransaction]
- **consumes:** [request-stream-liveness-v1 (`internal/worker/protocol.go`), `TestWatcherDoesNotOutliveTheTransaction`]
- **produces:** [none]
- **preserves:** [every T2, T3, and T7 assertion; every protocol line, status word, and exit status; the order of the transaction's phases; D-001 to D-006]
- **invariants:** [the warm-after-lock exit, both stale exits, and the success exit each ignore `HUP`, `INT`, and `TERM` in the command immediately before `exit`; the receipt emission before the warm exit stays interruptible by the deadline; the success exit ignores the signals where it used to restore their default action, so a late signal can neither withdraw a published receipt nor kill the shell ahead of its cleanup]
- **executor_discretion:** [where the script states the rule]
- **files:** [`internal/worker/protocol.go` (modify; owner T2), `testdata/worker-contract/client-protocol-v2-converge.sh` (modify; owner T2)]
- **parallel_safe:** no
- **conflicts_with:** []
- **supersedes:** []
- **superseded_by:** []
- **evidence:** [ephemeral]
- **recovery:** revert the T8 commit; T7 remains green without it
- **acceptance:** PV-T8-001 shows every `internal/worker` test passing unchanged under bash and under dash, the regenerated fixture differing from T7's only at the four exits and their comment, and the independent read closing its residual finding
- **sub-tasks:**
  - **T8.1 CHARACTERIZE** — name the tests that pin each affected exit: the warm, stale, and success paths of `internal/worker`, and `TestWatcherDoesNotOutliveTheTransaction`.
  - **T8.2 Verify Baseline** — run `go test ./internal/worker/ -count=1` at the T7 commit.
  - **T8.3 REFACTOR** — ignore the signals immediately before each remaining exit and state the rule where the exits begin.
  - **T8.4 Verify Behavior** — rerun the package under bash; regenerate and review the fixture.
  - **T8.5 Verify Task** — commit with the required `Plan-*` trailers; the dash run and the independent read follow under T4.

This task has no RED step because none can be staged. The independent read of T7 left one interleaving open: a signal that becomes deliverable while the `exit` builtin itself is running is first handled inside the exit cleanup, where the handler's own exit ends the shell before the scratch files are removed. The lock is still released. No test can place a signal inside that window, so the proof is that every observable behavior is unchanged and that the ordering now leaves no exit reachable with a signal deliverable.

#### T9: Correction: prove abandonment of a Git-source install

- **disposition:** active
- **outcome:** A test shows that an abandoned Git-source transaction removes its own incomplete tree and work directory under the lock, leaves its borrowed runtimes alone, publishes nothing, and frees the lock.
- **work_type:** behavior
- **checkpoint:** one green commit with task, requirement, proof IDs, and the required `Plan-*` checkpoint trailers
- **boundary:** cross-task
- **depends_on:** [T2]
- **dependency_reason:** exercises the T2 script, whose liveness contract it consumes, on the one transaction shape T2's tests left out
- **discovered_from:** [T6]
- **corrects:** [T2]
- **requirements:** [REQ-002]
- **proof:** [PV-T9-001]
- **source_refs:** [spec:docs/specs/rexec-worker-lxc.md#71-functional-requirements, repo:internal/worker/protocol.go::convergeScript]
- **consumes:** [request-stream-liveness-v1 (`internal/worker/protocol.go`)]
- **produces:** [`TestClientLossDuringGitSourceInstallRemovesItsOwnTree`]
- **preserves:** [the transaction script, unchanged; every existing assertion]
- **invariants:** [the tree is observed in the store before the request stream closes, so its absence afterwards is the cleanup's doing; the staged runtime identities survive]
- **executor_discretion:** [how the runtimes are staged; how the installer's child is found]
- **files:** [`internal/worker/converge_test.go` (test; owner T2)]
- **parallel_safe:** no
- **conflicts_with:** []
- **supersedes:** []
- **superseded_by:** []
- **evidence:** [ephemeral]
- **recovery:** revert the T9 commit; no behavior depends on it
- **acceptance:** PV-T9-001 shows the test passing under bash and under dash, and failing on the surviving tree and work directory when the failure path no longer removes them
- **sub-tasks:**
  - **T9.1 RED** — add `TestClientLossDuringGitSourceInstallRemovesItsOwnTree`. No abandonment test drove a Git-source transaction, which T6 found while writing the FR-006 traceability row.
  - **T9.2 Verify RED** — run it against a variant whose failure path removes nothing, and confirm it fails on the surviving tree and work directory, not on a fixture or harness error.
  - **T9.3 GREEN** — restore the production script, which already removes both; no script change is expected.
  - **T9.4 Verify GREEN** — run the test and the package under bash, then `rexec -- make go-check` for dash and lint.
  - **T9.5 Verify Task** — commit with the required `Plan-*` trailers; T6 names the test in §17.3.

### Phase P3: Live acceptance and records

#### T5: Live acceptance on the reference worker

- **disposition:** active
- **outcome:** The candidate meets REQ-009 on the worker, and EV-002 records it.
- **work_type:** verification
- **checkpoint:** one green evidence commit with task, requirement, proof IDs, and the required `Plan-*` checkpoint trailers
- **boundary:** deployment
- **depends_on:** [T4]
- **dependency_reason:** ordering-only: live acceptance runs only on a gate-green candidate
- **requirements:** [REQ-009]
- **proof:** [PV-T5-001]
- **source_refs:** [spec:docs/specs/rexec-worker-lxc.md#103-edge-cases, spec:docs/specs/rexec-worker-lxc.md#71-functional-requirements]
- **consumes:** [the candidate built under D-008, worker through the `rexec` alias, a disposable clone declaring a small tool absent from the shared store]
- **produces:** [EV-002 (`docs/evidence/issue-27-channel-loss/live-acceptance.md`)]
- **preserves:** [worker configuration, baseline, and every other workspace; `bin/rexec`]
- **invariants:** [each kill lands while the target transaction is observed installing or queued; lock state is judged by an independent non-blocking probe over plain `ssh`; expected side effects are recorded, not cleaned: the converged tool identity stays in the shared store (no tool GC, WH-002), and interrupted-install residue stays until `rexec setup` reclaims it (FR-015); the clone's workspace is removed with `rexec clean --all`; no host address or credential enters evidence]
- **executor_discretion:** [tool choice; staging of the queued case's holder; observation commands]
- **files:** [`docs/evidence/issue-27-channel-loss/live-acceptance.md` (create; owner T5)]
- **parallel_safe:** no
- **conflicts_with:** []
- **supersedes:** []
- **superseded_by:** []
- **evidence:** [EV-002]
- **recovery:** a failed case is recorded as failed, blocks T5, and appends a correction task; `rexec clean --all` in the clone restores the worker side
- **acceptance:** PV-T5-001 shows, for the `run` and `setup` kills, the lock free within 30 s of the kill, the install group gone, and no receipt; for the queued kill, the waiter gone without acquiring or installing while the holder completes; and a rerun that rechecks, converges, and activates
- **sub-tasks:**
  - **T5.1 ANCHOR** — record the candidate commit, the candidate's `--version`, and the installed client's `--version`.
  - **T5.2 VERIFY PREREQUISITES** — confirm the alias reaches worker; record the worker OS, OpenSSH, and shell identities; build the candidate under D-008; create the disposable clone.
  - **T5.3 RUN** — the `run` and `setup` kills during install, the queued kill, then the rerun.
  - **T5.4 TRIAGE** — record any failure as failed and append a correction task; clean the clone's workspace.
  - **T5.5 CAPTURE EVIDENCE** — write EV-002, sanitized; commit with the required `Plan-*` trailers.

#### T6: Specification, bug, handoff, and issue records

- **disposition:** active
- **outcome:** The verification is recorded in §17.3 with a new revision row, bug record 026, the handoff documents, and an evidence comment on GitHub #27, which stays open.
- **work_type:** documentation
- **checkpoint:** one green commit with task, requirement, proof IDs, and the required `Plan-*` checkpoint trailers
- **boundary:** cross-task
- **depends_on:** [T5]
- **dependency_reason:** cites EV-002 and the test names T2 and T3 produced
- **requirements:** [REQ-010]
- **proof:** [PV-T6-001]
- **source_refs:** [spec:docs/specs/rexec-worker-lxc.md#173-requirement-to-test-traceability, repo:docs/handoff/specs-plans.md, repo:docs/TODO.md, repo:docs/handoff/bugs/INDEX.md]
- **consumes:** [EV-002 (`docs/evidence/issue-27-channel-loss/live-acceptance.md`)]
- **produces:** [the §17.3 rows, bug record 026, the handoff updates, the issue comment]
- **preserves:** [historical claims in the §17.3 rows; other handoff content]
- **invariants:** [§17.3 marks only what EV-002 to EV-004 and the named tests prove; GitHub #27 stays open; handoff cell and bullet caps hold]
- **executor_discretion:** [wording within the caps]
- **files:** [`docs/specs/rexec-worker-lxc.md` (modify §17.3 and the revision history; owner T6), `docs/handoff/bugs/026-abandoned-cold-install-held-the-worker-lock.md` (create; owner T6), `docs/handoff/bugs/INDEX.md` (modify; owner T6), `docs/handoff/specs-plans.md` (modify; owner T6), `docs/handoff/state.md` (modify; owner T6), `docs/TODO.md` (modify; owner T6)]
- **parallel_safe:** no
- **conflicts_with:** []
- **supersedes:** []
- **superseded_by:** []
- **evidence:** [ephemeral]
- **recovery:** revert the records commit; an issue comment posted in error is edited, never deleted silently
- **acceptance:** PV-T6-001 shows every named test and evidence path existing, the spec, handoff, and Markdown checks passing, and the issue comment present with #27 still open
- **sub-tasks:**
  - **T6.1 INVENTORY** — list the §17.3 rows (FR-006, FR-007, IR-003), the bug index, `specs-plans.md`, `state.md`, and the TODO entry.
  - **T6.2 UPDATE** — update each; post the issue comment citing EV-002.
  - **T6.3 VERIFY REFERENCES** — confirm every cited test name and evidence path exists.
  - **T6.4 Verify Task** — run `legacy spec checker validate --strict`, `legacy handoff checker validate --repo .`, and the Markdown checks; commit with the required `Plan-*` trailers.

## 10. Integration, Migration, and Recovery

### 10.1 Integration Sequence

1. T1 is the go/no-go for A-005 and spec D-011.
2. T2 changes the script behind its own RED tests.
3. T3 proves it over real OpenSSH, T4 gates the tree, T5 proves it live, and T6 records it.

### 10.2 Migration / State / Configuration Transition

- Required: no. The script is client-supplied, and no schema, store, baseline, or worker configuration changes.
- Compatibility period: none; older clients keep deadline-only behavior against the same worker.
- Idempotency: an abandoned transaction leaves only inactive residue; the next request rechecks and converges.
- Point of no return: none.
- Rollback / forward repair: revert the T2 commit; residue is reclaimed by `rexec setup` (FR-015).
- Recovery proof: the PV-T5-001 rerun.

### 10.3 Late Failure and Correction

A failure in T3, T4, or T5 blocks that task. The executor appends a correction task with a new permanent ID, `corrects:` naming the task whose output is wrong, and `discovered_from:` naming the failing proof, completes it from a green checkpoint, runs `sync`, and reruns the blocked task. A failure that contradicts the specification, such as end-of-input not arriving, stops execution and is raised against SPEC-8T82 through the pause, revise, and replace transaction.

## 11. Risks, Assumptions, and Open Questions

### 11.1 Risks

| ID | Risk | Likelihood | Impact | Treatment | Owner / Task |
| --- | --- | --- | --- | --- | --- |
| R-001 | dash and bash differ in how `wait` returns to a trap or how `read` treats a partial line before end-of-input | medium | high | Unit tests run under dash on the worker and under bash locally (T4) | executor / T2, T4 |
| R-002 | A live kill lands after the install finished, so the case proves nothing | medium | medium | Observe the install process on the worker before the kill; repeat with a slower tool | executor / T5 |
| R-003 | Other worker traffic contends for the lock during the queued case | low | medium | Record lock holders before and after; repeat if a foreign holder appears | executor / T5 |
| R-004 | Concurrent edits in this checkout touch the same files | medium | low | Stage only owned files; preserve unrelated edits | executor / every task |

### 11.2 Assumptions

| ID | Assumption | Impact if False |
| --- | --- | --- |
| A-001 | Whether sshd closes the command's stdout at client loss was not probed; D-004 makes the design correct either way. | None for correctness; `TestClientLossWithClosedOutputStillCleansUp` covers the closed case. |
| A-002 | A small tool absent from the shared store installs slowly enough on the worker to be killed mid-install. | T5 picks another tool; if none qualifies, ask the owner before staging anything on the worker. |

### 11.3 Open Questions

None.

## 12. Final Verification

- Every Must requirement maps to a completed task and a passing Appendix B proof.
- `rexec -- make go-check`, the targeted bash run, the loopback matrix, and the spec, plan, handoff, and Markdown checks pass on the final tree.
- The Appendix A contract holds as implemented, and the fixture review shows no wire change beyond REQ-004.
- EV-001 through EV-004 exist, are sanitized, and are cited by §17.3.
- GitHub #27 carries the evidence comment and remains open; nothing was released or deployed.

## 13. Close-out

- **Completed:** 2026-12-13. T1 through T9 are done with `Plan-*` checkpoints on `main`. T7, T8, and T9 were appended during execution. Final verification ran at `rev-047`: `rexec -- make go-check`, the targeted bash run, the loopback matrix (33 of 33 cases), and the spec, plan, handoff, and Markdown checks all exited `0`. GitHub #27 carries the evidence comment and is open. Nothing was released or deployed.
- **Decisions / deviations harvested:**
  - The watcher starts after the guarded lock open. Under dash, an `exec` redirection of an open descriptor first saves it above 10, which fails under the descriptor limit `TestConvergeLockOpenFailureIsClassified` sets; the script comment records why.
  - There is no loss-marker file. The watcher signals the holder directly, and the trap tells abandonment from a deadline by the absence of the deadline marker.
  - T2 changed `internal/worker/fault_test.go` and `internal/worker/review_reliability_test.go` outside its file claims. One existing test closed its request stream while queued, which is now abandonment, and one comment was stale.
  - T2 added three tests beyond the four the plan named, one for each end-of-input position of REQ-004. SPEC-8T82 §17.3 names them under IR-003.
  - The independent read under T4 ran three times. T7 and T8 corrected its findings, and EV-004 records each read.
  - T8 carries no failing-first test. The interleaving it removes lies inside the shell's `exit` builtin and cannot be staged.
  - The live monitor follows one transaction by its tool identity digest, because the worker is shared (EV-002).
  - T5 reclaimed the interrupted-install residue with `rexec setup`, the path FR-015 names, where the T5 invariant said to record it and leave it.
  - EV-004 gained the T9 gate results in the T6 commit, outside T6's file claims.
  - `rev-255` moved the toolchain to Go 1.27.5 outside the plan, because the audit gate failed on GO-2026-7038 on the unchanged tree.
  - SPEC-8T82 revision 0.10 records the traceability and makes FR-006 say that a Git-source transaction's two removals are each bounded by the grace.
- **Plan defects found:**
  - T2's test list had no abandonment case for a Git-source transaction, the one shape FR-006 treats separately. T9 added it.
- **Risks closed / accepted:**
  - R-001 closed: every worker test passes under dash and under bash.
  - R-002 did not occur: each counted kill landed while the worker showed the followed transaction installing.
  - R-003 occurred once in another form. Another client's install satisfied the first `setup` trigger; that attempt was discarded and rerun with the narrower monitor (EV-002).
  - A-002 held: the chosen tool builds from source for about 17 s on the worker.
  - Accepted residuals:
    - A partition the worker's SSH server never notices produces no end-of-input, so the deadline still bounds it (EC-007).
    - A Git-source removal that hangs until its grace bound is not exercised; the test covers the removal completing.
    - A deadline that fires after `installed` was printed prints a second status line. The client classifies by exit status, and the receipt is withdrawn, so the outcome is a coherent timeout.
- **Deferred/discovered work filed:** Appendix D is unchanged. `docs/TODO.md` carries the release, deployment, and closing of GitHub #27, which need the owner's authorization. No other work was deferred.
- **Source/ADR/handoff reconciliation:**
  - SPEC-8T82 0.10 marks the GitHub #27 clauses of FR-006, FR-007, and IR-003 `Recorded` in §17.3.
  - `docs/handoff/specs-plans.md` records the plan as executed, and bug record 026 keeps the cause and lessons.
  - The session's maintainer handoff close-out records state.
- **Scratch teardown:** the generated execution state, the candidate build, and the probe and live-acceptance scratch were removed after EV-001 through EV-004 were committed. The worker keeps no residue or scratch workspace from this plan.

## Appendix A. Interface and State Contracts

| Contract | Owner / Producer Task | Consumer(s) | Current | Planned / States | Errors / Limits | Compatibility / Invariant | Source |
| --- | --- | --- | --- | --- | --- | --- | --- |
| request-stream-liveness-v1 | T2 | T3, T5; `Converger.cold` as the stream's holder | The client holds stdin open; the script reads it only for the configuration line and the reply | configuration read → watching (queued, installing, validating, awaiting reply) → reply delivered, or abandoned → terminated | Abandonment: `signalled` 75 where writable; end-of-input before the configuration line: `protocol_error` 7; deadline: `timeout` 3 | No new line, status, or exit code; `client-protocol-v2` retained; older clients unaffected | spec FR-006, IR-003, D-011 |

## Appendix B. Requirement-to-Proof Traceability

| Proof ID | Requirement(s) | Task | Method | Oracle | Command / Procedure | Expected Result | Negative Control | Environment | Evidence |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| PV-T1-001 | REQ-001 | T1 | live operational | Worker-side end-of-input timestamp against the local kill time; a signal trap log | The T1 procedure with plain `ssh` | End-of-input within 1 s for all three shapes; no signal; the foreground command runs its full 15 s | The foreground command's full run shows that nothing else terminated the session | worker | EV-001 |
| PV-T2-001 | REQ-002, REQ-003, REQ-005 | T2 | unit | The unchanged script's observed behavior | `go test ./internal/worker/ -run 'ClientLoss\|SIGPIPE' -count=1` before T2.3 | The three client-loss tests fail on the missing behavior; the guard passes | An ignored-`PIPE` variant must fail the guard | local | ephemeral |
| PV-T2-002 | REQ-002, REQ-003, REQ-004, REQ-005 | T2 | unit | Independent `flock` probe, descriptor scan, process table, receipt absence | `go test ./internal/worker/ -count=1` locally and `rexec -- make go-check` | All tests pass; the lock is free within the grace; the waiter never installs; REQ-004 classifications hold | A stream closed after a complete reply must still publish | local (bash) and worker (dash) | ephemeral |
| PV-T2-003 | REQ-006 | T2 | contract | D-006's allowed change set | `REXEC_UPDATE_GOLDEN=1 go test ./internal/worker -run Golden`, then a hand review of the fixture diff | The diff stays within D-006; no argv, line, status, or exit-code change beyond REQ-004 | A changed status word or exit code fails the review | local | ephemeral |
| PV-T3-001 | REQ-007 | T3 | real-OpenSSH integration | Independent `flock` probe; process table | `rexec -- go test -tags loopback ./cmd/rexec/ -run TestLoopbackMuxProofMatrix -count=1 -v` | Each shape frees the lock within the grace plus 5 s; the matrix count passes | The pre-change script must fail the new case with the lock held | worker with OpenSSH client and server | EV-003 |
| PV-T4-001 | REQ-008 | T4 | regression | Repository gates; revised FR-006 and FR-007 | The §7 authoritative commands and the independent read | Every command exits `0`; no open verifier finding | A skipped loopback case must fail the count assertion | local and worker | EV-004 |
| PV-T7-001 | REQ-005 | T7 | unit | Process table scan for the transaction script; transaction scratch files | `go test ./internal/worker/ -run WatcherDoesNotOutlive -count=1`, then `go test ./internal/worker/ -count=1` | No transaction process and no scratch file remains after a failed install, a deadline, and a stale replacement, each with the request stream still open | A variant that never stops the watcher must fail all three cases | local (bash) and worker (dash) | ephemeral |
| PV-T8-001 | REQ-005 | T8 | regression | Every existing `internal/worker` assertion; the fixture diff | `go test ./internal/worker/ -count=1`, then the T4 commands | All tests pass unchanged; the fixture changes only at the four exits and their comment; the independent read reports no residual finding | None can be staged: the interleaving lies inside the `exit` builtin | local (bash) and worker (dash) | ephemeral |
| PV-T9-001 | REQ-002 | T9 | unit | Store, temporary root, and receipt listing; independent `flock` probe; process table | `go test ./internal/worker/ -run GitSourceInstall -count=1`, then `rexec -- make go-check` | The tree and work directory are gone, the runtimes remain, no receipt exists, and the lock is free | A variant whose failure path removes nothing must fail on the surviving tree and work directory | local (bash) and worker (dash) | ephemeral |
| PV-T5-001 | REQ-009 | T5 | live operational | Independent lock probe and process listing over plain `ssh`; store and receipt listing | The T5 procedure | REQ-009 holds for all three kills and the rerun | Lock state probed before each kill must show it held, so a free lock afterward is attributable to the kill | worker | EV-002 |
| PV-T6-001 | REQ-010 | T6 | inspection | Test and evidence existence; the issue state | `rexec -- go test -list . ./internal/worker/` and the same with `-tags loopback` for `./cmd/rexec/`, the spec, handoff, and Markdown checks, and `gh issue view 27` | Every cited name and path exists; checks pass; the comment exists and #27 is open | A row citing a nonexistent test must fail the existence check | local | ephemeral |

## Appendix C. Durable Evidence

| Evidence ID | Producing Task | Path | Contents / Provenance | Retention Reason | Privacy Exclusions |
| --- | --- | --- | --- | --- | --- |
| EV-001 | T1 | `docs/evidence/issue-27-channel-loss/probe.md` | Worker OS, OpenSSH, and `/bin/sh` identities; probe procedure; per-shape kill time, end-of-input time, signals observed, foreground duration | The A-005 basis for D-011; live behavior that tests cannot reproduce | Host addresses, keys, usernames, full logs |
| EV-002 | T5 | `docs/evidence/issue-27-channel-loss/live-acceptance.md` | Candidate and installed client versions, each live case with timings, lock and process observations, the rerun, and the recorded side effects | The §17.3 record for the GitHub #27 rows of FR-006, FR-007, and IR-003 | Host addresses, keys, usernames, full logs |
| EV-003 | T3 | `docs/evidence/issue-27-channel-loss/loopback-proof-summary.md` | OpenSSH client and server versions, each client-loss shape with its timing and negative control, and the matrix count | Real-transport behavior depends on the OpenSSH version | Generated keys, ports, full test logs |
| EV-004 | T4 | `docs/evidence/issue-27-channel-loss/gate-results.md` | Integrated commit, each gate command and its exit status, the loopback count, and the verifier's conclusion | The gate record that EV-002 and §17.3 cite | Full logs, host addresses, keys |

## Appendix D. Deferred Work

| Item | Reason Deferred | Follow-up / Reopen Trigger |
| --- | --- | --- |
| Release and deployment of the correction | Owner decision 3 | The owner authorizes a release; GitHub #27 closes after it |
| Worker sshd keepalive for silent partitions | Operations-owned configuration (EC-007) | A lock held through a partition is observed in operation |
| Per-tool install locks (SPEC-8T82 WH-001) | Spec deferral | Measured avoidable contention |
