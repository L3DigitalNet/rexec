# Project Tasks

## User tasks

Add maintainer requests here with a link to the related issue.

## Agent tasks

### From the 2026-08-26 fleet usage review

Evidence: `docs/reviews/2026-08-26-rexec-fleet-usage-review.md`.

Recommendations 1, 2, 3, 4, 5, 7, and the version-alias half of 8, plus the help-parallel item below, landed 2026-08-26 (commits `rev-041`, `rev-014`, `rev-275`, `rev-107`, `rev-084`, `rev-182`, `rev-242`, `rev-166`). Remaining, owner decision pending:

- Add a `rexec history` reader (rec 8's other half, deferred; agents fell back to `tail -c` on the raw log).
- Consider a preflight check cross-referencing argv against `[tools]` and the worker PATH (rec 6/13).
  - Would make a missing tool a `not ready` verdict rather than a mid-run exit 127; needs a requirements contract.
- Consider compiled or worker-supplied defaults for `[remote] host` and the Debian package baseline (rec 9).
  - All 30 adopting repositories set the same host; 29 of 30 carry the same 38-entry package list byte-identically.
- Consider routing/classification support in `.rexec.toml` (rec 10).
- Consider per-worktree workspaces (rec 11).
- Consider exposing the lock queue, e.g. via the lock-wait notice landed 2026-08-26 (rec 12).
- New: consider a `[sync] exclude` entry for this repo's own `.claude/` and `.workflow/` directories.
- New: extend the 2026-08-26 lock-wait notice to `rexec sync`; `cmd/rexec/manage.go` still calls plain `lock.Acquire`.
- New: the exit-22 diagnostic's path list can include informative, non-itemized rsync lines.
  - Example: `delete non-empty directory: <path>`; consider filtering such lines out.

- Migration commit inventory: `docs/evidence/rexec-v0.2/external-checkpoints.md` (all listed repositories are now published).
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
