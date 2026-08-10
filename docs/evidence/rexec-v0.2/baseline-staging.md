# EV-007 — Staged worker baseline

Sanitized receipt for plan task T3 (`docs/plans/2026-08-09-rexec-v0-2.md`), proof `PV-T3-001`, requirement REQ-013.

This document records what was staged in the external operations repository, what was proven about it, and where the proof lives. It contains no credentials, no topology or endpoint identity, no raw configuration bytes, and no full command output.

## Scope

| Item | Value |
| --- | --- |
| Producing task | T3 — stage reproducible worker baseline |
| External owner | operations `infrastructure/servers/build-host/rexec/` |
| Operations checkpoint | `external-revision` on `main`, local only (not pushed) |
| Operations parent | `external-revision` |
| Consumed contracts | `internal/worker` identifiers and `testdata/worker-contract/` goldens, unmodified |
| Live state changed | None — no host, container, or Proxmox contact of any kind |

The two repositories are separate Git checkouts with separate histories; this repository holds only this evidence file, and the baseline itself is owned by operations.

## Absence proof (T3.2)

Before staging, the owning directory contained exactly two tracked files, `CLAUDE.md` and `provision-toolchain.sh`, and nothing resembling a v0.2 baseline:

```text
cd <operations>/infrastructure/servers/build-host/rexec
grep -rniE 'manifest|compat|schema|rollback|mise' .   → no matches, exit 1
git ls-files <that directory>                          → CLAUDE.md, provision-toolchain.sh
```

So the pre-existing baseline published no manifest, no compatibility record, no store-transaction surface, and no mise pin. Everything below is new; nothing was replaced or removed.

## What was staged

| Path (under the owning directory) | Role |
| --- | --- |
| `worker-baseline.sh` | Additive `check`/`apply` convergence for the whole v0.2 baseline |
| `mise-v2026.8.3-linux-x64.tar.gz.sha256` | Pinned release digest, verified before extraction |
| `worker-compatibility-check.sh` | Operator-side mirror of `client-protocol-v1`'s compatibility probe |
| `worker-recovery.md` | Rollback inputs, rollback procedures, clean-LXC rebuild |
| `schema1-migration-example.rexec.toml` | Non-active schema-1 fixture for the fleet's own config |
| `CLAUDE.md` | Updated to describe the staged, undeployed state |

## Exact agreement with the T2 contracts

| Contract | Value staged |
| --- | --- |
| Compatibility record | `worker-compatibility-v1` |
| Baseline schema | `worker-baseline-v1` |
| Protocol schema | `client-protocol-v1` |
| Store schema | `store-v1` |
| Receipt schema | `receipt-v1` |
| Layout schema | `worker-layout-v1` |
| mise pin | `2026.8.3`, linux-x64 asset, digest pinned in the sibling `.sha256` file |
| Backends | `aqua,cargo,core,gem,github,go,http,npm,pipx` |
| Core keys (12) | `bun,deno,elixir,erlang,go,java,node,python,ruby,rust,swift,zig` |

Owned roots, exactly as the client requires them, with the store schema as a real path component of the three store-scoped roots:

| Root       | Path                                                                 |
| ---------- | -------------------------------------------------------------------- |
| Workspaces | `/srv/rexec/workspaces`                                              |
| Tools      | `/srv/rexec/store-v1/tools`                                          |
| Receipts   | `/srv/rexec/store-v1/receipts`                                       |
| Temp       | `/srv/rexec/store-v1/tmp`                                            |
| Cache      | `/srv/rexec/cache`                                                   |
| Lock       | `/srv/rexec/locks/cold-install.lock`                                 |
| Manifest   | `/opt/rexec/worker/manifest` (matches `worker.BaselineManifestPath`) |

The baseline manifest carries the static half of the compatibility record and nothing else. The client's parser is closed in both directions, so a comment line or an extra key would fail every compatibility check; the pin's provenance therefore lives in a separate `/opt/rexec/worker/release` record instead.

The worker side uses only standard primitives — `sh`, coreutils, `flock`, `tar`, `curl` and pinned mise. No helper binary, no uploaded executable, no daemon, and no rexec-owned service is staged.

## Verification

All commands were run on the workstation. No command in this task contacted worker or any other host.

