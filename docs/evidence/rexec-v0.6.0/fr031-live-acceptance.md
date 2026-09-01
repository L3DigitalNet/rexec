# FR-031 live acceptance on the reference worker

Plan task T15 of `docs/plans/2026-08-31-rexec-v0-6-0-fr031.md`; evidence EV-002; proofs PV-T15-001 and PV-T15-002; requirements REQ-027 and REQ-030; GitHub issue #17.

This record is the live half of #17: it proves on the real worker that a synchronization which outruns the `reclaim` idle threshold is excluded from removal for as long as it runs, and that the command wrapper's own hold — not the retired stamp lease and not the separate span holder — is what keeps a workspace alive while a requested command executes.

## Status of this record

The whole protocol was first executed on 2026-08-31 and passed both proofs, but it drove a **superseded** binary (SHA256 `8d51f9a6…`) built ten source commits before the shipping bytes, after which the custody scripts and the wrapper paths changed (guarded command-exec opens, wrapper post-lock revalidation, span-loss observation). That execution is retained in full in the appendix as history. It is **not** the acceptance of the release candidate.

The rerun recorded in the body below was executed on 2026-09-01 against the final release candidate `dist/rexec-v0.6.0-linux-amd64`, SHA256 `8c671aef83facb2d84d5fc22388b3c78f6001917c6dc7685ceadd4ab127f260a`, in two legs: PV-T15-002 and a first, aborted PV-T15-001 attempt in one session, then PV-T15-001 itself in a second session that launched its span detached. Both proofs now stand on the candidate:

| Proof | State against the final candidate `8c671aef…` |
| --- | --- |
| PV-T15-002 | **re-proven** on the candidate; readings below |
| PV-T15-001 | **re-proven** on the candidate: a real 4477 s (1 h 14 m 37 s) synchronization span, eligible at the natural `1h` floor mid-transfer with no `(no exclusion object: …)` note, refused two mid-span `reclaim --older-than 168h --yes` attempts (`reclaimed 0 of 1`, exit `0`) while the transfer was still writing, and was removed by the same command once the span had ended (`reclaimed 1 of 1`, exit `0`). The first attempt at this rerun, killed by its own session's process supervisor, is retained below as history |

Live-state discipline followed throughout (plan §3.4): every entry this task created, mutated, or removed was created by this session, and no `--yes` removal was authorized against a listing containing a foreign entry.

## Candidate identity (T15.1)

Every live command in this rerun was issued by the final release artifact, invoked by its absolute path. No case was driven by `go run`, by `bin/rexec`, or by an installed client.

| Item | Value |
| --- | --- |
| Artifact | `/home/dev/projects/remote-execution/dist/rexec-v0.6.0-linux-amd64` |
| SHA256 (re-verified against EV-007 before the first case) | `8c671aef83facb2d84d5fc22388b3c78f6001917c6dc7685ceadd4ab127f260a` |
| `--version` | `rexec v0.6.0` |

```text
$ sha256sum /home/dev/projects/remote-execution/dist/rexec-v0.6.0-linux-amd64
8c671aef83facb2d84d5fc22388b3c78f6001917c6dc7685ceadd4ab127f260a  .../dist/rexec-v0.6.0-linux-amd64
$ "$CAND" --version
rexec v0.6.0
```

The `darwin/arm64` artifact recorded in EV-007 was **never executed**, here or anywhere: this record contains no case that runs it, per NFR-005 and DEV-002 as applied.

Worker reachability, from the scratch helper repository `H` (`/tmp/fr031-t15-rerun/H`, `[sync] git_context` absent), epoch 1788223891:

```text
$ "$CAND" doctor
[ok] worker rexec reachable
[ok] worker baseline compatible (baseline worker-baseline-v1, store store-v1, mise 2026.8.3, platform linux-x86_64)
[ok] worker roots reported (workspaces /srv/rexec/workspaces, ...)
[ok] storage on the worker tool volume: 100.0 GiB total, 49.7 GiB free (shared mutation requires 5.0 GiB free)
[ok] worker storage by owner: workspaces 23.2 GiB, tools 632.5 MiB, receipts 0.1 MiB, caches 678.8 MiB, residue 0.0 MiB
[ok] remote git metadata is absent: only the synchronized working tree is present on rexec, ...
ready
```

So `$WS` = `/srv/rexec/workspaces`.

## Scratch fixtures

All created by this session and all removed by it (see "Live-state footprint"):

| Fixture | Path | Role |
| --- | --- | --- |
| `H` | `/tmp/fr031-t15-rerun/H` | helper repository; every worker-side reading and every stamp backdating is issued from here |
| `probe` | `/var/tmp/fr031-t15-rerun/probe` | throughput calibration only; its payload was removed before the acceptance span began |
| `L` | `/var/tmp/fr031-t15-rerun/L` | the long-synchronization repository of the aborted PV-T15-001 attempt |
| `M` | `/var/tmp/fr031-t15-rerun/M` | the execution-hold repository of PV-T15-002 |

Second leg (the detached PV-T15-001 span), same discipline:

| Fixture | Path | Role |
| --- | --- | --- |
| `H2` | `/tmp/fr031-t15-span/H` | helper repository; every worker-side reading and the stamp backdating are issued from here |
| `L2` | `/var/tmp/fr031-t15-span/L` | the long-synchronization repository of the completed PV-T15-001 span |

The second leg ran no calibration probe: it reused the first leg's measured end-to-end throughput to size the payload, so `H2` and `L2` are the only workspaces it created.

