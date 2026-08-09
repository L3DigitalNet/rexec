# Project Status

## Current snapshot

- `rexec` v0.1.1 is released (tags `v0.1.0`, `v0.1.1`) via the self-hosted release workflow; linux-amd64/darwin-arm64 binaries and `SHA256SUMS` are verified.
- Live-verified end-to-end on `worker` across two passes: exit-code and completion-tracking behavior, and `ccache` install with confirmed idempotence.
- Installed for use: `laptop` has `~/.local/bin/rexec` symlinked to this repo's `bin/rexec` (clone+symlink install model).
- Twelve `internal/*` packages plus `cmd/rexec` implement the full CLI surface; see `docs/handoff/architecture.md`.
- Debian/apt provisioning with OS-detected provider dispatch was added alongside the existing Fedora/dnf5 provider.
- CLI surface: run/`--shell`, `setup [--check|--upgrade]`, `doctor`, `sync`, `path`, `clean [--cache|--all]`, self-sufficient help, `config init`.
- Documented policy flags and exit codes remain part of the CLI contract; see `docs/usage.md`.
- Repo-local execution logging under `.rexec/` (`history.jsonl` + `last-run.log`), governed by `[logging]` config and mandatory sync exclusion.
- Aggregate test coverage is 96.5% (`go test ./... -coverprofile`), all packages green, floor 90.2% (`internal/workspace`).
- legacy tooling 5.17.0 is adopted with ADR, Markdown Tooling, Project Spec, CLI Documentation, and maintainer handoff.
- The Go tooling lane uses Go 1.26.5, Make targets, golangci-lint 2.12.2, and govulncheck 1.6.0.
- `docs/remote-execution.md` is a living specification (AC-30..34 added) with per-criterion live-verification status against `worker`.
- No canonical Project Spec conversion has started; `docs/usage.md` documents the built CLI.
- Deferred: the Debian-host install half of AC-32 — a dedicated Debian 13 target (40 CPUs) now exists but has not yet been formally re-run against it — and optional §19 history metadata logging.
