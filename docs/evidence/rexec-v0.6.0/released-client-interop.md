# Rexec v0.6.0 released-client interop acceptance (EV-002)

> **Document map.** The record immediately below is the **first attempt (2026-08-31), retained verbatim as the superseded refutation**: §17.1 and the §17.3 FR-029 row cite it as the measurement that produced the corrected EC-027 clause, so it is neither deleted nor rewritten. The binding acceptance record is "Rerun against the corrected EC-027 clause" at the end of this document.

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

## Rerun against the corrected EC-027 clause (binding record)

Run on 2026-08-31 against the reference worker `rexec` (worker) from the `fr029-t10b` worktree at base `rev-155`, executing T10 of `docs/plans/2026-08-31-rexec-v0-6-0-fr029.md` as re-derived from specification revision 0.12.

**Status: complete. Every T10 proof holds — PV-T10-001 through PV-T10-007.** Nowhere in this record is retained sharing claimed for the workspace a released client materializes; where that client leaves a damaged object correct in its own workspace, it is recorded as an incidental side effect of wholesale replacement, never as detection.

### T10.1 Precheck: clients, staging, fixtures, and the two conventions

Both clients bound by absolute path and verified before first use. No step drove the installed client or `bin/rexec` as either role; no step installed or replaced either.

| Role | Path | SHA-256 | `--version` |
| --- | --- | --- | --- |
| Candidate (`$CAND`) | `/home/dev/projects/remote-execution/.claude/worktrees/fr029-t10b/dist/rexec-v0.6.0-linux-amd64` | `9b6b85a835123b6ff078e5ceeba9fc1d3064763fd23df8b6b4814b7a6cfc74f8` | `rexec v0.6.0` (exit `0`) |
| Released oracle | `/home/dev/projects/remote-execution/bin/rexec-v0.5.0.rollback` | `599115d31a32421e4e5fa8e5dee6d164a6c7eca142aa1598d0926f78378948af` | `rexec v0.5.0` (exit `0`) |

**Candidate rebuild, orchestrator-authorized deviation from T11's recorded artifact.** T11's candidate `89e58a2f…` was cut before any FR-031 code integrated, so its `reclaim --dry-run` rows carry no pre-protocol guard annotation and PV-T10-005's required-annotation assertion cannot pass with it. The candidate above was therefore rebuilt from this worktree's base with `rexec --pull dist -- make go-release-build VERSION=v0.6.0`, `sha256sum -c dist/SHA256SUMS` returning `OK` for both artifacts at exit `0`. The full record, including the darwin/arm64 hash and the never-executed statement, is the "Superseding candidate artifact (T10 rerun, orchestrator-authorized)" section of `release-acceptance.md` (EV-001); the first candidate remains the T8-era acceptance candidate there.

**Staging configuration.** The §17.3 FR-029 row makes the staging conditional on the release shape. The candidate under acceptance implements FR-029 **and** FR-031, so its combined output is the binding one. **No FR-029-only binary exists for v0.6.0**, and that absence is recorded here explicitly: the sharper control the row contemplates — two listings equal row for row with no guard annotation anywhere — is **unavailable in this release**, not silently skipped.

**Reading convention**, stated once and used unchanged at every later step. One invocation from the helper repository `H` that walks **every regular file** under each workspace's `.git/objects` tree and under the reference's `context/objects` tree and prints device, inode, link count, mode, size and modification time with a content digest. Never a sample: EC-027 claims every object, and a sample cannot refute an implementation that replaces only some. The fixture carries **6** objects, so every reading below is the complete tree.

```sh
WS=/srv/rexec/workspaces
A=$WS/R-on-013dadb85efd/worktree/.git/objects
B=$WS/R-on-wt2-ab73272aaeaf/worktree/.git/objects
R=$WS/git-context-6e558e809e8e/context/objects
r() { lbl="$1"; root="$2";
  if [ ! -d "$root" ]; then echo "$lbl ABSENT"; return; fi
  find "$root" -type f | sort | while read -r f; do
    printf '%s %s  %s  %s\n' "$lbl" "$(stat -c "%d %i %h %a %s %Y" "$f")" \
      "$(sha256sum "$f" | cut -c1-16)" "${f#$root/}"
  done; }
r A "$A"; r B "$B"; r R "$R"
```

**Source-aging convention.** The released client's comparator is size and modification time, so the every-object-replaced premise must not rest on a timestamp difference a fast run or a coarse filesystem resolution could erase. Before any materialization, every regular file under the subject repository's `.git/objects` tree was set to one fixed old timestamp with `touch -d '2026-01-15 12:00:00'`, content and mode unchanged:

