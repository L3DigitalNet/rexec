# Project Status

## Current snapshot

- `rexec` v0.3.0 is released and installed: schema-1 root config, remote-only lifecycle, exact-tool convergence with honest receipts.
- All 28 fleet repositories migrated in the 2026-08-10 cutover; rollback assets retained.
- The full CLI and failure matrix is live-verified on `rexec` (Debian 13, 40 CPUs), including provisioning, transport loss, logging, and cleanup.
- Installed for use: `laptop` has `~/.local/bin/rexec` symlinked to this repo's `bin/rexec` (clone+symlink install model).
- Thirteen `internal/*` packages plus `cmd/rexec` implement the full CLI surface (new: `internal/worker` protocol/transaction); see `docs/handoff/architecture.md`.
- Debian/apt provisioning with OS-detected provider dispatch was added alongside the existing Fedora/dnf5 provider.
- CLI surface: run/`--shell`, `setup [--check|--upgrade]`, `doctor`, `sync`, `path`, `clean [--cache|--all]`, self-sufficient help, `config init`.
- Documented policy flags and exit codes remain part of the CLI contract; see `docs/usage.md`.
- Repo-local logs use rotating `history.jsonl` plus append-only correlated `diagnostics.log`; records include phases, reasons, outcomes, and timings.
- The race-enabled suite is green; package coverage ranges from 81.2% (`internal/runlog`) to 100%.
- legacy tooling 5.19.0 is adopted with ADR 1.6, Markdown Tooling 1.15, Project Spec 1.9, CLI Documentation 1.6, and maintainer handoff 1.12.
- The Go tooling lane uses Go 1.26.5, Make targets, golangci-lint 2.12.2, and govulncheck 1.6.0.
- The format-3 plan `docs/plans/2026-08-09-rexec-v0-2.md` executed to completion (T1-T13, five live-discovered corrections).
- Release evidence lives under `docs/evidence/rexec-v0.2/`.
- A fleet usage review of 1,421 telemetry records and 4,468 agent invocations is published at `docs/reviews/2026-08-26-rexec-fleet-usage-review.md`.
- The review's source defect (git-context aborting on rsync exit 24) and diagnostic gaps 1-5, 7 were fixed 2026-08-26.
- Version-alias 8 was also fixed 2026-08-26; remaining recommendations are owner-decision items in `docs/TODO.md`.
- Observed economics: 68.5% of completed invocations run under five seconds at a 4.7:1 transport-to-work ratio, while the top 1% consume 72.1% of remote execution time.
- The worker runs the v0.2 worker baseline (pinned mise 2026.8.3, store-v1); rollback is the manifest-removal switch per the operations runbook.
- `docs/usage.md` documents the CLI, migration, and coupled cutover/rollback; revised 2026-08-26 to name v0.3.0.
- The installed `~/.local/bin/rexec` symlink now reports `v0.3.0-17-grev-166`, a dev build past the v0.3.0 tag.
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
