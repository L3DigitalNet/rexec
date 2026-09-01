# Bug 012 — ext4 inode reuse falsified the private-repair test oracle

## Symptom

The v0.6.0 release run 33466534583 failed a Git-context private-repair integration test on the self-hosted release runner, even though the same test passed reliably in local development.

The test asserts that a damaged reference entry is unlinked and recreated (not repaired in place), by comparing an inode number before and after.

## Cause

The oracle was a bare before/after inode-number comparison: capture the entry's inode, damage it, run the repair, and assert the new inode differs from the old.

Unlink-and-recreate frees the old inode before rsync writes the replacement entry.

On a filesystem that reuses freed inode numbers promptly — ext4 on the release runner, unlike the filesystem used in local development — the freshly created replacement entry can be handed back the very same inode number by coincidence.

A correct repair (unlink + recreate) then produces an inode number equal to the original, and the bare comparison reports a false failure: it cannot distinguish "repaired in place" from "recreated and coincidentally reissued the same number."

## Fix

Pin the original inode with a witness hardlink before damaging the entry, so the old inode stays allocated and cannot be reissued to the replacement:

- `os.Link(path, witness)` before capturing `before := statEntry(t, path)` and before damaging the entry.
- After repair, assert the witness link's inode is unchanged (proves the pin held — the old inode is still allocated to something the test controls).
- Where the damage left the inode readable, also assert the witness's content/digest and mode are unchanged from the staged damage.
  - This proves the repair never wrote through the old inode at all, not just that a new inode number was issued.
- Only after the witness confirms the old inode is still pinned and untouched does an inode-number difference between `before` and `after` mean anything.

Commit: `rev-019` (`internal/sync/gitcontext_dedup_test.go`), landed directly into the v0.6.0 tag after the failed first release run.

## Lesson

A bare inode-number before/after comparison is not a sound oracle for "recreated, not repaired in place" on any filesystem that reuses freed inode numbers promptly (observed on ext4; local development used a filesystem that did not exhibit reuse quickly enough to expose the flaw).

Pin the inode under test with a witness hardlink whenever the assertion depends on an old inode number staying distinguishable from a coincidentally reissued one.

A test that passes reliably in local development is not proof the oracle is sound — filesystem-dependent allocation behavior can hide the flaw until a different filesystem (here, the release runner) is exercised.</content>
