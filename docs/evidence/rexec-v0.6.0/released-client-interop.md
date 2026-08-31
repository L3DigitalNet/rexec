# Rexec v0.6.0 released-client interop acceptance (EV-002)

Run on 2026-08-31 against the reference worker `rexec` (worker) from the `fr029-t10` worktree at base `rev-027`, executing T10 of `docs/plans/2026-08-31-rexec-v0-6-0-fr029.md`.

**Status: blocked at T10.3, on a contradiction between the live behavior and the owner contract, not on an implementation defect.** The released v0.5.0 client does **not** retain the sharing when it re-materializes a deduplicated workspace: it replaces every object of the workspace it materializes with a private copy. That is the opposite of EC-027 and of PV-T10-001's expected result, and it also falsifies the released-client half of PV-T10-002 ("v0.5.0 repairs neither"). Per T10's `recovery` clause the run stops here and returns to the specification owner rather than adapting the plan. T10.5 and T10.6 were therefore not executed as proofs; the reclaim readings below are the task's own live-state cleanup, recorded because they also carry the two-client listing comparison T10.5 asks for.

## T10.1 Client identities

Both clients were bound by absolute path and verified before first use. No step drove the installed client or `bin/rexec` in either role.

| Role | Path | SHA-256 | `--version` |
| --- | --- | --- | --- |
| Candidate (`$CAND`) | `/home/dev/projects/remote-execution/.claude/worktrees/fr029-t11/dist/rexec-v0.6.0-linux-amd64` | `89e58a2f2c3a56f4a23736507178d226f1d15ff57cc107c56d66ae4fa304e307` | `rexec v0.6.0` |
| Released oracle | `/home/dev/projects/remote-execution/bin/rexec-v0.5.0.rollback` | `599115d31a32421e4e5fa8e5dee6d164a6c7eca142aa1598d0926f78378948af` | `rexec v0.5.0` |

Both hashes match the values EV-001 records, so the candidate is the artifact T11 built and the oracle is the retained released client.

Fixtures, all created by this session under `/tmp/fr029-t10/`:

| Fixture | Role | `[sync] git_context` |
| --- | --- | --- |
| `src` | source scratch repository, commit `d7405b3a710f8546838868f47d1b96d7d3c2e075` | true |
| `R-on` | subject clone, workspace A | true |
| `R-on-wt2` | `git worktree` checkout of `R-on`, workspace B | true |
| `R-fresh` | fresh-stamp negative control (never materialized; the leftover T8 reference served that role instead) | true |
| `H` | helper for every worker-side reading and the stamp backdating | **absent** |

`"$CAND" doctor` from `R-on` reported the worker reachable, `worker baseline compatible (baseline worker-baseline-v1, store store-v1, mise 2026.8.3, platform linux-x86_64)`, and `worker roots reported (workspaces /srv/rexec/workspaces, …)`, so `$WS` = `/srv/rexec/workspaces`.

## T10.2 Two workspaces sharing one reference (candidate)

`"$CAND" -- true` from `R-on` and from `R-on-wt2`, both exit `0`. The workspaces root then held:

```text
H-c170627f9e24
R-on-4744c6cb0c13
R-on-wt2-e430ab4b827a
git-context-04aa465784ca      (leftover T8 fresh-stamp control; not this task's)
git-context-9fac5489401f
```

So `$A` = `R-on-4744c6cb0c13`, `$B` = `R-on-wt2-e430ab4b827a`, `$REF` = `git-context-9fac5489401f` — one reference for both checkouts of the one repository, of the `git-context-{12-hex}` shape. Both clients list it (T10.5 below, row for row).

Readings are `stat -c '%i %h %a %s %Y'` plus a truncated content hash, taken from `H` in one invocation over three sampled objects: two subjects and one untouched control.