## PV-T15-002: the execution hold under a dead span holder (T15.5)

The point of this case is that the wrapper's own hold — not the separate span holder, and not the retired `last-used` stamp lease — is what keeps a workspace alive while a requested command runs. The separate holder is therefore genuinely killed, not merely absent.

Fixture: repository `M` (`/var/tmp/fr031-t15-rerun/M`), workspace `$M` = `/srv/rexec/workspaces/M-865d04a04641`, running `"$CAND" -- sh -c 'echo COMMAND_STARTED; sleep 1500; echo COMMAND_FINISHED'` (invocation start epoch 1788224294). The command printed `COMMAND_STARTED`, so every reading below is taken inside its lifetime rather than at a guessed instant. This case ran concurrently with the PV-T15-001 span, which is a different repository and therefore a different workspace; rexec serializes per repository, so neither invocation waited on the other.

### The kill

The worker-side span holder was located by its own argv and killed by pid, after re-reading `/proc/<pid>/cmdline` and confirming it names `rexec-exclusion-holder` **and** `M-865d04a04641` **and** does not name `rexec-run-pgid` — so neither another party's holder nor this invocation's own wrapper could be signalled:

```text
$ (from H) classify every worker process whose argv names M-865d04a04641
1825346 holder=yes runpgid=no     <- the separate span holder
1831328 holder=no  runpgid=yes    <- wrapper (rexec-run-pgid ... rexec-run-hold)
1831329 holder=no  runpgid=yes    <- wrapper process group leader (rexec-group)
$ "$CAND" -- stat -c '%d %i %h %s %n' $M/.rexec-exclusion
59 4362366 1 33 /srv/rexec/workspaces/M-865d04a04641/.rexec-exclusion
$ (from H, epoch 1788224424) argv re-read and matched, then kill -9
killed 1825346
holder GONE
wrapper processes for M: 3
$ "$CAND" -- stat -c '%d %i %h %s' $M/.rexec-exclusion    59 4362366 1 33
```

The separate holder is dead; the wrapper and its command are alive; the exclusion object is unchanged on inode `4362366`.

### How the concurrent removers were made concurrent

`reclaim` needs no special staging: it is issued from `H` and is a different repository's invocation by construction.

`clean --all` and `clean --cache` do target the invoking repository's own workspace, and rexec's client-side per-checkout lock (`$XDG_CACHE_HOME/rexec/locks/<workspace-id>.lock`, `cmd/rexec/app.go`) would otherwise serialize them behind the running invocation **locally**, before either ever reached the worker — which would prove nothing about worker-side custody. Each concurrent remover was therefore given its own `XDG_CACHE_HOME` (`/var/tmp/fr031-t15-rerun/cache2`). Nothing else differs: the same artifact, the same checkout, the same canonical repository root, and therefore the same worker workspace, so the contention that remains is exactly the worker-side arbitration under test. No client was patched and no worker state was staged for it.

### `reclaim` under the dead holder

Aged with the same deviation parameters (`touch -d '30 days ago'` on `$M/last-used`, cutoff `--older-than 168h`), because the wrapper had refreshed the stamp at command start and `reclaim`'s eligibility is the age test:

```text
$ "$CAND" -- sh -c 'stat -c %Y $M/last-used; date +%s'   1788224300 / 1788224445
$ "$CAND" -- touch -d '30 days ago' -- $M/last-used      exit 0
$ "$CAND" -- sh -c 'stat -c %Y $M/last-used; date +%s'   1785632458 / 1788224470
$ "$CAND" reclaim --older-than 168h --dry-run            (from H)
IDLE                SIZE  SIGNAL   WORKSPACE
30d 0h           0.0 MiB  stamp    M-865d04a04641
1 workspace(s) idle longer than 168h on rexec, 0.0 MiB
dry run: nothing was removed
$ "$CAND" reclaim --older-than 168h --yes                (from H, epoch 1788224489)
IDLE                SIZE  SIGNAL   WORKSPACE
30d 0h           0.0 MiB  stamp    M-865d04a04641
1 workspace(s) idle longer than 168h on rexec, 0.0 MiB
M-865d04a04641: in use by a run on the worker, kept
reclaimed 0 of 1 workspace(s)
$ echo $?                                                0
$ "$CAND" -- stat -c '%d %i %h' $M/.rexec-exclusion       59 4362366 1
```

The dry run listed exactly one entry, this session's, so `--yes` was authorized against it under plan §3.4.

### `clean --all` under the dead holder — the discriminating half

`clean --all` was never bound by the stamp lease, so it is the case that distinguishes FR-031's object from FR-030's stamp:

```text
$ XDG_CACHE_HOME=... "$CAND" clean --all      (from M, epoch 1788224521)
removing rexec:/srv/rexec/workspaces/M-865d04a04641
rexec:/srv/rexec/workspaces/M-865d04a04641 is in use on the worker and was kept; retry when that run has finished
$ echo $?                                     0
$ "$CAND" -- ls -d $M                         /srv/rexec/workspaces/M-865d04a04641   (WORKSPACE_PRESENT)
$ "$CAND" -- stat -c '%d %i %h %s' $M/.rexec-exclusion    59 4362366 1 33
```

### `clean --cache` under the dead holder

