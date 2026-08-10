---
spec_id: SPEC-IUFN
title: Rexec Tool Specification
status: review
owner: Chris Purcell
implementer: Coding agent
created: 2026-08-09
last_reviewed: 2026-08-09
supersedes: null
superseded_by: null
related:
  adrs: []
  tickets:
    - https://github.com/L3DigitalNet/remote-execution/issues/2
    - https://github.com/L3DigitalNet/remote-execution/issues/3
    - https://github.com/L3DigitalNet/remote-execution/issues/4
    - https://github.com/L3DigitalNet/remote-execution/issues/5
  repositories:
    - https://github.com/L3DigitalNet/remote-execution
  prior_specs: []
---

# Rexec Tool Specification

## Revision History

| Version | Date | Author | Change |
| --- | --- | --- | --- |
| 0.1 | 2026-08-09 | Codex | Initial formal specification derived from the approved LXC toolchain design and the implemented v0.1 contract. |

This specification is living until approved. Post-approval changes require a revision row and owner approval when they affect scope or behavior.

## 1. Purpose & Background

`rexec` lets a developer or coding agent run an explicit repository command on a trusted remote worker while the local checkout remains authoritative. The v0.1 tool already synchronizes saved working-tree files over rsync, executes through SSH, preserves remote caches, streams output, and retrieves requested artifacts. Its optional layered configuration and automatic local fallback, however, cannot guarantee which environment an explicit invocation used and cannot express exact versions for arbitrary repository tooling.

The target release makes remote intent and repository requirements unambiguous. Every `rexec` invocation starts inside a Git repository with one root `.rexec.toml`, runs only on the configured worker, converges the repository's exact declared user-space tools before command start, and never silently executes locally. Direct commands remain ordinary local execution. This specification owns the client CLI, configuration, synchronization, command lifecycle, diagnostics, and client-side records; the worker baseline and shared installation store are governed by [SPEC-8T82](rexec-worker-lxc.md).

## 2. Scope

### 2.1 In Scope

- Git-root discovery and mandatory root configuration validation.
- Explicit remote execution over system OpenSSH and rsync.
- Stable workspace identity, delta synchronization, remote working-directory preservation, command streaming, signal handling, and artifact retrieval.
- Exact tool declarations using a validated subset of pinned mise semantics.
- Client orchestration of worker baseline checks, tool convergence, Debian package setup, and project-readiness diagnostics.
- Management, help, logging, cleanup, and hard-cut migration surfaces.

### 2.2 Out of Scope (Non-Goals — never)

| ID | Non-Goal | Reason |
| --- | --- | --- |
| NG-001 | Intercept or redirect commands that were not invoked through `rexec`. | Direct commands must remain predictably local. |
| NG-002 | Act as a general task runner or execute repository-authored bootstrap remedies. | Tool acquisition and command execution require bounded, typed contracts. |
| NG-003 | Make the remote mirror authoritative or synchronize it bidirectionally. | The saved local checkout is the sole source authority. |
| NG-004 | Require commit, push, or remote checkout before execution. | Dirty and untracked saved files are first-class inputs. |
| NG-005 | Synthesize or synchronize remote Git metadata as part of this release. | Git object and worktree semantics require an independent design. |
| NG-006 | Provide runner-grade isolation, multi-worker scheduling, or CI replacement. | The target is one trusted interactive worker. |

### 2.3 Won't Have in v1 (deferred — not never)

| ID | Deferred Capability | Why Deferred | Revisit When |
| --- | --- | --- | --- |
| WH-001 | Remote Git objects, references, and history. | Correct authority and worktree semantics are unresolved. | A separately approved Git-context design exists. |
| WH-002 | Automatic project dependency bootstrap. | Display-only remedies close false readiness without creating a task engine. | A separately approved bootstrap design exists. |
| WH-003 | OCI execution for system-library conflicts. | No repository has demonstrated the need. | A real project cannot run against the maintained LXC baseline. |
| WH-004 | Multiple workers or automatic cost-based routing. | The current use case has one dedicated worker. | Measured queueing or availability requires scheduling. |

### 2.4 Boundaries

| Boundary | Description |
| --- | --- |
| System owns | CLI behavior, `.rexec.toml` schema, local validation, workspace identity, synchronization orchestration, command lifecycle, artifact pull, diagnostics, and client records. |
| System depends on | Git root discovery, system `ssh` and `rsync`, OpenSSH alias configuration, and the worker contract in SPEC-8T82. |
| System does not own | Repository contents, SSH endpoint details beyond the alias, project dependency managers, remote Git metadata, or the Proxmox/LXC lifecycle. |

## 3. Context

### 3.1 Current State

