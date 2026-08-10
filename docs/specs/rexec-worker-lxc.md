---
spec_id: SPEC-8T82
title: Rexec Worker and LXC Specification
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
    - https://github.com/L3DigitalNet/remote-execution/issues/4
  repositories:
    - https://github.com/L3DigitalNet/remote-execution
  prior_specs: []
---

# Rexec Worker and LXC Specification

## Revision History

| Version | Date | Author | Change |
| --- | --- | --- | --- |
| 0.1 | 2026-08-09 | Codex | Initial formal worker specification derived from the approved LXC toolchain design and live worker inventory. |

This specification is living until approved. Together with [SPEC-IUFN](rexec-tool.md), it fully supersedes the former single-file remote execution specification.

## 1. Purpose & Background

The dedicated rexec worker must make repository-declared tooling available without global version conflicts or per-invocation cold provisioning. The current Debian LXC already has substantial compute, warm language caches, and many globally installed tools, but the installed versions are not selected by each repository and rebuild procedures can drift.

The target is a long-lived, trusted, multi-version worker. It provides an agentless SSH/rsync baseline, one pinned mise contract, a worker-wide immutable exact-tool store, shared safe download/package caches, workspace-isolated mutable dependency state, and explicit Debian package setup. Missing declared user-space tools install automatically under a worker-wide advisory lock before the client starts a command. The LXC remains warm and disposable from the repository's perspective; it is not an ephemeral job runner, resident scheduler, or source authority.

This specification owns the LXC baseline, shared tool installation transaction, worker storage and health, and operational recovery. The client and repository contract are governed by [SPEC-IUFN](rexec-tool.md).

## 2. Scope

### 2.1 In Scope

- The trusted Debian LXC baseline required by rexec over non-interactive SSH.
- Pinned mise availability and compatibility reporting.
- Shared immutable exact tool installations, receipts, and safe package/download caches.
- One worker-wide advisory lock for cold shared-store mutation.
- Workspace layout and isolation for mutable project dependency state.
- Explicit idempotent Debian package setup/check/upgrade support.
- Worker health, capacity diagnostics, recovery, baseline upgrade, and coordinated rollback.

### 2.2 Out of Scope (Non-Goals — never)

| ID | Non-Goal | Reason |
| --- | --- | --- |
| NG-001 | Provision or destroy an LXC for each invocation. | The trusted environment benefits from persistent tools and caches. |
| NG-002 | Run a resident rexec daemon, queue, or scheduler. | The client can orchestrate ordinary SSH and rsync directly. |
| NG-003 | Provide runner-grade isolation between repositories. | All repositories and executions using this worker are fully trusted. |
| NG-004 | Own repository source or Git history. | The local checkout is authoritative and Git metadata is excluded. |
| NG-005 | Execute arbitrary repository-authored installer or bootstrap scripts. | Shared mutation requires typed and validated acquisition. |
| NG-006 | Guarantee cross-platform artifact equivalence with the local workstation. | The worker is a defined Linux execution environment. |

### 2.3 Won't Have in v1 (deferred — not never)

| ID | Deferred Capability | Why Deferred | Revisit When |
| --- | --- | --- | --- |
| WH-001 | Per-tool install locks. | One lock is simpler and contention is unmeasured. | Cold-install wait measurements show material avoidable contention. |
| WH-002 | Automatic shared-tool garbage collection. | Capacity is ample and premature deletion harms warm reuse. | Measured disk pressure establishes a policy trigger. |
| WH-003 | OCI environments for project-specific system libraries. | No demonstrated conflict requires another isolation layer. | A repository cannot run against the maintained baseline. |
| WH-004 | Artifact mirroring or generated full lock metadata. | Exact versions and backend verification meet the current need. | An upstream disappearance or mutability incident occurs. |
| WH-005 | Stronger VM isolation. | The worker is fully trusted and already an unprivileged LXC. | Trust assumptions or co-tenancy requirements materially change. |

### 2.4 Boundaries

| Boundary | Description |
| --- | --- |
| System owns | LXC baseline, non-interactive command prerequisites, mise pin, shared exact-tool store, receipts, lock, worker workspaces, cache/storage diagnostics, and baseline recovery. |
| System depends on | Proxmox/LXC lifecycle, Debian repositories, supported mise acquisition backends, network reachability, OpenSSH account configuration, and SPEC-IUFN requests. |
| System does not own | Client parsing, repository configuration schema, source selection, command policy, project dependency bootstrap, Git metadata, or Proxmox host-wide scheduling policy. |

## 3. Context

### 3.1 Current State

