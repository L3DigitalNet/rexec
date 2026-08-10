# Worker Remote Execution Specification

**Date:** 2026-08-09 **Status:** Implementation specification (maintained; v1 implemented) **Target remote executor:** any POSIX/Linux host reachable through an SSH alias; `worker` is the default configured value and the reference deployment **Reference remote OS:** Fedora 44 KDE Plasma; the Debian/Ubuntu family is equally supported **Transport:** SSH + rsync **Primary use case:** Offload CPU-/I/O-heavy repository commands from a developer workstation while keeping the authoritative repository, editor, Git state, and coding agents local.

---

## 1. Executive Summary

Implement a lightweight command-line tool, `rexec`, that executes repository-scoped development commands on a remote worker workstation reachable as:

```bash
ssh worker
```

The remote worker is any POSIX/Linux machine reachable through an SSH alias. `worker` is the built-in default value of `host` and the reference deployment used as the running example throughout this document; it is not an architectural assumption. Substituting another alias SHALL require no change beyond configuration.

The local repository remains authoritative. Before each remote command, `rexec` checks whether `worker` is available. If it is, `rexec` synchronizes the current local working tree—including committed, modified, and untracked files—to a persistent mirror on `worker` and executes there using persistent remote caches. If `worker` is unavailable before remote execution begins, `rexec` transparently executes the same command locally from the caller's current working directory. Standard output, standard error, and the process exit status are returned directly to the invoking terminal in either mode.

Typical usage:

```bash
rexec -- uv run pytest
rexec -- uv build
rexec -- cargo test
rexec -- make -j24
rexec -- cmake --build build -j24
```

The design intentionally avoids:

- a shared network filesystem;
- Git commit/push requirements;
- CI as the interactive execution mechanism;
- container orchestration;
- build-system-specific remote execution;
- remote ownership of the repository;
- automatic multi-worker scheduling in v1.

The system should feel like a transparent transport layer around an ordinary shell command. When execution occurs on `worker`, `rexec` SHALL actively expose and, for supported tools, apply the remote machine's full available CPU parallelism by default.

---

## 2. Goals

### 2.1 Primary goals

The implementation SHALL:

1. Keep the authoritative repository and Git metadata on the local workstation.
2. Execute selected development commands on `worker`.
3. Operate on the current working tree, including dirty and untracked files.
4. Synchronize only deltas after initial population.
5. Execute against the remote workstation's local filesystem, not NFS, SMB, SSHFS, or another shared filesystem.
6. Preserve remote dependency/build caches across invocations where safe.
7. Stream remote stdout/stderr to the local terminal in real time.
8. return the remote command's exit status unchanged.
9. Work from ordinary terminals, VS Code tasks, and coding agents without requiring those callers to understand the remote mechanism.
10. Gracefully fall back to local execution when `worker` is unavailable before the remote command starts.
11. Never automatically re-run a command locally after remote execution may have begun.
12. Prevent overlapping invocations from corrupting a shared remote mirror.
13. Support Linux-hosted development tasks generically rather than being specific to Python.
14. Detect the usable logical CPU count on `worker` dynamically for each remote session.
15. Maximize remote CPU utilization for supported parallel build/test tools by default.
16. Preserve any explicit concurrency setting supplied by the caller.
17. Provide an idempotent way to provision `worker` with shared development tools and system packages needed for remote execution.
18. Permit direct machine-wide/user-wide development-tool installation on `worker`; sandboxing is not a design requirement.

### 2.2 Secondary goals

The implementation SHOULD:

- minimize per-command startup latency;
- make synchronization behavior inspectable;
- provide a deterministic and stable remote workspace identity;
- support explicit artifact retrieval;
- provide diagnostics for SSH, rsync, remote filesystem, and tool availability;
- be usable from both Linux and macOS clients;
- keep configuration small and understandable.

---

## 3. Non-goals

Version 1 SHALL NOT attempt to provide:

- distributed compilation across local and remote cores;
- Bazel-compatible remote execution;
- Kubernetes or container-cluster scheduling;
- automatic execution across multiple remote workers;
- CI replacement;
- cross-platform artifact equivalence;
- automatic inference and installation of arbitrary undeclared project dependencies;
- transparent filesystem virtualization;
- bidirectional repository synchronization;
- remote Git operations as part of normal execution;
- remote editor or language-server hosting;
- automatic source-control commits, pushes, or branches;
- automatic selection of local versus remote execution based on measured cost.

These may be considered independently after the basic execution model proves useful.

---

## 4. Governing Design Decisions

### D1 — The local repository is authoritative

The local repository contains the authoritative:

- source files;
- Git metadata;
- uncommitted changes;
- untracked files;
- editor state relevant to source;
- agent-modified files.

The remote repository copy is disposable execution state.

### D2 — Synchronize files; do not mount them

The remote executor SHALL operate on a local filesystem on `worker`.

Do not use:

- NFS;
- SMB;
- SSHFS;
- CIFS;
- remote VS Code workspaces as the execution foundation.

Source transfer SHALL use rsync over SSH.

### D3 — Git is not the synchronization protocol

Execution SHALL NOT require:

```text
edit -> commit -> push -> remote checkout -> execute
```

The intended flow is:

```text
edit -> save -> rexec -> rsync -> execute
```

Dirty and untracked files are therefore first-class inputs.

### D4 — Remote build state is cache, not authority

The remote mirror and its caches may be deleted without data loss.

Any artifact that matters outside the remote command SHALL be explicitly copied back or reproducibly rebuilt.

### D5 — Remote execution is opportunistic; local execution is the safe fallback

`rexec` SHALL prefer `worker`, but remote availability SHALL NOT be required for normal development commands.

Before any source synchronization or remote command execution, `rexec` SHALL perform a lightweight SSH availability preflight.

If `worker` is unavailable at that point, `rexec` SHALL execute the requested command locally from the caller's original working directory.

The fallback SHALL be visible but non-disruptive, for example:

```text
rexec: worker unavailable; running locally
```

Fallback SHALL occur only while it is known that the requested command has not started remotely.

If connectivity is lost after the remote command may have started, `rexec` SHALL NOT automatically execute the command locally. Doing so could duplicate side effects or run tests/build steps twice against different environments.

Remote command failure is also not a fallback trigger. A remotely executed command that exits non-zero SHALL return that exit status normally.

### D6 — `rexec` is a compiled Go CLI

`rexec` SHALL be implemented in Go.

The implementation SHOULD use the Go standard library for process execution, hashing, filesystem/path handling, logging, contexts, signals, and general orchestration.

Third-party dependencies SHOULD be limited to cases where implementing the behavior correctly is not worthwhile in-house, notably TOML parsing and robust cross-process file locking.

The runtime design SHALL continue to rely on the system OpenSSH and `rsync` executables rather than replacing either protocol stack in Go.

### D7 — Maximize Worker CPU utilization

Remote execution exists to consume otherwise-idle compute capacity, so `rexec` SHALL make all logical CPUs available on `worker` usable by supported workloads.

After remote preflight succeeds, `rexec` SHALL determine the logical CPU count visible to the remote process and export:

```text
REXEC_JOBS=<detected-count>
```

The default effective job count SHALL equal 100% of the detected logical CPUs.

Automatic command rewriting SHALL be narrow and command-aware. `rexec` SHALL only inject tool-specific parallelism when:

1. the command form is explicitly recognized;
2. the caller has not already supplied an equivalent concurrency setting;
3. the transformation preserves the command's intended semantics.

Unknown commands SHALL receive `REXEC_JOBS` but otherwise execute unchanged.

Caller-provided concurrency SHALL always win over automatic tuning.

### D8 — Worker is a trusted dedicated development worker

`worker` is a trusted, single-user development workstation. `rexec` SHALL therefore optimize provisioning for simplicity, performance, and reproducibility rather than multi-tenant isolation.

It is acceptable to install development tools directly on the host using the platform's normal mechanisms, including:

- Fedora system packages through `dnf`;
- user-wide language/toolchain managers where they are the canonical upstream mechanism;
- user-wide development CLIs such as `uv`;
- shared compiler/build caches.

Containers, chroots, disposable sandboxes, and per-invocation isolated environments SHALL NOT be required merely for security isolation.

This does **not** mean that all project dependencies should be globally installed. Project-scoped dependency environments remain appropriate where they prevent version collisions or are part of the ecosystem's reproducibility model. In particular:

- Python project dependencies SHOULD remain in a uv-managed project environment;
- Rust dependencies remain Cargo-managed;
- Go dependencies remain module-managed;
- Node dependencies remain project-managed.

The distinction is:

```text
host development tools/toolchains  -> shared installation is preferred
project dependency graph           -> ecosystem-native project isolation remains preferred
```

`rexec` SHALL NOT use ordinary command execution as an implicit root-level package installer. Provisioning is an explicit, inspectable operation.

---

## 5. High-Level Architecture

```text
┌──────────────────────── Local workstation ─────────────────────────┐
│                                                                    │
│ VS Code / shell / coding agent                                     │
│              │                                                     │
│              ▼                                                     │
│          rexec CLI                                                 │
│              │                                                     │
│              ├── discover repository root                          │
│              ├── preflight worker                                  │
│              ├── unavailable ───────────────► execute locally       │
│              └── available                                         │
│                    ├── acquire local workspace lock                │
│                    ├── synchronize source delta                    │
│                    └── invoke remote command                       │
│                                                                    │
└─────────────────────────────┬──────────────────────────────────────┘
                              │
                       SSH + rsync
                              │
                              ▼
┌──────────────────────────── Worker ────────────────────────────────┐
│ Fedora 44 KDE Plasma                                               │
│                                                                    │
│ ~/.local/state/rexec/workspaces/...                                │
│              │                                                     │
│              ├── persistent synchronized worktree                  │
│              └── command execution                                 │
│                                                                    │
│ ~/.cache/rexec/...                                                 │
│              ├── language/package caches                           │
│              └── optional persistent build state                   │
│                                                                    │
└────────────────────────────────────────────────────────────────────┘
```

---

## 6. Required Local and Remote Dependencies

### 6.1 Local workstation

Required:

- OpenSSH client;
- `rsync`;
- no runtime language dependency beyond the compiled `rexec` binary.

`rexec` SHALL be implemented in Go and distributed as a native executable.

The canonical installation is a clone, a build, and a symlink onto `PATH`:

```bash
git clone git@github.com:L3DigitalNet/remote-execution.git
cd remote-execution
make build
mkdir -p ~/.local/bin
ln -sf "$PWD/bin/rexec" ~/.local/bin/rexec
```

`make build` SHALL write a stable-path binary at `bin/rexec` and stamp it with the version derived from `git describe`, so the symlink continues to resolve to the freshly built binary after `git pull && make build`.

Releases SHALL be cut as Git tags. A tag push SHALL run the self-hosted release workflow, which executes the full Go gate, builds version-stamped static binaries for `linux-amd64` and `darwin-arm64`, publishes them with a `SHA256SUMS` file, and creates the corresponding GitHub release. A machine with neither a clone nor a Go toolchain SHALL be able to install by downloading a released binary, verifying its checksum, and installing it under the plain name `rexec`.