Released `rexec` v0.1.3 is a compiled Go CLI with twelve internal packages. It supports SSH/rsync execution, local fallback, optional user and repository configuration, Fedora and Debian package setup, CPU-aware command rewriting, explicit artifact pulls, cleanup, diagnostics, and correlated history. The live target is the Debian 13 `rexec` worker. This behavior remains deployed until the hard-cut release is installed.

### 3.2 Target State

The hard-cut release, expected to be v0.2.0, removes local execution and layered configuration from `rexec`. A valid root `.rexec.toml` completely declares repository remote intent. The CLI validates and converges the worker environment before synchronizing and starting the requested command, while retaining the proven v0.1 synchronization, streaming, safety, and observability behavior that is not explicitly replaced here.

### 3.3 Assumptions

| ID | Assumption | Impact if False |
| --- | --- | --- |
| A-001 | Exact declared versions are sufficient to prevent the observed repository tool conflicts. | Stronger artifact locking would need a separate revision. |
| A-002 | The controlled repository fleet can migrate configuration and binary versions in one maintenance window. | A compatibility window would require owner approval and new requirements. |
| A-003 | Direct command execution is an adequate local path. | A future local execution feature would require an explicit new contract. |

### 3.4 Constraints

| ID | Constraint | Source |
| --- | --- | --- |
| C-001 | Invocation must start inside a Git worktree and find one regular `.rexec.toml` at its root. | Approved design and user decision. |
| C-002 | There is no user-level rexec configuration and no local fallback. | Approved hard-cut design. |
| C-003 | The local saved filesystem is authoritative; remote state is disposable. | Existing specification decision D1/D4, retained. |
| C-004 | Transport remains system OpenSSH plus rsync. | Existing implementation and approved boundary. |
| C-005 | Configuration cannot contain arbitrary installer or bootstrap scripts. | Approved acquisition boundary. |
| C-006 | The module and Go toolchain declared by `go.mod` govern implementation. | Repository instructions. |

## 4. Goals

| ID | Goal | Success Signal | Achieved By |
| --- | --- | --- | --- |
| G-001 | Make every explicit invocation remote and environment-deterministic. | A valid invocation either starts remotely under the declared environment or fails before command start. | FR-001, FR-005, FR-006, NFR-002 |
| G-002 | Support common and niche exact-version tools without a rexec-owned catalog. | Backend-qualified declarations converge and activate through the pinned worker mise contract. | FR-004, IR-002, IR-003 |
| G-003 | Preserve authoritative local work and observable remote execution. | Dirty/untracked files, deletions, cwd, streams, status, and explicit pulls behave as specified. | FR-007 through FR-013 |
| G-004 | Make readiness and limitations truthful. | Checks distinguish tools, project dependencies, and absent Git context. | FR-014 through FR-017 |

> §5 is omitted at the Standard profile because the single-user tool has no additional stakeholder roles.

## 6. Glossary

| Term | Definition | Notes / Not to be confused with |
| --- | --- | --- |
| Command start | The point at which the user's requested process may have begun on the worker. | Baseline checks, convergence, and synchronization are pre-command phases. |
| Exact tool declaration | A backend-qualified tool identity plus one immutable version and required verification metadata. | Floating channels and ranges are invalid. |
| Project requirement | A workspace-relative path whose presence indicates project dependencies are ready. | Its remedy is display-only text, never executable configuration. |
| Root configuration | The regular `.rexec.toml` found at the discovered Git root. | No parent, user, or implicit configuration participates. |
| Workspace | The worker-side mirror and mutable project state derived from stable local repository identity. | It excludes Git metadata and shared immutable tool installations. |

## 7. Requirements

### 7.1 Functional Requirements