The reference worker is an unprivileged Proxmox LXC on the reference host. Live inspection on 2026-08-09 found Debian 13, 40 visible logical CPUs, 32 GiB RAM, 2 GiB swap, a 100 GiB ZFS root volume with roughly 5 GiB used, negligible CPU/memory pressure, and no rexec service or daemon. SSH, rsync, Git, compilers, build tools, multiple language runtimes, and user caches are present. Tool versions are global rather than repository-selected. Disk capacity can be expanded.

### 3.2 Target State

The worker remains a long-lived, warm, agentless worker. Its maintained baseline exposes a pinned mise version and stable storage contract. Exact tool versions install automatically into shared immutable identities and validate through receipts. Mutable project dependencies remain under the calling repository's workspace. Debian packages change only through explicit setup operations. Health checks report baseline, tool, lock, workspace, cache, and storage state without automatically pruning assets.

### 3.3 Assumptions

| ID | Assumption | Impact if False |
| --- | --- | --- |
| A-001 | Every repository and user permitted to use the worker is fully trusted. | Isolation, authorization, and potentially VM architecture must be redesigned. |
| A-002 | Exact versions plus backend-native integrity or declared checksums prevent the observed version conflicts. | Stronger artifact mirroring or lock metadata would be required. |
| A-003 | Storage can be expanded before retained exact tools create operational pressure. | An explicit capacity and garbage-collection policy becomes release-blocking. |
| A-004 | One worker-wide cold-install lock has acceptable contention. | The lock design must evolve behind the same convergence contract. |

### 3.4 Constraints

| ID | Constraint | Source |
| --- | --- | --- |
| C-001 | The reference environment is the dedicated unprivileged LXC worker on the identified Proxmox host. | Operations ownership and live inventory. |
| C-002 | The worker is accessed through ordinary OpenSSH and rsync; no rexec daemon is deployed. | Approved design. |
| C-003 | Mise is an explicit pinned dependency and compatibility contract. | Approved design. |
| C-004 | System packages use maintained Debian package operations and are never installed by an ordinary command invocation. | Approved privilege boundary. |
| C-005 | Shared installations are immutable by exact identity; mutable project state is workspace-owned. | Approved cache/isolation decision. |
| C-006 | The local repository remains authoritative and worker state must be reconstructable. | SPEC-IUFN and retained v0.1 architecture. |

## 4. Goals

| ID | Goal | Success Signal | Achieved By |
| --- | --- | --- | --- |
| G-001 | Provide conflict-free repository-selected tools with warm reuse. | Two repositories activate conflicting exact versions without reinstalling or contaminating each other. | FR-004 through FR-009 |
| G-002 | Keep worker mutation correct under concurrency and interruption. | Cold installs serialize, incomplete state never activates, and retries converge idempotently. | FR-006, FR-007, NFR-002 |
| G-003 | Preserve explicit privilege and state ownership boundaries. | Ordinary runs never install Debian packages or mutate another workspace/shared identity. | FR-003, FR-010, NFR-001 |
| G-004 | Make the worker reproducible and diagnosable. | Setup/check, compatibility, storage, and recovery evidence reconstruct the baseline. | FR-001, FR-011 through FR-014 |

> §5 is omitted at the Standard profile because the worker is operated by the same single owner and authorized agents represented at the trust boundary.

## 6. Glossary

| Term | Definition | Notes / Not to be confused with |
| --- | --- | --- |
| Baseline | Maintained OS packages, commands, directories, permissions, and pinned mise release required before repository tool convergence. | It does not contain every repository's selected tool versions. |
| Cold install | Shared-store mutation needed because an exact tool identity is not already valid. | It occurs before command start under the advisory lock. |
| Exact tool identity | Backend, tool name, exact version, platform, source options, and verification metadata considered together. | Name and version alone may be insufficient. |
| Receipt | Validated metadata proving that one exact identity completed installation and post-install verification. | Temporary backend files are not receipts. |
| Warm activation | Read-only selection of already validated exact tools for one command environment. | It may run concurrently across workspaces. |
| Workspace state | Repository-specific mirror, virtual environments, dependency trees, and build output. | It is distinct from shared immutable tools and safe native content-addressed caches. |

## 7. Requirements

### 7.1 Functional Requirements

