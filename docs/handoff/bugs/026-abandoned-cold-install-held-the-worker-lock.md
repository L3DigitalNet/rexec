# 026 — Abandoned cold install held the worker lock

GitHub #27, fixed in `rev-265`, `rev-227`, and `rev-093`. Unreleased: the issue stays open until a release carries the fix.

## Symptom

- A client that vanished during a cold tool install left the worker-wide mutation lock held.
  - It stayed held until the orphaned install finished or the 30-minute transaction deadline fired.
  - Every later cold install on the worker, from any repository, queued behind it.
- A client that vanished while queued for the lock stayed queued, then installed for nobody.

## Cause

- OpenSSH `sshd` sends no signal to a command without a pty when its channel or connection is lost.
  - Verified on the worker's `OpenSSH_10.0p2` for a killed direct client, a killed multiplexed session client, and a killed master.
  - It only closes the command's pipes. End-of-input reached the worker about 0.07 s after each kill.
- The converge transaction trapped `HUP` for this case, so the trap was correct and never ran.
- While installing, the holder sat in `wait` and touched neither pipe, so it noticed nothing.
- While queued, it sat in a foreground `flock`, which no trap can interrupt.

## Fix

- An open request stream is now the transaction's liveness signal (SPEC-8T82 FR-006, FR-007, IR-003).
  - A watcher subshell owns stdin after the configuration line. A complete line is the client's reply; end-of-input sends the holder `TERM`.
  - The holder terminates the install group, publishes nothing, and exits `signalled` (75).
  - The lock wait runs `flock` as a background job, so the trap can end it; an abandoned waiter never installs.
- The client already held the stream open for the whole transaction, so the protocol and schemas are unchanged.
  - One visible change: end-of-input at the receipt reply reports `signalled` (75), not a protocol error (7).
- The holder catches `PIPE` so a dead response stream cannot kill it before cleanup; installers keep the default.
- The signal trap is single-shot, and every exit is reached with `HUP`, `INT`, and `TERM` already ignored.
- Proof: three client-loss cases in the real-OpenSSH loopback matrix, and live kills on the worker that freed the lock in about 1.2 s.
  - Evidence is under `docs/evidence/issue-27-channel-loss/`.

## Lesson

- Never rely on a signal to learn that an SSH peer is gone. Without a pty there is none; watch for end-of-input on stdin.
- A shell cannot act on a signal while a foreground external command runs. Background it and `wait`.
- Under dash, a background list reads `/dev/null` unless stdin is redirected explicitly from a saved descriptor.
- dash saves an open descriptor above 10 before an `exec` redirects it, which fails under a low descriptor limit. Do the guarded lock open first.
- A residual remains by design: a partition that `sshd` never notices yields no end-of-input, so the deadline still bounds it.