`rexec --version` SHALL report the stamped version.

`go install ./cmd/rexec` remains a valid from-source convenience path, but it is not the canonical distribution mechanism and does not stamp a version.

The implementation SHOULD target the current stable Go toolchain selected by the repository and SHOULD minimize third-party dependencies where the standard library is sufficient.

### 6.2 The remote worker

The reference worker is `worker`. Any host of a supported family (Fedora, or Debian/Ubuntu) satisfies these requirements identically.

Bootstrap requirements:

- SSH server reachable through the existing SSH host alias `worker`;
- a working shell sufficient to run the initial setup command;
- `sudo` access for the user when system packages must be installed;
- sufficient local disk space for synchronized worktrees, toolchains, and caches.

`rexec setup` SHALL be responsible for bringing the host from this bootstrap state to the supported remote-execution baseline.

The baseline SHALL include at minimum:

- `bash`;
- `rsync`;
- Git;
- basic archive/download utilities needed by supported tool installers;
- standard compiler/build prerequisites selected by configuration;
- any explicitly configured language/toolchain CLIs.

Language-specific tools MAY be installed directly and persistently on `worker`.

Examples of supported categories include:

- `uv` and Python runtimes;
- Go;
- Rust/Cargo;
- GCC and/or Clang;
- Make;
- CMake;
- Ninja;
- pkg-config;
- project-required development libraries/headers.

The exact installed package set SHALL be configuration-driven rather than hard-coded as an ever-growing universal SDK.

### 6.3 Provisioning model

Provisioning SHALL be explicit and idempotent.

Canonical command:

```bash
rexec setup
```

`rexec setup` SHALL:

1. connect to `worker`;
2. identify the remote OS and verify that the configured provisioner supports it;
3. verify required privilege escalation behavior;
4. install or update the configured baseline system packages;
5. install configured shared development CLIs/toolchains;
6. create rexec state/cache roots;
7. verify each installed tool through version/probe commands;
8. report the resulting environment.

#### 6.3.1 Supported host families

The system package provisioner SHALL support two host families, selected from `/etc/os-release` on the remote host:

| Detected OS | Family | Package manager |
| --- | --- | --- |
| `ID=fedora` | `fedora` | dnf5 (`dnf`) with `rpm` |
| `ID=debian`, or `ID_LIKE` containing `debian` | `debian` | `apt-get` with `dpkg-query` |

Provider dispatch SHALL refuse an OS outside these families rather than guessing a package manager, and a provider SHALL refuse a host whose detected family is not its own. Detection is read-only and SHALL precede any mutation.

**Fedora family.** Convergence SHALL use exactly two privileged command shapes:

```bash
sudo dnf install -y <packages...>
sudo dnf upgrade -y <packages...>
```

These invocations SHALL NOT include a `--` end-of-options operand separator. dnf5, which ships on the supported Fedora releases, rejects `--` with `Unknown argument "--" for command "install"` and exits 2, so the separator would break setup on every supported host. Operand safety SHALL instead come from package-name validation: every declared name is validated against the permitted character set — which excludes a leading `-` and every shell/glob metacharacter — before it can reach a command line. The unprivileged presence check uses `rpm -q --qf '%{NAME}\n' -- <packages...>`, where `--` is retained because `rpm` accepts it.

**Debian family.** Convergence SHALL use exactly three privileged command shapes:

```bash
sudo apt-get update
sudo apt-get install -y <packages...>
sudo apt-get install -y --only-upgrade <packages...>
```

`apt-get update` SHALL run first, and only when there is package work to do, so a converged host is not touched at all. Upgrades SHALL use `install --only-upgrade` so that only already-installed, explicitly declared packages move, and no new package is pulled in. A noninteractive apply SHALL carry `DEBIAN_FRONTEND=noninteractive` through `sudo` with `env(1)`, because sudoers resets the environment and a locally exported variable would never reach `apt-get`. The unprivileged presence check uses `dpkg-query -W -f='${Package} ${db:Status-Status}\n' <packages...>`; the status word is required because dpkg retains records for removed-but-not-purged packages. As on Fedora, operand safety comes from name validation rather than a separator.

Both families share one flow: detect, plan (read-only, noninteractive), apply, verify. Package presence is checked in a single batched query; a non-zero status from that query is an expected observation of absent packages, not a failure, so the parsed output is authoritative.

#### 6.3.2 Per-family package declarations

Configuration SHALL declare packages per family in `[provision.fedora]` and `[provision.debian]` (Section 14). A single configuration MAY populate both, because one configuration is commonly shared across machines.

A host SHALL consume only its own family's list. Packages declared for the other family SHALL be reported as not applicable to the detected family rather than silently dropped, both in the plan and in post-convergence verification. An upgrade plan SHALL cover only the declared baseline for the detected family; it SHALL never carry a package the configuration did not name.

The setup operation MAY invoke `sudo` interactively. Normal `rexec -- <command>` execution SHALL remain noninteractive with respect to privilege escalation.

`rexec` SHALL pass `sudo -n` whenever its own stdin is not a terminal, so a host that would otherwise block on a password prompt fails fast instead of hanging an unattended run. `rexec` SHALL allocate a remote tty (`ssh -t`) only on the interactive path — when stdin is a terminal and the operation is not the non-mutating `setup --check` — because a tty is what makes a remote `sudo` password prompt visible in the first place; `setup --check` is never interactive and therefore never allocates one.

Setup SHALL be safe to run repeatedly. Already-satisfied requirements SHOULD be left unchanged unless an explicit update/upgrade mode is requested.

Support:

```bash
rexec setup
rexec setup --check
rexec setup --upgrade
```

Semantics:

- `setup`: converge the host to the declared baseline;
- `setup --check`: report drift/missing requirements without modifying the host;
- `setup --upgrade`: permit configured shared tools/packages to move to newer allowed versions.

Ordinary remote execution SHALL NOT silently install missing system packages or toolchains. If a required executable is absent, fail clearly and direct the user to `rexec setup` rather than mutating the host as a side effect of a test/build command.

### 6.4 Provisioning ownership

Provisioning state is owned at two scopes.

**User-wide baseline:**

Defined in:

```text
~/.config/rexec/config.toml
```

This is appropriate for tools expected to be useful across many repositories.

**Repository requirements:**

Defined in:

```text
.rexec.toml
```

This is appropriate for additional system development packages, toolchains, or CLI requirements needed by that repository.

Repository provisioning requirements MAY extend the user-wide baseline but SHALL NOT silently remove baseline tools.

The current repository's declared provisioning requirements SHALL be included by `rexec setup` when invoked inside that repository.

---

## 7. Remote Filesystem Layout

Use XDG-style state and cache roots on `worker`.

```text
~/.local/state/rexec/
└── workspaces/
    └── <source-host>/
        └── <workspace-id>/
            └── worktree/

~/.cache/rexec/
└── <workspace-id>/
    ├── uv/
    ├── python-env/
    ├── ccache/
    ├── sccache/
    └── misc/
```

### 7.1 Workspace identity

A workspace SHALL represent one local repository checkout.

Compute:

```text
workspace_key =
    raw_source_hostname
    + NUL
    + canonical_absolute_local_repo_root
```

Then:

```text
workspace_hash = SHA-256(workspace_key)[0:12]
workspace_id   = "<repo-basename>-<workspace_hash>"
```

Example:

```text
sample-config-f22f9ebb0bc4
```

This prevents collisions when:

- multiple repositories have the same basename;
- the same repository has multiple local clones/worktrees;
- different source workstations execute against `worker`.

The raw hostname SHALL feed the hash. Only the separate `<source-host>` path segment is sanitized; hashing that many-to-one value would make names such as `build_agent` and `build-agent` collide.

The human-readable repository basename SHALL NOT be relied upon for uniqueness.

### 7.2 Source hostname

Use a stable local hostname rather than an ephemeral network address.

The implementation MAY sanitize it for path use.

---

## 8. Local Repository Discovery

For a normal invocation:

```bash
rexec -- uv run pytest
```

`rexec` SHALL determine the execution root as follows:

1. Start from the current working directory.
2. Run:

   ```bash
   git rev-parse --show-toplevel
   ```

3. If successful, use that path as the synchronization root.
4. Record the caller's current directory relative to the repository root.
5. Execute the remote command from the corresponding remote relative directory.

Example:

```text
local:
  /home/dev/projects/foo/
      packages/api/    <- shell cwd

remote:
  .../foo-<hash>/worktree/
      packages/api/    <- remote cwd
```

If no Git repository is found, v1 SHOULD fail with a clear error unless an explicit future `--root` option is implemented.

---

## 9. Synchronization Semantics

### 9.1 Direction

Synchronization is one-way:

```text
local authoritative tree -> remote execution mirror
```

The remote mirror SHALL NOT synchronize arbitrary changes back into the local repository.

### 9.2 Included content

Unless excluded, synchronization SHALL include:

- tracked files;
- modified tracked files;
- staged files as they exist in the working tree;
- untracked files;
- symlinks;
- executable permission bits.

The remote command therefore sees the developer's current saved filesystem state, not merely the last Git commit.

### 9.3 Mandatory exclusions

The following SHALL never be synchronized from local to remote:

```text
.git/
.rexec/
```

`.rexec/` is `rexec`'s own local execution log directory (Section 19). It is local observability state about the run, is meaningless on the remote host, and would otherwise be mutated by the very invocation transferring it.

The implementation SHALL also define conservative default exclusions for local machine state and common heavyweight/generated content.

Recommended defaults:

```text
.venv/
__pycache__/
.pytest_cache/
.mypy_cache/
.ruff_cache/
.tox/
.nox/
node_modules/
.DS_Store
```

Do not automatically exclude generic names such as `build/` or `target/` in the source transfer unless deliberately configured. Some repositories may contain source-controlled directories with those names.

### 9.4 Project-specific exclusions

Support an optional repository-root file:

```text
.rexecignore
```

Its syntax SHOULD use rsync-compatible exclude patterns.

Example:

```text
# local-only secrets
.env
.env.*
secrets/

# large local generated data
tmp/
scratch/
datasets/local/
```

`.rexecignore` SHOULD itself be synchronized unless excluded. The local control file SHALL be opened without following a final symbolic link; a regular or dangling link is an error, not an absent ignore file.

### 9.5 Gitignore behavior

V1 SHALL NOT automatically treat `.gitignore` as `.rexecignore`.

Rationale:

- ignored files may still be legitimate execution inputs;
- `.gitignore` is a version-control policy, not necessarily a remote-execution input policy;
- implicit use could make the remote execution environment silently differ from the local working tree.

A future opt-in `respect_gitignore = true` setting may be added if needed.

### 9.6 Deletions

Files removed locally SHALL be removed from the remote mirror during synchronization.

The rsync operation SHALL therefore use deletion semantics.

Conceptually:

```bash
rsync \
  -rlptD \
  --delete \
  --delete-delay \
  ... \
  LOCAL_ROOT/ \
  worker:REMOTE_WORKTREE/
```