| ID | Requirement | Rationale | Acceptance Criteria | Priority |
| --- | --- | --- | --- | --- |
| FR-001 | The worker shall expose non-interactive POSIX shell execution, SSH transport, rsync, Git, filesystem utilities, and CPU discovery on the configured account PATH. | The agentless client depends on ordinary commands. | A non-interactive baseline probe verifies every required command and writable owned directory. | Must |
| FR-002 | The worker shall expose one maintained pinned mise release and a machine-readable compatibility result to the client. | Client/backend semantics must not drift silently. | Matching clients pass; absent, changed, or incompatible mise fails before shared mutation or command start. | Must |
| FR-003 | The worker shall permit Debian package mutation only through explicit `setup` or `setup --upgrade`; check and ordinary execution paths shall remain non-privileged and non-mutating for system packages. | Privileged changes require explicit intent. | Audit/fake-provider tests prove which subcommands invoke apt/sudo and that ordinary commands do not. | Must |
| FR-004 | The worker shall support the backend-qualified exact tool types accepted by SPEC-IUFN without executing arbitrary installer scripts. | Common and niche tools need typed acquisition. | Each supported backend completes a controlled fixture install or returns a backend-specific unsupported result. | Must |
| FR-005 | The worker shall verify Aqua and GitHub acquisitions through backend-native integrity behavior and direct HTTP artifacts through declared checksum metadata before activation. | Exact labels alone do not establish artifact integrity. | Tampered or mismatched fixtures never produce a valid receipt or active environment. | Must |
| FR-006 | The worker shall guard all shared exact-tool installation mutation with one worker-wide advisory lock and report visible wait state to the client. | Concurrent cold installs must not corrupt the common store. | Concurrent cold requests serialize shared mutation; warm activation remains concurrent. | Must |
| FR-007 | The worker shall install into temporary/inactive state, perform post-install validation, publish the immutable identity and receipt atomically, and release the advisory lock on normal exit or interruption. | Partial installs must not become selectable. | Fault injection at each stage leaves no active invalid identity; a later retry succeeds idempotently. | Must |
| FR-008 | The worker shall reuse a valid exact tool identity across repositories and shall reject a receipt whose platform, source options, or verification metadata conflicts with the request. | Sharing must not collapse distinct artifacts. | Matching requests reuse bytes; each identity-field mismatch forces distinct convergence or failure. | Must |
| FR-009 | The worker shall activate the complete repository-declared tool set for the requested command without mutating shared installations during a warm path. | Command environments must be complete and fast after first use. | Conflicting repository versions run concurrently with correct executable paths and unchanged shared store. | Must |
| FR-010 | The worker shall isolate mutable project dependency state and build output by SPEC-IUFN workspace identity while allowing safe native content-addressed caches to be shared. | Project environments can conflict even when tools do not. | Python, Node, Go, Rust, and build fixtures show workspace isolation and approved cache reuse. | Must |
| FR-011 | The worker shall expose setup/check operations that idempotently converge or report the baseline, declared Debian packages, exact tools, project requirement paths, and storage state. | Provisioning and diagnostics need one truthful contract. | First setup mutates only declared state; second setup is a no-op; check reports equivalent drift without mutation. | Must |
| FR-012 | The worker shall keep shared exact tools outside workspace cleanup scope and shall not automatically prune tools or caches during ordinary commands. | Warm assets are intentionally retained while capacity is ample. | Every clean variant preserves the shared store; ordinary runs perform no deletion there. | Must |
| FR-013 | The worker shall report total/free storage and sizes for workspaces, exact tools, and material caches. | Capacity decisions and future cleanup triggers require evidence. | Doctor/setup-check output reports each category and handles unavailable metrics explicitly. | Must |
| FR-014 | The worker baseline shall be reconstructable from maintained owning documentation and pinned inputs without relying on undocumented manual version choices. | Rebuilds must not drift. | A recovery rehearsal on a clean compatible LXC reaches the baseline and passes the same health checks. | Must |

### 7.2 Non-Functional Requirements

| ID | Category | Requirement | Measurement / Acceptance Criteria | Priority |
| --- | --- | --- | --- | --- |
| NFR-001 | Isolation | The worker shall preserve ownership and containment between shared immutable identities, shared safe caches, and each workspace's mutable state. | Concurrency, traversal, symlink, and cross-workspace tests cannot mutate another ownership class. | Must |
| NFR-002 | Reliability | Shared tool convergence shall be idempotent across process interruption and shall never expose an invalid receipt as active. | Fault-injection matrix passes at every mutation boundary. | Must |
| NFR-003 | Availability | A warm activation shall not wait on the cold-install lock when it requires no shared mutation. | Concurrent warm/cold test shows warm command preparation proceeds independently. | Must |
| NFR-004 | Capacity | The worker shall report root-volume free space before setup mutation and shall fail safely if an installation cannot complete for lack of space. | Normal and simulated low-space setup cases report capacity; neither performs automatic deletion. | Must |
| NFR-005 | Performance | The worker shall expose all CPUs assigned to the LXC and avoid a hard rexec-specific CPU limit unless the owning infrastructure policy changes. | CPU discovery matches the LXC-visible allocation during acceptance. | Should |
| NFR-006 | Observability | Every setup, convergence, compatibility, lock-wait, and recovery failure shall return a stable safe class plus sufficient declaration/path context for remediation. | Failure fixtures and live checks produce classified, redacted diagnostics. | Must |

