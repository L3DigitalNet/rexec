# Project Tasks

## User tasks

Add maintainer requests here with a link to the related issue.

## Agent tasks

- Convert `docs/remote-execution.md` to a canonical Project Spec only after a reviewed mapping preserves its existing requirements and intent.
- Run live provisioning and end-to-end acceptance checks against a real `worker` host; v1 was built and tested without one.
- Consider implementing optional spec §19 execution history metadata under `~/.local/state/rexec/history/` (not required for v1).
- Refine the failure taxonomy so pre-command control operations (`EnsureDirs`, probes) do not report `TransportAfterStart` "completion unknown" when no user command has started.
- Add a test enforcing agreement between the pytest-form tables in `internal/parallel/transform.go` and `cmd/rexec/policy.go`, which must recognize the same invocations.
- Consider strict unknown-key rejection in `config.Load` so a misspelled configuration key fails loudly (spec §27.8 SHOULD).
