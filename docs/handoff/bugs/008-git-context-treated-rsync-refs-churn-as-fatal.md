# Bug 008 — Git-context treated rsync refs churn as fatal

## Symptom

The git-context sync pass aborted at exit 22 whenever a concurrent `git branch -d` or `git worktree remove` deleted a ref during the rsync transfer, killing an unrelated remote gate. Observed six times; twice the caller piped the aborted gate through `tail` and recorded `EXIT=0` for a gate that never ran.

## Cause

`internal/sync/gitcontext.go:325` ships `--include=/refs/***` and treated rsync exit 24 ("some files vanished") as fatal. The pass's own comment called `refs/` append-only, which is wrong: ordinary Git operations delete refs, so vanishing files are expected, not corruption.

## Fix

Rsync exit 24 is now absorbed with one retry, and the offending stderr line is quoted when it recurs. The exit-22 diagnostic that can still fire names the actual non-converging paths instead of calling the condition a generic "source tree" change.

## Verification

`rexec -- make go-check` passed remotely at `rev-166`; live use during the same closeout still hit one stale-mirror exit 22 (`.claude/worktrees/rexec-v0-2-T4`, issue #10 shape), and the new diagnostic correctly named that path, confirming the message change under a real failure.

## Lesson

`Converge` already tolerated this exact rsync exit; a sibling pass with a similar transfer shape needs the same tolerance audited in, not assumed from a stale comment. Silent `tail`-piped gates can also hide an aborted remote check as `EXIT=0` — a reason worth auditing for elsewhere.
