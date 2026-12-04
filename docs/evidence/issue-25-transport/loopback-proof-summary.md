# Real-OpenSSH loopback re-proof matrix (EV-003)

Plan task T8 of `docs/plans/2026-12-04-rexec-issue-25-transport.md`, GitHub #25. Base commit `rev-316` (T1 to T7 integrated: the loopback harness, the control directory, the master lifecycle, multiplexed session routing, the run and `sync` lifecycle, and batched retrieval). Extended by plan task T13 (PV-T13-001) at base `rev-181` with cases 22 to 30: cancellation parity in Git-context materialization, before the go-ahead, and during retrieval, the never-ready master, and teardown failure.

## Status

Green. PV-T8-001 and PV-T13-001 are asserted in `cmd/rexec/mux_loopback_test.go` (`TestLoopbackMuxProofMatrix`, build tags `loopback && linux`). All 30 REQ-008 cases passed in each of three consecutive runs of the matrix command, and the test fails unless exactly 30 cases run to completion, so a skipped case cannot pass. No case diverged from its direct oracle or from the specification, and no production code was changed.

## Environment

| Item | Value |
| --- | --- |
| OpenSSH client | `OpenSSH_10.0p2 Debian-7+deb13u4` |
| OpenSSH server | `OpenSSH_10.0p2 Debian-7+deb13u4`, unprivileged loopback `sshd` started by `internal/sshtest` |
| rsync | `3.5.0`, protocol 32 |
| Worker shell | `dash` as `/bin/sh`; `bash` as the login shell |
| Host | The rexec worker container (Debian 13), reached through `rexec --`; it is both client and loopback worker |

## How every case is staged

- **Real client, real transport, real worker scripts.** Each invocation is the production `run()` in its own process: the test binary re-executed as `TestMuxProofHelperProcess`, so `SIGINT`, `SIGTERM`, and `SIGKILL` reach a real client and every absence is observed from another process. ssh and rsync are the system binaries; the span holder, the command wrapper, Git-context materialization, batched resolution, and the convergence transaction are the shipped worker scripts, run by the loopback `sshd`.
- **Worker protocol in process.** The compatibility probe and convergence are answered by `cmd/rexec`'s `fakeWorker`, as in the rest of the lifecycle suite: the probe reads an operator manifest at a compiled path a test cannot create, and convergence needs a real mise and network. No matrix case depends on those operations riding a session. The convergence backstop, which does, runs the real converge script over a real session.
- **The direct oracle.** Production has no opt-out (OQ-007), so a `PATH` shim produces the unbound client. In direct mode it strips exactly the four FR-040 session options, which restores the released argv byte for byte; every session then opens its own connection. The binary and lifecycle are otherwise identical. A session-log check proves that every oracle session ran unshared, and the per-phase oracle is shown to open at least three connections.
- **Transport loss.** A multiplexed loss is `SIGKILL` of the invocation's real master. A direct loss is the same event for a per-session transport: every live server-side connection is killed, and the session that met the phase, along with every later session, is refused a connection with an immediate exit `255`. The oracle can therefore never reconnect where a multiplexed session is refused by the FR-040 guard. The loss lands as the phase's first session starts, through a trigger and acknowledgement handshake rather than a sleep.
- **Cancellation in flight (cases 22 to 27).** The shim runs the phase's session with its standard input withheld. The connection or channel is made and the worker-side end starts, then blocks in its first read: an rsync server, or the command wrapper reading the identity triple that precedes its proven-hold report. The test waits until that worker-side process exists, found as a descendant of the case's `sshd`, and only then signals the client. The hold is applied after the direct-mode stripping, so both modes hold the same session at the same point. rsync's secluded arguments keep paths and long options off a transfer's argv, so the Git-context case holds the first time-preserving pass after the phase's first `rexec-verify` control session. That is the fail-closed mutable-metadata pass, because the object passes omit `-t` by design and the best-effort reference pass is never held.
- **Outside inspection.** `/proc` is scanned for any process naming the control base, the client configuration, or the user `ControlPath`, and a positive control first proves that those tokens match live processes. The filesystem is checked for sockets and control directories, the server log for accepted connections, `/proc` descriptors for the span holder's hold, and an independent `flock -n` for the exclusion object and the worker mutation lock. The local workspace lock is checked with an independent acquirer.

## Cases

