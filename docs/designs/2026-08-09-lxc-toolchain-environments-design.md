# Dedicated LXC Toolchain Environments for rexec

## Status and provenance

- Status: approved
- Date: 2026-08-09
- Operation: create
- Design authority: user-approved Design Discovery for `L3DigitalNet/remote-execution`
- Target environment: trusted dedicated reference site Proxmox LXC worker (`rexec`)

This brief records the approved design. It is design input for a later specification; it is not an implementation plan or evidence that the behavior is deployed.

## Problem and intended outcome

The dedicated rexec worker currently carries one globally installed multi-language toolchain. That works while repositories agree on versions, but it cannot guarantee that a repository receives its own required Go, Node, Python, Rust, Java, or niche CLI versions. Manual LXC changes also create drift that repository configuration cannot explain.

The intended outcome is that every explicit `rexec` invocation runs remotely with the exact tool versions declared by the current repository. Missing user-space tools become available automatically on first use, installed versions and package caches stay warm for later invocations, and different repositories can select conflicting versions without affecting each other.

Rexec remains an explicit choice. Direct commands continue to run locally and are not intercepted merely because a repository contains `.rexec.toml`.

## Current context

- Rexec is an agentless Go CLI that coordinates ordinary SSH and rsync operations from the local workstation.
- The worker is a trusted Debian 13 worker dedicated to rexec, with 40 logical CPUs, 32 GiB RAM, a 100 GiB root disk, and straightforward capacity for more disk.
- Live inspection on 2026-08-09 found roughly 5 GiB used, negligible CPU and memory pressure, and no storage bottleneck.
- Tool entry points already work through non-interactive SSH, but installed versions are global rather than repository-selected.
- Rexec already requires a Git repository, but v0.1 configuration is optional, merges a user file, and permits automatic local fallback.
- The remote mirror intentionally excludes Git metadata, `.venv`, `node_modules`, and other local or platform-specific state.

## Scope

### In scope

- One mandatory, schema-versioned `.rexec.toml` at the Git repository root.
- Exact per-repository selection of common runtimes and niche user-space tools.
- Automatic cold installation and warm activation through a pinned mise version.
- Worker-wide sharing of immutable exact tool installations and downloads.
- Workspace isolation for mutable project dependency state.
- Truthful diagnostics for missing declared project dependency roots.
- Explicit diagnostics for the intentionally absent remote Git context.
- A coordinated hard-cut migration from the v0.1 configuration and CLI contract.

### Non-goals

- Forcing ordinary local commands through rexec.
- Automatic local fallback from an explicit rexec invocation.
- Runner-grade isolation, an ephemeral LXC, or a fresh job container.
- A resident rexec worker daemon or scheduling service.
- Arbitrary repository-authored installer or bootstrap scripts.
- Automatic execution of project dependency remedies.
- Synchronizing or synthesizing Git objects, references, or history.
- Turning `.rexec.toml` into a general task runner.

### Deferred considerations

- OCI execution for a repository that demonstrates incompatible system-library requirements.
- Per-tool install locks if measured cold-install contention becomes material.
- Remote Git context through an independent synchronization design.
- Automatic project dependency bootstrap through an independent design.
- Artifact mirroring or complete generated lock metadata after a release disappearance or mutability incident.
- Automatic garbage collection after measured disk pressure establishes a policy trigger.

## Constraints, assumptions, and agent-applied defaults

### Constraints

- The repository checkout and saved local filesystem remain authoritative.
- The LXC and every repository that uses it are in the fully trusted zone.
- One committed repository configuration file is the only persistent rexec configuration surface.
- SSH destination details other than the alias remain owned by OpenSSH configuration.
- System package installation remains distinct from user-space tool activation.

### Assumptions

- Exact tool versions meet the current conflict-avoidance goal without embedding a complete generated artifact lockfile.
- LXC disk capacity can grow before retained tool versions create pressure.
- The controlled, single-user repository fleet can migrate in one coordinated maintenance window.
- Direct local commands are sufficient for local execution; rexec itself does not need a local mode.