Do not enable compression by default on a normal LAN; it often trades CPU for negligible transfer savings.

### 9.7 Stable-snapshot convergence

A single rsync pass can race with editor/agent writes occurring during synchronization.

To reduce the chance of executing against a partially updated source tree, synchronization SHALL converge before execution:

1. Perform an rsync pass.
2. Immediately perform another pass with change reporting enabled.
3. If the pass transfers/deletes anything, repeat.
4. Stop once a complete pass reports no source changes.
5. Abort after a configurable maximum, default `3` convergence passes after the initial transfer.

If the tree remains unstable, fail with an error similar to:

```text
rexec: local source tree changed continuously during synchronization;
remote execution was not started
```

This does not create a mathematically atomic snapshot, but it gives normal editor/agent activity deterministic quiescence semantics without introducing staging-tree copies.

Not every non-quiescent-looking pass is churn. `rsync`'s partial-transfer status (exit `23`) is ambiguous by itself: it is reported both when a file changed as it was being read — genuine churn — and when a file could not be transferred at all, such as one the local user cannot read. A pass is churn only when it also itemized a change; a pass that reports exit `23` while itemizing nothing observed a quiescent tree and failed anyway, which is a standing local defect, not source-tree instability. `rexec` SHALL distinguish the two rather than retrying a persistent defect into the convergence-limit failure of Section 18.3 (see Section 18.2).

---

## 10. Persistent Remote State

### 10.1 Worktree

The synchronized remote worktree SHALL persist between invocations.

Reasons:

- incremental source sync;
- language build-system state can be retained where appropriate;
- reduced setup latency;
- easier troubleshooting.

### 10.2 Dependency/package caches

Prefer caches outside the synchronized worktree.

For Python/uv, set remote-only environment variables similar to:

```text
UV_CACHE_DIR=~/.cache/rexec/<workspace-id>/uv
UV_PROJECT_ENVIRONMENT=~/.cache/rexec/<workspace-id>/python-env
```

This prevents local `.venv` contents from being transferred and prevents remote environment state from being deleted by source synchronization.

### 10.3 Additional caches

The implementation SHOULD allow project configuration to define remote environment variables for caches such as:

```text
CCACHE_DIR
SCCACHE_DIR
CARGO_TARGET_DIR
GOMODCACHE
GOCACHE
```

These SHOULD be opt-in where behavior is language/build-system dependent.

### 10.4 Cache correctness

Persistent caches are performance state only.

A command that requires a clean build SHALL explicitly request or perform one using the underlying build system.

`rexec` SHALL NOT claim that retained compiler/build caches are universally safe across arbitrary toolchain changes.

---

## 11. Command Execution Contract

### 11.1 Invocation syntax

Canonical syntax:

```bash
rexec -- <command> [args...]
```

Examples:

```bash
rexec -- uv run pytest
rexec -- uv run pytest tests/unit
rexec -- uv build
rexec -- cargo test --workspace
rexec -- make -j24
```

The explicit `--` prevents ambiguity between `rexec` options and the remote command.

### 11.1.1 Execution policy overrides

Default behavior SHALL be:

```text
prefer remote -> fall back locally if remote is unavailable before command start
```

Support explicit policy overrides:

```bash
rexec --remote-only -- <command> [args...]
rexec --local -- <command> [args...]
```

Semantics:

- `--remote-only`: require `worker`; fail if remote execution cannot be started safely.
- `--local`: bypass SSH, synchronization, and remote locking entirely and execute locally.
- with neither flag: prefer remote and use the guarded local fallback defined in Section D5.

`--remote-only` and `--local` SHALL be mutually exclusive.

### 11.2 Working directory

The command SHALL execute from the remote path corresponding to the caller's local directory relative to the repository root.

### 11.3 Environment

`rexec` SHALL:

- inherit a controlled remote login environment;
- add configured remote-only cache variables;
- not copy the entire local process environment by default.

Explicit environment forwarding SHOULD use:

```bash
rexec --env NAME=value -- command
```

or project configuration.

Secrets SHALL NOT be implicitly forwarded.

When falling back locally, `rexec` SHALL execute using the caller's existing local environment rather than attempting to emulate the remote environment. The diagnostic output SHALL make the execution location clear so platform-sensitive results are not confused with `worker` results.

### 11.4 Shell quoting

Default execution SHALL preserve argument boundaries.

Because SSH ultimately launches a remote shell command string, `rexec` SHALL encode each argv element using a dedicated POSIX-shell quoting function before constructing the remote command.

The quoting implementation SHALL:

- correctly preserve empty arguments;
- preserve whitespace and metacharacters literally;
- correctly escape embedded single quotes;
- be unit-tested against adversarial argument values;
- never concatenate raw, unescaped user arguments into the remote shell command.

The quoting helper SHOULD be small, internal, and independently testable rather than delegated to an arbitrary shell invocation.

### 11.5 Shell-expression mode

Commands containing shell syntax such as:

```bash
pytest | tee log.txt
cmd1 && cmd2
```

SHOULD require an explicit shell mode:

```bash
rexec --shell 'cmd1 && cmd2'
```

This keeps ordinary argv execution unambiguous.

### 11.6 stdout/stderr

Remote stdout and stderr SHALL stream to the local terminal in real time.

Do not buffer the full command output before displaying it.

### 11.7 Exit status

If the remote command exits `N`, `rexec` SHALL exit `N`, subject only to the platform's normal process-exit limitations.

Examples:

```text
remote pytest exits 0  -> rexec exits 0
remote pytest exits 1  -> rexec exits 1
remote command 127     -> rexec exits 127
```

This requirement is essential for:

- VS Code tasks;
- coding agents;
- shell scripts;
- chained validation commands.

#### 11.7.1 Reserved client exit codes

Client-side conditions SHALL use a small documented set of reserved statuses that cannot masquerade as a remote program's own result. The reserved set is:

| Code | Meaning                                                                      |
| ---- | ---------------------------------------------------------------------------- |
| `2`  | usage: the command line could not be interpreted                             |
| `3`  | `rexec setup --check` found drift; the host was not changed                  |
| `20` | the remote host was unavailable before the command started (`--remote-only`) |
| `21` | client, configuration, workspace-lock, or pre-command control failure        |
| `22` | synchronization failure; the command was not started                         |
| `23` | transport failure after the command may have started; completion unknown     |
| `24` | the command succeeded but `--pull` artifact retrieval failed                 |
| `25` | setup: packages converged but declared tools remain unresolved               |

`2` is the conventional usage status and sits deliberately outside the reserved block so that a caller can distinguish "rexec was invoked wrongly" from "the run failed". The `20`–`25` block sits outside the ranges programs (`0`–`2`), shells (`126`, `127`), and signal deaths (`128+N`) normally use.

Every other status rexec returns is the executed program's own, unchanged — including `127` for a missing remote tool (Section 18.4) and `128+N` for a locally executed fallback command killed by a signal.

A local fallback command whose own executable cannot be found (rather than being killed by a signal, or exiting non-zero on its own) SHALL likewise exit `127` — the same missing-tool status a shell would report — rather than a reserved client code. `rexec`'s own client/configuration failures are reserved to keep them from masquerading as a remote result; a typo in the requested command is not one of those, and reporting it as `21` would make it indistinguishable from a fault in `rexec` itself.

The exit-code table presented by `rexec help exit-codes` SHALL be generated from the same constants the implementation classifies with, so documentation cannot drift from behavior.

### 11.8 Standard input and terminal behavior

Normal stdin SHOULD be forwarded.

Interactive full-screen or TTY-dependent applications are not a primary v1 use case.

The tool SHOULD avoid allocating a pseudo-TTY by default so machine-readable output remains clean.

A future explicit `--tty` option may be added if needed.

### 11.9 Remote CPU parallelism

#### 11.9.1 CPU discovery

After `worker` passes SSH preflight and before the requested command starts, `rexec` SHALL detect the number of logical CPUs available to the remote process.

Preferred probe:

```bash
nproc
```

Fallback:

```bash
getconf _NPROCESSORS_ONLN
```

The result SHALL be parsed as an integer greater than zero.

Do not infer remote parallelism from the local workstation.

If detection fails, remote execution MAY continue, but automatic parallelism SHALL be disabled for that invocation and verbose diagnostics SHOULD explain why.

#### 11.9.2 Effective job count

Default:

```text
effective_jobs = detected remote logical CPU count
```

Support:

```bash
rexec --jobs N -- <command>
```

where `N >= 1`.

Rules:

- `--jobs N` overrides automatic CPU-count selection for remote execution;
- the effective value SHALL always be exported remotely as `REXEC_JOBS=N`;
- `--jobs` SHALL NOT alter the local fallback command;
- caller-supplied tool-specific concurrency options take precedence over both detection and `--jobs` injection into argv.

User or repository configuration MAY specify:

```toml
[execution]
jobs = 24
```

If `jobs` is absent, dynamic remote detection remains authoritative.

#### 11.9.3 Automatic parallelism

Support automatic command-aware parallelism by default.

Provide:

```bash
rexec --no-auto-parallel -- <command>
```

to disable argv rewriting while still exporting `REXEC_JOBS`.

The adapter layer SHALL recognize at least the following.

**GNU Make:**

For `make` or `gmake`, inject:

```text
-j <REXEC_JOBS>
```

when the caller did not already provide any of:

```text
-j
-jN
--jobs
--jobs=N
```

**Ninja:**

For direct `ninja` execution, inject:

```text
-j <REXEC_JOBS>
```

when no explicit `-j` setting exists.

**CMake build mode:**

For:

```bash
cmake --build ...
```

inject:

```text
--parallel <REXEC_JOBS>
```

when no explicit `--parallel` setting exists.

Do not alter CMake configure/generate invocations.

**Pytest:**

Recognize common pytest forms including:

```text
pytest ...
python -m pytest ...
uv run pytest ...
uv run python -m pytest ...
```

Pytest parallelism SHALL only be added when `pytest-xdist` is available in the selected remote environment.

If xdist is available and the caller did not supply `-n` or `--numprocesses`, inject:

```text
-n <REXEC_JOBS>
```

If xdist is not available, execute pytest unchanged. `rexec` SHALL NOT install xdist implicitly.

**Cargo:**

Cargo already parallelizes build work. V1 SHALL not rewrite Cargo argv by default. `REXEC_JOBS` remains available for project-specific use and future tuning based on measurements.

**Go toolchain:**

V1 SHALL not inject a blanket `-p` setting into arbitrary `go` commands. Go already schedules substantial work in parallel, and `-p` semantics vary by command context.

The remote Go process SHALL naturally see the remote machine's CPU topology; `REXEC_JOBS` remains available for explicit project use.

#### 11.9.4 Caller settings are authoritative

Examples:

```bash
rexec -- make -j8
rexec -- uv run pytest -n 12
rexec -- cmake --build build --parallel 6
```

SHALL preserve the explicit values `8`, `12`, and `6` respectively.

Automatic tuning is a default, not an override mechanism.

#### 11.9.5 Local fallback

