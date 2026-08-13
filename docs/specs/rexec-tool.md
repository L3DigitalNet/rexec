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
| 0.2 | 2026-08-10 | Codex | Resolve exit-status collisions and `.rexecignore` migration; make retained CLI, process, cancellation, redaction, rollout, and acceptance contracts explicit. |
| 0.3 | 2026-08-10 | Codex | Pin mise v2026.8.3, align core/backend declaration grammar, and close residual CLI, pull-cancellation, migration, and acceptance ambiguity. |
| 0.4 | 2026-08-10 | Codex | Specify cancellation statuses, SSH schema/defaults, job precedence, and management mutation boundaries; align the worker-owned mise pin. |
| 0.5 | 2026-08-10 | Codex | Bound SSH controls, align effective transport acceptance, and make cancellation state and verification explicit. |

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

Released `rexec` v0.1.3 is a compiled Go CLI with eleven internal packages. It supports SSH/rsync execution, local fallback, optional user and repository configuration, Fedora and Debian package setup, CPU-aware command rewriting, explicit artifact pulls, cleanup, diagnostics, and correlated history. The live target is the Debian 13 `rexec` worker. This behavior remains deployed until the hard-cut release is installed.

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
| G-002 | Support common and niche exact-version tools without a rexec-owned catalog. | Core and backend-qualified declarations converge and activate through the pinned worker mise contract. | FR-004, IR-002, IR-003 |
| G-003 | Preserve authoritative local work and observable remote execution. | Dirty/untracked files, deletions, cwd, streams, status, explicit pulls, and caller-authoritative CPU use behave as specified. | FR-007 through FR-013, FR-018 |
| G-004 | Make readiness and limitations truthful. | Checks distinguish tools, project dependencies, and whether the Git context is absent by default or present under the schema-valid opt-in. | FR-014 through FR-017 |

> §5 is omitted at the Standard profile because the single-user tool has no additional stakeholder roles.

## 6. Glossary

| Term | Definition | Notes / Not to be confused with |
| --- | --- | --- |
| Command start | The point at which the user's requested process may have begun on the worker. | Baseline checks, convergence, and synchronization are pre-command phases. |
| Command outcome reason | The correlated record classification that states whether a returned status came from the requested command or from a rexec failure. | Required to disambiguate numeric status collisions; the POSIX status alone is not globally unique. |
| Exact tool declaration | An unqualified pinned-mise core tool name or an explicitly backend-qualified non-core identity, plus one immutable version and required verification metadata. | Floating channels, ranges, and registry shorthand for non-core tools are invalid. |
| Project requirement | A path whose presence indicates project dependencies are ready, relative to the mirror or to a worker root named by a leading `{remote_state}`/`{remote_cache}` placeholder. | Its remedy is display-only text, never executable configuration; a placeholder outside the leading path component is rejected. |
| Root configuration | The regular `.rexec.toml` found at the discovered Git root. | No parent, user, or implicit configuration participates. |
| Workspace | The worker-side mirror and mutable project state derived from stable local repository identity. | It excludes Git metadata and shared immutable tool installations. |

## 7. Requirements

### 7.1 Functional Requirements

