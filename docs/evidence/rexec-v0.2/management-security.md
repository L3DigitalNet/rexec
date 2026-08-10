# EV-006 — Management privilege, remedy non-execution, cleanup containment, and low-space proof

Sanitized summary of the committed evidence for plan task T5 (`docs/plans/2026-08-09-rexec-v0-2.md`), proof `PV-T5-001`, requirements REQ-007, REQ-011 and REQ-012.

This document records what was proven and where the proof lives. It contains no package credentials, no environment values, no command contents, no configuration bytes, and no worker endpoint identity.

## Scope

| Item | Value |
| --- | --- |
| Producing task | T5 — management and privilege-boundary cutover |
| Contracts consumed | `schema-1-config-v1`, `target-cli-v1`, `exit-reason-map-v1`, `worker-compatibility-v1`, `worker-layout-v1`, `client-protocol-v1`, `receipt-v1`, typed apt provider |
| Client surface | `cmd/rexec/{manage,config_init,main}.go`, `internal/provision/**` |
| Environment | Hermetic sandbox: private `HOME`, config and cache directories, a Git repository per test, fake `ssh` and `rsync` on `PATH`, an in-process worker transport, and real temporary directories standing in for the worker's owned roots. No network, no privileged execution, and no live worker. |

## How the proofs are run

Every management case drives the real dispatcher through the process entry point, so what is asserted is the behavior of a whole invocation rather than the shape of a function.

- `ssh` is resolved through `PATH`, so a temporary script intercepts every remote command and records both the remote command string and the complete local argv. Privileged commands (`sudo`, `apt-get`) are answered from canned data instead of being executed, which is what makes the privilege assertions safe to run on a developer workstation.
- The worker protocol is answered at the transport interface for the same reason EV-004 and EV-005 give: the compatibility probe reads an operator-owned manifest at a compiled absolute path a test cannot create. The real `internal/worker` parsing, exact-equality validation, warm receipt lookup and transaction handshake still run.
- The worker's owned roots are real directories, so the storage, residue and cleanup probes measure and delete actual filesystem state and their effects are observed directly rather than inferred from a log.

## Mutation-class proofs (REQ-011, SPEC-8T82 FR-003)

The mutation classes are proven by observation of the remote command log, not by inspection of the code:

- `doctor` issues no `sudo`, no `apt-get`, no `rm -rf`, no `mkdir` and nothing naming `mise`, performs zero cold tool transactions, and leaves inactive residue present on disk afterwards.
- `setup --check` issues none of those either, performs zero cold transactions, takes no lock, and leaves reclaimable residue in place; it reports drift with status `3` instead of a failure status.
- An ordinary run issues no `apt-get`, no `sudo` and not even a package query: the run lifecycle constructs no provisioning runner at all.
- `config show`, `config init` and a rejected command line contact the worker not at all.
- `path` performs a read-only compatibility probe and issues no `mkdir`, `rm -rf` or `apt-get`.

## Privilege and serialization proofs (REQ-011, SPEC-8T82 IR-005, FR-006)

- The only privileged commands any mode emits are the typed apt shapes `apt-get update`, `apt-get install -y <declared...>` and `apt-get install -y --only-upgrade <declared...>`, with the declared package names appended as separate argv words that passed the name charset three times. There is no generic privileged-command escape hatch.
- Every privileged command is wrapped in `flock -- <worker lock path> …`, addressing the same lock file the cold tool transaction takes from the other side, so package and tool mutation cannot overlap. The wrapping is proven both end to end (the recorded remote command carries `flock` and the worker-reported lock path) and at the boundary itself, where a unit case shows a privileged command wrapped and an unprivileged probe left unwrapped.
- Read-only probes are deliberately never wrapped, which is the concurrency requirement: a diagnostic must not queue behind an unrelated cold install.
- An unattended invocation allocates no TTY and reaches `sudo -n`, so a worker that would prompt fails immediately instead of blocking. With a terminal on standard input the invocation allocates a TTY so a prompt has somewhere to appear, and `--check` allocates none even from a terminal because it can never prompt.

## Baseline-ownership proofs (REQ-011, SPEC-8T82 FR-011)

- No privileged command names `mise`, and none performs a distribution upgrade: the pinned release, the baseline commands, the owned roots and the container are operator-owned.
- A worker whose reported mise release does not match the pin is refused before any mutation: `doctor` reports the incompatibility as a failed check and `setup` exits `20` with no `apt-get`, no `sudo`, no removal and zero cold transactions.

## Capacity proofs (REQ-012, SPEC-8T82 FR-013, NFR-004, ERR-006)

