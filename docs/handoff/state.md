# Session State

## Current focus

- 2026-08-27: source build `v0.4.0-7-grev-262` installed; each run owns and removes private `/tmp/rexec-*` scratch.
- Fleet `.rexec.toml` loads 30/30; `example-cli` mirror cleaned and rebuilt with v0.4.0 after its lock freed.
- Rollback proven live: `bin/rexec-v0.3.0.rollback` (sha 8705ce67…); restore is one copy over `bin/rexec`.
- Deferred: fleet config simplification; `rexec clean` leaves an empty workspace state dir (TODO).

## Active incidents

- None.
