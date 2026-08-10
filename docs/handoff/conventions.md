# Project Conventions

## Quick reference

| ID     | Convention                                                 |
| ------ | ---------------------------------------------------------- |
| GO-001 | Use the root Make targets for Go tooling and verification. |

## Numbered conventions

### GO-001 — Root Makefile owns the Go gate

Use `make go-tools`, `make go-format`, and `make go-check`; do not create a parallel Go tool installer or verification entry point.

Invoke `golangci-lint` through the repository configuration rather than ad-hoc flags. `--no-config` discards `issues.max-same-issues: 0`, and the tool's default cap of three occurrences per message then hides real findings behind an apparently complete report.
