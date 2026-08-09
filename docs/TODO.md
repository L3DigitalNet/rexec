# Project Tasks

## User tasks

Add maintainer requests here with a link to the related issue.

## Agent tasks

- Convert `docs/remote-execution.md` to a canonical Project Spec only after a reviewed mapping preserves its existing requirements and intent.
- Complete AC-32 (Debian provisioning parity): live-verify the Debian-host install half (apt) against a Debian target. Fedora-host half is live-verified.
- Add a test that the pytest-form tables in `internal/parallel` and `cmd/rexec/policy.go` recognize the same invocations.
- Consider strict unknown-key rejection in `config.Load` so a misspelled configuration key fails loudly (spec §27.8 SHOULD).

## Post-review hardening (code review 2026-08-09)

- Redact argv inside `internal/exec` error messages (defense in depth); `internal/remote` already redacts env values at its boundary today.
- Deduplicate the pytest-form recognition/probe tables in `internal/parallel` and `cmd/rexec/policy.go` into one exported decision (design; #13).
- Read `/etc/os-release` once per provisioning command rather than in both `DetectOS` and `Provider.Detect` (design; #12).
