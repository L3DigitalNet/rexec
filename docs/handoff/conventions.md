# Project Conventions

Use the [contribution guide](../../CONTRIBUTING.md) for local development. The worker and scheduled cleanup guidance applies only if you use those features.

## Quick reference

| ID | Convention |
| --- | --- |
| GO-001 | Use the root Make targets for Go tooling and verification. |
| OPS-001 | Check the client version before using new configuration keys. |
| OPS-002 | Verify that review findings apply to the version being changed. |
| OPS-003 | Frame a worker-side listing of names the client does not control as NUL-terminated records, never as lines. |
| OPS-004 | Keep client versions aligned on hosts that run scheduled reclaim jobs. |

## GO-001 — Root Makefile owns the Go gate

Use `make go-tools`, `make go-format`, and `make go-check`; do not create a parallel Go tool installer or verification entry point.

Invoke `golangci-lint` through the repository configuration rather than ad-hoc flags. `--no-config` discards `issues.max-same-issues: 0`, and the tool's default cap of three occurrences per message then hides real findings behind an apparently complete report.

## OPS-001 — Check client compatibility

Older clients reject unknown configuration keys. Before adopting a new key, check `rexec --version` on each client that reads the file. Install a compatible version and verify the result with `rexec config show`. For a local build, use `make build` and run `./bin/rexec config show` explicitly.

## OPS-002 — Check the reviewed version

Record the commit or working tree changes that a review covers. If the code changes during review, compare the affected lines with the reviewed version before applying findings.

## OPS-003 — NUL-frame worker-side names

Worker-side filenames can contain newlines, tabs, and surrounding spaces. In a line/TAB listing, a name such as `aaa\nvictim\t1\t0\tstamp\nzzz` can forge a row that makes an innocent sibling appear old enough for `reclaim` to remove. Trimming names can also turn `" victim "` into `"victim"` and aim cleanup at the wrong entry.

NUL cannot occur in a filename, so it keeps each name inside its own field. Emit NUL-terminated fields, split on NUL, preserve name bytes without trimming, and validate each complete name before selecting a removal target. Invalid names must remain untouched.

The rationale is recorded beside `workspaceListScript` in [reclaim.go](../../cmd/rexec/reclaim.go) (H1) and `workspaceEntriesScript` in [manage.go](../../cmd/rexec/manage.go) (M5). `TestParseWorkspaceListingRefusesForgedRows` in [reclaim_test.go](../../cmd/rexec/reclaim_test.go) preserves the forged-row regression case.

## OPS-004 — Keep scheduled reclaim compatible with the worker

When the worker contract or configuration schema changes, an outdated client can stop reclaiming storage.

For installations with scheduled cleanup, update each client and verify its version. Run `rexec reclaim --older-than 7d --dry-run` from the scheduled job’s checkout before resuming automatic cleanup.