| ID | Requirement | Rationale | Acceptance Criteria | Priority |
| --- | --- | --- | --- | --- |
| FR-001 | The system shall reject invocation outside a Git worktree, with no requested command started. | Repository identity and root configuration are mandatory. | An invocation from a non-worktree returns a classified client error without SSH command execution. | Must |
| FR-002 | The system shall require `.rexec.toml` to be a regular file at the discovered Git root. | Repository intent must be explicit and local to the authority boundary. | Missing, parent-only, user-only, or symlinked configuration is rejected; dirty or untracked regular configuration is accepted. | Must |
| FR-003 | The system shall validate the declared schema and reject unsupported versions, unknown unsafe structure, floating tool versions, incomplete tool metadata, escaping project paths, and invalid sync or pull paths before remote mutation. | Invalid intent must fail closed. | Table-driven tests cover each rejected class and prove that no setup or command phase starts. | Must |
| FR-004 | The system shall resolve each backend-qualified `[tools]` declaration to one exact environment request, including required ecosystem runtime dependencies. | Niche tools need deterministic, conflict-free selection. | Core, Aqua, GitHub, Cargo, npm, pipx, Go, gem, and HTTP examples either resolve deterministically or return a declaration-specific validation error. | Must |
| FR-005 | The system shall validate the worker baseline and compatible pinned mise contract, then converge the complete declared tool set before synchronization and command start. | Every command needs one validated environment. | A cold invocation installs and validates all missing tools; a warm invocation performs no shared-store mutation. | Must |
| FR-006 | The system shall never execute the requested command locally or automatically retry it after a remote failure. | Execution location and side effects must be unambiguous. | Offline, convergence, sync, command, transport, and pull tests show zero local command starts. | Must |
| FR-007 | The system shall derive a stable remote workspace identity from the repository and local source-host identity without exposing an unsafe path. | Mirrors must be reusable and collision-resistant. | Equivalent invocations map to the same contained path; distinct authorities do not collide in tested cases. | Must |
| FR-008 | The system shall synchronize saved tracked, modified, and untracked source content as a stable delta while excluding `.git` and mandatory local/platform-specific state. | The remote command must see the current saved worktree without treating Git as transport. | Dirty-file, untracked-file, deletion, exclusion, and unstable-tree tests match the final remote mirror. | Must |
| FR-009 | The system shall preserve the caller's repository-relative working directory on the worker. | Subdirectory commands must retain their context. | A nested invocation observes the equivalent remote directory. | Must |
| FR-010 | The system shall stream remote standard output and error, forward supported cancellation signals, and return the requested command's exit status when representable and unreserved. | Interactive callers need transparent process behavior. | Integration tests cover interleaved output, non-zero status, and cancellation. | Must |
| FR-011 | The system shall classify transport loss after possible command start as completion unknown and shall not pull artifacts or rerun the command. | Duplicate side effects and misleading artifacts must be prevented. | A killed SSH transport yields the reserved completion-unknown outcome and one correlated diagnostic. | Must |
| FR-012 | The system shall pull only explicitly requested workspace-relative artifacts after a completed remote command. | Remote state is cache unless deliberately retrieved. | Valid files/directories are copied; traversal, reserved roots, and symlink escapes are rejected. | Must |
| FR-013 | The system shall preserve the remote command's failure status when artifact retrieval also fails and shall use a distinct client status when only retrieval fails. | The primary failure must not be hidden. | Combined and pull-only failure tests assert status and diagnostics. | Must |
| FR-014 | The system shall report missing `[project.requirements]` paths in `doctor` and `setup --check`, displaying the configured remedy without parsing or executing it. | Tool readiness must not imply project dependency readiness. | Missing and present paths produce truthful read-only results; remedy bytes never reach a shell. | Must |
| FR-015 | The system shall state in help and doctor that remote Git metadata is absent and shall warn on a direct Git command without blocking context-free Git invocations. | Known Git limitations must be visible. | Help/doctor assertions and direct `git --version` execution demonstrate the boundary. | Must |
| FR-016 | The system shall provide `config init`, `config show`, `setup`, `setup --check`, `setup --upgrade`, `doctor`, `sync`, `path`, and workspace-scoped `clean` operations under the target contract. | Users need explicit lifecycle and diagnostic controls. | CLI contract tests cover help, arguments, mutation boundaries, and effective output. | Must |
| FR-017 | The system shall report which declared project dependency roots cleanup will require the user to recreate. | Cleanup consequences must be known before mutation. | Dry diagnostic output identifies affected roots and remedies; cleanup never executes remedies. | Must |
| FR-018 | The system shall expose the detected worker logical CPU count as `REXEC_JOBS` and narrowly add supported concurrency flags only when the caller supplied no equivalent setting. | Remote compute should be usable without overriding caller intent. | Make, CMake, pytest, Go, Cargo, explicit-flag, and unknown-command tests cover the policy. | Must |

### 7.2 Non-Functional Requirements

| ID | Category | Requirement | Measurement / Acceptance Criteria | Priority |
| --- | --- | --- | --- | --- |
| NFR-001 | Integrity | The system shall use argument-safe process invocation and validated contained paths at every SSH, rsync, pull, cleanup, and tool declaration boundary. | Unit and integration tests cover hostile arguments, newlines, traversal, symlink escape, and shell metacharacters. | Must |
| NFR-002 | Reliability | The system shall maintain a strict pre-command/possible-start/completed phase boundary for every outcome. | Every fault-injection case maps to one phase and never duplicates command execution. | Must |
| NFR-003 | Concurrency | The system shall prevent overlapping synchronization or command operations from corrupting one workspace while allowing independent workspaces and warm tool activations to proceed concurrently. | Race-enabled tests and concurrent integration cases pass without mirror or record corruption. | Must |
| NFR-004 | Observability | The system shall create correlated phase history and append-only diagnostics without recording secret values or environment contents. | Success, configuration, sync, transport, command, and pull cases produce bounded correlated records; redaction tests pass. | Must |
| NFR-005 | Portability | The client shall run on supported Linux and macOS architectures while targeting a POSIX/Linux worker. | Release builds and smoke tests cover the supported artifact matrix. | Should |
| NFR-006 | Performance | A warm invocation shall perform delta synchronization and shall not reinstall already validated exact tools. | Repeated integration runs show no tool-store mutation and only changed source transfers. | Must |

