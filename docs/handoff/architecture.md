# Architecture

## Component map

- `go.mod` defines the `rexec` module and toolchain.
- `Makefile` is the canonical Go command owner; editor and CI entry points delegate to it.
- `cmd/rexec` is the CLI entry point: argument parsing, subcommand dispatch, exit-code classification.

## Package structure

- `internal/shell` — encodes argument values for safe inclusion in a remote POSIX shell command.
- `internal/safety` — validates remote (POSIX) paths before they are used in commands.
- `internal/workspace` — discovers the local repository that a rexec invocation runs against.
- `internal/lock` — cross-process advisory file lock guarding a remote workspace.
  - A `<lock>.holder` sidecar attributes a busy lock best-effort (live pid, unchanged sidecar); surfaced by `rexec status`.
- `internal/config` — loads and merges rexec's typed TOML configuration.
- `internal/parallel` — decides remote concurrency, including argv rewriting for `--jobs`.
- `internal/exec` — runs external commands (ssh, rsync, and local fallback processes).
- `internal/remote` — the SSH transport that runs a local intent as a remote command.
- `internal/sync` — mirrors the authoritative local repository onto the remote workspace.
  - Nested linked Git worktrees are auto-excluded from the mirror; discovery failure fails closed with exit 21.
- `internal/provision` — converges the remote host to rexec's declared package/tool baseline; dispatches per-OS to Fedora (`dnf5`) and Debian/Ubuntu (`apt-get`) providers.
- `internal/runlog` — writes rotating history and append-only correlated diagnostics under `.rexec/`, governed by `[logging]` config.
  - `rexec history [--last N] [--json]` reads the newest records across rotation; `--json` emits records verbatim.
- CLI: `rexec status` reports locally (no worker contact, no mutation); `rexec routing` prints the declared `[routing]` table.
