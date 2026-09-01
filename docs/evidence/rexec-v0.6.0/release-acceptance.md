# Rexec v0.6.0 release acceptance

## Candidate artifact

This section records the candidate binary that every live FR-029 acceptance step must drive (T11, PV-T11-001/002/003, REQ-024). It is written by T11 only; the live-acceptance sections belong to T8 and are appended beneath it.

Built from the clean, committed tree at `rev-022` (T1–T7 integrated), with the version bound explicitly on the `make` command line so the recorded string carries no `git describe --dirty` suffix:

```text
rexec --pull dist -- make go-release-build VERSION=v0.6.0
Building linux/amd64...
Building darwin/arm64...
cd dist && sha256sum rexec-v0.6.0-* > SHA256SUMS
EXIT=0
```

Bound version: `v0.6.0`. The build ran on the reference worker; `--pull dist` returned both `RELEASE_PLATFORMS` artifacts and `SHA256SUMS` to this workstation.

| Item | Value |
| --- | --- |
| Candidate (`$CAND`), absolute path | `/home/dev/projects/remote-execution/.claude/worktrees/fr029-t11/dist/rexec-v0.6.0-linux-amd64` |
| Size | 4346018 bytes |
| SHA-256 | `89e58a2f2c3a56f4a23736507178d226f1d15ff57cc107c56d66ae4fa304e307` |
| `"$CAND" --version` | `rexec v0.6.0` (exit `0`) |
| Darwin/arm64 artifact | `dist/rexec-v0.6.0-darwin-arm64`, 4065602 bytes, sha256 `031128ac0ba56685157d47ef884196382e5457a1540c4ae4c74bb6a1cb0801ba`; per NFR-005 it is built and hashed only, never executed |

`dist/SHA256SUMS` carries exactly one entry per artifact and both verify against the pulled bytes:

```text
031128ac0ba56685157d47ef884196382e5457a1540c4ae4c74bb6a1cb0801ba  rexec-v0.6.0-darwin-arm64
89e58a2f2c3a56f4a23736507178d226f1d15ff57cc107c56d66ae4fa304e307  rexec-v0.6.0-linux-amd64

$ sha256sum -c SHA256SUMS
rexec-v0.6.0-darwin-arm64: OK
rexec-v0.6.0-linux-amd64: OK
CHECK_EXIT=0
```

The candidate is identified by absolute path **and** verified SHA-256, never by a directory listing: the sibling FR-031 plan builds its own candidate into the same gitignored `dist/` tree. Consumers (T8, T10) re-verify `89e58a2f…` before their first invocation; a mismatch or a missing file blocks the consuming task rather than being worked around. Nothing in this section depends on the sibling plan, and no artifact it produces is used here.

### Negative control: the v0.5.0 clients

A v0.5.0 client creates no Git-context reference at all, so it cannot satisfy PV-T8-001's single-inode assertion. This is why no live step may substitute the installed client or the retained rollback binary for the candidate.

| Client | Reading |
| --- | --- |
| Installed client | `command -v rexec` → `/home/dev/.local/bin/rexec`; `rexec --version` → `rexec v0.5.0`; sha256 `599115d31a32421e4e5fa8e5dee6d164a6c7eca142aa1598d0926f78378948af` |
| Released oracle | `/home/dev/projects/remote-execution/bin/rexec-v0.5.0.rollback --version` → `rexec v0.5.0`; sha256 `599115d31a32421e4e5fa8e5dee6d164a6c7eca142aa1598d0926f78378948af` |

The installed client remains in use only as the transport for repository gate workloads (`rexec -- make go-check`) and is never the client under test; `bin/rexec-v0.5.0.rollback` remains only the released-client oracle.

### Release status

The candidate is unpublished and uninstalled: nothing was tagged, published, installed, distributed, or copied onto a worker or any host, `bin/rexec` and the installed client are untouched, and `dist/` remains gitignored and uncommitted. The artifacts live in the build worktree's `dist/` tree recorded above; consuming tasks must invoke that path while it exists rather than re-deriving a location.

## Live acceptance (T8)

Run on 2026-08-31 against the reference worker `rexec` (worker) from the `fr029-t8` worktree at base `rev-126`. Every candidate step below is the absolute path recorded above, re-verified before first use:

```text
$ sha256sum /home/dev/projects/remote-execution/.claude/worktrees/fr029-t11/dist/rexec-v0.6.0-linux-amd64
89e58a2f2c3a56f4a23736507178d226f1d15ff57cc107c56d66ae4fa304e307  .../dist/rexec-v0.6.0-linux-amd64
$ "$CAND" --version
rexec v0.6.0
$ sha256sum bin/rexec-v0.5.0.rollback
599115d31a32421e4e5fa8e5dee6d164a6c7eca142aa1598d0926f78378948af  bin/rexec-v0.5.0.rollback
$ bin/rexec-v0.5.0.rollback --version
rexec v0.5.0
```

**Status: complete.** T8.1 through T8.9 all ran and every T8 proof holds: PV-T8-001, PV-T8-002, PV-T8-003 and PV-T8-004. The first pass stopped at T8.8 under §3.4's owner-stop rule; that stop is retained verbatim below as history, and the run resumed under the owner-authorized targeted deviation recorded in "Authorized deviation" beneath it. Every removal this task performed removed exactly one entry, always an entry this session created; no foreign entry was ever removed or mutated.

