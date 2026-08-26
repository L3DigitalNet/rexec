# Project Conventions

## Quick reference

| ID | Convention |
| --- | --- |
| GO-001 | Use the root Make targets for Go tooling and verification. |
| OPS-001 | Rebuild the installed `rexec` binary before running rexec gates after a `.rexec.toml` schema addition. |

## Numbered conventions

### GO-001 — Root Makefile owns the Go gate

Use `make go-tools`, `make go-format`, and `make go-check`; do not create a parallel Go tool installer or verification entry point.

Invoke `golangci-lint` through the repository configuration rather than ad-hoc flags. `--no-config` discards `issues.max-same-issues: 0`, and the tool's default cap of three occurrences per message then hides real findings behind an apparently complete report.

### OPS-001 — Rebuild the installed binary before rexec gates after a schema addition

When this repository's own `.rexec.toml` gains a new optional key (e.g. `[routing]`), an already-installed older `rexec` binary rejects it as an unknown schema-1 key, and every rexec gate fails at configuration.

Run `make build` to rebuild `bin/rexec` (and refresh the clone+symlink install) before trusting rexec gate results whenever this repository's own config declares a schema key newer than the installed binary.