### Agent-applied defaults

- `.rexec.toml` may be untracked or modified because rexec operates on saved working-tree state; diagnostics may warn when it is untracked.
- The required root configuration is a regular file. A symlink does not satisfy repository ownership.
- A normal invocation converges the complete declared tool set instead of introducing command-specific tool profiles.
- The worker-wide cold-install lock waits visibly by default.
- Operational settings omitted from `.rexec.toml` use documented defaults that remain compatible within the declared schema version.

## Selected design

### Execution boundary

Direct commands such as `make test` remain ordinary local execution. `rexec -- make test` explicitly selects remote execution and never falls back locally.

An invocation discovers the Git root, requires its `.rexec.toml`, validates the configuration, verifies the remote baseline and compatible pinned mise version, converges missing tools, synchronizes the workspace, and executes the requested command under the declared mise environment. The requested command is not considered started until the environment validates completely.

### Single repository configuration

The root `.rexec.toml` is the only persistent rexec configuration. It carries a required schema version and SSH host alias plus repository-specific tool, package, environment, synchronization, logging, and execution declarations. Stable operational defaults avoid copying SSH timers, remote paths, synchronization limits, and logging limits into every repository.

Illustrative shape:

```toml
schema = 1

[remote]
host = "rexec"

[tools]
go = "1.26.5"
node = "24.19.0"
"cargo:cargo-nextest" = "0.9.114"

[tools."github:jqlang/jq"]
version = "1.8.1"
verify = "github_attestation"

[tools."http:vendor-tool"]
version = "1.2.3"
url = "https://downloads.example.com/vendor-tool/1.2.3/linux-amd64.tar.gz"
checksum = "sha256:0000000000000000000000000000000000000000000000000000000000000000"

[provision.debian]
packages = ["build-essential", "libssl-dev"]

[project.requirements]
".venv/bin" = "uv sync --all-groups"
```

Core runtimes are declared by unqualified name; a key carrying the `core:` prefix is rejected rather than normalized, because that prefix is the internal canonical identity and not a spelling configuration may use. The frozen grammar also requires each backend to declare only integrity it can demonstrate, which is why the GitHub and direct-artifact entries above carry an explicit verification input.

`rexec config show` exposes the complete effective configuration, including inherited compiled defaults.

### Tool declaration and acquisition

The `[tools]` surface is a validated subset of mise semantics. Mise is an explicit, pinned worker dependency rather than a hidden interchangeable implementation.

- Core runtimes are declared unqualified; backend-qualified identifiers cover Aqua, GitHub releases, Cargo, npm, pipx, Go modules, gems, and direct artifacts without adding each tool to rexec code.
- Every declaration selects an exact version. Floating channels, `latest`, and ranges are invalid.
- Ecosystem-backed tools declare the exact runtime they bind to, such as Node for npm or Python for pipx.
- Aqua and GitHub use backend-native integrity verification.
- Direct artifacts carry a declared `sha256:` checksum, which is the only integrity the HTTP backend can enforce.
- Arbitrary shell installers are not configuration. A tool without a typed acquisition path belongs in the maintained LXC baseline until a suitable package or artifact path exists.

### Automatic installation transaction

Warm activation is read-only and concurrent. A missing exact version enters a cold-install transaction guarded by one worker-wide advisory lock.

The lock serializes only shared-store mutation. Waiting is visible. Installation completes with post-install validation before the requested command starts. Failure is classified as pre-command toolchain convergence, reports the affected declaration, and never falls back locally.

Process interruption releases the advisory lock. A later invocation retries convergence idempotently. Temporary backend residue cannot become an active environment without successful validation. Per-tool locking remains deferred until measured contention justifies its ordering and shared-cache complexity.

### Installation and cache ownership

