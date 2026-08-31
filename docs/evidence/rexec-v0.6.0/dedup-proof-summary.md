# FR-029 deduplication proof summary (EV-003)

Plan `2026-08-31/rexec-v0-6-0-fr029`, task T4. Requirement-level record for FR-029 (GitHub #16), covering proofs PV-T4-001 … PV-T4-011.

All proofs live in `internal/sync/gitcontext_dedup_test.go` and drive the real system `git` and the real system `rsync` between temporary directories with no remote host, because every property here is a statement about inodes rsync did or did not link and about attributes it did or did not write onto an existing entry. The file carries a `linux` build tag: the assertions read `syscall.Stat_t` and the ownership drift class needs POSIX supplementary-group semantics. The Go gate for this repository runs on the Linux worker through `rexec -- go test`, so the account these proofs observe is the worker's rexec account.

Run them with:

```bash
rexec -- go test ./internal/sync/ -run Dedup -count=1
```

## Status

**Green.** All eleven proofs pass. Ten passed against the T3 implementation at `rev-412`; one assertion inside PV-T4-002 failed there for a real reason, and the defect it exposed was fixed by the correction commit `fix(sync): keep a degraded Git context reference silent (#16)` on `fr029-t4` — see [Resolved defect](#resolved-defect-caller-visible-warning-on-a-degraded-reference) below. No proof was weakened, skipped, or removed to obtain the green run.

## Proofs

| Proof | Test | Decisive assertion and its control |
| --- | --- | --- |
| PV-T4-001 | `TestIntegrationDedupSharingLinksOneCopy` | Every object file in two workspaces of one repository is one inode with link count ≥ 2, shared with the reference and with the sibling; the three object stores together occupy about one copy of unique-inode bytes while naming more than two. Control: the same fixture materialized with no reference shows link count 1 and about two copies, so the sharing assertion cannot pass vacuously. Paired with the objects-only assertion. |
| PV-T4-002 | `TestIntegrationDedupDegradedReferenceStillMaterializes` | Absent, unusable, partially written and three-way-concurrent references each yield a complete, provable context byte-identical to one materialized with the feature off, at exit `0`, with no `--link-dest` emitted in the degraded cases. Control (`a damaged private object is repaired with no reference`): with no reference at all, a private object damaged in place with size and modification time preserved, and separately one damaged by `chmod` alone, are each repaired on a new inode with the source bytes and the source mode — the refuted "degradation runs exactly as today" reading fails here. |
| PV-T4-003 | `TestIntegrationDedupRelinkEventuallyShares` | A workspace materialized unshared (link count 1 asserted first) becomes shared with the reference on a later materialization, which is reachable only because of the D-005 pre-removal. Paired with the objects-only assertion. |
| PV-T4-004 | `TestIntegrationDedupIsolationSurvivesWorkerSideGit` | `commit`, `reset --soft`, `repack -a -d`, `prune --expire=now` and `gc --prune=now` in one workspace leave both siblings provable (`rev-parse HEAD` and `fsck`) with every shared object's inode, mode, modification time and bytes unchanged. Control (`non-vacuity`): an in-place write through a sibling _is_ visible in the other, so the unchanged-readings assertion is not vacuous. |
| PV-T4-005 | `TestIntegrationDedupInPlaceExposureRepairsPerWorkspace` | Three workspaces A, B, C of one repository plus a second repository's workspace D. A size- and modification-time-preserving in-place write through A is observed in A, B, C and the reference, in D never, and in the local repository never (bytes, inode, mode and mtime all unchanged locally). Materializing A repairs A and the reference on new inodes and leaves B and C on the inodes they already named; materializing B repairs B alone; removing the context reference rebinds no surviving entry and repairs nothing; `clean --all` in C removes it and its next materialization yields a correct, provable context. Inode identity after every step is what discriminates this from the refuted propagation model. |
| PV-T4-006 | `TestIntegrationDedupPreservesTheFR015Invariants` | With sharing switched on: the allow-list still withholds the credential-bearing config and the hook from the mirror _and_ from the reference (content search over both trees), `ValidateRelativeArtifact` still refuses `.git`, `.git/objects` and `./.git/config` with `ErrGitMetadata`, HEAD is unmoved across the transfer and the mirror resolves the same revision, and the local `.git` tree digest is unchanged afterwards. |
| PV-T4-007 | `TestIntegrationDedupContentComparisonReplacesDamagedObjects` | A shared object modified in place with size and modification time preserved is replaced on the next materialization of that workspace and at the reference, each on a new inode with the source bytes. This is precisely the case the released size-and-time comparator cannot see. |
| PV-T4-008 | `TestIntegrationDedupModeRepairIsPerWorkspace` | A shared pack `chmod 000`-ed through A is unreadable to Git in A, B and C and mode 000 at the reference. Materializing A gives A and the reference readable entries on **different** inodes; B still names the unreadable inode and `git log` still fails there; materializing B repairs B alone and leaves C unreadable. Decisive control: an implementation repairing by `chmod` on the existing linked inode would make B readable without B being materialized, which these assertions fail on. The case refuses to run as root, where mode 000 would not deny a reader. |
| PV-T4-009 | `TestIntegrationDedupMetadataDriftIsNotRepaired` | Two drift classes, neither skippable. A modification-time-only change and an ownership-only change are each observed in all three workspaces and in the reference, are still observed after every workspace has been materialized (with inode identity proving no entry was rebound), survive `clean --all` in one workspace — whose next materialization is asserted **by inode identity** to hardlink the very same drifted inode back from the surviving reference — and clear only after every workspace and the reference have been unlinked, after which the object appears on a new inode with correct metadata. The ownership class re-groups the object to a supplementary group of the account running the test and **fails** (`t.Fatal`, never `t.Skip`) with the operator remedy when the account has none. |
| PV-T4-010 | `TestIntegrationDedupNoMetadataWriteReachesASibling` | An untouched sibling's entry is unchanged in inode, mode, modification time, uid and gid while another workspace and the reference are repaired, and again while a metadata-drifted object is materialized in two workspaces. Link count is deliberately excluded from the comparison: it falls as siblings are repaired onto new inodes, which is the correct per-workspace behavior. |
| PV-T4-011 | `TestIntegrationDedupObjectsOnlyKeepsMutableFilesPrivate` | After two workspaces materialize against one reference, every non-object file in each context — a packed ref, an unpacked ref, `packed-refs`, HEAD, the index and the generated `config` — has link count exactly 1 and shares an inode with neither the reference nor the sibling, while every object file is shared; the reference holds no `refs`, `HEAD`, `index`, `config` or `packed-refs` at all. Behavioral form: a `git update-ref` in one workspace is invisible in the sibling. The refuted construction — `--link-dest` at the whole `{reference}/context` on a combined objects-and-refs pass — fails this case. |

The T4 invariants are carried structurally: every sharing proof also runs the objects-only assertion, every repair proof runs against three workspaces and records inode identity at each step, and no proof asserts, implies, or depends on removal of the context reference repairing anything.

## Resolved defect: caller-visible warning on a degraded reference

Fixed by the correction commit `fix(sync): keep a degraded Git context reference silent (#16)` on `fr029-t4`, which carries `Plan-Corrects: T3` and `Plan-Discovered-From: PV-T4-002`. The record below is kept because the red proof is the evidence that the fix is load bearing.

FR-029 requires that when the reference is absent, incompletely populated, or being written concurrently, the system "shall not fail, warn at the caller, or alter any exit status", and its acceptance clause requires a degraded materialization to emit "no caller-visible failure".

The T3 implementation swallowed the reference pass's _error_ and logs it, but the pass's standard error was teed to the caller's writer before that decision was reached (`runGitContextPass` in `internal/sync/gitcontext.go` wrote rsync's diagnostics through `stderrTail`, whose sink is `os.Stderr` in production — `syncer.Stderr = os.Stderr` in `cmd/rexec/run.go`). A reference failure therefore printed rsync's error text to the user's terminal on an invocation that succeeded at exit `0`.

Observed before the fix (paths shortened), from `TestIntegrationDedupDegradedReferenceStillMaterializes/unusable_reference_degrades_silently`:

```text
materializing …/unusable wrote to the caller's stderr:
"rsync: [Receiver] mkdir \"…/no-such-parent/deeper/context/objects\" failed:
No such file or directory (2)\nrsync error: error in file IO (code 11) at
main.c(800) [Receiver=3.4.1]\n"
```

The concurrent class reaches the same code path when two materializations race to create the reference's `objects` directory, which was observed on one run as `mkdir … failed: File exists (17)` from two of the three concurrent invocations. Both are exactly the classes FR-029 names as silent.

The proof was left asserting the requirement, and the correction was made in `internal/sync/gitcontext.go`: `runGitContextPass` and `pushGitContextObjects` now take the writer that receives rsync's diagnostics instead of reading `Syncer.Stderr` themselves. The workspace passes are given `Syncer.Stderr` and keep the released fail-closed reporting byte for byte; the reference detect and transfer passes are given `io.Discard`, so only the bounded tail each pass already kept for its returned error survives, and that text reaches the `slog` degradation record and nothing else. Exit status, argv construction and pass ordering are untouched, and PV-T3-001 … PV-T3-008 and PV-T4-001 … PV-T4-011 pass unmodified.

## R-006: cost of the content-and-mode comparison

D-008a adds an itemized dry run and `--checksum` to the object pass, replacing rsync's size-and-time heuristic. Measured on the reference worker through `rexec --shell`, timing a **warm** pass (destination already correct, nothing to transfer) in both configurations:

| Corpus | Released `-rlptD --delete` | `-rlpD --delete --checksum` dry run plus real pass |
| --- | --- | --- |
| This repository's mirrored working tree, 219 files | 50 ms | 110 ms |
| Synthetic store, 5000 files of 2 KiB each | 130 ms | 349 ms |

The comparison costs roughly 2.2–2.7× the released warm pass, an absolute addition of tens to a few hundred milliseconds at these sizes, and it scales with the number and size of object files because both ends are read in full. The corpora are proxies — a synthetic flat store and this repository's working tree, not a large real object store — so the ratio is the durable reading here, not the absolute figures; the live measurement on a real object store belongs to T8. The cost buys the property FR-029 states in terms, so a material regression is a measurement to return to the owner rather than a licence to weaken the comparator.

## Scope of this record

No repository file contents, command contents, or full test logs are reproduced here. Paths in the quoted diagnostic are shortened to their significant tail.