| ID | Requirement | Rationale | Acceptance Criteria | Priority |
| --- | --- | --- | --- | --- |
| FR-001 | The system shall reject invocation outside a Git worktree, with no requested command started. | Repository identity and root configuration are mandatory. | An invocation from a non-worktree returns a classified client error without SSH command execution. | Must |
| FR-002 | The system shall require `.rexec.toml` to be a regular file at the discovered Git root. | Repository intent must be explicit and local to the authority boundary. | Missing, parent-only, user-only, or symlinked configuration is rejected; dirty or untracked regular configuration is accepted. | Must |
| FR-003 | The system shall validate the declared schema and reject unsupported versions, unknown unsafe structure, floating tool versions, incomplete tool metadata, escaping project paths, invalid sync or pull paths, legacy configuration, and any root `.rexecignore` before remote mutation. A legacy or `.rexecignore` rejection shall name the offending file/key and the schema-1 migration target; doctor shall report an existing user configuration as present but inactive. | Invalid or obsolete intent must fail closed without silently changing exclusions or authority. | Every rejected class returns an actionable validation error before SSH, rsync, setup, or command execution; a `.rexecignore` fixture names `[sync].exclude`, and an inactive user-config fixture is reported without contributing values. | Must |
| FR-004 | The system shall resolve each `[tools]` declaration to one exact environment request, including required ecosystem runtime dependencies. Pinned-mise core tools use their documented unqualified names; Aqua, GitHub, Cargo, npm, pipx, Go-module, gem, and HTTP tools use explicit backend-qualified identities. | Common runtimes must follow the pinned core grammar while niche tools need deterministic backend selection. | Every documented core name resolves only to its v2026.8.3 core backend; each supported qualified backend resolves deterministically; registry shorthand, floating versions, missing runtime dependencies, and unsupported identities return a declaration-specific validation error. | Must |
| FR-005 | The system shall validate the worker baseline and compatible pinned mise contract, then converge the complete declared tool set before synchronization and command start. | Every command needs one validated environment. | A cold invocation installs and validates all missing tools; a warm invocation performs no shared-store mutation. | Must |
| FR-006 | The system shall never execute the requested command locally or automatically retry it after a remote failure. | Execution location and side effects must be unambiguous. | Offline, convergence, sync, command, transport, and pull failures produce zero local starts and end in the specified classified phase/outcome. | Must |
| FR-007 | The system shall derive a stable remote workspace identity from the canonical repository root and the unsanitized local source-host identity without exposing an unsafe path. | Mirrors must be reusable and collision-resistant. | Repeated invocations for the same canonical root/host map to one contained path; a different canonical root or unsanitized host maps to a different tested identity. | Must |
| FR-008 | The system shall synchronize saved tracked, modified, and untracked source content as a stable delta while excluding `.git` (unconditionally, matching both a directory and a worktree pointer file), the repository-local rexec record directory, compiled platform-specific defaults, and schema-1 `[sync].exclude` entries. `.rexecignore` is not a target input and blocks migration under FR-003. | The remote command must see the current saved worktree without treating Git as transport or silently weakening prior exclusions. | The final remote mirror contains saved dirty/untracked content and deletions, omits every mandatory/configured exclusion, and no unstable source snapshot reaches command start. | Must |
| FR-009 | The system shall preserve the caller's repository-relative working directory on the worker. | Subdirectory commands must retain their context. | A nested invocation observes the equivalent remote directory. | Must |
| FR-010 | The system shall forward standard input in argv and `--shell` modes, stream remote standard output/error, honor supported cancellation in every phase, and return the requested command's representable exit status unchanged except for the pull-only outcome governed by FR-013. Setup shall request a TTY only when stdin is a terminal; unattended setup shall use no TTY and fail fast rather than prompt indefinitely. | Interactive and piped callers need transparent, interruptible process behavior. | Piped bytes arrive unchanged; interleaved output is preserved; caller cancellation terminates validation, cold-lock wait, convergence, sync, command, or pull promptly with the recorded phase; non-zero command status passes through unchanged; setup TTY allocation follows stdin mode. | Must |
| FR-011 | The system shall classify transport loss after possible command start as completion unknown and shall not pull artifacts or rerun the command. | Duplicate side effects and misleading artifacts must be prevented. | A killed SSH transport yields the reserved completion-unknown outcome and one correlated diagnostic. | Must |
| FR-012 | The system shall pull only explicitly requested workspace-relative artifacts after a completed remote command. | Remote state is cache unless deliberately retrieved. | Valid files/directories are copied; traversal, reserved roots, and symlink escapes are rejected. | Must |
| FR-013 | The system shall preserve the remote command's failure status when artifact retrieval fails or is cancelled and shall use client status `24` when retrieval alone fails or is cancelled after command success. Pull cancellation records `pull_cancelled`; already created or overwritten local artifact bytes remain for explicit caller inspection and are never deleted automatically. | The primary failure must not be hidden and local source must not be destructively rolled back. | Command failure plus pull failure/cancellation returns the command status and both reasons; pull-only failure/cancellation returns `24` and its pull reason; pre-existing unrelated local files remain unchanged and any partial requested artifact is reported rather than silently removed. | Must |
| FR-014 | The system shall report missing `[project.requirements]` paths in `doctor` and `setup --check`, displaying the configured remedy without parsing or executing it. | Tool readiness must not imply project dependency readiness. | Missing and present paths produce truthful read-only results; remedy bytes never reach a shell. | Must |
| FR-015 | The system shall state in help and doctor whether remote Git metadata is absent, which it is unless the repository declares the schema-valid `[sync].git_context` opt-in, and shall warn on a direct Git command without blocking context-free Git invocations. Under the opt-in the system shall materialize a sanitized read-only Git context, prove before command start that it describes the synchronized revision, and refuse any `--pull` artifact rooted at the Git metadata directory so that no worker-side Git write can reach the authoritative local metadata. | Known Git limitations must be visible, and lifting one must not weaken local authority. | With the opt-in absent, help and doctor name the absent metadata boundary and the warning directs the caller to run Git locally; with it declared, both surfaces report the context as present and the warning names its read-only limit instead. A direct `git --version` emits the contextual warning, executes remotely, and returns Git's status in both states; no warning claims shell/indirect Git detection. Under the opt-in, remote history, ref, and index reads succeed against the synchronized revision, an unprovable context fails before command start, and `--pull .git` or any path beneath it is rejected as a client-usage error before any transfer. | Must |
| FR-016 | The system shall provide `config init`, `config show`, `setup`, `setup --check`, `setup --upgrade`, `doctor`, `sync`, `path`, and workspace-scoped `clean` operations under the target contract. `config init` writes only root `.rexec.toml` and replaces an existing file only with `--force`; `config show` and `path` are read-only and perform no local or remote mutation. | Users need explicit lifecycle and diagnostic controls. | Each operation accepts only IR-001 arguments, performs only its stated mutation class, and emits effective output consistent with schema-1 defaults; help and dispatch expose the same operation set. | Must |
| FR-017 | The system shall report which declared project dependency roots cleanup will require the user to recreate. | Cleanup consequences must be known before mutation. | Dry diagnostic output identifies affected roots and remedies; cleanup never executes remedies. | Must |
| FR-018 | The system shall derive the effective job count using `--jobs` over `[execution].jobs` over detected worker logical CPUs, export a positive result as `REXEC_JOBS`, and narrowly add supported concurrency flags only when the caller supplied no equivalent setting. `--no-auto-parallel` suppresses argv rewriting but not a known positive `REXEC_JOBS`; failed CPU detection with no explicit/configured count leaves the variable unset and disables rewriting, and failed xdist detection disables only pytest rewriting. | Remote compute should be usable without overriding caller intent or turning optional probes into command failures. | `make`/`gmake`/`ninja` receive `-j N`; `cmake --build` receives `--parallel N`; supported pytest forms receive `-n N` only when xdist is confirmed. Explicit equivalent settings remain byte-for-byte caller-authoritative. Go, Cargo, unknown commands, disabled rewriting, and pytest without confirmed xdist receive no argv rewrite; the precedence and probe-failure matrix produces the stated environment. | Must |

