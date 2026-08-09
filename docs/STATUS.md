# Project Status

## Current snapshot

- `rexec` is a Go CLI for SSH/rsync execution on `worker` with local authority and safe local fallback; v1 is complete and builds with `go build ./cmd/rexec`, with all tests green.
- Ten `internal/*` packages plus `cmd/rexec` implement the full CLI surface; see `docs/handoff/architecture.md` for the package list.
- CLI surface: run/`--shell`, `setup [--check|--upgrade]`, `doctor`, `sync`, `path`, `clean [--cache|--all]`, documented policy flags and exit codes.
- legacy tooling 5.17.0 is adopted with ADR, Markdown Tooling, Project Spec, CLI Documentation, and maintainer handoff.
- The Go tooling lane uses Go 1.26.5, Make targets, golangci-lint 2.12.2, and govulncheck 1.6.0.
- The existing house-format specification remains at `docs/remote-execution.md`; no canonical Project Spec conversion has started. `docs/usage.md` documents the built CLI.
- Deferred: live provisioning against a real `worker` host and end-to-end acceptance runs, and optional §19 history metadata logging.
