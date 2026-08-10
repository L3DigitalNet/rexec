# Project Tasks

## User tasks

Add maintainer requests here with a link to the related issue.

## Agent tasks

- Convert `docs/specs/remote-execution.md` to a canonical Project Spec only after a reviewed mapping preserves its existing requirements and intent.
- Add a test that the pytest-form tables in `internal/parallel` and `cmd/rexec/policy.go` recognize the same invocations.

## Post-review hardening (code review 2026-08-09)

- Deduplicate the pytest-form recognition/probe tables in `internal/parallel` and `cmd/rexec/policy.go` into one exported decision (design; #13).
- Read `/etc/os-release` once per provisioning command rather than in both `DetectOS` and `Provider.Detect` (design; #12).