### 7.2 Non-Functional Requirements

| ID | Category | Requirement | Measurement / Acceptance Criteria | Priority |
| --- | --- | --- | --- | --- |
| NFR-001 | Integrity | The system shall use argument-safe process invocation and validated contained paths at every SSH, rsync, pull, cleanup, and tool declaration boundary. | Hostile arguments/newlines/metacharacters remain one intended argv/data value; traversal and symlink escapes fail before out-of-root read, write, delete, or activation. | Must |
| NFR-002 | Reliability | The system shall maintain a strict pre-command/possible-start/completed phase boundary for every outcome and honor caller cancellation in all phases. Cold-lock waiting is visible and continues until the lock is acquired or the caller cancels; a failed convergence is not automatically retried within the invocation. | Every injected fault/cancellation maps to one phase, releases owned locks safely, exposes no invalid tool identity, and never duplicates command execution. | Must |
| NFR-003 | Concurrency | The system shall prevent overlapping synchronization or command operations from corrupting one workspace while allowing independent workspaces and warm tool activations to proceed concurrently. | Deterministically overlapped same-workspace operations serialize without mirror/record corruption, while independent workspaces and a warm activation make progress. | Must |
| NFR-004 | Observability | The system shall create correlated phase history and append-only diagnostics without recording secret values, environment contents, caller argument values, `--shell` source, `--env` values, command output, or opaque errors that may embed them. Persisted command identity is limited to executable identity plus a redaction marker. | Every phase produces one correlated safe classification; distinctive secret markers in argv, shell source, environment values, output, and wrapped errors appear in neither persistent record. | Must |
| NFR-005 | Portability | The client shall run on supported Linux and macOS architectures while targeting a POSIX/Linux worker. | Every declared release artifact builds and starts on its named OS/architecture and completes the documented smoke contract against a compatible worker. | Should |
| NFR-006 | Performance | A warm invocation shall perform delta synchronization and shall not reinstall already validated exact tools. | A repeated unchanged invocation leaves the shared tool store byte/state-identical and transfers no unchanged source content; a changed invocation transfers only its delta. | Must |

