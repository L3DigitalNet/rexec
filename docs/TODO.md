# Project Tasks

## User tasks

Add maintainer requests here with a link to the related issue.

## Agent tasks

- Convert `docs/remote-execution.md` to a canonical Project Spec only after a reviewed mapping preserves its existing requirements and intent.
- Complete AC-32 (Debian provisioning parity) by live-verifying the Debian-host install half against the now-provisioned Debian 13 target; Fedora-host half is live-verified.
- Consider implementing optional spec §19 execution history metadata under `~/.local/state/rexec/history/` (not required for v1).
- Refine the failure taxonomy so pre-command control operations (probes, `EnsureDirs`) stop reporting "completion unknown" before any user command starts.
- Add a test that the pytest-form tables in `internal/parallel` and `cmd/rexec/policy.go` recognize the same invocations.
- Consider strict unknown-key rejection in `config.Load` so a misspelled configuration key fails loudly (spec §27.8 SHOULD).

## Post-review hardening (code review 2026-08-09)

- Redact argv inside `internal/exec` error messages (defense in depth); `internal/remote` already redacts env values at its boundary, covering rexec's current leak paths.
- Deduplicate the pytest-form recognition/probe tables in `internal/parallel` and `cmd/rexec/policy.go` into one exported decision (design; #13).
- Read `/etc/os-release` once per provisioning command rather than in both `DetectOS` and `Provider.Detect` (design; #12).