### 7.3 Interface Requirements

| ID | Interface | Requirement | Contract / Format | Acceptance Criteria |
| --- | --- | --- | --- | --- |
| IR-001 | SSH account | The worker shall accept configured key-authenticated non-interactive SSH and provide a stable POSIX environment without a rexec daemon. | OpenSSH alias and account are owned outside `.rexec.toml`; stdout/stderr remain command channels. | Live probe passes from each supported client platform. |
| IR-002 | Worker compatibility | The worker shall return baseline schema, platform, mise version, store schema, and capability results in a machine-parseable form. | Versioned rexec worker compatibility record. | Golden contract tests reject missing/unknown required fields and incompatible major/schema values. |
| IR-003 | Convergence request | The worker shall accept the validated exact identities and runtime relationships produced by SPEC-IUFN and return per-declaration status and receipt identity. | Argument-safe data channel selected during implementation; no interpolated shell JSON. | Round-trip fixtures preserve special characters and reject malformed input. |
| IR-004 | Filesystem layout | The worker shall expose stable owned roots for workspaces, shared exact tools, shared safe caches, temporary installs, receipts, and the advisory lock. | Paths are baseline-owned and reported through compatibility/config, not inferred by repositories. | Containment and permissions checks pass after setup and rebuild. |
| IR-005 | Debian packages | The worker shall use non-interactive apt operations with typed package arrays and explicit check/install/upgrade modes. | No arbitrary root command string; package names remain separate argv values. | Provider tests cover missing, installed, upgrade, failure, and idempotency cases. |

### 7.4 Data Requirements

| ID | Data Entity | Requirement | Validation Rules | Ownership |
| --- | --- | --- | --- | --- |
| DR-001 | Exact tool identity | The worker shall key shared installations by backend, canonical tool name, exact version, platform, source options, and verification metadata. | Required fields are normalized; identity changes cannot alias existing bytes. | Worker shared store. |
| DR-002 | Receipt | The worker shall persist versioned validated installation metadata only after successful post-install validation. | Atomic publish, immutable after creation, and exact identity match required for reuse. | Worker shared store. |
| DR-003 | Temporary install | The worker shall treat incomplete backend output as inactive and reclaimable after the owning process ends. | It cannot appear in activation resolution; age/owner diagnostics distinguish active work from residue. | Worker temporary area. |
| DR-004 | Workspace | The worker shall key mutable repository state by the contained identity supplied by SPEC-IUFN. | One workspace cannot escape its root or delete shared storage. | Worker workspace root. |
| DR-005 | Baseline manifest | Owning documentation shall record pinned inputs, expected commands/paths, compatible schema values, and recovery steps without secret values. | Changes are reviewed with implementation and recovery evidence. | Operations/worker documentation. |

## 8. Architecture and Design

### 8.1 Architecture Summary

The worker is one persistent unprivileged LXC with no rexec service. OpenSSH starts ordinary processes requested by the client. A maintained baseline supplies system tools, pinned mise, and owned filesystem roots. Mise backends install exact user-space tools into a shared store through a single advisory-lock transaction. Successful validation atomically publishes an immutable receipt; activation resolves only validated receipts. Repository mirrors and mutable dependencies live in separate workspace roots, while approved content-addressed package caches may be shared.

Proxmox owns the LXC lifecycle and resource allocation. Debian owns system packages. The rexec client owns request validation and command sequencing. The worker contract owns safe realization and reporting of the environment.

### 8.2 Architecture Views

```mermaid
flowchart TB
    Client[SPEC-IUFN rexec client] -->|SSH and rsync| LXC[Dedicated Debian LXC]
    LXC --> Baseline[Baseline and pinned mise]
    Baseline --> Lock[Worker-wide cold-install lock]
    Lock --> Temp[Inactive install area]
    Temp --> Validate[Integrity and post-install validation]
    Validate --> Store[Immutable exact tool store and receipts]
    LXC --> Workspaces[Isolated repository workspaces]
    LXC --> Caches[Approved shared package caches]
    Proxmox[Proxmox host] --> LXC
```

### 8.3 Design Decisions

| ID | Decision | Rationale | Alternatives Considered | ADR |
| --- | --- | --- | --- | --- |
| D-001 | Keep one long-lived trusted LXC. | Persistent tools and caches solve the experience problem with low lifecycle overhead. | Ephemeral LXCs and job containers add cold starts and orchestration without a trust requirement. | None |
| D-002 | Use pinned mise as an explicit worker contract. | Broad typed backends cover niche tools without custom installers. | A rexec-owned catalog duplicates acquisition semantics. | None |
| D-003 | Share immutable exact tools worker-wide. | Identical tools should download once while conflicting versions coexist. | Per-repository/per-run stores waste disk and network. | None |
| D-004 | Serialize shared-store mutation with one advisory lock. | Correctness is more important than unmeasured cold-install concurrency. | Per-tool locking adds ordering and cache complexity. | None |
| D-005 | Keep mutable project state in workspaces and remedies diagnostic-only. | Dependency managers remain authoritative without version collision or hidden bootstrap. | Global project dependencies and arbitrary bootstrap were rejected. | None |
| D-006 | Retain assets until measured pressure. | Capacity is ample and warm reuse is valuable. | Timer-based GC can delete active or useful state. | None |