### 7.3 Interface Requirements

| ID | Interface | Requirement | Contract / Format | Acceptance Criteria |
| --- | --- | --- | --- | --- |
| IR-001 | CLI execution | The system shall accept `rexec -- command [args...]` and `rexec --shell expression`; `--local`, `--remote-only`, and automatic fallback controls shall not exist. | POSIX argv for direct mode; one explicit shell expression for shell mode. | Generated help, parser tests, and command integration agree. |
| IR-002 | Root configuration | The system shall accept one schema-versioned TOML file containing `[remote]`, `[tools]`, `[provision.debian]`, `[project.requirements]`, environment, sync, logging, and execution declarations. | `.rexec.toml`, schema `1`; unspecified operational values use schema-compatible compiled defaults shown by `config show`. | Valid fixtures round-trip to effective configuration; unsupported or duplicate authority is rejected. |
| IR-003 | Tool declarations | The system shall accept backend-qualified mise identifiers with exact versions and backend-specific source/integrity fields. | Validated subset of the pinned mise contract; HTTP artifacts require checksum metadata. | Contract fixtures cover each supported backend and invalid floating/incomplete cases. |
| IR-004 | Transport | The system shall call system OpenSSH using the configured alias and rsync over SSH without interpreting SSH endpoint details itself. | SSH alias is the only rexec-owned destination field. | Fake-process tests assert argv; live smoke proves alias resolution. |
| IR-005 | Process result | The system shall stream bytes and reserve documented client exit statuses that do not collide with pass-through command outcomes. | CLI exit-code table and diagnostic reason taxonomy are authoritative release documentation. | Tests cover every reserved class and representative pass-through statuses. |

### 7.4 Data Requirements

| ID | Data Entity | Requirement | Validation Rules | Ownership |
| --- | --- | --- | --- | --- |
| DR-001 | Effective configuration | The system shall derive it solely from root `.rexec.toml` and compiled schema defaults. | No home-directory file, environment override, or parent file may contribute persistent configuration. | Rexec client. |
| DR-002 | Workspace mirror | The system shall treat it as disposable execution state and delete only within its validated remote workspace root. | Stable identity, mandatory excludes, containment, and lock ownership apply. | Worker workspace; local checkout remains authoritative. |
| DR-003 | Execution records | The system shall retain bounded `history.jsonl` and append-only correlated `diagnostics.log` under the repository-local rexec state directory. | Records have schema/version, execution identity, phase, outcome, timing, and redaction rules. | Rexec client. |
| DR-004 | Tool receipt | The client shall request and validate the worker receipt for each exact tool identity before activation. | Identity covers backend, name, exact version, platform, source options, and verification metadata. | Worker contract in SPEC-8T82. |

## 8. Architecture and Design

### 8.1 Architecture Summary

The compiled Go client discovers and validates the local repository, produces an effective configuration, and orchestrates existing package boundaries for locking, synchronization, remote execution, provisioning, logging, and artifact safety. It communicates with an agentless worker through ordinary SSH and rsync. Mise remains a pinned worker dependency whose supported declarative subset is exposed intentionally in `.rexec.toml`; rexec validates declarations and controls lifecycle ordering but does not recreate mise's backend API.

The local repository and client records are authoritative. The worker mirror, dependency state, and shared tool store are execution assets. The client must complete repository validation, worker baseline checks, and tool convergence before source synchronization and command start.

### 8.2 Architecture Views

```mermaid
flowchart LR
    Caller[Shell, editor, or coding agent] --> CLI[rexec Go CLI]
    CLI --> Config[Root .rexec.toml]
    CLI --> Records[Local history and diagnostics]
    CLI --> SSH[System SSH and rsync]
    SSH --> Worker[Worker contract SPEC-8T82]
    Worker --> Workspace[Repository workspace]
    Worker --> Tools[Shared exact tool store]
```

### 8.3 Design Decisions

