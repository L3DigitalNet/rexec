# Project Tasks

## User tasks

Add maintainer requests here with a link to the related issue.

## Agent tasks

### From the 2026-08-26 fleet usage review

Evidence: `docs/reviews/2026-08-26-rexec-fleet-usage-review.md`.

Recommendations 1-5, 7, 8 (version-alias and history reader), 9-12, plus follow-ups, landed 2026-08-26 across 35 commits (`rev-285..rev-356`; see `docs/handoff/sessions/2026-08.md`). Remaining, owner decision pending:

- `lock.Holder` carries no hostname/boot_id (documented limitation); consider adding one.
- `warmPathEntries` (`cmd/rexec/manage.go`) duplicates `worker.Converger.entryFor`; consider exporting one shared helper.
- Fleet rollout: 29 repos could now drop their duplicated `[remote] host`/`[provision.debian] packages` lines, and every caller of a repository must install the client that understands the new optional keys before that repository's configuration adopts them (older binaries reject `[routing]` and `[project].executables` as unknown, and require an explicit `[remote].host`).
  - Not done this session; each repo's own change.
- Consider cutting v0.4.0: schema is still 1, but the new optional keys are a fleet-rollout hazard for older binaries; note this in the release decision.
- `legacy spec checker validate docs/specs/rexec-tool.md` fails `SV-APX-FULLONLY`: Appendix C is a Full-profile-only section, but this repository's `the old tool configuration` declares `project-spec.config.default_profile = "standard"`. Resolve by widening the declared profile, restructuring Appendix C out of the affected section, or filing a package-level exception — owner decision.

- Migration commit inventory: `docs/evidence/rexec-v0.2/external-checkpoints.md` (all listed repositories are now published).
- Fix the host root umask 0027 defect breaking CLI unprivileged `pct create`/`start` (recorded in EV-001).
- Harden operations `worker-baseline.sh` to chmod its parent directories explicitly.
- Pin `GOEXPERIMENT` (and consider `-buildvcs`) in `go-release-build` for cross-machine artifact reproducibility.
- Unify the binless-activation PATH rule into `worker.Converger.Activate` (rule currently lives in `cmd/rexec`, documented as a cross-file contract).
- Add a test that the pytest-form tables in `internal/parallel` and `cmd/rexec/policy.go` recognize the same invocations.

## Post-review hardening (code review 2026-08-09)

- Deduplicate the pytest-form recognition/probe tables in `internal/parallel` and `cmd/rexec/policy.go` into one exported decision (design; #13).
- Read `/etc/os-release` once per provisioning command rather than in `DetectOS`, `Provider.Detect`, and the `doctor` OS check (design; #12).
- Adopt `errors.AsType` across the thirty `errors.As` sites once the pinned `golangci-lint` bundles an x/tools that can verify it.
