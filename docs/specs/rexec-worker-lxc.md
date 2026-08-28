---
spec_id: SPEC-8T82
title: Rexec Worker and LXC Specification
status: review
owner: Chris Purcell
implementer: Coding agent
created: 2026-08-09
last_reviewed: 2026-08-10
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
| 0.2 | 2026-08-10 | Codex | Pin mise v2026.8.3, align the client/worker tool declaration grammar, and close the worker-owned compatibility decision. |
| 0.3 | 2026-08-10 | Codex | Define the client-driven transaction executor, integrity tiers, lock liveness, baseline ownership, schema migration, capacity, and rollout compatibility. |
| 0.4 | 2026-08-27 | Claude Code | Add the `doctor` capacity advisory (FR-017) that warns on low free space or a workspace-heavy volume without changing the verdict, and move invocation scratch off `/tmp` onto the workspace volume (FR-018), the root cause of the 2026-08-27 worker OOM group-kill (GitHub #12). §17.3 names the requirement-level tests for both. |
| 0.5 | 2026-08-27 | Claude Code | Add operator-invoked workspace reclamation (FR-019) and the worker-visible `last-used` stamp it and every run/sync depend on (DR-005), closing the workspace-accumulation issue the production worker recorded (GitHub #14: 366 workspaces, 66.2 GiB, 69% idle >7d). FR-019 is operator-invoked and takes no shared mutation lock (NFR-003). §17.3 names the requirement-level tests for both. |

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
| A-002 | Exact versions plus the FR-005 verification tier are proportionate for this trusted worker; core/ecosystem registry and authenticated-transport reliance retains supply-chain risk. | Stronger declared checksums, artifact mirroring, or lock metadata would become required. |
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
| C-007 | The Go client owns the fixed convergence protocol and drives standard worker primitives over SSH; no worker helper, uploaded executable, or daemon is introduced. | Proportionate agentless execution model. |

## 4. Goals

| ID | Goal | Success Signal | Achieved By |
| --- | --- | --- | --- |
| G-001 | Provide conflict-free repository-selected tools with warm reuse. | Two repositories activate conflicting exact versions without reinstalling or contaminating each other. | FR-004 through FR-009 |
| G-002 | Keep worker mutation correct under concurrency and interruption. | Cold installs serialize, incomplete state never activates, and retries converge idempotently. | FR-006, FR-007, NFR-002 |
| G-003 | Preserve explicit privilege and state ownership boundaries. | Ordinary runs never install Debian packages or mutate another workspace/shared identity. | FR-003, FR-010, NFR-001 |
| G-004 | Make the worker reproducible and diagnosable. | Setup/check, compatibility, storage, schema, and recovery evidence reconstruct the baseline. | FR-001, FR-011 through FR-016 |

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
| FR-002 | The worker shall expose maintained mise v2026.8.3 and a machine-readable compatibility result to the client, and compatibility shall require the exact release plus exact baseline/store/protocol schema values. Pin changes require a worker-spec revision, coupled client/baseline acceptance, and owner deployment approval; an upstream security advisory triggers immediate pin review. | Client/backend semantics must not drift silently under mise's frequent release cadence. | A client requiring the exact release and schemas passes; any mismatch fails before shared mutation or command start with expected/observed facts. | Must |
| FR-003 | The worker shall permit Debian package mutation only through explicit `setup` or `setup --upgrade`; check and ordinary execution paths shall remain non-privileged and non-mutating for system packages. | Privileged changes require explicit intent. | Audit/fake-provider tests prove which subcommands invoke apt/sudo and that ordinary commands do not. | Must |
| FR-004 | The worker shall support controlled fixture installation for every v2026.8.3 core name and every explicit Aqua, GitHub, Cargo, npm, pipx, Go-module, gem, and HTTP backend identity accepted by SPEC-IUFN; `core:` qualification, non-core registry shorthand, arbitrary installers, and any backend not reported by compatibility are rejected before mutation. | Common and niche tools need a mandatory, discoverable typed-acquisition set. | Every named core/backend class completes a controlled fixture install and appears in compatibility capabilities; each prohibited form fails before convergence. | Must |
| FR-005 | The worker shall record the verification mechanism that actually ran for every acquisition. Aqua/GitHub declarations that expect native verification fail closed if it is unavailable unless an explicit checksum is declared; HTTP requires a declared checksum; core and Cargo/npm/pipx/Go-module/gem rely on their pinned mise/backend/package-registry integrity and authenticated transport, which is an explicitly accepted residual supply-chain risk. | Integrity guarantees must be accurate and testable per backend. | Tampered HTTP or applicable native-verification fixtures never activate; receipts name `native`, `declared_checksum`, or the accepted `backend_registry` mechanism, and no stronger mechanism is claimed than observed. | Must |
| FR-006 | The worker shall guard shared exact-tool and explicit Debian-package mutation with one worker-wide advisory lock and report visible wait state. The kernel lock is authoritative; diagnostic metadata records PID, process start identity, request ID, and acquisition time. Each cold transaction is bounded to 30 minutes from lock acquisition, with TERM then forced termination after 30 seconds; loss of the requesting channel may allow work to continue only within that deadline. | Concurrent or hung mutation must not corrupt or indefinitely block the common worker. | Concurrent mutations serialize; warm activation remains concurrent; a hung holder terminates within the bound, releases the kernel lock, leaves only inactive residue, and a waiter later converges. | Must |
| FR-007 | The client-driven fixed protocol shall install into temporary/inactive state under the same remote lock-holding process, perform post-install validation, publish the immutable identity and receipt atomically with worker filesystem primitives, and release the lock on normal exit, interruption, or timeout. Repository bytes never supply transaction commands. | Partial installs must not become selectable without a resident worker component. | Fault injection, SSH loss, and timeout at each stage leave no active invalid identity; a later request rechecks and succeeds idempotently. | Must |
| FR-008 | The worker shall reuse a valid exact tool identity across repositories and shall reject a receipt whose platform, source options, or verification metadata conflicts with the request. | Sharing must not collapse distinct artifacts. | Matching requests reuse bytes; each identity-field mismatch forces distinct convergence or failure. | Must |
| FR-009 | The worker shall activate the complete repository-declared tool set for the requested command without mutating shared installations during a warm path. | Command environments must be complete and fast after first use. | Conflicting repository versions run concurrently with correct executable paths and unchanged shared store. | Must |
| FR-010 | The worker shall isolate mutable project dependency state and build output by SPEC-IUFN workspace identity while allowing safe native content-addressed caches to be shared. | Project environments can conflict even when tools do not. | Python, Node, Go, Rust, and build fixtures show workspace isolation and approved cache reuse. | Must |
| FR-011 | The worker shall expose setup/check operations that report baseline drift and idempotently converge only declared Debian packages and exact tools. `setup --upgrade` upgrades declared Debian packages while retaining exact tool declarations. Installing/upgrading mise, baseline commands, owned roots, or LXC configuration is exclusively an operator-owned operations procedure. | Provisioning and baseline ownership must be unambiguous. | First setup mutates only declared package/tool state; second setup is a no-op; check reports equivalent baseline/package/tool/project/storage drift without mutation; no rexec setup mode changes mise or LXC baseline inputs. | Must |
| FR-012 | The worker shall keep shared exact tools outside workspace cleanup scope and shall not automatically prune tools or caches during ordinary commands. | Warm assets are intentionally retained while capacity is ample. | Every clean variant preserves the shared store; ordinary runs perform no deletion there. | Must |
| FR-013 | The worker shall report total/free storage and sizes for workspaces, exact tools, material caches, and inactive residue. Shared-store mutation requires at least 5 GiB free before acquisition begins; falling below that threshold aborts before receipt publication and leaves reclaimable inactive state. | Capacity decisions and future cleanup triggers require a deterministic rule. | Doctor/setup-check reports each category/threshold; below-threshold and mid-install exhaustion publish no receipt and report operator action. | Must |
| FR-014 | The worker baseline shall be reconstructable from maintained owning documentation and pinned inputs without relying on undocumented manual version choices. | Rebuilds must not drift. | A recovery rehearsal on a clean compatible LXC reaches the baseline and passes the same health checks. | Must |
| FR-015 | Explicit setup shall reclaim inactive install residue only after the kernel mutation lock is acquired and metadata plus process-start checks prove no live owner; doctor/check report residue without removing it. | Failed installs must not grow without ownership while automatic tool/cache GC remains deferred. | Orphan residue is removed during setup, live-owner state is preserved, and ordinary execution/check/doctor never deletes residue. | Must |
| FR-016 | Store/receipt schema changes shall use a new schema-versioned root. Prior-schema receipts are never interpreted as current: an incompatible client rejects them and a target client reinstalls into the new root. Candidate writes never mutate the prior root; rollback restores the prior baseline and ignores the candidate root, which remains until separately approved cleanup. | Schema evolution and rollback must not corrupt reusable state. | Golden old/new fixtures reject cross-schema reuse; candidate apply/rollback leaves prior receipts byte-identical and functional. | Must |
| FR-017 | `rexec doctor` shall emit an advisory `[warn]` line when reported free space on the worker volume falls below four times the FR-013 5 GiB shared-mutation floor (20 GiB), or when workspaces hold more than half of the volume's total size. Each line names the number that triggered it and the reclaiming remedies (`rexec clean --all` per repository; `rexec reclaim` for workspaces no repository still claims). A `[warn]` line is advisory only: it never changes the verdict or the exit status. | Operators need a signal before free space reaches the FR-013 abort floor, without turning capacity guidance into a second verdict. | A worker below the headroom threshold, and a worker whose workspaces exceed the share threshold, each print `[warn]` naming the triggering number and both remedies; a run that trips either or both still ends `ready` with exit `0`; a worker comfortable on both measures emits neither line. | Should |
| FR-018 | Invocation scratch (`TMPDIR` for the remote command) shall live at `<workspace>/scratch/rexec-<invocation-id>`, a sibling of the mirror on the worker-reported workspace volume, and never on `/tmp` or another tmpfs. The wrapper refuses the `scratch` parent outright when it is a symlink or an existing non-directory, otherwise creates it with `mkdir -p`; the invocation directory itself is then created without `-p`, so a pre-existing leaf fails closed instead of being adopted. Its existing EXIT/signal traps remove the invocation directory only when it is still a real directory whose resolved path lies under the resolved parent, which is what stops a symlink planted mid-run from redirecting the removal; a directory a trap could not remove is workspace state reclaimed by `clean --cache` or `clean --all`, while the default `clean` variant leaves it. | Worker-provisioned `/tmp` is a tmpfs backed by container memory, so command scratch charged against it competes with the container's memory cgroup rather than disk capacity; a runaway command's temporary output can OOM-kill the worker container instead of hitting ENOSPC. Scratch creation and removal both run through ancestors the command itself can write, so the paths must fail closed against a symlink the command plants rather than follow it. | A command's `TMPDIR` resolves under the workspace volume, not `/tmp`; the directory exists for the command's duration and is removed on normal exit and on a caught signal; a symlinked or non-directory scratch parent is refused before creation; a pre-existing invocation leaf is refused rather than adopted; cleanup never follows a symlink swapped in for the invocation directory; a directory a trap missed survives default `clean` and is removed by `clean --cache` and `clean --all`. | Must |
| FR-019 | `rexec reclaim [--older-than D] [--dry-run] [--yes]` shall be an operator-invoked command that enumerates every workspace over a NUL-framed worker listing, reports each one's size, idle age strictly greater than the threshold, and the signal (`last-used` stamp or full-subtree scan) that dated it, skipping rather than defaulting to age zero any workspace the worker could not measure and any directory whose name is not a workspace identity, and removes only the candidates at or beyond the threshold after confirmation; a non-interactive invocation without `--yes`, including one redirected from `/dev/null`, is refused rather than treated as consent, and this invocation's own workspace is reported but never removed. Immediately before removing a candidate the worker takes an exclusive lock on its last-used marker and holds it while it rechecks the age and renames the workspace aside, so a run that starts mid-removal cannot adopt a partially deleted tree; one whose lease is held by a run in progress, or whose stamp moved since the listing, is kept and reported rather than removed, and the command still exits `0` for that outcome. Only a genuine lock conflict is reported as in use; a worker whose `flock` is missing or too old to support `-E` is a failure, so `reclaim` exits `20` rather than reporting every workspace as busy. Removal is a rename-then-delete, not an in-place `rm -rf`; a `.reclaim-*` entry left by an interrupted removal is a transient grave the next removal sweeps away. A removal the worker attempted and could not complete exits `20`. It does not take the worker's shared mutation lock (see NFR-003). | This is operator-invoked pruning, not the automatic garbage collection FR-012, OQ-003, and WH-002 defer: it runs only when an operator asks, prunes only workspaces, and never during an ordinary command, so it satisfies rather than contradicts the "no automatic GC" boundary. It skips the mutation lock because that lock serializes the shared tool store, and a workspace is per-client state unrelated to it; taking it would block an unrelated cold install on reclamation and vice versa for no containment benefit. A line-oriented listing lets a planted workspace name forge a field boundary and put an unrelated sibling on the removal list, so the worker frames records with NUL and the client validates every name against the workspace identity grammar before trusting it. Failing the invocation for a workspace the recheck correctly kept would turn every concurrent run into a red reclaim, which is how a scheduled reclamation gets disabled; a removal that was attempted and did not happen is a different, genuine failure. | `--older-than` rejects any value under one hour or outside the duration/`d`-suffix grammar before the worker is contacted; every enumerated workspace appears in the report before any removal; a workspace idle for exactly the threshold is kept; an unmeasurable workspace and a non-identity directory name are reported as skipped rather than as a candidate; the invocation's own workspace is never removed; a non-TTY invocation without `--yes`, including `</dev/null`, exits `2` without removing anything; a forged or duplicate name in the worker's listing is rejected rather than trusted; a workspace kept by the pre-removal recheck is printed and the command exits `0`; a removal the worker could not complete is printed and the command exits `20`; every removal name is validated as a single contained path component before the removal command is built; the recorded `argv` in `history.jsonl` reflects the reclaim invocation. | Should |

### 7.2 Non-Functional Requirements

| ID | Category | Requirement | Measurement / Acceptance Criteria | Priority |
| --- | --- | --- | --- | --- |
| NFR-001 | Isolation | The worker shall preserve ownership and containment between shared immutable identities, shared safe caches, and each workspace's mutable state. | Concurrency, traversal, symlink, and cross-workspace tests cannot mutate another ownership class. | Must |
| NFR-002 | Reliability | Shared tool convergence shall be idempotent across process interruption and shall never expose an invalid receipt as active. | Fault-injection matrix passes at every mutation boundary. | Must |
| NFR-003 | Availability | A warm activation shall not wait on the cold-install lock when it requires no shared mutation. | Concurrent warm/cold test shows warm command preparation proceeds independently. | Must |
| NFR-004 | Capacity | The worker shall report root-volume free space before setup mutation and shall fail safely if an installation cannot complete for lack of space. | Normal and simulated low-space setup cases report capacity; neither performs automatic deletion. | Must |
| NFR-005 | Performance | The worker shall report the effective concurrency limit as the least of online CPUs, process affinity/cpuset allowance, and cgroup CPU quota, flooring fractional quota to at least one, and shall report each source used. | CPU discovery matches independently inspected affinity, cpuset, and quota evidence during acceptance; no rexec-specific lower cap is applied. | Should |
| NFR-006 | Observability | Every setup, convergence, compatibility, lock-wait, and recovery failure shall return a stable safe class plus sufficient declaration/path context for remediation. | Failure fixtures and live checks produce classified, redacted diagnostics. | Must |

### 7.3 Interface Requirements

| ID | Interface | Requirement | Contract / Format | Acceptance Criteria |
| --- | --- | --- | --- | --- |
| IR-001 | SSH account | The worker shall accept configured key-authenticated non-interactive SSH and provide a stable POSIX environment without a rexec daemon. | OpenSSH alias and account are owned outside `.rexec.toml`; stdout/stderr remain command channels. | Live probe passes from each supported client platform. |
| IR-002 | Worker compatibility | Client-owned fixed probes shall return baseline schema, platform, exact mise release, store/receipt schema, client-driven protocol schema, supported backend capabilities, owned roots, and CPU-source results in a machine-parseable record. | Versioned rexec worker compatibility record; exact release/schema equality is required. | Golden contract tests reject missing/unknown required fields, any exact mismatch, and unsupported requested backends before mutation. |
| IR-003 | Convergence request | The Go client shall drive validated exact identities and runtime relationships through fixed client-owned argv/stdin operations over SSH and return per-declaration status and receipt identity. No repository-authored command, worker helper, uploaded executable, or interpolated shell JSON participates. | Versioned client protocol schema; standard worker `flock`, filesystem, checksum, timeout, and pinned-mise primitives. | Round-trip fixtures preserve special characters, malformed input fails before mutation, and process inspection confirms only fixed client protocol operations execute. |
| IR-004 | Filesystem layout | The worker shall expose stable owned roots for workspaces, shared exact tools, shared safe caches, temporary installs, receipts, and the advisory lock. Schema 1 rejects legacy `remote_state_root`, `remote_cache_root`, or any repository worker-path override; compatibility reports roots and the client appends only its validated contained workspace identity. | Paths are baseline-owned and reported through compatibility, not inferred or selected by repositories. | Legacy path keys fail with migration guidance; containment, placeholder expansion, and permissions checks pass after setup and rebuild. |
| IR-005 | Debian packages | The worker shall use non-interactive apt operations with typed package arrays and explicit check/install/upgrade modes. | No arbitrary root command string; package names remain separate argv values. | Provider tests cover missing, installed, upgrade, failure, and idempotency cases. |

### 7.4 Data Requirements

| ID | Data Entity | Requirement | Validation Rules | Ownership |
| --- | --- | --- | --- | --- |
| DR-001 | Exact tool identity | The worker shall key shared installations by backend, canonical tool name, exact version, platform, source options, and verification metadata. | Required fields are normalized; identity changes cannot alias existing bytes. | Worker shared store. |
| DR-002 | Receipt | The worker shall persist versioned validated installation metadata only after successful post-install validation, including the actual verification mechanism and protocol/store schema. | Atomic publish, immutable after creation, and exact identity/schema match required for reuse. | Worker shared store. |
| DR-003 | Temporary install | The worker shall treat incomplete backend output as inactive and reclaimable after the owning process ends. | It cannot appear in activation resolution; age/owner diagnostics distinguish active work from residue. | Worker temporary area. |
| DR-004 | Workspace | The worker shall key mutable repository state by the contained identity supplied by SPEC-IUFN. | One workspace cannot escape its root or delete shared storage. | Worker workspace root. |
| DR-005 | Workspace last-used stamp | The worker shall carry one empty `last-used` marker file per workspace, beside rather than inside the synchronized mirror, refreshed on every run and sync and mandatorily written rather than best-effort. For the duration of a run, the wrapper additionally holds a shared `flock` on the marker and re-touches it on exit, so the mtime records when the command ended rather than when it started; `reclaim` takes an exclusive, non-blocking `flock` (`-E 75`) on the same file immediately before removing a workspace and holds it across the age recheck and the rename-aside, releasing it only once the workspace is no longer reachable under its live name. A conflict on the lock (exit `75`) is contention and keeps the workspace as in use; any other nonzero `flock` status, including one too old to support `-E`, is a failure rather than contention. | The marker's mtime is the idle-age signal FR-019 reads first; a workspace lacking it falls back to a full-subtree scan rather than failing. Its absence is a degradation, never an error, and it is never treated as mirror content subject to rsync deletion. A stamp refreshed only before synchronization would age throughout a long-running command and let `reclaim` delete the workspace underneath it, so the lease must be held and the mtime updated for the command's whole lifetime; a silently unrefreshed stamp is what makes a live workspace look idle, which is why the write is mandatory rather than best-effort. | Worker workspace root. |
| DR-006 | Baseline manifest | Operations is authoritative for pinned inputs, commands/paths, compatible schema values, and recovery steps without secrets. This repository shall retain a minimal release record containing the pin, exact schemas, owned roots, operations document path/revision, and verified external commit; disagreement blocks release and operations wins operationally until reconciled. | Changes are reviewed with implementation and recovery evidence. | Operations documentation plus remote-execution release evidence. |

## 8. Architecture and Design

### 8.1 Architecture Summary

The worker is one persistent unprivileged LXC with no rexec service or helper. The Go client owns a fixed versioned transaction protocol and uses ordinary OpenSSH processes plus standard baseline primitives to probe compatibility, hold `flock`, invoke pinned mise, validate inactive state, and publish by atomic filesystem operations. A maintained operator-owned baseline supplies those primitives, pinned mise, and owned filesystem roots. Successful validation atomically publishes an immutable receipt; activation resolves only exact-schema validated receipts. Repository mirrors and mutable dependencies live in separate workspace roots, while approved content-addressed package caches may be shared.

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
| D-007 | Keep convergence client-driven through a fixed protocol over SSH. | One Go release and baseline primitives are sufficient; a helper or daemon adds deployment/version skew without improving the single-worker trust model. | Installed helper and per-invocation uploaded helper. | None |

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
| AW-001 | Explicit setup | Report baseline drift, serialize declared Debian-package/tool convergence, and safely reclaim proven-orphan install residue. | Idempotent declared state without project command execution or baseline/mise mutation. |
| AW-002 | Setup check or doctor | Inspect compatibility, packages, receipts, paths, caches, and capacity without mutation. | Truthful drift report and safe remediation context. |
| AW-003 | Operator baseline upgrade | Operations automation applies pinned baseline/mise changes in a maintenance window, then runs compatibility and cold/warm acceptance. | New baseline is accepted or operator rollback restores the prior inputs before fleet cutover. |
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
| EC-007 | Cold backend hangs or the client transport disappears. | The fixed 30-minute transaction deadline terminates the holder, kernel lock releases, no receipt publishes, and inactive residue remains diagnosable. |
| EC-008 | Two explicit setup operations overlap. | The shared mutation lock serializes Debian/tool mutation; the waiter reports its wait and rechecks state. |
| EC-009 | A candidate store schema is rolled back. | Prior-schema roots remain byte-identical and selectable by the restored baseline; candidate roots are ignored, not reinterpreted. |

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
| ERR-001 | Baseline, exact mise release, protocol, or store schema incompatible | Reject request before mutation. | Report expected and observed safe version/schema facts. | Apply/roll back the operator-owned baseline or use the matching client. |
| ERR-002 | Lock wait, acquisition, orphan, or transaction-timeout failure | Wait visibly while the kernel lock is live; fail safely on permission error or holder timeout with no active publication. | Report duration, request ID, safe PID/start evidence, and lock class, not process arguments. | Let a live owner finish, run explicit setup to reclaim proven residue, repair permissions, or retry. |
| ERR-003 | Backend download/integrity failure | Keep state inactive and return declaration-specific failure. | Backend class and safe artifact identity recorded. | Restore upstream access or correct declaration; retry. |
| ERR-004 | Post-install validation failure | Do not publish a receipt or activate bytes. | Probe/result class recorded without secret output. | Correct baseline/declaration and retry. |
| ERR-005 | Debian package failure or mutation-lock contention | Stop explicit setup with provider/lock status; ordinary execution remains unaffected if its baseline is valid. | Package, apt, wait, and lock failure classes remain distinct. | Let mutation finish or repair repository/network/package declaration and rerun setup. |
| ERR-006 | Capacity exhaustion | Publish no receipt; terminate acquisition and leave only inactive reclaimable bytes. | Free space, 5 GiB threshold, and ownership category reported. | Expand disk or perform owner-approved measured cleanup. |
| ERR-007 | Store/receipt schema incompatible | Reject reuse and install only into the target schema root after compatibility succeeds. | Expected/observed schema and root class reported without interpreting prior receipt bytes. | Use matching client/baseline, reinstall target identities, or roll back to prior inputs. |

### 12.2 Retry and Idempotency

Cold convergence may be retried after interruption, transient download failure, transaction timeout, or lock-owner completion. It rechecks for a valid receipt after acquiring the lock. Integrity, declaration, compatibility, and capacity failures do not retry blindly. Debian setup is idempotent, explicit, and serialized by the same mutation lock; upgrades affect only declared Debian packages. Baseline/mise changes are operator procedures, never rexec retry behavior.

### 12.3 Rollback / Recovery

Baseline upgrades preserve the prior pin, manifest, restorable LXC configuration, and schema-versioned store roots before mutation. A failed upgrade restores those inputs, ignores candidate roots, and verifies the prior compatibility result and receipts. Individual failed tool installs require no rollback because inactive state is never published. Total worker loss is recovered by recreating the LXC baseline; source and Git data are restored from local repositories, while tools, caches, and workspaces rebuild on demand.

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
| Artifact substitution | Untrusted executable | HTTP checksums; fail-closed applicable Aqua/GitHub verification; recorded backend/package-registry integrity for core/ecosystem backends. Exact-version registry/TLS reliance is an accepted residual risk for the latter. |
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
| FR-001 | Non-interactive baseline command/directory probe | Not Started |
| FR-002 | Exact mise/schema compatibility and pin-update contract | Not Started |
| FR-003 | Apt privilege-boundary fake-provider and live cases | Not Started |
| FR-004 | Mandatory supported-backend fixture matrix and prohibited forms | Not Started |
| FR-005 | Per-backend verification-mechanism and tamper fixtures | Not Started |
| FR-006 | Tool/package lock, metadata, timeout, and warm-bypass concurrency | Not Started |
| FR-007 | Client-driven inactive/validate/atomic-publish fault matrix | Not Started |
| FR-008 | Receipt identity mismatch and warm reuse contract | Not Started |
| FR-009 | Complete environment activation and warm no-mutation case | Not Started |
| FR-010 | Multi-workspace mutable-state/cache isolation suite | Not Started |
| FR-011 | Setup/check/upgrade mutation ownership and no-op tests | Not Started |
| FR-012 | Shared-store cleanup/ordinary-run preservation cases | Not Started |
| FR-013 | Capacity threshold/category and exhaustion cases | Not Started |
| FR-014 | Clean compatible LXC recovery rehearsal | Not Started |
| FR-015 | Live-owner versus orphan residue reporting/reclamation | Not Started |
| FR-016 | Old/new store schema isolation and rollback | Not Started |
| FR-017 | Headroom and workspace-share threshold cases, and the warn-does-not-change-verdict case: `TestCapacityWarnings` and `TestChecklistWarnKeepsVerdictReady` (`cmd/rexec/doctor_storage_test.go`) | Recorded |
| FR-018 | Scratch placement, creation/removal, clean-variant residue, run-duration leasing, and symlink-refusal cases: `TestWorkerPathsPlacesScratchBesideTheMirror`, `TestRunWrapperCreatesTheScratchParentAndRemovesTheInvocationDirectory`, `TestRunWrapperLeasesTheWorkspaceWhileTheCommandRuns`, `TestRunWrapperRefusesSymlinkedScratchPaths`, `TestRunWrapperCleanupDoesNotRemoveThroughASwappedSymlink`, and `TestCleanVariantsTreatLeakedScratchAsWorkspaceState` (`cmd/rexec/run_test.go`); the workspace-directory removal `--all` relies on is pinned by `TestCleanAllRemovesTheWorkspaceDirectoryItself` (`cmd/rexec/clean_test.go`) | Recorded |
| FR-019 | Threshold grammar and floor, NUL-framed listing parse with the forged-row and duplicate-name rejections and the clock/framing requirement, oldest-first selection with the current-workspace exclusion, report annotation, the unattended-confirmation refusal (including `</dev/null`), both scripts' containment guards, the pre-removal recheck that keeps a leased or recently-touched workspace at exit `0`, the removal-failure exit `20`, and the recorded `history.jsonl` argv: `TestParseReclaimAge`, `TestParseWorkspaceListing`, `TestParseWorkspaceListingRefusesForgedRows`, `TestParseWorkspaceListingDropsDuplicateNames`, `TestParseWorkspaceListingClockAndFramingRequirements`, `TestSelectReclaimCandidates`, `TestWriteReclaimReportAnnotatesTheCurrentWorkspace`, `TestConfirmReclaim`, `TestReclaimScriptsPinTheirGuards`, `TestReclaimOutcomeClassification`, `TestMatchReclaimOutcomes`, `TestReclaimCutoffMatchesSelection`, `TestReclaimWorkspacesRejectsUncontainedNames`, `TestReclaimRecordsArgv`, `TestReclaimTargetRefusesUnattendedRemovalWithoutYes`, `TestReclaimTargetDryRunSkipsRemoval`, `TestReclaimTargetIgnoresForgedRowsFromAHostileWorkspaceName`, `TestReclaimTargetKeepsALeasedWorkspace`, and `TestReclaimTargetFailsWhenARemovalDoesNot` (`cmd/rexec/reclaim_test.go`) | Recorded |
| NFR-001 | Cross-owner containment, traversal, and symlink cases | Not Started |
| NFR-002 | Interruption/timeout idempotency matrix | Not Started |
| NFR-003 | Warm activation bypasses held mutation lock | Not Started |
| NFR-004 | Pre-mutation and mid-install capacity failure | Not Started |
| NFR-005 | Online/affinity/cpuset/quota effective CPU calculation | Not Started |
| NFR-006 | Classified redacted failure fixtures and live checks | Not Started |
| IR-001 | Live key-authenticated non-interactive SSH probe | Not Started |
| IR-002 | Golden exact compatibility/capability contract | Not Started |
| IR-003 | Fixed client protocol special-character/process inspection | Not Started |
| IR-004 | Worker-owned roots, legacy-key rejection, and containment | Not Started |
| IR-005 | Typed apt check/install/upgrade provider cases | Not Started |
| DR-001 | Exact identity normalization/collision properties | Not Started |
| DR-002 | Receipt schema, mechanism, immutability, and publish tests | Not Started |
| DR-003 | Temporary state owner/age/residue tests | Not Started |
| DR-004 | Workspace identity/root containment tests | Not Started |
| DR-005 | Stamp read and fallback-signal cases: `TestParseWorkspaceListing` (stamp versus subtree signal) and `TestReclaimScriptsPinTheirGuards` (the listing script reads the name `internal/remote` writes) in `cmd/rexec/reclaim_test.go`. The mandatory write path is pinned by `TestEnsureWorkspaceFailsWhenTheStampCannotBeWritten` (`internal/remote/stamp_test.go`); the run-duration lease and its exit-on-close release are pinned by `TestRunWrapperLeasesTheWorkspaceWhileTheCommandRuns` (`cmd/rexec/run_test.go`), and the reclaim-side exclusive probe that keeps a leased workspace is pinned by `TestReclaimTargetKeepsALeasedWorkspace` (`cmd/rexec/reclaim_test.go`). | Recorded |
| DR-006 | Operations authority and in-repo release-record reconciliation | Not Started |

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
| Mise release pin | Yes | v2026.8.3 | Exact compatible release reported to the client; changes use spec revision and coupled acceptance. |
| Store schema/roots | Yes | None | Versioned owned layout reported to the client. |
| Cold-install lock | Yes | Wait visibly | One worker-wide advisory mutation lock. |
| Cold transaction deadline | Yes | 30 minutes | Bound from lock acquisition; TERM then forced termination after 30 seconds. |
| Minimum free space | Yes | 5 GiB | Required before shared-store mutation; no automatic cleanup. |
| Debian packages | Per repository | Empty declaration | Typed packages converged only by explicit setup. |

### 18.3 Deployment Flow

1. Capture current LXC configuration, baseline manifest, prior schema roots, and rollback inputs.
2. Stage additive owned roots, standard protocol primitives, and mise v2026.8.3 while preserving the complete v0.1.3 baseline and paths; this staging window remains compatible with the deployed client.
3. Validate exact compatibility/store/protocol schemas, client-driven transaction operations, directories, permissions, package prerequisites, and the in-repo external-baseline record.
4. Exercise every mandatory backend plus cold/warm, integrity, timeout, residue, package serialization, schema rollback, and interruption cases.
5. Validate workspace isolation, legacy worker-path-key rejection/migration, explicit Debian setup, effective CPU discovery, capacity reporting, and cleanup boundaries.
6. Run the SPEC-IUFN candidate and coordinated fleet acceptance, then switch binary/configs as one maintenance transaction; only after success may a later authorized change remove the preserved legacy baseline.
7. On failure, restore prior baseline inputs and binary/config bytes, ignore candidate schema roots, and verify the prior combination and receipts.

### 18.5 Observability

The worker returns versioned compatibility facts, per-declaration convergence status, lock-wait duration, validation outcome, storage category sizes, filesystem free space, and baseline drift. Existing Proxmox resource metrics and pressure signals remain the infrastructure evidence source. No daemon, queue metric, or new resident telemetry service is required.

### 18.6 Backup and Disaster Recovery

The worker owns no authoritative source or Git data, so tool stores, caches, and workspaces do not require backup. Recovery uses the maintained LXC configuration and baseline manifest, then reconstructs tools and workspaces from repository declarations and local source. The owning infrastructure documentation governs host/LXC backup decisions; this release must demonstrate rebuild and compatibility rather than promise a new backup service.

### 18.7 Documentation Deliverables

- [ ] Update the owning operations LXC document with baseline pin, layout, compatibility, recovery, upgrade, and rollback procedures.
- [ ] Update rexec usage/config documentation with supported backends and diagnostics.
- [ ] Correct the approved design brief's obsolete `core:` examples to the unqualified core grammar; `core:` remains rejected rather than normalized.
- [ ] Record the deployed baseline and release in maintainer handoff.
- [ ] Keep credential references only; do not copy values into either repository.

> §20 is omitted at the Standard profile; release success is defined by §17 acceptance and the live operational evidence in §18.5.

## 19. Implementation Plan

### MS-0 — Baseline contract

1. Record mise v2026.8.3, exact compatibility/protocol/store/receipt schemas, client-driven executor model, and maintained filesystem layout.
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
| OQ-001 | Which exact mise release is the initial compatibility pin? | Pin immutable mise v2026.8.3 and its bundled core/registry grammar. | No | Owner | MS-0 | Answered |
| OQ-002 | Should the root volume grow before cutover? | Keep the current allocation unless acceptance measurements justify expansion; capacity is independently expandable. | No | Infrastructure owner | MS-3 | Open |
| OQ-003 | What measured pressure should trigger future cleanup policy design? | No automatic GC in this release; FR-017's compiled `doctor` thresholds are an operator-facing advisory trigger, not the automatic policy this question asks about. | No | Owner | Post-release | Deferred |

## Deviations Log

| ID | Spec Reference | Deviation | Reason | Approved? |
| --- | --- | --- | --- | --- |
| DEV-001 | None | No deviations recorded. | Initial authoring. | Yes |
| DEV-002 | FR-005, DR-002 | Verification evidence is captured by the client from MISE_LOG_LEVEL=debug install stderr (pinned mise persists no on-disk verification record and normal-verbosity output labels attempts before they run); receipts are authored by the client from that captured evidence. Declared checksums are enforceable only on the github/http backends, so aqua declarations without observable native verification fail closed at validation. | Empirical OQ-004 capability preflight of pinned mise v2026.8.3 (2026-08-10); bound as verification-evidence-policy-v1. | Yes |
| DEV-003 | FR-006, FR-007 | The converge transaction creates the install job's process group explicitly with `setsid` (probed as a required worker command) and closes the lock FD in its background subshells; `set -m` is not relied on. | Non-interactive dash ignores `set -m`, leaving deadline/cancellation group kills inert; the deadline watchdog also leaked the lock FD. Discovered in live acceptance (T10/T12), evidence in `docs/evidence/rexec-v0.2/live-acceptance.md`. | Yes |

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