| ID | Decision | Rationale | Alternatives Considered | ADR |
| --- | --- | --- | --- | --- |
| D-001 | Require one root `.rexec.toml` and no user configuration. | Repository intent is explicit, portable, and reviewable. | Optional/layered configuration retained ambiguity and drift. | None |
| D-002 | Make every rexec invocation remote-only. | An explicit invocation has one execution location. | Transparent local fallback obscured environment and side effects. | None |
| D-003 | Embed a validated subset of pinned mise semantics. | It covers niche tools without a rexec-owned catalog or second config. | Separate `mise.toml` and rexec-owned acquisition were rejected. | None |
| D-004 | Converge all declared tools before each command. | One repository environment is simpler and deterministic. | Command-specific profiles were not approved. | None |
| D-005 | Keep project remedies and Git-context handling diagnostic-only. | Readiness becomes truthful without task or Git synchronization scope. | Automatic bootstrap and Git mirroring were deferred. | None |
| D-006 | Use a coordinated hard cut. | The controlled pre-1.0 fleet does not justify permanent dual semantics. | A legacy parser would create ambiguous guarantees and a second breaking event. | None |

### 8.5 Design Constraints

- The requested command cannot start before configuration, worker baseline, complete tool convergence, and source synchronization succeed.
- No failure path may execute the requested command locally.
- Direct argv mode must not pass through a local shell; shell behavior exists only behind `--shell`.
- Unknown commands receive `REXEC_JOBS` but no speculative argv rewriting.
- Cleanup and pull operations must remain contained within validated workspace-owned paths.
- Legacy config, probe-only tools, and fallback semantics must not be accepted by the target parser.

## 9. Data Model

The configuration model is schema-versioned TOML. Schema `1` contains a required integer `schema`, required `[remote].host`, optional bounded operational sections, a `[tools]` map keyed by backend-qualified identity, a Debian package list, and a map of workspace-relative project requirement paths to display-only remedy records. Unknown fields are rejected where accepting them could conceal misspelled intent.

Execution history uses versioned JSON Lines records keyed by an execution correlation identifier. Diagnostics are append-only text records carrying the same identifier. The exact serialized fields remain governed by the CLI documentation and tests, but both records must preserve phase, outcome/reason, and timings without environment or secret contents.

The worker tool receipt is read through the SPEC-8T82 interface and is not duplicated as client-owned storage.

## 10. Behavior and Workflows

### 10.1 Primary Workflow

```mermaid
sequenceDiagram
    actor Caller
    participant Rexec
    participant Worker
    Caller->>Rexec: rexec -- command
    Rexec->>Rexec: discover Git root and validate .rexec.toml
    Rexec->>Worker: verify baseline and converge tools
    Worker-->>Rexec: validated environment
    Rexec->>Worker: lock and synchronize workspace
    Rexec->>Worker: execute under declared environment
    Worker-->>Caller: streamed stdout and stderr
    Worker-->>Rexec: completion status
    Rexec->>Worker: pull explicit artifacts
    Rexec-->>Caller: final classified status
```

### 10.2 Alternate Workflows

| ID | Trigger | Behavior | Expected Result |
| --- | --- | --- | --- |
| AW-001 | `rexec setup` | Converge declared Debian packages and prewarm every declared exact tool without running a project command. | Worker satisfies declared baseline and tool state. |
| AW-002 | `rexec setup --check` or `doctor` | Perform applicable checks without installing, upgrading, cleaning, or executing remedies. | Drift and limitations are reported truthfully. |
| AW-003 | `rexec sync` | Validate and converge prerequisites, then synchronize without a requested command. | Workspace mirror reaches a stable snapshot. |
| AW-004 | `rexec clean` variants | Remove only selected workspace-owned state after reporting recreation impact. | Shared tool installations remain intact. |

### 10.3 Edge Cases

| ID | Edge Case | Expected Behavior |
| --- | --- | --- |
| EC-001 | Source changes during synchronization. | Retry bounded convergence; if no stable snapshot is reached, fail before command start. |
| EC-002 | The same exact tool is declared by concurrent workspaces. | One cold install may occur; waiters validate and reuse the completed receipt. |
| EC-003 | The remote command exits with a reserved client status. | Map or report it according to the documented non-colliding status contract. |
| EC-004 | Transport disappears after possible command start. | Report completion unknown, do not pull, and do not retry locally or remotely. |
| EC-005 | A direct Git invocation is context-free. | Emit the contextual warning but permit the command. |

### 10.4 State Transitions

```mermaid
stateDiagram-v2
    [*] --> Validating
    Validating --> Converging : config valid
    Converging --> Syncing : baseline and tools valid
    Syncing --> Running : stable snapshot
    Running --> Pulling : command completed
    Running --> Unknown : transport lost
    Pulling --> Completed : pulls completed or classified
    Validating --> Failed : validation error
    Converging --> Failed : convergence error
    Syncing --> Failed : sync error
    Unknown --> [*]
    Failed --> [*]
    Completed --> [*]
```

