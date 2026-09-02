# Shared scratch fixture blocked release

## Cause

The compact-scratch tests hardcoded `/tmp/rexec-s`, so stale or differently owned state on the self-hosted release runner made the fixture unwritable.

## Fix

Commit `rev-101` gives the compact-scratch fixtures process- or fixture-private 12-byte roots before v0.7.0 was rebuilt and tagged.

## Lesson

Fixture scratch roots must be private to the test process or fixture while retaining production's path-length bound.
