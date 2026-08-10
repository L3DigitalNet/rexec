# Bug 001 — dnf5 rejects the `--` end-of-options separator

## Symptom

`rexec setup` failed on live `worker` (Fedora, dnf5) during the first live E2E pass: dnf5 exited 2 with `Unknown argument "--" for command "install"` when the Fedora provider's privileged install/upgrade commands included a `--` end-of-options operand separator.

## Cause

Unlike classic `dnf`, dnf5 does not accept `--` before its package-name operands and rejects the whole invocation. The Fedora provider had modeled `--` as the general operand-safety boundary for every dnf invocation, following the common Unix convention, without accounting for this dnf5 deviation.

## Fix

Removed `--` from the Fedora provider's privileged install/upgrade invocations (`internal/provision/fedora.go`). Operand safety is instead provided entirely by package-name validation: every declared name is checked against a permitted character set (no leading `-`, no shell/glob metacharacters) before it can reach a command line.

The unprivileged presence check (`rpm -q`) keeps `--`, since `rpm` accepts it.

## Verification

Re-verified live on `worker` 2026-08-09: dnf5 accepted the argv and installed `ccache-4.12.3-1.fc44`. Covered by `internal/provision/fedora_test.go`. Fedora remains implementation regression coverage but is outside the target Debian LXC contract in `docs/specs/rexec-worker-lxc.md`.

## Lesson

Do not assume `--` is safe or required across all package-manager frontends in the same family; dnf5 broke that assumption from classic dnf. Prefer input validation over a separator convention when a target tool may reject the separator outright.