### T8.1 Preconditions

Fixtures, all created by this session under `/tmp/fr029-t8/`, cloned from one source clone at commit `3b2c66cf053cc7955982cda15484db0e277e30cf` so the measured bytes are identical:

| Fixture | Role | `[sync] git_context` |
| --- | --- | --- |
| `src` | source clone; `du -sk .git/objects` = `9556` KiB = `$S` | true |
| `R-off`, `R-off-wt2` | dedup-off control repository and its `git worktree` checkout | true |
| `R-on`, `R-on-wt2`, `R-on-wt3` | candidate repository and its two `git worktree` checkouts | true |
| `R-fresh` | fresh-stamp negative control | true |
| `H` | helper for every worker-side reading and the stamp backdating | **absent** |

`"$CAND" doctor` in `R-on` reported the worker reachable and converged, `worker baseline compatible (baseline worker-baseline-v1, store store-v1, mise 2026.8.3, platform linux-x86_64)`, and:

```text
[ok] worker roots reported (workspaces /srv/rexec/workspaces, ...)
[ok] worker storage by owner: workspaces 22.4 GiB, tools 632.5 MiB, receipts 0.1 MiB, caches 678.8 MiB, residue 0.0 MiB
```

So `$WS` = `/srv/rexec/workspaces`. The supplementary-group precondition holds — the account has two, so the task did not fail here:

```text
$ "$CAND" -- id -Gn        (from H)
dev sudo users
$ "$CAND" -- id
uid=1000(dev) gid=1000(dev) groups=1000(dev),27(sudo),100(users)
```

### T8.2 Dedup-off control run (released v0.5.0 client)

`bin/rexec-v0.5.0.rollback -- true` from `R-off` and from `R-off-wt2`, both exit `0`. Workspaces created: `$OFF_A` = `R-off-2fc8452f263f`, `$OFF_B` = `R-off-wt2-6e34aebe9739`.

One hardlink-aware reading, taken from `H` with both scratch repositories idle and no invocation against them outstanding (`"$CAND" -- du -ckx -- …`; per-directory rows elided, subtotals and total verbatim):

```text
10647	/srv/rexec/workspaces/R-off-2fc8452f263f/worktree/.git/objects
10647	/srv/rexec/workspaces/R-off-wt2-6e34aebe9739/worktree/.git/objects
21294	total
```

Per-path `du -sk`: `10647` and `10647`.

Negative control: `"$CAND" reclaim --older-than 1h --dry-run` and `"$CAND" -- ls -1 $WS` at this point contained **no** `git-context-` entry of any kind. The released client materializes a per-workspace object store and creates no reference, so it cannot satisfy PV-T8-001.

### T8.3 Candidate run

`"$CAND" -- true` from `R-on` and `R-on-wt2`, both exit `0`. `"$CAND" -- ls -1 $WS` then showed:

```text
R-on-b8c696888b6e
R-on-wt2-057a4a2e78d3
git-context-daab78614864
```

So `$ON_A` = `R-on-b8c696888b6e`, `$ON_B` = `R-on-wt2-057a4a2e78d3`, `$REF` = `git-context-daab78614864` — one reference for both checkouts of the one repository, of the `git-context-{12-hex}` shape.

### T8.4 Isolated byte measurement (PV-T8-002)

Taken from `H`, both scratch repositories idle, no invocation outstanding (the one-invocation-per-repository workspace lock makes that observable; each reading was issued between invocations):

```text
$ "$CAND" -- du -ckx -- $WS/$ON_A/worktree/.git/objects $WS/$ON_B/worktree/.git/objects $WS/$REF/context/objects
10647	/srv/rexec/workspaces/R-on-b8c696888b6e/worktree/.git/objects
982	/srv/rexec/workspaces/R-on-wt2-057a4a2e78d3/worktree/.git/objects
982	/srv/rexec/workspaces/git-context-daab78614864/context/objects
12610	total
```

Per-path `du -sk`: `10647`, `10647`, `10647` — each store is a complete object store in its own right.

| Reading                            | Stores counted           | Total (KiB)         |
| ---------------------------------- | ------------------------ | ------------------- |
| `$S` (source clone `.git/objects`) | 1                        | 9556                |
| Dedup-off (v0.5.0), T8.2           | 2 workspaces             | 21294 (= 2 × 10647) |
| Dedup-on (candidate), T8.4         | 2 workspaces + reference | 12610               |

Ratio: `12610 / 21294` = **0.59** for two workspaces; against the three complete stores the enabled run presents (`3 × 10647` = `31941` if unshared) it is **0.39**. The residual `1963` KiB above one store (the per-path subtotals sum to `12611`; `du -c` reports `12610` because its grand total re-rounds the block sum once rather than summing the already-rounded subtotals) is **directory metadata, not object data**, and is measured rather than assumed: every regular file in all three stores has a link count above 1, and the second and third stores add exactly `982` KiB each.

```text
$ (from H) for p in <ON_A> <ON_B> <REF>; do find $p -type f -links 1 …; done
unshared_KiB=0 files=0   total_files=355     (each of the three stores)
$ find <ON_A>/…/objects -type d | wc -l  →  187 directories
```

