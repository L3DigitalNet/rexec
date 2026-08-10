# Project Status

## Current snapshot

- `rexec` v0.1.3 is released via the self-hosted workflow; linux-amd64/darwin-arm64 binaries and `SHA256SUMS` are verified.
- The full CLI and failure matrix is live-verified on `rexec` (Debian 13, 40 CPUs), including provisioning, transport loss, logging, and cleanup.
- Installed for use: `laptop` has `~/.local/bin/rexec` symlinked to this repo's `bin/rexec` (clone+symlink install model).
- Eleven `internal/*` packages plus `cmd/rexec` implement the full CLI surface; see `docs/handoff/architecture.md`.
- Debian/apt provisioning with OS-detected provider dispatch was added alongside the existing Fedora/dnf5 provider.
- CLI surface: run/`--shell`, `setup [--check|--upgrade]`, `doctor`, `sync`, `path`, `clean [--cache|--all]`, self-sufficient help, `config init`.
- Documented policy flags and exit codes remain part of the CLI contract; see `docs/usage.md`.
- Repo-local logs use rotating `history.jsonl` plus append-only correlated `diagnostics.log`; records include phases, reasons, outcomes, and timings.
- The race-enabled suite is green; package coverage ranges from 81.2% (`internal/runlog`) to 100%.
- legacy tooling 5.17.0 is adopted with ADR, Markdown Tooling, Project Spec, CLI Documentation, and maintainer handoff.
- The Go tooling lane uses Go 1.26.5, Make targets, golangci-lint 2.12.2, and govulncheck 1.6.0.
- The two canonical target specs pass strict validation and converged in cross-agent review with advisories.
- One validated format-3 draft plan coordinates both specs and passed cross-agent review with one low advisory.
- The plan remains unpromoted and implementation has not started.
- The legacy single-file specification is fully superseded; `docs/usage.md` still documents the built v0.1.3 CLI.
- AC-32 Debian parity is live-verified (apt install of ccache on a Debian 13 target); all acceptance criteria now pass on live hardware.
- Released review fixes harden SSH/config boundaries, canonical path containment, execution logs, cancellation, and concurrent logging.
- A full-codebase Go style review closed twelve findings; the stuttering `remote.RemoteCommand` is now `remote.Command`.
- `golangci-lint` enables `modernize`, so the Go gate covers `min`/`max`, `maps.Copy`, and `strings.SplitSeq` idioms.
- Runnable `Example` functions document `shell.Quote`, `parallel.Transform`, `safety.ValidateUnderRoot`, and `ValidateRelativeArtifact`.
- `doctor` parses `/etc/os-release` instead of sourcing it, so no rexec path evaluates remote file content as shell.
- The built-in host and generated config default to `rexec`; `docs/usage.md` and embedded help match the live-tested behavior.
- The installed clean `v0.1.3` binary passed a final live `rexec` smoke and doctor check after the full dirty-tree E2E matrix.
- `docs/designs/2026-08-09-lxc-toolchain-environments-design.md` is approved and formalized by the two target specifications.
- The target selects mandatory root config, remote-only execution, pinned mise, shared exact tools, and diagnostic dependency/Git boundaries.
- The target is not implemented; usage documentation, worker baseline, CLI, and adopting repository configs remain on the v0.1.3 contract.
