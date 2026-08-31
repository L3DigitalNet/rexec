# Session State

## Current focus

- Spec `SPEC-IUFN` is at 0.9 (`rev-217`): FR-029 Git-context dedup (#16) and FR-030 `reclaim`; both target scope for v0.6.0.
- Next: implement FR-029 per MS-8, or specify the deferred exclusion protocol on #17; neither has started.
- `Validate project specs` is red on `main` from the pre-existing `SV-APX-FULLONLY` finding; owner decision in `docs/TODO.md`.
- Establish an operator cadence for `rexec reclaim`; the worker still refills at roughly 9.6 GiB/day until FR-029 ships.

## Active incidents

- None. The #16 storage growth is specified but unimplemented, so the worker volume still needs periodic manual reclaim.