```text
$SRC_EPOCH = 1768496400

66 15401372 1 444  77 1768496400  d1167570ae8735c7  00/79169f…
66 15401374 1 444  72 1768496400  1cbcccc50698ebf3  2e/dda47b…
66 15401376 1 444  56 1768496400  e6c001f713fffcdb  37/6f7364…
66 15401378 1 444  62 1768496400  9298030effa39d4e  45/daaf95…
66 15401381 1 444 152 1768496400  e24fba10ea590d44  99/099adf…
66 15401384 1 444 339 1768496400  863a1e90fff8cf52  bb/288e1a…
object count: 6
```

No local Git command that writes objects ran between this aging and any reading that depends on it, and no later step created or rewrote a source object.

Fixtures, all created by this session under `/tmp/fr029-t10b/`, all removed at T10.11:

| Fixture | Role | `[sync] git_context` |
| --- | --- | --- |
| `R-on` | subject repository, commit `bb288e1a0d9c41b43be0872feb4c415f045e2d97`; owning checkout of workspace `$A` | true |
| `R-on-wt2` | `git worktree` checkout of `R-on`; owning checkout of workspace `$B` | true |
| `R-fresh` | fresh-stamp negative control, materialized immediately before each backdating | true |
| `H` | helper for every worker-side reading and every stamp backdating | **absent** |

`"$CAND" doctor` from `R-on` reported the worker reachable, `worker baseline compatible (baseline worker-baseline-v1, store store-v1, mise 2026.8.3, platform linux-x86_64)` and `worker roots reported (workspaces /srv/rexec/workspaces, …)`, so `$WS` = `/srv/rexec/workspaces`.

### T10.2 Two workspaces sharing one reference, and the epoch precondition

`"$CAND" -- true` from `R-on` and from `R-on-wt2`, both exit `0`. The workspaces root then held `R-on-013dadb85efd`, `R-on-wt2-ab73272aaeaf`, `H-3bbb440e86ea`, `git-context-6e558e809e8e`, and the leftover `git-context-04aa465784ca` (T8's fresh-stamp control, not this task's). So `$A` = `R-on-013dadb85efd`, `$B` = `R-on-wt2-ab73272aaeaf`, `$REF` = `git-context-6e558e809e8e`, of the `git-context-{12-hex}` shape and listed by both clients (T10.8).

```text
A 59 4066877 3 444  77 1788212878  d1167570ae8735c7  00/79169f…
A 59 4066881 3 444  72 1788212878  1cbcccc50698ebf3  2e/dda47b…
A 59 4066882 3 444  56 1788212878  e6c001f713fffcdb  37/6f7364…
A 59 4066883 3 444  62 1788212878  9298030effa39d4e  45/daaf95…
A 59 4066884 3 444 152 1788212878  e24fba10ea590d44  99/099adf…
A 59 4066885 3 444 339 1788212878  863a1e90fff8cf52  bb/288e1a…
B … identical inode set 4066877/4066881/4066882/4066883/4066884/4066885, all link count 3
R … identical inode set 4066877/4066881/4066882/4066883/4066884/4066885, all link count 3
```

One inode per object at link count 3 across `$A`, `$B` and `$REF`, all six objects.

**Epoch precondition, asserted before the released client was invoked at all.** Every materialized entry, in both workspaces and in the reference, carries transfer epoch `1788212878`, strictly different from `$SRC_EPOCH` `1768496400` — a separation of 42 days, made deterministic by the aging of T10.1 rather than incidental. No object anywhere carried `$SRC_EPOCH`, so the privatization premise is testable and the every-object claim below is refutable rather than nominal.

### T10.3 Privatization (PV-T10-001) — holds

`bin/rexec-v0.5.0.rollback -- true` from `R-on-wt2`, the checkout owning `$B`, exit `0`. The full reading immediately afterwards:

```text
A 59 4066877 2 444  77 1788212878  d1167570ae8735c7  00/79169f…
A 59 4066881 2 444  72 1788212878  1cbcccc50698ebf3  2e/dda47b…
A 59 4066882 2 444  56 1788212878  e6c001f713fffcdb  37/6f7364…
A 59 4066883 2 444  62 1788212878  9298030effa39d4e  45/daaf95…
A 59 4066884 2 444 152 1788212878  e24fba10ea590d44  99/099adf…
A 59 4066885 2 444 339 1788212878  863a1e90fff8cf52  bb/288e1a…
B 59 4060151 1 444  77 1768496400  d1167570ae8735c7  00/79169f…
B 59 4060156 1 444  72 1768496400  1cbcccc50698ebf3  2e/dda47b…
B 59 4060157 1 444  56 1768496400  e6c001f713fffcdb  37/6f7364…
B 59 4060158 1 444  62 1768496400  9298030effa39d4e  45/daaf95…
B 59 4060159 1 444 152 1768496400  e24fba10ea590d44  99/099adf…
B 59 4067712 1 444 339 1768496400  863a1e90fff8cf52  bb/288e1a…
R 59 4066877 2 444  77 1788212878  d1167570ae8735c7  00/79169f…
R 59 4066881 2 444  72 1788212878  1cbcccc50698ebf3  2e/dda47b…
R 59 4066882 2 444  56 1788212878  e6c001f713fffcdb  37/6f7364…
R 59 4066883 2 444  62 1788212878  9298030effa39d4e  45/daaf95…
R 59 4066884 2 444 152 1788212878  e24fba10ea590d44  99/099adf…
R 59 4066885 2 444 339 1788212878  863a1e90fff8cf52  bb/288e1a…
```

**Every** one of `$B`'s six objects — not a sample — stands on a private inode at link count 1 carrying exactly the aged `$SRC_EPOCH` `1768496400`. `$A` and `$REF` keep the shared inode, unchanged at the transfer epoch, at a link count reduced by exactly one, 3 → 2. Because the two epochs were separated deterministically at T10.1 and confirmed distinct at T10.2, an object left unreplaced would still be visible carrying `1788212878`; none is. This is the corrected EC-027 behavior, and the refuted retained-sharing expectation the first attempt tested is asserted nowhere in this record.

### T10.4 One-time stability (PV-T10-002) — holds

A **second** `bin/rexec-v0.5.0.rollback -- true` from `R-on-wt2`, exit `0`. The full reading before and after that run was captured and diffed:

```text
$ diff read_t103.txt read_t104.txt
(no output — identical)
```

Inode for inode and time for time, nothing changed. The privatization is one-time, not repeated churn: once the objects carry the source's own modification time, the released client's size-and-mtime comparator skips them.

### T10.5 Self-healing (PV-T10-003) — holds

`"$CAND" -- true` from `R-on-wt2`, exit `0`:

```text
A 59 4066877 3 …  B 59 4066877 3 …  R 59 4066877 3 …   00/79169f…
A 59 4066881 3 …  B 59 4066881 3 …  R 59 4066881 3 …   2e/dda47b…
A 59 4066882 3 …  B 59 4066882 3 …  R 59 4066882 3 …   37/6f7364…
A 59 4066883 3 …  B 59 4066883 3 …  R 59 4066883 3 …   45/daaf95…
A 59 4066884 3 …  B 59 4066884 3 …  R 59 4066884 3 …   99/099adf…
A 59 4066885 3 …  B 59 4066885 3 …  R 59 4066885 3 …   bb/288e1a…
```

By inode identity over the full reading, every object of `$B` is linked to `$REF` again — the exact inode set and the transfer epoch `1788212878` of T10.2, with the link counts restored to 3. The private inodes `4060151`, `4060156`, `4060157`, `4060158`, `4060159`, `4067712` are gone.

### T10.6 Isolation and the incidental side effect (PV-T10-004) — holds

Subject `45/daaf959f0317217e5886607a7d7d0312cdd246`; untouched control `2e/dda47b73844b84c1a9dda61c24423e8d1d94e3`. The damage is the in-place write EC-021 requires — `printf 'DAMAGED' | dd conv=notrunc` with mode and modification time restored afterwards — applied through workspace `$A`, so only content differs:

```text
after damage, through $A
A 59 4066883 3 444 62 1788212878  18c65d00c4e5a2e8  45/daaf95…   (was 9298030effa39d4e)
B 59 4066883 3 444 62 1788212878  18c65d00c4e5a2e8  45/daaf95…
R 59 4066883 3 444 62 1788212878  18c65d00c4e5a2e8  45/daaf95…
A/B/R 59 4066881 3 444 72 1788212878  1cbcccc50698ebf3  2e/dda47b…   (control, intact, shared)
```

**Released client, `bin/rexec-v0.5.0.rollback -- true` from `R-on-wt2` (`$B`), exit `0`:**

```text
A 59 4066881 2 444 72 1788212878  1cbcccc50698ebf3  2e/dda47b…
A 59 4066883 2 444 62 1788212878  18c65d00c4e5a2e8  45/daaf95…   still damaged
B 59 4064198 1 444 72 1768496400  1cbcccc50698ebf3  2e/dda47b…   control also un-shared
B 59 4064205 1 444 62 1768496400  9298030effa39d4e  45/daaf95…   correct, private inode
R 59 4066881 2 444 72 1788212878  1cbcccc50698ebf3  2e/dda47b…
R 59 4066883 2 444 62 1788212878  18c65d00c4e5a2e8  45/daaf95…   still damaged
```