```text
$ XDG_CACHE_HOME=... "$CAND" clean --cache    (from M, epoch 1788224542)
removing rexec:/srv/rexec/workspaces/M-865d04a04641/last-used
removing rexec:/srv/rexec/workspaces/M-865d04a04641/scratch
$ echo $?                                     0
$ "$CAND" -- ls -1a $M                        .  ..  .rexec-exclusion  worktree
                                              (STAMP_GONE)
$ "$CAND" -- stat -c '%d %i %h %s' $M/.rexec-exclusion    59 4362366 1 33
$ "$CAND" -- sh -c 'flock -n -x $M/.rexec-exclusion -c true; echo $?'    1
$ "$CAND" -- sh -c 'flock -n -s $M/.rexec-exclusion -c true; echo $?'    0
```

The stamp it targets is gone; the exclusion object is untouched on the same inode `4362366` at the same size; and the wrapper's hold survives — an exclusive acquisition fails (`1`) while a shared one succeeds (`0`), which is exactly a live shared hold and not a stale file. The object's token is deliberately not reproduced anywhere in this record (REQ-028).

Removal is still excluded afterwards:

```text
$ XDG_CACHE_HOME=... "$CAND" clean --all      (from M, epoch 1788224568, after clean --cache)
removing rexec:/srv/rexec/workspaces/M-865d04a04641
rexec:/srv/rexec/workspaces/M-865d04a04641 is in use on the worker and was kept; retry when that run has finished
$ echo $?                                     0
$ "$CAND" -- ls -d $M                         STILL_PRESENT
$ "$CAND" -- stat -c '%d %i' $M/.rexec-exclusion   59 4362366
```

Three concurrent removers, one dead span holder, one live command: the workspace survives all three, every one of them exits `0`, and the surviving custody is the wrapper's.

### The invocation's own outcome

The command ran to completion and the client classified the loss as pass-through, which is the classification ERR-012 prescribes for a holder lost after the go-ahead was committed:

```text
COMMAND_STARTED
COMMAND_FINISHED
level=WARN msg="the workspace exclusion span ended before the invocation finished" cause="the holder exited 23: remote: session on rexec: transport-after-start (remote command completion is unknown): ssh exited 255" command_status=0 pull_requested=false
rexec: the workspace exclusion span ended before this invocation finished (the holder exited 23: ...); the requested command was left to finish and exited 0
M_EXIT=0    M_END=1788225806    (M_START=1788224294)
```

## PV-T15-001: a real synchronization that outruns the idle threshold (T15.2 - T15.4)

Executed in a second session on 2026-09-01 with the same candidate, after the first attempt below was killed. The only method change is the one that attempt asked for: the client was launched **detached** (`setsid nohup … >span.log 2>&1 </dev/null &`, from `L2`), so its lifetime is bounded by the transfer and not by the launching session's task supervisor, and every reading below is a short foreground command issued from `H2` while the detached client ran. The client's own session id differed from the launching shell's, confirmed at launch (`ps -o pid,pgid,sid`: pid 313920, pgid 313916, sid 313916).

### How the slow synchronization was produced (second leg)

`L2` carried a 66 GiB working-tree payload of 66 zero-filled 1 GiB files, produced with `dd if=/dev/zero`. As in the first leg the slowness is entirely the **volume of data transferred** by an unpatched client over an ordinary `rexec` synchronization, and zero-filled content is chosen so the worker's ZFS dataset compresses the payload away rather than filling a volume with 49.7 GiB free — the wire cost is unchanged, because rexec's rsync flags carry no `-z` (`internal/sync/args.go`). No separate calibration probe was run: the payload was sized from the first leg's measured 14.3 MiB/s to land in the 70-90 minute band, and the run then held 15.1 MiB/s end to end (66 GiB in 4477 s), which is the same figure to within the first leg's own spread.

### The span (T15.2)

One ordinary invocation, `"$CAND" -- true`, from `L2`. The command is trivial on purpose: the whole span under test is the synchronization that precedes it.

| Reading | Epoch | UTC |
| --- | --- | --- |
| synchronization start (client launched) | 1788228567 | 2026-09-01T02:09:27Z |
| exclusion object created | 1788228571 | 2026-09-01T02:09:31Z |
| `last-used` written by the bootstrap | 1788228573 | 2026-09-01T02:09:33Z |
| invocation end, exit `0` | 1788233044 | 2026-09-01T03:24:04Z |
| **elapsed** | **4477 s = 1 h 14 m 37 s** | against a `1h` (3600 s) floor |

Worker workspace `$L` = `/srv/rexec/workspaces/L-19b75db0e26f`, carrying `.rexec-exclusion` (33 bytes, inode `4366326`) and `last-used` from the first seconds of the span. The client wrote nothing to `span.log`; `span.exit` recorded `0`. Progress readings, taken from `H2` while the transfer was writing, show a genuine steady transfer rather than a stalled one:

```text
t = 44 s      533M   /srv/rexec/workspaces/L-19b75db0e26f/worktree   (apparent size)
t = 639 s     9.4G
t = 1861 s    28G
t = 2419 s    36G
t = 3032 s    45G
t = 3571 s    53G
t = 3636 s    54G     <- immediately before the natural 1h dry run
t = 3675 s    55G     <- immediately after it
t = 3742 s    56G     <- first mid-span reclaim --yes
t = 4061 s    61G     <- second mid-span reclaim --yes
t = 4477 s    67G     <- final, invocation exit 0
```

### Eligibility at the real `1h` floor, mid-synchronization (T15.3)

At 3636 s elapsed — past the `1h` `--older-than` floor, with the stamp still the **natural** one the bootstrap wrote at 1788228573 and never backdated — the workspace is already a removal candidate at the real floor, and its row carries **no** `(no exclusion object: …)` note:

```text
$ "$CAND" -- sh -c 'du -sh --apparent-size $L/worktree'   54G          (epoch 1788232203)
$ "$CAND" reclaim --older-than 1h --dry-run               (from H2, epoch 1788232203-1788232229, exit 0)
IDLE                SIZE  SIGNAL   WORKSPACE
3d 14h         200.0 MiB  stamp    example-wiki-55582cf55059  (no exclusion object: ...)
...
1h 0m            0.0 MiB  stamp    L-19b75db0e26f
109 workspace(s) idle longer than 1h on rexec, 27.8 GiB
dry run: nothing was removed
$ "$CAND" -- sh -c 'du -sh --apparent-size $L/worktree'   55G          (epoch 1788232242)
```

Of the 109 rows, 107 carry the `(no exclusion object: …)` note; the two that do not are `L-19b75db0e26f` and the sibling FR-029 leg's `fr029-t10b-e45d00a64855`, which is likewise driving a v0.6.0 client. So the workspace is in the **protected** regime, at the real floor, from a stamp nothing touched — and the payload grew from 54G to 55G across the reading, so the span was demonstrably still writing when it was taken. `SIZE` reads `0.0 MiB` because `reclaim` sizes with `du` and the worker's ZFS dataset has compressed the zero-filled payload away.

### Why `--yes` was not run at `1h`, and what was run instead

Of the 109 candidates at the `1h` cutoff, exactly one — `L-19b75db0e26f` — was created by this session; `reclaim` has no per-entry selector, so `--yes` there would have removed 108 foreign entries, which plan §3.4 forbids. The T8-era authorized deviation was applied instead, unchanged in form: backdate **this session's own stamp** far past every foreign entry and raise the cutoff to match.

```text
$ "$CAND" -- sh -c 'stat -c %Y $L/last-used; date +%s'    1788228573 / 1788232265
$ "$CAND" -- touch -d '30 days ago' -- $L/last-used       exit 0
$ "$CAND" -- sh -c 'stat -c %Y $L/last-used; date +%s'    1785640277 / 1788232289
$ "$CAND" reclaim --older-than 168h --dry-run             (from H2, exit 0)
IDLE                SIZE  SIGNAL   WORKSPACE
30d 0h           0.0 MiB  stamp    L-19b75db0e26f
1 workspace(s) idle longer than 168h on rexec, 0.0 MiB
dry run: nothing was removed
```

Exactly one entry, this session's, so `--yes` was authorized against this listing. The deviation changes only **which clock makes the workspace eligible**; what refuses the removal below is still the exclusion object's exclusive acquisition failing against the live span's shared hold, and the naturally aged reading above is recorded precisely so the real-floor eligibility does not rest on the backdate.

### The race: two `reclaim --yes` attempts against the live span (T15.3)

```text
$ epoch 1788232309  (t = 3742 s; 2 client processes alive; worktree 56G)
$ "$CAND" reclaim --older-than 168h --yes         (from H2)
IDLE                SIZE  SIGNAL   WORKSPACE
30d 0h           0.0 MiB  stamp    L-19b75db0e26f
1 workspace(s) idle longer than 168h on rexec, 0.0 MiB
L-19b75db0e26f: in use by a run on the worker, kept
reclaimed 0 of 1 workspace(s)
$ echo $?                                         0
$ epoch 1788232337  (2 client processes still alive)
$ "$CAND" -- sh -c 'ls -d $L; stat -c "%d %i %h %s" $L/.rexec-exclusion'
                                                  /srv/rexec/workspaces/L-19b75db0e26f
                                                  59 4366326 1 33

$ epoch 1788232628  (t = 4061 s; worktree 61G; stamp still the backdated 1785640277)
$ "$CAND" reclaim --older-than 168h --dry-run     30d 0h  0.0 MiB  stamp  L-19b75db0e26f   (that entry only)
$ "$CAND" reclaim --older-than 168h --yes         (from H2)
L-19b75db0e26f: in use by a run on the worker, kept
reclaimed 0 of 1 workspace(s)
$ echo $?                                         0
$ epoch 1788232670  (2 client processes still alive; worktree 61G)
$ "$CAND" -- sh -c 'stat -c "%d %i %h %s" $L/.rexec-exclusion'    59 4366326 1 33
```

Both attempts landed strictly inside the span, at 3742 s and 4061 s of a 4477 s synchronization, with the payload growing from 56G to 61G between them and the invocation going on to exit `0` afterwards — so each was refused while the transfer was verifiably still writing, not against a finished one. The workspace was selected, the removal was attempted, the attempt was refused by the span's hold, the workspace survived on the same exclusion inode, and the command exited `0`. This is EC-022 closed on the live worker with the shipping bytes: an idle-threshold sweep can no longer delete a mirror out from under a synchronization that has outrun the threshold.

### Removal after the span (T15.4)

The wrapper refreshes the stamp when the invocation finishes, so the mid-span backdate did not survive the span — `last-used` read `1788233044`, the end epoch itself, which independently confirms the workspace was in ordinary use until the moment the span closed. Re-aging was therefore required, with the same deviation parameters:

