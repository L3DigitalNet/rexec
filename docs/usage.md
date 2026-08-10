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

`rexec` finds the Git repository containing the current directory, synchronizes it to `rexec` over `rsync`, runs the given command there over `ssh`, streams its output back, and normally exits with the requested command's own exit code. If a successful command's required artifact cannot be pulled, `rexec` exits `24`; if the command already failed, its status is retained and both problems are reported. When the remote host is unavailable it falls back to running the command locally unless `--remote-only` is given or `fallback_to_local` is disabled. This page describes released v0.1.3 behavior; the target hard-cut behavior is specified in `docs/specs/rexec-tool.md` and `docs/specs/rexec-worker-lxc.md`.

## PREREQUISITES

- Run commands from inside a Git working tree. The repository root is the synchronization boundary, including for `--local`; user-scoped `config init`, help, and version are the exceptions that work outside a repository.
- Configure the remote as the `rexec` destination in `~/.ssh/config`. `rexec` passes that single alias to OpenSSH and relies on SSH configuration for hostname, user, port, and key selection.
- Install `git`, `rsync`, and `ssh` locally, and Bash plus `rsync` remotely. Authentication must work noninteractively when SSH `BatchMode` is enabled.
- Any POSIX/Linux SSH host with those tools can run commands. `rexec setup` supports system-package convergence only on Fedora with dnf and Debian/Ubuntu derivatives with apt.

Run `rexec doctor` after installation or configuration changes to check the complete local, SSH, remote-layout, capacity, and provisioning baseline.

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
install -m 0755 rexec-v0.1.3-linux-amd64 ~/.local/bin/rexec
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

