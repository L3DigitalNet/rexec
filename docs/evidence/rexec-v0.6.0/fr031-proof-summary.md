# FR-031 integration and proof summary (EV-001)

Task T14 of `docs/plans/2026-08-31-rexec-v0-6-0-fr031.md`, issue #17. Requirement-level record for REQ-026 and REQ-029, and the record `docs/specs/rexec-tool.md` §17.3 cites for FR-031, ERR-012, and ERR-013.

Integration base `rev-340` — T1 through T13 and T16 committed, in the history interleaved with the sibling FR-029 plan's commits (#16). No release action was taken here: nothing was tagged, built for publication, installed, or rolled out.

## Status

**Green.** Every repository gate passes over the integrated whole, the configuration surface is unchanged, the §12.3 rollback statement is confirmed unchanged by FR-031 by driving the released removal grammar, and every §18.7 documentation deliverable resolves in this repository or is open against T18 with the proof that closes it. Nothing was weakened, skipped, or narrowed to obtain the result.

## Gates

Run serially from the integrated tree; the Go gate runs on the worker through `rexec`, so its account and kernel are the worker's.

| Gate | Command | Result |
| --- | --- | --- |
| Go build, lint, vulncheck, whole test suite | `rexec -- make go-check` | exit `0`; every package `ok`, `0 issues`, no vulnerabilities called |
| Markdown/structured-text formatting | `git ls-files -z -- ':(glob)**/*.md' ':(glob)**/*.json' ':(glob)**/*.jsonc' ':(glob)**/*.yml' ':(glob)**/*.yaml' \| xargs -0 -r npx prettier --check --` | exit `0` |
| Markdown structure | `git ls-files -z -- ':(glob)**/*.md' ':(glob,exclude).pytest_cache/**' ':(glob,exclude).ruff_cache/**' ':(glob,exclude).venv/**' ':(glob,exclude)node_modules/**' \| sed -z 's\|^\|:\|' \| xargs -0 -r npx markdownlint-cli2 --no-globs` | exit `0`; 52 files, 0 errors |
| Specification validator | `legacy spec checker validate docs/specs/rexec-tool.md` | exit `1` with the single pre-existing `SV-APX-FULLONLY` (Appendix C is Full-only) and nothing else; the specification is byte-identical to the T13 base, so this is the recorded baseline rather than a regression |
| Specification integrity | `spec-authoring check --spec docs/specs/rexec-tool.md --template docs/specs/rexec-tool.md --frontmatter-authority repository` | exit `0`, "Integrity checks passed" |
| maintainer handoff | `legacy handoff checker validate --repo .` / `drift-check --repo .` | exit `0` / exit `0`; only the pre-existing `docs/STATUS.md` line-target warning (observed 65, target 60) |
| Plan documents | `plan-authoring validate docs/plans/2026-08-31-rexec-v0-6-0-fr031.md` and the same on `…-fr029.md` | exit `0` each; only the pre-existing dependency-artifact naming warnings (8 and 4 respectively) |

## Proofs

### PV-T14-001 — the gates pass over the integrated change

Green. The table above. `make go-check` runs the whole suite together rather than per package, which is the invariant: every FR-031 proof — the `internal/remote` object contracts, the span, wrapper, loss, custody, identity, and containment cases in `cmd/rexec`, and the help and exit-code contracts — is green in one run alongside every pre-existing test. Negative control: a per-package-only run cannot discriminate a cross-package break, which is why it is not accepted as this proof's evidence.

### PV-T14-002 — no configuration key was added and schema stays `1`

Green. `rexec -- go test ./internal/config/ ./internal/worker/` exits `0`. The independent inspection oracle is the diff against the released client: `git diff v0.5.0..HEAD -- internal/config` is empty, and the TOML key set (`grep -o 'toml:"[^"]*"'` over `internal/config/config.go`, sorted) is identical between `v0.5.0` and `HEAD`. `internal/config/rootload.go` still accepts exactly `SchemaVersion`. The negative control is structural rather than staged: schema 1 rejects unknown keys, so an added key that the loader did not also declare would fail the compatibility fixtures instead of passing silently.

### PV-T14-003 — the §12.3 rollback statement holds for an object-bearing workspace

Green, in two halves.

The released client's **reclaim and listing** half is already proved against the retained v0.5.0 grammar by `TestReleasedClientExclusionIsNeitherBlockedNorOpening` (PV-T11-004, EV-005): a released removal completes over an exclusively held object; a writer-less FIFO at the object's name decides "never opens", since any opener would block forever; the released listing dates an object-bearing workspace by the same `stamp` signal and never enumerates the object.