### 7.3 Interface Requirements

| ID | Interface | Requirement | Contract / Format | Acceptance Criteria |
| --- | --- | --- | --- | --- |
| IR-001 | CLI execution | The system shall accept `rexec -- command [args...]` and `rexec --shell expression`. Run mode retains `--jobs`, `--no-auto-parallel`, repeatable `--env`, repeatable `--pull`, `--no-wait`, and `--version`. `-v`, `-vv`, and `-h`/`--help` are global and valid in run mode and on every subcommand. Subcommands retain `setup --check/--upgrade`, `sync --no-wait`, `clean --cache/--all/--no-wait`, `config init --force`, `config show`, `doctor`, `path`, and `help [topic]`. `--local`, `--remote-only`, fallback controls, user-level config init, and `config init --repo` shall not exist. | POSIX argv for direct mode; one explicit shell expression for shell mode; only the listed global and mode-specific options are accepted in their named scopes. | Generated help and parser inventory contain every retained option exactly once, reject every removed option, accept global options in all documented scopes, and reject mode-specific options outside their named mode/subcommand. |
| IR-002 | Root configuration | The system shall accept one schema-versioned TOML file containing `[remote]`, `[ssh]`, `[tools]`, `[provision.debian]`, `[project.requirements]`, environment, sync, logging, and execution declarations. Schema 1 requires `ssh.batch_mode = true`, `ssh.connect_timeout_seconds` in `1..600`, `ssh.server_alive_interval_seconds` in `1..3600`, and `ssh.server_alive_count_max` in `1..255`; zero, negative, false batch mode, and above-range values are rejected before transport. | `.rexec.toml`, schema `1`; unspecified operational values use schema-compatible compiled defaults shown by `config show`. | Valid and boundary fixtures round-trip to effective configuration; every invalid bound, unsupported field/version, or duplicate authority is rejected before SSH. |
| IR-003 | Tool declarations | The system shall accept v2026.8.3-documented unqualified core names and explicit backend-qualified Aqua, GitHub, Cargo, npm, pipx, Go-module, gem, and HTTP identities with exact versions and backend-specific source/integrity fields. | Validated subset of mise v2026.8.3; registry shorthand is prohibited for non-core tools; HTTP artifacts require checksum metadata. | Valid core and qualified declarations round-trip to the expected canonical identity; floating/incomplete/unsupported declarations and non-core shorthand fail with declaration-specific errors before worker mutation. |
| IR-004 | Transport | The system shall call system OpenSSH using the configured alias and rsync over SSH without interpreting SSH endpoint details itself. | SSH alias is the only rexec-owned destination field. | Every transport process receives the configured alias as one destination argv element and the effective validated schema-1 SSH options; a live alias resolves to the intended worker and no endpoint parsing occurs in rexec. |
| IR-005 | Process result | The system shall stream bytes and return a completed requested command's representable status unchanged, including values also used for rexec failures. Rexec failures use `2` usage, `3` check drift, `20` worker unavailable, `21` client/configuration or cancellation before command start, `22` synchronization, `23` completion unknown after possible command start or command-phase cancellation, `24` pull-only failure/cancellation, and `25` setup/environment unsatisfied. The correlated command outcome reason, not the numeric status alone, disambiguates a collision. | POSIX status plus versioned diagnostic reason taxonomy; `command_exit`, `pre_command_cancelled`, `completion_unknown_cancelled`, and `pull_cancelled` identify the cancellation/pass-through outcomes. | A requested command exiting with each listed value returns that same value with reason `command_exit`; pre-command cancellation returns `21`/`pre_command_cancelled`; cancellation after possible command start returns `23`/`completion_unknown_cancelled` without pull or retry; each other rexec failure returns its listed value with its non-command reason. |

