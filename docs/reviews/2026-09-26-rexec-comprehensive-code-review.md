# Rexec Comprehensive Reliability Review

Date: 2026-09-26

Reviewed checkout: `rev-223`

Review status: complete source review at `rev-268`; independent verification confirmed all reviewed claims.

## 1. Executive summary

The review challenged execution certainty, subprocess cancellation, worker-session framing, synchronization convergence, rsync evidence parsing, configuration validation, persistent diagnostics, lock-holder reads, repository identity, CLI parsing, tool receipts, worker deadlines, and current documentation.

The original `main` baseline passed. Deterministic tests confirmed 21 defects: 0 P0, 9 P1, 10 P2, and 2 P3. All repairs are integrated and verified; RCR-014's helper-boundary RED is now GREEN across its helper matrix.

All repairs were integrated locally. No push, external merge, tag, release, deployment, or worker-configuration change occurred. The installed `bin/rexec` was not rebuilt.

## 2. Scope and exact reviewed commits

- Original review baseline: clean `main` aligned with `origin/main` at `rev-223`.
- Continuation started at local checkpoint `rev-131` with preserved review branches.
- Final reviewed and Go-verified source: `rev-268`; subsequent commits change documentation only.
- Signed `v0.9.0` tag object: `archived-tag`.
- `v0.9.0` peeled commit: `rev-390`.
- `v0.8.0` peeled commit: `rev-309`.
- Original baseline inventory: 264 tracked paths, including 80 production Go files, 79 Go test files, 60 documents, five workflows, and 11 worker-contract fixtures.
- Recent history and all 12 commits in `v0.8.0..v0.9.0` were inventoried. Current progress implementation and its correction commit were inspected.
- All numbered bug records 001–014 and both normative specifications were reviewed. The large client specification received complete requirement/status indexing plus targeted reading of the governing sections; it did not receive an independent byte-for-byte prose review.

## 3. Baseline verification

The baseline ran before any production edit:

| Command | Result |
| --- | --- |
| `rexec config show` | Exit 0; root schema-1 configuration loaded. |
| `rexec doctor` | Exit 0; worker reachable, v2-compatible, tools/packages converged. |
| `rexec -- make go-tools` | Exit 0; pinned golangci-lint 2.12.2 installed. |
| `rexec -- make go-check` | Exit 0; all 13 package directories passed race/coverage, lint reported 0 issues, and govulncheck found 0 called vulnerabilities. |

Baseline logs remain in ignored orchestration state at `.workflow/review/baseline-tools.log` and `.workflow/review/baseline-go-check.log`.

## 4. Architecture and invariant map

| Transition | Authority and data | Custody and cancellation | Failure boundary and cleanup |
| --- | --- | --- | --- |
| CLI/config | Root `.rexec.toml`, typed parser, caller argv/env names | No worker custody | Invalid input must fail before transport; persistent summaries must omit values. |
| Repository identity | Canonical Git worktree root | Local workspace lock path derived from identity | Filename bytes must remain exact; local checkout is authoritative. |
| Worker compatibility | Worker manifest and client-required schemas | Read-only probe | Mismatch must stop before worker mutation. |
| Tool convergence | Declared exact identities and signed/hashed receipts | Worker cold-install lock and transaction deadline | Failed convergence must leave a repairable cold state and no falsely warm receipt. |
| Protected span | Local workspace lock, worker exclusion holder, command wrapper hold | Shared hold spans sync, execution, and pull | Loss before go-ahead means not started; later uncertainty must not retry. |
| Mirror convergence | Local tree is source of truth; rsync itemized evidence | Same local and worker custody | Command may start only after bounded proof of convergence. |
| Git context | Sanitized local objects, refs, HEAD, and index | Disposable worker copy; shared object reference | Repair must not mutate sibling workspaces or local Git metadata. |
| Execution | Requested argv/shell expression and explicit env | Wrapper go-ahead defines execution boundary | Command stdout/status remain authoritative; transport loss after boundary is never retried. |
| Artifact retrieval | Explicit requested relative paths | Protected span remains held | Pull failure changes final rexec status without rewriting command status. |
| Logging and cleanup | Typed phase/reason/outcome and worker listings | Local log lock; worker exclusive cleanup custody | Persistent records omit values; cleanup must not overlap active use. |

