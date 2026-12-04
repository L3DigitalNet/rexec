# Architecture

## Component map

- `go.mod` defines the `rexec` module and toolchain.
- `Makefile` is the canonical Go command owner; editor and CI entry points delegate to it.
- `cmd/rexec` is the CLI entry point: argument parsing, subcommand dispatch, exit-code classification.
  - `run.go` creates each command's private `TMPDIR` below worker-owned `/srv/rexec/s/<10-hex>/<8-hex>`, outside the mirror and store, with a full-identity owner marker.
  - `run.go`'s leader script also holds a shared `flock` lease on the workspace's `last-used` stamp for the command's lifetime, re-touched on `EXIT`.
  - `reclaim.go`/`manage.go` (`clean --cache`) NUL-frame worker listings, since a workspace name is untrusted input; each removal is rechecked before it runs.
  - FR-029 Git context reference: one hardlinked object store keyed on the Git common directory, shared across every workspace of that repository.
  - Only objects are shared; a workspace-side repair of drifted content or mode never mutates the reference's own inode.
  - A context reference is an ordinary workspace-root entry to `reclaim`: dated, reported, and removed by the same rules as any workspace.
  - FR-031 exclusion object: one per workspace root, created once, held shared for every sync/execute/`--pull` span, exclusively by `reclaim`/`clean --all` while removing.
  - Released by process exit, never an explicit unlock call; `clean --cache` withholds it, matching how it withholds the mirror.
  - Race-closure is conditional: closed for a workspace once every touching client implements FR-031; a workspace shared with a pre-v0.6.0 client keeps the FR-030 exposure.
  - A restored pre-v0.6.0 client never opens it; rollback (§12.3) gains no step, and a leftover object is inert.

## Package structure

- `internal/shell` — encodes argument values for safe inclusion in a remote POSIX shell command.
- `internal/safety` — validates remote (POSIX) paths before they are used in commands.
- `internal/workspace` — discovers the local repository that a rexec invocation runs against.
- `internal/lock` — cross-process advisory file lock guarding a remote workspace.
  - A `<lock>.holder` sidecar attributes a busy lock best-effort (live pid, unchanged sidecar); surfaced by `rexec status`.
- `internal/config` — loads and merges rexec's typed TOML configuration.
- `internal/parallel` — decides remote concurrency, including argv rewriting for `--jobs`.
- `internal/exec` — runs client subprocesses such as ssh and rsync; requested commands execute only on the worker.
  - On Linux, cancellation retains verified process-group identity through TERM, grace, group KILL, and reap; ordinary output drain has no cancellation deadline.
- `internal/remote` — the SSH transport that runs a local intent as a remote command.
  - `mux.go`/`muxdir.go`: one SSH master per run or `sync`, socket in a `0700` `rexec-mux-<pid>-<random>/s` under `$XDG_RUNTIME_DIR` else `/tmp`.
  - Every session and rsync shell rides it (`ControlMaster=no`, `ProxyCommand=false` guard): no direct fallback. setup, doctor, clean, reclaim stay direct (WH-006).
  - A dead master is replaced only before the FR-031 span is held; later loss is phase-classified transport loss. Cost evidence: `docs/evidence/issue-25-transport/receipts.md`.
  - Batched `--pull`: one resolution round trip, one shared rsync for direct paths; aliased or overlapping paths go singly; a failed shared transfer retries each path once.
  - `stamp.go` defines the `last-used` marker refreshed on every run/sync; `reclaim` reads its age and `flock`s it to prove no run holds the workspace.
- `internal/sync` — mirrors the authoritative local repository onto the remote workspace.
  - Nested linked Git worktrees are auto-excluded from the mirror; discovery failure fails closed with exit 21.
- `internal/provision` — converges the remote host to rexec's declared package/tool baseline; dispatches per-OS to Fedora (`dnf5`) and Debian/Ubuntu (`apt-get`) providers.
- `internal/worker` — parses the worker's compatibility record and enforces its baseline, protocol, store, and layout schemas before any mutation.
  - `doctor` repairs only a rejected existing declared exact identity; missing declared tools or packages remain drift.
- `internal/runlog` — writes rotating history and append-only correlated diagnostics under `.rexec/`, governed by `[logging]` config.
  - `rexec history [--last N] [--json]` reads the newest records across rotation; `--json` emits records verbatim.
- CLI: `rexec status` reports locally (no worker contact, no mutation); `rexec routing` prints the declared `[routing]` table.
