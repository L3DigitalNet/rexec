# Request-stream end-of-input on client loss (EV-001)

Plan task T1 of `docs/plans/2026-12-13-rexec-issue-27-channel-loss.md`, GitHub #27. Recorded 2026-12-13 against worker through the `rexec` alias, with plain `ssh` and no rexec binary involved.

## Status

Pass. In all three client-loss shapes, a non-pty remote command's standard input reached end-of-input about 0.07 s after the local client was killed. No signal arrived, and the remote command ran to completion.

This is the observation the GitHub #27 design depends on: the worker can learn that its client is gone from the request stream alone.

## Environment

| Item                  | Value                                             |
| --------------------- | ------------------------------------------------- |
| Worker                | Hostname `rexec`, LXC container, Debian 13.8      |
| OpenSSH on the worker | `OpenSSH_10.0p2 Debian-7+deb13u4`                 |
| Worker shell          | `dash` as `/bin/sh`                               |
| Client                | `/usr/bin/ssh` on laptop, `BatchMode=yes`, no pty |

## Method

Each probe ran one remote `sh` with three parts:

- a background subshell blocked in the `read` builtin on a duplicate of standard input, which appended `eof` and the worker's clock to a marker file when `read` returned;
- a foreground `sleep 15`, so that a signal from `sshd` would have cut the command short;
- `start` and `end` lines written to the same marker around the sleep.

The remote command was:

```sh
sh -c 'exec 3<&0; m=/tmp/rexec27-probe.$1; : >"$m"
  ( IFS= read -r l <&3; printf "eof %s\n" "$(date +%s.%N)" >>"$m" ) >/dev/null 2>&1 &
  printf "start %s\n" "$(date +%s.%N)" >>"$m"
  sleep 15
  printf "end %s\n" "$(date +%s.%N)" >>"$m"' probe <shape>
```

The local client's standard input was a pipe that stayed open and carried no data, as rexec's request stream does during an install. The three probes started together. Four seconds later, one `kill -KILL` took out the direct client, the multiplexed session client, and the third probe's master. The markers were read over a fresh connection and then deleted.

## Results

The kill was issued at local time `1797170357.17`. Times below are the worker's clock, as seconds after each probe's own `start` line.

| Shape | Process killed | `eof` after start | `eof` after the kill | `end` after start |
| --- | --- | --- | --- | --- |
| Direct connection | The `ssh` client | 5.11 s | 0.07 s | 15.00 s |
| Multiplexed session, master left running | The session's `ssh` client | 5.11 s | 0.07 s | 15.00 s |
| Multiplexed session | The master the session rode | 3.87 s | 0.07 s | 15.00 s |

The "after the kill" column compares the worker's clock with the client's, so it includes any skew between the two hosts and one network transit. The third probe's master and session started about 1.2 s later than the others, which is why its `eof` falls earlier relative to its own start.

- **End-of-input in every shape.** The watcher's `read` returned within about 0.07 s of the kill whether the server lost the connection or only the channel.
- **No signal.** Every command reached its `end` line 15.00 s after `start`. This repeats the 2026-12-04 finding in `docs/evidence/issue-25-transport/live-acceptance.md`: this `sshd` closes a non-pty command's pipes on loss and signals nothing.
- **The surviving master stayed up.** In the second shape the master answered `-O exit` after the probe, so the session's end-of-input came from a closed channel on a live connection.

## Not covered

A silent network partition, where no FIN or RST reaches the worker, was not staged. In that case `sshd` closes the stream only when its own keepalive policy notices, which is operations-owned configuration. The transaction deadline remains the bound for it.

## Cleanup

The three marker files were removed from the worker's `/tmp` by the same connection that read them, and a listing confirmed none remained. The local control sockets and scratch directory were removed.