The reference and the sibling `$A` are **still damaged** — the assertion this step exists to make. That client's own workspace holds correct content again, but by the wholesale replacement T10.3 measured (private inode, `$SRC_EPOCH`), not by detecting the difference; the untouched control object was un-shared in exactly the same way, which is what shows the replacement is indiscriminate.

Shared state was then restored with `"$CAND"` (from `R-on-wt2`, then from `R-on`, both exit `0`; all six objects back to one inode at link count 3, subject repaired onto fresh inode `4067498`), the **same** damage re-introduced — this time through `$B`, propagating across the shared inode `4067498` to all three — and a **different** workspace materialized with the candidate:

**Candidate, `"$CAND" -- true` from `R-on` (`$A`), exit `0`:**

```text
A 59 4066881 3 444 72 1788212878  1cbcccc50698ebf3  2e/dda47b…   control untouched, still shared
A 59 4094818 2 444 62 1788213315  9298030effa39d4e  45/daaf95…   repaired, fresh inode
B 59 4066881 3 444 72 1788212878  1cbcccc50698ebf3  2e/dda47b…
B 59 4067498 1 444 62 1788213194  18c65d00c4e5a2e8  45/daaf95…   sibling still damaged
R 59 4066881 3 444 72 1788212878  1cbcccc50698ebf3  2e/dda47b…
R 59 4094818 2 444 62 1788213315  9298030effa39d4e  45/daaf95…   repaired, fresh inode
```

Repair of the materialized workspace **and `$REF` only**, by unlink-and-re-create onto fresh inode `4094818`; the unmaterialized sibling `$B` still names the damaged inode `4067498`; the untouched control object is unchanged and still shared at link count 3.

**Disclosed limit, recorded as a bound rather than an omission.** The mode-only variant against the released client was **not** run and nothing is asserted about it. EC-021's closing sentence discloses that a mode difference was never exercised against a released client and claims nothing beyond the same replacement mechanism, and the candidate's mode repair is already proven live by T8.6 in `release-acceptance.md`.

### T10.7 Ageing the reference

Full sharing was restored (`"$CAND" -- true` from `R-on-wt2`, exit `0`; all six objects at link count 3), and the fresh-stamp negative control `R-fresh` was materialized immediately beforehand, producing `git-context-b84cf44bde1a`. Every reading and the backdating were issued from `H`, which declares no `git_context` and so materializes no context and refreshes no stamp; nothing between this step and the removal materializes a Git context for the subject repository, and `reclaim`, `doctor` and `clean` never materialize one.

| Reading                                                   | Epoch      |
| --------------------------------------------------------- | ---------- |
| `stat -c '%Y' $WS/$REF/last-used` before                  | 1788213362 |
| `date +%s` at that moment                                 | 1788213449 |
| `"$CAND" -- touch -d '30 days ago' -- $WS/$REF/last-used` | exit `0`   |
| `stat -c '%Y'` after                                      | 1785621461 |
| `date +%s` after                                          | 1788213472 |
| Cutoff for `--older-than 168h` (`now - 604800`)           | 1787608672 |
| Negative control `git-context-b84cf44bde1a` stamp         | 1788213404 |
| Leftover T8 reference `git-context-04aa465784ca` stamp    | 1788205945 |

The backdated stamp `1785621461` precedes the cutoff `1787608672` by 23 days; both controls are far above it and must not be listed.

`--older-than 168h` with a `30 days ago` backdating is **T8's authorized deviation carried forward unchanged**, never the `1h`/`3h` pair; see "Authorized deviation" in `release-acceptance.md`. The reason is recorded again here: roughly 62 foreign worker entries are idle longer than `3h`, and `reclaim` has no per-entry selector, so the plan's original cutoff cannot isolate a session entry.

### T10.8 The reclaim-interop projection (PV-T10-005) — holds

Both dry runs from `H`, back to back, with **no materialization between them**, verbatim:

```text
$ "$CAND" reclaim --older-than 168h --dry-run
IDLE                SIZE  SIGNAL   WORKSPACE
30d 0h           0.0 MiB  stamp    git-context-6e558e809e8e  (no exclusion object: the pre-v0.6.0 stamp and age rules alone decide it)
1 workspace(s) idle longer than 168h on rexec, 0.0 MiB
dry run: nothing was removed
(exit 0)

$ bin/rexec-v0.5.0.rollback reclaim --older-than 168h --dry-run
IDLE                SIZE  SIGNAL   WORKSPACE
30d 0h           0.0 MiB  stamp    git-context-6e558e809e8e
1 workspace(s) idle longer than 168h on rexec, 0.0 MiB
dry run: nothing was removed
(exit 0)
```

