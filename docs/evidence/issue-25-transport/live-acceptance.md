# Live acceptance on the reference worker (EV-002)

Plan task T10 of `docs/plans/2026-12-04-rexec-issue-25-transport.md`, GitHub #25. Recorded 2026-12-04 against worker through the `rexec` alias. The builds, environment, and workload clone are those of `receipts.md` beside this file.

## Status

Green. Each cancellation case classified exactly as the baseline oracle did. A killed master yielded the FR-040 outcome with the master-exit clause. After client `SIGKILL`, every local ssh process of the invocation was gone within one 50 ms poll, and the workspace was released on the worker exactly when the baseline oracle released it. No case failed.

## How the cases were staged

- **Builds.** The candidate is `rexec v0.9.0-81-rev-085`, run from its build path. The oracle is the installed `rexec v0.9.0-67-grev-110`, which predates multiplexing, so every session it starts is a direct connection.
- **No shim.** These runs used `/usr/bin/ssh` directly, so signals reached the real ssh processes.
- **Process group.** Each client was started under `setsid`, which made it the leader of its own process group. `SIGINT` to that group reproduces a terminal Ctrl-C: it reaches the client and its ssh and rsync children together. The candidate's master is not in the group, because it runs in its own session (FR-038). `SIGTERM` went to the client process alone.
- **Synchronization phase.** An untracked 300 MiB random file was created in the clone before each run and deleted after. The signal was sent 1.5 s after the first rsync child appeared, while the first synchronization pass was still transferring.
- **Execution phase.** The command was `sleep 30`. The signal was sent 3 s after the ssh session carrying the command appeared.
- **Master.** The candidate's master was found through `/proc` as the client's child `ssh` whose argv carries `ControlMaster=yes`.
- **Outcome.** The status is the client's exit status. The phase and reason come from the invocation's `.rexec/history.jsonl` record. The diagnostic clause is the final stderr line.

## Cancellation and master-loss cases

| Case | Candidate | Baseline oracle | Verdict |
| --- | --- | --- | --- |
| `SIGINT` to the process group during synchronization | `21`/`pre_command_cancelled`, phase `sync`, exited 2.1 s after the signal | `21`/`pre_command_cancelled`, phase `sync`, 2.0 s | Match |
| `SIGTERM` to the client during synchronization | `21`/`pre_command_cancelled`, phase `sync`, 2.1 s | `21`/`pre_command_cancelled`, phase `sync`, 2.0 s | Match |
| `SIGINT` to the process group during execution | `23`/`completion_unknown_cancelled`, phase `execute`, 3.4 s | `23`/`completion_unknown_cancelled`, phase `execute`, 4.4 s | Match |
| `SIGTERM` to the client during execution | `23`/`completion_unknown_cancelled`, phase `execute`, 3.4 s | `23`/`completion_unknown_cancelled`, phase `execute`, 4.4 s | Match |
| Master `SIGKILL` during execution, after the go-ahead | `23`/`completion_unknown`, phase `execute`, 2.4 s, failure kind `transport-after-start` | `SIGKILL` of the direct ssh carrying the command: `23`/`completion_unknown`, phase `execute`, failure kind `transport-after-start` | Match (FR-040) |
| `SIGKILL` of the multiplexed session client carrying the command | `23`/`completion_unknown`, phase `execute`, 1.5 s | Same oracle as the row above | Match |

The synchronization cases' diagnostics were identical in both builds: `interrupted during sync: context canceled`. The execution cancellations were also identical: `transport-after-start (remote command completion is unknown): exec: ssh cancelled: context canceled`.

The master-loss diagnostic carried the FR-040 master-exit clause:

```text
rexec: remote: run on rexec: transport-after-start (remote command completion is unknown): ssh exited 255; the invocation's ssh multiplexing master had exited (exit 137: exec: ssh was terminated by signal killed)
```

The oracle's diagnostic ends `exec: ssh was terminated by signal killed` and carries no master clause, as expected for a client with no master.

- **Remote command after master loss.** No `sleep 30` remained on the worker after the master-loss case or after the oracle's case, so the remote group was terminated in both.
- **Connections during master loss.** The client-side TCP sampler saw the master's connection, then one further connection of about 2 s after the kill, then none. This matches the one standalone `ControlPath=none` termination connection FR-040 permits after the master is gone (D-007).
- **Teardown.** After every candidate case in this table, no ssh process named the invocation's control directory, and the control directory was gone.

## Client `SIGKILL` during execution

The candidate case ran twice. The second run added a worker-side monitor. Every 200 ms it listed the processes that held the workspace's exclusion object open and attempted a non-blocking exclusive `flock` on it. The baseline oracle ran once with the same monitor.

