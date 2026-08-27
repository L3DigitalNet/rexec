# Project Tasks

## User tasks

Add maintainer requests here with a link to the related issue.

## Agent tasks

### From the 2026-08-26 fleet usage review

Evidence: `docs/reviews/2026-08-26-rexec-fleet-usage-review.md`.

Recommendations 1-5, 7, 8 (version-alias and history reader), 9-12, plus follow-ups, landed 2026-08-26 across 35 commits (`rev-285..rev-356`; see `docs/handoff/sessions/2026-08.md`). Remaining, owner decision pending:

- `lock.Holder` carries no hostname/boot_id (documented limitation); consider adding one.
- `warmPathEntries` (`cmd/rexec/manage.go`) duplicates `worker.Converger.entryFor`; consider exporting one shared helper.
- Fleet rollout: 29 repos can drop duplicated `[remote] host`/`[provision.debian] packages` lines once every caller runs a client that knows the new keys.
- Rollout order is binary before config: older binaries reject `[routing]` and `[project].executables` and require an explicit `[remote].host`.
  - Not done this session; each repo's own change.
- `legacy spec checker validate docs/specs/rexec-tool.md` fails `SV-APX-FULLONLY`: Appendix C is Full-profile-only under the declared `standard` profile.
  - Resolve by widening the profile in `the old tool configuration`, moving Appendix C out of the affected section, or filing a package exception — owner decision.
- Worker residue is workspaces never cleaned, or cleaned only with the default variant (`--cache` also keeps the workspace directory); `clean --all` removes the directory itself, pinned by tests 2026-08-27 (GitHub #13's premise — that `--all` left it behind — was wrong). Reclaiming orphaned workspaces no repository still claims is `rexec reclaim` (GitHub #14), landed 2026-08-27; see `docs/usage.md`'s `rexec reclaim` section.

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