So the object files themselves are stored exactly once for the repository, and each store's own directory tree is the only per-workspace cost.

Corroboration only, explicitly **not** the discriminator, because it aggregates dozens of unrelated workspaces and mutable metadata: `rexec doctor` reported `worker storage by owner: workspaces 22.4 GiB, …` both before and after the candidate run.

### T8.5 Sharing by inode identity (PV-T8-001)

Sampled shared pack `objects/pack/pack-48d814e0f8b5dd4f5892ede5880f5061c0d741c9.pack`, read with `"$CAND" -- stat -c '%i %h %n'` from `H`:

```text
4032029 3 /srv/rexec/workspaces/R-on-b8c696888b6e/worktree/.git/objects/pack/pack-48d814e0f8b5dd4f5892ede5880f5061c0d741c9.pack
4032029 3 /srv/rexec/workspaces/R-on-wt2-057a4a2e78d3/worktree/.git/objects/pack/pack-48d814e0f8b5dd4f5892ede5880f5061c0d741c9.pack
4032029 3 /srv/rexec/workspaces/git-context-daab78614864/context/objects/pack/pack-48d814e0f8b5dd4f5892ede5880f5061c0d741c9.pack
```

One inode, link count 3 — two workspaces plus the reference. The matched dedup-off reading over the same pack path:

```text
4030161 1 /srv/rexec/workspaces/R-off-2fc8452f263f/worktree/.git/objects/pack/…
4031322 1 /srv/rexec/workspaces/R-off-wt2-6e34aebe9739/worktree/.git/objects/pack/…
```

Two distinct inodes, link count 1 each. PV-T8-001 holds.

### T8.6 Exposure and per-workspace eventual repair (PV-T8-003)

A third checkout was materialized: `$ON_C` = `R-on-wt3-a0d5573ff944`. Subject object `objects/03/ca43bca3b346e866dd95c4647f2645e04c0f9a` (`stat -c '%i %h %a %s'`, sha256 truncated to 16 hex).

Baseline — one inode, link count 4 across the three workspaces and the reference, `4029259 4 644 419`, sha256 `395d277ebc87411c…`.

After one deliberate in-place write inside workspace A (`printf 'DAMAGED' | dd … conv=notrunc`):

```text
4029259 4 644 419 f2e0e88a61df49e5  R-on-b8c696888b6e/worktree/.git/objects/03/ca43…
4029259 4 644 419 f2e0e88a61df49e5  R-on-wt2-057a4a2e78d3/…
4029259 4 644 419 f2e0e88a61df49e5  R-on-wt3-a0d5573ff944/…
4029259 4 644 419 f2e0e88a61df49e5  git-context-daab78614864/context/objects/03/ca43…
4023147 1 644 419 395d277ebc87411c  R-off-2fc8452f263f/…            (unrelated repository: unaffected)
```

The local checkout `/tmp/fr029-t8/R-on/.git/objects/03/ca43…` was likewise unaffected: inode `15270672`, link count 1, sha256 `395d277ebc87411c…`.

Materializing **A only** (`"$CAND" -- true` from `R-on`):

```text
4006083 2 644 395d277ebc87411c  R-on-b8c696888b6e/…        repaired, new inode
4029259 2 644 f2e0e88a61df49e5  R-on-wt2-057a4a2e78d3/…    still damaged
4029259 2 644 f2e0e88a61df49e5  R-on-wt3-a0d5573ff944/…    still damaged
4006083 2 644 395d277ebc87411c  git-context-daab78614864/… repaired
```

Then materializing **B only** (`"$CAND" -- true` from `R-on-wt2`): B joins inode `4006083` (link count 3 with A and the reference) and C alone remains on `4029259`, now link count 1. No step repaired a sibling. Reference removal was **not** performed here and is nowhere stated as a recovery.

Mode-only change, same ordering. `chmod 000` on the shared pack: all three workspaces and the reference read `4032029 4 0`. Materializing A alone:

```text
4030212 2 644  R-on-b8c696888b6e/…/pack-48d8….pack     repaired onto a new inode
4032029 2 0    R-on-wt2-057a4a2e78d3/…                 still mode 000
4032029 2 0    R-on-wt3-a0d5573ff944/…                 still mode 000
4030212 2 644  git-context-daab78614864/…              repaired
```

Provability, read on the worker:

```text
A: git fsck --no-progress → exit 0, zero error/corrupt lines
C: git fsck --no-progress → exit 63
   error: unable to unpack header of .git/objects/03/ca43bca3b346e866dd95c4647f2645e04c0f9a
   error: 03ca43…: object corrupt or missing
   error: packfile .git/objects/pack/pack-48d814e0…pack cannot be accessed
```

PV-T8-003 holds: the exposure is confined to sibling workspaces of the same repository and the reference, and repair is per workspace and eventual, for a content difference and for a mode-only one alike.

### T8.7 Reclaim eligibility by ageing the reference

Stamps read and written from `H`, which declares no `git_context` and therefore materializes no context and refreshes no stamp:

| Reading                                                   | Epoch      |
| --------------------------------------------------------- | ---------- |
| `stat -c '%Y' $WS/$REF/last-used` before                  | 1788205805 |
| `date +%s` at that moment                                 | 1788205906 |
| `"$CAND" -- touch -d '3 hours ago' -- $WS/$REF/last-used` | exit 0     |
| `stat -c '%Y'` after                                      | 1788195116 |
| `date +%s` after                                          | 1788205925 |
| Cutoff for `--older-than 1h` (`now - 3600`)               | 1788202325 |

The backdated stamp precedes the cutoff by 7209 s. Nothing between this step and the dry run materialized a Git context for that repository.

Fresh-stamp negative control: `R-fresh` was materialized with `"$CAND"` immediately afterwards, creating workspace `R-fresh-f7b7fe15212d` and a **second, distinct** reference `git-context-04aa465784ca` (reference identity is derived from the canonical Git common directory, so a separate clone never collides with `$REF`).

### T8.8 Reclaim dry run, and the owner stop

```text
$ "$CAND" reclaim --older-than 1h --dry-run        (from H)
IDLE                SIZE  SIGNAL   WORKSPACE
…
21h 54m          8.3 MiB  stamp    example-hardware-6dfa3166ac5f
7h 48m          43.5 MiB  stamp    remote-execution-a5fee37d57d8
3h 1m           10.4 MiB  stamp    git-context-daab78614864
2h 59m         214.4 MiB  stamp    example-tools-5e66dae9c87a
2h 57m         191.4 MiB  stamp    example-storage-dbdacf962f0e
…
1h 15m         192.8 MiB  stamp    example-save-e2e189b2c7a4
1h 6m           26.3 MiB  stamp    fr029-core-5457b2b0b9e3
63 workspace(s) idle longer than 1h on rexec, 24.1 GiB
dry run: nothing was removed
```

Two results, one green and one blocking:

- **Green, as specified:** `$REF` = `git-context-daab78614864` is listed with `SIGNAL` = `stamp` and `IDLE` = `3h 1m`, and `R-fresh`'s reference `git-context-04aa465784ca` is **absent** — the fresh-stamp negative control holds, so the selector is the stamp and not the mere existence of a reference.
- **Blocking:** of the 63 rows, exactly **one** (`$REF`) is an entry this session created. The other 62 are workspaces of unrelated repositories and of concurrent sessions, including `fr029-core-…`, `remote-execution-…` and the sibling FR-031 leg's entries, totalling about 24 GiB. `rexec reclaim` has no per-entry selector, so `--yes` at this threshold would remove all of them.

Per §3.4 the executor stops in exactly this state rather than removing another repository's workspace. `--yes` was therefore **not** run, and T8.9 — which requires removing the reference — was not started. The run resumed at this point under the authorized deviation below, which raises the cutoff instead of removing the 62 foreign entries.

No threshold rescues the run as written: the oldest non-session entry is 3d 7h idle, so any `--older-than` that selects a 3h-old reference also selects every one of the 62. Selecting only a session entry would require either a much larger backdating offset paired with a cutoff above 3d 7h (a deviation from the `1h` cutoff and `3h 0m` idle the plan states, so an owner decision), or a per-entry selector `reclaim` does not have.

### Authorized deviation (owner decision, recorded verbatim)

Bulk reclaim was **refused** by the owner: it would remove in-flight sibling legs' workspaces mid-gate and would exercise the unprotected sync-vs-reclaim race that issue #17 exists to close. The **targeted deviation was authorized** instead, in these terms:

> Backdate the session reference's stamp far past every foreign entry and raise the cutoff to match, so only session entries are eligible. Re-backdate `git-context-daab78614864`'s `last-used` with `"$CAND" -- touch -d '30 days ago' …` from the no-git-context helper repo; dry run at `--older-than 168h`, which must list only that entry (the oldest foreign entry was 3d 7h idle, so the margin is about 3.7 days) with the fresh-reference negative control absent; if any non-session entry appears, stop again. Then `--yes` at 168h, verify the reference directory is gone and no other entry was touched, and confirm a second `--yes` is a no-op. Run the T8.9 aftermath proofs per the plan. Leave `git-context-04aa465784ca` in place; closeout owns final cleanup.

Reason the plan's stated `1h` cutoff and `3h 0m` idle could not be used: the dry run at that threshold selected 63 entries of which 62 were foreign, `reclaim` has no per-entry selector, and §3.4 forbids proceeding. **Wherever the plan text for T8.8 and T8.9 says `--older-than 1h` or an idle of `3h 0m`, this run substitutes `--older-than 168h` and an idle of `30d 0h`.** The substitution preserves every semantic the proof depends on — selection is still driven by the `last-used` stamp and the `stamp` signal, the stamp still crosses the threshold only because it was backdated, the removal is still `reclaim`'s ordinary removal, and the aftermath is unchanged — while reducing foreign removals to zero. T10 owns the full two-client comparison of the listing grammar; T8 makes no released-client reclaim claim, so no released-client row is restated here.

### T8.8 (resumed) Removal as reclamation, not repair

Re-backdating, from `H`:

| Reading                                                   | Epoch      |
| --------------------------------------------------------- | ---------- |
| `stat -c '%Y' $WS/$REF/last-used` before                  | 1788195116 |
| `date +%s` at that moment                                 | 1788206276 |
| `"$CAND" -- touch -d '30 days ago' -- $WS/$REF/last-used` | exit 0     |
| `stat -c '%Y'` after                                      | 1785614286 |
| `date +%s` after                                          | 1788206295 |
| Cutoff for `--older-than 168h` (`now - 604800`)           | 1787601495 |

