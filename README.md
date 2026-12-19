# rexec

`rexec` runs a repository's own commands on a spare LAN workstation or server instead of your laptop: it validates the worker, converges the exact tool environment the repository declares, syncs the working tree over `rsync`, runs the command over `ssh` with the worker's full CPU count, streams output back live, and exits with the command's own status.

Execution is remote-only. There is no local fallback: if anything fails before the command starts, the invocation fails with a classified status and the command provably never ran anywhere. To run something locally, run it directly — `rexec` is not in that path.

The result is a heavier dev loop, such as a full test suite or a parallel build, off your local machine without a bespoke remote-execution setup: `rexec` drops into VS Code tasks and coding-agent tool calls as an ordinary shell command.

## Quick start

Use a worker and project code you trust. Files ignored by Git can still reach the worker. Review the [security policy](SECURITY.md) and [synchronization exclusions](docs/usage.md#synchronization-and-workspace-layout) before your first run.

Install the CLI by cloning and building, then symlinking the binary onto your `PATH`:

```bash
git clone https://github.com/L3DigitalNet/rexec.git
cd rexec
make build
mkdir -p ~/.local/bin
ln -sf "$PWD/bin/rexec" ~/.local/bin/rexec
```

Make sure `~/.local/bin` is on `PATH`. To update, run `git pull && make build`; the symlink keeps pointing at the freshly built binary. For a prebuilt installation, download the binary for your platform (linux-amd64 or darwin-arm64), `NOTICES.txt` and `SHA256SUMS` from [GitHub Releases](https://github.com/L3DigitalNet/rexec/releases). On Linux x86-64, run these commands from the directory containing all three files.

```bash
grep "  rexec-v0[.]11[.]0-linux-amd64$" SHA256SUMS | sha256sum --check - &&
  install -D -m 0755 rexec-v0.11.0-linux-amd64 ~/.local/bin/rexec
```

`go install ./cmd/rexec` also remains available as a from-source path.

Change to the Git repository whose commands you want to run. If it already has a `.rexec.toml`, review its settings and skip initialization. Otherwise, run the following command from its root.

```bash
rexec config init
```

That creates `<repository-root>/.rexec.toml` with every key, its compiled default, and a one-line explanation, and only `schema` and `host` active. Set `host` to an alias already configured in `~/.ssh/config`; `rexec` does not duplicate hostname, user, or key configuration that belongs there. This one file plus the compiled defaults are the whole of effective configuration: there is no user-level file. Run `rexec config show` to see the effective values with each value's source, and `rexec help config` to read the same reference without writing a file.

For a new Debian 13 x86-64 machine, follow the [worker installation guide](docs/worker.md). For an existing worker, check the [prerequisites](docs/usage.md#prerequisites). `rexec setup` installs project dependencies on an existing worker. It cannot turn a fresh SSH server into a worker.

```bash
rexec doctor
rexec setup
```

Run a command on the worker:

```bash
rexec -- uv run pytest
```

## Features

- **Exact tool environments**: `[tools]` declares each tool at one exact version, resolved through a pinned mise release. In the v0.7.0 worker contract, every identity is installed into `store-v2`, physically contained in its final contribution path, validated, and published with a receipt. A missing, malformed, escaped, or broken contribution is not warm; `rexec setup` repairs it under the shared-store lock before it can be reused.
- **Full worker CPU use**: `rexec` reads the worker's effective CPU count and rewrites recognized test/build invocations to use it, unless `--no-auto-parallel` is given.
- **Artifact pull**: `--pull PATH` copies files or directories back from the worker workspace after the command completes. Every direct path is resolved in one round trip and sent in one shared `rsync`; paths reached through a symlink, or that overlap, go one at a time.
- **One SSH connection per invocation**: `rexec` and `rexec sync` open one SSH multiplexing master and route every worker session through it, overriding any connection-sharing setting in your `~/.ssh/config`; the worker's `sshd` needs at least three sessions per connection. Per-step round trips remain, and durations depend on network latency; see [TRANSPORT](docs/usage.md#transport) and [the measured receipts](docs/evidence/issue-25-transport/receipts.md).
- **Ordered exclusions**: `[sync] exclude` adds repository patterns after the mandatory `.git` and `.rexec/` rules and the built-in defaults, in the order written. Every exclusion is perishable: it withholds and protects content only while the directory holding it still exists locally, so deleting that directory locally deletes it from the mirror in full; `rexec clean` is what removes excluded content still sitting under a directory that's still there.
- **Durable worker-only paths**: `[sync] preserve` is an optional ordered list of exact repository-root-relative paths. It hides a locally absent path from the sender while protecting the matching receiver path from deletion, so a worker-generated stamp or cache can survive a local absence. It rejects unsafe, duplicate, and ancestor/descendant-overlapping paths; use the ancestor alone when a whole subtree is durable.
- **Bounded command scratch**: each command receives a private `TMPDIR` below the worker-owned `/srv/rexec/s/<10-hex>/<8-hex>` namespace. Its rexec-controlled base is at most 32 bytes, leaving 75 bytes of the Linux 107-byte UNIX-domain pathname budget to the tool. The scratch root is disk-backed, real, and outside the mirror and shared store; an owner marker fences shortened-name collisions, and ordinary exit, `clean`, and `reclaim` remove the appropriate leaf or namespace.
- **Opt-in disposable Git context**: `[sync] git_context = true` materializes a sanitized, non-authoritative Git context on the worker, so `git rev-parse`, `git ls-files`, and `git log --follow` succeed there and whole-repository verification gates become remotable. It is off by default, `.git/config` and hooks are never transferred, and a worker-side write that replaces a file (a commit, reset, or gc) is discarded on the next sync. This repository's workspaces share that context's object store by hardlink, never another repository's context and never your local checkout, so an in-place modification of a shared object is repaired, per workspace, only by re-materializing that workspace with a current client (`rexec clean --all` for a released pre-v0.6.0 client); a modification-time-only or ownership-only difference is repaired by no materialization and clears only once every entry naming the drifted inode, including the context reference via `rexec reclaim`, is removed.
- **Repository-local execution log**: `<repo>/.rexec/history.jsonl` records one redacted JSON line per invocation, including correlation, phase, reason, outcomes, and timings. `diagnostics.log` appends correlated redacted debug diagnostics instead of overwriting prior evidence. The directory ignores itself and is never synchronized.
- **`rexec doctor` / `rexec setup`**: an environment checklist and a converge step for the worker's declared package and tool baseline, useful for unattended agent or VS Code execution.
- **`rexec reclaim`**: workspaces outlive the checkout that created them, so they accumulate on the worker until an operator reclaims them; `doctor` warns when they're holding too large a share of the volume, and `reclaim [--older-than D] [--dry-run] [--yes]` is the operator-invoked reaper. Each workspace root holds one FR-031 exclusion object, created once, held shared for the whole of every synchronization/execution/`--pull` span and exclusively by every remover, and released by process exit; `clean --cache` withholds the object as it withholds the mirror, while `clean --all` and `reclaim` remove it with the workspace under an exclusive hold. That closes the reclaim/synchronize race only for a workspace while every client that touches it implements FR-031 — a workspace shared with a pre-v0.6.0 client keeps the exposure FR-030 discloses — and a restored pre-v0.6.0 client never opens the object, so rollback gains no §12.3 step and a leftover object is simply inert.

`rexec --help` prints the complete manual, and `rexec help <topic>` covers `config`, `tools`, `migrate`, `exclusions`, `git-context`, `parallel`, `caches`, `logging`, and `exit-codes`; the binary carries its own documentation.

See [the CLI reference](docs/usage.md) for current usage, the migration from v0.1, and the v0.7.0 coupled worker-contract cutover and rollback procedure. The normative contract is split between [the client specification](docs/specs/rexec-tool.md) and [the worker specification](docs/specs/rexec-worker-lxc.md). [The v0.9.0 release evidence](docs/evidence/rexec-v0.9.0/release-acceptance.md) records publication and acceptance; [deployed state](docs/handoff/deployed.md) records the installed client and worker contract.

## Development

Go work uses the module and toolchain declared in `go.mod`. See the [contribution guide](CONTRIBUTING.md) for prerequisites and how to run checks without a worker.

```bash
# Go gate. Install pinned repository-local tools once per checkout.
make go-tools
make go-check
```

## Earlier releases

The public release series starts at `v0.10.3`. Earlier issue numbers, CI runs, signatures and deployment records refer to the original private repository. The [revision index](docs/historical-revisions.tsv) maps historical labels such as `rev-310` to the corresponding commits in this repository.

## License

rexec is available under the [MIT License](LICENSE). Release downloads include `NOTICES.txt` with the license texts for rexec, the Go runtime and linked modules.
