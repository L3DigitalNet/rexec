# FR-031 live acceptance on the reference worker

Plan task T15 of `docs/plans/2026-08-31-rexec-v0-6-0-fr031.md`; evidence EV-002; proofs PV-T15-001 and PV-T15-002; requirements REQ-027 and REQ-030; GitHub issue #17.

This record is the live half of #17: it proves on the real worker that a synchronization which outruns the `reclaim` idle threshold is excluded from removal for as long as it runs, and that the command wrapper's own hold — not the retired stamp lease and not the separate span holder — is what keeps a workspace alive while a requested command executes.

Live-state discipline followed throughout (plan §3.4): every entry this task created, mutated, or removed was created by this session, and no `--yes` removal was authorized against a listing containing a foreign entry.

## Candidate identity (T15.1)

Every live command below was issued by the release artifact task T17 produced, invoked by its absolute path. No case was driven by `go run`, by `bin/rexec`, or by an installed client.

| Item | Value |
| --- | --- |
| Artifact | `/home/dev/projects/remote-execution/.claude/worktrees/fr031-t17/dist/rexec-v0.6.0-linux-amd64` |
| SHA256 (re-verified against EV-007 before the first case) | `8d51f9a6e8d96dfa2e38465f12df2c8e9fb25bc0d6019f941fd8bced9f42b71e` |
| `--version` | `rexec v0.6.0` |

```text
$ sha256sum /home/dev/projects/remote-execution/.claude/worktrees/fr031-t17/dist/rexec-v0.6.0-linux-amd64
8d51f9a6e8d96dfa2e38465f12df2c8e9fb25bc0d6019f941fd8bced9f42b71e  .../dist/rexec-v0.6.0-linux-amd64
$ "$CAND" --version
rexec v0.6.0
```

The `darwin/arm64` artifact recorded in EV-007 was **never executed**, here or anywhere: this record contains no case that runs it, per NFR-005 and DEV-002 as applied.

Worker reachability, from the scratch helper repository `H` (`/tmp/fr031-t15/H`, `[sync] git_context` absent):

```text
$ "$CAND" doctor
[ok] worker rexec reachable
[ok] worker baseline compatible (baseline worker-baseline-v1, store store-v1, mise 2026.8.3, platform linux-x86_64)
[ok] worker roots reported (workspaces /srv/rexec/workspaces, ...)
[ok] storage on the worker tool volume: 100.0 GiB total, 50.3 GiB free (shared mutation requires 5.0 GiB free)
[ok] worker storage by owner: workspaces 22.9 GiB, tools 632.5 MiB, receipts 0.1 MiB, caches 678.8 MiB, residue 0.0 MiB
ready
```

So `$WS` = `/srv/rexec/workspaces`.

## Scratch fixtures

All created by this session and all removed by it (see "Live-state footprint"):

| Fixture | Path | Role |
| --- | --- | --- |
| `H` | `/tmp/fr031-t15/H` | helper repository; every worker-side reading and every stamp backdating is issued from here |
| `probe` | `/tmp/fr031-t15/probe` | throughput calibration only; removed before the acceptance run began |
| `Z` | `/var/tmp/fr031-t15/Z` | throughput calibration only; removed before the acceptance run began |
| `L` | `/var/tmp/fr031-t15/L` | the long-synchronization repository of PV-T15-001 |
| `M` | `/var/tmp/fr031-t15/M` | the execution-hold repository of PV-T15-002 |

### How the slow synchronization was produced, and why it is honest

`L` carries an 88 GiB working-tree payload of zero-filled 1 GiB files. The slowness is entirely the **volume of data transferred**: the client is unpatched, the transfer is an ordinary `rexec` synchronization, and the elapsed time is wall-clock time the executor waited out.

Calibration measured on this worker before the run, with the candidate artifact:

| Probe                                   | Result                 |
| --------------------------------------- | ---------------------- |
| empty repository (`H`-sized) round trip | 12 s                   |
| 200 000 files x 1 KiB (random)          | 81 s                   |
| 1 GiB single file (random)              | 82 s                   |
| 4 GiB of zero-filled files              | 280 s, i.e. 14.6 MiB/s |