| Command | cwd | Exit | Outcome |
| --- | --- | --- | --- |
| `bash -n worker-baseline.sh` | owning directory | 0 | clean |
| `sh -n worker-compatibility-check.sh` | owning directory | 0 | clean |
| `shellcheck worker-baseline.sh worker-compatibility-check.sh` | owning directory | 0 | clean, one documented `SC2018/SC2019` disable that keeps the operator probe byte-equivalent to the client's |
| `shfmt -d -i 2 -ci <both scripts>` | owning directory | 0 | no diff |
| `npx prettier --check <new markdown>` | operations root | 0 | clean after one `--write` pass |
| `npx markdownlint-cli2 <touched markdown>` | operations root | 0 | 0 errors over 233 files |
| `python3 scripts/check-fleet-counts.py` | operations root | 0 | no stale fleet counts |
| `legacy validation` (pinned v5.15.0) | operations root | 0 | 120 files validated |
| `legacy handoff checker validate --repo <operations>` | operations root | 0 | pass; pre-existing warnings only, all in untouched session logs |
| `legacy handoff checker drift-check --repo <operations>` | operations root | 0 | pass |
| operations pre-commit gate chain | operations root | 0 | citation, fleet-count, prettier, markdownlint and standards mirrors all passed at commit time |

## Idempotency proof (T3.5)

Exercised in a scratch fixture directory on the workstation, never on a host. The fixture copies the staged bundle, stages fake v0.1.3 entry points where the non-interactive sshd PATH would find them, and puts recording fakes for `sudo`, `apt-get` and `curl` first on `PATH`; `sudo` execs its arguments in the unprivileged scratch tree, `apt-get` materializes the base primitives, and `curl` serves a locally built tarball shaped like the real release asset.

The download-and-verify path runs unmodified: rather than adding an override flag to production code, the fixture substitutes its own copy of the pinned `.sha256` file, which is why the pin is data in a sibling file rather than a constant inside the script.

| Run | Result |
| --- | --- |
| `check` (fresh) | exit 10, all six actions reported pending: packages, mise, roots, lock, manifest, release |
| `apply` (first) | exit 0, six actions performed, post-apply re-evaluation converged |
| `apply` (second) | exit 0, `no changes: already converged` — no action taken |
| `check` (final) | exit 0, converged |

Two contract comparisons were made against this repository's goldens:

- The published manifest, with the fixture prefix stripped, is **byte-identical** to `testdata/worker-contract/worker-compatibility-v1.txt` minus the six keys the client's probe measures live (`mise_version`, `platform`, `cpu_online`, `cpu_affinity`, `cpu_quota`, `free_bytes`).
- Running this repository's golden `client-protocol-v1-compatibility.sh` and the staged `worker-compatibility-check.sh` against the same fixture manifest produced **identical output** apart from `free_bytes`, which is a live `df` measurement and differs between any two runs. The emitted key set matches the golden record's key set exactly, in both directions.

## Additive compatibility with v0.1.3

The staged convergence installs nothing `provision-toolchain.sh` installs, removes nothing, and touches no part of the existing toolchain, the Corepack policy, or the sshd PATH arrangement. It hard-fails when the v0.1.3 entry points are missing from the non-interactive PATH, so it can never be mistaken for a replacement baseline while a deployed v0.1.3 client still depends on the box. Its entire on-disk footprint is `/opt/rexec`, `/srv/rexec` and `/usr/local/bin/mise`.

## Rollback inputs

Captured on the workstation, before any future apply: the current manifest and release record (currently absent), the current mise version (currently absent), the current `/srv/rexec` contents and store-schema directory names (currently absent), the worker LXC configuration, the operations commit this directory was at, and the installed client version.

Removing the manifest is the rollback switch: the client refuses a worker whose manifest is absent or whose schemas differ, so one atomic removal takes the box out of service for v0.2 clients without touching a byte of v0.1.3. A store-schema rollback re-publishes the previous manifest and leaves the newer `store-vN` root untouched, so its receipts stay byte-identical and remain valid on a roll-forward. Full procedures are in the staged `worker-recovery.md`.

## Limitations and residual risk

- The mise asset name, download URL and digest are external inputs recorded from the v2026.8.3 release. They are pinned and checked, not re-fetched: T7 must re-verify the digest against the published `SHASUMS256.txt` before any live apply, and treat a mismatch as a stop condition rather than relaxing the check.
- The fixture proves the convergence logic, not the real installer. Real `apt-get`, real network download and real mise behavior are exercised for the first time in T7 on the candidate worker.
- Live capacity, CPU discovery and free-space reporting are unproven here by construction; the compatibility record's measured half was only exercised against workstation values.
- No operations session or state handoff record was written: `handoff validate` and `drift-check` both pass without one, and the change is staged rather than deployed. The deployment record belongs with T7/T8 closeout.