## 5. Confirmed findings

Final classification: 9 P1, 10 P2, and 2 P3 findings, all corrected in the reviewed source.

### RCR-001 — P1 — persistent receiver refusal could be reported as convergence

- Invariant: the command starts only after the mirror converges.
- Path: `internal/sync.Syncer.Converge` recovery pass.
- Trigger: rsync repeatedly reports an undeletable directory while itemized changes are otherwise empty, including after the one recovery removal or when no remover exists.
- Consequence: current code can return success against a receiver state it already identified as divergent.
- Proof: deterministic fake-runner cases failed before the fix for progress on/off and pass budgets 1/3.
- Regression: `internal/sync/convergence_regression_test.go` on branch `review-convergence`.
- Root cause: the granted recovery pass suppressed refusal evidence and success checked only ordinary itemized changes.
- Fix: retain refusal evidence, require both evidence sets empty, and fail when required recovery is unavailable.
- Residual risk: the documented equal-size, same-whole-second quick-check limitation remains unchanged.

### RCR-002 — P2 — rsync display escapes were used as filesystem names

- Invariant: recovery acts on the exact receiver entry rsync identified.
- Path: itemized, deletion, and undeletable-path parsing in `internal/sync`.
- Trigger: legal names containing newline, carriage return, high bytes, or literal escape-looking text.
- Consequence: recovery can target a distinct literal name and leave the actual divergent path in place.
- Proof: real local rsync fixture reproduced the mismatch and neighbor selection before the fix.
- Regression: exact-name and malformed-escape cases in `convergence_regression_test.go`.
- Root cause: rsync's display encoding was retained as an operational path.
- Fix: decode `\#ooo` bytes exactly once at the evidence-to-filesystem boundary.
- Residual risk: future rsync output formats require a new parser contract rather than heuristic decoding.

### RCR-003 — P2 — pre-go transport failure had post-start certainty

- Invariant: before wrapper go-ahead, rexec can prove the requested command did not start.
- Path: `cmd/rexec/run.go` execute boundary.
- Trigger: transport ends after wrapper/session setup but before the client sends go-ahead.
- Consequence: history and exit status claimed completion unknown even though start was impossible.
- Proof: deterministic lifecycle regression failed before the fix.
- Regression: `cmd/rexec/execution_boundary_test.go` on `review-execution`.
- Root cause: generic transport classification overrode the observed protocol boundary.
- Fix: classify pre-go failure as worker unavailable with not-started certainty; retain post-go uncertainty.
- Related defects: the separate subprocess lifetime findings RCR-017 and RCR-018 are also corrected below.

### RCR-004 — P2 — cancellation before SSH start used a configuration reason

- Invariant: local cancellation before command start is recorded as pre-command cancellation.
- Path: start-error handling in `cmd/rexec/run.go`.
- Trigger: context cancellation races with local child start.
- Consequence: status/history contradicted the actual cancellation cause.
- Proof and regression: execution-boundary test on `review-execution`.
- Root cause: start error classification preceded a final context observation.
- Fix: cancellation wins while the execution boundary remains unpassed.
- Residual risk: none found in the focused command/remote race suite.

### RCR-005 — P1 — oversized session output could stop the reader and leave the session live

- Invariant: malformed or oversized protocol output must terminate the bounded session.
- Path: `internal/remote/session.go` scanner drain and reap ordering.
- Trigger: one protocol line exceeds the configured scanner limit.
- Consequence: the reader stops, the writer can block, and acquisition can wait indefinitely.
- Proof: injected session-runner test timed out before the fix.
- Regression: `internal/remote/session_bounds_test.go`.
- Root cause: scanner failure was discarded without canceling transport or closing the read pipe.
- Fix: publish the scanner error, cancel transport, close the pipe, and return the bounded read failure after reap.
- Residual risk: graceful bounded-line backpressure remains intentionally blocking.

