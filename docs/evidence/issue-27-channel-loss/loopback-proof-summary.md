# Real-OpenSSH client-loss proof (EV-003)

Plan task T3 of `docs/plans/2026-12-13-rexec-issue-27-channel-loss.md`, GitHub #27. Recorded 2026-12-13 on the tree that became this task's checkpoint: the T2 script change (`rev-265`) plus the three new matrix cases.

## Status

Green. PV-T3-001 is asserted in `cmd/rexec/mux_loopback_test.go` (`TestLoopbackMuxProofMatrix`, build tags `loopback && linux`). All 33 cases passed, and the test fails unless exactly 33 run to completion. In each of the three new client-loss cases the mutation lock was free about 1.0 s after the kill, against a 7 s bound and a 120 s worker deadline.

## Environment

| Item | Value |
| --- | --- |
| OpenSSH client | `OpenSSH_10.0p2 Debian-7+deb13u4` |
| OpenSSH server | The same build, as the unprivileged loopback `sshd` started by `internal/sshtest` |
| Worker shell | `dash` as `/bin/sh` |
| Host | The rexec worker container (Debian 13), reached through `rexec --`; it is both client and loopback worker |

## How the cases are staged

- **Real transaction, real transport.** Each case runs the production converge script over a real session, issued as `Converger.cold` issues it: the `converge` protocol operation through `RunProtocol`, with the configuration line on an OS-pipe request stream that stays open.
- **A held lock.** The transaction blocks in its installer while it holds the mutation lock, using the staging of case 17 (the convergence backstop): a uv identity whose staged `mise` records its pid and sleeps. The test confirms the installer is running and the lock is held before it kills anything.
- **The kill.** One `SIGKILL` goes to a real OpenSSH process and nothing signals the remote shell. The session's `ssh` client is found by the staged root in its command line, which the master's command line never carries. The master is taken from the pid the shim recorded.
- **Independent observation.** Release is judged by a separate non-blocking `flock` on the lock file. The installer's pid is checked in `/proc`, and the receipt path is checked on disk.
- **The deadline cannot pass for the fix.** The worker deadline is 120 s and the termination grace 2 s. The release bound is the grace plus 5 s, so a lock freed by the deadline watchdog fails the case.

## Cases

| # | Case | Process killed | Lock free after the kill | Other checks |
| --- | --- | --- | --- | --- |
| 31 | Convergence client loss: direct session client | The `ssh` client of a direct connection | 1.011 s | Installer gone; no receipt; `RunProtocol` returned an error |
| 32 | Convergence client loss: multiplexed session client | The session's `ssh` client | 1.010 s | Installer gone; no receipt; the master stayed up |
| 33 | Convergence client loss: master | The master the session rode | 1.013 s | Installer gone; no receipt; `RunProtocol` returned an error |

The 1.0 s is the transaction's own termination poll: it sends `TERM` to the install group and rechecks once a second before releasing.

## Negative control

The same three cases were run with `internal/worker/protocol.go` replaced by its content at `rev-026`, the script before the T2 change. All three failed on the release bound:

```text
the mutation lock was still held 7s after the direct session client was killed; the worker deadline is 120s
the mutation lock was still held 7s after the multiplexed session client was killed; the worker deadline is 120s
the mutation lock was still held 7s after the master was killed; the worker deadline is 120s
```

The file was restored before the passing run. An earlier variant that kept the T2 script and disabled only the watcher's signal to the holder failed the same way.

## Observations

- **Case 17 changed with the fix.** The convergence backstop compares the release time of a multiplexed and a direct session after the client-side deadline kills the local `ssh`. On 2026-12-04 both were freed by the worker's own watchdog, 4 s after the client deadline. They are now freed 1.015 s and 1.017 s after it, by the end-of-input that the killed `ssh` causes. The case's comparative assertion is unchanged and still passes.
- **All three shapes behave alike.** A closed connection and a closed channel on a live connection both reach the transaction as end-of-input, which matches the plain-`ssh` probe in `probe.md`.

## Commands

| Purpose | Command | Exit | Result |
| --- | --- | --- | --- |
| Full matrix | `rexec -- go test -tags loopback ./cmd/rexec/ -run TestLoopbackMuxProofMatrix -count=1 -v` | 0 | `loopback proof matrix: 33 of 33 cases passed` |
| Negative control | `rexec -- go test -tags loopback ./cmd/rexec/ -run 'TestLoopbackMuxProofMatrix/convergence_client_loss' -count=1`, with the pre-change script | 1 | The three cases failed as quoted above |

The negative-control command filters the matrix, so its count assertion also fails; the three case failures are the result.