## 11. UI Pages / API Endpoints

Not applicable: `rexec` exposes a CLI and repository file interface, fully specified in §7.3, rather than a UI or network API.

## 12. Error Handling and Recovery

### 12.1 Expected Failures

| ID | Failure Mode | User/System Behavior | Logging / Observability | Recovery |
| --- | --- | --- | --- | --- |
| ERR-001 | Repository or config invalid | Fail before contacting or mutating the worker. | Classified diagnostic with field/path context. | Correct repository/config and retry. |
| ERR-002 | Worker unavailable or baseline incompatible | Fail remote-only before command start. | SSH/baseline phase and reason recorded. | Restore worker access/baseline and retry. |
| ERR-003 | Tool acquisition or validation fails | Name the declaration and fail before sync/command. | Convergence phase and backend-safe diagnostic recorded. | Correct declaration or upstream availability, then retry idempotently. |
| ERR-004 | Synchronization cannot converge | Fail before command start. | Attempts and final sync class recorded. | Quiesce source changes or fix transport and retry. |
| ERR-005 | Remote command returns non-zero | Stream output and return its representable status. | Completed command phase recorded. | Caller owns command remediation. |
| ERR-006 | Transport loss after possible start | Return completion unknown; do not pull or rerun. | Correlated transport-loss diagnostic. | Inspect worker state before manual retry. |
| ERR-007 | Artifact pull fails after command success | Return the reserved pull-failure status. | Pull path and safe failure class recorded. | Correct destination/source and retry the appropriate operation. |

### 12.2 Retry and Idempotency

Repository snapshot convergence and interrupted pre-command tool convergence may retry within documented bounds. Configuration errors, command failures, and completion-unknown outcomes are never automatically retried. Workspace identity and immutable tool receipts make repeated pre-command operations idempotent; the user command has no assumed idempotency.

### 12.3 Rollback / Recovery

The coordinated migration preserves the prior binary and the prior bytes of each repository configuration until validation completes. Rollback restores those together; mixing a target binary with legacy configuration, or a legacy binary with target configuration, is unsupported. Worker mirror and cache corruption is recovered by contained deletion and reconstruction from the local checkout and declared environment.

## 13. Security and Privacy

### 13.1 Authentication

Authentication is delegated to system OpenSSH configuration and its existing key/agent mechanisms. Rexec stores only the configured SSH alias.

### 13.2 Authorization

| Actor / Role | Allowed Actions | Denied Actions |
| --- | --- | --- |
| Local user or their coding agent | Execute declared repository commands and explicit management operations on the trusted worker. | Implicit local fallback, paths outside validated roots, and undeclared installer scripts. |
| Rexec client | Orchestrate SSH/rsync, typed convergence, workspace mutation, and explicit pulls. | Manage SSH credentials, synthesize Git state, or execute display-only remedies. |

### 13.3 Secrets

No secret values are part of `.rexec.toml`. SSH credentials remain owned by OpenSSH. Repository files marked by mandatory or configured exclusions must not be synchronized, and logs must not capture environment contents or command output by default.

### 13.4 Sensitive Data

| Data | Classification | Storage | Transmission | Retention |
| --- | --- | --- | --- | --- |
| Repository source | Internal | Local checkout and disposable worker mirror | SSH/rsync | Worker workspace until explicit cleanup. |
| Execution metadata | Internal | Repository-local rexec records | Not transmitted except through normal repository handling | Bounded history; append-only diagnostics per configured policy. |

### 13.5 Threats and Mitigations

| Threat | Impact | Mitigation |
| --- | --- | --- |
| Shell or argument injection | Unintended remote commands | Direct argv quoting, explicit shell mode, typed declarations, and no remedy execution. |
| Path traversal or symlink escape | Read/write/delete outside owned roots | Canonical containment validation at every path boundary. |
| Duplicate execution after transport loss | Repeated side effects | Completion-unknown classification and no automatic retry/fallback. |
| Secret synchronization or logging | Credential disclosure | Mandatory exclusions, configured excludes, and metadata-only records. |

### 13.6 Hardening Checklist

- [x] Web cookies, CSRF, CORS, webhooks, and identity headers are not applicable because there is no web surface.
- [x] Sensitive values are prohibited from configuration examples and execution records.
- [x] CI/CD credentials remain outside rexec configuration and output.
- [x] Network access and worker account authorization are delegated to the worker and OpenSSH contract.
- [x] The client performs no root operation directly; explicit worker setup may invoke its approved package provider.

## 17. Testing and Acceptance

### 17.1 Definition of Done