When `worker` is unavailable and `rexec` falls back locally:

- execute the original command as supplied by the caller;
- do not inject remote-derived parallelism;
- do not export a newly synthesized remote `REXEC_JOBS`;
- do not attempt to maximize local workstation CPU usage.

Fallback changes execution location only; it SHALL not unexpectedly increase local resource consumption.

---

## 12. Concurrency and Locking

The synchronized mirror SHALL NOT be modified while another invocation is executing against it.

### 12.1 V1 policy

One active `rexec` invocation per workspace.

Before synchronization, acquire a local exclusive lock:

```text
~/.cache/rexec/locks/<workspace-id>.lock
```

Hold the lock across:

1. synchronization;
2. remote command execution;
3. artifact retrieval.

Release it after completion or failure.

### 12.2 Lock behavior

Default behavior SHOULD wait for the existing invocation to finish.

Support an option on run, `sync`, and `clean` such as:

```bash
rexec --no-wait -- ...
```

to fail immediately when the workspace is busy.

### 12.3 Why serialize

Without serialization:

```text
Invocation A syncs revision A
Invocation A starts tests
Invocation B syncs revision B
Invocation A continues against changing files
```

That is invalid execution semantics.

V1 chooses correctness over concurrent use of the same mirror.

Future concurrent execution, if needed, should use separate immutable execution slots rather than weakening this rule.

---

## 13. Artifact Retrieval

Source synchronization is one-way, but selected outputs may need to return to the local workstation.

Support explicit pull semantics.

Recommended interface:

```bash
rexec --pull dist/ -- uv build
```

Multiple paths MAY be allowed:

```bash
rexec \
  --pull dist/ \
  --pull reports/coverage.xml \
  -- uv run pytest --junitxml=reports/coverage.xml
```

### 13.1 Pull rules

Artifact paths SHALL:

- be relative to the repository root or documented remote working directory;
- remain inside the remote workspace;
- reject `..` traversal outside the workspace;
- resolve the remote root and source canonically, reject missing sources or symlink escapes, and pass the canonical source to the transfer;
- reject local destination parents or targets that are symbolic links below the repository root;
- copy only after the command completes unless explicitly configured otherwise.

### 13.2 Failure behavior

By default:

- if command execution fails, still allow explicitly requested diagnostic artifacts to be pulled;
- retain the original remote command exit code unless artifact retrieval itself prevents a requested required output from being obtained.

The implementation SHOULD report both conditions if both command and retrieval fail.

### 13.3 Platform-specific artifacts

Artifacts built on `worker` are Fedora/Linux x86_64 artifacts unless the underlying tool produces a platform-independent result.

For example:

- a pure-Python wheel may be portable;
- a native wheel is normally Linux/x86_64-specific;
- a compiled binary is not a macOS binary;
- tests executed remotely validate the remote runtime environment.

Remote builds SHALL NOT be treated as proof of compatibility with the developer's local OS or architecture.

---

## 14. Configuration

Use TOML.

### 14.1 User configuration

Default location:

```text
~/.config/rexec/config.toml
```

Recommended baseline:

```toml
[default]
host = "worker"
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
# Omit `jobs` to use all logical CPUs detected on the worker.

[provision]
enabled = true

[provision.fedora]
packages = [
  # User-selected shared development packages (dnf names).
]

[provision.debian]
packages = [
  # The same baseline expressed as apt package names.
]
```

Both provisioning tables MAY be populated at once. The host consumes only the list matching its detected family and reports the other as not applicable (Section 6.3.2).

The SSH host SHALL be exactly the configured SSH alias, for example:

```text
worker
```

Do not duplicate hostname/IP/user/key configuration already managed in `~/.ssh/config`.

### 14.2 Repository configuration

Optional repository-root file:

```text
.rexec.toml
```

Example:

```toml
[remote]
host = "worker"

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
  # Repository-specific system development packages, if any (dnf names).
]

[provision.debian]
packages = [
  # The same repository requirements as apt package names.
]

[provision.tools]
# Declarative shared tool requirements may be added here, e.g.:
# [provision.tools.uv]
# probe = "uv --version"

```

A configured `probe` SHALL be a validated command word list (argv), never a shell expression. It is split on whitespace into a command and its arguments and passed as positional parameters to a fixed, compile-time-constant remote script, which the shell exposes as `"$@"` and never re-parses as source; repository-provided probe text therefore cannot be evaluated as code. A probe containing a shell metacharacter, a quote character, a newline, or a leading-dash command word SHALL be rejected with `ErrInvalidProbe` before any remote execution is attempted, and this rejection applies uniformly to `rexec setup`, `rexec setup --check`, and `rexec doctor` — every mode that runs a probe. This closes what was previously an arbitrary-remote-shell exposure: a hostile or careless `.rexec.toml` probe could otherwise execute as shell source merely from cloning a repository and running a read-only check.

Configuration precedence SHOULD be:

```text
built-in defaults
    < user config
    < repository config
    < command-line arguments
```

### 14.3 Configuration scope discipline

V1 SHOULD avoid turning `.rexec.toml` into a general task runner.

It configures remote execution behavior and declarative remote prerequisites, not project build commands.

Provisioning declarations SHOULD prefer typed package/tool requirements over arbitrary root shell snippets. A generic `sudo_command = "..."` escape hatch is specifically out of scope for v1.

### 14.4 Scaffolding and self-documentation

Both configuration files SHALL be scaffoldable from the binary itself:

```bash
rexec config init          # writes the user configuration
rexec config init --repo   # writes <repository-root>/.rexec.toml
```

The scaffolded file SHALL contain every key with its built-in default and a one-line explanation, commented out except for the one value a fresh install must set (`host`). It SHALL refuse to overwrite an existing regular file unless `--force` is given, because that file may hold a carefully tuned configuration. A symbolic-link target SHALL always be refused, including a dangling link and including under `--force`. Parent directories SHALL be created as needed, and the written path SHALL be printed.

`rexec help config` SHALL print exactly the same annotated reference without writing anything. The scaffold and the help topic SHALL share one source so the generated file is trustworthy as documentation, and that source SHALL be validated against the configuration parser so a template can never produce a file `rexec` itself rejects.

---

## 15. SSH Behavior

Use the existing SSH alias, `worker` by default:

```bash
ssh worker
```

The configured `host` value SHALL be one SSH destination argument. Empty values, leading `-`, whitespace, and control characters SHALL be rejected before SSH. The validated value SHALL be passed verbatim after an explicit option terminator. `rexec` SHALL NOT resolve or duplicate the hostname, user, port, key, or proxy settings that `~/.ssh/config` already owns.

The implementation SHALL assume key-based or otherwise noninteractive authentication is configured.

Before synchronization, the default execution path SHALL perform a bounded SSH preflight sufficient to determine whether `worker` can accept a noninteractive command. The preflight SHOULD be inexpensive, such as executing `true` remotely with the configured connection timeout.

A failed availability preflight SHALL trigger local fallback unless `--remote-only` is active.

For automated use, SSH SHOULD be invoked with behavior equivalent to:

```text
BatchMode=yes
ConnectTimeout=5
ServerAliveInterval=15
ServerAliveCountMax=3
```

If authentication requires an interactive password prompt, `rexec doctor` SHOULD report that the setup is unsuitable for unattended agent/VS Code execution.

### 15.1 Connection reuse

OpenSSH connection multiplexing SHOULD be configured in the user's SSH configuration rather than reimplemented inside `rexec`.

Example conceptually:

```sshconfig
Host worker
    ControlMaster auto
    ControlPersist 10m
    ControlPath ~/.ssh/cm-%C
```

This is recommended, not required.

---

## 16. `rexec doctor`

Implement:

```bash
rexec doctor
```

It SHOULD verify, in order:

1. local Git availability;
2. local rsync availability;
3. local SSH availability;
4. SSH connectivity to `worker`;
5. noninteractive SSH operation;
6. remote rsync availability;
7. remote bash availability;
8. remote state/cache directory creation;
9. writable remote filesystem;
10. available remote disk space;
11. current remote OS and architecture;
12. remote logical CPU count;
13. configured baseline system packages;
14. configured shared language/toolchain commands;
15. current-repository provisioning requirements;
16. whether `rexec setup` would make changes.

Example output:

```text
rexec doctor

[ok] ssh host worker reachable
[ok] remote OS: Fedora Linux 44
[ok] remote arch: x86_64
[ok] remote logical CPUs: <detected-count>
[ok] rsync available locally
[ok] rsync available remotely
[ok] remote state root writable
[ok] remote cache root writable
[ok] uv available
[ok] python3 available

ready
```

Doctor output SHOULD be concise and machine-readable enough to diagnose failures.

### 16.1 First-class help

Help is a first-class deliverable, not a usage stub. The binary is the product's only documentation once it has been copied onto a `PATH` elsewhere, so a user holding **only the binary** — no repository, no README, no network — SHALL be able to configure and drive every feature of `rexec` from its embedded help alone.

Requirements:

1. `rexec --help`, `rexec -h`, and `rexec help` SHALL print a comprehensive manual to **stdout** and exit **0**, so that `rexec --help | less` works and a script can distinguish help from the usage error at exit `2`.
2. The manual SHALL cover, at minimum: synopsis, description of the execution model and the fallback guarantee, every subcommand, every option, configuration file locations and precedence, the parallelism model, the exit-code table, prerequisites, and the topic index.
3. `rexec help <topic>` SHALL print an embedded deep dive. The topics SHALL be at least:

   ```text
   config      complete annotated reference for both configuration files
   ignore      .rexecignore syntax, and what exclusion does not remove
   parallel    REXEC_JOBS, automatic parallelism, and its precedence rules
   caches      remote workspace layout and the [env] cache placeholders
   logging     the repository-local execution log under .rexec/
   exit-codes  every exit status rexec can produce
   ```

4. `rexec <subcommand> --help` SHALL print that subcommand's own help, repeating its usage line and flags so each page stands alone.
5. An unknown topic SHALL be rejected with a usage error listing the valid topics rather than silently printing the overview.
6. Generated sections — at minimum the exit-code table and the configuration reference — SHALL be produced from the same constants and template strings the program itself uses, so help cannot describe behavior the binary does not have.
7. Any option added to the CLI SHALL be documented in the manual in the same change; this SHOULD be enforced by a test.

Help output carries no markup and SHOULD stay within 100 columns so that no default terminal wraps it.

---

## 17. Additional Management Commands

### 17.1 Provision Worker

```bash
rexec setup
rexec setup --check
rexec setup --upgrade
```

This command owns remote host convergence as defined in Section 6.3.

It is the only v1 path allowed to install system packages or shared development tools automatically.

### 17.2 Synchronize only

```bash
rexec sync
```

Populate/update the remote mirror without executing a command.

Useful for:

- measuring synchronization cost;
- debugging excludes;
- prewarming a large repository.

### 17.3 Show workspace

```bash
rexec path
```

Print the resolved remote workspace path.

### 17.4 Clean workspace

```bash
rexec clean
```

Delete the remote synchronized worktree for the current local checkout.