The two agree on every element of the projection and on nothing more:

| Projection element | Candidate | Released oracle | Agree |
| --- | --- | --- | --- |
| Candidate set by workspace-root name | `git-context-6e558e809e8e` | `git-context-6e558e809e8e` | yes — neither invents nor omits an entry |
| Idle age at the printed resolution | `30d 0h` | `30d 0h` | yes |
| Size at the printed resolution | `0.0 MiB` | `0.0 MiB` | yes |
| Released `SIGNAL` vocabulary | `stamp` | `stamp` | yes |
| Row ordering | single row | single row | yes |
| Eligibility verdict | removable (no `N removable` split line) | removable (no split line) | yes |
| Removal decision each client would take | remove that one entry | remove that one entry | yes |

**The FR-031 pre-protocol guard annotation is present** on the reference's row in the candidate's listing — `(no exclusion object: the pre-v0.6.0 stamp and age rules alone decide it)`. A context reference never carries an exclusion object, so FR-031's absent-object rule requires that annotation, and its absence would be an FR-031 failure rather than an FR-029 pass. The released client's row carries no such field, which it cannot invent. The annotation lies **outside** the projection, so it neither satisfies nor breaks the comparison. As recorded at T10.1, no FR-029-only binary exists for v0.6.0, so the sharper equal-row-for-row control is unavailable in this release.

**§3.4 owner-stop rule, satisfied.** Each listing names exactly one entry, this session's own reference. No foreign entry appears, and the leftover `git-context-04aa465784ca` is absent, its stamp being fresh.

### T10.9 Removal and regeneration (PV-T10-006) — holds

Every removal, materialization and owning checkout is named. The §3.4 owner-stop check above was re-confirmed before each `--yes`.

**Round A, candidate removal.** `"$CAND" reclaim --older-than 168h --yes` from `H`:

```text
IDLE                SIZE  SIGNAL   WORKSPACE
30d 0h           0.0 MiB  stamp    git-context-6e558e809e8e  (no exclusion object: the pre-v0.6.0 stamp and age rules alone decide it)
1 workspace(s) idle longer than 168h on rexec, 0.0 MiB
removed rexec:/srv/rexec/workspaces/git-context-6e558e809e8e  (no exclusion object: the pre-v0.6.0 stamp and age rules alone decide it)
reclaimed 1 of 1 workspace(s)                                                    (exit 0)
```

This is reclamation and explicitly **not** repair: nothing was inspected, compared or rebuilt. `$REF` is absent from the workspaces root (`ls: cannot access '/srv/rexec/workspaces/git-context-6e558e809e8e': No such file or directory`), and the full reading taken immediately afterwards, before any further invocation, shows `$A` and `$B` still naming each other's inodes at a link count reduced by exactly one, 3 → 2:

```text
A 59 4066877 2 …  B 59 4066877 2 …   00/79169f…
A 59 4066881 2 …  B 59 4066881 2 …   2e/dda47b…
A 59 4066882 2 …  B 59 4066882 2 …   37/6f7364…
A 59 4094818 2 …  B 59 4094818 2 …   45/daaf95…
A 59 4066884 2 …  B 59 4066884 2 …   99/099adf…
A 59 4066885 2 …  B 59 4066885 2 …   bb/288e1a…
R ABSENT
```

Both workspaces are readable and provable at exit `0` through each client in turn, `git rev-parse` returning the fixture commit every time:

| Workspace | Client | `git rev-parse HEAD` | `git fsck` |
| --- | --- | --- | --- |
| `$A` (`/tmp/fr029-t10b/R-on`) | released oracle | `bb288e1a…`, exit `0` | exit `0` |
| `$B` (`/tmp/fr029-t10b/R-on-wt2`) | released oracle | `bb288e1a…`, exit `0` | exit `0` |
| `$A` (`/tmp/fr029-t10b/R-on`) | `"$CAND"` | `bb288e1a…`, exit `0` | exit `0` |
| `$B` (`/tmp/fr029-t10b/R-on-wt2`) | `"$CAND"` | `bb288e1a…`, exit `0` | exit `0` |