### RCR-006 through RCR-008 — P1 — persistent summaries retained caller values

- Invariants: history, diagnostics, and holder metadata retain structure and executable identity without command/config values.
- Paths: `cmd/rexec/runlog.go`, `internal/runlog.SafeArgv`, and `internal/parallel.Decision.Reason`.
- Triggers: a config error containing its rejected value; a caller argument shaped like an internal redaction marker; an explicit concurrency option containing a distinctive value.
- Consequences: caller-controlled values persisted in history, diagnostics, or holder summaries.
- Proof: three deterministic canary tests failed before the fixes.
- Regressions: `cmd/rexec/metadata_review_test.go` and `internal/runlog/review_test.go` on `review-metadata`.
- Root causes: free-form error text reached history; redaction trusted caller-shaped text; decision prose interpolated a raw option.
- Fixes: typed value-free reasons, value-free parallelism reasons, and `Record.SetArgv` with a private copy proving summary provenance. `SafeArgv` always treats its input as raw; modifying a derived public slice removes its trusted status.
- Independent review: the first correction still trusted numeric caller markers. That residual was reproduced in history, diagnostic, and holder sinks, corrected at `rev-220`, and independently reverified.
- Residual risk: `SafeReason` is structural sanitation, not arbitrary secret detection; callers must continue supplying typed reasons.

### RCR-009 — P2 — preserve paths accepted parent traversal

- Invariant: preserve entries are repository-root-relative and rejected before use.
- Path: `internal/config/rootload.go` preserve validation.
- Trigger: a preserve value containing a `..` component.
- Consequence: local skeleton preparation could create a directory outside its owned temporary leaf before later remote containment refused the operation.
- Proof: bounded temporary-directory regressions failed before validation changed.
- Regression: `internal/config/review_test.go`.
- Fix: reject every parent component during configuration load.
- Residual risk: the sync consumer should retain its own containment checks as defense in depth.

### RCR-010 — P2 — irregular holder metadata could block status

- Invariant: status and lock attribution are bounded and read-only.
- Path: `internal/lock` sidecar reader.
- Trigger: a non-regular holder sidecar such as a writerless FIFO.
- Consequence: status could block before testing the lock.
- Proof: isolated child regression failed before the fix.
- Fix: nonblocking no-follow open on Unix, regular-file descriptor validation, and a 64 KiB read bound.
- Residual risk: non-Unix uses conservative portability behavior and lacks runtime verification here.

### RCR-011 — P2 — Git root trailing whitespace was discarded

- Invariant: workspace identity preserves canonical path bytes.
- Path: `internal/workspace.Discover`.
- Trigger: a legal worktree root whose name ends in whitespace.
- Consequence: discovery addressed a different or nonexistent path.
- Proof: real Git fixture failed before the fix.
- Fix: strip only Git's protocol newline and verify that the returned root contains the current directory.
- Residual risk: Darwin runtime behavior was not exercised.

### RCR-012 — P3 — `--shell --` was parsed differently from `--shell=--`

- Invariant: a shell expression is opaque once consumed as the option's value.
- Path: `cmd/rexec/cli.go` separator detection.
- Trigger: the expression itself is `--`.
- Consequence: one spelling incorrectly reported a missing command.
- Proof: parser regression failed before the fix.
- Fix: value-aware separator scanning.
- Residual risk: none found in existing separator tests.

### RCR-013 — P3 — receipt parsing accepted trailing data

- Invariant and path: `internal/worker.DecodeReceipt` accepts exactly one complete JSON document.
- Trigger and consequence: a valid receipt followed by another document or non-whitespace text was accepted because decoding stopped after the first value.
- Proof: `TestDecodeReceiptRequiresOneCompleteDocument` failed before the correction and passes with valid trailing JSON whitespace as a negative control.
- Fix: a second decode must return EOF (`rev-030`).
- Residual risk: semantic receipt validation remains separately required after decoding.

### RCR-014 — P1 — the transaction deadline omitted blocking phases

