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
    - https://github.com/L3DigitalNet/remote-execution/issues/9
    - https://github.com/L3DigitalNet/remote-execution/issues/10
    - https://github.com/L3DigitalNet/remote-execution/issues/11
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
| 0.6 | 2026-08-26 | Claude Code | Add compiled fleet defaults, descriptive routing declarations, nested-worktree mirror exclusion, lock holder visibility with `rexec status`, declared worker executables, and the `rexec history` reader from the 2026-08-26 fleet usage review. Clarified in review: FR-001 and C-001 are scoped to repository-dependent operations with the repository-independent help and version forms enumerated, the opt-in Git context is restated as sanitized, non-authoritative, and disposable rather than read-only, and the stale Git-metadata prohibitions in NG-005, WH-001, and Appendix B.2 are corrected now that FR-015 shipped in v0.3.0; status output and holder attribution narrowed after review. |
| 0.7 | 2026-08-26 | Claude Code | Govern mirror deletion: make every exclusion perishable so a locally removed directory is deleted from the mirror whatever it contains (FR-025, issue #10), hide rather than protect nested linked worktrees and purge their registered paths from the mirror on every synchronization (FR-026, issue #11), and distinguish mirror-side non-convergence from local churn with one bounded recovery removal before a path-naming exit `22` (FR-027, ERR-011, issue #9). Records the one residue that only `rexec clean` can remove: excluded content mirrored before its rule existed whose containing directories still exist locally. Corrected in review: the lifecycle sections are rebased on the released v0.3.0 baseline and the post-0.3.0 development build, with v0.4.0 named as the next release and every §17.3 row classified as retained baseline, shipped-after-0.3.0, or target scope; FR-027 and §12.2 now define pass accounting, including the one granted post-recovery pass and the penultimate-, final-, and single-pass boundaries in EC-016 through EC-018; and DEV-002 is applied, making Darwin/arm64 a build-only distribution tier with runtime acceptance restricted to Linux in NFR-005 and §18.1. All three corrections answer the 2026-08-26 cross-agent specification review. Completed before the v0.4.0 cut: §17.3 now names the requirement-level tests (package path and function name) for every post-0.3.0 and target-scope row, so the second Definition-of-Done item is satisfied; the mirror-deletion rows additionally cite the 2026-08-26 worker E2E recorded in `docs/handoff/bugs/009-mirror-exclude-rules-protected-content-from-delete.md`, with release proof still owed under `docs/evidence/rexec-v0.4/`. |
| 0.8 | 2026-08-27 | Claude Code | Add FR-028: on a connect-level reachability failure, `doctor` appends a `— tailnet: …` clause classifying the configured worker peer's state from a local, read-only, bounded `tailscale status --json` probe, diagnosis only and never changing the `[fail]` result or exit status (GitHub #12). §17.3 names the requirement-level tests. |

This specification is living until approved. Post-approval changes require a revision row and owner approval when they affect scope or behavior.

## 1. Purpose & Background

`rexec` lets a developer or coding agent run an explicit repository command on a trusted remote worker while the local checkout remains authoritative. Historically — this paragraph is background, not current state — the v0.1 tool synchronized saved working-tree files over rsync, executed through SSH, preserved remote caches, streamed output, and retrieved requested artifacts, but its optional layered configuration and automatic local fallback could not guarantee which environment an explicit invocation used and could not express exact versions for arbitrary repository tooling. The v0.2.0 hard cut of 2026-08-10 removed both, and v0.3.0 added the opt-in Git context; §3.1 records what is deployed now.

This specification states one contract for the whole release lineage, which makes remote intent and repository requirements unambiguous. Every clause below is normative whether the behavior is already deployed or still target scope; §17.3 classifies each requirement, and §3 names the released baseline and the next release. Every repository-dependent `rexec` invocation — remote execution and every management or diagnostic operation — starts inside a Git repository with one root `.rexec.toml`, runs only on the configured worker, converges the repository's exact declared user-space tools before command start, and never silently executes locally. The help and version forms enumerated in FR-001 are the only exceptions: they describe the tool itself and are answered before repository discovery. Direct commands remain ordinary local execution. This specification owns the client CLI, configuration, synchronization, command lifecycle, diagnostics, and client-side records; the worker baseline and shared installation store are governed by [SPEC-8T82](rexec-worker-lxc.md).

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
| NG-005 | Synchronize authoritative Git metadata — Git configuration, remotes, hooks, or credentials — to the worker, or pull any Git metadata back into the local repository. | Local Git authority and credential isolation must hold in every release; the sanitized disposable context FR-015 materializes is deliberately none of these. |
| NG-006 | Provide runner-grade isolation, multi-worker scheduling, or CI replacement. | The target is one trusted interactive worker. |

### 2.3 Won't Have in v1 (deferred — not never)

| ID | Deferred Capability | Why Deferred | Revisit When |
| --- | --- | --- | --- |
| WH-001 | Remote Git objects, references, and history. _Historical row: no longer deferred._ | The capability was deferred only while authority and worktree semantics were unresolved; issue #6 supplied the approved design and the `[sync].git_context` opt-in specified by FR-015 shipped in released v0.3.0 (`rev-307`). | Never: the ID is retained only as a historical identifier for the deferral, and FR-015 now owns the delivered behavior. |
| WH-002 | Automatic project dependency bootstrap. | Display-only remedies close false readiness without creating a task engine. | A separately approved bootstrap design exists. |
| WH-003 | OCI execution for system-library conflicts. | No repository has demonstrated the need. | A real project cannot run against the maintained LXC baseline. |
| WH-004 | Multiple workers or automatic cost-based routing. | The current use case has one dedicated worker. | Measured queueing or availability requires scheduling. |

### 2.4 Boundaries

| Boundary | Description |
| --- | --- |
| System owns | CLI behavior, `.rexec.toml` schema, local validation, workspace identity, synchronization orchestration, command lifecycle, artifact pull, diagnostics, and client records. |
| System depends on | Git root discovery, system `ssh` and `rsync`, OpenSSH alias configuration, and the worker contract in SPEC-8T82. |
| System does not own | Repository contents, SSH endpoint details beyond the alias, project dependency managers, Git object and worktree semantics beyond the disposable context FR-015 materializes, or the Proxmox/LXC lifecycle. |

## 3. Context

### 3.1 Current State

`rexec` v0.3.0 is released and installed. The v0.2.0 hard cut was released and rolled out to the fleet on 2026-08-10, removing local execution and layered configuration; v0.3.0 followed with the `[sync].git_context` opt-in (`rev-307`), the `--pull` refusal of the Git metadata directory, and project-requirement drift reporting. The workstation runs it through the clone-and-symlink install (`~/.local/bin/rexec` → this repository's `bin/rexec`), every adopting repository carries a committed schema-1 `.rexec.toml` (28 were migrated in the cutover and the 2026-08-26 fleet review counted 30 adopters), and the live worker is worker, an unprivileged Debian 13 container running the v0.2 baseline with pinned mise 2026.8.3. Source: [docs/STATUS.md](../STATUS.md) and [docs/handoff/deployed.md](../handoff/deployed.md).

The installed binary is a development build past the tag (`v0.3.0-44-grev-356`), not the v0.3.0 artifact itself. It carries the requirements added by revision 0.6 — FR-019 through FR-024, with their supporting CLI surfaces `status`, `routing`, `history`, and `version` — implemented but unreleased, so the published release channel and the fleet's older binaries do not have them. Two consequences are current state rather than target scope: an older binary rejects a configuration that declares the optional keys those requirements add, which is the incident recorded in `docs/handoff/deployed.md`, and FR-021 currently ships as an ordinary rsync exclusion rather than the hide rule this specification requires.

FR-025, FR-026, FR-027, ERR-011, and EC-011 through EC-018 are not implemented in any build.

### 3.2 Target State

The next release is v0.4.0. It publishes the post-0.3.0 work already in the development build and adds the mirror-deletion contract this revision specifies: perishable exclusions (FR-025), the nested linked-worktree purge and hide semantics (FR-021, FR-026), and the bounded single-recovery divergence contract with its pass accounting (FR-027, ERR-011, §12.2). Schema stays `1`; v0.4.0 adds no key beyond the optional ones already implemented, so migration is a binary install rather than a configuration cutover.

Because those optional keys are additive but not backward compatible, the rollout order is part of the release. A repository may take on a post-0.3.0 configuration shape only after the client that understands it is installed for every caller of that repository, in either of its two forms: declaring a key an older client rejects as unknown (`[routing]`, `[project].executables`), or relying on a compiled default an older client does not have — an older client requires `[remote].host` and rejects the configuration without it, and would resolve an omitted `[provision.debian].packages` as an empty list rather than the Appendix C baseline. The retained behavior of §7 that v0.4.0 does not explicitly change — synchronization, streaming, safety, and observability — stays as released.

### 3.3 Assumptions

| ID | Assumption | Impact if False |
| --- | --- | --- |
| A-001 | Exact declared versions are sufficient to prevent the observed repository tool conflicts. | Stronger artifact locking would need a separate revision. |
| A-002 | The controlled repository fleet can migrate configuration and binary versions in one maintenance window. Validated once by the 2026-08-10 cutover; retained because the v0.4.0 rollout depends on it again, this time with the client install ordered before any repository adopts a post-0.3.0 configuration shape. | A compatibility window would require owner approval and new requirements. |
| A-003 | Direct command execution is an adequate local path. | A future local execution feature would require an explicit new contract. |

### 3.4 Constraints

| ID | Constraint | Source |
| --- | --- | --- |
| C-001 | A repository-dependent invocation must start inside a Git worktree and find one regular `.rexec.toml` at its root; the FR-001 repository-independent help and version forms are exempt. | Approved design and user decision. |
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
| G-004 | Make readiness and limitations truthful. | Checks distinguish tools, project dependencies, declared worker executables, workspace contention, and whether the Git context is absent by default or present under the schema-valid opt-in. | FR-014 through FR-017, FR-022, FR-023 |

> §5 is omitted at the Standard profile because the single-user tool has no additional stakeholder roles.

## 6. Glossary

| Term | Definition | Notes / Not to be confused with |
| --- | --- | --- |
| Command start | The point at which the user's requested process may have begun on the worker. | Baseline checks, convergence, and synchronization are pre-command phases. |
| Command outcome reason | The correlated record classification that states whether a returned status came from the requested command or from a rexec failure. | Required to disambiguate numeric status collisions; the POSIX status alone is not globally unique. |
| Declared executable | A bare program name listed in `[project].executables` that must resolve with `command -v` on the worker under the converged tool activation PATH. | A presence contract only: rexec neither installs it nor pins its version, unlike an exact tool declaration. |
| Exact tool declaration | An unqualified pinned-mise core tool name or an explicitly backend-qualified non-core identity, plus one immutable version and required verification metadata. | Floating channels, ranges, and registry shorthand for non-core tools are invalid. |
| Git context | The sanitized, non-authoritative, disposable copy of objects, refs, HEAD, and the index materialized inside the worker mirror under the `[sync].git_context` opt-in. | Not a read-only mount and not a second authority: a worker-side write succeeds, is never pulled back, and is discarded when the context is re-materialized before the next command start. |
| Holder sidecar | The `<lock-path>.holder` JSON record naming the invocation that currently holds a workspace lock. | Descriptive only; the content-free `flock` file remains the truth of holding, and a sidecar beside an unlocked file is stale. |
| Mirror divergence | A synchronization that cannot converge because the mirror refuses a change the local tree is not making: a path re-sent on consecutive passes while its local counterpart is unchanged, or a directory the worker cannot delete. | Not local churn, which is the local tree changing under synchronization; the two share exit `22` but never share a diagnostic. |
| Perishable exclusion | An exclusion rule that withholds a path from transfer and protects it on the mirror only while the directory containing it still exists locally; it is ignored inside a directory the transfer is deleting. | Not a protection of the directory itself: an exclusion never keeps a mirror directory alive after its local parent is removed. |
| Project requirement | A path whose presence indicates project dependencies are ready, relative to the mirror or to a worker root named by a leading `{remote_state}`/`{remote_cache}` placeholder. | Its remedy is display-only text, never executable configuration; a placeholder outside the leading path component is rejected. |
| Root configuration | The regular `.rexec.toml` found at the discovered Git root. | No parent, user, or implicit configuration participates. |
| Routing declaration | A `[[routing.remote]]` or `[[routing.local]]` entry pairing a command with the reason it belongs on the worker or on the developer machine. | Documentation that rexec prints and never enforces; it is neither a policy engine nor an allowlist. |
| Workspace | The worker-side mirror and mutable project state derived from stable local repository identity. | It excludes the local repository's authoritative Git metadata and shared immutable tool installations; under the `[sync].git_context` opt-in it additionally carries the disposable Git context defined above. |

## 7. Requirements

### 7.1 Functional Requirements

| ID | Requirement | Rationale | Acceptance Criteria | Priority |
| --- | --- | --- | --- | --- |
| FR-001 | The system shall reject every repository-dependent invocation made outside a Git worktree, with no requested command started. Repository-dependent means run mode and every management or diagnostic operation FR-016 names except `version` and `help`. The repository-independent forms are exactly `-h`/`--help` in any scope including on a subcommand, `help [topic]`, bare `--version`, and `version`; the system shall answer them before repository discovery, so they succeed outside a worktree, create no repository or workspace state, and start no SSH, rsync, or other subprocess. | Repository identity and root configuration are mandatory for anything that reads or mutates repository, workspace, or worker state, while self-description must stay available to a caller who has not yet created a repository or a configuration. | A repository-dependent invocation from a non-worktree returns a classified client error without SSH command execution; each repository-independent form invoked from a directory outside any Git worktree exits `0`, prints its documented output, creates no file or directory, and starts no subprocess. | Must |
| FR-002 | The system shall require `.rexec.toml` to be a regular file at the discovered Git root. | Repository intent must be explicit and local to the authority boundary. | Missing, parent-only, user-only, or symlinked configuration is rejected; dirty or untracked regular configuration is accepted. | Must |
| FR-003 | The system shall validate the declared schema and reject unsupported versions, unknown unsafe structure, floating tool versions, incomplete tool metadata, escaping project paths, invalid sync or pull paths, legacy configuration, and any root `.rexecignore` before remote mutation. A legacy or `.rexecignore` rejection shall name the offending file/key and the schema-1 migration target; doctor shall report an existing user configuration as present but inactive. | Invalid or obsolete intent must fail closed without silently changing exclusions or authority. | Every rejected class returns an actionable validation error before SSH, rsync, setup, or command execution; a `.rexecignore` fixture names `[sync].exclude`, and an inactive user-config fixture is reported without contributing values. | Must |
| FR-004 | The system shall resolve each `[tools]` declaration to one exact environment request, including required ecosystem runtime dependencies. Pinned-mise core tools use their documented unqualified names; Aqua, GitHub, Cargo, npm, pipx, Go-module, gem, and HTTP tools use explicit backend-qualified identities. | Common runtimes must follow the pinned core grammar while niche tools need deterministic backend selection. | Every documented core name resolves only to its v2026.8.3 core backend; each supported qualified backend resolves deterministically; registry shorthand, floating versions, missing runtime dependencies, and unsupported identities return a declaration-specific validation error. | Must |
| FR-005 | The system shall validate the worker baseline and compatible pinned mise contract, then converge the complete declared tool set before synchronization and command start. | Every command needs one validated environment. | A cold invocation installs and validates all missing tools; a warm invocation performs no shared-store mutation. | Must |
| FR-006 | The system shall never execute the requested command locally or automatically retry it after a remote failure. | Execution location and side effects must be unambiguous. | Offline, convergence, sync, command, transport, and pull failures produce zero local starts and end in the specified classified phase/outcome. | Must |
| FR-007 | The system shall derive a stable remote workspace identity from the canonical repository root and the unsanitized local source-host identity without exposing an unsafe path. | Mirrors must be reusable and collision-resistant. | Repeated invocations for the same canonical root/host map to one contained path; a different canonical root or unsanitized host maps to a different tested identity. A linked `git worktree` has its own canonical root and therefore its own workspace identity, mirror, and lock file, so an invocation inside it neither shares nor serializes against the parent repository's workspace. | Must |
| FR-008 | The system shall synchronize saved tracked, modified, and untracked source content as a stable delta while excluding `.git` (unconditionally, matching both a directory and a worktree pointer file), the repository-local rexec record directory, compiled platform-specific defaults, and schema-1 `[sync].exclude` entries. Every one of those exclusions is perishable in the sense FR-025 defines, and the nested linked worktrees FR-021 and FR-026 govern are hidden rather than excluded. `.rexecignore` is not a target input and blocks migration under FR-003. | The remote command must see the current saved worktree without treating Git as transport or silently weakening prior exclusions, and an exclusion must never turn a local deletion into a permanent mirror orphan. | The final remote mirror contains saved dirty/untracked content and deletions, omits every mandatory/configured exclusion, retains no directory whose local counterpart the same synchronization deleted, and no unstable source snapshot reaches command start. | Must |
| FR-009 | The system shall preserve the caller's repository-relative working directory on the worker. | Subdirectory commands must retain their context. | A nested invocation observes the equivalent remote directory. | Must |
| FR-010 | The system shall forward standard input in argv and `--shell` modes, stream remote standard output/error, honor supported cancellation in every phase, and return the requested command's representable exit status unchanged except for the pull-only outcome governed by FR-013. Setup shall request a TTY only when stdin is a terminal; unattended setup shall use no TTY and fail fast rather than prompt indefinitely. | Interactive and piped callers need transparent, interruptible process behavior. | Piped bytes arrive unchanged; interleaved output is preserved; caller cancellation terminates validation, cold-lock wait, convergence, sync, command, or pull promptly with the recorded phase; non-zero command status passes through unchanged; setup TTY allocation follows stdin mode. | Must |
| FR-011 | The system shall classify transport loss after possible command start as completion unknown and shall not pull artifacts or rerun the command. | Duplicate side effects and misleading artifacts must be prevented. | A killed SSH transport yields the reserved completion-unknown outcome and one correlated diagnostic. | Must |
| FR-012 | The system shall pull only explicitly requested workspace-relative artifacts after a completed remote command. | Remote state is cache unless deliberately retrieved. | Valid files/directories are copied; traversal, reserved roots, and symlink escapes are rejected. | Must |
| FR-013 | The system shall preserve the remote command's failure status when artifact retrieval fails or is cancelled and shall use client status `24` when retrieval alone fails or is cancelled after command success. Pull cancellation records `pull_cancelled`; already created or overwritten local artifact bytes remain for explicit caller inspection and are never deleted automatically. | The primary failure must not be hidden and local source must not be destructively rolled back. | Command failure plus pull failure/cancellation returns the command status and both reasons; pull-only failure/cancellation returns `24` and its pull reason; pre-existing unrelated local files remain unchanged and any partial requested artifact is reported rather than silently removed. | Must |
| FR-014 | The system shall report missing `[project.requirements]` paths in `doctor` and `setup --check`, displaying the configured remedy without parsing or executing it. | Tool readiness must not imply project dependency readiness. | Missing and present paths produce truthful read-only results; remedy bytes never reach a shell. | Must |
| FR-015 | The system shall state in help and doctor whether remote Git metadata is absent, which it is unless the repository declares the schema-valid `[sync].git_context` opt-in, and shall warn on a direct Git command without blocking context-free Git invocations. Under the opt-in the system shall materialize a sanitized, non-authoritative, disposable Git context: only objects, refs, HEAD, and the index are transferred under an allow-list, and Git configuration, remotes, hooks, and logs are never sent. Worker-side mutation of that context is permitted and shall never reach the local repository, because the transfer is one-way, the system shall refuse any `--pull` artifact rooted at the Git metadata directory, and the system shall delete, re-materialize, and prove the context against the synchronized revision before every command start. The system shall not claim read-only enforcement at the worker's operating-system boundary, which it does not have: the requested command runs as the account that owns the context. | Known Git limitations must be visible, and lifting one must not weaken local authority. A read-only claim the worker cannot enforce would be relied on; the disposable contract states only what the one-way transfer, the pull refusal, and re-materialization actually enforce. | With the opt-in absent, help and doctor name the absent metadata boundary and the warning directs the caller to run Git locally; with it declared, both surfaces report the context as present and the warning states that history, refs, and the index are readable there while anything the command writes is discarded on the next synchronization. A direct `git --version` emits the contextual warning, executes remotely, and returns Git's status in both states; no warning claims shell/indirect Git detection. Under the opt-in, remote history, ref, and index reads succeed against the synchronized revision; no transferred path lies outside the objects/refs/HEAD/index allow-list; a remote command that commits, resets, or garbage-collects leaves local `.git` byte-identical and the next invocation still proves a consistent context; an unprovable context fails before command start; and `--pull .git` or any path beneath it is rejected as a client-usage error before any transfer, whether or not the opt-in is declared. | Must |
| FR-016 | The system shall provide `config init`, `config show`, `setup`, `setup --check`, `setup --upgrade`, `doctor`, `sync`, `path`, `status`, `routing`, `history`, `version`, and workspace-scoped `clean` operations under this specification's contract. `config init` writes only root `.rexec.toml` and replaces an existing file only with `--force`; `config show`, `path`, `status`, `routing`, `history`, and `version` are read-only and perform no local or remote mutation. `version` and `help` are the FR-001 repository-independent forms; every other operation in this list is repository-dependent and fails outside a Git worktree under FR-001. | Users need explicit lifecycle and diagnostic controls. | Each operation accepts only IR-001 arguments, performs only its stated mutation class, and emits effective output consistent with schema-1 defaults; help and dispatch expose the same operation set; `version` prints the identity `--version` prints. | Must |
| FR-017 | The system shall report which declared project dependency roots cleanup will require the user to recreate. | Cleanup consequences must be known before mutation. | Dry diagnostic output identifies affected roots and remedies; cleanup never executes remedies. | Must |
| FR-018 | The system shall derive the effective job count using `--jobs` over `[execution].jobs` over detected worker logical CPUs, export a positive result as `REXEC_JOBS`, and narrowly add supported concurrency flags only when the caller supplied no equivalent setting. `--no-auto-parallel` suppresses argv rewriting but not a known positive `REXEC_JOBS`; failed CPU detection with no explicit/configured count leaves the variable unset and disables rewriting, and failed xdist detection disables only pytest rewriting. | Remote compute should be usable without overriding caller intent or turning optional probes into command failures. | `make`/`gmake`/`ninja` receive `-j N`; `cmake --build` receives `--parallel N`; supported pytest forms receive `-n N` only when xdist is confirmed. Explicit equivalent settings remain byte-for-byte caller-authoritative. Go, Cargo, unknown commands, disabled rewriting, and pytest without confirmed xdist receive no argv rewrite; the precedence and probe-failure matrix produces the stated environment. | Must |
| FR-019 | The system shall supply compiled schema-1 defaults for `[remote].host` (`"rexec"`) and `[provision.debian].packages` (the baseline list in Appendix C), making both keys optional. A declared value replaces its compiled default outright: a declared package list is never merged with, appended to, or subtracted from the baseline, and an explicitly declared empty list is a declaration that yields no packages. `config show` labels each effective value's source `file` or `default`. The schema version stays `1`, and unknown-key and v0.1-key rejection is unchanged. | Thirty adopting repositories declare byte-identical values for both keys, so the fleet invariant belongs in compiled defaults rather than per-repository boilerplate; replacement keeps the effective set reviewable in one file. | A config declaring neither key resolves host `rexec` and the complete Appendix C list, each labelled `default`; a config declaring one package resolves exactly that package labelled `file`; `packages = []` resolves to no packages and is distinguished from an absent key; a declared host is labelled `file`; unknown keys and v0.1 keys still fail closed before SSH. | Must |
| FR-020 | The system shall accept an optional descriptive `[routing]` table holding the arrays of tables `[[routing.remote]]` and `[[routing.local]]`, each entry requiring a non-empty string `command` and a non-empty string `reason`, and shall never enforce, match against, warn about, or alter execution because of a routing declaration. `rexec routing` shall print the declared entries with every `[[routing.remote]]` entry before every `[[routing.local]]` entry and in declared order within each group, or print `no routing declared`, and shall exit `0`. | Routing intent currently lives in hand-written brief tables that drift; one greppable committed source can be cited instead of re-derived, and rexec acquires no policy scope by carrying it. | A fixture declaring both groups prints the remote entries first, then the local entries, each in declared order, and exits `0`; an absent or entry-free table prints `no routing declared` and exits `0`; a missing, empty, or non-string `command` or `reason`, and any unknown key in an entry, are rejected before SSH; a command declared under `[[routing.local]]` still executes remotely with an unchanged status when invoked through `rexec`. | Must |
| FR-021 | The system shall keep every linked `git worktree` whose path lies strictly under the canonical repository root out of the mirror, enumerating them locally with `git worktree list --porcelain` before synchronization. Each enumerated path shall be applied as a sender-side hide rule anchored at that repository-relative path: it is withheld from transfer and is deliberately **not** protected on the mirror, so a copy already present there is extraneous and is deleted by the same synchronization. This treatment is not configurable, cannot be waived or narrowed by `[sync].exclude`, and each applied rule is recorded at info level. The canonical root's own entry is not strictly under itself and hides nothing, and a linked worktree registered outside the canonical root produces no rule. FR-026 additionally purges these paths for the case a hide rule cannot reach. When the enumeration itself fails — `git worktree list --porcelain` cannot run or its output cannot be parsed — the system shall fail closed before synchronization, purge, or command start with the client failure status (`21`), naming the enumeration error, because an unknown hide set and purge list would let a nested checkout reach the mirror unnoticed. | Worktree dispatch is the fleet's dominant pattern, and a nested checkout such as `.claude/worktrees/<leg>` must never reach the parent workspace's mirror. Hiding rather than excluding is what lets an already-mirrored copy be removed instead of protected: an ordinary exclusion would keep the poisoned copy alive forever (issue #11). | A repository with a nested linked worktree produces a mirror containing no path under that worktree while retaining every other saved file; a mirror seeded with content under that path before the rule existed no longer contains it after one synchronization; a `[sync].exclude` fixture cannot re-admit it; a linked worktree outside the canonical root changes nothing; the info-level record names each hidden path; a repository whose worktree enumeration is made to fail exits `21` with no transfer, no purge, and no remote command started. | Must |
| FR-022 | The workspace lock shall remain a content-free advisory `flock` file, and the system shall additionally write the DR-005 sidecar `<lock-path>.holder` after acquisition and remove it at release. A reader shall attribute a sidecar to the current holder only when the lock is busy, the recorded pid is alive, and the sidecar is unchanged across the busy check; otherwise the holder shall be reported as unidentified. This attribution is best-effort: no protocol binds the sidecar to the `flock` owner, so a live non-rexec holder together with a stale sidecar from a crashed process of a still-live pid remains ambiguous and is documented as such rather than resolved. Removing a stale sidecar is owned solely by the acquiring path: `AcquireNotify` removes a stale sidecar before publishing its own, and no reading surface ever deletes one. `rexec status` shall print the workspace ID, the lock path, and the holder line (the attributed holder's fields, `unidentified`, or `free`), exit `0`, contact no worker, start no SSH process, mutate nothing — including never deleting a stale sidecar — and never hold the lock beyond that non-blocking try. The queued-invocation notice emitted by `rexec run` and by `rexec sync` shall name the holder's `invocation_id` and `started_at` when a sidecar is attributed to the current holder and shall otherwise name the lock path alone. A sidecar that cannot be written or removed shall not fail the invocation. | Contention is invisible today and agents infer it from worker process tables. Holder identity must be observable without making lock-file content the truth, which would leave a crashed writer's record indistinguishable from a live holder, and without overclaiming an attribution the protocol cannot actually guarantee. | With the lock held by a live rexec pid and an unchanged matching sidecar, `status` reports the holder's fields and a queued `run` and a queued `sync` each name that `invocation_id` and `started_at`; with the lock busy but the sidecar dead-pid, changed, or absent, `status` reports `unidentified` and no notice names a holder; with the lock free and a sidecar left behind, `status` reports `free`, ignores the sidecar, and never deletes it; `status` starts no SSH process, mutates nothing, and leaves the lock free; an unwritable sidecar path leaves the invocation's outcome unchanged. | Must |
| FR-023 | The system shall accept an optional `[project].executables` array of bare program names, each a non-empty string containing no path separator and rejected at configuration load otherwise, and shall verify them on the worker with `command -v` under the converged tool activation PATH. `rexec doctor` shall report a `required executables` check that emits `[fail]` and the verdict `not ready` when any declared executable is unresolvable. `rexec run` shall perform the same verification during the convergence phase, after tool activation and before taking the workspace lock and synchronizing, and shall exit `25` naming every missing executable together with the remedies `[tools]`, `[provision.debian].packages`, and the SPEC-8T82 worker baseline. In argv mode only, when `argv[0]` is a bare name that is neither a declared `[tools]` name nor a declared executable, the system shall resolve it the same way and, on failure, print exactly one warning line and proceed without changing the outcome; `--shell` mode is exempt, and a probe that cannot be run produces neither a warning nor a failure. | Exit `127` is the most common rexec-specific failure signature in fleet telemetry. A missing worker executable should be a `not ready` verdict before synchronization rather than a mid-run discovery, without turning an optional probe into a command failure. | A declared missing executable makes `doctor` print `[fail]` for `required executables` and the `not ready` verdict, and makes `rexec run` exit `25` before the lock, before synchronization, and with no command start, naming each missing name and all three remedies; a declared present executable passes both surfaces; an entry containing a path separator is rejected before SSH; an undeclared bare `argv[0]` that does not resolve produces exactly one warning line and the command's own unchanged status; the same command under `--shell` produces no warning; an unrunnable probe produces neither warning nor failure. | Must |
| FR-024 | `rexec history [--last N] [--json]` shall read `<repository-root>/.rexec/history.jsonl`, extend into `history.jsonl.1` only when the current file holds fewer than `N` records, and print the selected records newest first as one line each carrying `started_at`, `invocation_id`, `mode`, `exit_code`, `failure_kind`, `duration_ms`, `sync_ms`, `lock_wait_ms`, and `exec_ms`. `N` defaults to `20` and must be greater than zero. `--json` shall emit the selected records verbatim as JSON lines in the same order. A missing history file shall print `no history recorded` and exit `0`. The operation is read-only: it contacts no worker, mutates nothing, and never takes the workspace lock. | Agents wanting their own telemetry resort to `tail -c` on the raw record file, and the recorded stream already carries the fields they read. | `--last` selects exactly the N newest records and reaches into `history.jsonl.1` only when the current generation is short; `--last 0` and negative values are usage errors returning `2`; `--json` output is byte-identical to the selected source lines; a missing file prints `no history recorded` and exits `0`; the operation acquires no lock and starts no SSH process. | Must |
| FR-025 | The system shall apply every mirror exclusion — the mandatory `.git` rule, compiled platform-specific defaults, and schema-1 `[sync].exclude` entries — as a _perishable_ transfer filter rule: it withholds the matching path from transfer and protects a matching path already on the mirror only while the directory containing it still exists locally, and it is ignored inside any directory the synchronization is deleting. An exclusion shall therefore never keep a mirror directory alive after the local tree removed it: when a local directory disappears, the mirror's copy is removed in full, whatever excluded content it holds. The system shall not claim to remove excluded content whose containing directories all still exist locally; such content, including content mirrored before its rule was declared, is indistinguishable from the worker-generated cache the mirror deliberately preserves and is removed only by `rexec clean`. | A protecting exclusion turns any local deletion into a permanent orphan, because the transfer cannot delete a non-empty directory: a removed `.claude/worktrees/<leg>` holding nothing but an excluded `.ruff_cache` was re-itemized on every pass and misreported as local instability until the mirror was cleaned by hand (issue #10). Perishability restores deletion without giving up the remote-cache preservation that makes a warm invocation cheap. | A mirror holding `<dir>/<excluded-cache>/…` whose local `<dir>` was removed contains neither path after one synchronization and that synchronization converges; excluded worker-generated content under a still-present local directory survives synchronization and is removed by `rexec clean`; mandatory, compiled-default, and configured exclusions behave identically in all three cases. | Must |
| FR-026 | Before transferring, every synchronization shall remove from the mirror each nested linked-worktree path FR-021 enumerated, using one bounded removal operation contained in the validated remote workspace root. The removal targets exactly those repository-relative paths, is a no-op when a path is absent remotely, and is skipped with no additional round trip when the repository registers no nested linked worktree. It shall not be waivable by configuration and shall not be suppressed when a `[sync].exclude` entry also matches the path or any of its parents. | A filter rule can only act on what the transfer scans, and the transfer never descends into a directory an exclusion withheld. A repository that excludes `.claude/worktrees/` therefore hides its own poison: content mirrored before the FR-021 rule existed sits under an unscanned parent and survives every later synchronization, which is the live state observed in `sample-config` (issue #11). One explicit removal reaches it; no filter rule can. | A mirror seeded with content under a nested linked-worktree path holds none of it after one synchronization, both when the parent directory is visible to the transfer and when `[sync].exclude` withholds that parent; a worker-side recursive traversal of the mirror then finds no path under any registered nested worktree; a repository registering no nested linked worktree issues no removal operation; the removal rejects any target that does not resolve inside the workspace root. | Must |
| FR-027 | The system shall distinguish local churn from mirror divergence when convergence passes keep reporting changes. It shall treat only itemized-change lines as evidence of a change, classify a path as locally churning when its local metadata changed between passes, and classify a path as stuck when it is itemized on consecutive passes while its local counterpart is unchanged or when the transfer reports that the worker cannot delete it. Convergence performs at most `[sync].max_passes` ordinary passes (compiled default `3`, minimum `1`); consecutive-pass evidence therefore first exists on the second ordinary pass, while an undeletable path is identifiable on any pass including the first, and either class may first be identifiable on the final ordinary pass. On the first pass that identifies at least one and at most 50 stuck paths — whatever that pass's ordinal, the final ordinary pass included — the system shall attempt exactly one recovery: remove exactly those mirror paths through the bounded workspace-contained removal FR-026 uses. A removal that succeeds shall grant exactly one additional synchronization pass that does not count against `[sync].max_passes`; the grant is made once per invocation and only for a removal that actually ran and succeeded. The system shall then continue over any remaining ordinary passes followed by the granted pass, shall attempt no second recovery in that invocation whatever those passes itemize, and shall report success only after observing one post-recovery pass that itemizes nothing; success shall never be inferred from an exhausted pass budget. Because removing a mirror path whose local counterpart still exists makes the next pass re-send it, a recovery ordered on the final ordinary pass converges only when the removed paths have nothing local left to re-transfer; otherwise the invocation fails and a later one retries from the mirror the removal already changed. A recovery removal shall never target a path outside the validated workspace root and never a path whose first component is the Git metadata directory, including a materialized Git context, or the repository-local rexec record directory. When more than 50 paths are stuck, when the recovery removal fails, or when the remaining ordinary passes and the granted pass are exhausted without one of them itemizing nothing, the system shall fail before command start with exit `22` and a mirror-divergence diagnostic that names the offending paths, reports the count of any it did not name, and advises `rexec clean`. A synchronization defeated by local churn alone shall keep the existing working-tree-changed diagnostic and shall remove nothing from the mirror. | Non-convergence was reported as a local editor race whatever its cause, sending operators to `git status` on a provably quiet tree while the real cause sat in the mirror; four consecutive invocations failed that way before `rexec clean` resolved it (issues #9 and #10). One bounded self-repair covers the common orphan; refusing a larger one keeps rexec from silently deleting a large part of a mirror whose state it does not understand. | A mirror wedged by an undeletable directory converges after exactly one recovery removal with no local file touched; a mirror scripted to re-itemize a path forever fails with exit `22`, a mirror-divergence diagnostic naming that path, the unnamed-remainder count, and the `rexec clean` advice, having attempted exactly one removal; a churning local tree still fails with the working-tree-changed diagnostic and issues no removal; a fixture with 51 stuck paths attempts no removal and fails with the mirror-divergence diagnostic; a failing recovery removal is reported rather than retried and grants no additional pass; a stuck path under the Git metadata or rexec record directory is never a removal target; the correlated diagnostic and history record classify mirror divergence distinguishably from local churn. Pass accounting is asserted by count at `[sync].max_passes = 3`: identification on pass 2 leaves ordinary pass 3 and granted pass 4; identification on pass 3 still triggers the removal and is decided by granted pass 4 alone; a converged run reports success only from a pass that itemized nothing; a permanently stuck path exits `22` after exactly four passes and one removal; and every run records at most one removal. | Must |

| FR-028 | On a connect-level reachability failure — an SSH error meaning no session was ever established, such as a connection timeout, refusal, or unreachable host or network — `rexec doctor` shall probe the local `tailscale status --json` and append a `— tailnet: …` clause naming one of six states for the configured worker host, matched against both `[remote].host` verbatim and the destination `ssh -G` resolves it to (because `remote.host` is an SSH destination and is routinely an alias unrelated to any tailnet name): the matched peer offline, with its last-seen age; the matched peer advertised online but its last WireGuard handshake stale or absent, meaning the datapath is likely dead and the ssh layer cannot be judged; the matched peer's handshake dated in the future, meaning no age is trustworthy and the layer cannot be judged either; the matched peer active via a relay or direct path, meaning the ssh layer (sshd or host) is the suspect; no matching peer on the tailnet; or the probe itself unavailable, including `tailscale` not installed. The whole probe, including process-group cancellation of anything the `tailscale` child may itself have spawned, is local, read-only, bounded to 5 seconds total, and diagnosis only: it never changes the check's `[fail]` result or the doctor exit status, and it appends nothing for an authentication or `BatchMode` failure, which already proves the tailnet layer works. | A connect-level SSH failure looks identical whether the peer is off the tailnet or up with a dead datapath or a down sshd; GitHub #12 recorded an outage the operator could only diagnose by running `tailscale status` by hand, and even then watched the control plane keep reporting the peer Online minutes after the datapath died. Matching only the literal configured alias text against tailnet peer names is wrong whenever that alias has nothing to do with the tailnet hostname, and a handshake timestamp in the future — clock skew, not a healthy datapath — must not be read as fresh. `os/exec` cancellation kills only the direct child, so a descendant holding the inherited stdout pipe can keep the probe reading past its deadline unless the whole process group is cancelled. | A matched offline peer appends its last-seen age; a matched online peer with a stale or absent handshake appends the datapath-likely-dead clause; a matched online peer with a future-dated handshake appends the clock-skew clause and judges nothing; a matched online peer with a fresh handshake appends the ssh-layer-is-the-suspect clause naming relay or direct; an unmatched host appends the not-a-tailnet-peer clause; a missing or failing `tailscale` binary appends an unavailable clause; a peer matched only through its `ssh -G`-resolved destination, not the literal configured alias, still appends its clause; every case leaves the check's `[fail]` result and the exit status unchanged, and the probe never runs past 5 seconds total even when a spawned descendant would otherwise outlive it; an authentication or `BatchMode` failure appends nothing. | Should |

### 7.2 Non-Functional Requirements

| ID | Category | Requirement | Measurement / Acceptance Criteria | Priority |
| --- | --- | --- | --- | --- |
| NFR-001 | Integrity | The system shall use argument-safe process invocation and validated contained paths at every SSH, rsync, pull, cleanup, and tool declaration boundary. | Hostile arguments/newlines/metacharacters remain one intended argv/data value; traversal and symlink escapes fail before out-of-root read, write, delete, or activation. | Must |
| NFR-002 | Reliability | The system shall maintain a strict pre-command/possible-start/completed phase boundary for every outcome and honor caller cancellation in all phases. Cold-lock waiting is visible and continues until the lock is acquired or the caller cancels; a failed convergence is not automatically retried within the invocation. | Every injected fault/cancellation maps to one phase, releases owned locks safely, exposes no invalid tool identity, and never duplicates command execution. | Must |
| NFR-003 | Concurrency | The system shall prevent overlapping synchronization or command operations from corrupting one workspace while allowing independent workspaces and warm tool activations to proceed concurrently. | Deterministically overlapped same-workspace operations serialize without mirror/record corruption, while independent workspaces and a warm activation make progress. | Must |
| NFR-004 | Observability | The system shall create correlated phase history, the DR-005 lock holder sidecar, and append-only diagnostics without recording secret values, environment contents, caller argument values, `--shell` source, `--env` values, command output, or opaque errors that may embed them. Persisted command identity is limited to executable identity plus a redaction marker. | Every phase produces one correlated safe classification; distinctive secret markers in argv, shell source, environment values, output, and wrapped errors appear in no persistent record, the holder sidecar included. | Must |
| NFR-005 | Portability | The client shall run on the supported Linux release architectures while targeting a POSIX/Linux worker. Darwin/arm64 is a build-only distribution tier, not a supported runtime: the release channel builds and hash-records that artifact, and the specification makes no claim that it starts, runs, or is supported on macOS. Adding a runtime tier requires hardware on which its smoke contract can actually be executed. | Every _supported_ release artifact builds and starts on its named Linux OS/architecture and completes the documented smoke contract against a compatible worker; the build-only Darwin/arm64 artifact is required only to build and to have its hash recorded, is excluded from runtime acceptance and from the smoke contract, and no acceptance criterion depends on executing it. | Should |
| NFR-006 | Performance | A warm invocation shall perform delta synchronization and shall not reinstall already validated exact tools. | A repeated unchanged invocation leaves the shared tool store byte/state-identical and transfers no unchanged source content; a changed invocation transfers only its delta. | Must |

### 7.3 Interface Requirements

| ID | Interface | Requirement | Contract / Format | Acceptance Criteria |
| --- | --- | --- | --- | --- |
| IR-001 | CLI execution | The system shall accept `rexec -- command [args...]` and `rexec --shell expression`. Run mode retains `--jobs`, `--no-auto-parallel`, repeatable `--env`, repeatable `--pull`, `--no-wait`, and `--version`. `-v`, `-vv`, and `-h`/`--help` are global and valid in run mode and on every subcommand. Subcommands retain `setup --check/--upgrade`, `sync --no-wait`, `clean --cache/--all/--no-wait`, `config init --force`, `config show`, `doctor`, `path`, and `help [topic]`, and add `status`, `routing`, `history --last N/--json`, and `version`. `--local`, `--remote-only`, fallback controls, user-level config init, and `config init --repo` shall not exist. The FR-001 repository-independent forms are parsed and answered before repository discovery; every other form resolves the repository first. | POSIX argv for direct mode; one explicit shell expression for shell mode; only the listed global and mode-specific options are accepted in their named scopes. | Generated help and parser inventory contain every retained option exactly once, reject every removed option, accept global options in all documented scopes, and reject mode-specific options outside their named mode/subcommand. |
| IR-002 | Root configuration | The system shall accept one schema-versioned TOML file containing `[remote]`, `[ssh]`, `[tools]`, `[provision.debian]`, `[project.requirements]`, `[project].executables`, the descriptive `[routing]` table, and environment, sync, logging, and execution declarations. `[remote].host` and `[provision.debian].packages` are optional and fall back to the FR-019 compiled defaults. Schema 1 requires `ssh.batch_mode = true`, `ssh.connect_timeout_seconds` in `1..600`, `ssh.server_alive_interval_seconds` in `1..3600`, and `ssh.server_alive_count_max` in `1..255`; zero, negative, false batch mode, and above-range values are rejected before transport. | `.rexec.toml`, schema `1`; unspecified operational values use schema-compatible compiled defaults shown by `config show`. | Valid and boundary fixtures round-trip to effective configuration; every invalid bound, unsupported field/version, or duplicate authority is rejected before SSH. |
| IR-003 | Tool declarations | The system shall accept v2026.8.3-documented unqualified core names and explicit backend-qualified Aqua, GitHub, Cargo, npm, pipx, Go-module, gem, and HTTP identities with exact versions and backend-specific source/integrity fields. | Validated subset of mise v2026.8.3; registry shorthand is prohibited for non-core tools; HTTP artifacts require checksum metadata. | Valid core and qualified declarations round-trip to the expected canonical identity; floating/incomplete/unsupported declarations and non-core shorthand fail with declaration-specific errors before worker mutation. |
| IR-004 | Transport | The system shall call system OpenSSH using the configured alias and rsync over SSH without interpreting SSH endpoint details itself. | SSH alias is the only rexec-owned destination field. | Every transport process receives the configured alias as one destination argv element and the effective validated schema-1 SSH options; a live alias resolves to the intended worker and no endpoint parsing occurs in rexec. |
| IR-005 | Process result | The system shall stream bytes and return a completed requested command's representable status unchanged, including values also used for rexec failures. Rexec failures use `2` usage, `3` check drift, `20` worker unavailable, `21` client/configuration or cancellation before command start, `22` synchronization, `23` completion unknown after possible command start or command-phase cancellation, `24` pull-only failure/cancellation, and `25` setup/environment unsatisfied, which covers declared tools, project requirements, and declared `[project].executables` the worker cannot resolve. The correlated command outcome reason, not the numeric status alone, disambiguates a collision. | POSIX status plus versioned diagnostic reason taxonomy; `command_exit`, `pre_command_cancelled`, `completion_unknown_cancelled`, and `pull_cancelled` identify the cancellation/pass-through outcomes. | A requested command exiting with each listed value returns that same value with reason `command_exit`; pre-command cancellation returns `21`/`pre_command_cancelled`; cancellation after possible command start returns `23`/`completion_unknown_cancelled` without pull or retry; each other rexec failure returns its listed value with its non-command reason. |
| IR-006 | Read-only reporting surfaces | The system shall expose `rexec routing`, `rexec status`, and `rexec history` as read-only reporting operations that mutate nothing, start no worker command, hold no lock beyond a non-blocking try, and exit `0` on an empty subject with the stated empty-state text. | Line-oriented text on stdout; `history --json` additionally emits the selected `history.jsonl` records verbatim, one JSON object per line, newest first. The empty states are `no routing declared`, the status holder line `free`, and `no history recorded`. | Each surface prints exactly the fields FR-020, FR-022, and FR-024 name, in the stated order; each exits `0` on its empty subject; reviewed contract snapshots cover the human and `--json` forms; a mutation canary observes no created, deleted, or rewritten local or remote path and no retained lock. |

### 7.4 Data Requirements

| ID | Data Entity | Requirement | Validation Rules | Ownership |
| --- | --- | --- | --- | --- |
| DR-001 | Effective configuration | The system shall derive it solely from root `.rexec.toml` and compiled schema defaults. | No home-directory file, environment override, parent file, or `.rexecignore` may contribute persistent configuration; a present `.rexecignore` fails closed under FR-003 until migrated to `[sync].exclude`. | Rexec client. |
| DR-002 | Workspace mirror | The system shall treat it as disposable execution state and delete only within its validated remote workspace root. After a converged synchronization it shall hold no directory whose local counterpart that synchronization removed (FR-025) and no path under a registered nested linked worktree (FR-026). | Stable identity, mandatory excludes, containment, and lock ownership apply; every deletion — perishable-exclusion deletion, the FR-026 purge, and the single bounded FR-027 recovery removal — resolves inside the workspace root and never inside the Git metadata or rexec record directory. | Worker workspace; local checkout remains authoritative. |
| DR-003 | Execution records | The system shall retain bounded `history.jsonl` and append-only correlated `diagnostics.log` under the repository-local rexec state directory. Diagnostics have no automatic size bound in this release and may be manually removed while no invocation is writing them. | Records have schema/version, execution identity, phase, outcome, timing, and the NFR-004 redaction contract; they never persist caller argument values, shell source, environment values, command output, or opaque secret-bearing errors. | Rexec client. |
| DR-004 | Tool receipt | The client shall request and validate the worker receipt for each exact tool identity before activation. | Identity covers backend, name, exact version, platform, source options, and verification metadata. | Worker contract in SPEC-8T82. |
| DR-005 | Lock holder sidecar | The system shall write `<lock-path>.holder` as one JSON object carrying `invocation_id`, `pid`, RFC3339 `started_at`, `subcommand`, `command_mode`, and `argv`, and shall delete it when the lock is released. | The lock file, not the sidecar, is the truth of holding: a sidecar is attributed to the current holder only while the lock is busy, its recorded pid is alive, and it stays unchanged across the busy check — a best-effort correlation, not a bound protocol, so a live non-rexec holder with a stale sidecar from a crashed same-pid process remains ambiguous. `argv` carries exactly the redacted summary `history.jsonl` records, and no other caller-supplied value is written. | Rexec client. |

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
| D-005 | Keep project remedies display-only, and make the worker-side Git context non-authoritative and disposable rather than read-only. | Readiness becomes truthful without task or Git synchronization scope; the client can enforce a one-way transfer, a `--pull` refusal, and re-materialization before every command start, so those are what the contract promises. | Automatic bootstrap and Git mirroring were deferred. Claiming an OS-enforced read-only context was rejected: the requested command runs as the account owning the context, so nothing on the worker enforces the claim, and a reader would rely on it. Blocking worker-side Git writes was also rejected — it would need worker-side enforcement this design does not own, and the mutation is already harmless once it can neither be pulled nor survive. | None |
| D-006 | Use a coordinated hard cut. | The controlled pre-1.0 fleet does not justify permanent dual semantics. | A legacy parser would create ambiguous guarantees and a second breaking event. | None |
| D-007 | Keep the workspace lock content-free and publish holder identity in a separately, best-effort attributed sidecar. | `flock` ownership stays the single truth, so a record left by a crashed writer can never be mistaken for a live holder when the lock is free; a busy lock's pid-liveness and unchanged-sidecar check narrows most other cases but cannot bind the sidecar to the `flock` owner, so a live non-rexec holder plus a stale sidecar from a still-live pid is reported as unidentified rather than falsely resolved. | Writing identity into the lock file itself was rejected: its content outlives its writer and reintroduces the sentinel-file ambiguity `flock` exists to avoid. | None |
| D-008 | Declare routing in configuration but never enforce it. | One greppable committed classification removes per-brief re-derivation without giving rexec a policy engine or a second execution decision. | Enforcing or warning on routing was rejected because it would make rexec second-guess a command it was explicitly asked to run, and enforcement already lives in a separate pre-invocation guard. | None |
| D-009 | Give fleet-invariant configuration values compiled defaults that a declaration replaces outright. | Thirty repositories restating identical bytes is the definition of a wrong default; replacement keeps effective configuration derivable from one file plus one compiled constant. | Merging a declared package list into the default was rejected: it makes removal inexpressible and hides the effective set from review. | None |
| D-010 | Express every mirror exclusion as a perishable filter rule rather than a plain exclusion. | An exclusion states what not to transfer; it was never meant to promise that a directory stays alive on the mirror. Perishability lets a local deletion propagate in full while excluded content inside directories that still exist keeps its cache-preserving protection. | Keeping plain exclusions was rejected: it is the direct cause of the permanently wedged mirror in issue #10, where a removed directory holding only excluded cache could never be deleted. Deleting all excluded content on the mirror was rejected too: it would destroy the remote build and dependency caches whose preservation is why a warm invocation is cheap, and would re-fight the same paths on every pass. | None |
| D-011 | Hide nested linked worktrees from the sender instead of protecting them on the mirror, and additionally purge their registered paths before every transfer. | Hiding removes a copy that is already on the mirror instead of preserving it, and the explicit purge reaches the one place no filter rule can: content beneath a parent the configuration excludes, which the transfer never scans. | Treating a nested worktree as an ordinary exclusion was rejected because it makes mirror poisoning permanent (issue #11). Relying on the hide rule alone was rejected for the excluded-parent case that produced the observed leak. Leaving `rexec clean` as the fleet-wide remedy was rejected: the poison is rexec's own output, and thirty repositories cannot be asked to notice it. | None |
| D-012 | Recover from mirror divergence exactly once, within a bounded path budget, then fail with a diagnostic that names the paths. | One removal repairs the common orphan without a retry loop, and a hard bound keeps a self-repair from turning into an unreviewed mass deletion of a mirror whose state rexec does not understand. | Unbounded retries were rejected: against a genuinely wedged mirror they never terminate. An automatic full `rexec clean` was rejected: it discards every cache and forces a cold re-transfer of the whole repository to remove one orphan directory. Diagnosing without repairing was rejected because it leaves every operator hand-running `rsync --dry-run --itemize-changes`, which is exactly what issue #10 had to do. Removing the first 50 of a larger stuck set was rejected as an arbitrary partial deletion that still cannot converge — it pays a destructive cost for the same exit `22`. | None |
| D-013 | Grant exactly one extra synchronization pass after a successful recovery removal, outside the `[sync].max_passes` budget, and require that budget to end on a pass that itemized nothing. | Evidence of a stuck path can only appear late, and at `[sync].max_passes = 1` or on the final ordinary pass there is no ordinary pass left in which to observe the repair. Granting one pass makes the repair observable at every detection point without letting a self-repair extend the retry budget indefinitely, and requiring an itemize-nothing pass keeps success a proof rather than an inference from an exhausted counter. | Reserving the pass instead — refusing recovery unless an ordinary pass remains — was rejected: it makes the common late-detected orphan unrepairable for no safety gain, since the removal is bounded either way. Letting the recovery consume the ordinary budget was rejected because the outcome would then depend on when detection happened rather than on what the mirror did. Inferring success from an exhausted budget was rejected outright: it reports convergence the system never observed, which is the ambiguity the 2026-08-26 cross-agent review raised. Granting a pass per stuck path, or one per removal attempt, was rejected as an unbounded retry loop wearing a different name. | None |

### 8.5 Design Constraints

- The requested command cannot start before configuration, worker baseline, complete tool convergence, and source synchronization succeed.
- No failure path may execute the requested command locally.
- Direct argv mode must not pass through a local shell; shell behavior exists only behind `--shell`.
- Unknown commands receive `REXEC_JOBS` but no speculative argv rewriting.
- Cleanup and pull operations must remain contained within validated workspace-owned paths.
- Every mirror deletion rexec initiates — perishable-exclusion deletion, the FR-026 nested-worktree purge, and the single FR-027 recovery removal — must resolve inside the validated workspace root, must never target the Git metadata directory or the repository-local rexec record directory, and must be bounded in the number of paths it removes.
- Legacy config, probe-only tools, and fallback semantics must not be accepted by the released schema-1 parser.

## 9. Data Model

The configuration model is schema-versioned TOML. Schema `1` contains a required integer `schema`, an optional `[remote].host` that falls back to the compiled fleet alias, bounded `[ssh]` connection/keepalive controls, optional bounded operational sections, a `[tools]` map keyed by v2026.8.3-documented unqualified core name or explicit qualified non-core identity, an optional Debian package list that replaces the compiled Appendix C baseline when declared, an optional `[project].executables` list of bare program names, an optional descriptive `[routing]` table of remote and local command classifications, and a map of project requirement paths to display-only remedy records, each path relative to the mirror or to the worker root named by a leading `{remote_state}` or `{remote_cache}` placeholder — the same placeholders `[env]` expands. Unknown fields are rejected where accepting them could conceal misspelled intent.

Execution history uses versioned JSON Lines records keyed by an execution correlation identifier. Diagnostics are append-only text records carrying the same identifier. Both preserve phase, outcome/reason, and timings. Their command summary contains executable identity plus a redaction marker only; caller argument values, `--shell` source, `--env` values, command output, and opaque error text that may embed them are never persisted.

The workspace lock holder sidecar is one JSON object written beside the content-free lock file and deleted at release. It is descriptive state, attributed to the current holder only while a non-blocking try on that lock file fails, its recorded pid is alive, and it stays unchanged across that check — otherwise it is reported as unidentified rather than trusted — and it carries the same redacted `argv` summary as the history record. Removing a stale sidecar is the acquiring path's job alone: `AcquireNotify` removes one before publishing its own, and no reading surface, including `rexec status`, ever deletes one.

The worker mirror is disposable execution state derived from the saved local tree, and its deletion semantics are part of its model. Exclusion rules are perishable: they decide what is transferred and protect matching content on the mirror only while the directory containing it still exists locally, so a directory removed locally is removed from the mirror in full, whatever excluded content it holds. Nested linked worktrees are hidden from the sender rather than protected on the mirror, and their registered paths are removed before every transfer, so a copy mirrored before that rule existed — including one beneath a parent `[sync].exclude` withholds — does not survive. One class of stale content remains by design: content matching an exclusion whose containing directories all still exist locally is preserved, because it is indistinguishable from the worker-generated cache the mirror exists to keep. `rexec clean` is the only remedy for that residue, and no part of synchronization claims otherwise. When the mirror instead refuses a change the local tree is not making, FR-027 removes the stuck paths once and then reports divergence rather than blaming the local tree.

Under the `[sync].git_context` opt-in the worker mirror additionally carries a Git context: an allow-listed copy of objects, refs, HEAD, and the index, never Git configuration, remotes, hooks, or logs. It is disposable execution state like the mirror itself — deleted and re-materialized before every command start, proven against the synchronized revision, and unreachable by `--pull` — so a worker-side Git write is discarded rather than prevented, and the context is never a second authority for repository history.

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
| AW-007 | `rexec status` | Report the workspace ID, lock path, and the holder line (attributed holder, `unidentified`, or `free`). | Contention is visible without reading worker process tables; nothing is mutated, no worker is contacted, no SSH process starts, no lock is retained, and a stale sidecar is never deleted. |
| AW-008 | `rexec routing` | Print the repository's declared remote and local command classifications, remote group first. | Callers cite one committed source; rexec enforces nothing. |
| AW-009 | `rexec history [--last N] [--json]` | Print the newest N local execution records, reaching into the rotated generation only when needed. | Telemetry is readable without parsing the raw file; no worker is contacted and no lock is taken. |

### 10.3 Edge Cases

| ID | Edge Case | Expected Behavior |
| --- | --- | --- |
| EC-001 | Source changes during synchronization. | Retry bounded convergence; if no stable snapshot is reached, fail before command start with the working-tree-changed diagnostic naming the churning paths, and remove nothing from the mirror. |
| EC-002 | The same exact tool is declared by concurrent workspaces. | One cold install may occur; waiters validate and reuse the completed receipt. |
| EC-003 | The remote command exits with a numeric status also used by a rexec failure. | Return the command status unchanged and persist `command_exit`; callers that need disambiguation consult the correlated reason rather than the status alone. |
| EC-004 | Transport disappears after possible command start. | Report completion unknown, do not pull, and do not retry locally or remotely. |
| EC-005 | A direct Git invocation is context-free. | Emit the contextual warning but permit the command. |
| EC-006 | A `.holder` sidecar remains after its writing invocation died. | A non-blocking try on the lock file succeeds, proving the workspace free: report `free`, ignore the stale sidecar, and let the next acquisition overwrite it. |
| EC-007 | A linked `git worktree` lives strictly under the canonical repository root. | Hide its path from the parent transfer and purge that path from the parent mirror before every transfer, so it never arrives and any earlier copy is removed; an invocation from inside it uses its own canonical root, workspace, mirror, and lock. |
| EC-008 | `[routing]` is absent or declares no entries. | `rexec routing` prints `no routing declared` and exits `0`; no other behavior changes. |
| EC-009 | A remote command commits, resets, or garbage-collects inside the materialized Git context. | Permit it: the write stays on the worker, cannot be pulled back, and is discarded when the next invocation deletes and re-materializes the context and proves it describes the synchronized revision. |
| EC-010 | The lock is busy and a `.holder` sidecar is present, but the sidecar cannot be attributed: its recorded pid is dead, it changed across the busy check, or a non-rexec process holds the lock with a stale sidecar left by a crashed same-pid rexec invocation. | Report the holder as `unidentified` rather than resolving the ambiguity; a queued `run` or `sync` names the lock path alone. Attribution succeeds only when the lock is busy, the pid is alive, and the sidecar is unchanged across the check. |
| EC-011 | A directory removed locally still exists on the mirror holding only excluded content, such as a deleted `.claude/worktrees/<leg>` whose `.ruff_cache` is excluded. | The perishable rule is ignored inside a directory the transfer is deleting, so the directory and the excluded cache under it are removed together and the pass converges; nothing is reported as local instability. |
| EC-012 | A nested linked worktree was mirrored under a parent directory that `[sync].exclude` withholds. | The pre-transfer purge removes the registered worktree path directly, because no filter rule reaches inside a parent the transfer never scans; the parent's other excluded content is left untouched. |
| EC-013 | A path is itemized on consecutive passes while its local counterpart is unchanged. | Classify it as stuck rather than churning, remove exactly that mirror path in the single recovery, and continue the remaining passes; only a path still itemized after that recovery produces a mirror-divergence failure. |
| EC-014 | The single recovery removal fails, for example on a permission error. | Do not retry it and do not fall back to the local-churn diagnostic: fail before command start with exit `22`, naming the path and the removal failure and advising `rexec clean`. |
| EC-015 | More than 50 paths are stuck on the same pass. | Attempt no removal — the mirror is wedged beyond what a bounded self-repair should touch — and fail with exit `22`, naming a bounded sample plus the count of the remainder and advising `rexec clean`. |
| EC-016 | A stuck path is first identifiable on the penultimate ordinary pass (pass 2 at the default `[sync].max_passes = 3`). | Run the single recovery removal after that pass. Ordinary pass 3 then runs; if it itemizes nothing the invocation converges after three passes and one removal. If it re-itemizes the removed path — expected when the path still exists locally and must be re-sent — the granted pass 4 decides: itemizing nothing converges after four passes, and anything else is ERR-011 exit `22` after four passes and exactly one removal. |
| EC-017 | A stuck path is first identifiable on the final ordinary pass (pass 3 at the default). | Still run the removal; being late is not a reason to skip it. No ordinary pass remains, so the granted pass 4 is the only post-recovery pass and decides alone: it converges only when the removed paths have nothing local left to re-transfer, which is the issue #10 orphan case. When the path must be re-sent, that pass itemizes it and the invocation returns ERR-011 exit `22` after four passes and one removal; the next invocation starts from the mirror the removal already changed and converges there. |
| EC-018 | `[sync].max_passes` is set to its minimum of `1`. | Consecutive-pass evidence cannot exist, so only a path the worker reports as undeletable can be classified as stuck; a re-sent path is never stuck at this setting. When that classification does occur on pass 1, the removal runs and the granted pass 2 decides under EC-017's rule. A repository that sets `1` therefore forfeits the re-sent-path class of self-repair. |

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
| ERR-004 | Synchronization cannot converge because the local tree keeps changing | Fail before command start with exit `22` and the working-tree-changed diagnostic naming the churning paths; remove nothing from the mirror. | Attempts, final sync class, the named churning paths, and a local-churn classification recorded. | Quiesce the named paths or withhold them with `[sync].exclude`, then retry. |
| ERR-005 | Remote command returns non-zero | Stream output and return its representable status. | Completed command phase recorded. | Caller owns command remediation. |
| ERR-006 | Transport loss after possible start | Return completion unknown; do not pull or rerun. | Correlated transport-loss diagnostic. | Inspect worker state before manual retry. |
| ERR-007 | Artifact pull fails or is cancelled after command completion | Preserve a failing command status; otherwise return `24`. Leave any created/overwritten requested artifact bytes in place and report `pull_failure` or `pull_cancelled`. | Pull path, phase, elapsed time, and safe reason recorded. | Inspect/remove any reported partial artifact, correct the cause, and retry the appropriate operation explicitly. |
| ERR-008 | Caller cancels before command start | Terminate the current validation, lock-wait, convergence, or synchronization operation promptly without starting the command; return `21`/`pre_command_cancelled`. | Correlated pre-command cancellation reason, distinct from worker unavailability. | Reinvoke explicitly after inspecting any reported inactive residue. |
| ERR-009 | Caller cancels after possible command start and before command completion is observed | Terminate transport promptly, return `23`/`completion_unknown_cancelled`, and do not pull or rerun because command completion is unknown; pull-phase cancellation after observed completion is governed by ERR-007. | Correlated possible-start cancellation records the completion-unknown boundary. | Inspect worker state before an explicit manual retry. |
| ERR-010 | A declared `[project].executables` entry is unresolvable on the worker | Fail during convergence, before the workspace lock and synchronization, with `25`; `doctor` reports the `required executables` check as `[fail]` and the verdict as `not ready`. | Convergence phase, every missing name, and the setup-unsatisfied reason recorded. | Declare the tool in `[tools]`, add its package to `[provision.debian].packages`, or extend the SPEC-8T82 worker baseline, then retry. |
| ERR-011 | Synchronization cannot converge because the mirror refuses a change: a path re-sent on consecutive passes while unchanged locally, or a directory the worker cannot delete | Attempt the single bounded recovery removal when at most 50 paths are stuck, then continue over any remaining ordinary passes plus the one granted post-recovery pass FR-027 defines; on more than 50 stuck paths, on a failed removal, or when no post-recovery pass itemizes nothing before that budget is exhausted, fail before command start with exit `22` and a mirror-divergence diagnostic naming the paths, counting any it did not name, and advising `rexec clean`. | Convergence attempts including the granted pass, the stuck and undeletable paths, whether the recovery ran and whether it succeeded, and a failure classification distinct from local churn. | Run `rexec clean` for the workspace and retry; the local checkout is already correct and needs no change. |

### 12.2 Retry and Idempotency

Repository snapshot convergence retries up to `[sync].max_passes` ordinary passes — the schema-1 key that replaced v0.1's `max_sync_passes`, compiled default `3`, minimum `1`, effective value shown by `config show`. The cold-install lock waits visibly without a time limit but all waits and pre-command phases honor caller cancellation. A failed tool convergence is not automatically retried within the same invocation; a later invocation may retry idempotently.

FR-027 recovery has its own bounded pass accounting, which is deliberately not a second retry budget:

- At most one mirror-side recovery removal is attempted per invocation, on the first pass identifying between one and 50 stuck paths, including when that is the final ordinary pass.
- A removal that succeeds grants exactly one additional synchronization pass. That pass does not count against `[sync].max_passes`, is granted once, and is never granted for a removal that did not run or failed.
- After the removal, convergence uses any remaining ordinary passes and then the granted pass. No second recovery is permitted in that invocation, whatever those passes itemize.
- Success requires observing a post-recovery pass that itemizes nothing. An exhausted budget is a failure (ERR-011, exit `22`), never an inferred success. At the default `3`, the worst case is four passes and one removal.
- A later invocation retries convergence from the mirror the removal already changed, which is why a divergence identified too late to converge within the granted pass is reported rather than escalated to a second removal.

Configuration errors, command failures, and completion-unknown outcomes are never automatically retried. The user command has no assumed idempotency.

### 12.3 Rollback / Recovery

Client rollback for v0.4.0 is a binary restore: schema `1` is unchanged, so reinstalling the previously released binary is sufficient _for a repository whose configuration has not taken on a post-0.3.0 shape_. Where a repository has taken on a post-0.3.0 configuration shape — declaring `[routing]` or `[project].executables`, or omitting `[remote].host` or `[provision.debian].packages` under the FR-019 defaults — that configuration must be reverted in the same rollback: an older client rejects the new keys as unknown schema-1 fields and rejects a configuration with no `[remote].host`, so every gate then fails at configuration load. That coupling is observed, not hypothetical: `docs/handoff/deployed.md` records the incident where declaring `[routing]` broke the installed binary. Rollback assets are the retained released binaries and Git-recoverable configuration bytes.

Historical: the v0.1 → v0.2.0 hard cut preserved the prior binary and the prior bytes of each repository configuration until validation completed, and its rollback restored those together because neither generation could read the other's configuration. That coupled contract applied to the 2026-08-10 cutover and is retained here only as the record of a completed migration.

Worker mirror and cache corruption is recovered by contained deletion and reconstruction from the local checkout and declared environment. Two mirror states are recovered this way rather than by synchronization: a divergence that survives the single FR-027 recovery removal, and the FR-025 residue — content matching an exclusion whose containing directories all still exist locally, typically mirrored before that exclusion was declared, which synchronization deliberately preserves because it cannot be told apart from worker-generated cache. `rexec clean` for the affected workspace is the remedy for both, and no local change is required for either.

## 13. Security and Privacy

### 13.1 Authentication

Authentication is delegated to system OpenSSH configuration and its existing key/agent mechanisms. Rexec stores only the configured SSH alias.

### 13.2 Authorization

| Actor / Role | Allowed Actions | Denied Actions |
| --- | --- | --- |
| Local user or their coding agent | Execute declared repository commands and explicit management operations on the trusted worker. | Implicit local fallback, paths outside validated roots, and undeclared installer scripts. |
| Rexec client | Orchestrate SSH/rsync, typed convergence, workspace mutation, explicit pulls, and the FR-015 disposable Git context. | Manage SSH credentials, transfer Git configuration/remotes/hooks/credentials, pull Git metadata back into the local repository, or execute display-only remedies. |

### 13.3 Secrets

No secret values are part of `.rexec.toml`. SSH credentials remain owned by OpenSSH. Repository files marked by mandatory or `[sync].exclude` exclusions must not be synchronized; an exclusion declared after such a file was already mirrored withholds every later transfer but does not delete the mirrored copy, which only `rexec clean` removes. Persistent records must not capture caller argument values, `--shell` source, `--env` values, environment contents, command output, or opaque errors that may embed them. The lock holder sidecar records only the same redacted `argv` summary as `history.jsonl`. Under the `[sync].git_context` opt-in only objects, refs, HEAD, and the index are transferred; Git configuration, remotes, hooks, and logs stay on the workstation, so credential helpers and tokenized remote URLs are never sent to the worker.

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
| Secret synchronization or logging | Credential disclosure | Mandatory exclusions, configured excludes, and metadata-only records. A newly declared exclusion is not retroactive: it stops further transfer but does not remove content already mirrored under a directory that still exists locally (FR-025), so an exclusion added to withhold sensitive content must be paired with `rexec clean` for the affected workspace. |
| Worker-side Git write reaching authoritative local metadata | Rewritten local history, refs, or index | One-way transfer, unconditional refusal of any `--pull` artifact rooted at the Git metadata directory, and deletion plus proven re-materialization of the Git context before every command start. |
| Git credential or remote disclosure through the Git context | Token or credential-helper exposure on the worker | Allow-list transfer of objects, refs, HEAD, and the index only; Git configuration, remotes, hooks, and logs are never transferred. |

### 13.6 Hardening Checklist

- [x] Web cookies, CSRF, CORS, webhooks, and identity headers are not applicable because there is no web surface.
- [x] Sensitive values are prohibited from configuration examples and execution records.
- [x] CI/CD credentials remain outside rexec configuration and output.
- [x] Network access and worker account authorization are delegated to the worker and OpenSSH contract.
- [x] The client performs no root operation directly; explicit worker setup may invoke its approved package provider.

## 17. Testing and Acceptance

### 17.1 Definition of Done

This is the Definition of Done for the next release, v0.4.0. Behavior released through v0.3.0 is already done and is held by regression coverage rather than re-proved; §17.3 records which classification each item below refers to.

- [x] Every requirement §17.3 classified as target scope at revision 0.7 — FR-025, FR-026, FR-027, ERR-011 (now shipped post-0.3.0, see DEV-004 for the live-proof scope), and the FR-008, FR-021, and DR-002 clauses they change — has passing automated verification and live proof on the reference worker, including the pass-count boundaries in EC-016 through EC-018.
- [x] Every requirement §17.3 classifies as shipped after v0.3.0 — FR-019 through FR-024, DR-005, IR-006, and the FR-001, FR-016, and IR-001 additions — has requirement-level verification named in §17.3 rather than release-suite coverage alone before it is published.
- [x] The baseline released through v0.3.0 still passes its regression coverage, including the hard-cut parser's rejection of legacy configuration and flags.
- [x] CLI help, usage documentation, generated examples, and adopting repository configurations match the released schema-1 surface, including the optional keys added after v0.3.0.
- [x] The §3.2 rollout order holds: the v0.4.0 client is installed for every caller of a repository before that repository adopts a post-0.3.0 configuration shape, and the coupled rollback in §12.3 is proven.
- [x] SPEC-8T82 acceptance is complete for the worker baseline used by live tests.
- [x] Runtime release acceptance runs only on supported Linux targets, with the Darwin/arm64 artifact verified as a build and a recorded hash only (NFR-005).
- [x] The Deviations Log contains no unapproved release-blocking entry.

### 17.2 Test Strategy

| Layer | Scope | Required Coverage | Required? |
| --- | --- | --- | --- |
| Unit/domain | Config, path safety, workspace identity, status mapping, parallel policy | Valid, invalid, hostile, and boundary cases | Yes |
| Adapter | SSH, rsync, mise command construction, package provider | Exact argv, output classification, cancellation, and malformed responses | Yes |
| Contract | CLI help, TOML fixtures, history records, worker receipts | Schema and compatibility snapshots reviewed intentionally | Yes |
| End-to-end | Dirty-tree remote execution on the reference worker | Warm/cold success plus offline, convergence, transport-loss, and pull failures, and the mirror-state cases: a locally removed directory holding excluded content, a pre-seeded nested worktree path, a divergence that survives recovery, and the recovery-pass boundaries where the stuck path is first identifiable on the penultimate and on the final ordinary pass | Yes |
| Security | Quoting, containment, secret-carrier redaction, remedy non-execution, and exclusion migration | Critical misuse cases, including argv, shell source, environment values, and `.rexecignore` fail-closed behavior | Yes |
| Regression | Legacy criteria owned below plus SPEC-8T82 §17.3 | Criteria 01 through 35 are covered exactly once across the two specifications | Yes |

### 17.3 Requirement-to-Test Traceability

Two independent facts are tracked per requirement, because conflating them is what made the previous single status column unreadable once the hard cut had shipped.

**Baseline** states where the behavior stands against the release lineage in §3:

- `Baseline v0.2.0` / `Baseline v0.3.0` — released, installed, and part of the deployed contract; a v0.4.0 plan must treat it as existing behavior to preserve, not work to do.
- `Shipped post-0.3.0, unreleased` — implemented in the development build (`v0.3.0-57-grev-216` and later, including FR-025 through FR-027 and ERR-011 since 2026-08-26), not in any published release, and therefore absent from every fleet client until v0.4.0 is installed.
- `Target scope` — not implemented in any build. No row carries it at the v0.4.0 cut; the classification is retained for future revisions.

A requirement whose clauses span classifications names each one, because the split matters to whoever plans the work.

**Verification** states what proof this specification can point to:

- `Recorded` — column 2 names passing tests or evidence for the requirement itself.
- `Mapping pending` — the behavior is exercised by the release acceptance evidence under `docs/evidence/rexec-v0.2/` and the repository's green suite, but no requirement-level case is named here yet. It is not a claim that the requirement is unverified, and not a claim that it is individually proven.
- `Not Started` — no verification exists, which is the expected value for target scope.

| Requirement ID | Test / Verification Method | Baseline | Verification |
| --- | --- | --- | --- |
| FR-001 | Repository-dependent non-worktree, no-SSH contract case, plus a repository-independent form matrix run from a temporary directory outside any Git worktree (`rexec --help`, `rexec <subcommand> --help`, `rexec help [topic]`, `rexec --version`, `rexec version`) asserting exit `0`, the documented output, no created file or directory, and no spawned subprocess; the `version` alias is pinned by `TestTargetParserSubcommandInventory` and `TestParseVersion` (`cmd/rexec/cli_test.go`) with `TestRunVersionPrintsVersionOnly` (`cmd/rexec/main_test.go`), and the transport-free help matrix by `TestRunHelpWritesToStdoutAndSucceeds` and `TestParseHelpForms` (`cmd/rexec/help_test.go`) | Baseline v0.2.0; the `rexec version` alias shipped post-0.3.0 | Mapping pending; Recorded for the `version` alias |
| FR-002 | Root regular-file and dirty/untracked config cases | Baseline v0.2.0 | Mapping pending |
| FR-003 | Invalid/legacy config, `.rexecignore`, and inactive user-config cases | Baseline v0.2.0 | Mapping pending |
| FR-004 | Exact backend/runtime resolution fixtures | Baseline v0.2.0 | Mapping pending |
| FR-005 | Cold/warm compatibility and convergence integration | Baseline v0.2.0 | Mapping pending |
| FR-006 | Local-start canary across every fault class | Baseline v0.2.0 | Mapping pending |
| FR-007 | Canonical root/source-host identity and containment properties | Baseline v0.2.0 | Mapping pending |
| FR-008 | Dirty/untracked/deletion/exclusion/unstable-tree synchronization, including a locally removed directory whose mirror copy holds only excluded content (`TestIntegrationDeletesOrphanDirectoryHoldingExcludedContent` in `internal/sync/integration_test.go`) | Baseline v0.2.0; the perishable-exclusion and worktree-hiding clauses are target scope (FR-025, FR-026) | Mapping pending; Recorded for the FR-025 and FR-026 clauses through those rows |
| FR-009 | Nested working-directory integration | Baseline v0.2.0 | Mapping pending |
| FR-010 | stdin/output/status/TTY and phase-cancellation integration | Baseline v0.2.0 | Mapping pending |
| FR-011 | Killed-transport completion-unknown integration | Baseline v0.2.0 | Mapping pending |
| FR-012 | Pull file/directory/traversal/symlink contract | Baseline v0.2.0 | Mapping pending |
| FR-013 | Command-plus-pull and pull-only status/reason contract | Baseline v0.2.0 | Mapping pending |
| FR-014 | Project requirement/remedy non-execution contract (`TestDoctorDisplaysRemediesWithoutExecutingThem`, `TestSetupCheckReportsRequirementDrift`, `TestSetupAppliesWithMissingRequirementNeverExecutesRemedy` in `cmd/rexec/manage_test.go`); requirement roots outside the mirror (`TestDoctorProbesRequirementsRootedOutsideTheMirror`, `TestSetupCheckReportsDriftForARequirementOutsideTheMirror`, `TestCleanConsequencesForRequirementsOutsideTheMirror` in `cmd/rexec/manage_test.go`) | Baseline v0.3.0 | Recorded |
| FR-015 | Help/doctor/direct-Git warning contract plus the disposable-context matrix: transferred-path allow-list inventory, a remote command mutating HEAD/refs/index/objects that leaves local `.git` byte-identical while the next invocation re-materializes a context proven consistent, an unprovable context failing before command start, and `--pull .git` refusal in both opt-in states; the post-0.3.0 transfer fix is held by `TestPushGitContextAbsorbsVanishedRefs`, `TestPushGitContextAbsorbsRepeatedVanishedRefs`, `TestPushGitContextReportsRealFailures`, and `TestPushGitContextErrorQuotesTheVanishedLineBeforeArgv` in `internal/sync/gitcontext_test.go` | Baseline v0.3.0; post-0.3.0 fix to the context transfer | Mapping pending; Recorded for the post-0.3.0 transfer fix |
| FR-016 | Complete management CLI inventory and mutation boundaries; the post-0.3.0 subcommands are pinned by `TestTargetParserSubcommandInventory` (`cmd/rexec/cli_test.go`), `TestOverviewListsEverySubcommandAndTopic` and `TestSubcommandHelpIsSelfContained` (`cmd/rexec/help_test.go`), and `TestManagementSubcommandsAreRecorded` (`cmd/rexec/manage_test.go`), with per-command behaviour in `cmd/rexec/status_test.go`, `cmd/rexec/routing_test.go`, and `cmd/rexec/history_test.go` | Baseline v0.2.0; `status`, `routing`, `history`, and `version` shipped post-0.3.0 | Mapping pending; Recorded for the post-0.3.0 subcommands |
| FR-017 | Cleanup impact/remedy reporting | Baseline v0.2.0 | Mapping pending |
| FR-018 | CPU environment and caller-authoritative rewrite matrix; the post-0.3.0 pytest form is held by `TestPytestParallelismFollowsTheXdistProbe` in `cmd/rexec/run_test.go` | Baseline v0.2.0; post-0.3.0 pytest-form refinement | Mapping pending; Recorded for the pytest-form refinement |
| FR-019 | `TestLoadRootEffectiveOutputNamesDefaultsAndDeclarations`, `TestRootDeclaredSeparatesFileValuesFromCompiledDefaults`, `TestLoadRootDefaultsHostAndDebianPackages`, `TestLoadRootDeclaredDebianPackagesReplaceTheDefault`, `TestRootDefaultsDoesNotAliasTheDebianBaseline`, and `TestLoadRootDeclaredHostStillOverridesAndValidates` in `internal/config/root_test.go`; the reported surface in `TestConfigShowRendersEffectiveConfigurationWithoutMutating` and `TestDoctorSeparatesTheDebianBaselineFromADeclaredPackageList` in `cmd/rexec/manage_test.go` | Shipped post-0.3.0, unreleased | Recorded |
| FR-020 | `TestLoadRootRoutingTableIsRecordedInDeclarationOrder`, `TestLoadRootRoutingAbsentAndHeaderOnly`, and `TestLoadRootRoutingRejections` in `internal/config/root_test.go`; `TestRoutingPrintsBothSectionsWithReasons`, `TestRoutingPrintsOnlyTheDeclaredSection`, and `TestRoutingReportsNoneDeclared` in `cmd/rexec/routing_test.go` | Shipped post-0.3.0, unreleased | Recorded |
| FR-021 | Withholding: `TestBuildRootExcludesPlacesNestedWorktreesInTheMandatoryGroup`, `TestNestedWorktreeExcludesAreAnchoredAtTheRoot`, `TestBothExclusionAuthoritiesWithholdTheSameNestedWorktrees`, `TestBuildRootExcludesAddsNothingWithoutNestedWorktrees`, and `TestExclusionAuthoritiesFailClosedWhenDiscoveryFails` in `internal/sync/exclude_test.go`, with real rsync in `TestIntegrationNestedWorktreeIsNotMirrored` (`internal/sync/integration_test.go`). Hide semantics: `TestSyncerFilterRulesMarkNestedWorktreesAsHidden` (`internal/sync/args_test.go`) and the pre-seeded mirror in `TestIntegrationNestedWorktreeCopyIsDeletedFromTheMirror` (`internal/sync/integration_test.go`) | Shipped post-0.3.0 as an ordinary rsync exclusion; the hide semantics that deletes an already-mirrored copy is target scope | Recorded |
| FR-022 | Holder sidecar lifecycle; `rexec status` output limited to workspace ID, lock path, and holder line; the named lock-wait notice for run and sync; and the unidentified-holder attribution matrix (stale sidecar plus a non-publishing live holder => unidentified; dead recorded pid => unidentified; live matching holder with an unchanged sidecar => attributed): `TestStatusReportsAFreeWorkspace`, `TestStatusContactsNoWorker`, `TestStatusNamesTheLiveHolder`, and `TestStatusLeavesAStaleHolderRecordInPlace` in `cmd/rexec/status_test.go`; `TestReadHolder_DescribesTheLiveHolder`, `TestReadHolder_StaleSidecarIsRejectedAndLeftUntouched`, `TestReadHolder_HeldWithoutSidecarIsUnknownNotFree`, `TestReadHolder_CorruptSidecarIsUnknown`, `TestReadHolder_StaleRecordIsNotAttributedToANonPublishingHolder`, `TestReadHolder_DeadPIDIsUnidentified`, and `TestReadHolder_RecordChangedDuringTheProbeIsUnidentified` in `internal/lock/holder_test.go`; the notice in `TestWaitingForTheWorkspaceLockAnnouncesItselfOnce`, `TestUncontendedLockAcquisitionIsSilent`, and `TestBusyWorkspaceFailsFastWithNoWait` (`cmd/rexec/run_test.go`) over `TestAcquireNotify_HookFiresOnceOnlyWhenContended` and `TestAcquireNotify_HookIsSilentWithoutWait` (`internal/lock/lock_test.go`), and `TestWaitingForTheWorkspaceLockIsAnnouncedBySync` (`cmd/rexec/run_test.go`) proves the same notice on the `rexec sync` path through | Shipped post-0.3.0, unreleased | Recorded |
| FR-023 | `TestDoctorChecksRequiredExecutables`, `TestRunRefusesAMissingRequiredExecutable`, `TestUndeclaredArgv0WarnsExactlyOnceAndStillRuns`, `TestResolvableArgv0IsNotWarnedAbout`, `TestNoExecutablesProbeWhenNothingNeedsOne`, `TestUnansweredOptionalArgv0ProbeDoesNotFailTheRun`, and `TestUnansweredRequiredExecutablesProbeFailsTheRun` in `cmd/rexec/executables_test.go`, each asserting no `--delete` synchronization before the gate; declaration validity in `TestLoadRootProjectExecutables` and `TestLoadRootProjectExecutablesRejections` (`internal/config/root_test.go`) | Shipped post-0.3.0, unreleased | Recorded |
| FR-024 | `TestWriteHistoryTable`, `TestWriteHistoryPreservesOrder`, `TestWriteHistoryJSONLines`, `TestWriteHistoryJSONIsVerbatim`, `TestWriteHistoryEmpty`, and `TestWriteHistoryUnparsableTimestamp` in `cmd/rexec/history_test.go`; rotation reach and read-only reading in `TestReadLastNewestFirst`, `TestReadLastSpansRotatedGeneration`, `TestReadLastToleratesTornFinalLine`, `TestReadLastRetainsRawLine`, and `TestReadLastWritesNothing` in `internal/runlog/reader_test.go` | Shipped post-0.3.0, unreleased | Recorded |
| FR-025 | Perishable-exclusion deletion matrix: a locally removed directory whose mirror copy holds only excluded content is deleted in full and the pass converges; excluded worker-generated content under a still-present local directory survives synchronization and is removed only by `rexec clean`; mandatory, compiled-default, and configured exclusions behave identically. Automated: `TestIntegrationDeletesOrphanDirectoryHoldingExcludedContent` (`internal/sync/integration_test.go`, real rsync, converging without recovery), `TestFilterRulesDeriveKindFromMembershipNotSpelling` and `TestBuildArgsPreservesFilterOrder` (`internal/sync/args_test.go`), `TestBuildExcludesMandatoryIsAlwaysFirst` (`internal/sync/exclude_test.go`), and the `rexec clean` residue asserted as behaviour by `TestIntegrationKeepsExcludedContentUnderALiveDirectory` (`internal/sync/integration_test.go`) and documented in `TestExclusionsTopicExplainsMirrorConsequences` (`cmd/rexec/help_test.go`). Live: the 2026-08-26 worker E2E recorded under Verification in `docs/handoff/bugs/009-mirror-exclude-rules-protected-content-from-delete.md`; release proof lands in `docs/evidence/rexec-v0.4/` | Shipped post-0.3.0, unreleased | Recorded |
| FR-026 | Nested-worktree purge integration against a pre-seeded mirror, with the parent visible to the transfer and with the parent withheld by `[sync].exclude`; a worker-side traversal finding no path under a registered worktree; the no-removal case when no nested worktree is registered; containment rejection of a target outside the workspace root. Automated: `TestIntegrationNestedWorktreeCopyIsDeletedFromTheMirror` and `TestIntegrationNestedWorktreePurgeReachesAnExcludedParent` (`internal/sync/integration_test.go`), `TestRemoveFromMirrorLocalMode`, `TestRemoveFromMirrorToleratesAnAbsentMirror`, `TestRemoveFromMirrorRefusesAnAncestorSymlinkEscape`, and `TestRemovableTargetsRefusesProtectedPaths` (`internal/sync/mirror_test.go`), with the removal hook wired for both entry points by `TestMirrorRemovalIsWiredForRunAndSync` (`cmd/rexec/run_test.go`) and no rule added without a registered worktree by `TestBuildRootExcludesAddsNothingWithoutNestedWorktrees` (`internal/sync/exclude_test.go`). Live: the nested-worktree purge in the 2026-08-26 worker E2E under Verification in `docs/handoff/bugs/009-mirror-exclude-rules-protected-content-from-delete.md`; release proof lands in `docs/evidence/rexec-v0.4/` | Shipped post-0.3.0, unreleased | Recorded |
| FR-027 | Mirror-divergence classification and recovery matrix: an undeletable directory converges after exactly one removal; a permanently re-itemizing path exits `22` with the naming diagnostic and the `rexec clean` advice; local churn keeps the working-tree-changed diagnostic and issues no removal; 51 stuck paths attempt no removal; a failed removal is reported rather than retried and grants no extra pass; Git-context and rexec-record prefixes are never removal targets. Plus the pass-accounting boundary matrix at `[sync].max_passes = 3`, asserting exact totals: identification on the penultimate ordinary pass (EC-016), on the final ordinary pass (EC-017), and at `max_passes = 1` (EC-018), each asserting the pass count, exactly one removal, that the granted pass is not charged to the budget, and that success is reported only from a pass that itemized nothing. Automated, all in `internal/sync/mirror_test.go`: `TestConvergeRecoversFromAnUndeletableDirectory`, `TestConvergePermanentlyStuckPathFailsAfterTheExactPassCount`, `TestConvergeDoesNotRecoverFromLocalChurn`, `TestConvergeRefusesToRepairAnOversizedDivergence`, `TestConvergeReportsAFailedRecovery`, `TestConvergeReportsMirrorDivergenceWithoutARemover`, `TestConvergeNeverAsksTheRemoverForGitOrRecordPaths`, `TestConvergeAppliesTheBoundBeforeEligibilityFiltering`, `TestConvergeRemovesSpacedPathsExactly`, `TestConvergeRemovesTheSpacedItemizedPathNotItsNeighbour`, and `TestUndeletablePaths`; the pass-accounting boundaries are `TestConvergeRecoveryOnThePenultimatePassConvergesWithoutTheGrant` (EC-016), `TestConvergeRecoversWhenDetectedOnTheFinalOrdinaryPass` and `TestConvergeFailsWhenTheGrantedPassStillItemizes` (EC-017), and `TestConvergeRecoversAtTheMinimumPassBudget` with `TestConvergeAtTheMinimumBudgetNeverClassifiesAResentPathAsStuck` (EC-018). Live release proof lands in `docs/evidence/rexec-v0.4/` | Shipped post-0.3.0, unreleased | Recorded |
| FR-028 | Connect-level-versus-auth-failure gating and the six-clause peer classification (offline; online with a stale/absent handshake; online with a future-dated handshake; online with a fresh handshake, relay or direct; unmatched host; probe unavailable), each proven not to alter the check's `[fail]` result or the doctor exit status, plus the `ssh -G` alias-resolution match and the total 5 s bound surviving a lingering child: `TestClassifyTailnetPeer` and `TestClassifyTailnetPeerMalformed` (peer classification and malformed-JSON fallback), `TestIsConnectLevelFailure` (connect-level marker gating), `TestTailnetNoteSilentOffConnectPath` (no clause for a non-connect-level failure), `TestRelativeLastSeen` (offline-age rendering), `TestParseSSHConfigHostname`, `TestHostCandidates`, and `TestSSHConfigHostnameBinaryAbsent` (alias resolution and its fallbacks), and `TestProbeOutputBoundedByDeadlineDespiteLingeringChild` (group-wide cancellation holds the deadline), all in `cmd/rexec/doctor_reach_test.go` | Shipped post-0.3.0, unreleased | Recorded |
| NFR-001 | Hostile argv/path containment properties and integration | Baseline v0.2.0 | Mapping pending |
| NFR-002 | Phase fault/cancellation matrix and duplicate-start canary | Baseline v0.2.0 | Mapping pending |
| NFR-003 | Deterministic workspace/warm-activation concurrency and race gate | Baseline v0.2.0 | Mapping pending |
| NFR-004 | Correlation and persistent secret-marker redaction matrix (`TestRunLogsDoNotPersistSecretMarkers` in `cmd/rexec/runlog_test.go`); the holder sidecar is published through `runlog.SafeArgv` and displayed redacted in `TestStatusNamesTheLiveHolder` (`cmd/rexec/status_test.go`), with the published sidecar file's own bytes asserted marker-free end to end by `TestLockHolderSidecarPublishedDuringARunCarriesNoSecretMarkers` (`cmd/rexec/run_test.go`) | Baseline v0.2.0; the holder-sidecar clause shipped post-0.3.0 | Mapping pending; Recorded for the holder-sidecar clause, less the end-to-end sidecar redaction assertion |
| NFR-005 | Supported Linux release build and smoke matrix; the Darwin/arm64 artifact is verified as a reproducible build with a recorded hash only, and no test asserts its runtime behavior | Baseline v0.2.0; the build-only Darwin/arm64 tier is this revision's applied DEV-002 decision | Mapping pending |
| NFR-006 | Warm store and rsync-delta external inspection | Baseline v0.2.0 | Mapping pending |
| IR-001 | Generated help/parser exact inventory comparison; the post-0.3.0 surface is pinned by `TestTargetParserSubcommandInventory`, `TestTargetParserGlobalOptionScope`, and `TestTargetParserRejectsRemovedSurface` (`cmd/rexec/cli_test.go`) against `TestHelpMentionsEveryFlag`, `TestOverviewListsEverySubcommandAndTopic`, and `TestUsageReferenceCoversThePublicSurface` (`cmd/rexec/help_test.go`) | Baseline v0.2.0; `status`, `routing`, `history`, and `version` shipped post-0.3.0 | Mapping pending; Recorded for the post-0.3.0 additions |
| IR-002 | Schema-1 round-trip/default contract fixtures; the optional post-0.3.0 keys are covered by `TestLoadRootRoutingAbsentAndHeaderOnly` and `TestLoadRootProjectExecutables` (`internal/config/root_test.go`) and by the shipped template in `TestRootTemplateCoversEverySection` and `TestRootTemplateParsesWhenUncommented` (`cmd/rexec/config_init_test.go`) | Baseline v0.2.0; the optional post-0.3.0 keys extend it | Mapping pending; Recorded for the optional post-0.3.0 keys |
| IR-003 | Supported backend and invalid declaration fixtures | Baseline v0.2.0 | Mapping pending |
| IR-004 | Fake-process argv plus live alias smoke | Baseline v0.2.0 | Mapping pending |
| IR-005 | Every rexec status/reason and colliding command-status fixture; the post-0.3.0 exit-`25` extension is asserted by `TestRunRefusesAMissingRequiredExecutable` (`cmd/rexec/executables_test.go`, exit `25` with the `setup_unsatisfied` outcome) against the published table in `TestExitCodeTableCoversEveryStatus` (`cmd/rexec/help_test.go`) | Baseline v0.2.0; exit `25` extended post-0.3.0 to declared executables | Mapping pending; Recorded for the exit-`25` extension |
| IR-006 | Output snapshots in `cmd/rexec/status_test.go`, `cmd/rexec/routing_test.go`, and `cmd/rexec/history_test.go`; the no-mutation canaries are `TestStatusContactsNoWorker`, `TestStatusLeavesAStaleHolderRecordInPlace` (`cmd/rexec/status_test.go`), `TestReadHolder_StaleSidecarIsRejectedAndLeftUntouched`, `TestReadHolder_MissingLockFileCreatesNothing` (`internal/lock/holder_test.go`), and `TestReadLastWritesNothing` (`internal/runlog/reader_test.go`); `TestStatusNamesTheLiveHolder` proves the reporting path never queues on or takes the workspace lock | Shipped post-0.3.0, unreleased | Recorded |
| ERR-008 | Pre-command phase-cancellation matrix asserts `21`/`pre_command_cancelled` and zero command starts | Baseline v0.2.0 | Mapping pending |
| ERR-009 | Possible-start cancellation asserts `23`/`completion_unknown_cancelled`, no pull, and no retry | Baseline v0.2.0 | Mapping pending |
| ERR-011 | Exit `22` mirror-divergence contract: the diagnostic names the offending paths, counts any it did not name, advises `rexec clean`, and records a classification distinct from local churn; the exhausted-budget case is asserted after the granted post-recovery pass, not before it: `TestConvergePermanentlyStuckPathFailsAfterTheExactPassCount`, `TestConvergeFailsWhenTheGrantedPassStillItemizes`, `TestConvergeReportsMirrorDivergenceWithoutARemover`, `TestConvergeReportsAFailedRecovery`, `TestConvergeRefusesToRepairAnOversizedDivergence`, and `TestConvergeDoesNotRecoverFromLocalChurn` in `internal/sync/mirror_test.go`, with the distinct churn diagnostic in `TestConvergeUnstableTreeBoundsPathList` (`internal/sync/converge_test.go`), the recorded `mirror_divergence` failure kind in `TestHistoryRecordsFailureKind` (`cmd/rexec/runlog_test.go`), and both synchronization failures published by `TestExitCodesTopicNamesBothSynchronizationFailures` (`cmd/rexec/help_test.go`) | Shipped post-0.3.0, unreleased | Recorded |
| DR-001 | Configuration authority and `.rexecignore` rejection fixture | Baseline v0.2.0 | Mapping pending |
| DR-002 | Workspace schema/containment/cleanup inspection; the deletion semantics are proved through the FR-025, FR-026, and FR-027 rows, and mirror-side containment by `TestRemovableTargetsRefusesProtectedPaths` and `TestRemoveFromMirrorRefusesAnAncestorSymlinkEscape` (`internal/sync/mirror_test.go`) | Baseline v0.2.0; the deletion semantics FR-025 through FR-027 add are target scope | Mapping pending; Recorded for the target-scope deletion clauses |
| DR-003 | Record schema, history rotation, diagnostic retention, and redaction | Baseline v0.2.0 | Mapping pending |
| DR-004 | Worker receipt identity/schema validation | Baseline v0.2.0 | Mapping pending |
| DR-005 | `TestReadHolder_DescribesTheLiveHolder` (published field inventory), `TestReadHolder_ReleaseRemovesTheSidecar`, `TestAcquireNotify_EvictsAStaleSidecar`, and `TestReadHolder_CorruptSidecarIsUnknown` in `internal/lock/holder_test.go`; redaction is applied at the publication site (`runlog.SafeArgv` in `cmd/rexec/run.go`) and asserted on the displayed record only — see NFR-004 | Shipped post-0.3.0, unreleased | Recorded |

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

| Item | Value |
| --- | --- |
| Runtime | Compiled Go CLI using the module/toolchain in `go.mod` |
| Supported client platforms | Linux release architectures only; `linux/amd64` is the released, live-verified target |
| Build-only distribution tier | `darwin/arm64`: built and hash-recorded by the release channel, never executed, never smoke-tested, and not a supported runtime (NFR-005, DEV-002) |
| Worker platform | POSIX/Linux worker satisfying SPEC-8T82 |
| External programs | System `git`, `ssh`, and `rsync` |
| Datastore | Filesystem only |
| Scheduling | None; explicit invocation |

No resident rexec client or worker service is introduced.

### 18.2 Configuration

| Setting | Required? | Default | Description |
| --- | --- | --- | --- |
| `schema` | Yes | None | Root configuration schema version; `1` is the released value and v0.4.0 does not change it. |
| `remote.host` | No | `"rexec"` | OpenSSH alias; a declared value replaces the compiled default. |
| `ssh.batch_mode` | No | `true` | Pass `BatchMode=yes` so unattended authentication never prompts. |
| `ssh.connect_timeout_seconds` | No | `5` | Bound SSH connection establishment; valid range `1..600`. |
| `ssh.server_alive_interval_seconds` | No | `15` | Send transport keepalives; valid range `1..3600`. |
| `ssh.server_alive_count_max` | No | `3` | Declare transport loss after missed keepalives; valid range `1..255`. |
| `tools` | No | Empty | Complete exact tool environment requested for every invocation. |
| `provision.debian.packages` | No | Appendix C baseline | Explicit system packages managed only by setup operations; a declared list replaces the baseline outright rather than extending it. |
| `project.requirements` | No | Empty | Readiness paths with display-only remedies, relative to the mirror or to a leading `{remote_state}`/`{remote_cache}` worker root. |
| `project.executables` | No | Empty | Bare program names that must resolve on the worker PATH; verified by `doctor` and, before synchronization, by `run`. |
| `routing.remote` / `routing.local` | No | Empty | Descriptive `command`/`reason` entries printed by `rexec routing` and never enforced. |
| `execution.jobs` | No | `0` (detect) | Positive configured job count below explicit `--jobs` precedence. |
| `execution.auto_parallel` | No | `true` | Enable conservative argv rewriting; `--no-auto-parallel` disables it per invocation. |
| Other operational sections | No | Schema defaults | Environment, synchronization, and logging controls exposed by `config show`. |

### 18.3 Deployment Flow

**Next release (v0.4.0).**

1. Implement the target-scope requirements and prove them against a candidate worker baseline, including the live mirror-state and pass-accounting cases §17.2 requires.
2. Build and verify the candidate binary, then validate every adopting repository's existing configuration against it. Schema `1` is unchanged, so no configuration migration is staged.
3. Run cold, warm, failure, cleanup, and rollback tests on the reference worker.
4. Publish through the existing release channel; the Darwin/arm64 artifact is built and hash-recorded but not executed (NFR-005).
5. Install the client for every caller of a repository _before_ that repository adopts a post-0.3.0 configuration shape, in either form §3.2 names. The reverse order fails every gate at configuration load, which is the recorded `[routing]` incident.
6. On failed post-install acceptance, restore the previously released binary together with the prior configuration bytes of any repository that had already adopted a post-0.3.0 shape (§12.3).

**Historical: the completed v0.1 → v0.2.0 hard cut of 2026-08-10.** These steps are the record of that migration and do not describe the v0.4.0 rollout.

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
- [ ] Document what an exclusion does and does not remove from the mirror, and name `rexec clean` as the only remedy for the FR-025 residue and for a divergence that survives recovery.
- [ ] Document coordinated migration and rollback, including the v0.4.0 rule that the client is installed before any repository adopts a post-0.3.0 configuration shape.
- [ ] Update worker and operations runbooks for SPEC-8T82.
- [ ] Update maintainer handoff after implementation and deployment.

> §20 is omitted at the Standard profile; release success is defined by §17 acceptance and the measured operational evidence in §18.5.

## 19. Implementation Plan

MS-0 through MS-4 are complete. They sequenced the v0.1 → v0.2.0 hard cut delivered on 2026-08-10 and extended by v0.3.0, and are retained as the historical sequence rather than as remaining work; MS-5 remains not applicable. MS-6 and MS-7 carry the v0.4.0 scope. Milestone IDs are never reused, and the requirements shipped after v0.3.0 (FR-019 through FR-024) landed outside this sequence, so MS-7 is where they are released.

### MS-0 — Contract and migration foundation (complete; delivered in v0.2.0)

1. Freeze the schema `1` model, exact mise subset, error classes, and coordinated fleet inventory.
2. Add correct-reason failing tests for mandatory root config, removed fallback/flags, and tool declarations.
3. Establish a SPEC-8T82-compatible candidate worker baseline and rollback capture.

### MS-1 — Configuration and lifecycle cutover (complete; delivered in v0.2.0)

1. Replace layered config with root-only schema validation and effective config display.
2. Remove local execution and legacy policy flags.
3. Implement the pre-command phase model and worker compatibility check.

### MS-2 — Tool and readiness orchestration (complete; delivered in v0.2.0, requirement drift completed in v0.3.0)

1. Implement typed exact tool declarations, convergence, receipts, and activation.
2. Add diagnostic project requirements and Git-context warnings.
3. Restrict setup and cleanup to their specified ownership boundaries.

### MS-3 — Retained execution behavior (complete; delivered in v0.2.0)

1. Reconcile synchronization, locking, CPU policy, command execution, artifact pulls, and records with the new lifecycle.
2. Preserve required v0.1 regression behavior and remove obsolete branches.
3. Synchronize help, usage, and config examples.

### MS-4 — Fleet release and rollback proof (complete; the 2026-08-10 cutover, evidence under `docs/evidence/rexec-v0.2/`)

1. Validate every adopting repository configuration against the candidate.
2. Run the full local and live worker gates, including cold/warm concurrency and failure injection.
3. Release and install the hard cut, or restore binary/config bytes together on failure.

### MS-5 — Production readiness

Not applicable: release readiness is completed by MS-4; no additional service, backup, or monitoring deployment exists.

### MS-6 — Mirror deletion governance (target scope, v0.4.0)

1. Implement perishable exclusions (FR-025) and prove the locally removed directory holding only excluded content converges in one pass.
2. Implement the nested linked-worktree hide rule and the pre-transfer purge (FR-021 hide semantics, FR-026), including the case where `[sync].exclude` withholds the parent, replacing today's ordinary exclusion.
3. Implement mirror-divergence classification, the single bounded recovery, and the pass accounting (FR-027, ERR-011, §12.2) against the EC-011 through EC-018 matrix.
4. OQ-003 and OQ-005 are answered (2026-08-26): enumeration failure exits `21` before synchronization (FR-021); mirror divergence is recorded as the distinct kind `mirror_divergence` under exit `22`.

### MS-7 — v0.4.0 release and fleet rollout

1. Record requirement-level verification in §17.3 for the post-0.3.0 requirements (FR-019 through FR-024, DR-005, IR-006) before publishing them.
2. Release and install the client fleet-wide, installing before any repository adopts a post-0.3.0 configuration shape.
3. Prove the §12.3 rollback for the coupled binary-plus-configuration case, and run release acceptance on supported Linux targets only (NFR-005).

### Milestone Summary

| Milestone | Deliverable | Exit Criteria | Status |
| --- | --- | --- | --- |
| MS-0 | Frozen contracts and RED evidence | Schema and worker boundaries are executable and rollback material exists. | Complete (v0.2.0) |
| MS-1 | Remote-only client lifecycle | Legacy surfaces fail and pre-command boundaries pass. | Complete (v0.2.0) |
| MS-2 | Exact environment orchestration | Cold/warm tools and readiness diagnostics pass. | Complete (v0.2.0; FR-014 drift reporting in v0.3.0) |
| MS-3 | Complete CLI behavior | Retained and replacement criteria pass with synchronized docs. | Complete (v0.2.0) |
| MS-4 | Coordinated release | Fleet and live worker acceptance pass; rollback is demonstrated. | Complete (2026-08-10 cutover) |
| MS-6 | Mirror deletion governance | FR-025, FR-026, FR-027, and ERR-011 pass their automated and live matrices, pass accounting included. | Not started |
| MS-7 | v0.4.0 release and fleet rollout | Post-0.3.0 requirements carry named verification, the client is installed ahead of any post-0.3.0 configuration shape, and coupled rollback is proven. | Not started |

## 21. Open Questions and Decisions

| ID | Question | Current Assumption | Blocking? | Owner | Needed By | Status |
| --- | --- | --- | --- | --- | --- | --- |
| OQ-001 | Which exact mise release is the initial worker compatibility pin? | Pin immutable mise v2026.8.3 and its bundled registry/core grammar. | No | Owner | MS-0 | Answered |
| OQ-002 | Which existing reserved client exit codes map to new configuration and convergence failures? | Configuration uses `21`; compatibility/convergence/setup unsatisfied uses `25`; colliding completed command statuses pass through and are disambiguated by `command_exit`. | No | Owner | MS-0 | Answered |
| OQ-003 | What should happen when `git worktree list --porcelain` cannot be enumerated locally before synchronization? | Fail before command start as a client failure (`21`), because the FR-021 hide set and the FR-026 purge list would otherwise both be unknown: a nested checkout could reach the mirror and an already-mirrored copy would never be purged. The post-0.3.0 build already implements exactly this (`rev-352`), and the owner approved that behavior on 2026-08-26; it is now normative in FR-021. | No | Owner | Answered 2026-08-26 | Resolved |
| OQ-004 | How should `rexec history` treat a malformed or truncated record line? | Skip it, count it against neither `--last N` nor the `--json` output, and report the number of skipped lines on stderr. The post-0.3.0 build already implements this, so the question is open only as owner confirmation of shipped behavior. | No | Owner | Confirmation only; the behavior ships in the development build | Open |
| OQ-005 | Which recorded failure classification distinguishes an FR-027 mirror divergence from local churn in `history.jsonl` and the correlated diagnostic? | A `failure_kind` value distinct from the local-churn one, fixed by the owner on 2026-08-26 as `mirror_divergence`, recorded by `cmd/rexec/policy.go` beside `sync_failure`; `rexec history` readers already tolerate an unfamiliar value. | No | Owner | Answered 2026-08-26 | Resolved |

## Deviations Log

| ID | Spec Reference | Deviation | Reason | Approved? |
| --- | --- | --- | --- | --- |
| DEV-001 | None | No deviations recorded. | Initial authoring. | Yes |
| DEV-002 | NFR-005 | Closed — applied in revision 0.7, no longer an open deviation. The recorded decision is now the specification: NFR-005 and §18.1 define Darwin/arm64 as a build-only distribution tier and restrict runtime acceptance and the smoke contract to supported Linux targets, so nothing here diverges from the specification any more. | Owner decision at the v0.2.0 release (2026-08-10), permanent because the owner will not operate Apple hardware; recorded in `docs/evidence/rexec-v0.2/release-acceptance.md`. | Yes; closed by application |
| DEV-003 | FR-011, ERR-005 | Post-start cancellation additionally drives a bounded best-effort remote kill of the command's recorded process group over a fresh SSH control command (group id reported in a stdout preamble consumed before streaming); classification remains completion-unknown. | sshd without a PTY does not signal the remote command on channel close; discovered in live acceptance (T13), evidence in `docs/evidence/rexec-v0.2/live-acceptance.md`. | Yes |
| DEV-004 | FR-027, ERR-011, §17.1 | Live reference-worker proof of the FR-027 recovery path and the EC-016–EC-018 pass-count boundaries is not part of v0.4.0 acceptance; those cases are proven by the scripted convergence tests and the real-rsync integration tests named in §17.3, and the live proof covers FR-025/FR-026 (bug 009). | A mirror that refuses a deletion cannot be staged on the reference worker by permission fault: rsync's own deletion pass makes a directory user-writable before emptying it, so the injected 0555 directory was simply removed (2026-08-26 acceptance, `docs/evidence/rexec-v0.4/release-acceptance.md`). No other non-destructive fault is available to an unprivileged account on the worker. | Yes — owner delegate, 2026-08-26; revisit if a reproducible live divergence fault is found. |

## References

### Standards

- ISO/IEC/IEEE 29148:2018 — Requirements engineering.
- IEEE 1016-2009 — Software Design Description.
- ISO/IEC/IEEE 42010:2022 — Architecture description.

### Project References

- [Approved LXC toolchain design](../designs/2026-08-09-lxc-toolchain-environments-design.md)
- [Rexec worker and LXC specification](rexec-worker-lxc.md)
- [Current CLI usage reference, revised for v0.3.0](../usage.md)
- [Project status snapshot](../STATUS.md)
- [Deployment state](../handoff/deployed.md)
- [Architecture handoff](../handoff/architecture.md)
