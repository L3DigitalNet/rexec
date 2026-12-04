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
- Migration commit inventory: `docs/evidence/rexec-v0.2/external-checkpoints.md` (all listed repositories are now published).
- Fix the host root umask 0027 defect breaking CLI unprivileged `pct create`/`start` (recorded in EV-001).
- Harden operations `worker-baseline.sh` to chmod its parent directories explicitly.
- Pin `GOEXPERIMENT` (and consider `-buildvcs`) in `go-release-build` for cross-machine artifact reproducibility.
- Unify the binless-activation PATH rule into `worker.Converger.Activate` (rule currently lives in `cmd/rexec`, documented as a cross-file contract).

### From the v0.5.0 release (2026-08-27, GitHub #12-#15)

- Operator reclaim-cadence item retired 2026-09-01: v0.6.0 (#16 dedup) ends the storage growth this stopgap covered; `reclaim` remains for idle cleanup only.

### From the 2026-10-21 bug 024 session

- `TestContainmentBoundsARegularFileSwappedForAFifoAfterTheLstat` flaked twice (holder status -1, not 71) under `make go-check`; it passes alone.
  - Suspected cause: the probe `timeout` and the ALRM watchdog share one deadline, so a late ALRM can arrive after `trap - ALRM`.

### From the 2026-12-04 session

- Owner: decide when to install or release the GitHub #25 build from `main` (`rev-179` or later); laptop still runs `v0.9.0-67-grev-110`.
  - Install with `make build VERSION=$(git describe --tags --always)` (worker builds need explicit `VERSION=`); rollback is the previous binary.
- GitHub #27: an abandoned cold install holds the worker lock until its deadline, because sshd sends no SIGHUP on channel loss.
  - Needs a SPEC-8T82 FR-007 revision before code; evidence in `docs/evidence/issue-25-transport/live-acceptance.md`.
- Re-copy the laptop `v0.9.0-67-grev-110` install to the build host's `/usr/local/bin/rexec` per OPS-004; it still runs `v0.9.0-63-grev-339`.

### External follow-through

- VS Code Project Manager entry repointed to `/home/dev/projects/rexec`.
  - Needs user verification after closing the editor, in case the extension rewrites the file on exit.

## Post-review hardening (code review 2026-08-09)

- Deduplicate the pytest-form tables in `internal/parallel` and `cmd/rexec/policy.go` into one exported decision (design; parity is proven; #13).
- Read `/etc/os-release` once per provisioning command rather than in `DetectOS`, `Provider.Detect`, and the `doctor` OS check (design; #12).
