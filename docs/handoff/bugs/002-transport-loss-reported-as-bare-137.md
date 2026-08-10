# Bug 002 — Transport loss after remote start reported as bare exit 137 instead of 23

## Symptom

On the first live E2E pass on `worker`, killing the local `ssh` child after remote command execution may have begun caused `rexec` to exit `137` (bare `128+SIGKILL`) with no diagnostic, instead of the documented completion-unknown behavior.

## Cause

`internal/exec` and `internal/remote` propagated the raw process exit status of a signal-killed `ssh` child without distinguishing "transport lost after the remote command may have started" from an ordinary local process getting killed. The taxonomy that maps a killed transport to the dedicated completion-unknown exit code did not yet exist.

## Fix

Added transport-failure classification (`internal/exec/exec.go`, `internal/exec/process_unix.go`, `internal/exec/process_other.go`, `internal/remote/ops.go`) so a transport lost after remote execution may have begun now yields exit `23` with a stderr diagnostic stating that remote completion is unknown, without a local re-run or artifact pull.

A signal-killed local fallback command still returns `128+N`, and a signal-killed `rsync` during sync still returns `22` — only the transport case was previously mis-mapped.

## Verification

Re-verified live on `worker` 2026-08-09: SIGKILLing the `ssh` child now produces exit `23` with the completion-unknown diagnostic, no local re-run, and no artifact pull. See spec `docs/specs/remote-execution.md` AC-13 and the exit-code table (around line 879).

## Lesson

When modeling failure taxonomy over a multi-hop transport, treat "child process died from a signal" as several distinct cases (transport vs. local fallback vs. sync), not one bare exit-status passthrough. A bare `128+N` is not itself informative about which phase of execution failed.