A separate option SHOULD distinguish cache deletion:

```bash
rexec clean --cache
rexec clean --all
```

Destructive operations SHALL clearly print what remote path is being removed.

### 17.5 Scaffold configuration

```bash
rexec config init
rexec config init --repo
rexec config init --force
```

Write the annotated starter configuration defined in Section 14.4: the user configuration by default, or `<repository-root>/.rexec.toml` with `--repo`. `--repo` requires the current directory to be inside a Git repository; the user-level file deliberately does not, because writing it is the first thing done with a freshly installed binary.

An existing regular file SHALL NOT be overwritten without `--force`. A symbolic-link target SHALL always be refused.

### 17.6 Help

```bash
rexec --help
rexec help
rexec help <topic>
rexec <subcommand> --help
```

See Section 16.1.

### 17.7 Verbose mode

```bash
rexec -v -- ...
rexec -vv -- ...
```

Verbose output SHOULD expose:

- selected host;
- local repository root;
- remote workspace;
- sync pass count;
- files transferred/deleted;
- final remote command;
- artifact copy operations.

Do not expose secret environment values.

---

## 18. Failure Semantics

### 18.1 Worker unavailable during preflight

With the default execution policy:

```text
rexec: worker unavailable; running locally
```

Then execute the requested command locally.

With `--remote-only`, fail non-zero without local execution.

If the local fallback command's own executable cannot be found, `rexec` SHALL exit `127` — the program's own missing-tool status, per Section 11.7.1 — not a reserved client exit code.

### 18.2 Synchronization failure

If synchronization fails because `worker` becomes unreachable and `rexec` can establish that the requested remote command has not started, the default policy MAY fall back locally.

If the failure is due to a local configuration error, invalid exclude rule, local filesystem error, remote permission problem, insufficient remote disk space, or another non-availability defect, fail rather than hiding the defect through fallback.

A `rsync` partial-transfer status (exit `23`) that persists across every permitted convergence pass without ever itemizing a change — for example, one unreadable local file — SHALL be reported as a synchronization failure (exit `22`) describing a local filesystem or permission defect. It SHALL NOT be reported with the "source tree changed continuously" diagnostic of Section 9.7/18.3, which is reserved for genuine, clearing churn. Only a pass that itemizes a change drives the convergence retry; a pass that exits `23` while itemizing nothing is evidence of a standing defect, not an in-flight edit.

When `--remote-only` is active, any synchronization failure SHALL fail without local execution.

### 18.3 Source tree remains unstable

Fail without running the remote command after the configured convergence limit.

### 18.4 Remote tool missing

Allow the remote shell to return the normal command-not-found status and augment it with a concise diagnostic.

A missing remote tool SHALL NOT trigger local fallback. `worker` was available and remote execution was successfully selected; automatically changing execution environments would hide a configuration defect.

The diagnostic SHOULD identify the missing executable and, when it corresponds to a declared provisioning requirement, recommend:

```bash
rexec setup
```

Ordinary command execution SHALL NOT invoke `sudo`, `dnf`, or a language installer automatically.

### 18.5 Remote command failure

Return the same non-zero status.

Do not classify a test failure as a transport failure.

### 18.6 Connection loss during execution

Return a distinct transport failure status rather than reporting the command as successful.

The condition SHALL be classified as transport-after-start and SHALL exit `23`. The accompanying stderr diagnostic SHALL state that remote command completion is unknown.

`rexec` SHALL NOT fall back locally, re-run the command, or pull artifacts after this classification: the remote command may already have produced side effects, and a partially written output copied back would look authoritative.

Transport-after-start SHALL be recognized in each of the following cases:

1. the local `ssh` child exits `255`, the OpenSSH client's own transport status;
2. the local `ssh` child is terminated by a signal, when `rexec` did not cancel it itself;
3. the `ssh` invocation is cancelled or its wait status cannot be determined after the connection was established.

Case 2 is the substantive rule. A signalled local `ssh` child would otherwise carry the shell's `128+N` convention, but that status describes the death of the local client, not of the remote program: a remote signal death arrives as an ordinary `ssh` exit code already mapped by the remote shell. Returning `128+N` would be indistinguishable from a remote result while the remote process is most likely still running. The reclassification is therefore confined to the `ssh` child.

Two adjacent cases SHALL NOT be reclassified:

- A **local fallback command** killed by a signal keeps the normal `128+N` passthrough. There is no transport in between, so the status is exactly what the caller would have seen running the command directly.
- A **signalled `rsync`** during synchronization is a synchronization failure and SHALL exit `22`, not `21` and not `23`. The transfer was killed mid-flight; nothing remote was started.

A **pre-command control operation** — remote directory creation, cleanup, or a tool probe: anything that runs before the requested user command starts — SHALL NOT be classified as transport-after-start, even when the underlying transport fails in the same way (a signalled or `255`-exiting `ssh`). Nothing the user asked for can have started, so completion is not in doubt. Such a failure SHALL be classified as a client/remote-setup failure and exits `21`, and SHALL NOT emit the "remote command completion is unknown" diagnostic, which is reserved for the case where the requested command may already be running. Exit `23` and that diagnostic remain confined to a signalled or `255`-exiting `ssh` after the user command has, or may have, started.

An interruption that arrives during the availability preflight, before any remote command exists, is a cancelled client invocation rather than an unavailable host: it SHALL be reported as such and SHALL NOT announce a local fallback onto an already-cancelled context.

### 18.7 Artifact-copy failure

Report it separately from command execution.

Do not silently discard requested artifacts.

---

## 19. Logging and Observability

V1 does not require a daemon. Execution logging is nevertheless a required capability, not an optional extra: it is how run cost, remote core availability, and remote-versus-local benefit become measurable rather than anecdotal.

`rexec` SHALL maintain execution logs inside the local repository, under:

```text
<repository-root>/.rexec/
```

The repository root is the natural scope because a workspace is one repository checkout, and it keeps a project's execution history with the project.

### 19.1 `history.jsonl`

`rexec` SHALL append one JSON record per invocation to:

```text
<repository-root>/.rexec/history.jsonl
```

The file is append-only JSON Lines: one self-contained JSON object per line, so a truncated or concurrently appended file remains parseable line by line.

Each record SHALL capture at minimum:

```text
invocation_id             # correlation key shared with diagnostics.log
started_at
timestamp                 # completion time
total_duration
rexec_version
workspace_id
host
mode                      # remote | local-fallback | local | sync | clean | setup | doctor
command                   # redacted summary of argv as executed
relative_working_directory
sync_passes
sync_duration
detected_remote_cpus
effective_jobs
parallelism_injected      # whether argv was rewritten
execution_duration
phase                     # last pipeline phase reached, or complete
reason                    # bounded single-line diagnostic, when an error exists
remote_execution          # not-started | started | possibly-started
command_exit_code         # null when no requested-command result is known
fallback_reason
preflight_duration
lock_wait_duration
exit_code
failure_classification    # the Section 27.12 kind, or none
artifact_paths
artifact_pull_duration
```

The purpose is twofold: performance tracking across runs — elapsed time, available remote cores, and how much parallelism was actually applied — and the evidence base for the automatic local-versus-remote routing anticipated in Section 29.1.

### 19.2 `diagnostics.log`

`rexec` SHALL append debug-level diagnostics for every invocation to:

```text
<repository-root>/.rexec/diagnostics.log
```

Every diagnostic line SHALL carry the same `invocation_id` as its history record. Concurrent invocations MAY interleave complete appended lines; correlation SHALL keep their evidence distinguishable. A later invocation SHALL NOT overwrite earlier diagnostics. The file exists so that a failure can be diagnosed from the run that already happened, rather than by reproducing it under `-vv` — which is frequently impossible for an intermittent transport failure or a race in synchronization.

Terminal diagnostic verbosity remains governed by `-v`/`-vv`; `diagnostics.log` SHALL record debug-level detail regardless of the verbosity selected for the terminal.

### 19.3 Directory hygiene

The `.rexec/` directory SHALL be self-ignoring: `rexec` SHALL create `.rexec/.gitignore` containing:

```text
*
```

so the logs never appear in `git status` and cannot be committed by accident, without requiring every consuming repository to edit its own `.gitignore`.

`.rexec/` SHALL also be a mandatory synchronization exclusion alongside `.git/` (Section 9.3).

The directory, log files, and lock files SHALL be opened relative to the repository root without following symbolic links. A link at any owned log path makes logging unavailable for that invocation; it SHALL NOT redirect a truncate, append, or lock outside the repository.

### 19.4 Best-effort semantics

Logging SHALL be best-effort. A failure to create the directory, append a record, or write the diagnostics file SHALL NOT fail the invocation, alter its exit status, or delay the requested command. Such a failure MAY be reported as a warning at `-v`.

The rationale is that observability must never become a new failure mode for the primitive it observes: a read-only repository checkout, a full disk, or a permissions problem must still be able to run commands.

### 19.5 Content prohibitions

The prohibition in this section is explicit and applies to both files:

- no caller-provided command argument values or shell source; history MAY retain the executable name, argument count, and whether shell mode was used;
- no environment variable values, whether forwarded with `--env` or configured under `[env]`;
- no file contents;
- no SSH or other credentials.

Environment variable **names** MAY be recorded; their values SHALL NOT be. This prohibition covers every rendering of a command that reaches either file, including a wrapped diagnostic produced from a failed remote command: an `--env`/`[env]`-prefixed command string embedded in an error message SHALL be redacted the same way before it is logged, not only the top-level `command` field.

Execution logging is not limited to `rexec -- <command>`. The management subcommands — `sync`, `clean`, `setup`, and `doctor` — SHALL also append a `history.jsonl` record and diagnostics for their own invocation, on the same best-effort terms as Section 19.4, so that "why did `rexec sync` fail on that machine last week" is answerable from the log a management command left behind, not only from an ordinary run.

### 19.6 Configuration

A `[logging]` configuration section MAY be provided to disable logging or bound the history file's size, for example:

```toml
[logging]
enabled = true
history_max_bytes = 5_242_880
```

Size bounding SHOULD use simple size-capped rotation rather than a retention policy engine.

---

## 20. VS Code Integration

Remote execution should remain a normal shell command so VS Code requires no custom extension.

Example `.vscode/tasks.json` concept:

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

Repository-specific VS Code configuration is optional.

The core design requirement is that VS Code sees:

```text
ordinary command + streamed output + meaningful exit code
```

---

## 21. Coding-Agent Integration

Coding agents SHALL not require a dedicated remote-execution API.

They may invoke:

```bash
rexec -- uv run pytest
rexec -- uv run ruff check .
rexec -- uv run pyright
rexec -- cargo test
```

exactly as ordinary shell commands.

Repository instructions may define when remote execution is appropriate, but `rexec` itself SHALL remain policy-neutral.

Recommended semantic distinction:

```text
local command
    validates the local runtime/environment

rexec command
    validates the synchronized source on Worker

CI
    validates the declared release/support matrix
```

Do not let a passing remote command falsely imply that a platform-specific local check has passed.

---