```text
A 04/4050b2199b65effb478d69d0b0859137b57e31  4012264 3 444 62 1788207124 2789f0a1ead046b3
B 04/4050b2199b65effb478d69d0b0859137b57e31  4012264 3 444 62 1788207124 2789f0a1ead046b3
R 04/4050b2199b65effb478d69d0b0859137b57e31  4012264 3 444 62 1788207124 2789f0a1ead046b3
A 79/c53955ef856f16f2107446bc721c8879a1bd2e  4012271 3 444 22 1788207124 7bd2a92025efac96
B 79/c53955ef856f16f2107446bc721c8879a1bd2e  4012271 3 444 22 1788207124 7bd2a92025efac96
R 79/c53955ef856f16f2107446bc721c8879a1bd2e  4012271 3 444 22 1788207124 7bd2a92025efac96
A e4/c8aafcb75c856f88f2e6cc132862f4a16d610b  4012279 3 444 62 1788207124 3451df88b5e500bf
B e4/c8aafcb75c856f88f2e6cc132862f4a16d610b  4012279 3 444 62 1788207124 3451df88b5e500bf
R e4/c8aafcb75c856f88f2e6cc132862f4a16d610b  4012279 3 444 62 1788207124 3451df88b5e500bf
```

One inode per object, link count 3 — workspace A, workspace B, and the reference. Note the modification time `1788207124`: it is the transfer time, not the source object's time. The local source objects read `1788207077`.

## T10.3 Retained sharing — FAILED (PV-T10-001)

`bin/rexec-v0.5.0.rollback -- true` from `R-on-wt2` (workspace B), exit `0`. The same reading immediately afterwards:

```text
A 04/4050b2199b65effb478d69d0b0859137b57e31  4012264 2 444 62 1788207124 2789f0a1ead046b3
B 04/4050b2199b65effb478d69d0b0859137b57e31  4067451 1 444 62 1788207077 2789f0a1ead046b3
R 04/4050b2199b65effb478d69d0b0859137b57e31  4012264 2 444 62 1788207124 2789f0a1ead046b3
A 79/c53955ef856f16f2107446bc721c8879a1bd2e  4012271 2 444 22 1788207124 7bd2a92025efac96
B 79/c53955ef856f16f2107446bc721c8879a1bd2e  4068738 1 444 22 1788207077 7bd2a92025efac96
R 79/c53955ef856f16f2107446bc721c8879a1bd2e  4012271 2 444 22 1788207124 7bd2a92025efac96
A e4/c8aafcb75c856f88f2e6cc132862f4a16d610b  4012279 2 444 62 1788207124 3451df88b5e500bf
B e4/c8aafcb75c856f88f2e6cc132862f4a16d610b  4068746 1 444 62 1788207077 3451df88b5e500bf
R e4/c8aafcb75c856f88f2e6cc132862f4a16d610b  4012279 2 444 62 1788207124 3451df88b5e500bf
```

Every sampled object of workspace B moved to a **new private inode with link count 1** and carries the local source's modification time `1788207077`. A and the reference keep the shared inode at link count 2. PV-T10-001 expects inode identity and link count to be unchanged, so **PV-T10-001 fails as stated**: the released client breaks the sharing for the workspace it materializes rather than retaining it. Sharing among the _other_ workspaces of the repository and the reference is unaffected, so the breakage is per workspace, exactly like the candidate's repair.

### Cause chain (established, not inferred)

1. The candidate's object pass runs with `gitContextObjectModeFlags = "-rlpD"` — `modeFlags` without `-t` — and `--checksum` as the comparator (`internal/sync/gitcontext.go`, D-008). Dropping `-t` is deliberate: a `utime` on a shared object would be an in-place write on state the invocation does not own.
2. Consequently every object the candidate materializes carries the _transfer_ time (`1788207124` above), which differs from the local source object's time (`1788207077`, read directly from `/tmp/fr029-t10/R-on/.git/objects/…`).
3. A released v0.5.0 client transfers the context with `-rlptD` and rsync's default size-and-modification-time heuristic. Every object therefore compares as changed and is re-transferred into a fresh temporary file and renamed — a new inode, and the source's modification time.
4. So the condition EC-027 assumes — that v0.5.0's size-and-mtime comparison leaves the already-materialized objects in place — cannot hold after a candidate materialization, because the candidate never writes the source's modification time.

Corroboration that the modification time is the discriminator: a **second** `bin/rexec-v0.5.0.rollback -- true` from `R-on-wt2` changed nothing at all (same inodes `4067451`, `4068738`, `4068746`, link count 1, same times). Once the objects carry the source's own time, the released client's comparator skips them. The distinguishing input is precisely the dropped `-t`.

### Contract impact for the owner