The **`clean --all`** half is the one T14 drove here. The subject is the released client's own removal text — `removeUnderRootScript` from `internal/remote/ops.go` at tag `v0.5.0`, reached for `clean --all` through `cleanTargets`, which returns the whole workspace directory as the single target. The text is present verbatim in the retained binary `bin/rexec-v0.5.0.rollback`, whose SHA256 still matches the oracle recorded in `released-client-interop.md`; the binary is not committed here, and the tag is the reproducible source of the same bytes. Driven against scratch workspace roots, with an exclusion object at the workspace root of each:

| Case | Result |
| --- | --- |
| Object-bearing workspace, object idle | exit `0`, workspace and object both gone |
| Object held exclusively by an independent live `flock(1)` process | exit `0`, workspace and object both gone — the released removal is not blocked by the hold |
| Writer-less FIFO at the object's name (decisive: any party that opened it would block forever) | exit `0` within the timeout, workspace gone — the released `clean --all` never opens the object |
| Containment control: a target outside the workspaces root | exit `1`, "refusing path outside", the external directory preserved |

The last row is the control that makes the three removals attributable to the script's own rules rather than to an unguarded `rm`. Taken with the reclaim half, the §12.3 statement holds exactly as written: a restored v0.5.0 client never opens an exclusion object, the object is an inert workspace-root file its own `clean --all` removes with the workspace, and the workspace reverts to the pre-protocol rules. FR-031 adds no rollback step; the two-step v0.6.0 rollback in §12.3 is owed entirely to FR-029 deduplication.

### PV-T14-004 — §18.7 documentation coverage, re-read against the repository

Green. The oracle is `docs/specs/rexec-tool.md` §18.7 read against the tracked repository; EV-006 (`fr031-documentation-coverage.md`) was consulted only afterwards, for agreement. No deliverable is accepted because of where its file lives, none is waived, and none is marked not applicable.

| §18.7 deliverable | Verdict | Where it resolves |
| --- | --- | --- |
| Update README and CLI usage/help for the hard-cut surface | Landed | `README.md` `rexec reclaim` bullet carries the lifecycle, the `clean --cache`/`clean --all`/`reclaim` boundary, and the conditional guarantee; `docs/usage.md` `rexec reclaim` section and `cmd/rexec/help.go`'s `helpReclaim` carry the same statement |
| Publish the schema and every compiled default | Landed, and unaffected by FR-031 | `docs/usage.md` "Key / Required / Compiled default / Effect" table, `schema` row first; PV-T14-002 shows FR-031 adds no key, so no row is owed |
| Document what an exclusion does and does not remove from the mirror, and name `rexec clean` as the only remedy for the FR-025 residue and for a divergence that survives recovery | Landed, and unaffected | `docs/usage.md` states the surviving-residue rule and names `rexec clean` as the one remedy, and states the same for a divergence surviving the bounded FR-027 recovery; `docs/specs/rexec-tool.md` §12.3 restates both |
| Document coordinated migration and rollback, including the v0.4.0 rule that the client is installed before any repository adopts a post-0.3.0 configuration shape | Landed | `docs/usage.md` "MIGRATING FROM v0.1" and its "Cutover and rollback" subsection, which carries the v0.6.0 `clean --all` step; the v0.4.0 install-ordering rule is stated in `docs/specs/rexec-tool.md` §3.2 and §12.3 (both marked historical, the ordering being complete) |
| Replace the unqualified `rexec reclaim` synchronization limitation in `docs/usage.md` with the FR-031 conditional statement, carry it into `rexec help reclaim`, and keep the two limitations FR-031 does not close | Landed | `docs/usage.md` `rexec reclaim` section and `helpReclaim` in `cmd/rexec/help.go`, which also lists the two remaining limitations under "Two limitations the exclusion object does not close"; the objectless-workspace case is stated in both |
| Update worker and operations runbooks for SPEC-8T82 | **Open, owned and scheduled** | T18 (`disposition: active`, phase P6, after T15), proof PV-T18-001; the row is open in EV-006 and names the resolution T18 owes — concrete operations-repository file paths and commit OID, or a non-applicability determined by inspection with the runbook content quoted |
| Update maintainer handoff after implementation and deployment | **Open, owned and scheduled** | T18, proof PV-T18-003 (`handoff validate` and `drift-check`), for `docs/handoff/state.md` and `docs/handoff/sessions/2026-08.md`; the pre-deployment content that could land early already did, in `docs/handoff/architecture.md` and `docs/handoff/deployed.md` |