**Ordering note, recorded so the sequence is reproducible.** Every provability run is itself a materialization, so the four rows above necessarily change the topology; the inode assertion is therefore taken from the reading above, before them. The candidate rows regenerated a reference — under the **same** rendered name `git-context-6e558e809e8e`, which is the identity stability FR-029 specifies — and Round B's assertion that a released client creates no reference is only testable with none present. That regenerated reference was therefore removed within Round A, by the same authorized route on the same session-created entry: backdated from `H` to stamp `1785621877` against cutoff `1787609088`, dry-run listing it and nothing else, then `"$CAND" reclaim --older-than 168h --yes` removing it at exit `0`. The workspaces root then held no `git-context-` entry for this repository, only the foreign-to-this-task `git-context-04aa465784ca` and the control `git-context-b84cf44bde1a`.

**Round B, released-client regeneration control.** `bin/rexec-v0.5.0.rollback -- true` from `R-on-wt2`, the checkout owning `$B`, exit `0`. The worker-side listing shows **no** `git-context-{12-hex}` entry for this repository — a released client never creates one:

```text
git-context-04aa465784ca      (leftover T8 entry, not this repository's)
git-context-b84cf44bde1a      (R-fresh control, not this repository's)
```

```text
A 59 4206624 1 444  77 1788213707  …  00/79169f…
A 59 4206625 1 444  72 1788213707  …  2e/dda47b…
A 59 4206626 1 444  56 1788213707  …  37/6f7364…
A 59 4206627 1 444  62 1788213707  …  45/daaf95…
A 59 4206628 1 444 152 1788213707  …  99/099adf…
A 59 4206629 1 444 339 1788213707  …  bb/288e1a…
B 59 4214333 1 444  77 1768496400  d1167570ae8735c7  00/79169f…
B 59 4214334 1 444  72 1768496400  1cbcccc50698ebf3  2e/dda47b…
B 59 4214335 1 444  56 1768496400  e6c001f713fffcdb  37/6f7364…
B 59 4214336 1 444  62 1768496400  9298030effa39d4e  45/daaf95…
B 59 4214337 1 444 152 1768496400  e24fba10ea590d44  99/099adf…
B 59 4214338 1 444 339 1768496400  863a1e90fff8cf52  bb/288e1a…
R ABSENT
```

`$B` stands private at link count 1 throughout, with inode set `4214333`–`4214338` disjoint from `$A`'s `4206624`–`4206629`. `$A` is private here too, a consequence of Round A's released-client provability run from its checkout; that is recorded rather than glossed, and it does not weaken the disjointness assertion. **`$B` = `R-on-wt2-ab73272aaeaf`, owning checkout `/tmp/fr029-t10b/R-on-wt2`, is the private workspace the rollback step acts on.**

**Round C, candidate regeneration.** `"$CAND" -- true` from `R-on`, the checkout owning `$A`, exit `0`. A `git-context-{12-hex}` reference exists again, `$REF2` = `git-context-6e558e809e8e`:

```text
A 59 4217128 2 444  77 1788213996  …  R 59 4217128 2 …   00/79169f…
A 59 4217129 2 444  72 1788213996  …  R 59 4217129 2 …   2e/dda47b…
A 59 4217130 2 444  56 1788213996  …  R 59 4217130 2 …   37/6f7364…
A 59 4217131 2 444  62 1788213996  …  R 59 4217131 2 …   45/daaf95…
A 59 4217132 2 444 152 1788213996  …  R 59 4217132 2 …   99/099adf…
A 59 4217133 2 444 339 1788213996  …  R 59 4217133 2 …   bb/288e1a…
B 59 4214333/4214334/4214335/4214336/4214337/4214338, all link count 1, all 1768496400 — unchanged
```

`$A` and `$REF2` share every object at link count 2; `$B` is unchanged, inode for inode and time for time, and still private.

**Round D, released removal of an ordinary dated entry.** `$REF2`'s stamp re-backdated from `H` exactly as T10.7 does: before `1788213992` with `date +%s` `1788214059`; after `1785622071` with `date +%s` `1788214082` and cutoff `1787609282`. The released dry run listed `git-context-6e558e809e8e` and nothing else, then:

```text
$ bin/rexec-v0.5.0.rollback reclaim --older-than 168h --yes
IDLE                SIZE  SIGNAL   WORKSPACE
30d 0h           0.0 MiB  stamp    git-context-6e558e809e8e
1 workspace(s) idle longer than 168h on rexec, 0.0 MiB
removed rexec:/srv/rexec/workspaces/git-context-6e558e809e8e
reclaimed 1 of 1 workspace(s)                                                    (exit 0)
```

The released client dates and removes the reference as the ordinary workspace-root entry FR-029 makes it — no special case, no annotation, the same `stamp` signal it applies to any workspace. `$A` and `$B` each stayed readable and provable at exit `0` afterwards (`bin/rexec-v0.5.0.rollback -- git rev-parse HEAD` → `bb288e1a…`, exit `0`, and `git fsck` exit `0`, from each owning checkout).