- EC-027 ("a released pre-v0.6.0 client re-materializing a deduplicated workspace retains the sharing; remedy is `rexec clean --all`") states the opposite of the measured behavior, for any workspace that client actually materializes.
- D-009 and §12.3's rollback rationale rest on the same premise — that a restored client "does not replace an unchanged destination". Live, it replaces every object of the workspace it syncs. The `clean --all` step is still _sufficient_ and still needed for workspaces the restored client never syncs (their links, and the reference's, survive), but the stated reason is not what happens.
- Nothing here indicates an implementation defect: the candidate behaved exactly as FR-029 specifies in every reading below.

## T10.4 Repair asymmetry — partially contradicted (PV-T10-002)

Sharing was restored first with `"$CAND" -- true` from `R-on-wt2` (all three sampled objects back to one inode, link count 3). Subject `04/4050…` was then damaged in place through workspace A with size and modification time preserved (`printf DAMAGED | dd … conv=notrunc`, then `touch -d @1788207124`); control `e4/c8aa…` was left alone.

Damage propagates across the shared inode, as EC-021 states:

```text
A 04/4050…  4012264 3 444 62 1788207124 e54730e6c598a385
B 04/4050…  4012264 3 444 62 1788207124 e54730e6c598a385
R 04/4050…  4012264 3 444 62 1788207124 e54730e6c598a385
A e4/c8aa…  4012279 3 444 62 1788207124 3451df88b5e500bf   (control, intact)
```

**Released client, `bin/rexec-v0.5.0.rollback -- true` from `R-on-wt2`:**

```text
A 04/4050…  4012264 2 444 62 1788207124 e54730e6c598a385   still damaged
B 04/4050…  4088308 1 444 62 1788207077 2789f0a1ead046b3   repaired, private inode
R 04/4050…  4012264 2 444 62 1788207124 e54730e6c598a385   still damaged
A e4/c8aa…  4012279 2 444 62 1788207124 3451df88b5e500bf
B e4/c8aa…  4093699 1 444 62 1788207077 3451df88b5e500bf   control also un-shared
R e4/c8aa…  4012279 2 444 62 1788207124 3451df88b5e500bf
```

The released client **did** restore correct content in its own workspace — not by detecting the damage, but as a side effect of re-transferring every object for the modification-time reason above. It repaired neither the reference nor the sibling, and it un-shared the untouched control object as well. PV-T10-002's expected result "v0.5.0 repairs neither" is therefore false as stated for the workspace being materialized, and true for the reference and siblings.

**Candidate, `"$CAND" -- true` from `R-on`:**

```text
A 04/4050…  4089945 2 444 62 1788207508 2789f0a1ead046b3   repaired onto a new inode
B 04/4050…  4088308 1 444 62 1788207077 2789f0a1ead046b3   (v0.5.0's private copy)
R 04/4050…  4089945 2 444 62 1788207508 2789f0a1ead046b3   repaired
A e4/c8aa…  4012279 2 444 62 1788207124 3451df88b5e500bf   control untouched, still shared
R e4/c8aa…  4012279 2 444 62 1788207124 3451df88b5e500bf
```

The candidate's half of PV-T10-002 holds exactly as specified: the size- and mtime-preserving content difference is repaired by unlink-and-re-create in the materialized workspace **and the reference only**, on a fresh inode, and the unmodified control object is not touched and stays shared.

The mode-only variant of T10.4 and the whole of T10.5/T10.6 as _proofs_ were not run: the released-client premise both share had already failed at T10.3, and T10's `recovery` clause directs a stop rather than a re-planned continuation. The candidate's mode-only repair is already proven live by T8.6 in `release-acceptance.md`.

## T10.5 listing comparison, recorded from the cleanup pass

The scratch workspaces were removed with `"$CAND" clean --all` from `R-on` and `R-on-wt2` (both exit `0`), leaving the reference. Stamp epochs, all read and written from `H`, which declares no `git_context` and so materializes no context and refreshes no stamp:

| Reading                                                   | Epoch      |
| --------------------------------------------------------- | ---------- |
| `stat -c '%Y' $WS/$REF/last-used` before                  | 1788207503 |
| `date +%s` at that moment                                 | 1788207578 |
| `"$CAND" -- touch -d '30 days ago' -- $WS/$REF/last-used` | exit `0`   |
| `stat -c '%Y'` after                                      | 1785615592 |
| `date +%s` after                                          | 1788207601 |
| Cutoff for `--older-than 168h` (`now - 604800`)           | 1787602801 |