Agreement with EV-006: the two records agree row for row on status and owner. One citation imprecision, recorded rather than corrected because it changes no verdict: EV-006 cites the migration row as `docs/usage.md` §"Migration", while the tracked heading is "MIGRATING FROM v0.1" with the "Cutover and rollback" subsection. The content the row claims is present there, verified by reading the file rather than the row.

Nothing here blocks: no deliverable is unsupported, none is marked not applicable, and neither open row is supported by the location of its file — each names an owning active task and the proof that closes it.

## The FR-031 proof set

The per-task records hold the staging detail and are not restated here: EV-003 `fr031-identity-proof-summary.md` (PV-T9-001 … PV-T9-007), EV-004 `fr031-loss-proof-summary.md` (PV-T10-001 … PV-T10-004), EV-005 `fr031-custody-proof-summary.md` (PV-T11-001 … PV-T11-006). The earlier implementation tasks' proofs — the session lifecycle (PV-T1-\*), the object contracts and shell rules (PV-T2-\*), the span (PV-T3-\*), the wrapper hold and stdin non-interference (PV-T4-\*), loss classification (PV-T5-\*), `reclaim` (PV-T6-\*), sync/doctor/`clean --cache` (PV-T7-\*), `clean --all` (PV-T8-\*), and the documentation contracts (PV-T12-\*, PV-T13-001) — are all in the suite `make go-check` ran green above.

Across the set the oracle is never a simulation: every exclusion assertion is made with util-linux `flock(1)` from an independent process against a real workspaces root, running the shipped worker scripts through a real `sh`. Every race is staged rather than timed, by a stub that shadows one tool a script calls, announces the named point, and blocks until released.

### The two decisive controls

Both are mutants of shipped code, run to red and then reverted; neither is part of any commit.

- **The path-only wrapper** (PV-T9-001, EV-003). `pathOnlyWrapper` is the shipped wrapper with the identity comparison removed. Against EC-033's staged substitution — object published, holder killed, workspace removed under exclusive custody, a fresh bootstrap publishing a new object at the identical path — the shipped wrapper proves no hold, exits `71`, and starts nothing, while the mutant proves a hold on the replacement. `TestOrdinaryProvenHoldIsReachedByBothWrappers` is the control's other half: the mutant passes the ordinary case, so its failure is attributable to the substitution and not to a broken mutant. Without this control, "the identity is checked" would rest on an assertion that a path-comparing implementation also satisfies.
- **The no-drain client** (PV-T10-002, EV-004). Replacing `observeSpanLoss(a.span)` in `holdAnswer.decide` with an empty observation — a client whose "already observed" test reduces to not looking — turns the mandatory pre-answer drain case red: the go-ahead is sent, the requested command runs, and the invocation ends at `24` with the retrieval refused after the fact instead of at `21` with nothing started. It is the control that separates the two ways of reaching exit `21`: the client must fail because it observed the loss, not because the wrapper could not prove a hold.

## Deliberate duplication left in place

`cmd/rexec/manage.go` carries a `TODO(T14, FR-031 plan)` marker proposing that `cleanWorkspaceScript` and `reclaim.go`'s `reclaimWorkspacesScript` be consolidated into one shared custody snippet. T14 did **not** consolidate them, and the marker stays: this task's file claims are limited to this evidence file, and rewriting shared custody text is a code change no verification task may make on its own authority. The duplication is therefore deliberate and currently load-bearing in one direction — the two texts implement different eligibility rules, and the marker's own instruction stands, that any change to a custody rule must be made in both. Consolidation needs its own task with its own proof; nothing in the FR-031 acceptance depends on it.

## Sanitization

No repository file contents, no command contents, no test logs, and no generation-token value appear here. The released-client drive used scratch roots outside the repository, created and removed by this task.

## Residual risk: Git-context containment is narrowed, not atomic

Appended 2026-08-31 after the Codex re-review of the #16/#17 changes. The review's finding 1 stands as a disclosed residual rather than a closed one, and this section records what remains true after the narrowing.

Containment for the disposable Git context is proven by pathname checks — the worker-side `lstat` tests in `remote.EnsureContainedDirs` and `remote.RemoveManyUnderContainedRoot`, and the local-mode `os.Lstat` walk in `sync.ensureLocalGitContextDest`. A pathname check and the action it guards are different syscalls, so a concurrent party can replace `.git`, `objects` or an ancestor with a symlink in between, and the removal or the transfer then follows the replacement.

