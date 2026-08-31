# FR-031 arbitration, custody, and mixed-fleet proof summary (EV-005)

Plan `2026-08-31/rexec-v0-6-0-fr031`, task T11. Requirement-level record for REQ-022 and REQ-023 (GitHub #17), covering proofs PV-T11-001 … PV-T11-006 against the integrated implementations of T2, T3, T6, T7, and T8 at base `rev-389`.

All proofs live in `cmd/rexec/exclusion_custody_test.go`. Nothing in them simulates a lock: each case runs the shipped worker scripts — `internal/remote`'s bootstrap-and-hold holder, `reclaim`'s `remove_locked`/`remove_unprotected`, and `clean --all`'s `cleanWorkspaceScript` — through a real `sh` against a real workspaces root, and makes every exclusion assertion with util-linux `flock(1)` from an independent process, which is the oracle the other party would use. The Go gate runs on the Linux worker through `rexec`, so the account and the kernel these proofs observe are the worker's.

Every race is **staged, not timed**. A stub shadowing one tool a script calls announces that the script has reached a named point and then blocks until the test releases it. T11's invariant is binding on the unlock-gap case in particular: the remover must be shown to acquire and revalidate inside the interval, so an outcome of `active` there fails the case rather than passing it.

## Status

**Green.** All six proofs pass, each with its negative control, and no assertion was weakened, skipped, or removed to obtain the green run. No defect was found in the integrated implementations; nothing outside the two files T11 owns was changed.

Run them with:

```bash
rexec -- go test ./cmd/rexec/ -run BootstrapArbitration -count=1
rexec -- go test ./cmd/rexec/ -run SlowSyncSurvivesReclaim -count=1
rexec -- go test ./cmd/rexec/ -run ObjectlessCustody -count=1
rexec -- go test ./cmd/rexec/ -run ReleasedClientExclusion -count=1
rexec -- go test ./cmd/rexec/ -run FirstAttemptArbitration -count=1
rexec -- go test ./cmd/rexec/ -run PublicationUnlockGap -count=1
```

## Proofs

| Proof | Test | Decisive assertion and its control |
| --- | --- | --- |
| PV-T11-001 | `TestBootstrapArbitrationPausedRemoverFindsALandedBootstrap`, `TestBootstrapArbitrationBootstrapWaitsForARemoverAtTheRename` | A remover paused inside `flock -x 6`, having already classified the candidate objectless, meets a complete bootstrap and re-checks under the root hold: it hands the candidate back to the object-bearing custody, contends with the bootstrap's shared hold, reports `active` at exit `0`, and leaves no grave. Mirrored order: the remover holds the root from its absence re-check through the rename, and an ordering log records `remover-at-rename` before `bootstrap-took-root`, after which the bootstrap prepares a fresh workspace (the removed mirror gone, its own present). Control: a regular file at the workspaces root unlinked and recreated for the whole case changes no outcome, which an implementation arbitrating on a file rather than on the root directory's inode could not survive |
| PV-T11-002 | `TestSlowSyncSurvivesReclaimUntilTheSpanEnds`, `TestSlowSyncSurvivesReclaimCustodySpansABlockedDeletion` | A workspace whose stamp is 24 hours old against a 1 h cutoff — FR-030 has already decided it removable — is reported `active` and kept at exit `0` while a live span holds its object, and is removed by the identical command once the span, and only the span, has ended. With the deletion of the renamed tree blocked mid-flight, an independent exclusive probe of the object inside the grave contends on every attempt throughout. Control: the same case against a mutant that closes the descriptor at the rename, where the probe must and does succeed |
| PV-T11-003 | `TestObjectlessCustodyReleasesTheRootAtTheRename`, `TestObjectlessCustodyRaceBetweenCleanAllAndReclaim` | With an **objectless** workspace's deletion blocked at the same point, a probe of the workspaces root **succeeds** on every attempt — the deliberately opposite result to PV-T11-002, because holding the root across a deletion would serialize every unrelated bootstrap behind it. Control: a mutant retaining the root through the deletion, whose probe must and does contend. Race: `clean --all` and `reclaim` driven concurrently at one workspace, five rounds under each custody, always yield exactly one `removed`; the loser reports `absent`, `active`, or `failed`, never a second removal, and no grave survives |
| PV-T11-004 | `TestReleasedClientExclusionIsNeitherBlockedNorOpening` | The released v0.5.0 removal grammar removes a workspace whose exclusion object is held exclusively, so it is not blocked by the object. Control: the current script in the identical position reports `active` and keeps the workspace, so the reading is attributable to the client and not to the fixture. "Never opens" is decided by a writer-less FIFO at the object's name: any party that opened it would block forever, and the released removal completes. The released listing also admits an object-bearing workspace with the same `stamp` signal and never enumerates the object itself |
| PV-T11-005 | `TestFirstAttemptArbitrationOnAWorkerWithNoState`, `TestFirstAttemptArbitrationRemoverOfAnObjectBearingWorkspaceNeverTakesTheRoot` | A workspaces root holding nothing at all — no arbitration state of any kind, because D-017 leaves none to have — is arbitrated on the first attempt: the object is published with its token, the mirror directory is created, and the root afterwards holds exactly one entry, the workspace. A removal of an object-bearing candidate completes while an independent process holds the root exclusively. Control: the objectless candidate in the identical position does **not** complete while that hold is in force and finishes only once it is released, so the object-bearing success is attributable to never taking the root |
| PV-T11-006 | `TestPublicationUnlockGapRemoverAcquiresAndFindsTheWorkspaceIneligible`, `TestPublicationUnlockGapStampOrderingNegativeControl` | The creator is paused inside `flock -u 7`, after the real unlock and before the shell reaches `flock -s 7`; the object is asserted unlocked, so the staged interval is the specification's own. In it: the current `reclaim` acquires (an `active` outcome fails the case outright), revalidates, fails its under-lock stamp-age re-check against the freshly refreshed stamp, releases, renames and deletes nothing, and exits `0` reporting `skipped-newer`, after which the creator's downgrade and revalidation still complete. The released pre-v0.6.0 `reclaim`, which opens no object, is stopped in the same interval by the stamp and the age threshold alone. `clean --all` from a second checkout addresses the workspace identity that checkout derives, reports `absent`, and leaves this workspace and its object untouched. **Decisive control:** a holder mutated to refresh `last-used` after the downgrade instead of before releasing the exclusive hold loses the workspace — outcome `removed`, workspace gone — which is the ordering the requirement makes normative |

## The two deliberately opposite blocked-deletion probes

Both are staged identically: a `rm` shim pauses with the renamed tree still on disk, the test probes five times over the blocked interval, and the removal then completes and reports `removed`.

| Custody | Probe target | Required result | Why |
| --- | --- | --- | --- |
| Object-bearing | the exclusion object inside the grave | **contends** throughout | One indivisible custody: no observer may find the object unlocked while any part of the removal is in flight, and the descriptor stays valid on the unlinked inode |
| Objectless | the workspaces root directory | **succeeds** throughout | The root is released at the rename. A renamed tree cannot be found, opened, or bootstrapped, so holding the root longer buys nothing and would queue every unrelated bootstrap on the worker behind one deletion |

Each is paired with the mutant that produces the other result, so neither reading can be an artifact of the fixture.

## Mixed-fleet oracle

The released half of PV-T11-004 and PV-T11-006 runs the verbatim v0.5.0 listing and removal grammar embedded in `cmd/rexec/reclaim_reference_test.go` as `releasedWorkspaceListScript`, `releasedReclaimWorkspacesScript`, and `releasedWorkspaceNamePattern`. Their provenance is recorded there: extracted from `git show v0.5.0:cmd/rexec/reclaim.go`, with the retained binary `bin/rexec-v0.5.0.rollback` (sha256 `599115d31a32421e4e5fa8e5dee6d164a6c7eca142aa1598d0926f78378948af`) as the oracle of record. A copy rather than this package's own constants is the point: a case reading the current constants would keep passing after an edit changed the released contract.

### Revision 0.12 delta

Specification revision 0.12 corrected the released-client interop contract to per-workspace **privatization** rather than retained sharing, on the live refutation recorded in [`released-client-interop.md`](released-client-interop.md). That correction lands on EC-027 and FR-015 — the FR-029 Git-context deduplication contract, whose object pass writes each object's transfer time and so makes a released client's size-and-modification-time comparator replace every object with a private copy.

It does not touch the contract T11's mixed-fleet proofs quote. Those quote **EC-024** and FR-031's **Conditional guarantee**: a released pre-v0.6.0 client neither opens nor is blocked by the exclusion object, so a workspace it shares keeps exactly the FR-030 exposure. EC-024 is unchanged in 0.12, and the mechanism the proofs exercise — a client that takes no exclusion lock and honours the stamp and the age threshold — is the same one both revisions describe. Revision 0.12 also records `reclaim` interop as unchanged, which PV-T11-004's listing sub-case measures directly.

## Gates

| Gate | Command | Outcome |
| --- | --- | --- |
| Go | `rexec -- make go-check` | exit `0` (all packages green, `0 issues.`, `cmd/rexec` coverage 85.6%) |
| Proof stability | `rexec -- go test ./cmd/rexec/ -run '<the six patterns>' -count=5` | exit `0`; no flake in five consecutive runs of every staged race |
| Format | `make go-format` | clean |
| Markdown | `npx prettier --check`, `npx markdownlint-cli2 --no-globs` on this file | clean |

## Limitations

- Every case runs on one host with a local filesystem. The live-worker equivalents are T15's, and PV-T11-002 in particular does not discharge PV-T15-001: it is not subject to the `1h` `--older-than` floor, because it ages the stamp rather than producing a synchronization that genuinely exceeds it.
- `clean --all` from a second checkout is proved at the removal script's boundary, driving the script with the workspace identity the second checkout derives. The refusal is structural rather than a runtime check: `removeOwnWorkspace` derives its base name from the invoking repository's own resolved workspace and validates it against the workspace identity grammar and the containment helper, so no invocation can address another repository's workspace to begin with. No client API accepts a foreign base name, which is why the proof asserts the outcome (`absent`) and the target workspace's survival rather than a rejection message.
- The staged pauses hold an interval open for as long as the test needs, which is what makes them deterministic. They prove that the specified ordering is correct when the interval is entered; they do not measure how often it is entered in production, which is neither claimed nor required.