The dry run then selected exactly one entry, this session's reference, with the fresh-stamp control `git-context-04aa465784ca` absent:

```text
$ "$CAND" reclaim --older-than 168h --dry-run        (from H)
IDLE                SIZE  SIGNAL   WORKSPACE
30d 0h          10.4 MiB  stamp    git-context-daab78614864
1 workspace(s) idle longer than 168h on rexec, 10.4 MiB
dry run: nothing was removed
```

Removal, with the whole workspaces root enumerated immediately before and after:

```text
$ "$CAND" -- ls -1 /srv/rexec/workspaces | wc -l      →  74
$ "$CAND" reclaim --older-than 168h --yes             (from H)
IDLE                SIZE  SIGNAL   WORKSPACE
30d 0h          10.4 MiB  stamp    git-context-daab78614864
1 workspace(s) idle longer than 168h on rexec, 10.4 MiB
removed rexec:/srv/rexec/workspaces/git-context-daab78614864
reclaimed 1 of 1 workspace(s)
$ "$CAND" -- ls -1 /srv/rexec/workspaces | wc -l      →  73
$ diff before after
46d45
< git-context-daab78614864
```

One entry removed, and it is the entry this session created; the listing is otherwise identical, so no foreign entry was touched. Idempotency and the empty re-run:

```text
$ "$CAND" reclaim --older-than 168h --yes       → no workspace on rexec has been idle longer than 168h   (exit 0)
$ "$CAND" reclaim --older-than 168h --dry-run   → no workspace on rexec has been idle longer than 168h
                                                  dry run: nothing was removed                            (exit 0)
```

Aftermath — removal reclaims space and rebuilds sharing; it repairs nothing and destroys nothing. Re-materializing the three checkouts with `"$CAND" -- true` (all exit 0) rebuilt the reference under the same identity (it is derived from the canonical Git common directory) and restored sharing on a **fresh** inode:

```text
4004932 4 644  R-on-b8c696888b6e/worktree/.git/objects/pack/pack-48d814e0….pack
4004932 4 644  R-on-wt2-057a4a2e78d3/…
4004932 4 644  R-on-wt3-a0d5573ff944/…
4004932 4 644  git-context-daab78614864/context/…
```

Each mirror resolves history and proves clean, which is also the recovery of the workspaces T8.6 left damaged (`clean --all` in each, then re-materialization):

```text
R-on-b8c696888b6e   rev-parse HEAD = 3b2c66cf053cc7955982cda15484db0e277e30cf  branch t8base  fsck exit 0, 0 errors
R-on-wt2-057a4a2e78d3  same commit, branch wt2                                                fsck exit 0, 0 errors
R-on-wt3-a0d5573ff944  same commit, branch wt3                                                fsck exit 0, 0 errors
```

### T8.9 The disclosed metadata-only non-repair, live (PV-T8-004)

Two distinct shared loose objects were used, so the two drift classes never mask each other, and both changes were made through workspace A on the worker:

| Subject | Path | Change |
| --- | --- | --- |
| Ownership | `objects/03/ca43bca3b346e866dd95c4647f2645e04c0f9a` | `chgrp users` — `users` is the supplementary group recorded at T8.1 |
| Modification time | `objects/03/f3e4aa8dfd48c853d7bc1736294f2a6287bda3` | `touch -d '2020-01-01T00:00:00Z'`, content untouched (sha256 unchanged) |

Readings are `stat -c '%i %h %a %Y %G'` across the three workspaces and the reference.

```text
baseline    ownership subject   4001642 4 644 1788206396 dev    (all four entries)
after chgrp                     4001642 4 644 1788206396 users    (all four entries)
baseline    mtime subject       4001643 4 644 1788206396 dev    (all four entries)
after touch                     4001643 4 644 1577836800 dev    (all four entries)
```

Both drifts are visible in every workspace of the repository and in the reference, on one inode.

**No materialization repairs either.** After `"$CAND" -- true` in all three checkouts (each exit 0), both subjects still read `4001642 4 644 1788206396 users` and `4001643 4 644 1577836800 dev` in all four entries.

**`clean --all` does not clear it, and the next materialization relinks the same inode.** `"$CAND" clean --all` in `R-on-wt3` removed that workspace (`ls` confirms the directory is gone) and dropped both link counts from 4 to 3 while the reference kept the drifted inodes. Re-materializing that checkout brought the link counts back to 4 on the **same** inodes `4001642` and `4001643`, with the drift intact — the surviving reference is what it hardlinks from.

**It clears only once every entry naming the inode is gone.** `clean --all` in all three checkouts left the reference as the sole holder (`4001642 1 users` and `4001643 1 dev`). The reference was then backdated and reclaimed under the authorized deviation:

| Reading                                       | Epoch      |
| --------------------------------------------- | ---------- |
| `stat -c '%Y' $WS/$REF/last-used` before      | 1788206663 |
| `date +%s` at that moment                     | 1788206716 |
| `stat -c '%Y'` after `touch -d '30 days ago'` | 1785614726 |
| Cutoff for `--older-than 168h`                | 1787601935 |

