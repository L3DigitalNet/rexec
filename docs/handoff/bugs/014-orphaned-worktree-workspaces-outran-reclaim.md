# 014 — Orphaned worktree workspaces outran `reclaim`

## Cause

Each dispatched agent leg runs in a linked git worktree, which `rexec` treats as its own workspace (FR-007): workspace identity derives from the canonical worktree root path.

External orchestration tooling removed the leg's worktree after integration without running any `rexec` cleanup first, destroying the exact root that the workspace's identity was derived from and leaving the workspace on the worker with no way back to a live local claim.

Over time this accumulated 251 orphaned workspaces on the worker (observed 2026-09-02), driving free space down to 14.8 GiB of 100.0 GiB and both `rexec doctor` capacity advisories red.

`rexec reclaim --older-than` cannot separate this class from live work: measured idle ages for claimed workspaces (0.0-76.6h) and for orphaned ones (0.0-105.6h) fully overlap.

`--older-than 14d` matched nothing while 52 GiB sat orphaned; `--older-than 1h` matched 261 workspaces, including live `sample-config` and `operations` mirrors. Age-based selection is structurally incapable of this cleanup, not merely mistuned.

## Fix

This session removed the accumulated orphans by hand, not by `reclaim`:

- 202 of 251 orphans had their identity hash reproduced from a leg-worktree path.
  - This also proves the source host, since the hostname is a hash input.
  - The 49 unattributable orphans were retained rather than guessed at.
- Each removal was additionally gated on a 1-hour recency check, a non-blocking `flock` on the workspace, and a scratch `.owner` marker match.
- Result: 199 removed, 2 correctly skipped as recently in use, 0 lock conflicts, 0 owner mismatches.
  - worker went from 14.8 GiB to 64.7 GiB free and 55.2 GiB to 6.3 GiB of workspace usage; `rexec doctor` cleared both advisories.
- The design was reviewed by an independent opposite-provider code review before the live removal ran.
  - It also confirmed two related interface gaps, filed as GitHub #21.
    - `clean --all` exits 0 while retaining an in-use workspace.
    - `reclaim` has no by-name selector to target a known-orphaned workspace once its root is gone.

A prevention fix at the actual leak site — teardown-before-cleanup ordering in the external `dispatch-worktree` leg lifecycle — merged in sample-config helper PR #96 at `external-revision` and is deployed.

Released rexec v0.8.0 adds the missing fallback tools: `clean --all --json` reports `removed`, `absent`, or `retained`; a retained result carries `reason: "in_use"` with exact host and workspace identity. Named `reclaim` requires `--workspace` and a one-hour age floor under the lock guard. An unreadable named row fails closed.

Released acceptance proved cleanup returns `removed` and then `absent`; named reclaim reports the exact absent workspace. GitHub #21 is resolved. The removal above only cleared the existing backlog.

## Lesson

Workspace identity that derives entirely from an external, disposable path (a worktree root) is only as durable as whatever owns that path's lifecycle. A cleanup tool keyed on idle age cannot compensate for a caller that destroys the identity source out from under it.

The fix belongs at the layer that deletes the root. A guarded selector and machine-readable cleanup result provide a fallback after that root is gone; they do not replace lifecycle cleanup.
