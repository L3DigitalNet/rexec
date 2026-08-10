# rexec

## NAME

`rexec` — run a repository's own commands on the `rexec` host, transparently, with local fallback.

## SYNOPSIS

```bash
rexec [options] -- <command> [args...]
rexec [options] --shell '<expression>'
rexec <subcommand> [options]
```

## DESCRIPTION

`rexec` finds the Git repository containing the current directory, synchronizes it to `rexec` over `rsync`, runs the given command there over `ssh`, streams its output back, and exits with the remote command's own exit code. When the remote host is unavailable it falls back to running the command locally unless `--remote-only` is given or `fallback_to_local` is disabled. See `docs/specs/remote-execution.md` for the full specification this implementation follows.

## INSTALLATION

Clone the repository, build, and symlink the binary onto `PATH`:

```bash
git clone git@github.com:L3DigitalNet/remote-execution.git
cd remote-execution
make build
mkdir -p ~/.local/bin
ln -sf "$PWD/bin/rexec" ~/.local/bin/rexec
```

Make sure `~/.local/bin` is on `PATH`. Update with `git pull && make build`; `rexec --version` reports the release version. Machines without a clone or a Go toolchain can instead download a versioned binary (linux-amd64, darwin-arm64) with a checksum from GitHub Releases and install it under the plain `rexec` name:

```bash
install -m 0755 rexec-v0.1.2-linux-amd64 ~/.local/bin/rexec
```

`go install ./cmd/rexec` also remains available as a from-source path.

## CONFIGURATION

`rexec` reads TOML configuration in two layers, merged with command-line arguments taking highest precedence:

```text
built-in defaults < user config (~/.config/rexec/config.toml) < repository config (.rexec.toml) < CLI arguments
```

`rexec config init` writes an annotated starter file with every key, its default, and a one-line explanation; `rexec config init --repo` writes the repository file. `rexec help config` prints that same complete reference without writing anything, so a copied binary carries the configuration documentation with it.

### User configuration — `~/.config/rexec/config.toml`

```toml
[default]
host = "rexec"
remote_state_root = "~/.local/state/rexec"
remote_cache_root = "~/.cache/rexec"
max_sync_passes = 3
lock_wait = true
fallback_to_local = true

[ssh]
batch_mode = true
connect_timeout_seconds = 5
server_alive_interval_seconds = 15
server_alive_count_max = 3

[execution]
auto_parallel = true
# Omit `jobs` to use all logical CPUs detected on rexec.

[provision]
enabled = true

[provision.fedora]
packages = [
  # User-selected shared development packages.
]
```

The SSH host is the exact SSH alias configured in `~/.ssh/config` (`rexec` above); `rexec` does not duplicate hostname, user, or key configuration that already belongs there. The value must be one SSH destination argument: it cannot be empty, begin with `-`, or contain whitespace or control characters.

### Repository configuration — `.rexec.toml`

Optional, at the repository root:

```toml
[remote]
host = "rexec"

[env]
UV_CACHE_DIR = "{remote_cache}/uv"
UV_PROJECT_ENVIRONMENT = "{remote_cache}/python-env"

[sync]
exclude = [
  ".env",
  ".env.*",
  "scratch/",
]

[provision.fedora]
packages = [
  # Repository-specific system development packages, if any.
]

[provision.tools]
# Declarative shared tool requirements may be added here.

```

`.rexec.toml` configures remote execution and declarative remote prerequisites; it is deliberately not a general task runner (spec §14.3) and has no arbitrary root-shell escape hatch. Unknown keys and tables are errors. Repository tool declarations may add requirements, but a same-name declaration cannot replace a user-wide baseline probe.

### `.rexecignore`

An optional regular per-repository file, alongside `.gitignore`, listing additional rsync exclude patterns for files that should stay local (for example, local secrets not required remotely). A symbolic link, including a dangling one, is rejected rather than followed. The file is layered after the mandatory `.git/` and `.rexec/` exclusions and any `[sync] exclude` entries in `.rexec.toml`. `rexec` does not automatically treat `.gitignore` as `.rexecignore`; a missing `.rexecignore` is normal.

