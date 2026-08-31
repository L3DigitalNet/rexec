# FR-031 holder-loss matrix proofs (EV-004)

Plan task T10 of `docs/plans/2026-08-31-rexec-v0-6-0-fr031.md`, issue #17. Base commit `rev-099` (T1-T9 and T11 integrated; T5's `loss-classification-v1` is the behaviour under test).

## Status

Green. Proofs PV-T10-001 through PV-T10-004 are asserted in `cmd/rexec/exclusion_loss_test.go`. No defect was found in the integrated code: every case was green against T5's implementation as shipped, and the decisive control below was verified by mutating that implementation temporarily and confirming the case turns red.

## How every case is staged

The classification boundary FR-031 fixes is the client's own observation at the proven-hold decision, never the `exec` instant and never the moment of the kill. Each case is therefore staged against that boundary and against nothing else:

- **Fail-closed** — a `flock` shim shadows the wrapper's own `flock -s 7`, which runs strictly before it prints the proven-hold report. The shim lets the span holder's identical first call through, kills the holder's whole process tree on the second, waits for every one of those pids to be reaped, and only then execs the real `flock` so the report is released. The reap is the synchroniser rather than a sleep: the shell can only see a pid disappear after this test binary's own `Wait` returned for it, which is what publishes the session's exit to the client.
- **Pass-through** — the same shim shadows the wrapper's `flock -s 9`, the stamp lease, which the wrapper reaches only by having read the go-ahead. The kill therefore lands after the client committed to starting the command and before the command runs. The second staging kills the holder from inside the requested command itself.
- **Retrieval in flight** — the holder is killed by the retrieval's own `rsync`, after it has written a byte into the destination and before it returns.

`clean --cache`, `clean --all` and `reclaim` are driven as the shipped scripts and the shipped client command against a real workspaces root, with util-linux `flock(1)` from an independent process as the only exclusion oracle.

## Proofs

- **PV-T10-001 GREEN — a loss observed inside synchronization.** `TestLossDuringSyncEndsTheInvocationAndTransfersNothingFurther` covers both drains that lie inside synchronization: the transfer boundary and the Git-context materialization boundary, the second with `[sync].git_context` enabled and real transfers so the phase verifies its own result. Each exits `22` with `exclusion_lost` at that phase, and "nothing further" is asserted on the transports: the command wrapper was never launched, no retrieval pass ran although `--pull` was requested, the local canary never started, and the record carries no command status and no pull outcome.
- **PV-T10-002 GREEN — the mandatory pre-answer drain, decisively.** `TestLossNoNotificationStillWithholdsTheGoAhead` kills the holder before the report is released and delivers no asynchronous notification at all: the holder writes exactly one protocol line in its life, at acquisition, and the client consumed it before the staging begins. The go-ahead is still withheld, the invocation exits `21` with `exclusion_lost` at `execute`, the canary never ran, the wrapper created no invocation scratch, and no retrieval followed. The diagnostic is asserted too, because it separates the two ways of reaching this status: the client must fail because it observed the loss, not because the wrapper could not prove a hold — the wrapper's hold is legitimate throughout and it does report it.
  - **Decisive control, verified.** Replacing `observeSpanLoss(a.span)` in `holdAnswer.decide` with an empty observation — a client whose "already observed" test reduces to not looking — makes this case fail: the go-ahead is sent, the requested command runs, and the invocation ends at `24` with the retrieval refused after the fact instead of at `21` with nothing started. The mutation was reverted; it is not part of the commit.
- **PV-T10-003 GREEN — the pass-through side and its two controls.** `TestLossPassThroughIsIdenticalForBothStagings` runs the two EC-029 stagings — go-ahead committed with the command not yet started, and the command already running — and compares their whole outcomes for equality rather than only checking each: exit `7`, outcome `command_exit`, recorded command status `7`, `remote_execution` `started`, and the stderr warning naming the observed status. `TestLossPassThroughRefusesTheRetrieval` proves the retrieval refused before it began (EC-030, exit `24` with `pull_refused_exclusion_lost`), ERR-007's precedence (a command exiting `3` keeps `3` and `command_exit` with the refusal recorded beside it), and the abort in flight (EC-031, staged by losing the holder inside the retrieval, with the partial bytes left in place and the abort disclosed).
  - **Control 1, transport loss.** `TestLossPassThroughTransportLossStaysCompletionUnknown` drops the command transport only, with the span holder alive, and asserts ERR-006 completion-unknown at exit `23` with `possibly-started` and no exclusion outcome of either kind (FR-011 re-proved).
  - **Control 2, the committed go-ahead.** The first staging of `TestLossPassThroughIsIdenticalForBothStagings` is that control by construction: the kill lands after the client committed to the go-ahead and before the command started, and the required outcome is pass-through, not the fail-closed row.
- **PV-T10-004 GREEN — the execution hold is independent of the dead holder.** `TestExecutionHoldIndependenceOfADeadHolder` acquires a real span holder, kills and reaps it, and then holds the wrapper at a staged point inside its command's lifetime. With the holder dead, `reclaim` reports `active` and `clean --all` reports `active`, both at exit `0` with the workspace still present; `clean --all` is the discriminating half, because it honours no stamp and no age, so only the wrapper's own hold can be keeping it. The stamp is re-aged past the cutoff before `reclaim` runs, so its outcome is about the hold and not about freshness. A concurrent `clean --cache` then removes the stamp it targets while leaving the exclusion object's bytes intact and the wrapper's shared hold unbroken — plan D-015's point, that the stamp could never have been the lock. The wrapper is still running at that instant, and after it exits the object becomes exclusively lockable again.
  - **Control.** The same `clean --all` against the same workspace removes it once the wrapper has exited, so the two `active` outcomes above cannot be a workspace kept for an unrelated reason.

## Commands

```text
rexec -- go test ./cmd/rexec/ -run LossDuringSync
rexec -- go test ./cmd/rexec/ -run LossNoNotification
rexec -- go test ./cmd/rexec/ -run LossPassThrough
rexec -- go test ./cmd/rexec/ -run ExecutionHoldIndependence
rexec -- make go-check
```