```text
$ "$CAND" -- sh -c 'stat -c %Y $L/last-used; date +%s'    1788233044 / 1788233066
$ "$CAND" -- sh -c 'du -sh --apparent-size $L/worktree'   67G     (the whole payload arrived)
$ "$CAND" -- touch -d '30 days ago' -- $L/last-used       exit 0
$ "$CAND" -- sh -c 'stat -c %Y $L/last-used; date +%s'    1785641078 / 1788233090
$ "$CAND" reclaim --older-than 168h --dry-run             30d 0h  0.1 MiB  stamp  L-19b75db0e26f   (that entry only)
$ "$CAND" -- sh -c 'ls -1 /srv/rexec/workspaces | wc -l'  110
$ "$CAND" reclaim --older-than 168h --yes                 (from H2, epoch 1788233122)
IDLE                SIZE  SIGNAL   WORKSPACE
30d 0h           0.1 MiB  stamp    L-19b75db0e26f
1 workspace(s) idle longer than 168h on rexec, 0.1 MiB
removed rexec:/srv/rexec/workspaces/L-19b75db0e26f
reclaimed 1 of 1 workspace(s)
$ echo $?                                                 0
$ "$CAND" -- sh -c 'ls -1 /srv/rexec/workspaces | wc -l'  109
$ diff before after                                       2d1
                                                          < L-19b75db0e26f
$ "$CAND" reclaim --older-than 168h --yes                 no workspace on rexec has been idle longer than 168h   (exit 0)
```

**This is the discriminator PV-T15-001 asks for**, now on the candidate: the same workspace, the same command, the same cutoff and the same aged stamp — kept twice while the span ran, removed once it had ended, and a no-op on the immediate repeat. The kept result is therefore attributable to the span and not to the threshold, the stamp, or the workspace's contents. One entry was removed, it is this session's, and the listing is otherwise identical, so no foreign entry was touched.

### First attempt at this rerun (history): the span was killed by its own session

This subsection records an incomplete case. It is kept because the next run needs its readings and its cause, and because an evidence file that quietly omitted a failed attempt would misrepresent what the candidate has been put through.

**Nothing here is a defect of the candidate.** The synchronization was destroyed by the executing agent session's own background-process supervisor, which reaped the client after roughly an hour; rexec reported the interruption correctly and left no residue that the ordinary `reclaim` path could not clear.

#### How the slow synchronization was produced

`L` carried a 63 GiB working-tree payload of zero-filled 1 GiB files. The slowness is entirely the **volume of data transferred**: the client is unpatched, the transfer is an ordinary `rexec` synchronization, and the elapsed time is wall-clock time the executor waits out. Calibration immediately before the run, with this candidate, moved a 4 GiB zero-filled payload in 286 s — 14.3 MiB/s, consistent with the 14.6-14.8 MiB/s the first execution measured — so 63 GiB was sized to overrun the `1h` floor by roughly 10 minutes.

Zero-filled content was chosen deliberately over random content, and the choice changes nothing the proof depends on. rexec's rsync mode flags carry no `-z` (`internal/sync/args.go`: `-rlptD --delete --delete-delay`), so every byte crosses the wire uncompressed and costs full wire time either way. What zero-filled content avoids is worker **storage** cost: the worker's ZFS dataset compresses it away, so the transfer does not consume 63 GiB of a volume with 49.7 GiB free and does not endanger the concurrent legs' workspaces.

#### What the attempt did establish

One ordinary invocation, `"$CAND" -- true`, from `L` (start epoch 1788224237). Worker workspace `$L` = `/srv/rexec/workspaces/L-3263f3428d7d`, carrying `.rexec-exclusion` (33 bytes, mtime 1788224242) and `last-used` (1788224243) from the first seconds of the span. The transfer was genuine and steady:

```text
t = 45 s      543M    /srv/rexec/workspaces/L-3263f3428d7d/worktree   (apparent size)
t = 346 s     5.0G
t = 1626 s    24G
t = 2563 s    38G
t = 3187 s    47G
t = 3499 s    52G
t = 3856 s    53G      <- growth had already stopped: the client was gone
```

At 3799 s elapsed the natural `1h` dry run was taken — the stamp still the one the bootstrap wrote at 1788224243, never backdated — and the workspace reads as a candidate at the real floor while carrying **no** `(no exclusion object: ...)` note, unlike the overwhelming majority of the 110 rows:

```text
$ "$CAND" reclaim --older-than 1h --dry-run        (from H, epoch 1788228036)
IDLE                SIZE  SIGNAL   WORKSPACE
3d 13h         200.0 MiB  stamp    example-wiki-55582cf55059  (no exclusion object: ...)
...
1h 3m            0.0 MiB  stamp    L-3263f3428d7d
110 workspace(s) idle longer than 1h on rexec, 27.8 GiB
dry run: nothing was removed
```

That row is recorded for completeness only. **It does not carry the proof**: by 1788228036 the transfer had already stopped growing, so the reading cannot be claimed as mid-span. `SIZE` reads `0.0 MiB` because `reclaim` sizes with `du` and the worker's ZFS dataset has compressed the zero-filled payload away.

#### The abort

```text
$ (client stderr, captured by the session's background task)
[killed]
rsync error: unexplained error (code 255) at rsync.c(874) [sender=3.5.0-g41cb6b71]
level=ERROR msg="invocation failed" phase=sync failure_kind=client-failure error="interrupted during sync: context canceled"
rexec: interrupted during sync: context canceled
```

The kill came from the harness that owned the client process, not from rexec, not from the worker, and not from any concurrent leg: the session's background-task supervisor reaped the task at roughly one hour of runtime. Afterwards the worker held the workspace with a stale `.rexec-exclusion` file and **no** live holder — the only worker processes still naming `L-3263f3428d7d` were the probe invocations that were asking the question, identified by argv.

