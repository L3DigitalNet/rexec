# Bug 010 — `/tmp` tmpfs scratch OOM-killed worker

## Symptom

On 2026-08-27 the worker container was OOM group-killed mid-run: a runaway remote test suite wrote roughly 27.6 GiB of temporary output and the whole container was killed rather than the command seeing `ENOSPC` (GitHub #12; also reported against the operations container in `private deployment record`).

## Cause

Each remote command's `TMPDIR` was `/tmp/rexec-<invocation>` on the worker, and the worker's `/tmp` is a tmpfs.

Command scratch was therefore charged to the container's memory cgroup, not to disk capacity.

A command that would otherwise have hit `ENOSPC` on a disk-backed filesystem instead grew the container's memory usage until the kernel OOM-killed it, taking every concurrent invocation on that worker down with it.

A connect-level `doctor` reachability failure compounded diagnosis: an operator seeing ssh fail against a worker mid-outage could not tell a genuinely offline peer from a live peer whose sshd or host had just been killed.

The operator had to run `tailscale status` by hand — during which the control plane kept reporting the peer `Online` for minutes after the datapath actually died (same GitHub #12 report).

## Fix

- `TMPDIR` now resolves to `<workspace>/scratch/rexec-<invocation-id>`, a sibling of the mirror on the worker-reported workspace volume, never `/tmp` (commit rev-061).
  - The wrapper creates the parent with `mkdir -p`, since no earlier phase creates it and `clean` may have removed it.
  - The existing EXIT/signal traps still remove the invocation directory.
  - As workspace-sibling state it follows the existing `clean` rules.
  - `clean --cache` and `clean --all` reclaim a leaked directory; default `clean` leaves it.
- `doctor` now attributes a connect-level reachability failure to the tailnet layer (commit rev-212).
  - On such a failure it probes the local `tailscale status --json` (read-only, 5 s bound, optional).
  - It then appends one of five clauses: peer offline; stale handshake (datapath likely dead); active via relay or direct (ssh suspect).
  - The remaining two clauses: host not a tailnet peer; probe unavailable.
  - Diagnosis only: the check still reports `[fail]` with the unmodified ssh error.

## Verification

- `TestWorkerPathsPlacesScratchBesideTheMirror` and `TestRunWrapperCreatesTheScratchParentAndRemovesTheInvocationDirectory` (`cmd/rexec/run_test.go`).
- `TestCleanVariantsTreatLeakedScratchAsWorkspaceState` (`cmd/rexec/run_test.go`).
- `TestClassifyTailnetPeer`, `TestClassifyTailnetPeerMalformed`, and `TestIsConnectLevelFailure` (`cmd/rexec/doctor_reach_test.go`).
- `TestTailnetNoteSilentOffConnectPath` and `TestRelativeLastSeen` (`cmd/rexec/doctor_reach_test.go`).
- Evidence: GitHub issue #12 (comment thread records the OOM group-kill and the manual `tailscale status` diagnosis) and `private deployment record`.

## Lesson

A worker-provisioned `/tmp` is not neutral scratch: when it is a tmpfs, anything written there is charged against the container's memory limit, not its disk quota. A command that should fail cleanly with `ENOSPC` can instead take the whole container down.

Command-scratch placement needs to be verified against the actual mount, not assumed from the path's name.
