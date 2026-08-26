# Bug 009 — Exclude rules protected matching receiver content from `--delete`

## Symptom

Three related defects (GitHub issues #9, #10, #11): stale content survived under the sync mirror despite matching an exclude rule, including orphan directories and nested Git-worktree trees left behind by earlier legs. Confirmed live on the worker mirror, where `example-cli` had accumulated six stale `.claude/worktrees/*` legs.

## Cause

rsync's ordinary (non-perishable) exclude rules protect matching receiver-side content from `--delete`, not just from being sent. An excluded path already present on the mirror was therefore never removed, no matter how it became excluded or stale. Reproduced on rsync 3.5.0.

## Fix

- Every exclusion is now a perishable filter rule (`--filter=-p`), so excluded receiver content is deletable again.
- Nested Git worktrees are handled separately, rather than relying on rsync excludes alone.
- That handling is a sender-side hide rule (`--filter=H /rel`) plus a pre-transfer purge through `remote.Client.RemoveManyUnderRoot` (one round trip).
- rsync's "cannot delete non-empty directory" stdout line is no longer counted as churn.
- Mirror-side non-convergence (a path re-itemized while locally unchanged, or an undeletable directory) now gets one bounded recovery removal.
- That removal is at most 50 paths, else none attempted, via an os.Root-safe local removal or a realpath-safe remote removal.
- It is followed by one granted pass outside `[sync].max_passes`.
- Failure surfaces as `*sync.MirrorError`/`ErrMirrorDiverged`, exit 22, with a new history `failure_kind` (`mirror_divergence`).
- The failure message names the offending paths and advises `rexec clean`.
- Residual (documented, not fixed): content excluded after it was already mirrored, under a directory that still exists locally, still requires `rexec clean` to remove.

## Verification

- Live E2E against the real worker on a scratch repository: issue #10's orphan directory was deleted.
- Issue #11's nested worktree was purged, including one nested under an already-excluded parent directory.
- Remote `make go-check` green (13 packages, lint 0, govulncheck 0).
- A pre-existing `-race` flake in `TestNoExecutablesProbeWhenNothingNeedsOne` was also fixed.
- It ran the real `go` binary, racing the telemetry writer against `t.TempDir`; it now uses an inert stub.
- Cross-agent (Codex) code review of the fix found 2 High and 3 Medium findings, all fixed before closeout.
- High: an ancestor-symlink escape in local removal; silent success on a protected-only stuck set.
- Medium: whitespace-trimmed paths; bounding before filtering (removing the separate 500-path probe cap); a help-wording gap.
- The `example-cli` mirror itself was not yet re-synced this session: another session held its sync lock (verify.sh running since 17:11Z).
- Its six stale legs will clear on the next sync if `.claude/worktrees/` is not excluded there; otherwise `rexec clean` is required.

## Lesson

An rsync exclude rule alone only stops a path from being _sent_; it also protects any already-present receiver content with the same match from `--delete`.

Any mirror-convergence design that relies on excludes to keep stale content off the receiver must either make every exclude perishable (`--filter=-p`) or purge the excluded paths explicitly before or after the transfer.

Issue #9's superficially similar "legacy layout" symptom (`diagnostics.log`/`last-run.log` lines dated 2026-08-09/10) was investigated and ruled out: that code path was removed at rev-279, so it is not part of this defect family.
