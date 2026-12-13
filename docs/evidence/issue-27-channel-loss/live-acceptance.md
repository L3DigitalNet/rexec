# Live acceptance on the reference worker (EV-002)

Plan task T5 of `docs/plans/2026-12-13-rexec-issue-27-channel-loss.md`, GitHub #27. Recorded 2026-12-13 against worker through the `rexec` alias.

## Status

Green. A client killed during a cold install left the worker's mutation lock free about 1.2 s later, over a multiplexed `run` and over a direct `setup`, with the install's processes gone and no receipt published. A client killed while queued for the lock left the queue 0.34 s later without acquiring the lock or installing, and the holder it had queued behind kept the lock until its own work finished. The next run converged the tool and activated it.

Before this change the same kill left the lock held until the orphaned install finished or the 30-minute deadline fired.

## Builds and worker

- **Candidate.** `rexec v0.10.0-12-grev-093`, built from commit `rev-093` on the worker through `rexec --pull` into a Git-ignored scratch path and run from there (plan decision D-008). The integrated gates for that commit are in [the gate record](gate-results.md).
- **Installed client.** `rexec v0.10.0`. It was not replaced, and nothing was deployed. The transaction script is supplied by the client on every request, so the worker needed no change.
- **Worker.** An LXC container running Debian GNU/Linux 13.8 with `OpenSSH_10.0p2 Debian-7+deb13u4`. Its `/bin/sh` is dash.

## How the cases were staged

- **Tool.** Two disposable repositories each declared `go:github.com/mikefarah/yq/v4` at `4.45.1`, which the shared store did not hold. It builds from source, so the install runs for about 17 s and a kill lands well inside it. They also declared a Go toolchain the store already held.
- **Kill.** Each client was started under `setsid` and killed with `SIGKILL` to its own process alone, as a crash or an out-of-memory kill would take it. Nothing was signalled on the worker.
- **Trigger.** The client was killed only after the worker showed the followed transaction in the state under test: its `mise install --yes` running for the install cases, its `flock` waiter for the queued case. A running installer means the transaction holds the lock, because the install runs under it.
- **Monitor.** A separate plain `ssh` session sampled the worker every 200 ms on the worker's own clock. Each sample attempted a non-blocking `flock` on the lock file and counted the followed transaction's shells, its installer, and its lock waiter. The worker is shared, so the monitor identified the transaction by the tool's identity digest: in the shells' argv, in the installer's working directory, and in the parent of the lock waiter. It also counted every client's installers and transaction shells.
- **Clock.** The worker clock was read before each case and ran 0.07 s behind the workstation. The times below are corrected for that and are accurate to one sample interval.
- **Receipts and residue.** The receipt directory and the temporary root were listed before and after each case.

## Client killed during install

| Observation | `run`, multiplexed | `setup`, direct |
| --- | --- | --- |
| Last sample before the kill | Lock held; installer running; 3 transaction shells | Lock held; installer running; 3 transaction shells |
| Installer gone | By the sample 0.33 s after the kill | By the sample 0.16 s after the kill |
| Transaction shells gone | 1.21 s after the kill | 1.26 s after the kill |
| Lock takeable by the probe | 1.21 s after the kill | 1.26 s after the kill |
| Receipts, before and after | 30 and 30 | 30 and 30 |
| Receipt for the tool | None | None |
| Other clients' installers or transactions during the case | None | None |
| Local `ssh` processes of the invocation afterwards | None | Not applicable (no master) |

The three shells are the transaction holder, its request-stream watcher, and its deadline watchdog. After the kill the watcher saw end-of-input and exited, and the holder terminated the install group. The holder polls that group once a second, which is why the lock is free a little over one second after the kill and not sooner.

An earlier `run` kill, sampled before the monitor learned to follow one transaction, gave the same result: lock takeable 1.17 s after the kill, and no receipt. No other client was active during it.

Each of the three install kills left one work directory of the interrupted install in the temporary root, reported by `setup` as 0.0 MiB of reclaimable residue. That is the inactive residue EC-013 expects.

## Client killed while queued

A plain `ssh` session took the mutation lock with `flock` and held it for 30 s. A candidate `run` was then started from the second repository, and it queued.

| Observation | Result |
| --- | --- |
| Last sample before the kill | Lock held by the staged holder; the followed transaction had a lock waiter and 2 shells, and no installer |
| Lock waiter and transaction shells gone | 0.34 s after the kill |
| Installer for the followed transaction, at any sample | Never |
| Lock during and after the case | Held by the staged holder throughout; the holder exited `0` after its full 30 s, 24.3 s after the kill, and the lock was then takeable |
| Receipts, before and after | 30 and 30 |
| Temporary root entries, before and after | 3 and 3 |

The waiter left the queue without ever holding the lock, and the holder was not disturbed.

## Rerun

| Run | Exit | Result |
| --- | --: | --- |
| `rexec -- yq --version`, first | 0 | Printed `version v4.45.1`. One tool installed and one warm; convergence took 17.0 s of the 22.2 s run. The tool's receipt was published. |
| `rexec -- yq --version`, second | 0 | Same output. Both tools warm and none installed; convergence took 0.8 s of the 5.9 s run. |
| `rexec setup` | 0 | Both tools warm. Reported and reclaimed the three residue directories; the temporary root was empty afterwards. Ended `rexec is converged`. |

## A discarded attempt

The first `setup` attempt proved nothing and is not counted. Another client on the workstation started an unrelated cold install on the worker at the same moment. The monitor at that point counted every client's installer, so it triggered on the other client's install, and the candidate was killed before its own transaction had started. Nothing of the candidate's was published or left behind, and the other client's install completed and published normally. The monitor was then changed to follow one transaction by its identity digest, and both install cases were run again. Those are the cases reported above.

## Side effects on the worker

- **Tool identity.** The `yq` identity and its receipt remain in the shared store. The store has no tool garbage collection (WH-002), so they stay.
- **Residue.** None remains. `rexec setup` reclaimed all three directories (FR-015).
- **Workspaces.** `rexec clean --all` reported the first repository's workspace `removed` and the second's `absent`: the client killed while queued had not yet created one.
- **Lock.** The staged holder kept the mutation lock for 30 s. A cold install by any other client would have queued for that time.
- **Nothing else.** Worker configuration, the baseline, `sshd`, and other workspaces were not touched.

## What this does not show

A network partition that the worker's SSH server never notices produces no end-of-input, so nothing here applies to it. The 30-minute deadline remains the bound for that case, for a hung backend, and for a client that is alive but unresponsive (EC-007).
