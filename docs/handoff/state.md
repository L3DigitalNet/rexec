# Session State

## Current focus

- 2026-08-26 phase 3: 12 commits above `rev-323` (through `rev-216`) closed GitHub issues #9, #10, #11 (bug 009).
- Root cause: rsync excludes protect matching receiver content from `--delete`; fixed via perishable filters + purge.
- Codex review's 2H+3M findings fixed; gates green at `rev-023`; install `v0.3.0-57-grev-216`, no tag cut.
- `example-cli` mirror not re-synced (lock held elsewhere, 6 stale legs); `rexec clean` once left an empty state dir.

## Active incidents

- None.