## 22. Python/uv Recommended Profile

For Python projects on Worker, install `uv` as a shared host development tool through the provisioning layer. Allow `uv` to manage required Python runtimes and retain its download/cache state persistently.

Project dependencies SHOULD still use a per-project uv environment. This isolation is for dependency/version correctness, not host security.

Prefer persistent external uv state.

Example remote environment:

```text
UV_CACHE_DIR=~/.cache/rexec/<workspace-id>/uv
UV_PROJECT_ENVIRONMENT=~/.cache/rexec/<workspace-id>/python-env
```

Typical commands:

```bash
rexec -- uv sync --locked
rexec -- uv run pytest
rexec -- uv run ruff check .
rexec -- uv run pyright
rexec --pull dist/ -- uv build
```

When `pytest-xdist` is installed in the selected remote environment, `rexec` SHOULD automatically size pytest workers to `REXEC_JOBS` unless the caller explicitly supplied `-n`/`--numprocesses`.

`uv sync` may safely be invoked frequently because the warm cache/environment should make no-op convergence inexpensive.

For repositories that require an exact lock state, callers SHOULD use the project's normal locked/frozen flags.

---

## 23. Native Compilation Recommended Profile

Whole-command remote execution is the v1 model.

For recognized build tools, omit a job count when the intent is to consume all available logical CPUs on `worker`:

```bash
rexec -- make
rexec -- cmake --build build
rexec -- ninja
rexec -- cargo build --release
rexec -- cargo test
rexec -- go test ./...
```

`rexec` SHALL inject the detected remote job count only for the supported adapters defined in Section 11.9. Cargo and Go remain unchanged by default because they already perform internal parallel scheduling.

Potential persistent caches may later include:

```text
ccache
sccache
Cargo target directory
Go build cache
```

Do not introduce `distcc`, Bazel remote execution, or another distributed compiler system until measurements demonstrate that whole-command offload is inadequate.

---

## 24. Security Model

Assumptions (stated for `worker`, and applying equally to any configured remote worker):

- the remote worker is a trusted personal workstation on the user's LAN;
- the machine is single-user for this development purpose;
- direct installation of development tools and system development packages is acceptable;
- SSH authentication and host-key validation are already configured;
- the local and remote user accounts are trusted relative to one another.

Accordingly, containers/sandboxes are not required as a security boundary for provisioning or execution.

Nevertheless, v1 SHALL:

- use SSH rather than plaintext remote execution;
- respect SSH host-key verification;
- avoid automatic secret/environment forwarding;
- exclude `.git/`;
- prevent artifact path traversal;
- quote command arguments safely;
- never construct `rm -rf` paths from unvalidated empty identifiers;
- verify that management commands operate under the configured rexec root;
- restrict privileged package installation to the explicit `rexec setup` workflow;
- show the package/tool changes to be applied before privileged installation when interactive confirmation is available;
- never execute repository-provided arbitrary shell text as root.

`.rexecignore` SHOULD be used for local secrets that are not required remotely.

---

## 25. Performance Model

Expected command overhead after initial synchronization:

```text
local repository scan
+ small rsync delta
+ SSH command startup
+ remote process
+ optional artifact retrieval
```

This is appropriate when:

```text
remote runtime savings > synchronization + SSH overhead
```

For supported adapters, `rexec` SHOULD attempt to keep all logical CPUs on `worker` available to the workload, subject to the workload's dependency graph, memory pressure, I/O behavior, and its own scheduler.

Good candidates:

- large pytest suites, especially with `pytest-xdist`;
- pytest-xdist workloads;
- native wheel builds;
- Rust builds;
- C/C++ compilation;
- static analysis over large codebases;
- benchmarks;
- documentation builds;
- integration tests.

Poor candidates:

- trivial pure-Python wheel builds;
- sub-second lint commands;
- commands dominated by network calls;
- commands whose result depends specifically on the local OS/hardware.

---

## 26. Acceptance Criteria

The implementation is complete for v1 when all of the following pass.

Each criterion carries a one-line verification status. "Verified live on worker" means the criterion was exercised against the real host in the end-to-end pass on the stated date; anything else states exactly what has and has not been demonstrated. The statuses are maintained with the implementation and are deliberately conservative: an unverified criterion is recorded as unverified rather than assumed.

### AC-01 — Dirty working tree

Given:

- one modified tracked file;
- one untracked source file;

when:

```bash
rexec -- <verification-command>
```

then the remote command observes both files without any Git commit or push.

**Status:** Verified live on the worker 2026-08-09.

### AC-02 — Local deletion

Delete a local file that exists in the remote mirror.

After the next sync, the file no longer exists remotely.

**Status:** Verified live on the worker 2026-08-09.

### AC-03 — `.git` isolation

The remote worktree does not contain a synchronized `.git/` directory.

**Status:** Verified live on the worker 2026-08-09.

### AC-04 — Working-directory preservation

Run `rexec` from a repository subdirectory.

The remote process starts in the corresponding remote subdirectory.

**Status:** Verified live on the worker 2026-08-09.

### AC-05 — Exit status

A remote command exiting `37` causes `rexec` to exit `37`.

**Status:** Verified live on the worker 2026-08-09.

### AC-06 — Output streaming

A command producing output over time is visible locally incrementally rather than only after completion.

**Status:** Verified live on the worker 2026-08-09.

### AC-07 — Persistent Python environment

Two consecutive Python/uv executions reuse the same configured remote uv cache/environment.

**Status:** Verified live on the worker 2026-08-09.

### AC-08 — Incremental synchronization

After initial population, modifying one small file does not retransmit the complete repository.

**Status:** Verified live on the worker 2026-08-09.

### AC-09 — Remote delete protection

`rexec clean` may only delete paths beneath the configured rexec remote state/cache roots.

**Status:** Verified live on the worker 2026-08-09.

### AC-10 — Concurrency

Two simultaneous invocations targeting the same local checkout do not mutate the shared mirror while one command is running.

**Status:** Verified live on the worker 2026-08-09.

### AC-11 — Graceful offline fallback

Make `worker` unavailable before invocation.

Given:

```bash
rexec -- <verification-command>
```

`rexec` emits a concise fallback diagnostic, executes the command locally from the caller's original working directory, and returns the local command's exit status.

**Status:** Verified live on the worker 2026-08-09.

### AC-12 — Remote-only behavior

Make `worker` unavailable.

Given:

```bash
rexec --remote-only -- <verification-command>
```

`rexec` fails non-zero and does not execute the requested command locally.

**Status:** Verified live on the worker 2026-08-09.

### AC-13 — No duplicate execution after remote start

Start a remote command and then interrupt the transport after remote execution may have begun — by dropping connectivity, or by killing the local `ssh` child with a signal that `rexec` did not send itself.

`rexec` exits `23`, prints a stderr diagnostic stating that remote command completion is unknown, does not re-run the command locally, and does not pull artifacts.

A local fallback command killed by a signal still returns `128+N`, and an `rsync` killed by a signal during synchronization still returns `22`. A pre-command control operation (remote directory creation, cleanup, a tool probe) that fails the same way — a signalled or `255`-exiting `ssh` — is a distinct case and is out of scope for this criterion: it exits `21` and never emits the completion-unknown diagnostic, because nothing the user asked for had started (Section 18.6, 27.12).

**Status:** Verified live on the worker 2026-08-09 (ssh child SIGKILL → exit 23, completion-unknown diagnostic, no local re-run, no artifact pull). The control-operation distinction added above is covered by automated tests; not separately live-verified.

### AC-14 — Artifact retrieval

A command generating a declared artifact can copy that artifact back to the requested local path.

**Status:** Verified live on the worker 2026-08-09.

### AC-15 — Secret exclusion

A file excluded through `.rexecignore` is absent from the remote worktree.

**Status:** Verified live on the worker 2026-08-09.

### AC-16 — Sync convergence

If a file changes during the first synchronization pass but then stabilizes, execution starts only after a subsequent no-change pass.

**Status:** Verified live on the worker 2026-08-09.

### AC-17 — Unstable-tree failure

If the source tree changes continuously beyond the configured convergence limit, the remote command is not started.

**Status:** Verified live on the worker 2026-08-09.

### AC-18 — Remote command failure does not fallback

With `worker` available, execute a remote command that exits non-zero.

`rexec` returns that remote exit status and does not re-run the command locally.

**Status:** Verified live on the worker 2026-08-09.

### AC-19 — Remote CPU discovery

With `worker` available, `rexec` obtains a positive logical CPU count from the remote host and exports the same value as `REXEC_JOBS`.

**Status:** Verified live on the worker 2026-08-09.

### AC-20 — Make uses all detected remote CPUs

Given:

```bash
rexec -- make
```

with no explicit jobs option, the effective remote Make invocation uses `REXEC_JOBS` as its job count.

**Status:** Verified live on the worker 2026-08-09.

### AC-21 — Explicit concurrency is preserved

Given:

```bash
rexec -- make -j4
```

`rexec` does not replace, supplement, or otherwise override `-j4`.

**Status:** Verified live on the worker 2026-08-09.

### AC-22 — Pytest xdist is conditional

When xdist is available remotely and no worker count is supplied, a recognized pytest invocation receives `-n <REXEC_JOBS>`.

When xdist is unavailable, the pytest argv is unchanged.

**Status:** Verified live on the worker 2026-08-09.

### AC-23 — Local fallback is not parallelism-rewritten

With `worker` unavailable:

```bash
rexec -- make
```

falls back to the original local `make` command rather than injecting the remote job count.

**Status:** Verified live on the worker 2026-08-09.

### AC-24 — Fresh-host setup

Given a reachable host of a supported family — Fedora (the reference `worker`) or Debian/Ubuntu — with only the documented bootstrap requirements, `rexec setup` detects the family, selects the matching provider, and converges the machine to the configured remote-execution baseline for that family.

Given a host outside both families, `rexec setup` refuses with an unsupported-OS error and changes nothing.

**Status:** Verified live on the worker 2026-08-09 (setup installed ccache-4.12.3-1.fc44 via dnf5).

### AC-25 — Setup is idempotent

Run:

```bash
rexec setup
rexec setup
```

with no configuration changes between runs.

The second run issues no privileged command at all — on either family — and leaves the host in the same declared state.

**Status:** Verified live on the worker 2026-08-09 (second setup performed no transaction; check exits 0).

### AC-26 — Check mode is non-mutating

Given missing declared requirements:

```bash
rexec setup --check
```

reports the drift, exits `3`, and installs or changes nothing on either family.

**Status:** Verified live on the worker 2026-08-09 (check reported drift, exit 3, no mutation).

### AC-27 — Ordinary execution never provisions implicitly

Given `worker` is online but a declared remote tool is missing:

```bash
rexec -- <command-requiring-tool>
```

does not invoke `sudo`, `dnf`, `apt-get`, or a tool installer. It returns the shell's `127` and adds a clear provisioning diagnostic.

**Status:** Verified live on the worker 2026-08-09 (missing tool exited 127 with a provisioning diagnostic; no sudo, dnf, or installer invoked; no local fallback).