Zero-filled content was chosen deliberately over random content, and the choice changes nothing the proof depends on. rexec's rsync mode flags carry no `-z` (`internal/sync/args.go`: `-rlptD --delete --delete-delay`), so every byte crosses the wire uncompressed and costs full wire time either way — the 4 GiB zero probe and the 1 GiB random probe measured comparable throughput (14.6 MiB/s and 12.5 MiB/s, the random probe also deleting 20 000 files remotely in the same invocation), and the whole 88 GiB run then held 14.8 MiB/s end to end (88 GiB in 6099 s). What zero-filled content avoids is worker **storage** cost: the worker's ZFS dataset compresses it away (`du` of the 4 GiB probe workspace: 4.1 GiB apparent, 3.5 KiB on disk), so an 88 GiB transfer does not consume 88 GiB of a volume with 50 GiB free and does not endanger the concurrent legs' workspaces. A random-content payload large enough to outrun the floor would have filled the worker.

## PV-T15-001: a real synchronization that outruns the idle threshold (T15.2 - T15.4)

### The span (T15.2)

One ordinary invocation, `"$CAND" -- true`, from `L`. The command is trivial on purpose: the whole span under test is the synchronization that precedes it.

| Reading                                 | Epoch      | UTC                  |
| --------------------------------------- | ---------- | -------------------- |
| synchronization start (client launched) | 1788215719 | 2026-08-31T22:35:19Z |
| workspace and exclusion object created  | 1788215725 | 2026-08-31T22:35:25Z |

Worker workspace `$L` = `/srv/rexec/workspaces/L-1ee9d1b90500`, carrying `.rexec-exclusion` (33 bytes) and `last-used` from the first seconds of the span. Progress readings, taken from `H` while the transfer was writing, show it is a genuine transfer and not a stalled one:

```text
t = 95 s     1.3 G   /srv/rexec/workspaces/L-1ee9d1b90500/worktree   (apparent size)
t = 167 s    2.4 G
t = 3839 s   57 G
t = 3963 s   58 G
```

### Eligibility at the real `1h` floor, mid-synchronization (T15.3)

At 3839 s elapsed — past the `1h` `--older-than` floor, with the stamp still the **natural** one the bootstrap wrote at 1788215725 and never backdated — the workspace is already a removal candidate at the real floor:

```text
$ "$CAND" reclaim --older-than 1h --dry-run        (from H, epoch 1788219558)
IDLE                SIZE  SIGNAL   WORKSPACE
3d 11h         200.0 MiB  stamp    example-wiki-55582cf55059  (no exclusion object: ...)
...
1h 3m            0.0 MiB  stamp    L-1ee9d1b90500
1h 0m           26.8 MiB  stamp    example-docs-a5e2c780e4eb  (no exclusion object: ...)
97 workspace(s) idle longer than 1h on rexec, 26.8 GiB
dry run: nothing was removed
```

Two things this row settles. The synchronization has genuinely outrun the threshold: `IDLE` `1h 3m` against `--older-than 1h`, from a stamp nothing touched. And the workspace is in the **protected** regime — its row carries no `(no exclusion object: ...)` note, unlike 95 of the other 96 rows (the one exception, `fr029-t10b-e45d00a64855`, is a sibling leg driving a v0.6.0 client).

`SIZE` reads `0.0 MiB` because `reclaim` sizes with `du`, and the worker's ZFS dataset has compressed the zero-filled payload away; the transfer itself is unaffected, as the throughput readings above show.

### Why `--yes` was not run at `1h`, and what was run instead

Of the 97 candidates at the `1h` cutoff, exactly one — `L-1ee9d1b90500` — was created by this session. The other 96 belong to unrelated repositories and to concurrent sessions, including the sibling FR-029 leg's `fr029-t10b-e45d00a64855`. `reclaim` has no per-entry selector, so `--yes` at that cutoff would have removed all 96. Plan §3.4 forbids that, so it was **not** run.