### 8.5 Design Constraints

- The LXC remains unprivileged and dedicated to trusted rexec work unless a separately approved infrastructure change says otherwise.
- No active exact identity exists without a matching immutable validated receipt.
- Warm activation never requires the shared mutation lock.
- Ordinary command execution cannot install or upgrade Debian packages.
- Workspace cleanup cannot delete shared exact tools or shared baseline state.
- Repository config cannot provide shell installer, root command, worker path, or LXC lifecycle instructions.
- Capacity changes preserve filesystem/layout identity and must not silently trigger garbage collection.

## 9. Data Model

The shared tool store is a filesystem-backed content namespace. Its natural key is the normalized exact tool identity in DR-001. Each completed identity has an immutable versioned receipt containing identity fields, installer/backend version, platform, verification result, and post-install probe result. Receipt publication is atomic with making the installation selectable. Temporary install directories are separate and never searched by activation.

Workspace directories are keyed by the client-provided contained workspace identity and own all mutable repository state. Shared package caches are separate named roots owned by their package managers. The baseline manifest and compatibility record version their schemas independently so a client can reject incompatible behavior rather than infer it.

## 10. Behavior and Workflows

### 10.1 Primary Workflow

```mermaid
sequenceDiagram
    participant Client as SPEC-IUFN client
    participant Worker
    participant Lock as Install lock
    participant Store as Tool store
    Client->>Worker: baseline and exact environment request
    Worker-->>Client: compatibility result
    Worker->>Store: validate requested receipts
    alt all identities warm
        Worker-->>Client: activated environment
    else missing identity
        Worker->>Lock: wait visibly and acquire
        Worker->>Store: recheck, install, verify, publish receipt
        Worker->>Lock: release
        Worker-->>Client: activated environment
    end
    Client->>Worker: synchronize and run command
```

### 10.2 Alternate Workflows

| ID | Trigger | Behavior | Expected Result |
| --- | --- | --- | --- |
| AW-001 | Explicit setup | Converge baseline, declared Debian packages, and all exact tools. | Idempotent ready worker without project command execution. |
| AW-002 | Setup check or doctor | Inspect compatibility, packages, receipts, paths, caches, and capacity without mutation. | Truthful drift report and safe remediation context. |
| AW-003 | Baseline upgrade | Apply pinned baseline changes in a maintenance window, then run compatibility and cold/warm acceptance. | New baseline is accepted or rolled back before fleet cutover. |
| AW-004 | LXC recovery | Recreate a compatible unprivileged LXC, apply maintained baseline inputs, and rebuild cache/workspace state on demand. | Health checks pass; no source restoration from worker is required. |

### 10.3 Edge Cases

| ID | Edge Case | Expected Behavior |
| --- | --- | --- |
| EC-001 | Process dies while holding the advisory lock. | Kernel releases the lock; temporary state remains inactive and a later request retries. |
| EC-002 | Two requests miss the same identity. | The second waits, rechecks after lock acquisition, and reuses the first valid result. |
| EC-003 | Two tools share name/version but differ by source or checksum. | They resolve to distinct identities or fail; they never silently alias. |
| EC-004 | Disk falls below the capacity threshold during install. | Installation fails safely before receipt publication and reports required operator action. |
| EC-005 | An upstream exact artifact disappears. | Existing validated installation remains usable; a new cold install fails without substitution. |
| EC-006 | Cleanup runs during a warm command. | Workspace locking/ownership prevents deletion of active state; shared tools are outside cleanup scope. |

### 10.4 State Transitions

| State | Meaning | Entry Condition | Exit Condition |
| --- | --- | --- | --- |
| Absent | Exact identity has no active receipt. | Initial state or safe removal. | Cold convergence starts. |
| Installing | Inactive temporary state is being created under the lock. | Missing identity after locked recheck. | Validation succeeds or install fails/interruption occurs. |
| Validating | Integrity and post-install checks run against inactive state. | Acquisition completed. | Atomic publish or inactive failure residue. |
| Active | Immutable installation and matching receipt are selectable. | Validation and atomic publication succeeded. | Explicit future maintenance policy removes it while inactive. |
| Residue | Incomplete inactive bytes remain diagnostic/reclaimable. | Failure or interruption. | Later safe cleanup; never activation. |

