# remote-execution

`rexec` runs a repository's own commands on a spare LAN workstation or server instead of your laptop: it syncs the working tree over `rsync`, runs the command over `ssh` with the remote host's full CPU count, streams output back live, and exits with the command's own status. When the remote host is unreachable, it falls back to running the command locally, so a single invocation works the same whether the host is up or not.

The result is a heavier dev loop, such as a full test suite or a parallel build, off your local machine without a bespoke remote-execution setup: `rexec` drops into VS Code tasks and coding-agent tool calls as an ordinary shell command.

## Quick start

Install the CLI by cloning and building, then symlinking the binary onto your `PATH`:

```bash
git clone git@github.com:L3DigitalNet/remote-execution.git
cd remote-execution
make build
mkdir -p ~/.local/bin
ln -sf "$PWD/bin/rexec" ~/.local/bin/rexec
```

Make sure `~/.local/bin` is on `PATH`. To update, run `git pull && make build`; the symlink keeps pointing at the freshly built binary. On a machine without a clone or a Go toolchain, download a versioned binary (linux-amd64, darwin-arm64) with a checksum from the [GitHub Releases](https://github.com/L3DigitalNet/remote-execution/releases) page instead, and install it under the plain `rexec` name:

```bash
install -m 0755 rexec-v0.1.2-linux-amd64 ~/.local/bin/rexec
```

`go install ./cmd/rexec` also remains available as a from-source path.

Write a starter configuration:

```bash
rexec config init
```

That creates `~/.config/rexec/config.toml` with every key, its default, and a one-line explanation, and only `host` active. Set `host` to an alias already configured in `~/.ssh/config`; `rexec` does not duplicate hostname, user, or key configuration that belongs there. Run `rexec config init --repo` to add a `.rexec.toml` for a repository, and `rexec help config` to read the same reference without writing a file.

Confirm the host is ready, then converge it to any declared package baseline:

```bash
rexec doctor
rexec setup
```

Run a command remotely, falling back locally if the host is unreachable:

```bash
rexec -- uv run pytest
```

## Features

- **Transparent fallback**: the same command runs remotely or locally depending on host availability, without changing how you invoke it.
- **Full remote CPU use**: `rexec` detects the remote CPU count and rewrites recognized test/build invocations to use it, unless `--no-auto-parallel` is given.
- **Artifact pull**: `--pull PATH` copies files or directories back from the remote workspace after the command completes.
- **`.rexecignore`**: an optional per-repository file listing extra `rsync` exclude patterns for files that should stay local.
- **Repository-local execution log**: `<repo>/.rexec/history.jsonl` records one redacted JSON line per invocation (mode, exit code, durations, remote CPU count) and `last-run.log` keeps the most recent available run's redacted debug diagnostics. A concurrent writer skips that best-effort file. The directory ignores itself and is never synchronized.
- **`rexec doctor` / `rexec setup`**: an environment checklist and a converge step for the remote host's declared package/tool baseline, useful for unattended agent or VS Code execution.

`rexec --help` prints the complete manual, and `rexec help <topic>` covers `config`, `ignore`, `parallel`, `caches`, `logging`, and `exit-codes`; the binary carries its own documentation.

See `docs/usage.md` for the full CLI reference (flags, subcommands, configuration layers, exit codes) and `docs/specs/remote-execution.md` for the specification this implementation follows.

## Development

Go work uses the module and toolchain declared in `go.mod`.

```bash
# Go gate. Install pinned repository-local tools once per checkout.
make go-tools
make go-check
```
