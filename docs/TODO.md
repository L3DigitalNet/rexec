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
  - This is why the `Validate project specs` CI workflow is red on `main`; failing since 2026-08-27 (`rev-269`), unrelated to any change since.
  - Resolve by widening the profile in `the old tool configuration`, moving Appendix C out of the affected section, or filing a package exception — owner decision.
- Migration commit inventory: `docs/evidence/rexec-v0.2/external-checkpoints.md` (all listed repositories are now published).
- Fix the host root umask 0027 defect breaking CLI unprivileged `pct create`/`start` (recorded in EV-001).
- Harden operations `worker-baseline.sh` to chmod its parent directories explicitly.
- Pin `GOEXPERIMENT` (and consider `-buildvcs`) in `go-release-build` for cross-machine artifact reproducibility.
- Unify the binless-activation PATH rule into `worker.Converger.Activate` (rule currently lives in `cmd/rexec`, documented as a cross-file contract).
- Add a test that the pytest-form tables in `internal/parallel` and `cmd/rexec/policy.go` recognize the same invocations.

### From the v0.5.0 release (2026-08-27, GitHub #12-#15)

- Worker-side tmpfs caps for worker depend on `private deployment record`; not resolvable in this repository.
- Establish an operator cadence for running `rexec reclaim` (idle-workspace sweep); no schedule exists yet.

### From the #16 git-context deduplication work (2026-08-31)

- Implement FR-029 for v0.6.0: hardlink a per-common-directory context reference; see MS-8 and the v0.6.0 Definition of Done in the spec.
- FR-029 acceptance owes an adversarial fixture where one repository's canonical root equals another's canonical Git common directory.
- Every Git-context surface must carry FR-029's narrowed-boundary wording before v0.6.0 ships; the spec's DoD enumerates the five surfaces.
- GitHub #17: specify the worker-visible exclusion protocol for `reclaim` versus in-progress synchronization; six constraints are recorded on the issue.
- Worker hygiene: golangci-lint's shared cache can replay another workspace's findings into a rexec Go gate; `cache clean` on the worker clears it.

## Post-review hardening (code review 2026-08-09)

- Deduplicate the pytest-form recognition/probe tables in `internal/parallel` and `cmd/rexec/policy.go` into one exported decision (design; #13).
- Read `/etc/os-release` once per provisioning command rather than in `DetectOS`, `Provider.Detect`, and the `doctor` OS check (design; #12).
- Adopt `errors.AsType` across the thirty `errors.As` sites once the pinned `golangci-lint` bundles an x/tools that can verify it.