- Invariant and path: `internal/worker`'s cold transaction stays bounded from acquired mutation lock through validation, publication, and receipt response.
- Trigger and consequence: post-install lookup could exceed the deadline and still publish success because the watchdog originally covered only installation.
- Initial proof: `TestReviewTransactionDeadlineIncludesWhere`, `TestReviewTransactionTimeoutIncludesClientReceiptResponse`, and `TestReviewTransactionTimeoutIncludesPublication` exercise blocked lookup, handshake, publication, child cleanup, and lock release.
- Independent-review residual: the first repair left foreground utilities outside owned phases. A blocked evidence `grep` or snapshot `base64` delayed timeout classification to about ten seconds despite a one-second deadline and one-second grace; the deterministic six-second bound failed.
- Final fix: `rev-098` and `rev-268` supervise transaction helpers in explicit process groups, keep the watchdog active through receipt emission, bound failure cleanup, and withdraw newly published receipts on failure without deleting older receipts not owned by the transaction.
- Final proof: `TestReviewTransactionTimeoutIncludesForegroundHelpers` covers `grep`, `awk`, `tr`, snapshot `base64`, and final receipt encoding; it checks timeout classification, child termination, lock release, receipt withdrawal or old-receipt preservation. `TestReviewCapturePreservesCommandSubstitutionWhitespace` protects output semantics. All pass in the final race-enabled worker suite.
- Residual risk: these are private Linux worker fixtures, not live candidate acceptance. The v2 script golden was explicitly reviewed; wire markers, schemas, identities, and store addresses are unchanged.

### RCR-015 — P1 — warm lookup accepted missing activation bins

- Invariant and path: `Converger.warmDetailed` cannot activate a receipt declaring `HasBin` when its activation bin directory is absent.
- Trigger and consequence: deleting that directory left receipt and contribution validation green, allowing an unusable tool to be treated as warm.
- Proof: `TestReviewWarmRejectsMissingBin` reproduced the defect; its healthy sibling, escaped JSON field spelling, and valid binless controls now pass.
- Fix: decoded `Receipt.HasBin` selects a read-only batched directory-presence check, with per-identity attribution after a failed batch (`rev-098`). JSON text spelling is not a second parser.
- Residual risk: the check proves bin-directory presence, not the integrity of every executable. Physical contribution containment remains a separate invariant.

### RCR-016 — P2 — compatibility probing mutated a missing root

- Invariant and path: `compatibilityScript` must inspect the baseline without repairing it.
- Trigger and consequence: a missing tools root was recreated while probing free space because the probe invoked `mkdir`.
- Proof: `TestReviewCompatibilityProbeDoesNotCreateTools` failed before the correction and now leaves the missing root absent.
- Fix: remove root creation from the probe (`rev-098`); missing baseline state remains diagnostic evidence.
- Residual risk: baseline repair remains operator-owned. No new live baseline change was performed.

`TestReviewDoctorWarmPathMatchesConvergedEntries` also proves PATH reconstruction parity for supported platforms and binless/binful receipts.

### RCR-017 — P1 — descendants could outlive cancellation

- Invariant: cancellation terminates the owned Linux process group without signalling a recycled group.
- Path: `internal/exec` Linux wait/reap ownership.
- Trigger and consequence: a TERM-ignoring descendant survived leader-only escalation and could continue after the caller returned.
- Proof: deterministic lifecycle tests reproduced the survivor; `internal/exec/lifecycle_linux_test.go` is the regression surface.
- Root cause and fix: `os/exec` owned only the leader wait path. The candidate retains group identity through TERM, the two-second cancellation grace, group KILL, and reap.
- Residual risk: normal output drain deliberately has no deadline; an arbitrary caller write can still block. Darwin runtime is unverified.

### RCR-018 — P2 — normal output drain could falsely fail a completed command

- Invariant: ordinary output draining cannot convert an observed command completion into transport failure.
- Path: `internal/exec` Linux wait/reap ownership.
- Trigger and consequence: output finishing after `WaitDelay` changed a completed command into a false failure.
- Proof: the paired lifecycle regression is in `internal/exec/lifecycle_linux_test.go`.
- Root cause and fix: cancellation escalation and ordinary drain shared one deadline. The candidate applies the grace only to cancellation while ordinary drain completes naturally.
- Residual risk: deliberately unbounded output draining can wait on a blocked consumer.