Exclusion applies at synchronization time only: it stops a file from being sent, and does not remove one that is already there. A file added to `.rexecignore` after it has already been mirrored stays in the remote worktree, because the exclude rule now also hides it from the deletion pass. After newly excluding a secret, run `rexec clean` so the next synchronization rebuilds the worktree without it.

## EVERYDAY USAGE

Run a command on `rexec`, falling back locally if the host is unreachable:

```bash
rexec -- uv run pytest
rexec -- cargo test
rexec -- uv run ruff check .
```

Run a shell expression remotely instead of an argv list:

```bash
rexec --shell 'uv run pytest -k "not slow"'
```

Because a remote `rexec` invocation is still just an ordinary shell command with streamed output and a meaningful exit code, it drops directly into VS Code tasks and coding-agent tool calls (see the VS Code example below); no dedicated remote-execution API is needed.

## POLICY FLAGS

| Flag | Effect |
| --- | --- |
| `--remote-only` | Require remote execution; never fall back locally. |
| `--local` | Execute locally; no SSH, sync, or locking. |
| `--jobs N` | Remote job count (N >= 1); overrides CPU detection. |
| `--no-auto-parallel` | Export `REXEC_JOBS` but do not rewrite argv to inject a parallelism flag. |
| `--env NAME=value` | Forward one environment entry remotely (repeatable). |
| `--shell 'expr'` | Run `expr` through the remote shell instead of an argv after `--`. |
| `--pull path` | Copy a remote artifact back after execution (repeatable). |
| `--no-wait` | Fail immediately when the workspace lock is held instead of waiting; valid for run, `sync`, and `clean`. |
| `-v`, `-vv` | Info- and debug-level diagnostics on stderr. |
| `--version` | Print the rexec version and exit. |
| `-h`, `--help` | Print the built-in manual on stdout and exit `0`; also valid after a subcommand. |

`--remote-only` and `--local` are mutually exclusive.

## SUBCOMMANDS

### `rexec setup [--check|--upgrade]`

Converge the remote host to the declared package/tool baseline from `[provision]` configuration. `--check` reports drift without changing anything (exit `3` when a package or declared tool is missing); `--upgrade` allows upgrading already-installed packages instead of only installing missing ones.

### `rexec doctor`

Runs the environment checklist described in spec §16: SSH reachability and batch-mode suitability, remote free space, and provisioning status. Useful for confirming a host is ready for unattended agent/VS Code execution.

### `rexec sync`

Synchronizes the workspace to `rexec` without executing a command.

### `rexec path`

Prints the remote workspace path for the current repository.

### `rexec clean [--cache|--all]`

Removes the synchronized worktree. `--cache` removes this workspace's remote cache instead; `--all` removes both.

### `rexec config init [--repo] [--force]`

Writes an annotated starter configuration file and prints the path written. Without `--repo` the target is `~/.config/rexec/config.toml` (or the equivalent under `XDG_CONFIG_HOME`), created with its parent directories as needed; with `--repo` it is `.rexec.toml` at the discovered repository root, which requires the current directory to be inside a Git repository. An existing regular file is never replaced unless `--force` is given. A symbolic-link target is always refused, including with `--force`. Every key appears with its built-in default and a one-line explanation, and only `host` is active, so the file doubles as the reference.

### `rexec help [topic]`

Prints the built-in manual on stdout. `rexec --help` and `rexec -h` print the same overview, and `rexec <subcommand> --help` prints that subcommand's own page. Deep-dive topics are `config`, `ignore`, `parallel`, `caches`, `logging`, and `exit-codes` — for example `rexec help parallel` for the automatic-parallelism rules, or `rexec help logging` for the execution log. The manual is embedded in the binary, so it works with no repository, no network, and no documentation checkout.

## ARTIFACT PULL

Use `--pull PATH` (repeatable) to copy files or directories back from the remote workspace after the command completes, for example a build output:

```bash
rexec --pull dist/ -- uv build
```

Each `--pull` path is validated lexically and then resolved on the remote host. The canonical source must exist below the canonical worktree, so intermediate symlinks cannot expose another remote path. Local destination parents and targets must not be symlinks below the repository root.