## 11. UI Pages / API Endpoints

Not applicable: the worker exposes versioned machine-readable command results over SSH, not a UI or network service API.

## 12. Error Handling and Recovery

### 12.1 Expected Failures

| ID | Failure Mode | User/System Behavior | Logging / Observability | Recovery |
| --- | --- | --- | --- | --- |
| ERR-001 | Baseline or mise incompatible | Reject request before mutation. | Report expected and observed safe version/schema facts. | Apply or roll back maintained baseline. |
| ERR-002 | Lock wait or acquisition failure | Wait visibly or fail before mutation according to classified cause. | Report duration and lock class, not other process arguments. | Let owner finish, repair permissions, or retry. |
| ERR-003 | Backend download/integrity failure | Keep state inactive and return declaration-specific failure. | Backend class and safe artifact identity recorded. | Restore upstream access or correct declaration; retry. |
| ERR-004 | Post-install validation failure | Do not publish a receipt or activate bytes. | Probe/result class recorded without secret output. | Correct baseline/declaration and retry. |
| ERR-005 | Debian package failure | Stop explicit setup with provider status; ordinary execution remains unaffected if its baseline is valid. | Package and apt failure class recorded. | Repair repository/network/package declaration and rerun setup. |
| ERR-006 | Capacity exhaustion | Abort mutation before active publication where possible. | Filesystem and ownership category reported. | Expand disk or perform owner-approved measured cleanup. |

### 12.2 Retry and Idempotency

Cold convergence may be retried after interruption, transient download failure, or lock-owner completion. It rechecks for a valid receipt after acquiring the lock. Integrity, declaration, compatibility, and capacity failures do not retry blindly. Debian setup is idempotent and explicit; upgrades occur only through the upgrade mode.

### 12.3 Rollback / Recovery

Baseline upgrades preserve the prior pin, manifest, and restorable LXC configuration before mutation. A failed upgrade restores those inputs and verifies the prior compatibility result. Individual failed tool installs require no rollback because inactive state is never published. Total worker loss is recovered by recreating the LXC baseline; source and Git data are restored from local repositories, while tools, caches, and workspaces rebuild on demand.

## 13. Security and Privacy

### 13.1 Authentication

The worker uses existing key-authenticated OpenSSH access for the dedicated non-root account. No rexec-specific credential or resident authentication service exists.

### 13.2 Authorization

| Actor / Role | Allowed Actions | Denied Actions |
| --- | --- | --- |
| Authorized rexec user/agent | Run repository commands, converge declared user-space tools, and request explicit setup/check/cleanup. | Escape owned roots or submit arbitrary root/installer commands through configuration. |
| Worker account | Own workspaces, exact tools, receipts, caches, and temporary install state. | Modify the Proxmox host or other containers. |
| Explicit setup path | Use approved sudo/package operations for declared Debian packages. | Apply repository-authored shell snippets or run privileged changes during ordinary execution. |

### 13.3 Secrets

SSH credential material remains in OpenSSH-owned locations and is never stored in repository config, receipts, or diagnostics. Package and tool backends may use their intended credential mechanisms, but the baseline manifest stores references only and outputs must redact values.

### 13.4 Sensitive Data

| Data | Classification | Storage | Transmission | Retention |
| --- | --- | --- | --- | --- |
| Repository workspace | Internal | Dedicated LXC filesystem | SSH/rsync | Until workspace cleanup or LXC recovery. |
| Tool receipts and baseline manifest | Internal | Dedicated LXC and owning documentation | SSH diagnostics | While corresponding baseline/tool state exists. |
| Package/download caches | Internal | Dedicated LXC filesystem | Backend protocols | Until owner-approved cleanup. |

### 13.5 Threats and Mitigations

| Threat | Impact | Mitigation |
| --- | --- | --- |
| Concurrent shared-store corruption | Wrong or broken executable activation | Advisory lock, inactive installs, validation, and atomic receipts. |
| Artifact substitution | Untrusted executable | Exact versions and backend-native integrity or declared checksums. |
| Cross-workspace mutation | Repository contamination | Contained workspace ownership and separate shared immutable roots. |
| Privilege expansion through config | Root command execution | Typed Debian packages, explicit setup, and no arbitrary shell installers. |
| LXC compromise affecting co-tenants | Shared-kernel impact | Fully trusted input assumption and unprivileged LXC boundary; revisit VM if trust changes. |

### 13.6 Hardening Checklist

- [x] Web session, CSRF/CORS, webhook, and identity-header controls are not applicable.
- [x] SSH and backend credentials are external references and must not appear in output or source.
- [x] Network exposure and forwarding policy remain owned by the operations baseline, not repository config.
- [x] Ordinary commands and shared stores run as the non-root worker account.
- [x] Privileged Debian mutation is restricted to explicit typed setup operations.