Exact runtime and CLI installations are shared worker-wide. The effective identity includes backend, tool name, exact version, platform, source options, and verification metadata. Rexec retains a receipt so conflicting declarations cannot silently reuse one installed identity.

Mutable project state remains isolated by the existing rexec workspace identity. This includes Python environments, `node_modules`, build outputs, and other repository dependency state. Native content-addressed package caches remain shared where the owning package manager supports that safely.

Diagnostics report store size and usage. No timer or normal command automatically prunes shared tools while storage pressure is absent. Workspace cleanup never removes the shared tool store.

### Project dependency readiness

Tool convergence does not imply that a repository's project dependencies exist. A repository may therefore declare required workspace-relative paths with display-only remedies under `[project.requirements]`.

Paths are contained within the workspace. Remedy text is opaque documentation: rexec displays it but never parses or executes it. `doctor` and `setup --check` report missing declared paths instead of reporting the project ready. `clean` reports which declared dependency roots will need recreation.

This closes the false-readiness gap without adding a task engine. Automatic dependency bootstrap remains a separate design decision.

### Git-context diagnostics

The remote mirror continues to exclude Git metadata. `doctor` and help state that repository-aware Git operations cannot work remotely. A direct Git invocation receives a contextual warning while still allowing context-free commands such as version inspection.

Shell expressions and indirect Git consumers cannot be inferred reliably and remain a documented limitation. Providing remote objects, references, history, or a synthetic repository requires an independent synchronization design.

### Management surface

- `rexec config init` creates the required configuration at the discovered Git root.
- `rexec config show` displays the fully resolved effective configuration.
- `rexec setup` converges declared Debian packages and prewarms all exact tools.
- `rexec setup --check` reports package, tool, and declared project-dependency drift without mutation.
- `rexec setup --upgrade` upgrades declared Debian packages while retaining exact tool declarations.
- `rexec doctor` validates the repository boundary, configuration schema, SSH and worker baseline, mise compatibility, storage, declared tools, project dependency paths, and Git-context limitation without installing anything.
- `rexec clean`, `--cache`, and `--all` affect workspace-owned state only and report dependency recreation consequences.

The remote-only contract removes `--local`, redundant `--remote-only`, `fallback_to_local`, user-level configuration initialization, and the `config init --repo` distinction.

### Migration and compatibility

The new contract uses a coordinated hard cut, expected as a pre-1.0 breaking release such as v0.2.0.

There is no legacy parser or probe-only execution path. Missing or unsupported schema values fail with an actionable message. Existing probes cannot infer exact repository requirements and therefore require explicit migration. Legacy user configuration is inactive; diagnostics may report that the obsolete file exists but is ignored.

The pinned mise baseline is provisioned first. A candidate rexec binary and migrated repository configurations are validated before the installed binary changes. Rollback restores the prior binary and repository configuration bytes together.

## Consequential decisions

| Decision | Status | Rationale and consequence |
| --- | --- | --- |
| Mandatory Git-root `.rexec.toml`; no user rexec config | Approved | Repository intent is explicit and portable; missing configuration blocks rexec. |
| Remote-only rexec; direct commands remain local | Approved | Execution location and toolchain are never ambiguous. |
| Automatic user-space tool convergence | Approved | First explicit use makes declared tools available; Debian packages remain setup work. |
| Validated pinned mise semantics | Approved | Broad niche-tool coverage avoids a rexec-owned package catalog. |
| Exact versions with backend-appropriate integrity | Approved | Prevents version and runtime drift without recreating a complete lockfile. |
| One worker-wide cold-install lock | Approved | Shared-store correctness outweighs unmeasured parallel cold-install throughput. |
| Shared immutable tools; workspace project state | Approved | Reuses expensive downloads while isolating mutable repository dependencies. |
| Diagnostic-only project remedies and Git limitation | Approved | Makes readiness truthful without adding task execution or Git synchronization. |
| Coordinated hard cut | Approved | A controlled fleet does not justify permanent dual configuration semantics. |

## Alternatives considered