```text
$ "$CAND" reclaim --older-than 168h --dry-run   → 30d 0h  10.4 MiB  stamp  git-context-daab78614864   (that entry only)
$ "$CAND" reclaim --older-than 168h --yes
removed rexec:/srv/rexec/workspaces/git-context-daab78614864
reclaimed 1 of 1 workspace(s)
```

The next materialization produced both objects on new inodes with correct metadata — group `dev`, a current modification time (`1788206785`, read at `1788206809`), and a provable context:

```text
4005789 2 644 1788206785 dev  R-on-b8c696888b6e/…/objects/03/ca43…    [ownership subject]
4005789 2 644 1788206785 dev  git-context-daab78614864/context/…
4005790 2 644 1788206785 dev  R-on-b8c696888b6e/…/objects/03/f3e4…    [mtime subject]
4005790 2 644 1788206785 dev  git-context-daab78614864/context/…
git fsck exit 0, 0 errors; rev-parse HEAD = 3b2c66cf053cc7955982cda15484db0e277e30cf
```

Neither drift class was skipped, and neither has a skip path: the supplementary group the ownership case needs was recorded as a precondition at T8.1.

### Gates and live-state footprint

| Command | Outcome |
| --- | --- |
| `rexec -- make go-check` (installed client as workload transport only) | exit `0` |
| `npx prettier --check docs/evidence/rexec-v0.6.0/release-acceptance.md` | pass |
| `npx markdownlint-cli2 --no-globs :docs/evidence/rexec-v0.6.0/release-acceptance.md` | pass |

Live-state footprint. Every entry this task created was removed by this task: the scratch workspaces with `"$CAND" clean --all` from each scratch repository (`R-on`, `R-on-wt2`, `R-on-wt3`, `R-off`, `R-off-wt2`, `R-fresh`, `H`, all exit `0`), and the scratch reference `git-context-daab78614864` with `"$CAND" reclaim --older-than 168h --yes`, which named exactly that one entry on each of its three runs. The only hand-made metadata mutations were the deliberate in-place writes EC-021 requires and the backdating of this session's own reference stamp, all on scratch entries this session created. Neither removal is stated anywhere as a repair.

One session entry is left deliberately: the fresh-stamp control reference `git-context-04aa465784ca` from `R-fresh`, which the owner assigned to closeout. The local fixtures under `/tmp/fr029-t8/` were left in place. The workspaces root went from 74 entries to 73 across the whole task, the single difference being the session reference; the 62 foreign entries the first dry run listed were never selected again after the cutoff was raised.

## Superseding candidate artifact (T10 rerun, orchestrator-authorized)

**This section supersedes the "Candidate artifact" section above for T10 only.** The first candidate, `89e58a2f…`, remains the T8-era acceptance candidate: it is the artifact every T8 proof above was measured against, and nothing in this section retracts or re-runs T8.

Reason for the rebuild, recorded as an authorized deviation from T11's recorded artifact: `89e58a2f…` was cut from `rev-022`, before any FR-031 code integrated, so its `reclaim --dry-run` rows carry no pre-protocol guard annotation. PV-T10-005 requires that annotation to be **present** on the reference's row — a context reference never carries an exclusion object, so FR-031's absent-object rule demands it, and its absence is an FR-031 failure rather than an FR-029 pass. The assertion is therefore not satisfiable with the first candidate, and T10 was re-run against a candidate rebuilt from the current integrated tree.

Built from the `fr029-t10b` worktree at `rev-155`, which carries the guard-annotation change as `rev-062` ("fix(reclaim): name the pre-protocol guard on the dry-run report row (#17)"), the rebased equivalent of the `fabbd3e` the plan cites:

```text
rexec --pull dist -- make go-release-build VERSION=v0.6.0
Building linux/amd64...
Building darwin/arm64...
cd dist && sha256sum rexec-v0.6.0-* > SHA256SUMS
EXIT=0
```

| Item | Value |
| --- | --- |
| Candidate (`$CAND`), absolute path | `/home/dev/projects/remote-execution/.claude/worktrees/fr029-t10b/dist/rexec-v0.6.0-linux-amd64` |
| Size | 4432034 bytes |
| SHA-256 | `9b6b85a835123b6ff078e5ceeba9fc1d3064763fd23df8b6b4814b7a6cfc74f8` |
| `"$CAND" --version` | `rexec v0.6.0` (exit `0`) |
| Darwin/arm64 artifact | `dist/rexec-v0.6.0-darwin-arm64`, 4132866 bytes, sha256 `14003d928ae00528d96e95922764b13e75140f01e002751798723e7f24f860ce`; per NFR-005 it is built and hashed only, never executed |

```text
$ cat dist/SHA256SUMS
14003d928ae00528d96e95922764b13e75140f01e002751798723e7f24f860ce  rexec-v0.6.0-darwin-arm64
9b6b85a835123b6ff078e5ceeba9fc1d3064763fd23df8b6b4814b7a6cfc74f8  rexec-v0.6.0-linux-amd64

$ sha256sum -c SHA256SUMS
rexec-v0.6.0-darwin-arm64: OK
rexec-v0.6.0-linux-amd64: OK
CHECK_EXIT=0
```

