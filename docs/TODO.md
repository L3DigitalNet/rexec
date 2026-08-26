# Project Tasks

## User tasks

Add maintainer requests here with a link to the related issue.

## Agent tasks

### From the 2026-08-26 fleet usage review

Evidence: `docs/reviews/2026-08-26-rexec-fleet-usage-review.md`.

- Absorb rsync exit 24 in the git-context pass (`internal/sync/gitcontext.go:325`) as `Converge` already does.
  - The "append-only" comment is wrong: that pass ships `--include=/refs/***`, and refs are deleted by ordinary Git operations.
  - A concurrent `git branch -d` or `git worktree remove` therefore kills an unrelated remote gate at exit 22.
  - Observed six times; twice the caller piped through `tail` and recorded `EXIT=0` for a gate that never ran.
- Emit one stderr line when the workspace lock is not immediately available (`cmd/rexec/run.go:143-160`).
  - Name the holding invocation ID. One record shows a 1.4 s command waiting 45 minutes in silence.
- Time the `git_context` phase into telemetry (`cmd/rexec/run.go:194-196`).
  - It is the only phase with no `*_ms` field; a median 7.4 s per invocation is currently unattributed.
- Name the non-converging paths in the exit-22 diagnostic, and stop calling the condition a "source tree" change.
  - Serves issues #9 and #10 directly; the current wording sends agents to a clean `git status`.
- Restore actionable content to the exit-127 message without restoring the false blame (`cmd/rexec/run.go:630-644`).
  - State whether `argv[0]` is a mirror-relative path and whether it exists in the mirror.
- Extend the auto-parallel recognizer to `uv run coverage run -m pytest` (`internal/parallel/transform.go:123-135`).
  - A confirmed blind spot rather than a documented exclusion, unlike `go` and `cargo`.
- Alias `rexec version` to `--version`, and consider a `rexec history` reader.
  - Agents guessed at both and fell back to `tail -c` on the raw log.
- Consider a preflight check cross-referencing argv against `[tools]` and the worker PATH.
  - Would make a missing tool a `not ready` verdict rather than a mid-run exit 127.
- Consider compiled or worker-supplied defaults for `[remote] host` and the Debian package baseline.
  - All 30 adopting repositories set the same host; 29 of 30 carry the same 38-entry package list byte-identically.
- Revise `docs/usage.md` and `README.md:24` for v0.3.0; both still describe the v0.2.0 release.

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