Consequence for the proof at the time: the two mid-span `reclaim --older-than 168h --yes` attempts, and the post-span removal that discriminates them, were never issued in this attempt. They were issued in the second leg recorded above, which is what closes PV-T15-001 on `8c671aef…`.

**Method fix, applied by the second leg.** Do not hold a >1h `rexec` invocation in an agent background task. Detach it from the session's process supervisor (`setsid nohup … >log 2>&1 </dev/null &`) and poll the log with short foreground calls, so the span's lifetime is not bounded by the harness's task lifetime. That is exactly what the second leg did, and its span ran 4477 s to a clean exit `0`.

## Live-state footprint

Every entry this task created was removed by this task, and nothing else on the worker was created, mutated, or removed:

| Entry | Created by | Removed by |
| --- | --- | --- |
| `M-865d04a04641` | the PV-T15-002 command | `"$CAND" clean --all` from `M` (epoch 1788225822), after its command finished |
| `L-3263f3428d7d` | the aborted PV-T15-001 synchronization | `"$CAND" reclaim --older-than 168h --yes` (epoch 1788228221; one entry listed, this one) |
| `probe-17fe70d74bd9` | throughput calibration | `"$CAND" clean --all` from `probe` |
| `H-64ec41c91418` | the helper repository | `"$CAND" clean --all` from `H`, last |

```text
$ "$CAND" -- sh -c 'ls -1 /srv/rexec/workspaces | wc -l'    111   (before the L removal)
$ "$CAND" reclaim --older-than 168h --yes                   removed rexec:/srv/rexec/workspaces/L-3263f3428d7d
                                                            reclaimed 1 of 1 workspace(s)   (exit 0)
$ "$CAND" -- sh -c 'ls -1 /srv/rexec/workspaces | wc -l'    110
$ (final, over plain ssh so that no new workspace is created)
  session entries matching ^(L-|M-|probe-|H-):             none
  /srv/rexec/workspaces entries:                           108
  /srv/rexec/workspaces/git-context-04aa465784ca:          present, untouched
```

The only hand-made worker-side mutations were `touch -d '30 days ago'` on this session's own `last-used` stamps and the `kill -9` of this session's own span holder for `M`, verified by `/proc/<pid>/cmdline` before it was sent.

No foreign entry was ever selected for removal: every `--yes` in this rerun ran against a listing containing exactly one workspace, always one this session created. The known leftover fresh-stamp reference `git-context-04aa465784ca` appeared only in the `1h` **dry run**, was never selected by any `--yes` cutoff used here, and is present and untouched in the final listing. The concurrent FR-029 leg's workspaces likewise appeared only as foreign rows in that dry run and were never selected.

Local fixtures under `/tmp/fr031-t15-rerun/` and `/var/tmp/fr031-t15-rerun/` are this session's own; the 63 GiB payload was deleted after the run, leaving 328 KiB under `/var/tmp/fr031-t15-rerun` and 264 KiB under `/tmp/fr031-t15-rerun`.

The second leg closed out the same way. It created exactly two worker entries and removed both:

| Entry | Created by | Removed by |
| --- | --- | --- |
| `L-19b75db0e26f` | the 4477 s PV-T15-001 synchronization | `"$CAND" reclaim --older-than 168h --yes` (epoch 1788233122; one entry listed, this one) |
| `H2-44ee52a85426` (listed as `H-44ee52a85426`) | the helper repository | `"$CAND" clean --all` from `H2`, last |

```text
$ (final, over plain ssh so that no new workspace is created)
  session entries matching ^(L-|M-|probe-|H-):             none
  /srv/rexec/workspaces entries:                           108
  /srv/rexec/workspaces/git-context-04aa465784ca:          present, mtime 1788205945 — older than this
                                                           leg's first command (1788228519), so untouched
```

Its only hand-made worker-side mutations were the two `touch -d '30 days ago'` backdates of its own `L-19b75db0e26f` stamp; it killed no process. Both of its `--yes` removals ran against a listing containing exactly one entry, its own, and the 108-entry final listing matches the first leg's. Local fixtures under `/tmp/fr031-t15-span/` and `/var/tmp/fr031-t15-span/` are this leg's own; the 66 GiB payload was deleted after the run, leaving 176 KiB under `/var/tmp/fr031-t15-span` and 196 KiB under `/tmp/fr031-t15-span`.

## Result

| Proof | Verdict against `8c671aef…` |
| --- | --- |
| PV-T15-002 | **holds** — with the separate holder killed mid-command, `reclaim` and `clean --all` both contended, kept the workspace and exited `0`, while `clean --cache` left the exclusion object on inode `4362366` and the wrapper's hold intact (exclusive probe `1`, shared probe `0`) with the stamp gone and removal still excluded afterwards; the invocation finished `0` with the pass-through classification |
| PV-T15-001 | **holds** — a 4477 s synchronization (start 1788228567, end 1788233044, exit `0`) was a candidate at the natural `1h` floor mid-transfer with no `(no exclusion object: …)` note, refused `reclaim --older-than 168h --yes` twice at 3742 s and 4061 s with the payload growing 56G to 61G between them (`in use by a run on the worker, kept`, `reclaimed 0 of 1`, exit `0`), and was removed by the same command after the span (`reclaimed 1 of 1`, exit `0`, root count 110 to 109, one-line diff), with an immediate repeat a no-op |
| REQ-030 (live half) | **holds** — every case in both legs of this rerun was driven by `dist/rexec-v0.6.0-linux-amd64` by absolute path at the SHA256 recorded in EV-007; the `darwin/arm64` artifact was never executed |