The release status recorded above is unchanged and applies to this artifact too: nothing was tagged, published, installed, distributed, or copied onto a worker or any host; `bin/rexec` and the installed client are untouched; `dist/` remains gitignored and uncommitted.

## Re-measurement with the release candidate (`8c671aef…`, tip `rev-246`)

Run on 2026-09-01 (00:52Z–00:58Z) against the reference worker `rexec` (worker) from the `fr029-t8-rerun` worktree at base `rev-264`. **This section supersedes the T8.2/T8.4/T8.5 readings above as the measurement authority for the FR-029 dedup acceptance (EV-001).** Those sections are retained unchanged as the record of the first pass and of every T8 proof they alone carry (T8.3, T8.6–T8.9); nothing in them is retracted, but the dedup ratios and sharing readings of record for the release are the ones below, because the earlier ones were taken with `89e58a2f…`, cut from `rev-022`, and ten source commits landed after it — including `rev-077`/`rev-266` (per-pass Git-context containment re-proof), `rev-282`/`rev-037`/`rev-246` (guarded lock and lease opens), and the object applying pass switching to `--ignore-existing`, all of which touch the code path that produces the shared object stores measured here.

Candidate identity, re-verified before the first invocation and driven by absolute path for every live command (never `bin/rexec`, never the installed client):

| Item | Value |
| --- | --- |
| Candidate (`$CAND`), absolute path | `/home/dev/projects/remote-execution/dist/rexec-v0.6.0-linux-amd64` |
| Size | 4493474 bytes |
| SHA-256 | `8c671aef83facb2d84d5fc22388b3c78f6001917c6dc7685ceadd4ab127f260a` (matches EV-007) |
| `"$CAND" --version` | `rexec v0.6.0` (exit `0`) |
| Source tip | `rev-246` (EV-007, `fr031-release-artifacts.md`) |

### Fixture provenance: byte-identical to the T8.2 baseline corpus

The v0.5.0 dedup-off baseline was **not** re-run. It is cited from T8.2 (`21294` KiB for two workspaces, `2 × 10647`), which is only legitimate if the measured corpus is the same bytes. It is: the rerun fixtures were cloned from the surviving T8 source clone `/tmp/fr029-t8/src` at the same commit `3b2c66cf053cc7955982cda15484db0e277e30cf`, whose `.git/objects` still reads `9556` KiB = `$S`. The clone `/tmp/fr029-t8-rerun/R-on` reads the same `9556` KiB, and the materialized per-workspace store below reads `10647` KiB — identical to both dedup-off workspaces of T8.2, which is the direct check that the baseline applies.

