# rexec

Run builds and tests on a Linux worker over SSH. Edit locally, run `rexec -- <command>` and watch the output in your terminal. The command runs only on the worker. Use `--pull` to bring back the files you need.

## Quick start

### Install the client

On Linux x86-64, install Git, OpenSSH and rsync. Download `rexec-v0.12.0-linux-amd64`, `NOTICES.txt` and `SHA256SUMS` from [v0.12.0](https://github.com/L3DigitalNet/rexec/releases/tag/v0.12.0). In the download directory, verify the binary before installing it.

```bash
grep "  rexec-v0[.]12[.]0-linux-amd64$" SHA256SUMS | sha256sum --check - &&
  install -D -m 0755 rexec-v0.12.0-linux-amd64 ~/.local/bin/rexec
```

Put `~/.local/bin` on your `PATH` and check `rexec --version`. The release also includes a macOS arm64 build. See [installation](docs/usage.md#installation) to build from source.

### Retrieve your first file

Follow the [Debian 13 worker guide](docs/worker.md) or use an existing [compatible worker](docs/usage.md#prerequisites). Configure the SSH alias `rexec` for the dedicated worker account and verify its host key. Confirm that `ssh -o BatchMode=yes rexec true` succeeds without a prompt.

Try a new Git repository with test data. The starter requests no Debian packages, so this example needs no sudo on the worker.

```bash
mkdir rexec-demo &&
  cd rexec-demo &&
  git init -q &&
  rexec config init &&
  echo private-test-marker > .env &&
  echo sample > input.txt &&
  rexec preview
```

Check that the SSH destination is `"rexec"`, Git context is disabled and the list includes `input.txt` and `.rexec.toml`. Stop if you see `.env` or an unexpected path. Preview runs locally.

```bash
rexec setup --check &&
  rexec doctor &&
  rexec --pull output.txt -- sh -ec 'test ! -e .env && cp input.txt output.txt' &&
  cmp input.txt output.txt
```

Expect `converged`, then `ready`. A silent, successful `cmp` confirms the round trip. If setup exits 3, review the proposed changes before running `rexec setup`. For SSH or baseline errors, see [troubleshooting](docs/worker.md#troubleshooting-and-recovery).

### Use your own project

Review the [security policy](SECURITY.md) before running trusted projects on a shared account. Keep untrusted pull requests off the worker. In your project, run `rexec config init` only if `.rexec.toml` is absent. Check the destination, packages, tools and environment with `rexec config show`. Run `rexec preview` before syncing.

Git-ignored files can transfer. The starter excludes common sensitive files, including `.env.*` (also `.env.example`). Review [exclusions](docs/usage.md#synchronization-and-workspace-layout) for other secrets. Git context sends history separately if enabled. An exclusion added later can leave a copy on the worker. Save needed outputs before running `rexec clean` to remove the mirror.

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