The `168h` cutoff and the `30 days ago` backdating are the **T8 deviation**, applied here unchanged; see "Authorized deviation" in `release-acceptance.md`. The plan's `1h` cutoff with a 3h backdate cannot isolate a session entry on this worker, because about 62 foreign entries are idle longer than 3h (the oldest by more than 3d) and `reclaim` has no per-entry selector. Wherever T10.5 and T10.6 say `--older-than 1h` and an idle of `3h 0m`, this run substitutes `--older-than 168h` and an idle of `30d 0h`.

Both clients' dry runs, from `H`, verbatim and identical row for row — the live form of PV-T5-002's released-grammar claim:

```text
$ "$CAND" reclaim --older-than 168h --dry-run
IDLE                SIZE  SIGNAL   WORKSPACE
30d 0h           0.0 MiB  stamp    git-context-9fac5489401f
1 workspace(s) idle longer than 168h on rexec, 0.0 MiB
dry run: nothing was removed                                    (exit 0)

$ bin/rexec-v0.5.0.rollback reclaim --older-than 168h --dry-run
IDLE                SIZE  SIGNAL   WORKSPACE
30d 0h           0.0 MiB  stamp    git-context-9fac5489401f
1 workspace(s) idle longer than 168h on rexec, 0.0 MiB
dry run: nothing was removed                                    (exit 0)
```

Both listings name exactly one entry, this session's own reference, with `SIGNAL` = `stamp`. The §3.4 owner-stop rule is satisfied: no foreign entry appears, and the leftover T8 reference `git-context-04aa465784ca` is absent, since its stamp is fresh — which is also this run's fresh-stamp negative control.

## Live-state footprint

Removal by the **released** client, as T10.6 directs, recorded explicitly as reclamation and not as a repair:

```text
$ "$CAND" --shell 'ls -1 /srv/rexec/workspaces | wc -l'      →  76
$ bin/rexec-v0.5.0.rollback reclaim --older-than 168h --yes
IDLE                SIZE  SIGNAL   WORKSPACE
30d 0h           0.0 MiB  stamp    git-context-9fac5489401f
1 workspace(s) idle longer than 168h on rexec, 0.0 MiB
removed rexec:/srv/rexec/workspaces/git-context-9fac5489401f
reclaimed 1 of 1 workspace(s)                                (exit 0)
$ "$CAND" --shell 'ls -1 /srv/rexec/workspaces | wc -l'      →  75
```

The helper workspace was then removed with `"$CAND" clean --all` from `H` (`removing rexec:/srv/rexec/workspaces/H-c170627f9e24`), returning the workspaces root to its pre-task count of 74. Every entry this task created was removed by this task: `R-on-4744c6cb0c13`, `R-on-wt2-e430ab4b827a`, `H-c170627f9e24`, and the reference `git-context-9fac5489401f`. `git-context-04aa465784ca` was neither selected nor touched; closeout still owns it. The only hand-made mutations were the deliberate in-place write EC-021 requires and the single `last-used` backdating, both on entries this session created. The installed client and `bin/rexec` were not read as clients, replaced, or installed anywhere, and nothing was tagged or published.

## Gates

| Command | Outcome |
| --- | --- |
| `npx prettier --check docs/evidence/rexec-v0.6.0/released-client-interop.md` | pass |
| `npx markdownlint-cli2 --no-globs :docs/evidence/rexec-v0.6.0/released-client-interop.md` | pass |

## What the owner must decide

1. Whether EC-027 is restated to match the measured behavior — a released client re-materializing a workspace replaces its context objects and leaves it unshared, because the v0.6.0 object pass writes transfer times rather than source times — or whether the candidate is expected to preserve source modification times instead, which would reopen D-008.
2. Whether §12.3 and D-009 keep the `clean --all` step (still correct, and still required for workspaces the restored client never syncs) with a corrected rationale.
3. Whether §17.3's FR-029 released-client row, PV-T10-001 and PV-T10-002 are re-issued against the corrected clause, after which T10 can be re-run in full.
