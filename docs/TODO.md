# Project Tasks

## User tasks

Add maintainer requests here with a link to the related issue.

## Agent tasks

- Fix issue #7: `[project.requirements]` cannot declare a `{remote_state}`-rooted dependency path even though the `[env]` example recommends that layout.
- Fix issue #8: the worktree `.git` pointer FILE still syncs to the mirror when `git_context` is off (directory-only exclude shape gap; low severity).
- Migration commit inventory: `docs/evidence/rexec-v0.2/external-checkpoints.md` (all listed repositories are now published).
- Fix `rexec help parallel` to list the `py.test` alias in "Recognized forms" (cmd/rexec/policy.go:316, internal/parallel/transform.go:117).
  - docs/usage.md already documents the alias; only the embedded help text is missing it.
  - Requires a help.go edit and a rebuild past the tagged v0.2.0 bytes.
- Fix the host root umask 0027 defect breaking CLI unprivileged `pct create`/`start` (recorded in EV-001).
- Harden operations `worker-baseline.sh` to chmod its parent directories explicitly.
- Strike Darwin/arm64 from SPEC-IUFN NFR-005's platform matrix at the next spec revision (owner permanently waived macOS; deviation recorded in EV-002).
- Pin `GOEXPERIMENT` (and consider `-buildvcs`) in `go-release-build` for cross-machine artifact reproducibility.
- Unify the binless-activation PATH rule into `worker.Converger.Activate` (rule currently lives in `cmd/rexec`, documented as a cross-file contract).
- Add a test that the pytest-form tables in `internal/parallel` and `cmd/rexec/policy.go` recognize the same invocations.

## Post-review hardening (code review 2026-08-09)

- Deduplicate the pytest-form recognition/probe tables in `internal/parallel` and `cmd/rexec/policy.go` into one exported decision (design; #13).
- Read `/etc/os-release` once per provisioning command rather than in `DetectOS`, `Provider.Detect`, and the `doctor` OS check (design; #12).
- Adopt `errors.AsType` across the thirty `errors.As` sites once the pinned `golangci-lint` bundles an x/tools that can verify it.