## 17. Testing and Acceptance

### 17.1 Definition of Done

- [ ] All Must requirements and cross-spec interface tests pass.
- [ ] Clean-baseline, cold-install, warm activation, concurrency, interruption, and capacity cases pass on a compatible LXC.
- [ ] Debian setup is live-verified for missing, present, check-only, and upgrade behavior.
- [ ] Recovery from a clean compatible LXC and rollback from a candidate baseline are demonstrated.
- [ ] Owning operations documentation and rexec operator documentation match the deployed baseline.
- [ ] No unapproved release-blocking deviation remains.

### 17.2 Test Strategy

| Layer | Scope | Required Coverage | Required? |
| --- | --- | --- | --- |
| Unit/domain | Identity normalization, receipts, layout, lock state, capacity policy | Boundaries, collisions, malformed state | Yes |
| Adapter | Mise backends, apt provider, filesystem publish, compatibility output | Success, failure, interruption, tamper | Yes |
| Contract | SPEC-IUFN requests and worker results | Schema versions, special characters, incompatibility | Yes |
| End-to-end | Reference LXC cold/warm commands | Conflicting versions, concurrent repos, project isolation | Yes |
| Security | Integrity, containment, privilege boundary, redaction | Critical misuse cases | Yes |
| Operations | Baseline deploy, upgrade, rollback, clean recovery, disk expansion | Reproducible runbook evidence | Yes |

### 17.3 Requirement-to-Test Traceability

| Requirement ID | Test / Verification Method | Status |
| --- | --- | --- |
| FR-001, FR-002 | Non-interactive baseline and compatibility contract tests | Not Started |
| FR-003, FR-011 | Apt fake-provider tests plus live Debian setup/check/upgrade | Not Started |
| FR-004, FR-005 | Supported-backend and tamper/integrity fixtures | Not Started |
| FR-006 through FR-009 | Concurrent cold/warm installation and receipt fault-injection suite | Not Started |
| FR-010, FR-012, FR-013 | Multi-workspace/cache/cleanup/capacity E2E suite | Not Started |
| FR-014 | Clean compatible LXC recovery rehearsal | Not Started |
| NFR-001 through NFR-006 | Containment, interruption, concurrency, capacity, CPU, and diagnostics gates | Not Started |
| IR-001 through IR-005 | Live SSH, compatibility, convergence, layout, and apt contract tests | Not Started |
| DR-001 through DR-005 | Identity/receipt/temp/workspace/manifest schema tests | Not Started |

Legacy acceptance criteria are retained as historical traceability or explicitly adapted by this worker contract.

| Legacy Criterion | Target Disposition |
| --- | --- |
| 07 | Persistent environments are adapted to shared immutable tools/caches plus workspace-isolated mutable dependencies. |
| 24–26 | Fresh-baseline setup, idempotency, and non-mutating check behavior are retained. |
| 27 | Ordinary execution may converge user-space tools but never installs Debian packages. |
| 28 | Repository provisioning is adapted to typed Debian packages and backend-qualified exact tools. |
| 29 | Project dependency isolation is retained with diagnostic project requirement paths. |
| 32 | Debian setup parity is retained; Debian is now the reference platform. |
| 33 | Historical Fedora/dnf5 compatibility remains implementation regression coverage but is outside this LXC contract. |
| 35 | Probe shell safety is replaced by typed tool declarations and argument-safe worker requests; arbitrary probes are absent. |

## 18. Deployment and Operations

### 18.1 Runtime Environment

| Item           | Value                                                         |
| -------------- | ------------------------------------------------------------- |
| Virtualization | Unprivileged Proxmox LXC, reference worker                    |
| OS             | Debian 13 baseline                                            |
| CPU            | 40 LXC-visible logical CPUs at authoring time                 |
| Memory         | 32 GiB RAM and 2 GiB swap at authoring time                   |
| Storage        | Expandable ZFS-backed root volume; 100 GiB at authoring time  |
| Access         | Tailscale/OpenSSH alias `rexec`, ordinary SSH/rsync processes |
| Services       | OpenSSH and Tailscale baseline services; no rexec daemon      |

The exact live allocation is operational configuration, not a repository schema default. Capacity changes must preserve the behavioral requirements above.

### 18.2 Configuration

| Setting | Required? | Default | Description |
| --- | --- | --- | --- |
| Baseline schema | Yes | None | Machine-readable worker compatibility version. |
| Mise release pin | Yes | None | Exact compatible release selected in MS-0. |
| Store schema/roots | Yes | None | Versioned owned layout reported to the client. |
| Cold-install lock | Yes | Wait visibly | One worker-wide advisory mutation lock. |
| Debian packages | Per repository | Empty declaration | Typed packages converged only by explicit setup. |

