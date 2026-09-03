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
- Operator reclaim-cadence item retired 2026-09-01: v0.6.0 (#16 dedup) ends the storage growth this stopgap covered; `reclaim` remains for idle cleanup only.

### From v0.6.0 (GitHub #16, #17), released and deployed 2026-09-01

- Worker hygiene: golangci-lint's shared cache can replay another workspace's findings into a rexec Go gate; `cache clean` on the worker clears it.

### From the 2026-09-02 rename and worker capacity remediation

- GitHub #21 (OPEN, `enhancement`): give `clean --all` a machine-readable removal outcome instead of exit 0 on a retained in-use workspace.
  - Also: let `reclaim` target a workspace by name.
  - Now load-bearing, not just nice-to-have: sample-config `external-revision`'s teardown fix detects retention by prose-matching `clean --all` output.
  - #21 would remove the need for that prose match.
- The orphan-producing leak's durable fix landed in the separate `sample-config` repository (`external-revision`, pushed), not here.
  - Releases the worker workspace before removing a leg worktree, never trusts exit 0, tombstones an unproven removal.
  - See `docs/handoff/bugs/014-orphaned-worktree-workspaces-outran-reclaim.md` for the underlying analysis.
- VS Code Project Manager entry repointed to `/home/dev/projects/rexec`.
  - Needs user verification after closing the editor, in case the extension rewrites the file on exit.

### From the example-org website bootstrap (GitHub #22-#23)

- GitHub #22: allow repositories to extend the compiled Debian package baseline without duplicating all baseline packages.
- GitHub #23: support immutable Git-sourced Python CLIs in exact `[tools]` declarations.

## Post-review hardening (code review 2026-08-09)

- Deduplicate the pytest-form recognition/probe tables in `internal/parallel` and `cmd/rexec/policy.go` into one exported decision (design; #13).
- Read `/etc/os-release` once per provisioning command rather than in `DetectOS`, `Provider.Detect`, and the `doctor` OS check (design; #12).
- Adopt `errors.AsType` across the thirty `errors.As` sites once the pinned `golangci-lint` bundles an x/tools that can verify it.