### RCR-019 — P2 — canonical artifacts lost their requested basename

- Invariant: a requested relative artifact identity remains its local destination through canonical resolution.
- Path: `internal/sync/pull.go` and `cmd/rexec/run.go` Syncer wiring.
- Trigger and consequence: a canonical remote source with a different basename could overwrite or create the wrong local name.
- Proof: `internal/sync/pull_test.go:TestReviewArtifactCanonicalBasename` reproduced the mismatch and passes on the candidate.
- Root cause and fix: pull construction retained the canonical source name rather than the requested relative path. The candidate carries both identities and uses the requested one locally.
- Residual risk: existing containment and no-follow destination checks remain necessary.

### RCR-020 — P1 — absent-workspace cleanup could race a new workspace

- Invariant: scratch removal requires current workspace absence under the root arbiter.
- Path: `cmd/rexec/manage.go` and `cmd/rexec/reclaim.go` cleanup scripts.
- Trigger and consequence: a workspace published after an initial absence observation could have its scratch removed as orphaned.
- Proof: deterministic two-script cases in `cmd/rexec/reclaim_test.go` failed before the candidate and targeted integration exit 0 afterward.
- Root cause and fix: custody was observed before taking the arbiter. The candidate rechecks absence while holding it.
- Residual risk: cleanup still fails closed when listing/custody evidence is unusable.

### RCR-021 — P2 — incomplete existing releases could report success

- Invariant: a release succeeds only when required built artifacts exist.
- Path: `.github/workflows/release.yml`.
- Trigger and consequence: an existing tag release with missing assets skipped creation/upload and was reported successful.
- Proof: six fake-GitHub cases in `testdata/release-workflow-test.sh` cover empty, missing, and complete releases; targeted integration exit 0.
- Root cause and fix: release-view success was treated as asset completeness. The candidate validates required assets and rejects incomplete state.
- Residual risk: this is source-only fake-CLI evidence, not a live release acceptance.

## 6. Fixes made

All fixes are integrated into local `main`; the `review-*` branches and worktrees are preserved.

| Scope | Integrated commits | Verification |
| --- | --- | --- |
| Convergence and rsync paths | `rev-079` | Deterministic RED/GREEN, real rsync, race suite, fragmentation fuzz. |
| Execution certainty and session bounds | `rev-298`, `rev-300`, `rev-398` | Lifecycle and scanner regressions; final command/remote race suites. |
| Configuration, metadata, CLI, logging | `rev-146`, `rev-404`, `rev-274`, `rev-240`, `rev-106`, `rev-220` | Private canaries, path/FIFO/parser cases, fresh verification. |
| Pytest parity | `rev-267` | Supported-form grammar comparison. |
| Worker receipts, deadlines, warm health, probe | `rev-030`, `rev-098`, `rev-268` | Exact EOF, helper fault matrix, binless/escaped-key controls, reviewed v2 goldens. |
| Linux subprocess lifetime | `rev-086` | Descendant, slow-drain, cancellation-during-drain regressions and repeated runs. |
| Artifact mapping and cleanup custody | `rev-096`, `rev-072` | Exact requested destinations, non-deleting pulls, deterministic publication race. |
| Release completeness | `rev-163` | Six fake-GitHub cases and shellcheck. |
| Doctor repair policy | `rev-417` | Existing-only repair, missing sibling, stale receipt, failed repair, read-only setup checks. |
| Gate corrections | `rev-170` | Narrow lint corrections; final full Go gate passes. |

The owner explicitly chose automatic repair during ordinary runs and then requested doctor repair too. Doctor is an approved behavior change, not a twenty-second defect: it repairs rejected existing declared identities after compatibility validation and rechecks readiness. It does not acquire missing tools/packages, execute project remedies, or reclaim unrelated residue. `setup --check` and compatibility probes remain read-only.

## 7. Regression tests added