| Observation | Candidate, run 1 | Candidate, run 2 | Baseline oracle |
| --- | --- | --- | --- |
| Client exit | `137` (killed), no history record written | `137`, no history record | `137`, no history record |
| Local ssh processes naming the invocation's control directory, the master included | Gone 26 ms after the kill | Gone 25 ms after the kill | Not applicable (no master) |
| Control-directory residue | The inert directory, with no socket; the next candidate invocation swept it | The inert directory, with no socket; the next candidate invocation swept it | None |
| Exclusion holders before the kill | Not monitored | Three shells and the command | Three shells and the command |
| First holder change after the kill | Not monitored | One shell dropped its descriptor by the first sample, 0.27 s after the kill | One shell dropped its descriptor by the first sample, 0.18 s after the kill |
| Exclusion object exclusively lockable | When the 30 s command completed | 27.4 s after the kill, when the command completed | 28.5 s after the kill, when the command completed |

Worker-side times are compared against the client clock. They are accurate to the 200 ms sample interval plus any clock skew between the two hosts.

- **Span holder.** The shell that dropped its descriptor immediately is the span holder, which exits when the transport carrying it is lost (FR-038). The holders that remained were the command wrapper's shells and the running command. Its hold covers the command for as long as the command runs (FR-031), which is why the object stayed held until `sleep 30` completed. The candidate and the oracle behaved the same way.
- **Independent reclaim.** After the hold ended, the installed baseline ran `rexec reclaim --dry-run --workspace <clone workspace> --older-than 1h` from a separate scratch repository. It reported `retained (not idle longer than 1h)`, not in use, and exited `0`. `reclaim --dry-run` prints a read-only listing and has no in-use verdict of its own; reclaim reports in use only from its pre-removal recheck. The worker-side exclusive-lock probe above is therefore the direct in-use observation. Run from the clone itself, the same dry-run acquired the clone's local workspace lock without waiting and reported `retained (current workspace)`. That shows the killed client's local lock was released.

## Remote signals on channel and connection loss

T8 saw no `SIGHUP` on its unprivileged loopback `sshd`. The comment in `internal/worker/protocol.go` says channel loss reaches a worker script as `SIGHUP` from `sshd`. To test that claim on the reference worker, a remote shell trapped `HUP`, `TERM`, `INT`, and `PIPE`, ran `sleep 30` in the background, and appended each trapped signal and its time to a marker file in the worker's `/tmp`. Every session was a non-pty session, as rexec's are.

| Probe | Event | Signals recorded by the remote shell | Remote command |
| --- | --- | --- | --- |
| Candidate run | `SIGKILL` of the multiplexed session client carrying the command | `TERM` only | Terminated |
| Candidate run | `SIGKILL` of the master | `TERM` only, about 1 s later than in the row above | Terminated |
| Baseline run | `SIGKILL` of the direct ssh carrying the command | `TERM` only | Terminated |
| Plain `ssh`, no rexec | `SIGKILL` of a direct ssh client | None | Ran to completion at 30.0 s |
| Plain `ssh`, no rexec | `SIGKILL` of a multiplexed session client, its own master left running | None | Ran to completion |
| Plain `ssh`, no rexec | `SIGKILL` of the master a session was riding | None | Ran to completion |

- **No signal from `sshd`.** On the reference worker, `sshd` delivered no `SIGHUP`, and no other signal, to a non-pty remote command on channel loss or connection loss. The worker's `sshd` is `OpenSSH_10.0p2 Debian-7+deb13u4`. The `TERM` in the three rexec probes is rexec's own best-effort remote group termination (DEV-003). It runs over the live master after a lost session, or over the standalone connection after a lost master, which is why that row's `TERM` arrived later.
- **The comment does not hold.** The `internal/worker/protocol.go` claim does not hold for this worker. A script relying on a `HUP` trap to stop on channel loss is stopped instead by the client's group termination when the client survives, and otherwise by its own watchdog. T8 case 17 already observed that watchdog. The candidate and the oracle behave identically here, so this is not a #25 regression. The comment correction belongs outside T10, which changes no code.

## Cleanup

- **Probe markers.** The six marker files created in the worker's `/tmp` were removed and confirmed absent.
- **Workspace.** `rexec clean --all --json` in the clone reported `"outcome":"removed"` for the clone's workspace. A worker listing then showed no entry for it.
- **Git-context reference.** The clone's shared Git-context reference stays on the worker. `clean --all` does not remove it by design, and `rexec reclaim` reclaims it once it has been idle past the threshold.
- **Local state.** No local ssh process from any invocation remained, and no `rexec-mux-*` control directory remained under `$XDG_RUNTIME_DIR` or `/tmp`. The only ssh process left was one that predates and is unrelated to this task.