The **T8-era authorized deviation** was applied instead, unchanged in form — see "Authorized deviation (owner decision, recorded verbatim)" in `docs/evidence/rexec-v0.6.0/release-acceptance.md`: this session's own entry is backdated far past every foreign entry and the cutoff is raised to match, so only a session entry is eligible. Here that is `touch -d '30 days ago'` on `$L/last-used` and `--older-than 168h`, with the oldest foreign entry at 3d 11h leaving about 3.5 days of margin.

```text
$ "$CAND" -- sh -c 'stat -c %Y $L/last-used; date +%s'      1788215725 / 1788219606
$ "$CAND" -- touch -d '30 days ago' -- $L/last-used         exit 0
$ "$CAND" -- sh -c 'stat -c %Y $L/last-used; date +%s'      1785627618 / 1788219631
  cutoff for --older-than 168h (now - 604800)               1787614831
$ "$CAND" reclaim --older-than 168h --dry-run               (from H)
IDLE                SIZE  SIGNAL   WORKSPACE
30d 0h           0.0 MiB  stamp    L-1ee9d1b90500
1 workspace(s) idle longer than 168h on rexec, 0.0 MiB
dry run: nothing was removed
```

Exactly one entry, this session's, and no foreign entry — so `--yes` was authorized against this listing.

What the deviation changes and what it does not. It changes **which clock makes the workspace eligible**: the removal attempt below is authorized against a backdated stamp rather than against the naturally aged one. It does not change anything the exclusion proof rests on — the removal attempt is `reclaim`'s ordinary removal, it lands while the same real synchronization is still writing, and what stops it is the exclusion object's exclusive acquisition failing against the span's shared hold. The naturally aged reading above is recorded precisely so the real-floor eligibility is not left resting on the backdate.

### The race: `reclaim --yes` against the live span (T15.3)

```text
$ date +%s                                        1788219653   (sync writing; client processes alive)
$ "$CAND" reclaim --older-than 168h --yes         (from H)
IDLE                SIZE  SIGNAL   WORKSPACE
30d 0h           0.0 MiB  stamp    L-1ee9d1b90500
1 workspace(s) idle longer than 168h on rexec, 0.0 MiB
L-1ee9d1b90500: in use by a run on the worker, kept
reclaimed 0 of 1 workspace(s)
$ echo $?                                         0
$ date +%s                                        1788219669   (sync still writing)
$ "$CAND" -- ls -d $L                             /srv/rexec/workspaces/L-1ee9d1b90500
$ "$CAND" -- du -sh --apparent-size $L/worktree   58G
```

The workspace was selected, the removal was attempted, the attempt was refused by the span's hold, the workspace survived intact, and the command exited `0`. This is EC-022 closed on the live worker: an idle-threshold sweep can no longer delete a mirror out from under a synchronization that has outrun the threshold.

A second attempt, later in the same span, is refused identically:

```text
$ date +%s                                        1788220271   (sync writing, 67 GiB transferred)
$ "$CAND" reclaim --older-than 168h --yes         (from H)
1 workspace(s) idle longer than 168h on rexec, 0.1 MiB
L-1ee9d1b90500: in use by a run on the worker, kept
reclaimed 0 of 1 workspace(s)
$ echo $?                                         0
```

### The synchronization's recorded duration

| Reading | Epoch | UTC |
| --- | --- | --- |
| synchronization start | 1788215719 | 2026-08-31T22:35:19Z |
| invocation end (`EXIT=0`) | 1788221818 | 2026-09-01T00:16:58Z |
| **elapsed** | **6099 s = 1 h 41 m 39 s** | against a `1h` (3600 s) floor |

Both removal attempts above landed strictly inside that span, at 3934 s and 4552 s elapsed, each with the transfer demonstrably still writing.

### Removal after the span (T15.4)

The wrapper refreshes the stamp when the invocation finishes, so the mid-span backdate did not survive the span — `last-used` read `1788221818`, the end epoch itself, which is also independent confirmation that the workspace was in ordinary use until the moment the span closed. Re-aging was therefore required, with the same deviation parameters:

```text
$ "$CAND" -- sh -c 'stat -c %Y $L/last-used; date +%s'      1788221818 / 1788221896
$ "$CAND" -- touch -d '30 days ago' -- $L/last-used         exit 0
$ "$CAND" -- sh -c 'stat -c %Y $L/last-used; date +%s'      1785629910 / 1788221923
$ "$CAND" reclaim --older-than 168h --dry-run               30d 0h  0.1 MiB  stamp  L-1ee9d1b90500  (that entry only)
$ "$CAND" -- ls -1 /srv/rexec/workspaces | wc -l            110
$ "$CAND" reclaim --older-than 168h --yes                   (from H, epoch 1788221961)
IDLE                SIZE  SIGNAL   WORKSPACE
30d 0h           0.1 MiB  stamp    L-1ee9d1b90500
1 workspace(s) idle longer than 168h on rexec, 0.1 MiB
removed rexec:/srv/rexec/workspaces/L-1ee9d1b90500
reclaimed 1 of 1 workspace(s)
$ echo $?                                                   0
$ "$CAND" -- ls -1 /srv/rexec/workspaces | wc -l            109
$ diff before after                                         2d1
                                                            < L-1ee9d1b90500
$ "$CAND" reclaim --older-than 168h --yes                   no workspace on rexec has been idle longer than 168h   (exit 0)
```

**This is the discriminator PV-T15-001 asks for.** The same workspace, the same command, the same cutoff and the same aged stamp: kept twice while the span ran, removed once it had ended. The kept result is therefore attributable to the span and not to the threshold, the stamp, or the workspace's contents. One entry was removed, it is this session's, and the listing is otherwise identical, so no foreign entry was touched.

## PV-T15-002: the execution hold under a dead span holder (T15.5)

The point of this case is that the wrapper's own hold — not the separate span holder, and not the retired `last-used` stamp lease — is what keeps a workspace alive while a requested command runs. The separate holder is therefore genuinely killed, not merely absent.

Fixture: repository `M` (`/var/tmp/fr031-t15/M`), workspace `$M` = `/srv/rexec/workspaces/M-69084dd78de0`, running `"$CAND" -- sh -c 'echo COMMAND_STARTED; sleep 1500; echo COMMAND_FINISHED'`. The command printed `COMMAND_STARTED`, so every reading below is taken inside its lifetime rather than at a guessed instant.

### The kill

The worker-side span holder was located by its own argv (`rexec-exclusion-holder` with `$M` among its operands) and killed by pid, after re-reading `/proc/<pid>/cmdline` and confirming both strings — so no other party's holder could be signalled:

```text
$ "$CAND" -- stat -c '%d %i %h %s %n' $M/.rexec-exclusion
59 4057944 1 33 /srv/rexec/workspaces/M-69084dd78de0/.rexec-exclusion
$ (from H) verify /proc/4159422/cmdline names rexec-exclusion-holder and M-69084dd78de0, then kill -9
killed 4159422
$ "$CAND" -- sh -c '[ -d /proc/4159422 ] && echo "holder ALIVE" || echo "holder GONE"'
holder GONE
$ (from H) count processes whose argv carries "rexec-run-pgid /srv/rexec/workspaces/M-69084dd78de0"
wrapper processes for M: 3
```

The separate holder is dead; the wrapper and its command are alive; the exclusion object is unchanged on inode `4057944`.

### How the concurrent removers were made concurrent

`reclaim` needs no special staging: it is issued from `H` and is a different repository's invocation by construction.

`clean --all` and `clean --cache` do target the invoking repository's own workspace, and rexec's client-side per-checkout lock (`$XDG_CACHE_HOME/rexec/locks/<workspace-id>.lock`, `cmd/rexec/app.go`) would otherwise serialize them behind the running invocation **locally**, before either ever reached the worker — which would prove nothing about worker-side custody. Each concurrent remover was therefore given its own `XDG_CACHE_HOME` (`/var/tmp/fr031-t15/cache2`). Nothing else differs: the same artifact, the same checkout, the same canonical repository root, and therefore the same worker workspace, so the contention that remains is exactly the worker-side arbitration under test. No client was patched and no worker state was staged for it.

### `reclaim` under the dead holder

Aged with the same deviation parameters (`touch -d '30 days ago'` on `$M/last-used`, cutoff `--older-than 168h`), because the wrapper had refreshed the stamp at command start and `reclaim`'s eligibility is the age test:

```text
$ "$CAND" -- sh -c 'stat -c %Y $M/last-used; date +%s'   1788222046 / 1788222227
$ "$CAND" -- touch -d '30 days ago' -- $M/last-used      exit 0
$ "$CAND" -- sh -c 'stat -c %Y $M/last-used; date +%s'   1785630240 / 1788222252
$ "$CAND" reclaim --older-than 168h --dry-run            30d 0h  0.0 MiB  stamp  M-69084dd78de0  (that entry only)
$ "$CAND" reclaim --older-than 168h --yes                (from H, epoch ~1788222270)
1 workspace(s) idle longer than 168h on rexec, 0.0 MiB
M-69084dd78de0: in use by a run on the worker, kept
reclaimed 0 of 1 workspace(s)
$ echo $?                                                0
$ "$CAND" -- stat -c '%d %i %h' $M/.rexec-exclusion       59 4057944 1
```

### `clean --all` under the dead holder — the discriminating half

`clean --all` was never bound by the stamp lease, so it is the case that distinguishes FR-031's object from FR-030's stamp:

```text
$ XDG_CACHE_HOME=... "$CAND" clean --all      (from M, epoch 1788222302)
removing rexec:/srv/rexec/workspaces/M-69084dd78de0
rexec:/srv/rexec/workspaces/M-69084dd78de0 is in use on the worker and was kept; retry when that run has finished
$ echo $?                                     0
$ "$CAND" -- ls -d $M                         /srv/rexec/workspaces/M-69084dd78de0   (WORKSPACE_PRESENT)
$ "$CAND" -- stat -c '%d %i %h' $M/.rexec-exclusion    59 4057944 1
```

### `clean --cache` under the dead holder

```text
$ XDG_CACHE_HOME=... "$CAND" clean --cache    (from M, epoch 1788222328)
removing rexec:/srv/rexec/workspaces/M-69084dd78de0/last-used
removing rexec:/srv/rexec/workspaces/M-69084dd78de0/scratch
$ echo $?                                     0
$ "$CAND" -- ls -1a $M                        .  ..  .rexec-exclusion  worktree
                                              (STAMP_GONE)
$ "$CAND" -- stat -c '%d %i %h %s' $M/.rexec-exclusion    59 4057944 1 33
$ "$CAND" -- sh -c 'flock -n -x $M/.rexec-exclusion -c true; echo $?'    1
$ "$CAND" -- sh -c 'flock -n -s $M/.rexec-exclusion -c true; echo $?'    0
```

The stamp it targets is gone; the exclusion object is untouched on the same inode `4057944` at the same size; and the wrapper's hold survives — an exclusive acquisition fails (`1`) while a shared one succeeds (`0`), which is exactly a live shared hold and not a stale file. The object's token is deliberately not reproduced anywhere in this record (REQ-028).

Removal is still excluded afterwards:

```text
$ XDG_CACHE_HOME=... "$CAND" clean --all      (from M, epoch 1788222380, after clean --cache)
removing rexec:/srv/rexec/workspaces/M-69084dd78de0
rexec:/srv/rexec/workspaces/M-69084dd78de0 is in use on the worker and was kept; retry when that run has finished
$ echo $?                                     0
$ "$CAND" -- ls -d $M                         STILL_PRESENT
$ "$CAND" -- stat -c '%d %i' $M/.rexec-exclusion   59 4057944
```

Three concurrent removers, one dead span holder, one live command: the workspace survives all three, every one of them exits `0`, and the surviving custody is the wrapper's.

### The invocation's own outcome

The command ran to completion and the client classified the loss as pass-through, which is the classification ERR-012 prescribes for a holder lost after the go-ahead was committed:

```text
COMMAND_STARTED
COMMAND_FINISHED
level=WARN msg="the workspace exclusion span ended before the invocation finished" cause="the holder exited 23: ... transport-after-start (remote command completion is unknown): ssh exited 255" command_status=0 pull_requested=false
rexec: the workspace exclusion span ended before this invocation finished (...); the requested command was left to finish and exited 0
EXIT=0
```

## T15.6 aged-stamp smoke test