- Execution-boundary certainty and cancellation.
- Bounded worker-session output handling.
- Persistent receiver-refusal convergence.
- Exact rsync display-path decoding with real rsync.
- Progress parser fragmentation property fuzzing.
- Preserve-path validation.
- Trailing-whitespace Git roots.
- Bounded irregular lock-holder metadata.
- CLI separator/value equivalence.
- Typed/value-free persistent diagnostic summaries.
- Pytest policy/transform recognition parity.
- Worker receipt, deadline, warm activation, compatibility, and PATH parity probes.
- Doctor existing-only repair and ordinary-run rejected-receipt replacement.
- Linux descendant escalation, slow output drain, and cancellation during draining.
- Requested artifact destinations, absent-workspace cleanup custody, and release completeness.

## 8. Areas reviewed with no finding

- Host validation and local SSH option boundary remain covered at configuration and sink layers.
- POSIX shell quoting retained correct single-argument behavior for inspected command/env paths.
- Pytest recognition tables agreed over the generated supported grammar corpus.
- Doctor/execution PATH reconstruction agreed over supported platforms and binless/binful receipt forms.
- Progress parser evidence and byte observations were invariant under tested fragmentation; 541,597 fuzz executions found no additional defect.
- Current FR-031 core holder protocol retained lstat/open/flock/identity/generation checks in the inspected paths; the adjacent cleanup race is recorded separately as RCR-020.
- No production progress-parser change was needed.

## 9. Historical-bug mutation results

All records 001–014 were mapped from the original faulty assumption to sibling subsystems and current protections. This produced confirmed follow-ups in the same families as bugs 002, 004, 005, 007, 008, 009, and 014. Negative evidence was recorded for package-manager operand validation, retained-descriptor shell opens, inode test oracles, private fixture roots, and named workspace reclamation. Historical evidence files were not rewritten.

## 10. Concurrency and race review

Focused race suites passed for the execution, metadata, convergence, worker, artifact, cleanup, and doctor fixes. The final integrated `make go-check` passed all 13 race/coverage packages at `rev-268`.

RCR-017 and RCR-018 are corrected: Linux owns process-group escalation and reaping, while ordinary output drain deliberately remains unbounded. Darwin runtime remains unverified.

## 11. Data-integrity and containment review

Path canonicalization, no-follow operations, cleanup custody, artifact retrieval, scratch ownership, preserve handling, and Git-context hardlink repair were reviewed. Confirmed ordinary defects in preserve validation and rsync recovery identity have integrated fixes.

RCR-019 through RCR-021 were deterministically reproduced, corrected, and independently confirmed.

## 12. v0.9 progress-specific review

The complete v0.8.0-to-v0.9.0 progress history was inspected. The streaming parser preserved itemize/diagnostic evidence across CR/LF boundaries in the current fragmentation matrix, including records longer than 512 bytes and unknown records before itemize lines. A ten-second fuzz run executed 541,597 cases without a new parser defect.

The progress-enabled convergence path did expose RCR-001, which also reproduces with progress disabled. Quiet-mode production code was not changed by the convergence fix. Reporter backpressure at lifecycle boundaries remains the documented behavior; no incorrect consequence was demonstrated.

## 13. Documentation consistency

Branch `review-docs` corrects current guidance without rewriting historical evidence:

- v0.9.0 install examples and release evidence links.
- Current compact scratch layout and remote-only subprocess description.
- Repository-independent `version` alias documentation.
- The fact that each run re-materializes and proves current Git context.
- Current worker/client specification pointers and deployed v2 worker state.

The specification-authoring workflow reconciled current release status, date-qualified legacy duplicate revision labels, added FR-037 progress traceability, and recorded the owner's run/doctor repair decisions. Client revision 0.14 and worker revision 0.8 remain in `review` lifecycle status; the authoring process did not imply approval or live acceptance.

`docs/usage.md` and help describe doctor repair and read-only setup checks. STATUS, TODO, architecture, and specification pointers are current. Bug records 015–023 preserve grouped causes, fixes, and lessons for RCR-001–021. Historical release evidence is retained and not relabeled as proof of these source corrections.