## Deviations from the plan text

One, the same one the appendix records: wherever T15.3 and T15.4 say `--older-than 1h`, this run substitutes a `touch -d '30 days ago'` backdate of **this session's own stamp** plus `--older-than 168h`, the substitution the owner authorized for T8 and T10 (`release-acceptance.md`, "Authorized deviation"; `released-client-interop.md`). The reason is unchanged: the `1h` cutoff selected 110 candidates in the first leg and 109 in the second, of which all but this session's own were foreign, and `reclaim` has no per-entry selector, so `--yes` there is forbidden by plan §3.4.

## Gates

| Command | Outcome |
| --- | --- |
| `npx prettier --check -- docs/evidence/rexec-v0.6.0/fr031-live-acceptance.md` | pass |
| `npx markdownlint-cli2 --no-globs :docs/evidence/rexec-v0.6.0/fr031-live-acceptance.md` | pass |

## Appendix: superseded first execution (candidate `8d51f9a6…`, 2026-08-31)

Retained verbatim apart from heading depth. Both proofs passed here, against a binary built ten source commits before the release candidate; the custody scripts and wrapper paths changed afterwards, so these readings do not accept the shipping bytes. Its scratch fixtures lived under `/tmp/fr031-t15/` and `/var/tmp/fr031-t15/`, and its own live-state footprint was closed out at the time.

Plan task T15 of `docs/plans/2026-08-31-rexec-v0-6-0-fr031.md`; evidence EV-002; proofs PV-T15-001 and PV-T15-002; requirements REQ-027 and REQ-030; GitHub issue #17.

This record is the live half of #17: it proves on the real worker that a synchronization which outruns the `reclaim` idle threshold is excluded from removal for as long as it runs, and that the command wrapper's own hold — not the retired stamp lease and not the separate span holder — is what keeps a workspace alive while a requested command executes.

Live-state discipline followed throughout (plan §3.4): every entry this task created, mutated, or removed was created by this session, and no `--yes` removal was authorized against a listing containing a foreign entry.

### Candidate identity (T15.1)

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

### Scratch fixtures

All created by this session and all removed by it (see "Live-state footprint"):

| Fixture | Path | Role |
| --- | --- | --- |
| `H` | `/tmp/fr031-t15/H` | helper repository; every worker-side reading and every stamp backdating is issued from here |
| `probe` | `/tmp/fr031-t15/probe` | throughput calibration only; removed before the acceptance run began |
| `Z` | `/var/tmp/fr031-t15/Z` | throughput calibration only; removed before the acceptance run began |
| `L` | `/var/tmp/fr031-t15/L` | the long-synchronization repository of PV-T15-001 |
| `M` | `/var/tmp/fr031-t15/M` | the execution-hold repository of PV-T15-002 |

#### How the slow synchronization was produced, and why it is honest

`L` carries an 88 GiB working-tree payload of zero-filled 1 GiB files. The slowness is entirely the **volume of data transferred**: the client is unpatched, the transfer is an ordinary `rexec` synchronization, and the elapsed time is wall-clock time the executor waited out.

Calibration measured on this worker before the run, with the candidate artifact:

| Probe                                   | Result                 |
| --------------------------------------- | ---------------------- |
| empty repository (`H`-sized) round trip | 12 s                   |
| 200 000 files x 1 KiB (random)          | 81 s                   |
| 1 GiB single file (random)              | 82 s                   |
| 4 GiB of zero-filled files              | 280 s, i.e. 14.6 MiB/s |

Zero-filled content was chosen deliberately over random content, and the choice changes nothing the proof depends on. rexec's rsync mode flags carry no `-z` (`internal/sync/args.go`: `-rlptD --delete --delete-delay`), so every byte crosses the wire uncompressed and costs full wire time either way — the 4 GiB zero probe and the 1 GiB random probe measured comparable throughput (14.6 MiB/s and 12.5 MiB/s, the random probe also deleting 20 000 files remotely in the same invocation), and the whole 88 GiB run then held 14.8 MiB/s end to end (88 GiB in 6099 s). What zero-filled content avoids is worker **storage** cost: the worker's ZFS dataset compresses it away (`du` of the 4 GiB probe workspace: 4.1 GiB apparent, 3.5 KiB on disk), so an 88 GiB transfer does not consume 88 GiB of a volume with 50 GiB free and does not endanger the concurrent legs' workspaces. A random-content payload large enough to outrun the floor would have filled the worker.

### PV-T15-001: a real synchronization that outruns the idle threshold (T15.2 - T15.4)

#### The span (T15.2)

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

#### Eligibility at the real `1h` floor, mid-synchronization (T15.3)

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

#### Why `--yes` was not run at `1h`, and what was run instead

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

#### The race: `reclaim --yes` against the live span (T15.3)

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

#### The synchronization's recorded duration

| Reading | Epoch | UTC |
| --- | --- | --- |
| synchronization start | 1788215719 | 2026-08-31T22:35:19Z |
| invocation end (`EXIT=0`) | 1788221818 | 2026-09-01T00:16:58Z |
| **elapsed** | **6099 s = 1 h 41 m 39 s** | against a `1h` (3600 s) floor |

Both removal attempts above landed strictly inside that span, at 3934 s and 4552 s elapsed, each with the transfer demonstrably still writing.