`"$CAND" -- true` from `R-on` once more regenerated the reference as `$REF3` = `git-context-6e558e809e8e`. **Recorded end topology of T10.9:**

```text
A 59 4246099 2 444  77 1788214215  d1167570ae8735c7  00/79169f…
A 59 4246100 2 444  72 1788214215  1cbcccc50698ebf3  2e/dda47b…
A 59 4246101 2 444  56 1788214215  e6c001f713fffcdb  37/6f7364…
A 59 4246102 2 444  62 1788214215  9298030effa39d4e  45/daaf95…
A 59 4246103 2 444 152 1788214215  e24fba10ea590d44  99/099adf…
A 59 4246104 2 444 339 1788214215  863a1e90fff8cf52  bb/288e1a…
B 59 4214333 1 444  77 1768496400  d1167570ae8735c7  00/79169f…
B 59 4214334 1 444  72 1768496400  1cbcccc50698ebf3  2e/dda47b…
B 59 4214335 1 444  56 1768496400  e6c001f713fffcdb  37/6f7364…
B 59 4214336 1 444  62 1768496400  9298030effa39d4e  45/daaf95…
B 59 4214337 1 444 152 1768496400  e24fba10ea590d44  99/099adf…
B 59 4214338 1 444 339 1768496400  863a1e90fff8cf52  bb/288e1a…
R 59 4246099 2 444  77 1788214215  d1167570ae8735c7  00/79169f…
R 59 4246100 2 444  72 1788214215  1cbcccc50698ebf3  2e/dda47b…
R 59 4246101 2 444  56 1788214215  e6c001f713fffcdb  37/6f7364…
R 59 4246102 2 444  62 1788214215  9298030effa39d4e  45/daaf95…
R 59 4246103 2 444 152 1788214215  e24fba10ea590d44  99/099adf…
R 59 4246104 2 444 339 1788214215  863a1e90fff8cf52  bb/288e1a…
```

`$B` private at link count 1, inode set `4214333`–`4214338` disjoint from `$A`'s and `$REF3`'s `4246099`–`4246104`; `$A` and `$REF3` share every object at link count 2. **Both clients have now removed a reference, and only the candidate has ever created one.**

### T10.10 The three-transition rollback (PV-T10-007) — holds

**Pre-state.** The full exhaustive reading was re-taken and diffed against T10.9's recorded end topology:

```text
$ diff read_end_t109.txt read_prestate.txt
(no output — identical, inode for inode)
```

The rollback's pre-state is therefore exactly that topology: `$B` private at link count 1 with inode set `4214333`–`4214338` disjoint from `$A`'s and `$REF3`'s `4246099`–`4246104`, and `$A` and `$REF3` sharing every object at link count 2.

**Binary restore.** The logical restore selection happens here, before any cleanup: `bin/rexec-v0.5.0.rollback` **is** the restored binary acting. Every invocation in this sub-task is that oracle by its absolute path; `"$CAND"` appears in none of them except as the read-only measuring instrument driven from `H`, and no step installed or replaced the installed client.

**Transition 1 — `bin/rexec-v0.5.0.rollback clean --all` from `/tmp/fr029-t10b/R-on-wt2`, the checkout owning `$B`, the private workspace T10.9 named:**

```text
removing rexec:/srv/rexec/workspaces/R-on-wt2-ab73272aaeaf                        (exit 0)
```

`$B`'s workspace directory is **absent** (`ls: cannot access '/srv/rexec/workspaces/R-on-wt2-ab73272aaeaf': No such file or directory`); no assertion is made about a context at this point, because there is no directory to inspect. `$A` and `$REF3` are untouched and still share every object — the reading is byte-identical to the pre-state for both labels, inodes `4246099`–`4246104` at link count 2, epoch `1788214215`.

**Transition 2 — `bin/rexec-v0.5.0.rollback -- true` from that same `$B` checkout**, exit `0`, re-materializing `$B` as `R-on-wt2-ab73272aaeaf`.

**Transition 3 — assertions over the rebuilt `$B`:**

```text
B 59 4245663 1 444  77 1768496400  d1167570ae8735c7  00/79169f…
B 59 4245664 1 444  72 1768496400  1cbcccc50698ebf3  2e/dda47b…
B 59 4245665 1 444  56 1768496400  e6c001f713fffcdb  37/6f7364…
B 59 4245666 1 444  62 1768496400  9298030effa39d4e  45/daaf95…
B 59 4245667 1 444 152 1768496400  e24fba10ea590d44  99/099adf…
B 59 4245668 1 444 339 1768496400  863a1e90fff8cf52  bb/288e1a…
A 59 4246099/4246100/4246101/4246102/4246103/4246104, all link count 2, epoch 1788214215
R 59 4246099/4246100/4246101/4246102/4246103/4246104, all link count 2, epoch 1788214215
```