- [ ] All Must requirements have passing automated or live verification.
- [ ] The v0.1 behavior intentionally retained by this specification has regression coverage.
- [ ] The hard-cut parser rejects legacy configuration and flags.
- [ ] CLI help, usage documentation, generated examples, and adopting repository configs match the released schema.
- [ ] SPEC-8T82 acceptance is complete for the worker baseline used by live tests.
- [ ] The Deviations Log contains no unapproved release-blocking entry.

### 17.2 Test Strategy

| Layer | Scope | Required Coverage | Required? |
| --- | --- | --- | --- |
| Unit/domain | Config, path safety, workspace identity, status mapping, parallel policy | Valid, invalid, hostile, and boundary cases | Yes |
| Adapter | SSH, rsync, mise command construction, package provider | Exact argv, output classification, cancellation, and malformed responses | Yes |
| Contract | CLI help, TOML fixtures, history records, worker receipts | Schema and compatibility snapshots reviewed intentionally | Yes |
| End-to-end | Dirty-tree remote execution on the reference worker | Warm/cold success plus offline, convergence, transport-loss, and pull failures | Yes |
| Security | Quoting, containment, redaction, remedy non-execution | Critical misuse cases | Yes |
| Regression | Legacy criteria 01 through 35 dispositions below | Every retained or replaced criterion has explicit evidence | Yes |

### 17.3 Requirement-to-Test Traceability

| Requirement ID | Test / Verification Method | Status |
| --- | --- | --- |
| FR-001 through FR-006 | Config/parser and lifecycle integration suites | Not Started |
| FR-007 through FR-013 | Existing workspace, sync, remote, pull, and live E2E suites revised for target semantics | Not Started |
| FR-014 through FR-018 | Doctor/setup/help/cleanup/parallel contract suites | Not Started |
| NFR-001 through NFR-006 | Race-enabled Go gate, fault injection, release builds, and live warm-run evidence | Not Started |
| IR-001 through IR-005 | CLI/config/transport contract fixtures and generated documentation comparison | Not Started |
| DR-001 through DR-004 | Config, logging, workspace, and worker receipt schema tests | Not Started |

Legacy acceptance criteria are retained as traceable historical identifiers. “Replaced” means the approved target deliberately changes the old expectation.

| Legacy Criterion | Target Disposition |
| --- | --- |
| 01–04 | Dirty/untracked input, deletion propagation, Git exclusion, and working-directory preservation are retained by FR-008 and FR-009. |
| 05–06 | Exit status and output streaming are retained by FR-010 and FR-013. |
| 07–10 | Cache persistence, incremental synchronization, bounded cleanup, and workspace serialization are retained across FR-007, FR-008, NFR-003, and SPEC-8T82. |
| 11 | Local fallback is replaced: worker unavailability now fails before command start. |
| 12 | The optional remote-only policy is replaced: remote-only is the sole rexec policy. |
| 13–18 | Completion uncertainty, artifact pull, exclusions, stable snapshots, unstable-tree failure, and no retry after command failure are retained by FR-008 and FR-011 through FR-013. |
| 19–22 | CPU detection and caller-authoritative tuning are retained by FR-018. |
| 23 | The local-fallback rewrite criterion is superseded because rexec has no local execution path. |
| 30 | Self-sufficient help is retained by FR-015 and FR-016. |
| 31 | Scaffolding is replaced by mandatory root-only `config init` and effective `config show`. |
| 34 | Correlated best-effort execution records are retained by NFR-004 and DR-003. |

## 18. Deployment and Operations

### 18.1 Runtime Environment

| Item              | Value                                                  |
| ----------------- | ------------------------------------------------------ |
| Runtime           | Compiled Go CLI using the module/toolchain in `go.mod` |
| Client platforms  | Supported Linux and macOS release architectures        |
| Worker platform   | POSIX/Linux worker satisfying SPEC-8T82                |
| External programs | System `git`, `ssh`, and `rsync`                       |
| Datastore         | Filesystem only                                        |
| Scheduling        | None; explicit invocation                              |

No resident rexec client or worker service is introduced.

### 18.2 Configuration

| Setting | Required? | Default | Description |
| --- | --- | --- | --- |
| `schema` | Yes | None | Root configuration schema version; target initial value is `1`. |
| `remote.host` | Yes | None | OpenSSH alias. |
| `tools` | No | Empty | Complete exact tool environment requested for every invocation. |
| `provision.debian.packages` | No | Empty | Explicit system packages managed only by setup operations. |
| `project.requirements` | No | Empty | Workspace-relative readiness paths with display-only remedies. |
| Operational sections | No | Schema defaults | Environment, synchronization, logging, and execution controls exposed by `config show`. |

### 18.3 Deployment Flow