### AC-28 — Repository provisioning extends baseline

A repository-specific package/tool declaration is included by `rexec setup` for that repository without removing unrelated user-baseline requirements. Merging is per family: `[provision.fedora]` and `[provision.debian]` extend their own baselines independently.

**Status:** Verified live on the worker 2026-08-09 (missing tool exited 127 with a provisioning diagnostic; no sudo, dnf, or installer invoked; no local fallback).

### AC-29 — Project dependency isolation remains intact

Provisioning a shared Python/uv host baseline does not install a repository's Python dependency graph globally; project dependencies remain in the configured uv project environment.

**Status:** Not yet live-verified.

### AC-30 — Help is self-sufficient

Given only the `rexec` binary — no repository checkout, no README, and no network:

```bash
rexec --help
rexec help config
rexec help ignore
rexec help parallel
rexec help caches
rexec help logging
rexec help exit-codes
rexec setup --help
```

each prints to stdout and exits `0`, and together they describe every subcommand, every option, both configuration files with every key, the parallelism rules, and every exit status, sufficiently for the user to configure and operate all functionality. An unknown topic exits `2` and lists the valid topics.

**Status:** Covered by automated tests; not yet live-verified.

### AC-31 — Configuration scaffolding

```bash
rexec config init
rexec config init --repo
```

write the annotated user and repository configuration files respectively, creating parent directories as needed and printing the path written. Re-running either against an existing file changes nothing and fails; with `--force` an existing regular file is overwritten. A symbolic-link target is always refused, including with `--force`. The written content is accepted by `rexec`'s own configuration parser and matches what `rexec help config` prints.

**Status:** Covered by automated tests; not yet live-verified.

### AC-32 — Debian provisioning parity

On a Debian or Ubuntu host, `rexec setup` performs the same convergence as on Fedora using `apt-get`: `apt-get update` followed by `install -y` for missing packages and `install -y --only-upgrade` under `--upgrade`, with `DEBIAN_FRONTEND=noninteractive` on a noninteractive apply.

Packages declared only under `[provision.fedora]` are reported as not applicable to the `debian` family rather than being installed or silently dropped, and the reciprocal holds on Fedora.

**Status:** Verified live 2026-08-09 — Fedora-host skip half on the worker (apt never invoked for the Fedora declaration); Debian-host install half on a Debian 13 target (apt installed ccache 4.11.2-2, no `--` separator, idempotent, cross-family skip honored).

### AC-33 — dnf5 compatibility

The Fedora provider's privileged commands contain no `--` operand separator, so `rexec setup` succeeds on a dnf5 host instead of failing with `Unknown argument "--"` and exit 2. Operand safety is demonstrated instead by package-name validation rejecting a name beginning with `-` or containing a shell or glob metacharacter.

**Status:** Verified live on the worker 2026-08-09 (dnf5 accepted the argv; ccache installed); regression originally found during live setup, fixed and covered by automated tests.

### AC-34 — Execution logging

After one remote run and one local-fallback run in a repository, `<repository-root>/.rexec/history.jsonl` contains one record per invocation, each carrying at minimum the execution mode, the durations, and the exit code, and `.rexec/.gitignore` contains `*`.

The remote mirror contains no `.rexec/` directory.

Making `.rexec/` unwritable does not change either command's behavior or exit status.

Running `sync`, `clean`, `setup`, and `doctor` each appends its own `history.jsonl` record and correlated lines to `diagnostics.log`, on the same terms as an ordinary `rexec -- <command>` run. A later invocation does not overwrite earlier diagnostic evidence.

Every history record includes an invocation ID, start and completion times, total duration, last phase, bounded reason, remote-execution certainty, requested-command status separate from final rexec status, fallback reason, preflight duration, and lock-wait duration.

Neither file contains a value forwarded with `--env` or configured under `[env]`, including inside a wrapped diagnostic for a run that failed with such a value set; only environment variable names appear.

**Status:** Verified live on `rexec` 2026-08-09. Remote, local, fallback, sync, clean, setup, doctor, configuration failure, lock failure, unstable sync, transport-after-start, and artifact-failure records carried the expanded fields. Correlated diagnostics survived later invocations and concurrent lock failures, values and output remained redacted, history rotated once, disabled logging created nothing, an obstructed log path did not alter command success, and `.rexec/` was absent from the remote mirror.

### AC-35 — Tool probes cannot reach a shell

Given a `.rexec.toml` declaring a tool probe that contains a shell metacharacter, a quote character, a newline, or a leading-dash command word, `rexec setup`, `rexec setup --check`, and `rexec doctor` each reject it with `ErrInvalidProbe` before any remote command is built, and none of them evaluates the probe text as shell source on the remote host.

Given a well-formed probe (a plain command and arguments, e.g. `uv --version`), the probe's own exit status determines whether the tool is reported satisfied, and the probe never runs with `sudo`.

**Status:** Covered by automated tests; not yet live-verified.

---

## 27. Go Implementation Requirements

### 27.1 Repository layout

The Go project SHOULD use a conventional small-CLI layout:

```text
cmd/
└── rexec/
    └── main.go

internal/
├── config/
├── exec/
├── lock/
├── parallel/
├── provision/
├── remote/
├── sync/
└── workspace/
```

Packages SHOULD remain narrow and dependency-light.

A large framework is not justified for v1.

### 27.2 CLI parsing

Use the Go standard `flag` package unless repository requirements demonstrate that a third-party CLI framework materially improves maintainability.

The CLI SHALL preserve the canonical form:

```bash
rexec [rexec-options] -- <command> [args...]
```

Subcommands SHALL include:

```text
setup
doctor
sync
path
clean
config
help
```

`-h`/`--help` SHALL be intercepted before the standard `flag` package can report them as errors, so that help reaches stdout with status `0` rather than stderr with status `2`. `--help` SHALL be accepted after a subcommand as well as before one.

The parser SHALL reject ambiguous invocations rather than guessing.

### 27.3 External process execution

Use `os/exec`.

For long-running SSH and rsync processes:

- connect child stdout directly to `os.Stdout`;
- connect child stderr directly to `os.Stderr`;
- connect stdin where the command contract requires it;
- propagate cancellation through `context.Context`;
- preserve remote exit status where distinguishable from transport failure.

Do not capture full command output into memory merely to replay it after completion.

### 27.4 SSH transport

V1 SHOULD invoke the system OpenSSH client rather than embedding an SSH protocol implementation.

Rationale:

- existing `~/.ssh/config` remains authoritative;
- the configured alias `worker` works unchanged;
- keys, agents, ProxyJump, host-key policy, and multiplexing remain OpenSSH concerns;
- behavior stays easy to reproduce outside `rexec`.

Conceptually:

```go
exec.CommandContext(ctx, "ssh", sshArgs...)
```

Do not duplicate OpenSSH configuration parsing in Go.

The Go implementation SHALL perform the remote availability preflight before acquiring the workspace lock or invoking `rsync`, so an offline `worker` adds only bounded SSH probe latency before local execution.

The preflight result SHOULD be represented explicitly in code rather than inferred from generic subprocess errors after synchronization has begun.

### 27.5 rsync transport

V1 SHALL invoke the system `rsync` executable rather than reimplementing synchronization in Go.

The Go layer is responsible for:

- argument construction;
- exclude-file generation;
- convergence-loop control;
- exit-status interpretation;
- diagnostics.

`rsync` remains responsible for delta transfer and deletion semantics.

### 27.6 Provisioning implementation

Provisioning SHALL use a typed provider interface rather than arbitrary root shell scripts.

Implement one provider per supported host family — Fedora and Debian (Section 6.3.1) — each of which:

- verifies the remote distribution before mutation, and refuses a host of another family;
- computes the declared package/tool delta for its own family;
- invokes the remote system package manager through SSH;
- supports interactive `sudo` for explicit setup;
- supports non-mutating check mode;
- verifies installed commands/versions after convergence.

The two providers SHALL share the family-agnostic detect/plan/apply/verify flow and differ only in a small package-manager component that supplies the presence-query argv, its parser, and the ordered privileged command sequence. Those component methods SHOULD be pure, so the exact privileged command shapes are data that tests can assert without SSH.

Provider selection SHALL be a separate step from provisioning: detect the OS from `/etc/os-release`, then select the provider. Selection SHALL fail with an explicit unsupported-OS error rather than defaulting to a package manager.

The privileged surface SHALL be an allow-list: compile-time constant verbs and flags, with every appended operand a validated package name. `sudo` SHALL be reached through a single chokepoint that adds `-n` whenever stdin is not interactive, so a host that would prompt for a password fails immediately instead of blocking an unattended run forever.

The SSH transport SHALL allocate a remote tty (`ssh -t`) only when the invocation is interactive — this process's own stdin is a terminal, and the operation is not the non-mutating `setup --check`, which is never interactive. A tty is what makes a remote `sudo` password prompt answerable at all; requesting one unconditionally would pollute machine-facing output, and never requesting one would make the `-n` fail-fast path the only outcome even when a human is present to answer the prompt.

System package installation SHOULD be modeled as structured package names passed as arguments, not interpolated shell fragments. Where the package manager rejects a `--` operand separator (dnf5), operand safety SHALL come from name validation alone; the separator SHALL NOT be added back.

Applying a plan SHALL be idempotent by construction: a plan computed against a converged host lists no package work, so the command sequence is empty and no privileged command is issued at all. A plan not produced by the planner SHALL be rejected rather than applied, since only planning establishes the host's family.

Tools SHALL be re-probed after package convergence rather than trusted from the plan, because a tool may be provided by a package just installed. Tools that remain absent have no typed install recipe and SHALL be reported as an unresolved-tools condition (exit `25`), never papered over with root shell.

A configured tool probe SHALL be a validated command word list (argv), not a shell fragment. The probe's command word and arguments become positional parameters (`"$@"`) of one compile-time-constant remote script; bash never re-parses positional parameters as source, so a hostile probe word is inert data reaching `execve`, never code. Validation is defense in depth on top of that construction: a probe spanning multiple lines, containing a shell metacharacter or quote character, or whose command word begins with `-`, SHALL be rejected with `ErrInvalidProbe` before any remote command is built. This validation runs at configuration-merge time, before Plan exists, so it applies identically to `setup`, the non-mutating `setup --check`, and `doctor` — there is no probe-carrying code path that bypasses it.

The provisioner SHALL separate:

1. system package convergence for the detected family;
2. shared user-level tool installation;
3. project dependency synchronization.

Only (1) and (2) belong to `rexec setup`. Project dependency synchronization remains the responsibility of project-native commands such as `uv sync`, `go mod download`, or `cargo fetch/build`.

The Go implementation SHALL NOT execute repository-provided arbitrary commands with elevated privileges.

### 27.7 Remote CPU and parallelism implementation

Remote CPU detection SHALL be performed through the remote SSH session. Do not use:

```go
runtime.NumCPU()
```

to size remote work because that reports the local machine.

The `internal/parallel` package SHOULD own:

- remote CPU-count parsing and validation;
- effective job-count selection;
- command-form recognition;
- detection of explicit caller concurrency;
- command-specific argv transformation.

