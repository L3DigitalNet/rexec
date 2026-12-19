# rexec

## NAME

`rexec` — run a repository's own commands on a Linux worker in the exact tool environment the repository declares.

## SYNOPSIS

```bash
rexec [options] -- <command> [args...]
rexec [options] --shell '<expression>'
rexec <subcommand> [options]
rexec help [topic]
```

## DESCRIPTION

`rexec` finds the Git repository containing the current directory, loads and fully validates the one schema-1 configuration file at its Git root, validates that the worker is the baseline this release was built against, converges the complete exact tool environment the file declares, synchronizes the saved working tree over `rsync`, and runs the requested command there over `ssh` from the worker directory matching the caller's own. Output streams back live and the requested command's own exit status is returned unchanged.

Every command runs on the worker. There is no local execution path and no fallback: any failure before the command start fails the invocation with a classified status, and the requested command provably never ran anywhere. Once the command may have started, it is never retried, because the worker may already have had side effects. To run something locally, run it directly — `rexec` is not in that path.

This page describes v0.12.0 and the v2 worker contract introduced in v0.7.0. The normative contract is split between `docs/specs/rexec-tool.md` (client) and `docs/specs/rexec-worker-lxc.md` (worker). A client release that changes the worker contract requires a coupled upgrade or rollback; v0.10.0 through v0.12.0 use the same worker baseline.

## PREREQUISITES

For a new Debian 13 x86-64 machine, follow the [worker installation guide](worker.md). The administrator prepares the worker before project setup.