### Ephemeral LXC or job container

This provides stronger isolation, but the environment is trusted and the actual problem is version selection. It introduces Proxmox lifecycle, identity bootstrap, orphan recovery, image maintenance, and cold-cache latency without a present requirement.

### Separate mise configuration

A committed `mise.toml` plus rexec configuration is conventional, but the selected design requires one repository configuration file. Embedding a validated mise subset in `.rexec.toml` preserves broad backend support without duplicate authority.

### Rexec-owned acquisition abstraction

This would hide mise terminology but duplicate backend identifiers, options, dependency ordering, validation, and compatibility behavior. One known implementation does not justify a second generalized API.

### Arbitrary install or project-bootstrap commands

This reaches every possible tool and dependency manager, but it makes rexec responsible for shell semantics, idempotence, partial failure, upgrades, and task execution. Typed acquisition plus display-only remedies is the proportionate boundary.

### Per-repository or per-invocation tool stores

These avoid shared identity but repeatedly download identical exact versions. The trusted worker and receipt validation make worker-wide immutable sharing simpler and faster.

### Legacy compatibility window

This permits gradual migration but preserves user configuration, probe-only tooling, fallback semantics, and ambiguous guarantees. It also creates a second future breaking event. The controlled pre-1.0 fleet supports a clearer hard cut.

### Absorb Git synchronization into this design

Git objects and history could make more gates remotable, but their state, dirty-tree, worktree, transfer, and authority semantics are independent from tool selection. Diagnostics close the misleading behavior while preserving that problem for a focused design.

## Complexity disposition

### Retained

- Pinned mise contract — required for broad exact-version acquisition.
- Mandatory schema-versioned root configuration — required for explicit repository authority.
- Worker-wide cold-install lock — required for shared-store correctness.
- Persistent shared installations and caches — required for warm execution.
- Diagnostic-only project requirements — required for truthful readiness.

### Deferred

- OCI execution — reconsider after a demonstrated system-library conflict.
- Resident worker daemon — reconsider after measured control latency or lifecycle gaps.
- Per-tool locks — reconsider after measured cold-install contention.
- Automatic project bootstrap — reconsider through a separately approved design.
- Remote Git context — reconsider through a separately approved synchronization design.
- Artifact mirroring and full lock metadata — reconsider after an upstream availability or mutability incident.
- Automatic garbage collection — reconsider after measured disk pressure.

### Rejected

- Per-invocation LXC provisioning.
- User-level rexec configuration and automatic local fallback.
- Separate committed mise configuration.
- Rexec-owned duplication of mise's acquisition API.
- Arbitrary installer and bootstrap scripts.
- Per-repository or per-invocation copies of immutable tool versions.
- Legacy compatibility parsing.

### Preserved extension seams

- Structured tool declarations can carry stronger backend-specific verification metadata.
- Install locking can become per-tool behind the same convergence phase.
- A problematic backend can receive isolated storage without changing the common model.
- OCI execution and Git context remain independent capabilities rather than hidden partial implementations.

## Unresolved decisions

### Blocking

None.

### Non-blocking

- Select the exact pinned mise release during specification or implementation verification.
- Formalize precise error wording and existing exit-code mapping without changing the pre-command failure boundary.
- Select initial LXC disk allocation operationally; capacity is expandable and does not affect architecture.
- Plan the coordinated multi-repository rollout after specification approval.
- Define cleanup thresholds only after storage measurements establish a trigger.

## Downstream impact

- The former `docs/specs/remote-execution.md` was materially stale and has been fully superseded by `docs/specs/rexec-tool.md` and `docs/specs/rexec-worker-lxc.md`.
- `docs/usage.md`, embedded help, configuration scaffolding, and the deployed LXC documentation will require synchronization after specification and implementation.
- Existing repository `.rexec.toml` files require coordinated hard-cut migration.
- Open issues #2 and #5 remain candidates for an independent Git-context design after their diagnostic portions are addressed.
- Issue #3 is superseded by the new configuration scaffold.
- Issue #4's false-readiness behavior is addressed through diagnostic-only project requirement declarations; automatic bootstrap remains outside this design.