## 14. Remaining uncertainties and limitations

The source review is complete. Darwin arm64 cross-build passed, but Darwin runtime was not exercised. No live candidate acceptance, release hash verification, hosted CI, push, installation, deployment, or worker configuration change was performed. Normal output drain deliberately remains unbounded after command completion.

## 15. Verification commands and exact results

| Scope | Command | Result |
| --- | --- | --- |
| Baseline | `rexec -- make go-check` | Exit 0. |
| Execution RED | `rexec -- go test ./cmd/rexec ./internal/exec ./internal/remote -run '^TestReview' -count=1 -timeout=60s` | Exit 1 with five intended reproductions. |
| Execution final | `rexec -- go test -race ./cmd/rexec ./internal/remote -count=1 -timeout=180s` | Exit 0. |
| Metadata RED | `rexec -- go test ./internal/config ./internal/runlog ./internal/workspace ./internal/lock ./cmd/rexec -run TestReview -count=1 -timeout=90s` | Exit 1 with intended reproductions. |
| Metadata final focused | Focused race command below | Exit 0. |
| Convergence RED/GREEN | `rexec -- go test ./internal/sync -run TestReview -count=1` | Exit 1 before fixes; exit 0 after fixes. |
| Convergence fuzz | `rexec -- go test ./internal/sync -run '^$' -fuzz '^FuzzProgressFragmentation$' -fuzztime=10s -parallel=4` | Exit 0; 541,597 executions. |
| Convergence final | `rexec -- make go-check` | Exit 0; all 13 packages pass race/coverage, lint 0, called vulnerabilities 0. |
| Worker probes | Selected worker/cmd reliability tests recorded in `.workflow/review/worker-red.log` | Exit 1: four intended RED cases; PATH parity GREEN. |
| Documentation | Prettier and markdownlint over the five changed files | Exit 0. |
| Documentation handoff checks | `legacy handoff checker validate --repo .` and `drift-check --repo .` in `review-docs` | Exit 0. |
| Final integrated source | `rexec -- make go-check` at `rev-268` | Exit 0; all 13 race/coverage packages pass, lint 0, module/vet/build/audit gates pass. |
| Final Darwin arm64 | `rexec -- env CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build ./...` at `rev-268` | Exit 0; build-only evidence. |
| Release regression | `rexec --shell 'bash testdata/release-workflow-test.sh && shellcheck testdata/release-workflow-test.sh'` | Exit 0; six fake-GitHub cases pass. |
| Current specifications | `legacy spec checker validate --strict` and `spec lint --strict` on both specification files | Exit 0. |
| Final handoff | Full and session-boundary `handoff validate`, `drift-check`, `shape-check`, and `size-report` | Exit 0; no residual findings. |
| Documentation corpus | Locally derive the exact tracked Markdown/JSON/JSONC/YAML file list; run Prettier and markdownlint through rexec | Exit 0; 73 Markdown files, zero lint issues. |

The exact metadata command was:

```bash
rexec -- go test -race ./internal/config ./internal/runlog ./internal/workspace ./internal/lock ./internal/parallel ./cmd/rexec -run 'TestReview|TestTransformExplicitReason' -count=1 -timeout=90s
```

The first combined Go gate exited 2 for 18 lint findings, although its race suites passed. The narrow lint corrections and residual deadline correction were followed by the successful final full gate. Govulncheck reported zero called vulnerabilities; it also identified one imported-package and seven required-module vulnerabilities that this code does not call.

Fresh independent verification confirmed claims A–H at `rev-268` with no remaining concrete defect. Those claims cover subprocess lifetime, artifacts, cleanup, doctor, release completeness, worker transactions, summary provenance, and specification consistency. Earlier independent verification covered the remaining initial findings. Verification used source inspection and recorded private-fixture results; the verifier did not execute tests or perform mutations.

Final logs are retained under ignored `.workflow/review/`, including `final-go-check.log`, `final-darwin-build.log`, and `verification-final.md`. This report, committed regression tests, and bug records are the durable evidence index. No live candidate, external publication, or deployment result is inferred from these checks.