### 7.4 Data Requirements

| ID | Data Entity | Requirement | Validation Rules | Ownership |
| --- | --- | --- | --- | --- |
| DR-001 | Effective configuration | The system shall derive it solely from root `.rexec.toml` and compiled schema defaults. | No home-directory file, environment override, parent file, or `.rexecignore` may contribute persistent configuration; a present `.rexecignore` fails closed under FR-003 until migrated to `[sync].exclude`. | Rexec client. |
| DR-002 | Workspace mirror | The system shall treat it as disposable execution state and delete only within its validated remote workspace root. | Stable identity, mandatory excludes, containment, and lock ownership apply. | Worker workspace; local checkout remains authoritative. |
| DR-003 | Execution records | The system shall retain bounded `history.jsonl` and append-only correlated `diagnostics.log` under the repository-local rexec state directory. Diagnostics have no automatic size bound in this release and may be manually removed while no invocation is writing them. | Records have schema/version, execution identity, phase, outcome, timing, and the NFR-004 redaction contract; they never persist caller argument values, shell source, environment values, command output, or opaque secret-bearing errors. | Rexec client. |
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

The configuration model is schema-versioned TOML. Schema `1` contains a required integer `schema`, required `[remote].host`, bounded `[ssh]` connection/keepalive controls, optional bounded operational sections, a `[tools]` map keyed by v2026.8.3-documented unqualified core name or explicit qualified non-core identity, a Debian package list, and a map of project requirement paths to display-only remedy records, each path relative to the mirror or to the worker root named by a leading `{remote_state}` or `{remote_cache}` placeholder — the same placeholders `[env]` expands. Unknown fields are rejected where accepting them could conceal misspelled intent.

Execution history uses versioned JSON Lines records keyed by an execution correlation identifier. Diagnostics are append-only text records carrying the same identifier. Both preserve phase, outcome/reason, and timings. Their command summary contains executable identity plus a redaction marker only; caller argument values, `--shell` source, `--env` values, command output, and opaque error text that may embed them are never persisted.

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
| AW-005 | `rexec config init` | Write only root `.rexec.toml`; refuse to replace an existing file unless `--force` is explicit. | No worker or other local path is mutated. |
| AW-006 | `rexec config show` or `rexec path` | Resolve and print effective configuration or the contained remote workspace path without mutation. | No local file, SSH process, or remote path is mutated. |

### 10.3 Edge Cases

| ID | Edge Case | Expected Behavior |
| --- | --- | --- |
| EC-001 | Source changes during synchronization. | Retry bounded convergence; if no stable snapshot is reached, fail before command start. |
| EC-002 | The same exact tool is declared by concurrent workspaces. | One cold install may occur; waiters validate and reuse the completed receipt. |
| EC-003 | The remote command exits with a numeric status also used by a rexec failure. | Return the command status unchanged and persist `command_exit`; callers that need disambiguation consult the correlated reason rather than the status alone. |
| EC-004 | Transport disappears after possible command start. | Report completion unknown, do not pull, and do not retry locally or remotely. |
| EC-005 | A direct Git invocation is context-free. | Emit the contextual warning but permit the command. |