- The context is complete — all six objects present with the digests of the pre-state — and provable at exit `0` through `bin/rexec-v0.5.0.rollback`: `git rev-parse HEAD` → `bb288e1a0d9c41b43be0872feb4c415f045e2d97`, exit `0`; `git fsck` exit `0`.
- Every one of its object files stands at link count 1.
- Its inode set `4245663`–`4245668` is disjoint from `$A`'s and from `$REF3`'s `4246099`–`4246104`.
- `$A` and `$REF3` still share every object at link count 2. This is precisely the sharing §12.3 says survives in the workspaces a restored client never re-materializes, and which the rollback's second step — `rexec clean --all` in every repository declaring `[sync] git_context = true` — exists to remove.

### T10.11 Live-state footprint and gates

Every entry this task created was removed by this task, entry by entry rather than by count, because other legs create and remove entries on this worker concurrently:

```text
ws-count before cleanup: 102
"$CAND" clean --all from R-on      → removing rexec:/srv/rexec/workspaces/R-on-013dadb85efd        (exit 0)
"$CAND" clean --all from R-on-wt2  → removing rexec:/srv/rexec/workspaces/R-on-wt2-ab73272aaeaf    (exit 0)
"$CAND" clean --all from R-fresh   → removing rexec:/srv/rexec/workspaces/R-fresh-6e9d9dba080b     (exit 0)

both scratch references backdated from H, then:
$ "$CAND" reclaim --older-than 168h --dry-run
IDLE                SIZE  SIGNAL   WORKSPACE
30d 0h           0.0 MiB  stamp    git-context-6e558e809e8e  (no exclusion object: …)
30d 0h           0.0 MiB  stamp    git-context-b84cf44bde1a  (no exclusion object: …)
2 workspace(s) idle longer than 168h on rexec, 0.0 MiB
dry run: nothing was removed                                                     (exit 0)
$ "$CAND" reclaim --older-than 168h --yes
removed rexec:/srv/rexec/workspaces/git-context-6e558e809e8e
removed rexec:/srv/rexec/workspaces/git-context-b84cf44bde1a
reclaimed 2 of 2 workspace(s)                                                    (exit 0)

"$CAND" clean --all from H         → removing rexec:/srv/rexec/workspaces/H-3bbb440e86ea           (exit 0)
ws-count after: 96; no R-on*, R-fresh*, H-3bbb* or this task's git-context-* entry remains
```

The leftover `git-context-04aa465784ca` was never listed at the `168h` cutoff, never selected and never touched: its stamp read `1788205945`, fresh against every cutoff this task used. Closeout still owns it. The local fixtures under `/tmp/fr029-t10b/` were removed. The only hand-made mutations were the two deliberate in-place writes EC-021 requires and the `last-used` backdatings, all on entries this session created. The installed client and `bin/rexec` were never driven as a client under test, replaced or installed, and nothing was tagged or published.

| Command | Outcome |
| --- | --- |
| `npx prettier --check docs/evidence/rexec-v0.6.0/released-client-interop.md` | pass |
| `npx markdownlint-cli2 --no-globs :docs/evidence/rexec-v0.6.0/released-client-interop.md` | pass |
| `npx prettier --check docs/evidence/rexec-v0.6.0/release-acceptance.md` | pass |
| `npx markdownlint-cli2 --no-globs :docs/evidence/rexec-v0.6.0/release-acceptance.md` | pass |

### Currency note — measurement stands for the release candidate at `rev-246`

Ten source commits landed after the candidate this record drove (the post-review fix wave: guarded retained shell opens, per-pass and per-action containment re-proof, per-pass exit-`24` policy, symlinked-destination refusal, mode-drift repair isolation). None of them is a premise of EC-027's privatization contract, which rests on exactly two behaviors this record measured: the candidate's object pass writing each object's transfer time rather than the source's — unchanged; `--ignore-existing` on the applying pass decides only whether an already-present identical object is rewritten, never what timestamp a written object carries — and the released v0.5.0 client's size-and-modification-time comparator, which is fixed bytes (`599115d3…`) that no commit here can alter. The FR-029/FR-031 acceptances whose mechanics the fix wave did touch were re-proven separately with the rebuilt candidate (`8c671aef…`): the dedup measurement in `release-acceptance.md` and the live exclusion acceptance in `fr031-live-acceptance.md`. This interop record is therefore current without a rerun, and rerunning it would exercise no changed code path.
