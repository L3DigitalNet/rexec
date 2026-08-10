# Rexec v0.2.0-rc1 live acceptance (EV-001)

Sanitized record of the cross-spec live acceptance run of 2026-08-10 (PV-T7-001). Executed by the plan orchestrator under explicit operator authorization recorded in execution notes: (1) applying the staged baseline to live worker, rollback captured first; (2) creating and destroying one temporary rehearsal LXC.

## Exact targets

| Target | Identity |
| --- | --- |
| Proxmox host | reference host, hostname `host`, pve-manager 9.1.14, server CPU (48 threads) |
| Worker | worker `rexec`, unprivileged Debian 13 LXC, 40 cores, 32 GiB, 100 GB `worker-storage`, reached as SSH alias `rexec`; alias↔container binding proven by identical `/etc/machine-id` via `ssh rexec` and `pct exec WORKER_ID` |
| Rehearsal | test container `test-worker`, unprivileged Debian 13 LXC, created 2026-08-10 and destroyed `2026-08-10T12:56:11Z` after evidence capture; host inventory afterwards identical to before (no dataset, config, or scaffold residue) |

## Accepted candidate

| Field | Value |
| --- | --- |
| Source commit | `rev-033` (T13 checkpoint; contains corrections T9-T13) |
| `rexec-v0.2.0-rc1-linux-amd64` | sha256 `8dafbd31a3e9d4db696ec641afb361f6e958290202bcb7abe5e76dc61b1fd295` |
| `rexec-v0.2.0-rc1-darwin-arm64` | sha256 `ea3c08f6b2025e47faf0c78d86c082a290795b6b1bfbbb633c55c6bbc4290fc5` |
| Build environment | Workstation go1.26.5-X:nodwarf5, `GOEXPERIMENT=nodwarf5`; double-build byte-identical |

