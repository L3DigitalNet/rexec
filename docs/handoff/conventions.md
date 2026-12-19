# Project Conventions

These notes describe how rexec has been maintained. The review tools and deployment steps apply only to the original installation.

## Quick reference

| ID | Convention |
| --- | --- |
| GO-001 | Use the root Make targets for Go tooling and verification. |
| OPS-001 | Rebuild the installed `rexec` binary before running rexec gates after a `.rexec.toml` schema addition. |
| OPS-002 | Freeze the main working tree while a cross-agent review round is running. |
| OPS-003 | Frame a worker-side listing of names the client does not control as NUL-terminated records, never as lines. |
| OPS-004 | Keep client versions aligned on hosts that run scheduled reclaim jobs. |

## GO-001 — Root Makefile owns the Go gate

Use `make go-tools`, `make go-format`, and `make go-check`; do not create a parallel Go tool installer or verification entry point.

Invoke `golangci-lint` through the repository configuration rather than ad-hoc flags. `--no-config` discards `issues.max-same-issues: 0`, and the tool's default cap of three occurrences per message then hides real findings behind an apparently complete report.

## OPS-001 — Rebuild the installed binary before rexec gates after a schema addition

When this repository's own `.rexec.toml` gains a new key (e.g. `[routing]`), an older installed `rexec` rejects it as unknown and every rexec gate fails at configuration.

Run `make build` before trusting rexec gate results whenever this config declares a key newer than the installed binary.

## OPS-002 — Freeze the main working tree during a cross-agent review round

The runner discards a round (`StateError: Repository evidence changed while the peer was running`) if any non-ignored file changes mid-round; that cost a full Codex round on 2026-08-26.

Do not integrate legs, write evidence bundles, or edit non-ignored paths while a review or delegate run is active.

## OPS-003 — NUL-frame worker-side names

Worker-side filenames can contain newlines, tabs, and surrounding spaces. In a line/TAB listing, a name such as `aaa\nvictim\t1\t0\tstamp\nzzz` can forge a row that makes an innocent sibling appear old enough for `reclaim` to remove. Trimming names can also turn `" victim "` into `"victim"` and aim cleanup at the wrong entry.

NUL cannot occur in a filename, so it keeps each name inside its own field. Emit NUL-terminated fields, split on NUL, preserve name bytes without trimming, and validate each complete name before selecting a removal target. Invalid names must remain untouched.

The rationale is recorded beside `workspaceListScript` in [reclaim.go](../../cmd/rexec/reclaim.go) (H1) and `workspaceEntriesScript` in [manage.go](../../cmd/rexec/manage.go) (M5). `TestParseWorkspaceListingRefusesForgedRows` in [reclaim_test.go](../../cmd/rexec/reclaim_test.go) preserves the forged-row regression case.

## OPS-004 — Keep scheduled reclaim compatible with the worker

The reference installation runs scheduled cleanup from a second client. When the worker contract or configuration schema changes, an outdated client can stop reclaiming storage.

For installations with scheduled cleanup, update each client and verify its version. Run `rexec reclaim --older-than 7d --dry-run` from the scheduled job’s checkout before resuming automatic cleanup.