| # | Case | Oracle | Negative control or positive check | Outcome |
| --- | --- | --- | --- | --- |
| 1 | Teardown after success, under a user configuration declaring `ControlMaster auto`, its own `ControlPath`, and `ControlPersist 10m` | FR-038 | Case 6 | Green: exit `0`, exactly one server connection and one master, no ssh process, socket, or control directory left, user `ControlPath` empty, local lock and exclusion object free |
| 2 | Teardown after a classified failure (`--pull` of a missing path) | ERR-007, FR-038 | No master-exit clause while the master lives | Green: `24`/`pull_failure`, nothing left |
| 3 | Teardown after `SIGINT` to the client's process group (terminal Ctrl-C, EC-039) | Direct run, same signal | Process tokens matched at least three live processes before the signal | Green: both `23`/`completion_unknown_cancelled` in `execute`; remote group terminated over the live master (still one connection); nothing left |
| 4 | Teardown after `SIGTERM` to the client process | Direct run, same signal | As case 3 | Green: both `23`/`completion_unknown_cancelled`; nothing left |
| 5 | Client `SIGKILL` and the termination grace | FR-038, FR-039 | As case 3 | Green: master and every ssh process gone within 5 ms, far inside the 2 s grace; span holder released within 5 ms; local lock free; residue was the inert control directory alone, with no socket, and the next invocation swept it |
| 6 | Negative control: the same user configuration without rexec's options | EC-034 | Is itself the control | Green: plain `ssh` backgrounds a user master, retitled `ssh: <ControlPath> [mux]`, that outlives its client |
| 7 | Two concurrent invocations sharing one control base (EC-040) | FR-038 | Distinct masters and directories observed live | Green: killing B's master failed only B (`23`); A's master, socket, and directory survived B's teardown; A exited `0` with its exact output |
| 8 | `SIGKILL` of the span holder's own multiplexed session client | Direct run, holder's client killed | One worker-side holder held the object beforehand | Green: holder exited and dropped its descriptor within 2 ms in both modes; master and sibling command session still running; both runs ended `0`/`command_exit`; object exclusively lockable afterwards |
| 9 | Master kill in `run` synchronization | Direct-kill | Direct oracle opened at least three connections | Green: both `22`/`sync_failure` in `sync`; one master, one connection, master-exit clause |
| 10 | Master kill in `sync` synchronization | Direct-kill | As case 9 | Green: both `22`/`sync_failure` in `sync` |
| 11 | Master kill in `run` Git-context materialization | Direct-kill | As case 9 | Green: both `22`/`git_context_failure` in `git_context` |
| 12 | Master kill in `sync` Git-context materialization | Direct-kill | As case 9 | Green: both `22`/`git_context_failure` in `git_context` |
| 13 | Master kill before the go-ahead | Direct-kill | As case 9 | Green: both `20`/`worker_unavailable` in `execute` |
| 14 | Master kill after the go-ahead | Direct-kill | As case 9 | Green: both `23`/`completion_unknown` in `execute`; exactly two connections, the second being the one unguarded `ControlPath=none` group termination (D-007) |
| 15 | Master kill during retrieval | Direct-kill | As case 9 | Green: both `24`/`pull_refused_exclusion_lost` in `pull`; either ERR-013 retrieval reason is accepted, never another status |
| 16 | Master killed during the workspace-lock wait, before the span (EC-037) | FR-040 | Killed master confirmed dead before the wait ended | Green: one replacement master, exit `0` with exact output, two connections (two masters, no direct session), `replacement ready` in diagnostics |
| 17 | Convergence backstop: client deadline expires while the transaction holds the mutation lock | Same transaction over a direct session | Lock confirmed held before the deadline | Green: released 5.03 s to 5.04 s after the deadline multiplexed, 5.10 s to 5.11 s direct; no multiplexed connection of its own; master survived |
| 18 | Exit-status parity, remote exit `0` | Direct run | No multiplexing chatter on stderr | Green: both `0`/`command_exit`, identical stdout |
| 19 | Exit-status parity, remote exit `1` | Direct run | As case 18 | Green: both `1`/`command_exit`, identical stdout |
| 20 | Exit-status parity, remote exit `255` | Direct run | As case 18 | Green: both `23`/`completion_unknown`, the released ambiguity of a command's own `255`; identical stdout |
| 21 | Exit-status parity, signal death (`kill -TERM $$`) | Direct run | As case 18 | Green: both `143`/`command_exit`, identical stdout |
| 22 | `SIGINT` to the process group during Git-context materialization, the metadata pass in flight | Direct run, same signal | Worker-side rsync receiver observed live before the signal; direct oracle opened at least three connections | Green: both `21`/`pre_command_cancelled` in `git_context`; one master, one connection, no master-exit clause; worker-side process gone; nothing left |
| 23 | `SIGTERM` to the client during Git-context materialization | Direct run, same signal | As case 22 | Green: both `21`/`pre_command_cancelled` in `git_context` |
| 24 | `SIGINT` to the process group before the go-ahead, the command wrapper started on the worker and blocked before its proven-hold report | Direct run, same signal | As case 22, with the wrapper's process group leader as the live process; cases 3 and 4 are the same signals after the go-ahead | Green: both `21`/`pre_command_cancelled` in `execute`; the requested command never ran in either mode; one connection; nothing left |
| 25 | `SIGTERM` to the client before the go-ahead | Direct run, same signal | As case 24 | Green: both `21`/`pre_command_cancelled` in `execute`; the requested command never ran |
| 26 | `SIGINT` to the process group during retrieval, the rsync sender in flight | Direct run, same signal | As case 22 | Green: both `24`/`pull_cancelled` in `pull`; caller cancellation outranks the span loss it causes, so only that reason is accepted; one connection; nothing left |
| 27 | `SIGTERM` to the client during retrieval | Direct run, same signal | As case 22 | Green: both `24`/`pull_cancelled` in `pull` |
| 28 | Master never ready: the client configuration disables public-key authentication, so the real server refuses the master | ERR-014 (the released first contact is the in-process compatibility probe, so no direct run exists) | A plain `ssh` session under the same configuration exits `255` and is logged as one connection, so a fallback would have been counted | Green: `20`/`worker_unavailable` in `compatibility`; `Permission denied` in the diagnostic; one master, one connection, no worker session, the command never ran; nothing left |
| 29 | Teardown failure: `-O exit` refused, so teardown escalates to `SIGTERM` | The same invocation with a clean teardown | The control run's teardown is clean (`clean=true`, no teardown warning) | Green: both `3`/`command_exit`, identical stdout; `-O exit failed` on stderr diagnostics and `clean=false` in `diagnostics.log` only; the escalation still left nothing |
| 30 | Teardown failure: an entry that is not the master's socket planted in the control directory, so removal refuses it | As case 29 | As case 29 | Green: both `3`/`command_exit`, identical stdout; `remove control directory` in the diagnostics only; no ssh process; the refused directory, with the planted entry, is the only residue; both locks free |