Adapter transformations SHOULD be pure functions wherever practical so they can be exhaustively unit-tested without SSH.

The effective job count SHALL also be added to the remote command environment as:

```text
REXEC_JOBS=N
```

### 27.8 Configuration parsing

Configuration remains TOML.

Use one well-maintained, narrowly scoped TOML library rather than implementing a TOML parser.

Configuration SHALL be decoded into explicit typed Go structs.

Unknown or malformed fields SHALL fail clearly, naming the configuration file and full unknown key path.

### 27.9 Workspace hashing

Use:

```go
crypto/sha256
```

over the exact workspace-key bytes defined in Section 7.1.

The first 12 lowercase hexadecimal characters of the digest SHALL form the workspace hash.

### 27.10 Local locking

The lock SHALL be cross-process and robust against concurrent `rexec` invocations.

Prefer an OS-backed advisory file lock through a small, maintained Go dependency with Unix support rather than implementing locking from lock-file existence alone.

A plain create-if-not-exists sentinel file is insufficient because stale files after crashes would create incorrect lock state.

The lock MUST cover synchronization, command execution, and artifact retrieval.

### 27.11 Path handling

Use `path/filepath` for local filesystem paths.

Remote paths are POSIX paths and SHOULD use `path`, not `filepath`, when constructing remote Linux paths.

Never assume the local path separator is valid for the remote Fedora host.

All destructive remote path operations SHALL validate that the resolved target is strictly below the configured rexec state/cache root before invoking SSH.

### 27.12 Process exit classification

The implementation SHALL distinguish:

1. remote-unavailable-before-start;
2. local client/configuration failure;
3. synchronization failure;
4. SSH transport failure after possible command start;
5. remote command exit;
6. artifact retrieval failure;
7. local-fallback command exit.

A normal non-zero exit from the requested remote program is not a transport failure.

Where the OpenSSH client makes remote command exit status available, return it unchanged.

Client-side failures SHALL use the reserved exit codes enumerated in Section 11.7.1, which do not masquerade as successful remote execution. Classification SHALL happen in exactly one place, so that no call site invents a status of its own, and callers SHALL decide policy from the classification rather than from message text.

The signal cases require care, and the rules of Section 18.6 apply: a signalled `ssh` child is transport-after-start (`23`); a signalled `rsync` is a synchronization failure (`22`); a signalled local fallback command keeps `128+N`. Only the synchronization and transport call sites may reinterpret a signal error, because the same error from a local command is a legitimate result.

A pre-command control operation (remote directory creation, cleanup, a tool probe) SHALL be classified separately from both of these, even though it also runs over `ssh`: nothing the user's command needs has started, so it is a client/remote-setup failure (exit `21`), never transport-after-start (`23`) and never accompanied by the completion-unknown diagnostic. This is the one client-side kind that shares its reserved exit code with ordinary client/configuration failures rather than owning a code of its own, because both name the same reserved range.

### 27.13 Signals and cancellation

`rexec` SHOULD handle `SIGINT` and `SIGTERM` through `signal.NotifyContext`.

On cancellation:

- stop local rsync/ssh child process groups when stdin is redirected or piped, so helper and proxy descendants do not survive;
- release the local workspace lock;
- report that remote completion may be unknown if the SSH connection was interrupted after command start, exiting `23`.

Do not falsely report a remote command as failed or successful when its final state cannot be established.

A child result observed before cancellation reaches that process SHALL win over a context cancelled afterward. A caller-owned foreground terminal is the job-control exception to process-group isolation; the interactive child must remain able to read that terminal.

An interruption arriving before a remote command exists SHALL be distinguished from an unavailable host. The availability preflight classifies every failure as remote-unavailable, so cancellation SHALL be detected by consulting the context separately; otherwise `rexec` would announce a fallback and then start the local command on an already-cancelled context.

### 27.14 Logging

Use the Go standard `log/slog` package for diagnostic logging.

Normal command stdout/stderr SHALL remain separate from `rexec` diagnostic output.

Verbose modes MAY raise diagnostic detail, but machine-facing command output must not be polluted unnecessarily.

### 27.15 Testing

The Go implementation SHALL include unit tests for at least:

- workspace ID generation;
- path sanitization;
- POSIX shell argument quoting;
- configuration precedence;
- rsync argument construction;
- remote CPU-count parsing;
- effective job-count selection;
- automatic-parallelism command recognition;
- explicit concurrency detection;
- make/ninja/CMake argv transformation;
- pytest-xdist conditional transformation;
- provisioning config merge/precedence;
- OS detection and provider dispatch, including refusal of an unsupported OS;
- Fedora and Debian package argument construction, including the absence of a `--` separator;
- per-family package selection and not-applicable reporting;
- setup/check idempotence planning;
- rejection of unsafe/arbitrary privileged command declarations;
- `.rexecignore` handling;
- remote path safety checks;
- exit-code classification.

Integration tests SHOULD cover:

- a fake or local SSH target where practical;
- rsync convergence behavior;
- locking;
- artifact pull behavior;
- subprocess stdout/stderr streaming.

Tests SHALL be runnable with:

```bash
go test ./...
```

The repository SHOULD also run:

```bash
go vet ./...
```

Formatting SHALL be enforced with:

```bash
gofmt
```

Additional static analysis MAY be added if justified, but v1 should not accumulate tooling for its own sake.

### 27.16 Build and release

A normal development build SHALL be possible with:

```bash
go build ./cmd/rexec
```

The canonical local install builds a stable-path binary:

```bash
make build      # bin/rexec, version-stamped from `git describe`
```

Release builds SHALL set version metadata through linker flags (`-X main.version=...`) and SHALL be statically linked (`CGO_ENABLED=0`) and reproducible-path (`-trimpath`). The release target SHALL produce the `linux-amd64` and `darwin-arm64` binaries plus a `SHA256SUMS` file:

```bash
make go-release-build VERSION=<tag>
```

Publication SHALL be driven by a Git tag through the self-hosted release workflow, which runs the full Go gate before building and then creates the GitHub release from the built artifacts.

The binary SHALL expose:

```bash
rexec --version
```

reporting the stamped version.

No Go runtime installation SHALL be required on machines consuming a released binary.

---

## 28. Recommended Implementation Order

### Phase 1 — Go CLI skeleton, host setup, and core transport

Implement:

- Go module and `cmd/rexec`;
- provisioning providers for the supported families (Fedora, Debian);
- `rexec setup` / `setup --check`;
- CLI parsing;
- repository discovery;
- workspace identity;
- SSH availability preflight;
- guarded local fallback;
- `--remote-only` and `--local` policy overrides;
- remote logical CPU discovery;
- `REXEC_JOBS` export;
- remote directory creation;
- rsync synchronization;
- remote cwd mapping;
- command execution;
- stdout/stderr streaming;
- exit-code propagation.

### Phase 2 — Correctness controls

Add:

- OS-backed local workspace locking;
- synchronization convergence passes;
- automatic parallelism adapters;
- `--jobs` and `--no-auto-parallel`;
- `.rexecignore`;
- POSIX-safe remote argument quoting;
- explicit failure classification;
- signal/cancellation behavior;
- `doctor`.

### Phase 3 — Persistent acceleration and provisioning refinement

Add:

- `setup --upgrade`;
- user-baseline plus repository provisioning merge;
- remote cache-root resolution;
- uv cache/environment support;
- generic configured environment variables;
- `sync`, `path`, and `clean`.

### Phase 4 — Artifacts and ergonomics

Add:

- `--pull`;
- structured verbose diagnostics with `log/slog`;
- repository-local execution logging (`.rexec/history.jsonl`, `.rexec/diagnostics.log`);
- the embedded manual and `help <topic>` deep dives;
- `config init`;
- `--version` stamped from the release build;
- VS Code task examples.

Do not implement scheduler/distributed-build features during these phases.

---

## 29. Future Extensions

Only consider these after v1 is stable and measured.

### 29.1 Automatic routing

Potential policy:

```text
short command                 -> local
CPU-heavy Linux-safe command  -> worker
GPU-tagged command            -> GPU-capable worker
platform-specific validation  -> matching host
release verification          -> CI
```

This should be policy layered above `rexec`, not embedded prematurely into the execution primitive.

### 29.2 Multiple execution slots

If agents need true concurrency within the same repository, add isolated remote execution slots:

```text
workspace/
  slots/
    <invocation-id>/
```

Do not permit concurrent mutation of a single mirror.

### 29.3 Multiple workers

A later scheduler could choose among named SSH hosts based on:

- OS;
- architecture;
- CPU;
- GPU;
- current load;
- tags.

The single-host `worker` implementation should not require a scheduler abstraction in v1.

### 29.4 Distributed compilation

If profiling shows whole-build remote execution is insufficient, evaluate:

- `sccache`;
- `ccache`;
- compiler-specific remote/distributed execution;
- `distcc`;
- Bazel remote execution for repositories already suited to Bazel.

This is a separate optimization layer.

---

## 30. Bottom Line / Recommendation

Implement `rexec` as a small compiled Go CLI using:

```text
local authoritative Git worktree
        │
        ├── preflight worker
        │      ├── unavailable -> execute locally
        │      └── available
        │             │
        │             ├── rsync delta
        │             ▼
        │      worker persistent execution mirror
        │             │
        │             ├── persistent remote caches
        │             └── remote command
        ▼
streamed output + exit code + explicit artifacts
```

The critical invariants are:

1. **local source is authoritative;**
2. **remote state is disposable;**
3. **the remote command never begins until synchronization converges;**
4. **the same remote mirror is never mutated concurrently;**
5. **remote unavailability before command start falls back locally by default;**
6. **once remote execution may have started, the command is never automatically duplicated locally;**
7. **remote command failures and remote configuration defects do not masquerade as availability fallback;**
8. **environment-specific results clearly identify whether execution occurred locally or on Worker;**
9. **supported remote workloads use all detected `worker` logical CPUs by default;**
10. **caller-specified concurrency always overrides automatic tuning;**
11. **local fallback does not inherit remote CPU-saturation behavior;**
12. **`worker` may be provisioned directly with shared host development tools; sandboxing is not required;**
13. **project dependencies remain ecosystem-managed when isolation is needed for version correctness;**
14. **only explicit `rexec setup` may mutate system/toolchain provisioning; ordinary execution never silently installs software;**
15. **remote execution remains a thin transport primitive rather than becoming a task runner or build system.**

For the stated use case, a small compiled Go CLI orchestrating the existing OpenSSH and `rsync` tools provides most of the practical benefit of a remote build/test worker while retaining a small operational footprint, no client runtime dependency, and a straightforward failure model. The remote path is deliberately optimized to consume `worker`'s full detected logical CPU capacity for recognized parallel workloads rather than relying on every caller or coding agent to remember tool-specific concurrency flags. Because `worker` is a trusted single-user development worker, the same tool also owns an explicit, idempotent provisioning path that installs shared development tools directly on the host while leaving project dependency isolation to the relevant language ecosystem.