- Run commands from inside a Git working tree. The repository root is the synchronization boundary and the location of the one configuration file; help forms, `--version`, and its `version` subcommand alias work outside a repository.
- Set `[remote] host` in `.rexec.toml` to a destination in `~/.ssh/config`, such as `build-worker`. `rexec` passes that single alias to OpenSSH as one destination argument and relies on SSH configuration for hostname, user, port, and key selection. For `run` and `sync`, the connection-sharing options `rexec` sets on the command line override any `ControlMaster`, `ControlPath`, or `ControlPersist` in that configuration (see [TRANSPORT](#transport)), and the worker's `sshd` must allow at least three sessions per connection; OpenSSH's default `MaxSessions` of `10` is enough.
- Install `git`, `rsync`, and `ssh` locally, and a POSIX shell plus `rsync` on the worker. Enabling `[sync] git_context` additionally requires `git` on the worker; the managed worker baseline guarantees it (`docs/specs/rexec-worker-lxc.md` FR-001). Authentication must work noninteractively, because `rexec` always connects with `BatchMode=yes`.
- Run a worker that satisfies `docs/specs/rexec-worker-lxc.md`, including the pinned mise release the client was built against. A worker reporting a different baseline, store, protocol, receipt, or layout schema, or a different mise release, is refused before anything is installed or changed.

Run `rexec doctor` after installation or configuration changes to check the complete local, SSH, worker-baseline, layout, capacity, tool, package, and project baseline.

## INSTALLATION

Clone the repository, build, and symlink the binary onto `PATH`:

```bash
git clone https://github.com/L3DigitalNet/rexec.git
cd rexec
make build
mkdir -p ~/.local/bin
ln -sf "$PWD/bin/rexec" ~/.local/bin/rexec
```

Make sure `~/.local/bin` is on `PATH`. Update with `git pull && make build`; `rexec --version` reports the release version. For a prebuilt installation, download the binary for your platform (linux-amd64 or darwin-arm64), `NOTICES.txt` and `SHA256SUMS` from [GitHub Releases](https://github.com/L3DigitalNet/rexec/releases). On Linux x86-64, run these commands from the directory containing all three files.

```bash
grep "  rexec-v0[.]12[.]0-linux-amd64$" SHA256SUMS | sha256sum --check - &&
  install -D -m 0755 rexec-v0.12.0-linux-amd64 ~/.local/bin/rexec
```

`go install ./cmd/rexec` also remains available as a from-source path.

## CONFIGURATION

`rexec` reads exactly one configuration file:

```text
compiled defaults < <repository-root>/.rexec.toml < CLI arguments
```

It must be a regular file at the discovered Git root; a symbolic link, a directory, or an absent file fails before any SSH process exists. There is no user-level file, no parent-directory lookup, no environment override, and no `.rexecignore`. Unknown keys fail loading, and every v0.1 declaration is rejected by name with the schema-1 key that replaced it.

`rexec config init` writes an annotated starter file with an explicit empty Debian package list and exclusions for common sensitive files. `rexec config show` prints the effective configuration with each value labelled `file` or `default`. `rexec help config` prints the same complete reference without writing anything, so a copied binary carries its own configuration documentation.

### Repository configuration — `.rexec.toml`

```toml
schema = 1

[remote]
host = "build-worker"

[ssh]
batch_mode = true
connect_timeout_seconds = 5
server_alive_interval_seconds = 15
server_alive_count_max = 3

[tools]
go = "1.26.5"

[env]
UV_CACHE_DIR = "{remote_cache}/uv"
UV_PROJECT_ENVIRONMENT = "{remote_state}/python-env"

[sync]
exclude = [".env", ".env.*", "scratch/"]
preserve = ["build/go-verify.stamp", "reports/cache"]
max_passes = 3
lock_wait = true

[execution]
auto_parallel = true

[logging]
enabled = true
history_max_bytes = 5242880

[provision.debian]
packages = ["cmake", "ninja-build"]
additional_packages = ["bats"]

[project]
executables = ["bats", "npm"]

[project.requirements]
"{remote_state}/python-env" = "rexec -- uv sync"

[[routing.remote]]
command = "make go-check"
reason = "run the Go checks on the worker to free local CPU"

[[routing.local]]
command = "git commit"
reason = "mutates authoritative Git state"
```

`.venv` is already excluded from every transfer and excluded paths survive sync, so `UV_PROJECT_ENVIRONMENT` buys nothing there; its real benefit is keeping the environment beside the mirror in `{remote_state}`, where it survives a plain `rexec clean` (`clean --cache` and `--all` still remove it). With the key set, `uv sync` never creates `.venv` inside the mirror, so a repository whose scripts invoke `.venv/bin/<tool>` by path should leave it unset and declare `.venv` under `[project.requirements]` instead. A dependency root kept at the `{remote_state}` mirror can be declared under `[project.requirements]` with the same placeholder as its leading component, which is what makes its absence reportable by `doctor` and `setup --check` and its destruction reportable by `clean`. A placeholder anywhere else in a requirement path is rejected when the configuration loads.

### Configuration key reference

| Key | Required | Compiled default | Effect |
| --- | --- | --- | --- |
| `schema` | yes | none | Configuration generation. Exactly `1` is accepted; any other value is rejected, never interpreted. |
| `[remote] host` | no | `rexec` | One validated OpenSSH destination alias. It may not be empty, begin with `-`, or contain whitespace. Declared explicitly only to name a different alias; a declared empty value is rejected rather than treated as absent. |
| `[ssh] batch_mode` | no | `true` | Adds `BatchMode=yes`. `false` is rejected: an unattended invocation must fail rather than prompt. |
| `[ssh] connect_timeout_seconds` | no | `5` | Bounds connection establishment. Valid range `1`–`600`. |
| `[ssh] server_alive_interval_seconds` | no | `15` | OpenSSH keepalive interval. Valid range `1`–`3600`. |
| `[ssh] server_alive_count_max` | no | `3` | Missed keepalives before transport loss is declared. Valid range `1`–`255`. |
| `[tools] <name>` | no | empty | The complete exact tool environment converged before every command. See below. |
| `[env] NAME` | no | empty | Environment for the remote command only; supports `{remote_state}` and `{remote_cache}`. |
| `[sync] exclude` | no | empty | Ordered rsync exclude patterns, applied after the mandatory rules and built-in defaults. |
| `[sync] preserve` | no | empty | Ordered exact repository-root-relative worker paths that remain protected when absent locally. Unsafe, duplicate, or ancestor/descendant-overlapping entries are rejected. |
| `[sync] max_passes` | no | `3` | Convergence passes allowed while the local tree keeps changing. At least `1`. |
| `[sync] lock_wait` | no | `true` | Wait for the workspace lock; `--no-wait` forces `false` for one invocation. |
| `[sync] git_context` | no | `false` | Materialize a sanitized, disposable Git context on the worker so history, refs, and the index are readable. See below. |
| `[execution] auto_parallel` | no | `true` | Permit conservative concurrency injection into recognized argv forms. |
| `[execution] jobs` | no | `0` | Fixed job count. `0` detects the worker's effective CPU count. |
| `[logging] enabled` | no | `true` | Write the repository-local history and diagnostics. |
| `[logging] history_max_bytes` | no | `5242880` | Rotate history to one `.1` generation past this size. |
| `[provision.debian] packages` | no | the worker baseline | Debian packages `rexec setup` may install with typed non-interactive apt. The compiled default is the 38-package worker baseline; a declared list replaces it outright, so a repository can deliberately narrow its worker. |
| `[provision.debian] additional_packages` | no | empty | Ordered packages added to the selected baseline or explicit `packages` list. `packages = []` is an explicit empty base. Duplicates within either declared list or across them are rejected; an addition already in the compiled baseline remains once at its baseline position. `config show` identifies each effective package as baseline, `packages`, or `additional_packages`. A non-empty declaration makes a non-Debian worker fail `doctor`, `setup`, and `setup --check`; with no additions, the existing default-baseline skip on non-Debian workers remains. |
| `[project] executables` | no | empty | Bare command names the worker must already provide. Checked by `doctor` and before every run; never installed. See below. |
| `[project.requirements] "<path>"` | no | empty | Readiness paths with a display-only remedy. A path is relative to the mirror, or begins with `{remote_state}/` or `{remote_cache}/` to name a dependency root outside it. |
| `[[routing.remote]]` / `[[routing.local]]` | no | empty | Declared commands and their reason, echoed back by `rexec routing`. Descriptive only — nothing is matched or enforced. Both `command` and `reason` are required on every entry; an entry with either missing fails to load. |

Zero and negative values mean "disabled" to OpenSSH, which is why each SSH range starts at `1` instead of treating `0` as unset. The `[ssh]` options apply to the one multiplexing master that `run` and `sync` open and to the direct connections of every other command; there is no key that turns multiplexing off (see [TRANSPORT](#transport)). Worker directories are absent from this table by design: they are owned and reported by the worker, and schema 1 has no key that could declare one.

### Exact tool declarations — `[tools]`

`[tools]` is a validated subset of the semantics of the pinned mise release the client is built against. Every declaration names one exact version; a range, a channel such as `latest` or `lts`, a `3.12.x` form, a `ref:` selector, and a missing version are all rejected at load time.

The pinned release's twelve core names are declared unqualified, as an exact version string:

```text
bun, deno, elixir, erlang, go, java, node, python, ruby, rust, swift, zig
```

Everything else needs an explicit `<backend>:<identity>` key. The supported backends are `aqua`, `github`, `cargo`, `npm`, `pipx`, `go`, `gem`, and `http`; registry shorthand is rejected because the registry it resolves through is not pinned with the release. A key carrying the `core:` prefix is rejected rather than normalized: that prefix is the internal canonical identity, not a spelling configuration may use.

Each backend may claim only the integrity it demonstrates:

| Backend | Required integrity declaration |
| --- | --- |
| `aqua` | `verify = "cosign"` or `verify = "github_attestation"`; a checksum is rejected. |
| `github` | Exactly one of that `verify` option or `checksum = "sha256:<64 hex characters>"`. |
| `http` | `url` and `checksum`; there is no native verification. |
| `cargo`, `npm`, `pipx`, `go`, `gem` | Neither option; integrity is the authenticated registry it is fetched from. |

A backend that runs under a core runtime requires that runtime to be declared too: `npm` under `node`, `pipx` under `python`, `gem` under `ruby`, `cargo` under `rust`, and Go modules under `go`.

The `rust` core tool installs its own rustup homes inside the tool store and activates the declared toolchain's `rustc` and `cargo` directly, not rustup proxies. A repository `rust-toolchain.toml` and `+toolchain` overrides therefore do not apply. Cargo's registry and build caches stay in the worker user's own `CARGO_HOME`.

A pipx Git source is a separate form. Its key is a credential-free HTTPS `.git` URL prefixed with `git+`; its `version` is the full lowercase 40-hex commit; and `package`, `package_version`, and `executable` name what the installed distribution must prove. It requires exact `python` and uv declarations. Choose one uv backend: `github:astral-sh/uv` with a checksum, or `aqua:astral-sh/uv` with native verification. rexec installs this form with uv, records `git_commit_observed` after validating installed metadata, PEP 610 source/commit, entry point, venv interpreter, and launcher hash, and repeats that validation before warm reuse. This evidence observes the installed commit; it is not a dependency lock.

The pipx example uses a fictional package. Replace its URL, commit, package metadata and executable with values for your own tool. Check the uv checksum against the artifact for your worker.

```toml
[tools]
python = "3.14.0"

[tools."github:astral-sh/uv"]
version = "0.12.3"
checksum = "sha256:600cf9a742aca00d292673b16b5acffaa7b8c269a364ad0c2e79498dcb1fe101"

[tools."pipx:git+https://example.invalid/tools/example-cli.git"]
version = "0123456789abcdef0123456789abcdef01234567"
package = "example-cli"
package_version = "5.29.0"
executable = "example-cli"
```

```toml
[tools]
go = "1.26.5"
node = "24.4.0"

[tools."aqua:cli/cli"]
version = "2.62.0"
verify = "cosign"

[tools."github:BurntSushi/ripgrep"]
version = "14.1.1"
checksum = "sha256:0000000000000000000000000000000000000000000000000000000000000000"
```

Each exact identity is installed once into the worker's shared immutable store under a worker-wide mutation lock, validated, and published with a receipt; the receipt's existence is what makes it usable. Later invocations, in any repository, reuse those bytes without taking that lock. Changing any field of a declaration produces a different identity and therefore different bytes: nothing is ever installed over anything.

If the client goes away during an install (killed, crashed, or its connection closed), the worker stops that install, publishes nothing, and releases the lock within about 30 seconds, usually one or two. A client waiting its turn for the lock leaves the queue the same way. The next invocation installs the tool afresh. A network drop that the worker's SSH server never notices is the exception: that install runs until it finishes or reaches its 30-minute limit.

### Required executables — `[project] executables`

`[tools]` says what rexec installs. `[project] executables` says what must be there, whatever provides it — a converged tool, a Debian package, or the worker baseline image:

```toml
[project]
executables = ["bats", "npm"]
```

Each entry is resolved with `command -v` on the worker, under the same PATH a command runs with, so a name a `[tools]` entry provides counts as present. rexec never installs one: the list is a statement about the worker, and the remedy for a missing name is to declare it in `[tools]`, add it to `[provision.debian] packages`, or add it to the worker baseline.

The check runs in two places. `rexec doctor` reports `[ok] required executables: <names>` or `[fail] required executables missing on <host>: <names>`, and a missing name makes the verdict `not ready`. Every run repeats it during convergence — before the workspace lock and before anything is synchronized — and exits `25` naming every missing name. That is the point of the key: a missing tool becomes a verdict you can act on instead of an exit `127` partway through a build.

Entries are validated when the configuration loads. Each must be one bare command name: a path separator, a leading `-`, whitespace, or a duplicate is rejected rather than normalized.

Related, and separate: in argv mode, when `argv[0]` is a bare name that neither `[tools]` nor `[project] executables` declares and the worker cannot resolve it, rexec prints one warning line to stderr and runs the command anyway. It is a warning, not a refusal — a wrapper or shell function may still resolve the name — and declaring the name is what turns it into a checked contract. Shell mode is exempt, because `argv[0]` is then rexec's own `sh` wrapper.

## SYNCHRONIZATION AND WORKSPACE LAYOUT

The local checkout is authoritative. Each invocation mirrors committed, modified, and untracked files; mirrors local deletions; preserves ordinary rsync metadata; and never transfers `.git` or `.rexec/` through this mirror. With `[sync] git_context` enabled, an allow-listed, sanitized subset of `.git/` (objects, refs, packed-refs, shallow, HEAD, index) is separately materialized as a sanitized, disposable Git context; see `rexec help git-context`. Files that exist only on the worker disappear on the next converged sync. Nothing created on the worker returns automatically — name each required output with `--pull`.

If files change during transfer, `rexec` repeats rsync until two snapshots agree, up to `max_passes`. Not converging has two different causes, and `rexec` tells them apart rather than blaming the local tree for both. A path whose local metadata keeps changing between passes is local churn: exceeding `max_passes` there exits `22` with the working-tree-changed diagnostic, and removes nothing from the mirror. A path itemized on consecutive passes while its local counterpart is unchanged, or one the transfer reports it cannot delete, is stuck instead — the mirror is refusing a change the local tree already made, most often because an exclusion left content behind under a directory a previous pass just deleted, or a nested-worktree copy sits where no filter rule can reach it. The first pass that finds between one and 50 stuck paths triggers exactly one bounded recovery: `rexec` removes those mirror paths directly and continues convergence, with no second attempt in the same invocation. When more than 50 paths are stuck, the removal itself fails, or convergence still fails afterward, `rexec` exits `22` before the command starts with a mirror-divergence diagnostic that names the offending paths, counts any it leaves unnamed, and advises `rexec clean`. One local advisory lock covers convergence, synchronization, execution, and pulls for a workspace.

The recovery removal is not a retry, and what follows it is one specific budget. After the removal, synchronization continues over whatever ordinary passes `max_passes` still has, followed by exactly one granted pass that is not charged to `max_passes`: at the default of `3`, a mirror diagnosed on pass 2 still gets ordinary pass 3 and granted pass 4, while one diagnosed on pass 3 gets granted pass 4 alone, and at `max_passes = 1` the granted pass is the only chance the repair has to be observed. Success is reported only from a pass that itemized nothing — never from an exhausted budget — so expect the pass right after a removal to re-send anything that still exists locally. That failure is recorded as its own kind: the `failure_kind` in `history.jsonl` is `mirror_divergence` rather than `sync_failure`, which is how the two exit-`22` synchronization failures are told apart after the fact. `rexec clean` is the remedy; the local checkout is already correct and needs no change. A second run waits by default; `--no-wait` or `lock_wait = false` makes it fail with exit `21` instead.

Exclusions are ordered, because rsync applies the first matching rule:

1. the mandatory rules `.git`, `.rexec/`, and every linked `git worktree` checkout located inside the repository, none of which any configuration can drop;
2. the built-in defaults `.venv/`, `__pycache__/`, `.pytest_cache/`, `.mypy_cache/`, `.ruff_cache/`, `.tox/`, `.nox/`, `node_modules/`, `.DS_Store`;
3. `[sync] exclude`, in the order written.

The `.git`/`.rexec/` rule and every built-in and configured exclusion are perishable: each withholds a matching path from transfer and protects an already-mirrored copy only for as long as the directory holding it still exists locally. Deleting that directory locally deletes the mirror's copy of it whole on the next sync, whatever excluded content sits inside — a worker cache such as `.venv/`, `node_modules/`, or `.ruff_cache/` survives synchronization only inside a directory still present locally, never inside one the local tree just removed.

`[sync] preserve` is the deliberate exception for a worker-only output that must outlive a local absence. Its entries are ordered exact paths relative to the repository root, not rsync patterns: absolute paths, traversal, empty components, control bytes, `.git` and `.rexec` components, duplicates, and overlapping ancestor/descendant entries fail configuration loading before SSH. For each entry, rexec hides it from the sender and protects the matching receiver path from deletion. A path such as `build/go-verify.stamp` can therefore remain on the worker after it is absent locally, while ordinary siblings under `build/` still mirror local deletion. Declare only `reports/cache` when the entire subtree is durable; declaring both it and `reports/cache/index` is rejected because first-match rsync rules could otherwise make the retention contract ambiguous.

Preservation is not an alternate cache lifecycle. A default `rexec clean` removes the mirror, including preserved paths inside it; `rexec clean --cache` retains that mirror while removing workspace state beside it and the compact scratch namespace. `rexec clean --all` and `rexec reclaim` remove the whole eligible workspace, including preserved paths. Use `[sync] exclude` for perishable local caches and `[sync] preserve` only for a path whose continued worker presence is intentional. Removing a `preserve` declaration returns the path to ordinary mirror deletion on the next converged sync; it is not a data-migration facility.

`.git` is mandatory because the worker side is an execution mirror rather than a clone. The rule carries no trailing slash so that it matches both shapes a Git directory takes: in a `git worktree` checkout `.git` is a pointer file holding an absolute local path, not a directory, and a directory-only rule transferred it. No legitimate content is over-excluded, because Git refuses `.git` as a tracked path at any depth. A mirror created before that rule changed may still hold such a pointer file; it is inert, no later sync adds one, and `rexec clean` removes it with the rest of the mirror. The mandatory rule is also why direct Git commands that need history, branches, or the index fail there by default: the mirror carries no Git metadata. `rexec` prints a warning before running an argv whose executable is `git`, and `rexec doctor` states the same limitation, but neither blocks the command — a context-free `git --version` is legitimate.

A worktree created inside the repository — `.claude/worktrees/<name>`, `.workflow/worktrees/<name>`, or any other path under the root — is withheld automatically, with no configuration. It is otherwise an ordinary directory to rsync, so its whole checkout would be mirrored as content of the parent workspace, churn under convergence, and strand directories the mirror cannot reconcile; a worktree outside the root needs no rule, because it is already its own workspace with its own mirror and lock. The pattern is anchored at the repository root, so a same-named directory deeper in the tree is still synchronized, and `rexec run` and `rexec sync` log the withheld paths. If `git worktree list` cannot answer — or a path it reports cannot be resolved — the invocation stops before the command starts and exits `21`, naming the Git error: with the answer unknown `rexec` cannot tell whether a sibling worktree would be mirrored into this workspace, and mirroring one is the defect the rule exists to prevent. A worktree entry whose directory has already been deleted is the one exception; it cannot be mirrored, so it is skipped and `git worktree prune` remains optional.

Hiding is not protecting. Unlike the exclusions above, `rexec` also purges every registered worktree path from the mirror directly before each synchronization, whatever a filter rule could or could not reach. That purge is what removes a copy mirrored before this rule existed, and it is also what removes a copy sitting under a parent directory that a `[sync] exclude` entry withholds from the transfer entirely: a hidden parent stops the scan before it ever reaches the worktree underneath, so no filter rule alone could clean that copy up.

### The opt-in Git context

`[sync] git_context = true` makes the worker carry a sanitized, non-authoritative, disposable Git context, so `git rev-parse`, `git ls-files`, `git log --follow` and every other read of history, refs, or the index succeed there. That is what makes a whole-repository verification gate remotable. It is off unless the repository declares it, and an older `rexec` rejects a configuration that declares it rather than running with the context silently absent. With it on, the direct-Git warning and the `rexec doctor` line both report the context as present instead. It is not a read-only mount and not a second authority: `rexec` does not enforce read-only access at the worker's operating-system boundary, so a worker-side write that replaces a file (a commit, reset, or gc) succeeds, but it is never pulled back and is discarded when the affected workspace is re-materialized before the next command starts.

That discard guarantee does not extend to an in-place modification of a shared object file. This repository's workspaces share its object store by hardlink through a context reference, never another repository's context and never your local checkout, so an in-place write is visible in every workspace and in the reference, and re-materialization does not necessarily detect it. A difference in the object's content or mode is repaired, per workspace: re-materializing the affected workspace with a current client repairs that workspace and the context reference, and no sibling; a released pre-v0.6.0 client repairs it too, without ever detecting the difference — its comparator sees every object of that workspace as changed once a v0.6.0 pass has touched it, because that pass writes the transfer time rather than the source's, so the released client's own re-materialization replaces every object with a private copy, leaving that workspace correct but un-shared while the context reference and every sibling it does not re-materialize keep both their links and the damage. A modification-time-only or ownership-only difference lives on the shared inode and is repaired by no materialization; it clears only once every entry naming that inode is removed — each affected workspace by `rexec clean --all` or `rexec reclaim`, and the context reference by `rexec reclaim`, never `rexec clean --all` alone, which leaves the reference to hardlink the same inode back. Removing the context reference repairs nothing.

The context is a real `.git` directory inside the mirror, so ordinary Git discovery finds it from any subdirectory and from any child process a build or test runner forks; no environment variable and no change to how commands are invoked is involved. A `git worktree` checkout is covered too: HEAD and the index come from the checkout's own Git directory and the objects and refs from the one it shares, so the worker sees your branch and your staged state.

Consistency is proven before the command starts, and it means that history, refs, HEAD, and the index describe the same revision and staged state the mirror was taken from. The working tree may still differ from HEAD on the worker, exactly as it does in your checkout. `rexec` verifies that local HEAD did not move during the transfer, that the worker resolves HEAD to the same commit, and that it resolves it through the materialized context rather than an enclosing repository; anything unproven exits `22` before the command runs.

Transfer churn is tolerated only where it is safe to be. A ref, `packed-refs`, `shallow`, HEAD, or the index disappearing mid-transfer is an ordinary local Git operation — `git branch -d`, a stash, or a background fetch — and cannot make the remote context wrong about any revision the caller can name, so `rsync`'s exit `24` there is retried once and then accepted. The object store is not: a concurrent `git gc` can prune a reachable loose object after the retry's file list is already built, while the pack that replaced it is absent from that same list, and the consistency proof above compares HEAD text without reading the commit object, so an incomplete store would otherwise be declared ready. An object-store pass whose retry still churns therefore fails the sync instead of being accepted — exit `22` before the command starts for the workspace's own pass, degrading to a private, unshared object store for that workspace when it is the context reference's pass that churns.

`rexec` also refuses to follow a symlink standing in for a Git-context directory. If the worker-side `.git`, `.git/objects`, or the context reference's own directory or `objects` child has been replaced with a symlink, the sync fails rather than adopting the link's target as the containment root and materializing or deleting objects there. As with object-store churn, a reference-side refusal degrades that workspace to a private object store; a workspace-side refusal fails the invocation before the command starts.

The transfer is an allow-list — objects, refs, `packed-refs`, `shallow`, `HEAD`, and `index` — so `.git/config` never leaves the workstation and no credential helper, signing key, or token-bearing remote URL reaches the worker. Hooks and reflogs are not sent either; `rexec` generates a minimal remote config declaring only the object format and that the repository is not bare. The cost is a one-time transfer of the object store, incremental thereafter. Nothing a worker-side Git command writes can reach the local checkout — synchronization is one way, only `--pull` returns anything, and `--pull` refuses `.git` outright — and the whole context is rebuilt on the next synchronization. A repository whose object store borrows through `objects/info/alternates` is refused, because the borrowed store does not exist on the worker.

Run `rexec help git-context` for the same reference at the terminal.

One residue survives by design: content that matches an exclusion but sits inside a directory still present locally. That content is indistinguishable from the worker-generated cache the mirror exists to keep warm, so `rexec` never claims to remove it — whether it predates the exclusion or was mirrored moments before the rule was added. `rexec clean` is the one remedy; after newly excluding a secret, run it so the next synchronization rebuilds the mirror without that content.

Every worker directory is reported by the worker and validated by the client, which appends only its own contained workspace identity:

```text
<workspaces>/<workspace-id>/worktree   the rsync mirror of the repository
<workspaces>/<workspace-id>/           this workspace's own mutable state, beside the mirror
<scratch>/<10-hex>/<8-hex>              one command's compact worker-owned TMPDIR
<tools>/<identity-digest>/             shared immutable installations
<receipts>/<identity-digest>.json      the receipt that makes one installation usable
<cache>/                               the shared download cache used by every workspace
```

The workspace id is derived from the source hostname and the canonical path of the repository root, so separate clones and source machines never collide. The mirror is disposable. Everything shared lives outside every workspace, so no ordinary run and no `clean` variant can remove it.

Configured `[env]` values reach only the remote command; nothing from the caller's local environment is forwarded implicitly. `{remote_state}` expands to this workspace's directory on the worker and `{remote_cache}` to the worker's shared download cache root, both after the worker reports its roots. `TMPDIR` is reserved: v0.7.0 assigns each command a private path below the worker-owned scratch root, normally `/srv/rexec/s/<10-hex>/<8-hex>`. The complete rexec-created base is at most 32 bytes, leaving 75 bytes of Linux's 107-byte UNIX-domain pathname budget for tools that append their own socket name; rexec promises that base bound, not a bound on a tool's complete pathname.

The scratch root must be a disk-backed real directory, never a symlink, and must be outside both the workspace tree and the shared store. The per-workspace namespace carries an `.owner` marker containing the full workspace identity, so the shortened 10-hex namespace token cannot silently alias a different workspace. The wrapper creates a fresh 8-hex invocation leaf, removes that leaf on normal command exit or cancellation, and refuses an unsafe scratch path rather than following it. `rexec clean --cache`, `rexec clean --all`, and `rexec reclaim` remove a matching scratch namespace only while its owner marker matches the workspace they are removing. This is containment and lifecycle management for rexec-owned paths, not a defense against a command's own background descendant racing its cleanup. Do not commit secrets in `.rexec.toml`; use `--env` for a one-off value.

## AUTOMATIC PARALLELISM

The worker reports its effective logical CPU count from online CPUs, the process affinity mask, and any cgroup quota, whichever binds first. Effective jobs use this precedence:

```text
--jobs N > [execution] jobs > detected worker CPUs
```

The positive result is exported as `REXEC_JOBS` for every remote command. With automatic rewriting enabled, recognized argv forms receive these options:

| Command form | Injected option |
| --- | --- |
| `make`, `gmake`, `ninja` | `-j N` |
| `cmake --build DIR ...` | `--parallel N`; configure/generate mode is unchanged |
| `pytest`, `py.test` | `-n N` when pytest-xdist is importable in that environment |
| `python[3] -m pytest` | `-n N` under the same xdist check |
| `uv run pytest`, `uv run py.test` | `-n N` under the same xdist check |
| `uv run python[3] -m pytest` | `-n N` under the same xdist check |
| `coverage run -m pytest` | `-n N` under the same xdist check |
| `python[3] -m coverage run -m pytest` | `-n N` under the same xdist check |
| `uv run coverage run -m pytest` | `-n N` under the same xdist check |
| `uv run python[3] -m coverage run -m pytest` | `-n N` under the same xdist check |
| `go`, `cargo`, shell mode, other commands | Never rewritten; `REXEC_JOBS` remains available on the worker |

An explicit `-j`, `--jobs`, `--parallel`, `-n`, or `--numprocesses` form always wins. `--no-auto-parallel` and `auto_parallel = false` suppress rewriting but still export jobs. Failed CPU detection degrades the optimization rather than the invocation: the run continues with no `REXEC_JOBS` and no rewriting, and `-v` explains why.

## EVERYDAY USAGE

```bash
rexec -- uv run pytest
rexec -- cargo test
rexec -- uv run ruff check .
```

Run a shell expression instead of an argv list:

```bash
rexec --shell 'uv run pytest -k "not slow"'
```

Because an invocation is an ordinary shell command with streamed output and a meaningful exit code, it drops directly into VS Code tasks and coding-agent tool calls (see the example below); no dedicated remote-execution API is needed.

## EXECUTION MODEL

Options precede `--`; every later word belongs verbatim to the requested argv. `--shell` instead runs one explicit shell expression and cannot be combined with argv mode. Standard input is forwarded unchanged in both modes, output and errors stream live, and a subdirectory invocation runs from the matching worker subdirectory.

The pipeline is: validate configuration, validate worker compatibility, converge the declared tools, take the workspace lock, synchronize convergently, resolve the job count and optionally transform the argv, execute, then perform requested pulls. Cancellation before the command start exits `21` with no command started; cancellation after it exits `23`, because completion is unknown. Neither is ever retried.

## TRANSPORT

`rexec -- <command>` and `rexec sync` open one SSH multiplexing master per invocation, using OpenSSH's `ControlMaster`, and send every worker session through it: each `ssh` call and the remote shell of each `rsync` transfer. An invocation therefore pays one SSH handshake rather than one per step. The master belongs to that invocation alone. No other invocation connects to it, and it is stopped when the invocation ends, including on Ctrl-C and `SIGTERM`. If `rexec` is killed with `SIGKILL`, the Linux parent-death signal stops the master with it.

**Control directory.** The master's control socket lives in a private `0700` directory named `rexec-mux-<pid>-<random>`, holding a socket named `s`, under `$XDG_RUNTIME_DIR` when that is a usable private directory and otherwise `/tmp`. `$TMPDIR` is never used, and the whole socket path is at most 90 bytes. The directory is removed at exit. A `SIGKILL`ed client can leave it behind as inert residue; the next `run` or `sync` removes any such directory whose process is gone before creating its own. If no base is usable, the invocation exits `21` before any worker session.

**Precedence over your SSH configuration.** `rexec` puts `ControlMaster=no`, its own `ControlPath`, and `ControlPersist=no` on every session's command line, and OpenSSH takes the first value it obtains, so these options override any connection-sharing setting for the alias in `~/.ssh/config` for these two operations. A `ControlMaster auto` or `ControlPersist 10m` declared there neither adds a second connection nor leaves a background master behind. There is no opt-out key.

**No direct fallback.** Each session also carries a guard that makes an attempt to connect on its own fail at once as an ordinary `ssh` exit `255`, so a session whose master is gone can never silently reconnect. Before the workspace is held, a master found dead is replaced. Once it is held, the master is never replaced: its loss is transport loss for every session riding it, classified by the phase in effect exactly as a lost `ssh` transport is without multiplexing, with no new status or reason. The diagnostic names the loss: `the invocation's ssh multiplexing master had exited`.

**First-contact failures.** A master that cannot be started or made ready fails before anything is transferred and before any command starts. No usable control directory, a creation or verification failure, or an `ssh` that cannot be started exits `21` with reason `client_config`. A master that exits before it is ready, such as a connection, host-key, or authentication failure, exits `20` with reason `worker_unavailable`. Cancellation while waiting exits `21` with reason `pre_command_cancelled`. Teardown failures change no status and appear only in `diagnostics.log`.

**`MaxSessions`.** Sessions share one connection, so the worker's `sshd` must permit at least three at the peak: the workspace-span holder, the command wrapper, and one transfer or remote process-group termination. A refused session fails as transport failure in its phase, with no fallback. Raise `MaxSessions` on the worker rather than looking for a client setting.

**Management commands.** `setup`, `doctor`, `clean`, `reclaim`, and the other management commands keep one direct connection per step. Multiplexing them is deferred (WH-006).

**Retrieval.** `--pull` resolves every requested path in one round trip and sends all direct paths in one shared `rsync`; see [ARTIFACT PULL](#artifact-pull) for the aliased-path exception.

**Costs that remain.** Multiplexing removes the repeated handshake and the per-path pull sessions. It does not remove the one handshake the master pays, the channel open and round trip of each remaining step over the shared connection, one `rsync` startup for the shared pull plus one for each aliased path, the Git-context phase's sequential guard and transfer sessions (each still pays its own round trip; collapsing them is separate future work), or the worker-side work itself: copying changed files, converging tools, and running your command take as long as they take on the worker. On the reference worker at roughly 120 ms of round-trip time, [the NFR-007 receipts](evidence/issue-25-transport/receipts.md) record median total durations of 41.8 s before and 14.0 s after for no pulls, 60.1 s and 15.4 s for 5 pulled paths, and 133.6 s and 15.4 s for 25; median retrieval fell from 18.3 s to 1.4 s for 5 paths and from 91.7 s to 1.4 s for 25. The Git context (`[sync] git_context`) remained the largest phase, at a median of about 8.7 s. These are measurements from one worker and one network path, not guarantees: round-trip time is environmental, and your durations will differ.

The same receipts name the builds and environment, and [the live acceptance record](evidence/issue-25-transport/live-acceptance.md) records cancellation, master-loss, and client `SIGKILL` behavior on that worker.

## POLICY FLAGS

| Flag | Effect |
| --- | --- |
| `--jobs N` | Worker job count (N >= 1); overrides detection and `[execution] jobs`. |
| `--no-auto-parallel` | Export `REXEC_JOBS` but do not rewrite argv to inject a parallelism flag. |
| `--env NAME=value` | Forward one environment entry to the remote command (repeatable); `TMPDIR` remains rexec-owned. |
| `--shell 'expr'` | Run `expr` through the worker's shell instead of an argv after `--`. |
| `--pull path` | Copy a worker artifact back after execution (repeatable). `.git` and paths beneath it are always refused. All direct paths share one resolution and one transfer; see [ARTIFACT PULL](#artifact-pull). |
| `--no-wait` | Fail immediately when the workspace lock is held; valid for run, `sync`, and `clean`. |
| `-v`, `-vv` | Info- and debug-level diagnostics on stderr. For `run` and `sync`, both also show phase progress. |
| `--version` | Print the rexec version and exit. |
| `-h`, `--help` | Print the built-in manual on stdout and exit `0`; also valid after a subcommand. |

The v0.1 execution-policy options are removed, along with the fallback switches and the user-configuration selector. Each is rejected by name with the reason for its removal rather than reported as an unknown flag, so a script that still passes one is told what changed.

## SUBCOMMANDS

### `rexec setup [--check|--upgrade]`

Converge the worker to what this repository declares: `[provision.debian] packages` and `[tools]`. It is the only command permitted to install a system package. Packages are installed with typed non-interactive apt as separate argument values, never through a shell; Debian is the supported worker family and no other package manager is driven. Apply mode may run `sudo` on the worker and prompt on the terminal; `--check` never mutates and therefore never prompts, exiting `3` for drift and `0` when converged. `--upgrade` also upgrades already-installed declared packages. Setup is the only mode that reclaims proven-orphan install residue, and it refuses to mutate the shared store when the worker reports less than the required free space. In the v0.7.0 `store-v2` protocol, a receipt is warm only when its `.rexec-contribution` resolves physically inside that identity's final store directory. A missing, malformed, escaped, or broken contribution is treated as cold and setup repairs it under the shared-store lock; it is never activated as a warm tool. Declared project requirements are probed only, never remedied by setup. Any declared `[project.requirements]` path absent on the worker is drift: `--check` reports it and exits `3` without mutating, exactly as it does for a missing package or tool. If packages converge but a declared tool cannot be resolved, or a declared project requirement is still missing, setup exits `25` and names it. Setup keeps one direct SSH connection per step; only `run` and `sync` share a master (see [TRANSPORT](#transport)).

### `rexec doctor`

Checks local `git`/`rsync`/`ssh`, the root configuration, reachability and noninteractive authentication, the worker's baseline/store/layout schemas, mise release and platform, the reported worker roots, storage categories and free space, declared tools, required executables, the effective Debian package list, declared project requirements, and whether the mirror carries Git metadata — absent by default, present when `[sync] git_context` is enabled. It prints one `[ok]`, `[warn]`, `[fail]`, or `[skip]` line per check and ends with `ready`/exit `0` or `not ready`/exit `21`. After baseline validation, doctor repairs a rejected existing declared-tool identity under the worker-wide lock and then checks its fresh health. It never installs a missing declared tool, installs or upgrades Debian packages, or reclaims unrelated residue; use `rexec setup` for those changes. `rexec setup --check` remains read-only and reports unhealthy or missing tools as drift. A failed SSH or exact v1/v2 compatibility check skips the checks that depend on it: a v0.7.0 client requires the v2 baseline, protocol, store, and layout records and fails closed on any mismatch. A surviving v0.1 user-level file is reported as present but inactive, with none of its values read. When `[provision.debian] packages` is left at the compiled baseline and the worker is not Debian, the package check is skipped rather than failed: the baseline is rexec's own expectation, not something the repository declared.

Doctor keeps one direct SSH connection per step rather than a multiplexing master (see [TRANSPORT](#transport)).

`[warn]` is advisory capacity guidance and never changes the verdict or the exit status: a run with a `[warn]` line still ends `ready`/exit `0`. It fires on two thresholds against the worker volume — free space below four times the 5 GiB shared-mutation floor (20 GiB), or workspaces holding more than half the volume — and each line names the number that triggered it plus the remedy (`rexec clean --all` per repository, or `rexec reclaim` for workspaces no repository still claims).

A failed reachability check (`ssh` never reaching the worker) appends a `— tailnet: …` clause naming which of six states the local `tailscale status --json` found for the configured host, when `tailscale` is present: the peer offline (`peer offline (last seen N ago)`); the peer advertised online but its last handshake is stale, so the datapath is likely dead (`peer advertised online but … — datapath likely dead`); the peer's handshake dated in the future, so no age is trustworthy (`peer handshake time is in the future (clock skew?) — layer cannot be judged`); the peer reachable via relay or direct path, making the ssh layer itself the suspect (`peer active via relay|direct — ssh layer … is the suspect`); the host not found among tailnet peers (`host is not a tailnet peer`); or the probe itself unavailable (`status unavailable`). If Tailscale is absent, the check skips this clause. Because `remote.host` is an `ssh` destination and may be an alias, the peer is matched against both the configured host and the destination `ssh -G` resolves it to. The probe is local, read-only, and only ever appends to the unchanged `[fail]` line; the `tailscale`/`ssh` subprocess phase is bounded to 5 seconds in total (executable lookup and JSON decoding fall outside that bound) — it cannot turn a failure into a success, and it says nothing for an authentication or `BatchMode` failure, which already proves the tailnet layer works.

### `rexec preview`

Run `rexec preview` before the first sync and after changing exclusions. It prints the configured SSH alias, the Git context setting and eligible paths relative to the checkout root. Local rsync applies the same sender filters as a push in a dry run against an empty directory. Keep `TMPDIR` outside the checkout. Preview makes no SSH connection and writes no run record.

The list includes unchanged files and can include untracked and Git-ignored files. It shows neither remote deletions nor the Git objects and history sent separately with `git_context = true`. Exclusions cannot redact that history. A new exclusion can leave a previous copy on the worker. Save any needed worker outputs before using `rexec clean` to remove the mirror. The next sync rebuilds it.

### `rexec sync`

Converges the declared tool environment and synchronizes the workspace without executing a command. It takes the normal workspace lock and prints the mirror path and convergence-pass count; `--no-wait` is supported. With `[sync] git_context` enabled, `rexec sync` also materializes and proves the Git context, exiting `22` if the proof fails. Each later `rexec -- <command>` repeats materialization and proof so it uses the current local Git context. Like a run, `rexec sync` opens one SSH multiplexing master for the invocation and overrides any connection-sharing setting in your SSH configuration; see [TRANSPORT](#transport).

### Verbose progress

Use `rexec -v -- <command>` (or `-vv`) to see progress for a remote command, and `rexec sync -v` (or `-vv`) to see it for synchronization alone. Progress is newline-delimited stderr output: it emits a begin and end record for each phase and, while a phase is active, at most one coalesced snapshot every five seconds. The records use fixed phase, pass, and elapsed fields. The `pass` number identifies each reporting scope across the invocation; it is separate from the convergence-pass count in the final synchronization summary. Transfer snapshots also report `processed_bytes`, the cumulative reconstructed or processed rsync bytes within that pass, and `since_progress`, the time since rsync last reported transfer progress.

The phase field distinguishes compatibility checks, tool convergence, workspace-lock waiting, worker-worktree exclusion, mirror transfer, synchronization verification and recovery, Git-context proof, the boundary before command execution, and artifact pull. The command boundary is `command-execution-starting`: it says rexec is about to attempt the wrapper, not that the requested command started. The reporter stays silent while the wrapped command runs, so the absence of timer records does not establish a healthy, stalled, started, or completed command.

`processed_bytes` is not a percentage, an estimate, wire traffic, or a total for the whole invocation. An unchanged counter only means that no new transfer progress was observed; rsync can still be scanning or checksumming. If the local rsync rejects the capability probe, rexec says so explicitly and continues synchronization normally with phase-only progress and no transfer counters.

Progress works when repository logging is disabled. It is written only to stderr and is not added to diagnostic history by default. Progress records do not add filenames, command arguments, or environment values; ordinary verbose diagnostics remain separate and can include paths. If a stderr consumer stops reading, normal pipe backpressure can delay the process. A progress-sink error disables further progress without changing the requested command's exit status. `rexec status` remains a local view of the workspace-lock holder, not a live transfer monitor.

### `rexec path`

Prints this workspace's mirror path on the worker. The path is worker-owned, so this command validates the worker and asks it; it creates and changes nothing. With `-v`, diagnostics also identify the workspace id, the workspace directory, and the shared cache root.

### `rexec clean [--cache|--all [--json]]`

Removes the synchronized mirror. `--cache` removes this workspace's state beside the mirror, such as a project environment created there by the repository's own commands; `--all` removes the whole workspace directory. Cleanup takes the workspace lock, supports `--no-wait`, prints every exact target in human mode, and checks each one against the worker's reported workspaces root before building a removal command. The shared tool store, its receipts, and the shared cache lie outside that root and are never removed. A declared `[project.requirements]` path a removal would destroy is named first with its remedy; the remedy is display text and is never executed. Which paths those are follows from the targets each variant removes: a `{remote_state}`-rooted requirement lives beside the mirror, so `--cache` and `--all` destroy it while the default clean does not, and a `{remote_cache}`-rooted one is shared state no variant removes. With `--all`, a workspace held by a live invocation is not removed: it is reported as in use on the worker and was kept, retry when that run has finished, and the command still exits `0` — removal declined for that reason is not a failure.

Clean keeps one direct SSH connection per step; only `run` and `sync` share a multiplexing master (see [TRANSPORT](#transport)).

With `--all --json`, stdout is one JSON object on success: `{"schema":"rexec-clean-v1","host":"worker","workspace":"full-workspace-identity","outcome":"removed"}`. The outcome is `removed`, `absent`, or `retained`; a retained workspace has `"reason":"in_use"`. Failed or unrecognized removal emits no success object and exits nonzero. `--json` requires `--all`.

### `rexec reclaim [--workspace NAME ...] [--older-than D] [--dry-run] [--yes]`

Removes workspaces on the worker that no local checkout is using any more. A workspace outlives the branch, worktree, or checkout that created it, and `rexec clean` is run from a repository root that in those cases no longer exists, so without this command workspaces accumulate until the worker's volume fills. It is operator-invoked, never automatic: nothing prunes during an ordinary run.

Reclaim keeps one direct SSH connection per step; only `run` and `sync` share a multiplexing master (see [TRANSPORT](#transport)).

Repeat `--workspace NAME` to consider only those exact workspace identities on the configured worker, even when their original checkout is gone. A name missing from a readable listing is reported as absent; a current, recent, or unmeasurable workspace is retained. If listing records are unreadable, a missing selected name is retained because absence cannot be confirmed. Malformed and duplicate names exit `2` before worker contact. The age threshold, worker recheck, scratch owner check, `--dry-run`, and confirmation apply to selected workspaces.

`--older-than D` sets the idle threshold as a Go duration or as days with a `d` suffix, defaulting to `14d` with a minimum of `1h`; a value outside that grammar exits `2` before the worker is contacted. Every candidate is printed before anything is removed, one row per workspace with its idle age, size, and the signal that dated it: `stamp` when the workspace carries the `last-used` marker each run and sync refreshes, and `subtree` when it does not and the age came from the newest file anywhere below it. The workspace directory's own timestamp is never used — it does not change when synchronization writes deeper in the tree, so trusting it would classify mirrors that are in active use as idle. The age must be strictly longer than the threshold, so a workspace idle for exactly `--older-than` is kept. A workspace the worker could not date or size, and any directory under the workspaces root whose name is not a workspace identity, is reported as skipped and is never a candidate. A row for a workspace carrying no exclusion object carries a parenthetical note beside its name: `(no exclusion object: the pre-v0.6.0 stamp and age rules alone decide it)`.

`--dry-run` prints the report and the totals and removes nothing. Otherwise removal is confirmed: a terminal is prompted, and an invocation whose standard input is not a terminal is refused with exit `2` and told to pass `--yes`, which authorizes removal without a prompt. "Terminal" means a real terminal, so `rexec reclaim </dev/null` and a pipe are both refused rather than prompted. This repository's own workspace is listed like any other but is never removed, because the invocation is using it. Only workspaces are reachable: the shared tool store, its receipts, the shared download cache, and the install-residue root lie outside the worker's workspaces root, and every name is checked to be a single component inside that root both locally and on the worker before any removal command is built.

Immediately before removing a workspace the worker takes an exclusive lock on its last-used marker and holds it while it rechecks the age and renames the workspace aside, so a run that starts mid-removal cannot adopt a partially deleted tree. A workspace whose lease a run holds is reported as in use and kept, and one whose timestamp moved since the listing is reported and kept; those two are the recheck doing its job, so they are printed and the command still exits `0`. Only a genuine lock conflict is reported as in use; a worker whose `flock` is missing or too old to support `-E` is a failure, so `reclaim` exits 20 rather than reporting every workspace as busy. Removal itself is a rename-then-delete, not an `rm -rf` in place: the workspace is renamed aside before the tree behind it is deleted, and a `.reclaim-*` entry left by an invocation that died mid-removal is a transient grave the next removal sweeps away. A workspace whose removal was attempted and did not happen — or one the worker reported nothing usable about — is printed with its reason and exits `20`, the same status `clean` returns when one of its removals fails. `reclaimed N of M workspace(s)` is printed in every case, so a partial reclamation is never reported as success.

The workspace lock is a local sidecar on the workstation holding the checkout, so the worker cannot prove that another machine is idle. The idle threshold is the safety property; keep it comfortably longer than the longest break taken from a branch.

Limitations:

- Synchronization is now covered by the FR-031 exclusion object rather than by the lease alone: from before synchronization begins through execution and any `--pull`, a current client holds a shared lock on the workspace's exclusion object, and `reclaim` must acquire that same object exclusively — and re-check eligibility under the hold — before it can rename or delete the workspace, so a still-synchronizing workspace is kept regardless of how slow that phase is. That closure holds only while every client that has touched the workspace implements FR-031: a released pre-v0.6.0 client neither takes nor is blocked by the exclusion lock, so a workspace it shares keeps exactly the lease-only exposure below until every caller of that repository is upgraded — that is the status quo, not a regression, and it imposes no install ordering. A workspace with no exclusion object at all — one no current client has ever bootstrapped — is governed by the lease-only rules below until the first current-client invocation creates the object.
- The lease is a lock on the `last-used` file itself. A remote command that unlinks and recreates that file defeats its own lease. The worker runs caller-authoritative code, and this is not a boundary `reclaim` defends.
- A workspace no run or sync has ever written `last-used` to (any workspace predating v0.5.0, or one built by hand) is never leased at all; its subtree's newest mtime is the only guard, and that scan runs without a lock.

Run `--dry-run` first to review the candidate list, then rerun with `--yes` (or answer the prompt) once it looks right.

### `rexec config init [--force]` and `rexec config show`

`init` creates `.rexec.toml` at the Git root. The starter sets schema 1, SSH alias `rexec`, `[provision.debian] packages = []` and `[sync] exclude` patterns for common sensitive files. Review the patterns before use. For example, `.env.*` also matches `.env.example`. Omit the packages key to opt into the broader compiled Debian baseline. Existing files keep their behavior. Use `--force` only to replace a regular file. Symbolic links are always refused.

`show` prints the effective configuration, one key per line, each labelled with the source it came from — `file` or `default`. Neither action contacts the worker.

### `rexec help [topic]`

Prints the built-in manual on stdout. `rexec --help` and `rexec -h` print the same overview, and `rexec <subcommand> --help` prints that subcommand's own page — except `rexec help --help` and `rexec help -h`, which print the overview rather than a page for `help` itself. Deep-dive topics are `config`, `tools`, `migrate`, `exclusions`, `git-context`, `parallel`, `caches`, `logging`, and `exit-codes` — for example `rexec help tools` for the declaration grammar, or `rexec help migrate` for the v0.1 migration. The manual is embedded in the binary, so it works with no repository, no network, and no documentation checkout.

### `rexec version`

Prints the version and exits; a subcommand alias of the `--version` flag with byte-identical output and exit status, for a caller that reaches for a subcommand instead of a flag.

### `rexec status`

Reports who holds this repository's workspace, one field per line in a fixed order: `workspace <id>`, `lock <path>`, then the holder. The holder line is `holder free` when the workspace is idle, and otherwise `holder <invocation> pid <pid> since <time> <subcommand> <argv>` — the invocation id correlates with `.rexec/history.jsonl`, and the argv is the redacted form recorded there, never the literal command line. The worker's mirror path is not reported here; use `rexec path` for it.

Attribution is best effort, and deliberately silent rather than confident when it cannot be proven. An invocation is named only when the lock is genuinely held, the process recorded alongside it is still alive, and the record is unchanged across the check. A record left behind by a crashed invocation, a lock held by something that published no record, and a handover from one run to the next while status is reading all report as held by an unidentified invocation — or as `free` when the lock itself is free.

Strictly local and read-only: it contacts no worker, starts no SSH process, and writes nothing — not even to clean up a stale holder record — so it answers while the worker is unreachable and leaves no trace of having been asked. It never waits for the lock either, so it answers while the workspace is busy, which is when it is worth asking. Only a repository or configuration error fails.

### `rexec routing`

Prints the repository's declared `[routing]` rules: which commands its own configuration says belong on the worker under `remote`, and which must stay on the workstation under `local`, each with the reason recorded for it. A section header is printed only when that section has rules; with neither declared it prints `no routing declared`. Descriptive only — rexec matches nothing against a requested command and enforces no rule from this table, so the command exists to make the classification greppable rather than left in an agent's memory. Read-only: it changes nothing on either machine, always exits `0`, and a configuration load error is the only way to fail.

### `rexec history [--last N] [--json]`

Prints the newest N records from `.rexec/history.jsonl`, newest first, continuing into the rotated `history.jsonl.1` when the current generation holds fewer than N. `--last` selects how many records to print, must be greater than `0`, and defaults to `20`.

The default rendering is one aligned row per record under a header naming each column after the record field it shows: `started_at` (rendered in your local time zone as `2006-01-02 15:04:05`), `invocation_id`, `mode`, `exit_code`, `failure_kind` (`-` when the invocation completed normally), `duration_ms`, `sync_ms`, `lock_wait_ms`, and `exec_ms`. With no records it prints `no history recorded`. Use `invocation_id` to find the matching lines in `diagnostics.log`.

`--json` copies each selected record out verbatim instead, one JSON line per record, byte-identical to the line `history.jsonl` stores — so key order, spacing, and any field written by a different `rexec` version all survive; with no records it prints nothing, so a consumer parsing stdout never meets a prose line.

Read-only and strictly local: it contacts no worker, takes no workspace lock, and writes nothing, so it answers even while a run holds the lock, and a repository with logging disabled keeps no `.rexec/` directory. It exits `0` whenever the log is readable, including when there is none; a log that exists but cannot be read exits `21`. A partially written final line — the shape a concurrent append leaves — is skipped with a warning on stderr rather than failing the command.

## ARTIFACT PULL

Use `--pull PATH` (repeatable) to copy files or directories back from the worker workspace after the command completes, including after a non-zero command so diagnostic outputs can still return. For example:

```bash
rexec --pull dist/ -- uv build
```

Each path is repository-root-relative; absolute paths, traversal, and unsafe forms are rejected before SSH. A path whose leading component is `.git`, in any case, is refused the same way and exits `2`: the local repository is authoritative for history, refs, and the index, and the worker's copy is a disposable context. The refusal is unconditional, so it holds whether or not `[sync] git_context` is enabled. The canonical worker source must exist below the canonical mirror, so intermediate symlinks cannot expose another path. Local destination parents and targets must not be symlinks below the repository root. Pull uses non-deleting rsync semantics, so unrelated local files are preserved.

Retrieval is batched. After local validation, `rexec` resolves every requested path in one worker round trip, applying the containment rule to each path independently, and transfers all direct paths in one shared `rsync`, so each lands at the same local path with the same type as it would alone. A path is transferred individually, in request order, when the shared transfer cannot express its destination exactly: a path reached through a symlink (its canonical worker location differs from the requested one) and overlapping requests, meaning a duplicate or a path that is a prefix of another. If the shared transfer fails, each of its paths is retried once on its own so every path reports its own success or failure; cancellation, or loss of the workspace hold, ends retrieval without that retry. The cost is one resolution round trip, one `rsync` startup for the shared transfer, and one more for each individually transferred path; for the measured effect, see [the NFR-007 receipts](evidence/issue-25-transport/receipts.md). That is a measurement on one worker, not a guarantee.

A pull failure after command success exits `24`. If the command already exited non-zero, that original status is retained and the pull error is also reported. No pull is attempted when completion is unknown.

## EXIT CODES

| Code | Meaning |
| --- | --- |
| _(passthrough)_ | The requested command's own exit code, returned unchanged. |
| `2` | Usage error. |
| `3` | `rexec setup --check` found drift between declared and actual state. |
| `20` | The worker was unreachable or incompatible before the command started. |
| `21` | Client, configuration, workspace-lock, or pre-command control failure, or cancellation. |
| `22` | Synchronization or Git-context failure; the command was not started. |
| `23` | Transport failure after the command may have started; completion is unknown. |
| `24` | Artifact pull failure after a successful command. |
| `25` | Declared tools, project requirements, or required executables are still missing. |

A completed command's status is always returned as it is, including when it collides with one of these numbers. The number alone therefore never identifies a `rexec` failure; the correlated `outcome` reason recorded with it does.

Exit `22` covers two synchronization failures with opposite remedies, and only the record tells them apart: `failure_kind` is `sync_failure` when the local tree kept changing under the transfer and wants an exclusion, and `mirror_divergence` when the worker's copy held content `rexec` could not reconcile or remove — run `rexec clean` for that one.

Exit `20` and `21` also cover a multiplexing master that cannot be started or made ready, before anything is transferred: `21` with reason `client_config` for an unusable control directory or an `ssh` that cannot start, `20` with `worker_unavailable` for a master that fails to connect or authenticate, and `21` with `pre_command_cancelled` for cancellation while waiting. A master lost after that adds no status or reason; see [TRANSPORT](#transport).

Exit `21` or `22` also covers ERR-012's reason `exclusion_lost`: the FR-031 workspace-exclusion hold could not be acquired, or was already observed lost by the time the client had to decide, so nothing further was transferred, started, or retrieved. The status is `22` when the loss was observed inside synchronization or the Git-context materialization within it, and `21` otherwise; in both cases the requested command provably never started. Exit `24` also covers ERR-013's reason `pull_refused_exclusion_lost`: the requested command had already started under its own wrapper hold and keeps running to completion — it is neither cancelled nor reported completion-unknown — but the retrieval phase that would follow is refused before it begins or aborted in flight, because the hold that would have covered it ended with the wrapper. The command's own status is preserved in the diagnostic and in `history.jsonl`, and any artifact bytes already retrieved are left in place rather than deleted.

## LOGGING

`rexec` keeps a repository-local record of what it did, under `<repository-root>/.rexec/`:

| File | Contents |
| --- | --- |
| `history.jsonl` | One JSON record appended per logged invocation. |
| `history.jsonl.1` | The previous generation, kept after rotation. |
| `diagnostics.log` | Appended redacted debug diagnostics, correlated to history by `invocation_id`. |
| `.gitignore` | `*`, written on first use, so the directory ignores itself. |

The directory is created on the first logged invocation and never leaves the machine: `.rexec/` is a mandatory `rsync` exclusion alongside `.git`, so no configuration can push it to the worker. Because the directory ignores itself, adding it never dirties `git status`.

Each `history.jsonl` record carries these fields:

| Field | Meaning |
| --- | --- |
| `invocation_id` | Correlation key shared with `diagnostics.log`. |
| `started_at`, `ts`, `duration_ms` | Start, completion, and total wall-clock duration. |
| `version` | The `rexec` build that produced the record. |
| `workspace_id` | Stable per-checkout workspace identifier. |
| `host` | The configured ssh alias. |
| `mode` | `remote`, `sync`, `clean`, `setup`, or `doctor`. |
| `command_mode` | `argv` or `shell`. |
| `argv` | A redacted summary of the effective command after any parallelism rewriting. |
| `rel_dir` | The caller's directory relative to the repository root. |
| `sync_passes`, `sync_ms` | Convergence passes and their wall-clock duration. |
| `converge_ms` | Worker compatibility and tool convergence duration. |
| `tools_warm`, `tools_installed` | Declared tools reused from a receipt, and those acquired by this invocation. |
| `cpus_detected` | Worker logical CPU count, `0` when detection did not run or failed. |
| `jobs_effective` | The value exported as `REXEC_JOBS`, `0` when none was. |
| `parallel_injected` | Whether the argv was rewritten with a concurrency option. |
| `exec_ms` | Command wall-clock duration. |
| `phase`, `reason` | Last pipeline phase and a bounded single-line diagnostic when there is an error. |
| `remote_execution` | Whether execution was `not-started`, `started`, or `possibly-started`. |
| `command_exit_code` | Requested command's status, or `null` when no result is known. |
| `outcome` | The correlated reason that disambiguates `exit_code`. |
| `pull_outcome` | Artifact-retrieval reason, separate from `outcome`. |
| `preflight_ms`, `lock_wait_ms` | Availability-check and workspace-lock acquisition durations. |
| `git_context_ms` | Sanitized Git-context materialization duration, `0` when `git_context` is off. |
| `exit_code` | The status `rexec` returned. |
| `failure_kind` | Classification of a `rexec`-level failure; empty when only the command failed. `mirror_divergence` is the value that separates a broken worker mirror from the `sync_failure` local-churn case under exit `22`. |
| `artifacts`, `pull_ms` | Requested `--pull` paths and the retrieval duration. |

Records and persistent diagnostics deliberately contain no command argument values, shell source, environment values, command output, file contents, or credentials.

To diagnose a failure, find its `history.jsonl` record and search `diagnostics.log` for the same `invocation_id`. For `run` and `sync`, `diagnostics.log` also records the multiplexing master's life: the control-directory base chosen, its start, readiness latency, exit, any replacement, and the teardown result. No history field is added for it. Concurrent invocations may interleave diagnostic lines, but they do not overwrite one another. `history_max_bytes` rotates `history.jsonl` to `history.jsonl.1` and keeps exactly one previous generation; `diagnostics.log` is append-only and is not size-rotated. Logging is best-effort: if the log cannot be written, the run proceeds unaffected and the reason is reported only under `-v`. After valid configuration loads with `enabled = false`, nothing is written and the `.rexec/` directory is never created; a configuration-loading failure cannot trust settings from the invalid file and uses the built-in best-effort default.

## MIGRATING FROM v0.1

v0.2 is a hard cut. A v0.1 configuration is not upgraded in place and not partially accepted: loading fails and names the schema-1 key that replaced each v0.1 declaration, so migration is a deliberate edit rather than a silent reinterpretation. `rexec help migrate` carries the same guidance inside the binary.

| v0.1 declaration | Schema-1 replacement |
| --- | --- |
| `~/.config/rexec/config.toml` (whole file) | None. Restate every value it contributed in the root file of each repository that relied on it. |
| `[default]` | `[remote]`, with `host` as its only key. |
| `.rexecignore` | `[sync] exclude`, in the same order; then delete the file. |
| `max_sync_passes` | `[sync] max_passes`. |
| `lock_wait` | `[sync] lock_wait`. |
| `remote_state_root`, `remote_cache_root` | None. Worker directories are reported by the worker and cannot be declared. |
| `fallback_to_local` | None. Every invocation is remote-only. |
| `[provision] enabled` | None. Setup mutates only when it is run. |
| Fedora package declarations | None. The Debian worker baseline is the supported one. |
| `[provision.tools.<name>] probe` | `[tools]`, as exact versions. A probe declares no version, so this cannot be converted mechanically. |

The migration procedure is:

1. Record the repository's **effective** v0.1 configuration — compiled defaults overlaid with the user file and then the repository file. The repository file alone is not it, and a value that came only from the user layer is the one most easily lost.
2. Write the schema-1 file with `rexec config init` and restate every effective value, or record deliberately that a value changes. `schema = 1` is the only required declaration; `[remote] host` defaults to `rexec` and is declared only to name a different alias.
3. Transcribe every `.rexecignore` pattern into `[sync] exclude` in the same order, then delete `.rexecignore`. Order is policy, because rsync applies the first matching rule.
4. Replace each probe-only tool with the exact version the repository actually requires. Derive it from the repository's own source of truth — for a Go repository, the `toolchain` directive in `go.mod`.
5. Verify with `rexec config show`, which labels every value `file` or `default`, and with `rexec doctor`.
6. Confirm that every previously excluded path is still withheld, by checking the staged configuration against the ordered exclusion list above before the cutover.

### Cutover and rollback

Worker preparation is **additive**: the new baseline, owned roots, and pinned mise are staged alongside the v0.1 baseline and remain compatible with the deployed v0.1 client, so staging is not itself a cutover. The client binary and every adopting configuration then change together in one maintenance transaction, because mixed generations are not supported.

Keep every prior configuration byte sequence and the prior binary. To roll back, restore the prior binary and all prior configuration files together, ignore the candidate schema roots on the worker, and verify the restored combination before relying on it. Prior worker schema roots stay byte-identical throughout, so a rollback reconstructs only disposable state.

Rolling back past v0.6.0 needs one further step: run `rexec clean --all` in every repository that declares `[sync] git_context = true`. It is required for two reasons, not optional cleanup. First, a restored client that re-materializes a deduplicated workspace does replace every object in it — a v0.6.0 pass writes the transfer time rather than the source's, so the restored client's size-and-modification-time comparator sees every object as changed — but the result is a full private copy on fresh inodes: real space the rollback did not intend to spend, and nothing reclaims it on its own. Second, and this is where the sharing actually survives, every workspace the restored client never re-materializes keeps its object files linked to the context reference and to its siblings while that client's own wording states per-workspace disposal unqualified. `rexec clean --all` removes the whole workspace in either case, so its next materialization rebuilds a private, unshared copy and the restored client's promise is true again. A repository without the opt-in needs the binary restore alone, and the two steps may be taken per repository in any order.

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

`rexec --help` and `rexec help <topic>` (the manual embedded in the binary), `docs/specs/rexec-tool.md` and `docs/specs/rexec-worker-lxc.md` (the client and worker contracts), `docs/handoff/architecture.md` (package structure).