What changed: the re-verification now runs at the last possible instant instead of once per operation. The contained removal script re-`lstat`s every ancestor component of each resolved target immediately before that target's `rm`, in the same shell — hosted and local alike. Each rsync pass likewise re-proves the component chain to its destination immediately before the pass is spawned (`sync.verifyPassDest`): a host-less Syncer walks the chain with `os.Lstat`, and a hosted Syncer asks the worker through the `sync.Syncer.VerifyRemotePath` hook, which `cmd/rexec` wires to `remote.Client.VerifyContainedPath` — one round trip that `lstat`s the same chain and, like the local walk, accepts a missing destination because the D-005 pre-removal legitimately deletes `objects` immediately before the pass that recreates it. For those actions the exposure is reduced from the whole materialization — four passes plus the removals between them — to one syscall boundary per action.

Failure policy of the hosted proof, unchanged from the local one: a refusal on the workspace destination fails the synchronization (exit-22 class), while a refusal on the shared reference degrades that invocation to a private object store and is logged, never printed — sharing is an optimization (FR-029, D-006). A nil hook leaves a hosted Syncer with the released single pre-transfer proof rather than failing closed, the same asymmetry `RemoveRemote` applies; `cmd/rexec` wires it for every Git-context materialization it performs. Two probe shapes were tried and rejected and must not be reintroduced: `ResolveRemotePath` (`realpath -e`) cannot distinguish a destination the D-005 pre-removal has just deleted from a symlinked one, and reusing the removal hook as a probe makes a broken removal hook fail a materialization that must degrade silently.

Why it is not closed: complete closure needs descriptor-addressed operations, `openat`/`unlinkat` with `O_NOFOLLOW` from a held root descriptor. rsync addresses its destination by pathname and offers no descriptor-anchored or no-follow traversal mode, and no POSIX shell utility offers one either, so the transfer half cannot be made atomic without replacing rsync for this transfer.

Precondition and bound: the attacker must be a concurrent shared holder of the **same** workspace, running a hostile command inside it — run-mode spans share a workspace by design, so this is a party the design admits rather than an outsider. Such a party can already write anywhere in that workspace's mirror; the residual adds what a symlinked component can redirect a removal or a transfer to during a one-syscall window. Separate workspaces are unaffected: each has its own containment root, and the root itself is refused when it is a symlink.

Tests: `TestGitContextRefusesADestinationSwappedBetweenPasses` stages the swap after the pre-transfer proof, from inside the materialization, and `TestHostedGitContextRefusesADestinationSwappedBetweenPasses` does the same for the hosted hook, with `TestHostedGitContextDegradesWhenTheReferenceCannotBeReproved` pinning the reference-side degradation. `TestVerifyContainedPathRefusesASwapButAcceptsAnAbsentDestination` proves the worker-side script's semantics — swapped component, symlinked root, non-directory component and lexical escape refused; absent destination accepted — and `TestRemoveManyUnderContainedRootRechecksBeforeEachRemoval` proves the removal's walk runs per target and sits between the resolution and the `rm`. The syscall-scale window itself is not stageable from a test process; that limit is stated in the tests rather than left implicit. Not pinned by a test: the `cmd/rexec` wiring of the hook itself, which follows the released `RemoveRemote` wiring beside it.

### Correction appended 2026-08-31 (second Codex verification)

The adversarial re-verification of this section found the host-less half of the per-pass proof narrower than the paragraphs above claim, and the code has since been corrected rather than the claim withdrawn. Two gaps: `sync.verifyPassDest`'s local walk inspected only root-plus-a-component, so the sentence "the root itself is refused when it is a symlink" held for the hosted script and not for a host-less Syncer, whose `RemoteWorktree` was followed if it became a symlink; and that walk accepted any existing non-symlink component, including a plain file at the terminal destination, which the hosted script already refused. `sync.ensureLocalGitContextDest` had the same exposure, because `os.MkdirAll` accepts an existing symlink-to-directory silently. Both sides now apply one rule — root and every existing component must be a non-symlink directory, only components below the root may be absent — pinned by `TestVerifyPassDestMatchesTheHostedContainmentRules`, `TestGitContextRefusesAContainmentRootSwappedBetweenPasses`, and the terminal-destination case added to `TestVerifyContainedPathRefusesASwapButAcceptsAnAbsentDestination`.

Nothing above about atomicity changes. The lstat-to-rsync and lstat-to-`rm` windows remain open at syscall scale, for the reason already stated, and this section remains a disclosed residual rather than a closed finding.