### 10.4 State Transitions

```mermaid
stateDiagram-v2
    [*] --> Validating
    Validating --> Converging : config valid
    Validating --> Failed : invalid or cancelled
    Converging --> Syncing : baseline and tools valid
    Converging --> Failed : error or cancelled
    Syncing --> Running : stable snapshot
    Syncing --> Failed : error or cancelled
    Running --> Pulling : command completed
    Running --> Unknown : transport lost or caller cancelled
    Pulling --> Completed : pulls completed or classified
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
| ERR-007 | Artifact pull fails or is cancelled after command completion | Preserve a failing command status; otherwise return `24`. Leave any created/overwritten requested artifact bytes in place and report `pull_failure` or `pull_cancelled`. | Pull path, phase, elapsed time, and safe reason recorded. | Inspect/remove any reported partial artifact, correct the cause, and retry the appropriate operation explicitly. |
| ERR-008 | Caller cancels before command start | Terminate the current validation, lock-wait, convergence, or synchronization operation promptly without starting the command; return `21`/`pre_command_cancelled`. | Correlated pre-command cancellation reason, distinct from worker unavailability. | Reinvoke explicitly after inspecting any reported inactive residue. |
| ERR-009 | Caller cancels after possible command start and before command completion is observed | Terminate transport promptly, return `23`/`completion_unknown_cancelled`, and do not pull or rerun because command completion is unknown; pull-phase cancellation after observed completion is governed by ERR-007. | Correlated possible-start cancellation records the completion-unknown boundary. | Inspect worker state before an explicit manual retry. |

### 12.2 Retry and Idempotency

Repository snapshot convergence retries up to the schema-compatible `max_sync_passes` default shown by `config show`. The cold-install lock waits visibly without a time limit but all waits and pre-command phases honor caller cancellation. A failed tool convergence is not automatically retried within the same invocation; a later invocation may retry idempotently. Configuration errors, command failures, and completion-unknown outcomes are never automatically retried. The user command has no assumed idempotency.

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

No secret values are part of `.rexec.toml`. SSH credentials remain owned by OpenSSH. Repository files marked by mandatory or `[sync].exclude` exclusions must not be synchronized. Persistent records must not capture caller argument values, `--shell` source, `--env` values, environment contents, command output, or opaque errors that may embed them.

### 13.4 Sensitive Data

| Data | Classification | Storage | Transmission | Retention |
| --- | --- | --- | --- | --- |
| Repository source | Internal | Local checkout and disposable worker mirror | SSH/rsync | Worker workspace until explicit cleanup. |
| Execution metadata | Internal | Repository-local rexec records | Not transmitted except through normal repository handling | Bounded history; append-only diagnostics without an automatic bound in this release. |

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
| Security | Quoting, containment, secret-carrier redaction, remedy non-execution, and exclusion migration | Critical misuse cases, including argv, shell source, environment values, and `.rexecignore` fail-closed behavior | Yes |
| Regression | Legacy criteria owned below plus SPEC-8T82 §17.3 | Criteria 01 through 35 are covered exactly once across the two specifications | Yes |

### 17.3 Requirement-to-Test Traceability

| Requirement ID | Test / Verification Method | Status |
| --- | --- | --- |
| FR-001 | Non-worktree, no-SSH contract case | Not Started |
| FR-002 | Root regular-file and dirty/untracked config cases | Not Started |
| FR-003 | Invalid/legacy config, `.rexecignore`, and inactive user-config cases | Not Started |
| FR-004 | Exact backend/runtime resolution fixtures | Not Started |
| FR-005 | Cold/warm compatibility and convergence integration | Not Started |
| FR-006 | Local-start canary across every fault class | Not Started |
| FR-007 | Canonical root/source-host identity and containment properties | Not Started |
| FR-008 | Dirty/untracked/deletion/exclusion/unstable-tree synchronization | Not Started |
| FR-009 | Nested working-directory integration | Not Started |
| FR-010 | stdin/output/status/TTY and phase-cancellation integration | Not Started |
| FR-011 | Killed-transport completion-unknown integration | Not Started |
| FR-012 | Pull file/directory/traversal/symlink contract | Not Started |
| FR-013 | Command-plus-pull and pull-only status/reason contract | Not Started |
| FR-014 | Project requirement/remedy non-execution contract (`TestDoctorDisplaysRemediesWithoutExecutingThem`, `TestSetupCheckReportsRequirementDrift`, `TestSetupAppliesWithMissingRequirementNeverExecutesRemedy` in `cmd/rexec/manage_test.go`); requirement roots outside the mirror (`TestDoctorProbesRequirementsRootedOutsideTheMirror`, `TestSetupCheckReportsDriftForARequirementOutsideTheMirror`, `TestCleanConsequencesForRequirementsOutsideTheMirror` in `cmd/rexec/manage_test.go`) | Complete |
| FR-015 | Help/doctor/direct-Git warning contract | Not Started |
| FR-016 | Complete management CLI inventory and mutation boundaries | Not Started |
| FR-017 | Cleanup impact/remedy reporting | Not Started |
| FR-018 | CPU environment and caller-authoritative rewrite matrix | Not Started |
| NFR-001 | Hostile argv/path containment properties and integration | Not Started |
| NFR-002 | Phase fault/cancellation matrix and duplicate-start canary | Not Started |
| NFR-003 | Deterministic workspace/warm-activation concurrency and race gate | Not Started |
| NFR-004 | Correlation and persistent secret-marker redaction matrix | Not Started |
| NFR-005 | Supported release build and smoke matrix | Not Started |
| NFR-006 | Warm store and rsync-delta external inspection | Not Started |
| IR-001 | Generated help/parser exact inventory comparison | Not Started |
| IR-002 | Schema-1 round-trip/default contract fixtures | Not Started |
| IR-003 | Supported backend and invalid declaration fixtures | Not Started |
| IR-004 | Fake-process argv plus live alias smoke | Not Started |
| IR-005 | Every rexec status/reason and colliding command-status fixture | Not Started |
| ERR-008 | Pre-command phase-cancellation matrix asserts `21`/`pre_command_cancelled` and zero command starts | Not Started |
| ERR-009 | Possible-start cancellation asserts `23`/`completion_unknown_cancelled`, no pull, and no retry | Not Started |
| DR-001 | Configuration authority and `.rexecignore` rejection fixture | Not Started |
| DR-002 | Workspace schema/containment/cleanup inspection | Not Started |
| DR-003 | Record schema, history rotation, diagnostic retention, and redaction | Not Started |
| DR-004 | Worker receipt identity/schema validation | Not Started |

Legacy acceptance criteria are retained as traceable historical identifiers. “Replaced” means the approved target deliberately changes the old expectation.

| Legacy Criterion | Target Disposition |
| --- | --- |
| 01–04 | Dirty/untracked input, deletion propagation, Git exclusion, and working-directory preservation are retained by FR-008 and FR-009. |
| 05–06 | Exit status and output streaming are retained by FR-010 and FR-013. |
| 08–10 | Incremental synchronization, bounded cleanup, and workspace serialization are retained across FR-007, FR-008, and NFR-003. |
| 11 | Local fallback is replaced: worker unavailability now fails before command start. |
| 12 | The optional remote-only policy is replaced: remote-only is the sole rexec policy. |
| 13–18 | Completion uncertainty, artifact pull, exclusions, stable snapshots, unstable-tree failure, and no retry after command failure are retained by FR-008 and FR-011 through FR-013. |
| 19–22 | CPU detection and caller-authoritative tuning are retained by FR-018. |
| 23 | The local-fallback rewrite criterion is superseded because rexec has no local execution path. |
| 30 | Self-sufficient help is retained by FR-015 and FR-016. |
| 31 | Scaffolding is replaced by mandatory root-only `config init` and effective `config show`. |
| 34 | Correlated best-effort execution records are retained by NFR-004 and DR-003. |

SPEC-8T82 §17.3 owns legacy criterion 07 plus criteria 24–29, 32, 33, and 35; the union of both tables covers criteria 01–35 exactly once.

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
| `ssh.batch_mode` | No | `true` | Pass `BatchMode=yes` so unattended authentication never prompts. |
| `ssh.connect_timeout_seconds` | No | `5` | Bound SSH connection establishment; valid range `1..600`. |
| `ssh.server_alive_interval_seconds` | No | `15` | Send transport keepalives; valid range `1..3600`. |
| `ssh.server_alive_count_max` | No | `3` | Declare transport loss after missed keepalives; valid range `1..255`. |
| `tools` | No | Empty | Complete exact tool environment requested for every invocation. |
| `provision.debian.packages` | No | Empty | Explicit system packages managed only by setup operations. |
| `project.requirements` | No | Empty | Readiness paths with display-only remedies, relative to the mirror or to a leading `{remote_state}`/`{remote_cache}` worker root. |
| `execution.jobs` | No | `0` (detect) | Positive configured job count below explicit `--jobs` precedence. |
| `execution.auto_parallel` | No | `true` | Enable conservative argv rewriting; `--no-auto-parallel` disables it per invocation. |
| Other operational sections | No | Schema defaults | Environment, synchronization, and logging controls exposed by `config show`. |

### 18.3 Deployment Flow

1. Implement and validate both specifications against a candidate worker baseline.
2. Provision the pinned mise baseline and validate worker health.
3. Produce migrated schema-1 bytes for every adopting repository in staging, preserve or deliberately set its `[ssh]` connection policy, transcribe every existing `.rexecignore` pattern into `[sync].exclude` in the same order, preserve each prior config byte sequence for rollback, and verify that the staged mirror withholds every previously excluded path; do not replace active files yet.
4. Build and verify the candidate binary, then validate every staged configuration against that candidate out of tree.
5. Run cold, warm, failure, cleanup, and rollback tests on the reference worker using the candidate and staged configurations.
6. In one maintenance transaction, install the candidate binary and replace every adopting configuration with its validated schema-1 bytes; do not support either mixed generation.
7. If any transaction or post-install acceptance step fails, restore the prior binary and every prior configuration byte sequence together, then verify the restored combination.

### 18.5 Observability

Each invocation records a correlation identifier, mode/subcommand, repository identity, remote alias, phase durations, command-start boundary, outcome, and classified reason. Diagnostics report lock waits, convergence work, missing project requirements, storage state, and Git limitations without recording caller argument values, shell source, environment values, command output, opaque secret-bearing errors, or full environment contents. Operational SLOs are established from measured p50/p95 sync, convergence, and compute phases rather than invented thresholds.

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
| OQ-001 | Which exact mise release is the initial worker compatibility pin? | Pin immutable mise v2026.8.3 and its bundled registry/core grammar. | No | Owner | MS-0 | Answered |
| OQ-002 | Which existing reserved client exit codes map to new configuration and convergence failures? | Configuration uses `21`; compatibility/convergence/setup unsatisfied uses `25`; colliding completed command statuses pass through and are disambiguated by `command_exit`. | No | Owner | MS-0 | Answered |

## Deviations Log

| ID | Spec Reference | Deviation | Reason | Approved? |
| --- | --- | --- | --- | --- |
| DEV-001 | None | No deviations recorded. | Initial authoring. | Yes |
| DEV-002 | NFR-005 | The Darwin/arm64 artifact is built and hash-recorded but never executed; the smoke contract runs on Linux/amd64 only. Permanent: the owner will never operate Apple hardware, so the next spec revision removes Darwin/arm64 from the supported matrix. | Owner decision at the v0.2.0 release (2026-08-10); recorded in `docs/evidence/rexec-v0.2/release-acceptance.md`. | Yes |
| DEV-003 | FR-011, ERR-005 | Post-start cancellation additionally drives a bounded best-effort remote kill of the command's recorded process group over a fresh SSH control command (group id reported in a stdout preamble consumed before streaming); classification remains completion-unknown. | sshd without a PTY does not signal the remote command on channel close; discovered in live acceptance (T13), evidence in `docs/evidence/rexec-v0.2/live-acceptance.md`. | Yes |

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