### 18.3 Deployment Flow

1. Capture current LXC configuration, baseline manifest, and rollback inputs.
2. Select and pin the compatible mise release and store/compatibility schemas.
3. Apply baseline directories, permissions, package prerequisites, and compatibility checks.
4. Exercise cold and warm installs for each supported backend under concurrency and interruption.
5. Validate workspace isolation, explicit Debian setup, capacity reporting, and cleanup boundaries.
6. Run SPEC-IUFN candidate acceptance before coordinated fleet cutover.
7. On failure, restore prior baseline inputs and verify the prior binary/config combination.

### 18.5 Observability

The worker returns versioned compatibility facts, per-declaration convergence status, lock-wait duration, validation outcome, storage category sizes, filesystem free space, and baseline drift. Existing Proxmox resource metrics and pressure signals remain the infrastructure evidence source. No daemon, queue metric, or new resident telemetry service is required.

### 18.6 Backup and Disaster Recovery

The worker owns no authoritative source or Git data, so tool stores, caches, and workspaces do not require backup. Recovery uses the maintained LXC configuration and baseline manifest, then reconstructs tools and workspaces from repository declarations and local source. The owning infrastructure documentation governs host/LXC backup decisions; this release must demonstrate rebuild and compatibility rather than promise a new backup service.

### 18.7 Documentation Deliverables

- [ ] Update the owning operations LXC document with baseline pin, layout, compatibility, recovery, upgrade, and rollback procedures.
- [ ] Update rexec usage/config documentation with supported backends and diagnostics.
- [ ] Record the deployed baseline and release in maintainer handoff.
- [ ] Keep credential references only; do not copy values into either repository.

> §20 is omitted at the Standard profile; release success is defined by §17 acceptance and the live operational evidence in §18.5.

## 19. Implementation Plan

### MS-0 — Baseline contract

1. Select the exact mise release, compatibility schema, tool-store schema, and maintained filesystem layout.
2. Capture current LXC/rollback state and add correct-reason failing contract tests.
3. Define the machine-readable baseline and convergence request/response without unsafe shell interpolation.

### MS-1 — Shared exact tool transaction

1. Implement identity normalization, temporary installs, validation, atomic receipts, and warm activation.
2. Implement the worker-wide advisory lock and interruption-safe retry.
3. Cover supported backends and integrity behavior.

### MS-2 — Workspace and provisioning boundaries

1. Enforce workspace/shared-store/cache ownership and cleanup containment.
2. Reconcile Debian package setup/check/upgrade with the new baseline.
3. Add project requirement and storage diagnostics used by SPEC-IUFN.

### MS-3 — Operations and recovery

1. Make baseline application and compatibility checks reproducible in owning documentation.
2. Prove baseline upgrade rollback and clean-LXC recovery.
3. Validate disk expansion without path or identity changes if the initial allocation is adjusted.

### MS-4 — Integrated fleet acceptance

1. Run cross-spec cold/warm, conflicting-version, failure, and concurrency acceptance.
2. Confirm every adopting repository validates before client installation.
3. Complete coordinated cutover or restore prior baseline, binary, and config bytes.

### MS-5 — Production readiness

Not applicable: integrated fleet acceptance in MS-4 includes the required operational readiness; no resident service is introduced.

### Milestone Summary

| Milestone | Deliverable | Exit Criteria |
| --- | --- | --- |
| MS-0 | Frozen worker contract | Pinned baseline, schemas, rollback inputs, and RED tests exist. |
| MS-1 | Correct shared tool store | Cold/warm, integrity, concurrency, and interruption tests pass. |
| MS-2 | Ownership-safe worker | Workspace, cache, package, cleanup, and diagnostics tests pass. |
| MS-3 | Reproducible operations | Upgrade rollback and clean recovery are demonstrated. |
| MS-4 | Accepted worker release | SPEC-IUFN integration and coordinated fleet gates pass. |

## 21. Open Questions and Decisions

| ID | Question | Current Assumption | Blocking? | Owner | Needed By | Status |
| --- | --- | --- | --- | --- | --- | --- |
| OQ-001 | Which exact mise release is the initial compatibility pin? | Select one immutable supported release during MS-0. | No | Owner | MS-0 | Open |
| OQ-002 | Should the root volume grow before cutover? | Keep the current allocation unless acceptance measurements justify expansion; capacity is independently expandable. | No | Infrastructure owner | MS-3 | Open |
| OQ-003 | What measured pressure should trigger future cleanup policy design? | No automatic GC in this release. | No | Owner | Post-release | Deferred |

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
- [Rexec tool specification](rexec-tool.md)
- [Deployment state](../handoff/deployed.md)
- [Architecture handoff](../handoff/architecture.md)