- The client's floor is the worker protocol's own published constant (5 GiB expressed in KiB), asserted equal so the two cannot drift apart.
- Diagnostics report the tool volume's total and free space against that floor in binary GiB, plus a size for every ownership category: workspaces, tools, receipts, caches and inactive residue.
- A worker below the floor aborts before acquisition begins: `setup` returns `25` with a capacity diagnostic, and no `apt-get`, no `sudo` and no cold transaction is issued.

## Residue-ownership proofs (REQ-012, SPEC-8T82 FR-015)

Residue ownership is decided from the process identity the worker transaction's work directory carries plus a signal-0 liveness test.

- Reporting is read-only everywhere: `doctor` and `setup --check` classify residue as orphan or live-owned and remove nothing.
- `setup` reclaims proven orphans only. A directory owned by a process that is by construction still alive survives the reclamation in the same invocation in which an orphan is removed.
- Reclamation runs under the worker mutation lock, and each name is refused unless it is a single path component, so a removal cannot leave the temporary root even if the listing that produced it were wrong.
- The orphan set is the one observed before this invocation began its own installs, so a directory the running setup still owns can never become a candidate.
- Nothing is reclaimed automatically: no ordinary run, `doctor`, `--check` or `clean` variant ever deletes residue, tools, receipts or caches.

## Cleanup-containment proofs (REQ-012, SPEC-8T82 FR-012, FR-017)

- Every removal is validated against the worker-reported workspaces root before a command is built, so no `clean` variant can address the shared tool store, the receipts, the shared cache or another store-schema generation. After each variant the shared tool marker, the receipts root and the cache root are asserted still present.
- `clean` removes the mirror only, and mutable project state beside the mirror is asserted to survive; `--cache` removes that state and not the mirror; `--all` removes the workspace.
- Consequences are reported before anything is removed: each declared project root the removal would destroy is named with its remedy.

## Remedy non-execution proofs (REQ-007, FR-014, FR-017)

The remedy canary is the central negative control. A declared remedy is a command that would create a named file if any code path ever handed it to a shell.

- After a `doctor` run that reports the requirement missing with its remedy printed verbatim, the canary file does not exist.
- After every `clean` variant that reports the same remedy as a cleanup consequence, the canary file does not exist.
- The readiness probe transmits only the requirement path; the remedy string never leaves the client process.

## Truthful-reporting proofs (REQ-007, FR-003, FR-015, FR-016)

- A surviving v0.1 user-level configuration is reported as present but inactive, and no value from it appears anywhere in the report — asserted against distinctive marker strings that appear only in that file. `config show` likewise renders only root-file values and compiled defaults, each line naming which of the two it came from.
- `config init` writes the root file only, refuses to replace an existing one without `--force`, and leaves a surviving user-level file byte-identical. The written template is loaded back through the schema-1 parser, in both its shipped and fully uncommented forms, so the scaffolding cannot drift from the parser, and it names no removed configuration key.
- The removed `config init --repo` scope is rejected with migration guidance and writes nothing.
- The worker owns its layout: `path` prints the worker-reported mirror and, with no reachable worker, prints nothing and exits `20` rather than inventing a path from local configuration. This is asserted against the built binary as well as in process.
- Doctor states the Git limitation, and a direct Git invocation is warned about and still runs, returning Git's own status. The detection deliberately inspects only an argv's own executable name: a `--shell` expression is never parsed and an indirect invocation is never guessed at, both asserted as negative controls.
- Project readiness is reported separately from tool readiness, so a converged toolchain never implies project dependencies exist.
- `doctor` degrades rather than aborts: with a missing local prerequisite it reports that check as failed and still reaches a verdict.

## Idempotency proofs (REQ-012, SPEC-8T82 FR-011)

A repeated `setup` against an unchanged worker performs no additional cold transaction: the second invocation's install count is identical to the first. A converged `setup --check` reports no drift and exits `0`.

## Record proofs (REQ-007, NFR-004)

Every management subcommand appends exactly one correlated history record naming its mode, with the invocation identity, workspace identity and version present. The recorded argv is rebuilt from the parsed invocation and contains only the subcommand plus valueless switches, so no caller-supplied string reaches a file that lives in a working tree.

## Commands

Run from the repository root through the frozen v0.1.3 client:

```text
rexec -- go test -race ./cmd/rexec ./internal/provision ./internal/worker ./internal/config -count=1
rexec -- make go-check
```

## Residual risk

- The privileged apt shapes are asserted against a fake transport; their behavior against real `apt-get` and real `sudo` is proven on the candidate worker under T7, not here.
- Residue liveness uses the owning process identity recorded in the work directory name plus a signal-0 test. A recycled process identifier could in principle make an orphan look live; that direction is the safe one — it preserves state rather than deleting it — and reclamation is retried by the next explicit setup.
- Serialization is proven at the boundary that applies the lock and by the lock path the commands carry. Contention behavior under a genuinely concurrent worker mutation belongs to the live acceptance matrix.