#### Removal after the span (T15.4)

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

### PV-T15-002: the execution hold under a dead span holder (T15.5)

The point of this case is that the wrapper's own hold — not the separate span holder, and not the retired `last-used` stamp lease — is what keeps a workspace alive while a requested command runs. The separate holder is therefore genuinely killed, not merely absent.

Fixture: repository `M` (`/var/tmp/fr031-t15/M`), workspace `$M` = `/srv/rexec/workspaces/M-69084dd78de0`, running `"$CAND" -- sh -c 'echo COMMAND_STARTED; sleep 1500; echo COMMAND_FINISHED'`. The command printed `COMMAND_STARTED`, so every reading below is taken inside its lifetime rather than at a guessed instant.

#### The kill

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

#### How the concurrent removers were made concurrent

`reclaim` needs no special staging: it is issued from `H` and is a different repository's invocation by construction.

`clean --all` and `clean --cache` do target the invoking repository's own workspace, and rexec's client-side per-checkout lock (`$XDG_CACHE_HOME/rexec/locks/<workspace-id>.lock`, `cmd/rexec/app.go`) would otherwise serialize them behind the running invocation **locally**, before either ever reached the worker — which would prove nothing about worker-side custody. Each concurrent remover was therefore given its own `XDG_CACHE_HOME` (`/var/tmp/fr031-t15/cache2`). Nothing else differs: the same artifact, the same checkout, the same canonical repository root, and therefore the same worker workspace, so the contention that remains is exactly the worker-side arbitration under test. No client was patched and no worker state was staged for it.

#### `reclaim` under the dead holder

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

#### `clean --all` under the dead holder — the discriminating half

`clean --all` was never bound by the stamp lease, so it is the case that distinguishes FR-031's object from FR-030's stamp:

```text
$ XDG_CACHE_HOME=... "$CAND" clean --all      (from M, epoch 1788222302)
removing rexec:/srv/rexec/workspaces/M-69084dd78de0
rexec:/srv/rexec/workspaces/M-69084dd78de0 is in use on the worker and was kept; retry when that run has finished
$ echo $?                                     0
$ "$CAND" -- ls -d $M                         /srv/rexec/workspaces/M-69084dd78de0   (WORKSPACE_PRESENT)
$ "$CAND" -- stat -c '%d %i %h' $M/.rexec-exclusion    59 4057944 1
```

#### `clean --cache` under the dead holder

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

#### The invocation's own outcome

The command ran to completion and the client classified the loss as pass-through, which is the classification ERR-012 prescribes for a holder lost after the go-ahead was committed:

```text
COMMAND_STARTED
COMMAND_FINISHED
level=WARN msg="the workspace exclusion span ended before the invocation finished" cause="the holder exited 23: ... transport-after-start (remote command completion is unknown): ssh exited 255" command_status=0 pull_requested=false
rexec: the workspace exclusion span ended before this invocation finished (...); the requested command was left to finish and exited 0
EXIT=0
```

### T15.6 aged-stamp smoke test

No separate aged-stamp case was run, because every `reclaim` case above already carries an aged stamp as part of the recorded deviation, and a further one would add nothing. Stated plainly for the record: **an aged stamp is never what PV-T15-001 rests on.** PV-T15-001 rests on the real 6099-second synchronization, on the two removal attempts made while it was demonstrably still writing, and on the same workspace being removed by the same command once the span had ended. The backdating decides only _eligibility_, and only because the alternative — `--yes` at the `1h` cutoff — would have destroyed 96 foreign workspaces.

### Live-state footprint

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

### Result

| Proof | Verdict |
| --- | --- |
| PV-T15-001 | **holds** — a real 6099 s synchronization (> the `1h` floor) was reported `in use by a run on the worker, kept` by `reclaim --yes` at exit `0`, twice, mid-span; the same workspace was removed by the same command once the span had ended and the stamp had aged; the artifact path, SHA256 and `--version` are recorded above |
| PV-T15-002 | **holds** — with the separate holder killed mid-command, `reclaim` and `clean --all` both contended, kept the workspace and exited `0`, while `clean --cache` left the exclusion object on inode `4057944` and the wrapper's hold intact (exclusive probe `1`, shared probe `0`) with the stamp gone and removal still excluded afterwards |
| REQ-030 (live half) | **holds** — every case was driven by `dist/rexec-v0.6.0-linux-amd64` by absolute path at the SHA256 recorded in EV-007; the `darwin/arm64` artifact was never executed |

### Deviations from the plan text

One, recorded in full above: wherever T15.3 and T15.4 say `--older-than 1h`, this run substitutes a `touch -d '30 days ago'` backdate of **this session's own stamp** plus `--older-than 168h`, the same substitution the owner authorized for T8 and T10 (`release-acceptance.md`, "Authorized deviation"; `released-client-interop.md`). The reason is recorded with its evidence: the `1h` cutoff selected 97 candidates of which 96 were foreign, and `reclaim` has no per-entry selector, so `--yes` there is forbidden by plan §3.4. The naturally aged `1h` dry run is recorded so the real-floor eligibility of the running synchronization does not rest on the backdate, and the synchronization itself was not shortened, substituted, or simulated.

### Gates

| Command | Outcome |
| --- | --- |
| `npx prettier --check -- docs/evidence/rexec-v0.6.0/fr031-live-acceptance.md` | pass |
| `npx markdownlint-cli2 --no-globs :docs/evidence/rexec-v0.6.0/fr031-live-acceptance.md` | pass |