1. Implement and validate both specifications against a candidate worker baseline.
2. Provision the pinned mise baseline and validate worker health.
3. Convert every adopting repository to schema `1` and preserve prior config bytes for rollback.
4. Build and verify the candidate binary with repository Go gates and release artifacts.
5. Run cold, warm, failure, cleanup, and rollback tests on the reference worker.
6. Install the candidate binary only after all controlled repositories validate.
7. Roll back binary and repository configurations together if acceptance fails.

### 18.5 Observability

Each invocation records a correlation identifier, mode/subcommand, repository identity, remote alias, phase durations, command-start boundary, outcome, and classified reason. Diagnostics report lock waits, convergence work, missing project requirements, storage state, and Git limitations without recording secrets or full environment contents. Operational SLOs are established from measured p50/p95 sync, convergence, and compute phases rather than invented thresholds.

### 18.6 Backup and Disaster Recovery

Not applicable: the client owns no irreplaceable runtime data; local source remains in the repository and client records are diagnostic rather than authoritative.

### 18.7 Documentation Deliverables

- [ ] Update README and CLI usage/help for the hard-cut surface.
- [ ] Publish the schema and every compiled default.
- [ ] Document coordinated migration and rollback.
- [ ] Update worker and operations runbooks for SPEC-8T82.
- [ ] Update maintainer handoff after implementation and deployment.

> §20 is omitted at the Standard profile; release success is defined by §17 acceptance and the measured operational evidence in §18.5.

## 19. Implementation Plan

### MS-0 — Contract and migration foundation

1. Freeze the schema `1` model, exact mise subset, error classes, and coordinated fleet inventory.
2. Add correct-reason failing tests for mandatory root config, removed fallback/flags, and tool declarations.
3. Establish a SPEC-8T82-compatible candidate worker baseline and rollback capture.

### MS-1 — Configuration and lifecycle cutover

1. Replace layered config with root-only schema validation and effective config display.
2. Remove local execution and legacy policy flags.
3. Implement the pre-command phase model and worker compatibility check.

### MS-2 — Tool and readiness orchestration

1. Implement typed exact tool declarations, convergence, receipts, and activation.
2. Add diagnostic project requirements and Git-context warnings.
3. Restrict setup and cleanup to their specified ownership boundaries.

### MS-3 — Retained execution behavior

1. Reconcile synchronization, locking, CPU policy, command execution, artifact pulls, and records with the new lifecycle.
2. Preserve required v0.1 regression behavior and remove obsolete branches.
3. Synchronize help, usage, and config examples.

### MS-4 — Fleet release and rollback proof

1. Validate every adopting repository configuration against the candidate.
2. Run the full local and live worker gates, including cold/warm concurrency and failure injection.
3. Release and install the hard cut, or restore binary/config bytes together on failure.

### MS-5 — Production readiness

Not applicable: release readiness is completed by MS-4; no additional service, backup, or monitoring deployment exists.

### Milestone Summary

| Milestone | Deliverable | Exit Criteria |
| --- | --- | --- |
| MS-0 | Frozen contracts and RED evidence | Schema and worker boundaries are executable and rollback material exists. |
| MS-1 | Remote-only client lifecycle | Legacy surfaces fail and pre-command boundaries pass. |
| MS-2 | Exact environment orchestration | Cold/warm tools and readiness diagnostics pass. |
| MS-3 | Complete CLI behavior | Retained and replacement criteria pass with synchronized docs. |
| MS-4 | Coordinated release | Fleet and live worker acceptance pass; rollback is demonstrated. |

## 21. Open Questions and Decisions

| ID | Question | Current Assumption | Blocking? | Owner | Needed By | Status |
| --- | --- | --- | --- | --- | --- | --- |
| OQ-001 | Which exact mise release is the initial worker compatibility pin? | Select and record one immutable release during MS-0 verification. | No | Owner | MS-0 | Open |
| OQ-002 | Which existing reserved client exit codes map to new configuration and convergence failures? | Reuse existing non-colliding client classes without changing the command-start boundary. | No | Implementer | MS-0 | Open |

## Deviations Log

| ID      | Spec Reference | Deviation               | Reason             | Approved? |
| ------- | -------------- | ----------------------- | ------------------ | --------- |
| DEV-001 | None           | No deviations recorded. | Initial authoring. | Yes       |

## References

### Standards

- ISO/IEC/IEEE 29148:2018 — Requirements engineering.
- IEEE 1016-2009 — Software Design Description.
- ISO/IEC/IEEE 42010:2022 — Architecture description.

### Project References

- [Approved LXC toolchain design](../designs/2026-08-09-lxc-toolchain-environments-design.md)
- [Rexec worker and LXC specification](rexec-worker-lxc.md)
- [Current v0.1.3 usage reference](../usage.md)
- [Deployment state](../handoff/deployed.md)
- [Architecture handoff](../handoff/architecture.md)