| Fixture | Role | `[sync] git_context` |
| --- | --- | --- |
| `/tmp/fr029-t8-rerun/R-on` | clone of `src` at `3b2c66cf`, branch `t8base` | true (inherited from the fixture's committed `.rexec.toml`) |
| `/tmp/fr029-t8-rerun/R-on-wt2` | linked `git worktree` of `R-on`, branch `wt2r` — same Git common directory, so one reference serves both | true |
| `/tmp/fr029-t8-rerun/H` | helper for every worker-side reading; materializes no context and refreshes no reference stamp | **absent** |

`"$CAND" -- true` from `R-on` and from `R-on-wt2`, both exit `0`, produced exactly one reference for the pair:

```text
$ "$CAND" -- ls -1 /srv/rexec/workspaces        (from H)
R-on-7410bf24288d
R-on-wt2-a464de5bdccc
…
git-context-04aa465784ca        (foreign: the T8 fresh-stamp control, left untouched)
git-context-77a52d5e7e50        ($REF, this run's)
```

`$ON_A` = `R-on-7410bf24288d`, `$ON_B` = `R-on-wt2-a464de5bdccc`, `$REF` = `git-context-77a52d5e7e50`.

### Readings and ratios

Taken from `H`, both scratch checkouts idle with no invocation outstanding:

```text
$ "$CAND" -- du -ckx -- $WS/$ON_A/worktree/.git/objects $WS/$ON_B/worktree/.git/objects $WS/$REF/context/objects
10647	/srv/rexec/workspaces/R-on-7410bf24288d/worktree/.git/objects
982	/srv/rexec/workspaces/R-on-wt2-a464de5bdccc/worktree/.git/objects
982	/srv/rexec/workspaces/git-context-77a52d5e7e50/context/objects
12610	total
```

Per-path `du -sk`, each in its **own** invocation: `10647`, `10647`, `10647` — each store is a complete object store in its own right. The separate invocations are load-bearing: `du` suppresses a hardlinked file after its first occurrence _within one invocation_, so passing all three paths to a single `du -sk` returns `10647 982 982`, which measures sharing rather than completeness. Both forms were run and both are reported above.

| Reading                             | Stores counted           | Total (KiB)         |
| ----------------------------------- | ------------------------ | ------------------- |
| `$S` (source clone `.git/objects`)  | 1                        | 9556                |
| Dedup-off (v0.5.0), cited from T8.2 | 2 workspaces             | 21294 (= 2 × 10647) |
| Dedup-on (candidate `8c671aef…`)    | 2 workspaces + reference | 12610               |

Ratios, recomputed against the cited baseline: `12610 / 21294` = **0.59** for two workspaces, and `12610 / 31941` (`3 × 10647` if the three complete stores were unshared) = **0.39**. Both are unchanged from the first pass to two significant figures — the ten intervening commits, `--ignore-existing` included, changed no measured byte of the dedup outcome.

The `du -c` grand-total rounding caveat recorded at T8.4 reproduces exactly: the per-path subtotals sum to `12611` while `du -c` prints `12610`, because the grand total re-rounds the block sum once rather than summing already-rounded subtotals. The residual `1963` KiB above one store is directory metadata, not object data, and is measured below rather than assumed.

### Sharing: link counts and inode identity

Every regular file in all three stores is shared; nothing is a private copy:

```text
$ (from H) find <store> -type f -links 1 …   for each of $ON_A, $ON_B, $REF
unshared_KiB=0  files_links1=0  total_files=355  dirs=187      (identical for all three)
$ find $WS/$ON_A/…/objects -type f -printf '%n\n' | sort -n | uniq -c
    355 3
```

Link count is exactly `3` for all 355 regular files — the two workspaces and the reference, with no fourth holder — so the object files are stored once for the repository and each store's own 187 directories are the only per-workspace cost. Inode identity on both packs this fixture carries:

```text
$ "$CAND" -- stat -c '%i %h %s %n'          (from H)
4366773 3 4802516  $ON_A/…/objects/pack/pack-48d814e0f8b5dd4f5892ede5880f5061c0d741c9.pack
4366773 3 4802516  $ON_B/…/                same pack
4366773 3 4802516  $REF/context/objects/…   same pack
4363923 3  288714  $ON_A/…/objects/pack/pack-d82a2db424d396649088082cb374eb40968207e5.pack
4363923 3  288714  $ON_B/…/                same pack
4363923 3  288714  $REF/context/objects/…   same pack
```

Both mirrors resolve history and prove clean under the candidate's applying pass:

```text
R-on-7410bf24288d      rev-parse HEAD = 3b2c66cf053cc7955982cda15484db0e277e30cf  branch t8base  fsck exit 0, 0 error/corrupt lines
R-on-wt2-a464de5bdccc  same commit                                                 branch wt2r    fsck exit 0, 0 error/corrupt lines
```

### Cleanup, and the reference removed the FR-030 way

`"$CAND" clean --all` from `R-on`, `R-on-wt2` and `H` removed all three workspaces this run created (each exit `0`, each naming exactly its own workspace). With both checkouts gone, every one of the reference's 355 regular files dropped to link count `1`, which is the second, independent confirmation that `git-context-77a52d5e7e50` served this run's repository and no other.

The reference was then removed under the same owner-authorized backdating deviation recorded above: backdate this run's own stamp past every foreign entry, raise the cutoff, and prove the selection before removing anything.

| Reading                                                   | Epoch      |
| --------------------------------------------------------- | ---------- |
| `stat -c '%Y' $WS/$REF/last-used` before                  | 1788224004 |
| `date +%s` at that moment                                 | 1788224220 |
| `"$CAND" -- touch -d '30 days ago' -- $WS/$REF/last-used` | exit 0     |
| `stat -c '%Y'` after                                      | 1785632220 |
| Cutoff for `--older-than 168h` (`now - 604800`)           | 1787619420 |

```text
$ "$CAND" reclaim --older-than 168h --dry-run        (from H)
IDLE                SIZE  SIGNAL   WORKSPACE
30d 0h          10.4 MiB  stamp    git-context-77a52d5e7e50  (no exclusion object: the pre-v0.6.0 stamp and age rules alone decide it)
1 workspace(s) idle longer than 168h on rexec, 10.4 MiB
dry run: nothing was removed
```

The dry run listed **exactly one** entry, this run's own, so §3.4's rule was satisfied rather than waived; no foreign row appeared at this cutoff. Removal, with the whole workspaces root enumerated immediately before and after:

```text
$ "$CAND" -- ls -1 /srv/rexec/workspaces | wc -l   →  113
$ "$CAND" reclaim --older-than 168h --yes          (from H)
removed rexec:/srv/rexec/workspaces/git-context-77a52d5e7e50  (no exclusion object: the pre-v0.6.0 stamp and age rules alone decide it)
reclaimed 1 of 1 workspace(s)
$ "$CAND" -- ls -1 /srv/rexec/workspaces | wc -l   →  112
$ diff before after
84d83
< git-context-77a52d5e7e50
```

One entry removed, the entry this run created; the listing is otherwise identical. `git-context-04aa465784ca` was never selected, touched or mutated, and the concurrent FR-031 T15 live leg's workspaces — which appeared as foreign rows in the root listings and account for the count rising while this run's own entries were being removed — were likewise only observed. This run's live-state footprint on the worker is therefore zero: three workspaces created and removed, one reference created and reclaimed. Local fixtures under `/tmp/fr029-t8-rerun/` were deleted after the readings were transcribed.

### Gates

| Command | Outcome |
| --- | --- |
| `npx prettier --check docs/evidence/rexec-v0.6.0/release-acceptance.md` | pass |
| `npx markdownlint-cli2 --no-globs :docs/evidence/rexec-v0.6.0/release-acceptance.md` | pass |