## EXIT CODES

| Code | Meaning |
| --- | --- |
| _(passthrough)_ | The remote (or local-fallback) command's own exit code. |
| `2` | Usage error. |
| `3` | `rexec setup --check` found drift between declared and actual state. |
| `20` | Remote unavailable (and `--remote-only` prevented fallback). |
| `21` | Client, configuration, workspace-lock, or pre-command remote control failure. |
| `22` | Sync (rsync) failure. |
| `23` | Transport failure after the remote command may have started; completion is unknown. |
| `24` | Artifact pull failure. |
| `25` | Package convergence succeeded but declared tools remain unresolved. |

Codes `20`-`24` identify `rexec`-side failures when `rexec`, rather than the requested program, selects the status. A requested command's own status always passes through unchanged.

## LOGGING

`rexec` keeps a repository-local record of what it did, under `<repository-root>/.rexec/`:

| File | Contents |
| --- | --- |
| `history.jsonl` | One JSON record appended per logged repository invocation. |
| `history.jsonl.1` | The previous generation, kept after rotation. |
| `last-run.log` | The most recent available run's redacted debug diagnostics; a concurrent writer skips this best-effort file. |
| `.gitignore` | `*`, written on first use, so the directory ignores itself. |

The directory is created on the first run and never leaves the machine: `.rexec/` is a mandatory `rsync` exclusion alongside `.git/`, so it is never synchronized to the remote host and no configuration can drop the rule. Because the directory ignores itself, adding it never dirties `git status`.

Each `history.jsonl` record carries these fields:

| Field | Meaning |
| --- | --- |
| `ts` | Completion time, RFC 3339. |
| `version` | The `rexec` build that produced the record. |
| `workspace_id` | Stable per-checkout workspace identifier. |
| `host` | The configured ssh alias; empty for a `--local` run, which selects no host. |
| `mode` | `remote`, `local-fallback`, `local`, `sync`, `clean`, `setup`, or `doctor`. |
| `argv` | A redacted summary of the effective command after any parallelism rewriting. |
| `rel_dir` | The caller's directory relative to the repository root. |
| `sync_passes`, `sync_ms` | Convergence passes and their wall-clock duration. |
| `cpus_detected` | Remote logical CPU count, `0` when detection did not run or failed. |
| `jobs_effective` | The value exported as `REXEC_JOBS`, `0` when none was. |
| `parallel_injected` | Whether the argv was rewritten with a concurrency option. |
| `exec_ms` | Command wall-clock duration. |
| `exit_code` | The status `rexec` returned. |
| `failure_kind` | Classification of a `rexec`-level failure; empty when the invocation completed normally, including when the command itself exited non-zero. |
| `artifacts`, `pull_ms` | Requested `--pull` paths and the retrieval duration. |

Records and persistent diagnostics deliberately contain no command argument values, shell source, environment values, command output, file contents, or credentials.

Logging is on by default and configured in either TOML file:

```toml
[logging]
enabled = true
history_max_bytes = 5242880
```

With `enabled = false`, nothing is written and the `.rexec/` directory is never created. `history.jsonl` is rotated to `history.jsonl.1` once it passes `history_max_bytes` (5 MiB by default), and exactly one previous generation is kept.

Logging is best-effort: if the log cannot be written — an unwritable repository, a full disk — the run proceeds unaffected and the reason is reported only under `-v`.

## VS CODE INTEGRATION

`rexec` needs no VS Code extension because it is an ordinary shell command. Example `.vscode/tasks.json`:

```json
{
	"version": "2.0.0",
	"tasks": [
		{
			"label": "Test: Remote",
			"type": "shell",
			"command": "rexec -- uv run pytest",
			"group": "test",
			"problemMatcher": []
		},
		{
			"label": "Build wheel: Remote",
			"type": "shell",
			"command": "rexec --pull dist/ -- uv build"
		}
	]
}
```

## SEE ALSO

`rexec --help` and `rexec help <topic>` (the manual embedded in the binary), `docs/specs/remote-execution.md` (full specification), `docs/handoff/architecture.md` (package structure).