[provision.debian]
packages = [
  # User-selected shared development packages (apt names).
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

[provision.debian]
packages = [
  # Repository-specific system development packages (apt names), if any.
]

[provision.tools]
# Declarative shared tool requirements may be added here.

```

### Configuration key reference

| Key | Built-in default | Effect |
| --- | --- | --- |
| `[default] host` / `[remote] host` | `"rexec"` | One validated SSH destination alias. |
| `remote_state_root` | `"~/.local/state/rexec"` | Remote worktrees and per-workspace state. |
| `remote_cache_root` | `"~/.cache/rexec"` | Persistent per-workspace caches outside the mirror. |
| `max_sync_passes` | `3` | Extra convergence passes allowed while the local tree changes. |
| `lock_wait` | `true` | Wait for the same workspace's active invocation; `--no-wait` overrides it. |
| `fallback_to_local` | `true` | Permit local execution only while remote command start is known not to have occurred. |
| `[ssh] batch_mode` | `true` | Add `BatchMode=yes` and prohibit interactive authentication. |
| `[ssh] connect_timeout_seconds` | `5` | Bound the initial SSH connection attempt. |
| `[ssh] server_alive_interval_seconds` | `15` | Interval for OpenSSH keepalives. |
| `[ssh] server_alive_count_max` | `3` | Missed keepalives allowed before OpenSSH ends the connection. |
| `[execution] auto_parallel` | `true` | Permit command-aware concurrency injection. |
| `[execution] jobs` | unset | Fixed jobs value; otherwise detect remote logical CPUs. |
| `[env] NAME` | none | Remote-only environment value; supports `{remote_cache}` and `{remote_state}`. |
| `[sync] exclude` | none | Additional ordered rsync patterns after mandatory and built-in exclusions. |
| `[logging] enabled` | `true` | Write repository-local history and diagnostics. |
| `[logging] history_max_bytes` | `5242880` | Rotate history to one `.1` generation after this size. |
| `[provision] enabled` | `true` | Permit `setup`; when false, `setup` refuses without contacting the host. |
| `[provision.fedora] packages` | none | Fedora/dnf package names, merged as an ordered union. |
| `[provision.debian] packages` | none | Debian/Ubuntu apt package names, merged as an ordered union. |
| `[provision.tools.<name>] probe` | none | Unprivileged argv probe; tools are checked but never installed directly. |

Unknown keys or tables fail configuration loading before SSH. Scalar and environment-map values follow the documented precedence. User and repository exclude/package lists are combined in first-seen order. A repository may add tool probes but cannot replace a same-name user baseline probe. CLI `--env` values override configured `[env]` values, and the last repeated `--env NAME=value` wins.

`.rexec.toml` configures remote execution and declarative remote prerequisites; it is deliberately not a general task runner (spec §14.3) and has no arbitrary root-shell escape hatch.

### `.rexecignore`

An optional regular per-repository file, alongside `.gitignore`, listing additional rsync exclude patterns for files that should stay local (for example, local secrets not required remotely). A symbolic link, including a dangling one, is rejected rather than followed. The file is layered after the mandatory `.git/` and `.rexec/` exclusions and any `[sync] exclude` entries in `.rexec.toml`. `rexec` does not automatically treat `.gitignore` as `.rexecignore`; a missing `.rexecignore` is normal.

Exclusion applies at synchronization time only: it stops a file from being sent, and does not remove one that is already there. A file added to `.rexecignore` after it has already been mirrored stays in the remote worktree, because the exclude rule now also hides it from the deletion pass. After newly excluding a secret, run `rexec clean` so the next synchronization rebuilds the worktree without it.

## SYNCHRONIZATION AND WORKSPACE LAYOUT

The local checkout is authoritative. Each invocation mirrors committed, modified, and untracked files; mirrors local deletions; preserves ordinary rsync metadata; and never transfers `.git/` or `.rexec/`. Remote-only files disappear on the next converged sync. Nothing created remotely returns automatically—use `--pull` for each required output.

If files change during transfer, `rexec` repeats rsync until two snapshots agree. Exceeding `max_sync_passes` exits `22` before the requested command starts. One local advisory lock covers synchronization, remote execution, and pulls for a workspace. A second run waits by default; `--no-wait` or `lock_wait = false` makes it fail with exit `21` instead.

The stable remote layout is derived from the canonical local repository path and source hostname, so separate clones and source machines do not collide:

```text
<remote_state_root>/workspaces/<source-host>/<workspace-id>/worktree
<remote_cache_root>/<workspace-id>/
```

The worktree is disposable mirror state. The cache directory persists outside it, so `rexec clean` does not remove a configured uv environment or build cache; `clean --cache` does, and `clean --all` removes both. Cache validity remains the build tool's responsibility.

Configured `[env]` values reach only the remote command. Nothing from the caller's local environment is forwarded implicitly. `{remote_cache}` expands to the workspace cache directory and `{remote_state}` to the workspace state directory. Do not commit secrets in `.rexec.toml`; use `--env` for a one-off value when appropriate.

## AUTOMATIC PARALLELISM

After preflight, `rexec` detects logical CPUs with `nproc`, falling back to `getconf _NPROCESSORS_ONLN`. Effective jobs use this precedence:

```text
--jobs N > [execution] jobs > detected remote logical CPUs
```

The positive result is exported as `REXEC_JOBS` for every remote command. With automatic rewriting enabled, recognized argv forms receive these options:

| Command form | Injected option |
| --- | --- |
| `make`, `gmake`, `ninja` | `-j N` |
| `cmake --build DIR ...` | `--parallel N`; configure/generate mode is unchanged |
| `pytest`, `py.test` | `-n N` when pytest-xdist is available in that command's remote environment |
| `python[3] -m pytest` | `-n N` under the same xdist check |
| `uv run pytest`, `uv run py.test` | `-n N` under the same xdist check |
| `uv run python[3] -m pytest` | `-n N` under the same xdist check |
| `go`, `cargo`, shell mode, other commands | Never rewritten; `REXEC_JOBS` remains available remotely |

An explicit `-j`, `--jobs`, `--parallel`, `-n`, or `--numprocesses` form always wins. `--no-auto-parallel` and `auto_parallel = false` suppress rewriting but still export jobs. Failed CPU detection continues without rewriting. Local and fallback execution receives neither injected argv nor a synthesized `REXEC_JOBS`.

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

## EXECUTION AND FALLBACK MODEL

Options precede `--`; every later word belongs verbatim to the requested argv. `--shell` instead runs one explicit shell expression and cannot be combined with argv mode. Standard input is forwarded, output and errors stream live, and a subdirectory invocation runs from the matching remote subdirectory.

The normal pipeline is preflight, lock, remote-layout validation, convergent sync, CPU detection and optional argv transformation, execution, then requested pulls. Local fallback is allowed only when preflight—or a qualifying sync transport failure—proves the remote command did not start. A command failure, missing remote executable, control failure, cancellation, or transport loss after possible start never triggers a local retry.

`--local` bypasses SSH, synchronization, locking, remote environment construction, and argv rewriting. It runs once in the caller's original directory with the original local environment. `--remote-only` instead converts an unavailable remote into exit `20`.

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

Converge the remote host to the declared package/tool baseline from `[provision]` configuration. `--check` reports the plan without changing anything (exit `3` for drift, `0` when converged); `--upgrade` also upgrades already-installed declared packages. Apply mode may run remote `sudo` and prompt on the terminal. Package installation is family-specific; tool probes are unprivileged checks and never install software. If packages converge but a declared tool remains missing, setup exits `25` with guidance.

### `rexec doctor`

Checks local Git/rsync/SSH, reachability and noninteractive authentication, remote rsync/bash, state/cache creation and writability, free space, OS, architecture, logical CPUs, declared packages/tools, and setup drift. It prints one `[ok]`, `[fail]`, or `[skip]` line per check and ends with `ready`/exit `0` or `not ready`/exit `21`. A failed SSH check skips dependent remote checks.

### `rexec sync`

Synchronizes the workspace to `rexec` without executing a command. It takes the normal workspace lock and prints the target path and convergence-pass count; `--no-wait` is supported.

### `rexec path`

Prints the deterministic remote worktree path for the current repository without contacting the host. With `-v`, diagnostics also identify the workspace, mapped working directory, and cache. A leading remote `~` stays literal because only SSH can expand it.

### `rexec clean [--cache|--all]`

Removes the synchronized worktree. `--cache` removes this workspace's remote cache instead; `--all` removes both. Cleanup takes the workspace lock, supports `--no-wait`, prints every exact target, refuses paths outside the configured canonical roots, and succeeds when a target is already absent.

### `rexec config init [--repo] [--force]`

Writes an annotated starter configuration file and prints the path written. Without `--repo` the target is `~/.config/rexec/config.toml` (or the equivalent under `XDG_CONFIG_HOME`), created with its parent directories as needed; with `--repo` it is `.rexec.toml` at the discovered repository root, which requires the current directory to be inside a Git repository. An existing regular file is never replaced unless `--force` is given. A symbolic-link target is always refused, including with `--force`. Every key appears with its built-in default and a one-line explanation, so the file doubles as the reference. Only `host = "rexec"` is active in the user template; repository overrides are all commented out.

### `rexec help [topic]`

Prints the built-in manual on stdout. `rexec --help` and `rexec -h` print the same overview, and `rexec <subcommand> --help` prints that subcommand's own page. Deep-dive topics are `config`, `ignore`, `parallel`, `caches`, `logging`, and `exit-codes` — for example `rexec help parallel` for the automatic-parallelism rules, or `rexec help logging` for the execution log. The manual is embedded in the binary, so it works with no repository, no network, and no documentation checkout.

## ARTIFACT PULL

Use `--pull PATH` (repeatable) to copy files or directories back from the remote workspace after the command completes, including after a non-zero command so diagnostic outputs can still return. For example:

```bash
rexec --pull dist/ -- uv build
```

Each path is repository-root-relative; absolute paths, traversal, and unsafe forms are rejected before SSH. The canonical remote source must exist below the canonical worktree, so intermediate symlinks cannot expose another remote path. Local destination parents and targets must not be symlinks below the repository root. Pull uses non-deleting rsync semantics, so unrelated local files are preserved.

A pull failure after command success exits `24`. If the command already exited non-zero, that original status is retained and the pull error is also reported.

## EXIT CODES

| Code | Meaning |
| --- | --- |
| _(passthrough)_ | The remote, explicit-local, or local-fallback command's own exit code. |
| `2` | Usage error. |
| `3` | `rexec setup --check` found drift between declared and actual state. |
| `20` | Remote unavailable (and `--remote-only` prevented fallback). |
| `21` | Client, configuration, workspace-lock, or pre-command remote control failure. |
| `22` | Sync (rsync) failure. |
| `23` | Transport failure after the remote command may have started; completion is unknown. |
| `24` | Artifact pull failure. |
| `25` | Package convergence succeeded but declared tools remain unresolved. |

Codes `20`-`25` identify `rexec`-side failures when `rexec`, rather than the requested program, selects the status. A requested command's own status passes through. Exit `24` replaces only a successful command's status when a required `--pull` output was not obtained; a prior command failure remains primary.

## LOGGING

`rexec` keeps a repository-local record of what it did, under `<repository-root>/.rexec/`:

| File | Contents |
| --- | --- |
| `history.jsonl` | One JSON record appended per logged repository invocation. |
| `history.jsonl.1` | The previous generation, kept after rotation. |
| `diagnostics.log` | Appended redacted debug diagnostics, correlated to history by `invocation_id`. |
| `.gitignore` | `*`, written on first use, so the directory ignores itself. |

The directory is created on the first logged invocation and never leaves the machine: `.rexec/` is a mandatory `rsync` exclusion alongside `.git/`, so it is never synchronized to the remote host and no configuration can drop the rule. Because the directory ignores itself, adding it never dirties `git status`.

Each `history.jsonl` record carries these fields:

| Field | Meaning |
| --- | --- |
| `invocation_id` | Correlation key shared with `diagnostics.log`. |
| `started_at`, `ts`, `duration_ms` | Start, completion, and total wall-clock duration. |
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
| `phase`, `reason` | Last pipeline phase and a bounded single-line diagnostic when rexec has an error to record. |
| `remote_execution` | Whether remote execution was `not-started`, `started`, or `possibly-started`. |
| `command_exit_code` | Requested command's status, or `null` when no result is known. |
| `fallback_reason` | Why a remote attempt became a local run; empty otherwise. |
| `preflight_ms`, `lock_wait_ms` | Availability-check and workspace-lock acquisition durations. |
| `exit_code` | The status `rexec` returned. |
| `failure_kind` | Classification of a `rexec`-level failure; empty when the invocation completed normally, including when the command itself exited non-zero. |
| `artifacts`, `pull_ms` | Requested `--pull` paths and the retrieval duration. |

Records and persistent diagnostics deliberately contain no command argument values, shell source, environment values, command output, file contents, or credentials.

To diagnose a failure, find its `history.jsonl` record and search `diagnostics.log` for the same `invocation_id`. Concurrent invocations may interleave diagnostic lines, but they do not overwrite one another. The record's `phase` and `reason` fields classify common failures without requiring the diagnostic file.

Logging is on by default and configured in either TOML file:

```toml
[logging]
enabled = true
history_max_bytes = 5242880
```

After valid configuration loads with `enabled = false`, nothing is written and the `.rexec/` directory is never created. A configuration-loading failure cannot safely trust settings from the invalid file, so it follows the built-in best-effort logging default. `history.jsonl` is rotated to `history.jsonl.1` once it passes `history_max_bytes` (5 MiB by default), and exactly one previous generation is kept. `diagnostics.log` is append-only and is not size-rotated by this setting.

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

`rexec --help` and `rexec help <topic>` (the manual embedded in the binary), `docs/specs/rexec-tool.md` and `docs/specs/rexec-worker-lxc.md` (target specifications), `docs/handoff/architecture.md` (package structure).
