# Project Tasks

## Maintainer requests

- Follow the [worker guide](worker.md) on a clean Debian 13 VM outside the reference environment. The automated test uses a disposable container.
- Review first-run configuration defaults and transfer visibility against the [adoption assessment](reviews/2026-12-19-rexec-public-adoption.md).

## Engineering tasks

### From the 2026-08-26 fleet usage review

Evidence: `docs/reviews/2026-08-26-rexec-fleet-usage-review.md`.

Recommendations 1-5, 7, 8 (version-alias and history reader), 9-12, plus follow-ups, landed 2026-08-26 across 35 commits (`rev-285..rev-356`; see `docs/handoff/sessions/2026-08.md`). Remaining, owner decision pending:

- `lock.Holder` carries no hostname/boot_id (documented limitation); consider adding one.
- `warmPathEntries` (`cmd/rexec/manage.go`) duplicates `worker.Converger.entryFor`; consider exporting one shared helper.
- Pin `GOEXPERIMENT` (and consider `-buildvcs`) in `go-release-build` for cross-machine artifact reproducibility.
- Unify the binless-activation PATH rule into `worker.Converger.Activate` (rule currently lives in `cmd/rexec`, documented as a cross-file contract).

### From the 2026-10-21 bug 024 session

- `TestContainmentBoundsARegularFileSwappedForAFifoAfterTheLstat` flaked twice (holder status -1, not 71) under `make go-check`; it passes alone.
  - Suspected cause: the probe `timeout` and the ALRM watchdog share one deadline, so a late ALRM can arrive after `trap - ALRM`.

## Post-review hardening (code review 2026-08-09)

- Deduplicate the pytest-form tables in `internal/parallel` and `cmd/rexec/policy.go` into one exported decision (design; parity is proven; #13).
- Read `/etc/os-release` once per provisioning command rather than in `DetectOS`, `Provider.Detect`, and the `doctor` OS check (design; #12).