No separate aged-stamp case was run, because every `reclaim` case above already carries an aged stamp as part of the recorded deviation, and a further one would add nothing. Stated plainly for the record: **an aged stamp is never what PV-T15-001 rests on.** PV-T15-001 rests on the real 6099-second synchronization, on the two removal attempts made while it was demonstrably still writing, and on the same workspace being removed by the same command once the span had ended. The backdating decides only _eligibility_, and only because the alternative — `--yes` at the `1h` cutoff — would have destroyed 96 foreign workspaces.

## Live-state footprint

Every entry this task created was removed by this task, and nothing else on the worker was created, mutated, or removed:

| Entry | Created by | Removed by |
| --- | --- | --- |
| `L-1ee9d1b90500` | the PV-T15-001 synchronization | `"$CAND" reclaim --older-than 168h --yes` (one entry listed, this one) |
| `M-69084dd78de0` | the PV-T15-002 command | `"$CAND" clean --all` from `M`, after its command finished |
| `H-0aeffe9ca22f` | the helper repository | `"$CAND" clean --all` from `H`, last |
| `probe-27141a9b20c5`, `Z-1dd90c7609d4` | throughput calibration | `"$CAND" clean --all`, before the acceptance run |

```text
$ (final listing, from H, before H's own removal)
session entries remaining:  H-0aeffe9ca22f      (L-, M-, probe-, Z-: none)
$ "$CAND" clean --all       removing rexec:/srv/rexec/workspaces/H-0aeffe9ca22f   (exit 0)
```

The only hand-made worker-side mutations were `touch -d '30 days ago'` on this session's own `last-used` stamps and the `kill -9` of this session's own span holder, verified by `/proc/<pid>/cmdline` before it was sent.

No foreign entry was ever selected for removal: every `--yes` in this record ran against a listing containing exactly one workspace, always one this session created. The known leftover fresh-stamp reference `git-context-04aa465784ca` appeared only in the `1h` **dry run**, was never selected by any `--yes` cutoff used here, and is present and untouched in the final listing.

Local fixtures under `/tmp/fr031-t15/` and `/var/tmp/fr031-t15/` are this session's own; the 88 GiB payload was deleted after the run.

## Result

| Proof | Verdict |
| --- | --- |
| PV-T15-001 | **holds** — a real 6099 s synchronization (> the `1h` floor) was reported `in use by a run on the worker, kept` by `reclaim --yes` at exit `0`, twice, mid-span; the same workspace was removed by the same command once the span had ended and the stamp had aged; the artifact path, SHA256 and `--version` are recorded above |
| PV-T15-002 | **holds** — with the separate holder killed mid-command, `reclaim` and `clean --all` both contended, kept the workspace and exited `0`, while `clean --cache` left the exclusion object on inode `4057944` and the wrapper's hold intact (exclusive probe `1`, shared probe `0`) with the stamp gone and removal still excluded afterwards |
| REQ-030 (live half) | **holds** — every case was driven by `dist/rexec-v0.6.0-linux-amd64` by absolute path at the SHA256 recorded in EV-007; the `darwin/arm64` artifact was never executed |

## Deviations from the plan text

One, recorded in full above: wherever T15.3 and T15.4 say `--older-than 1h`, this run substitutes a `touch -d '30 days ago'` backdate of **this session's own stamp** plus `--older-than 168h`, the same substitution the owner authorized for T8 and T10 (`release-acceptance.md`, "Authorized deviation"; `released-client-interop.md`). The reason is recorded with its evidence: the `1h` cutoff selected 97 candidates of which 96 were foreign, and `reclaim` has no per-entry selector, so `--yes` there is forbidden by plan §3.4. The naturally aged `1h` dry run is recorded so the real-floor eligibility of the running synchronization does not rest on the backdate, and the synchronization itself was not shortened, substituted, or simulated.

## Gates

| Command | Outcome |
| --- | --- |
| `npx prettier --check -- docs/evidence/rexec-v0.6.0/fr031-live-acceptance.md` | pass |
| `npx markdownlint-cli2 --no-globs :docs/evidence/rexec-v0.6.0/fr031-live-acceptance.md` | pass |