## Sources

### Repository and live-state evidence

- `docs/usage.md` — current v0.1.3 behavior and CLI surface.
- `docs/usage.md` — current CLI and configuration surface.
- `internal/workspace/workspace.go` — existing Git-root discovery.
- `internal/config/load.go` — current layered optional configuration.
- `docs/handoff/deployed.md` — deployed worker identity.
- `../operations/infrastructure/servers/build-host/rexec/CLAUDE.md` — owning LXC deployment and recovery documentation.
- [Issue #2](https://github.com/L3DigitalNet/remote-execution/issues/2) — Git worktree context gap.
- [Issue #3](https://github.com/L3DigitalNet/remote-execution/issues/3) — misleading UV environment recommendation.
- [Issue #4](https://github.com/L3DigitalNet/remote-execution/issues/4) — excluded project dependency readiness gap.
- [Issue #5](https://github.com/L3DigitalNet/remote-execution/issues/5) — ordinary checkout Git-context gap.

### External evidence

- [Mise dev tools](https://mise.jdx.dev/dev-tools/) — on-demand exact tool activation and installation.
- [Mise backends](https://mise.jdx.dev/dev-tools/backends/) — typed acquisition ecosystems.
- [Mise registry](https://mise.jdx.dev/registry.html) — backend-qualified identifiers outside shorthand mappings.
- [Mise HTTP backend](https://mise.jdx.dev/dev-tools/backends/http.html) — direct artifact and checksum metadata.
- [Mise lockfiles](https://mise.jdx.dev/dev-tools/mise-lock.html) — stronger artifact identity deliberately not duplicated wholesale in `.rexec.toml`.

## Spec-authoring handoff

- Design brief: `docs/designs/2026-08-09-lxc-toolchain-environments-design.md`
- Operation: `create`
- Status: `approved`
- Problem and outcome: Explicit rexec invocations need conflict-free exact repository tool versions on the trusted dedicated worker while preserving fast warm reuse.
- Scope boundary: One mandatory root config, automatic typed user-space tool convergence, shared immutable installs, workspace dependency diagnostics, and remote-only execution; no task engine, Git synchronization, daemon, or ephemeral job environment.
- Selected design: A pinned mise-backed multi-version environment selected from `.rexec.toml`, converged under one worker-wide cold-install lock, then activated for the remote command.
- Approved consequential decisions:
  - Mandatory Git-root configuration with no user rexec config.
  - Remote-only rexec with direct local commands outside rexec.
  - Exact backend-qualified tool declarations and automatic cold installation.
  - Shared immutable tool store with workspace-isolated mutable dependencies.
  - Diagnostic-only project remedies and Git-context limitation.
  - Coordinated hard-cut migration without legacy execution semantics.
- Agent-applied defaults:
  - Root config may be dirty or untracked but must be a regular file.
  - Full declared tool set converges per invocation.
  - Cold-install lock waits visibly; cleanup remains pressure-driven.
- Assumptions:
  - Exact versions meet the current conflict-avoidance objective.
  - Disk can expand before retained versions create pressure.
  - The controlled repository fleet can migrate together.
- Blocking decisions: none
- Non-blocking matters:
  - Pin the exact mise release and formalize error mapping downstream.
  - Select disk size and rollout sequence operationally.
  - Define cleanup thresholds only from measured pressure.
- Downstream impact:
  - The two target specifications now formalize this design; `docs/usage.md`, help, LXC documentation, and adopting repository configs remain stale until implementation.
- Material source artifacts:
  - `docs/specs/rexec-tool.md`
  - `docs/specs/rexec-worker-lxc.md`
  - `internal/config/load.go`
  - `internal/workspace/workspace.go`
  - `docs/handoff/deployed.md`
  - GitHub issues #2 through #5