The local workspace lock and the exclusion object are asserted free after every multiplexed client exit in cases 1 to 5, 7 to 16, and 18 to 30, and after the direct oracle's exit in cases 8 to 15 and 22 to 27. Those exits cover success, classified failure, cancellation, `SIGKILL`, master loss, a never-ready master, and teardown failure.

## Observations

- **Retrieval race.** In every run, both modes reported `pull_refused_exclusion_lost` for a loss during retrieval. With one dead transport carrying both the transfer and the span holder, `pull_failure` is the other ERR-013 outcome either mode may report, so the case accepts both and pins the status and phase.
- **Convergence backstop.** In both modes the mutation lock was released by the worker's own watchdog (set to 8 s, 4 s past the client deadline), not by the loss of the session. Neither the closed channel nor the closed connection signalled the transaction on this unprivileged, non-PAM, non-pty loopback `sshd`. Parity holds, which is what FR-040 requires. Whether the reference worker's `sshd` delivers `SIGHUP` on channel loss is a property of the direct transport and is outside this matrix. T10's live run is where it can be observed.
- **Signal cancellation.** `SIGINT` to the process group and `SIGTERM` to the client both reached `23`/`completion_unknown_cancelled`. The multiplexed run terminated the remote group over the still-live master, with no standalone connection.
- **Cancellation in the remaining phases.** In Git-context materialization, before the go-ahead, and during retrieval, the multiplexed classification equalled the direct oracle's for both signals in every run: `21`/`pre_command_cancelled` in `git_context`, `21`/`pre_command_cancelled` in `execute`, and `24`/`pull_cancelled` in `pull`. Every cancellation, including the span release, rode the live master, so the multiplexed run opened one connection and carried no master-exit clause. The go-ahead pair is cases 24 and 25 against cases 3 and 4: the same signals one decision later are `23`, never `21`. The hold point is the last observable one before the go-ahead. The client answers the wrapper's proven-hold report at once, so the window between that report and the go-ahead cannot be held without a production hook.
- **Never-ready master.** The real server refused authentication and the master exited before readiness. The invocation failed under ERR-014 before any worker session, and the server logged only the master's own connection.
- **Teardown failure.** Neither form of teardown failure changed the status, reason, phase, stdout, or the history record's command status. The failure appeared only as a `warn`-level diagnostic on stderr and as `clean=false` in `diagnostics.log`.

## Commands

```text
rexec -- go test -tags loopback ./cmd/rexec/ -run Loopback -count=1 -v
rexec -- go test -tags loopback ./internal/sshtest/ ./internal/remote/ -count=1
rexec -- make go-check
rexec -- .tools/bin/golangci-lint run --build-tags loopback ./cmd/rexec/
```

The PV-T8-001 command was run three times in succession and passed 21 of 21 each time. After T13 added cases 22 to 30, the same command was run three times in succession and passed 30 of 30 each time. Negative controls for the count, both temporary and not committed: with case 28 skipping itself, the test failed with `29 of 30 loopback cases passed`; with case 28 removed from the matrix, it failed with `the matrix declares 29 cases, PV-T8-001 and PV-T13-001 expect 30`.
