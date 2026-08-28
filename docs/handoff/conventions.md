# Project Conventions

## Quick reference

| ID | Convention |
| --- | --- |
| GO-001 | Use the root Make targets for Go tooling and verification. |
| OPS-001 | Rebuild the installed `rexec` binary before running rexec gates after a `.rexec.toml` schema addition. |
| OPS-002 | Freeze the main working tree while a cross-agent review round is running. |
| OPS-003 | Frame a worker-side listing of names the client does not control as NUL-terminated records, never as lines. |

## Numbered conventions

### GO-001 — Root Makefile owns the Go gate

Use `make go-tools`, `make go-format`, and `make go-check`; do not create a parallel Go tool installer or verification entry point.

Invoke `golangci-lint` through the repository configuration rather than ad-hoc flags. `--no-config` discards `issues.max-same-issues: 0`, and the tool's default cap of three occurrences per message then hides real findings behind an apparently complete report.

### OPS-001 — Rebuild the installed binary before rexec gates after a schema addition

When this repository's own `.rexec.toml` gains a new key (e.g. `[routing]`), an older installed `rexec` rejects it as unknown and every rexec gate fails at configuration.

Run `make build` before trusting rexec gate results whenever this config declares a key newer than the installed binary.

### OPS-002 — Freeze the main working tree during a cross-agent review round

The runner discards a round (`StateError: Repository evidence changed while the peer was running`) if any non-ignored file changes mid-round; that cost a full Codex round on 2026-08-26.

Do not integrate legs, write evidence bundles, or edit non-ignored paths while a review or delegate run is active.
