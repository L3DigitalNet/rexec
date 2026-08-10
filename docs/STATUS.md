# Project Status

## Current snapshot

- `rexec` v0.1.2 is released via the self-hosted release workflow; linux-amd64/darwin-arm64 binaries and `SHA256SUMS` are verified.
- Live-verified end-to-end on `worker` across two passes: exit-code and completion-tracking behavior, and `ccache` install with confirmed idempotence.
- Installed for use: `laptop` has `~/.local/bin/rexec` symlinked to this repo's `bin/rexec` (clone+symlink install model).
- Twelve `internal/*` packages plus `cmd/rexec` implement the full CLI surface; see `docs/handoff/architecture.md`.
- Debian/apt provisioning with OS-detected provider dispatch was added alongside the existing Fedora/dnf5 provider.
- CLI surface: run/`--shell`, `setup [--check|--upgrade]`, `doctor`, `sync`, `path`, `clean [--cache|--all]`, self-sufficient help, `config init`.
- Documented policy flags and exit codes remain part of the CLI contract; see `docs/usage.md`.
- Repo-local execution logging under `.rexec/` (`history.jsonl` + `last-run.log`), governed by `[logging]` config and mandatory sync exclusion.
- The race-enabled suite is green; package coverage ranges from 83.2% (`internal/runlog`) to 100%.
- legacy tooling 5.17.0 is adopted with ADR, Markdown Tooling, Project Spec, CLI Documentation, and maintainer handoff.
- The Go tooling lane uses Go 1.26.5, Make targets, golangci-lint 2.12.2, and govulncheck 1.6.0.
- `docs/specs/remote-execution.md` is a living specification (AC-30..35 added) with per-criterion live-verification status against `worker`.
- No canonical Project Spec conversion has started; `docs/usage.md` documents the built CLI.
- AC-32 Debian parity is live-verified (apt install of ccache on a Debian 13 target); all acceptance criteria now pass on live hardware.
- Unreleased review fixes harden SSH/config boundaries, canonical path containment, execution logs, cancellation, and concurrent logging.
- A full-codebase Go style review closed twelve findings; the stuttering `remote.RemoteCommand` is now `remote.Command`.
- `golangci-lint` enables `modernize`, so the Go gate covers `min`/`max`, `maps.Copy`, and `strings.SplitSeq` idioms.
- Runnable `Example` functions document `shell.Quote`, `parallel.Transform`, `safety.ValidateUnderRoot`, and `ValidateRelativeArtifact`.
- `doctor` parses `/etc/os-release` instead of sourcing it, so no rexec path evaluates remote file content as shell.
- The source fixes are verified without rebuilding `bin/rexec`; that persistent binary remains deferred while another repository is using it.