Earlier candidate generations (T6's `e029f63a…` at worker commit `a6911ad`, and `f4dc2876…` at `rev-426`) were superseded by the correction tasks; the T6→checkpoint hash difference was proven to be Go VCS-stamp metadata over byte-identical trees (`git diff a6911ad rev-426` empty). Release-artifact hashes are environment-sensitive (`GOEXPERIMENT`), so candidate identity binds to this workstation's toolchain; pinning is filed as deferred work.

## Preflight

- mise v2026.8.3 digest re-verified against the upstream release `SHASUMS256.txt`: `8aaf21cc4b36681e90a96e9cdf13e5d7511e9773733f741b1a5f7756ba53b5fc` matches the staged pin.
- Pre-apply worker state captured (the restorable pre-v0.2 state): `/opt/rexec`, `/srv/rexec`, `/usr/local/bin/mise` all absent; 94.30 GiB free on the 100 GB root (OQ-003 capacity evidence — no growth needed).
- Workstation frozen artifacts byte-identical before and after the whole run: `bin/rexec` (v0.1.3) `1d29ea5d…f3a8397a`, user config `78344182…2ab428a`, repo `.rexec.toml` `9d332154…08402e`.

## Baseline apply (operations checkpoint `external-revision`)

`worker-baseline.sh check` exit 10 (five pending actions) → `apply` exit 0 (mise 2026.8.3 installed with checksum gate, owned roots, mutation lock, manifest and release published atomically) → re-`check` exit 0 → re-`apply` "no changes: already converged" (live idempotency). Manifest contract fields agree exactly with the client constants (schemas worker-baseline-v1 / client-protocol-v1 / store-v1 / receipt-v1 / worker-layout-v1; backends `aqua,cargo,core,gem,github,go,http,npm,pipx`).

## Live matrix (final candidate, temporary schema-1 worktrees, fake-free)

| Clause | Result | External observation |
| --- | --- | --- |
| Compatibility validation | pass | probe reads `/opt/rexec/worker/manifest`; mismatch case below |
| Cold convergence, three verification classes | pass | receipts published under `/srv/rexec/store-v1/receipts` for core `node` (backend_registry), `aqua:mikefarah/yq` with `verify = "cosign"` (native), `github:sharkdp/fd` with declared checksum (declared_checksum) |
| Honest receipts | pass | receipt JSON records mechanism/evidence per identity (e.g. fd: `"mechanism":"declared_checksum","evidence":"declared_checksum_enforced"`) |
| Incremental retry across interruption | pass | fd's receipt from a killed first transaction honored warm; only missing identities converged on rerun |
| Consecutive cold installs, no lock leak | pass | two fresh identities in one run, 19 s total; zero lock-holders and zero stray watchdog processes afterwards (post-T10/T12) |
| Warm activation incl. binless layouts | pass | `node --version`, `yq --version`, `fd --version` all invocable in one run (post-T11); worktree cwd preserved |
| Concurrent warm activation + workspace isolation | pass | two workspaces simultaneously activated different exact yq versions (4.53.3 / 4.53.2) from the shared immutable store |
| Stream separation / status passthrough / stdin | pass | stderr/stdout kept apart; `exit 7` and `exit 3` returned verbatim; piped stdin bytes intact (post-T13 wrapper) |
| Pre-command cancellation | pass | SIGINT during sync → exit 21, command provably never started anywhere |
| Post-start cancellation kills remote group | pass | SIGINT ~15 s after remote start → exit 23 (completion unknown), zero surviving remote processes (post-T13; pre-fix an orphaned `sleep 300` survived) |
| Per-identity deadline enforcement on dash | pass | fixture deadline enforced in 3.15 s on the worker (pre-T12: 30.03 s, kill inert) |
| Management surface live | pass | `doctor` fully green (present-but-inactive user config with zero value contribution, worker-reported roots, owner-partitioned storage, Git-metadata limitation); `setup --check` non-mutating with 5 GiB floor stated |
| Capacity diagnostics | pass | 93.6 GiB free reported on the tool volume |
| Legacy-config rejection | pass | candidate against the active v0.1 root config fails with actionable `[tools]` migration guidance; v0.1.3 client against a schema-1 config likewise refuses (mixed-generation protection both ways) |
| v0.1.3 additive compatibility | pass | frozen v0.1.3 client ran every repository gate against the candidate-baseline worker throughout; explicit `rexec -- true` / `rexec -- go version` |

## Rollback proof (worker)

Manifest removal is the atomic rollback switch: `worker-compatibility-check.sh` exit 9; candidate refuses `worker_compatibility_mismatch` before any mutation; frozen v0.1.3 client unaffected (`rexec -- go version` green with the manifest absent). One `worker-baseline.sh apply` republished the manifest and the candidate resumed warm activation immediately. Rollback assets (pre-v0.2 absence state + procedure) are in the operations runbook `worker-recovery.md`; prior-generation bytes require no capture because the pre-v0.2 footprint is absence.

## Clean recovery rehearsal (test container, created and destroyed same day)

A compatible worker was reconstructed from a clean Debian 13 unprivileged LXC: full `provision-toolchain.sh` (v0.1.3 prerequisite; the baseline script refuses without it), then `worker-baseline.sh` check → apply → idempotent no-op, ending with a compatibility record schema-identical to worker's and 26.6 GiB free. The rehearsal CT was then destroyed after identity confirmation (`hostname test-worker`, unprivileged), leaving zero residue.

Environment deviations recorded for the rehearsal: no tailnet enrollment or SSH alias (contract verified on-box; client reachability separately proven on the worker), and public IPv4 resolvers inside the CT (the NAT path returns AAAA-only for some CDN names and the CT has no global IPv6).

## Defects found live (all corrected and re-verified this run)

1. Converge watchdog leaked the cold-install lock via inherited FD (T10).
2. Binless install layouts (aqua/github) converged but were not activated (T11).
3. `set -m` is inert under non-interactive dash, leaving deadline/cancellation kills inert on the production shell (T12).
4. Post-start cancellation stranded the remote command (sshd-without-PTY signal gap) (T13).
5. A single-level `setsid` wrapper swallowed the command's exit status under dash tail-exec (fixed inside T13).

## Operational findings for durable owners (not rexec defects)

- host root umask is 0027, which breaks CLI-driven unprivileged CT create/start (`pct` scaffolds become 0750) and leaks 0750 parents through `pct exec` into guests (broke the baseline script's parent directories until re-run under umask 022). Operations follow-up: fix the umask policy interaction and harden `worker-baseline.sh` to chmod its parent directories explicitly.
- Inert scratch residue on the worker: fixture workspaces under `/srv/rexec/workspaces` (`t7-fixture-a-*`, `t7-fixture-b-*`, `live-repo-*`); removable with `rexec clean` per workspace or left to teardown.

## Final state

The worker runs the accepted candidate baseline (converged, manifest published); the frozen v0.1.3 client remains installed and verified against it; rollback remains a one-command switch with the procedure and inputs retained in the operations runbook.
