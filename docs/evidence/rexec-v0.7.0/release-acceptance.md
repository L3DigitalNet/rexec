# rexec v0.7.0 release acceptance

This is the release record for the three bounded corrections in GitHub issues #18, #19, and #20. It is intentionally incomplete until each named command has been run against the candidate and the deployed worker. A blank or `Pending` row is a release blocker, not an assertion that the check passed.

## Release boundary

The v0.7.0 release unit is a client binary plus the worker's v2 baseline manifest. Compatibility is exact: a v0.7.0 client requires `worker-compatibility-v2`, `worker-baseline-v2`, `client-protocol-v2`, `store-v2`, and `worker-layout-v2`; the receipt and identity schemas remain v1. Any v1/v2 mismatch fails before tool installation, synchronization, cleanup, or command start.

Rollback is likewise coupled: restore the released v0.6.0 binary **and** the v1 worker manifest as one operation. Leave `store-v2` and the compact scratch root in place as inert v2 residue; the restored client neither reads nor repairs them. Record the restored binary checksum, manifest checksum, `rexec --version`, and `rexec doctor` result in the rollback row below.

## Scope audit — release-blocking

Before tag creation, the release owner must compare the candidate production diffs in both `remote-execution` and the operations-owned worker baseline with this table. Every changed production path must map to one of the three issue boundaries. An unmapped production change blocks the release until it is removed or this record is amended with a reviewed issue mapping and fresh acceptance evidence.

| Changed production path or group | Issue | Bounded purpose |
| --- | --- | --- |
| `internal/worker/converge.go`, `internal/worker/protocol.go`, `internal/worker/receipt.go`, `internal/worker/worker.go` | #18 | Publish a tool's final `.rexec-contribution` only at its immutable store address; validate physical containment before treating a receipt as warm; repair an invalid contribution under the transaction lock. |
| `internal/config/errors.go`, `internal/config/root.go`, `internal/config/rootload.go` | #19 | Add and validate the ordered exact `[sync].preserve` configuration surface. |
| `internal/sync/filter.go`, `internal/sync/preserve.go`, `internal/sync/sync.go` | #19 | Build ordered hide/protect and ancestor cleanup rules so a preserved receiver path survives a local absence without retaining unrelated siblings. |
| `cmd/rexec/run.go` | #19, #20 | Verify every destructive preserve-cleanup destination remains inside its workspace; create and remove only the matching compact scratch leaf. |
| `cmd/rexec/manage.go`, `cmd/rexec/reclaim.go` | #20 | Clean and reclaim only the matching owner-fenced compact scratch namespace. |
| `cmd/rexec/config_init.go` | #19 | Document the exact worker-only preservation boundary in generated starter configuration. |
| `cmd/rexec/help.go` | #18, #19, #20 | Keep executable help synchronized with the v2 store, exact preservation, and compact scratch contracts without inventing new flags. |
| `internal/worker/compat.go`, `internal/worker/layout.go`, `internal/worker/protocol.go`, `internal/worker/worker.go` | #20 | Require the scratch root in the v2 layout, bound rexec-created `TMPDIR` paths to 32 bytes, and make the v2 contract fail closed. |
| Operations `infrastructure/servers/build-host/rexec/worker-baseline.sh` | #18, #20 | Publish the paired v2 protocol/store/layout manifest additively, create the disjoint compact scratch root, and preserve the v1 rollback generation. |
| Operations `infrastructure/servers/build-host/rexec/worker-compatibility-check.sh` | #18, #20 | Mirror the client's closed v2 compatibility probe so the coupled worker contract can be checked before client use. |

Tests and contract fixtures accompanying those paths prove the same three boundaries; they introduce no runtime surface of their own. Documentation and release evidence are reviewed separately and do not authorize additional production behavior.

### Explicitly rejected scope expansions

The release owner must confirm that the candidate does **not** add any of the following. Finding one is a scope-audit failure, not discretionary cleanup:

- retained transaction scratch;
- `store-v1` repair or reinterpretation;
- scratch below the shared store;
- whole-workspace shortening;
- caller-provided `TMPDIR`;
- a generic `/tmp` fallback;
- pytest rewriting or another test-runner workaround;
- a daemon or worker helper;
- an all-backend installer redesign;
- generic non-Linux socket-path negotiation; or
- cleanup of candidate scratch by a released v0.6.0 client.

## Candidate and static gates

| Evidence | Required result | Status / recorded evidence |
| --- | --- | --- |
| Clean committed candidate base and version | Candidate is built as `v0.7.0`; source commit and artifact checksums are recorded. | Complete at clean commit `rev-101`. `rexec --pull dist -- make go-release-build VERSION=v0.7.0` exited `0`. Linux/amd64: 4,546,722 bytes, SHA-256 `1c8e57d60caf0efda748e624f28233c12cc8fd5be328a952f6ee3bf5715efb0b`; Darwin/arm64: 4,232,354 bytes, SHA-256 `04ec631db3212edfa51973c98bfb564491c81aa9c4d67c9609f1a7b325488f64`. `sha256sum -c` and the Linux artifact's `--version` both exited `0`; version output was `rexec v0.7.0`. The test-only commit does not enter either production binary, so their bytes remain identical to the accepted pre-workflow build. |
| `rexec -- make go-check` | Complete Go gate succeeds on the candidate source. | Complete at `rev-101`, exit `0`. Release run `33590119263` first exposed a non-hermetic test fixture that shared `/tmp/rexec-s` with stale self-hosted-runner state; it failed before building or publishing assets. Commit `rev-101` replaced that fixture with process-private 12-byte roots. Both affected packages and the full format, module, vet, lint, race/coverage, build, and vulnerability gate then passed with `0 issues` and no called vulnerabilities. |
| Worker and command tests | `internal/worker`, `internal/sync`, and `cmd/rexec` test evidence covers #18, #19, and #20. | Complete in the post-correction full gate: `cmd/rexec` 85.7%, `internal/sync` 91.1%, and `internal/worker` 86.6% statement coverage, with every package passing. The focused preserve-containment checks also exited `0`; the pre-fix real-rsync regression failed because convergence followed the symlink, then passed after the correction while retaining both external canaries. |
| Executable `--help` | The candidate manual and every subcommand `--help` surface agree with the store-v2, exact-preserve, and compact-scratch contracts without advertising invented flags. | Complete. The candidate's `--help` exited `0` with 160 lines/9,283 bytes; focused help tests passed in the full gate; config, exclusions, and caches topic output contained the v2 contracts; and source/output searches rejected `--preserve`, `--tmpdir`, `--scratch-root`, and `--store-root`. |
| Documentation format and lint | README, usage reference, and this record pass their targeted checks. | Complete. Git-tracked Markdown/structured text passed Prettier and Markdown passed markdownlint; the two tracked `.claude` files intentionally absent from the worker mirror passed the same exact local checks. `technical-writer validate` checked README, usage, this evidence record, and both specs with 0 errors or warnings. The worker spec passed official validation; the tool spec retains only the inherited `SV-APX-FULLONLY` finding recorded in `docs/TODO.md`. |
| Scope audit | Production diff maps only to the table above and every rejected expansion is absent. | Complete for both repositories: every production path maps to #18, #19, or #20, and source/help searches found none of the rejected runtime surfaces. Independent verification confirmed the bounded issue implementations; security review found the preserve-cleanup symlink escape, then passed commit `rev-134` after hosted fail-closed verification and the external-canary regression were added. |

## Worker-baseline cutover

| Step | Required result | Status / recorded evidence |
| --- | --- | --- |
| Pre-cutover health | Existing v0.6.0 binary and v1 manifest checksums, `--version`, and `doctor` are captured. | Complete. Installed v0.6.0 SHA-256 was `b77bfc9fa4c5aff560f39d5ff5ba08198b59046626bf3f59c9281543cefcdaa3`; doctor reported ready against `worker-baseline-v1`. `bin/rexec-v0.7.0-rollback/` contains that binary plus the byte-exact v1 manifest/release, and its `SHA256SUMS` passed. |
| Drain | No active rexec command or shared-store transaction remains before the compatibility cutover. | Complete. The first probe refused a Roslyn compiler server holding `example-kernel-cffdafee20a2`; after its completed parent left it resident, the SDK's supported `dotnet build-server shutdown --vbcscompiler` stopped it. The local-client, cold-install-lock, and every-workspace exclusion probes then all exited `0` before cutover. The full sequence was repeated before both rollback transitions; a second completed-build compiler server was drained the same way. |
| Apply v2 baseline | Baseline publishes the v2 manifest, creates a real disk-backed scratch root outside workspaces and stores, and reports it through `root_scratch`. | Complete. The staged pre-cutover check exited `10` on the expected v1 drift. Apply published `worker-baseline-v2`, `client-protocol-v2`, `store-v2`, and `worker-layout-v2`; a second apply reported `no changes: already converged`. Compatibility reported `root_scratch=/srv/rexec/s`; `findmnt` identified its backing filesystem as ZFS. |
| Install published asset | Installed bytes match the published linux-amd64 checksum and `rexec --version` reports `v0.7.0`. | Complete. Installed SHA-256 is `da5185aeb27273aee4061fd5de29004bd6f552942145c6f8737bf7b99707786d`, byte-for-byte the published Linux asset; `rexec --version` reports `rexec v0.7.0`. |
| Post-cutover doctor | `rexec doctor` reports v2 compatibility and ready status. | Complete. The first doctor correctly reported the new store empty; `rexec setup` converged `core:go@1.26.5` into store-v2. Doctor then reported v2 compatibility and `ready`, and `rexec -- true` exited `0`. Final post-acceptance doctor also exited `0`. |
| Rollback rehearsal | Restore v0.6.0 binary plus v1 manifest together; v2 store/scratch residue remains ignored; then restore the v0.7.0 pair or record a blocker. | Complete. After a fresh drain, the captured v1 manifest/release and v0.6.0 bytes were restored; their checksum, version, ready doctor, and smoke all passed while v2 state remained inert. A second drain restored the published v0.7.0 bytes and v2 baseline; setup check, ready doctor, and smoke all passed. |

## Live acceptance

| Issue | Acceptance evidence | Status / recorded evidence |
| --- | --- | --- |
| #18 | A checksum-pinned HTTP archive tool has a final contribution physically inside `store-v2`; a warm reuse succeeds; deliberately missing, broken, or escaped contribution is rejected as not warm and `setup` repairs it under lock. | Complete with the issue's exact .NET SDK 10.0.111 URL and checksum. Setup, ready doctor, and `dotnet --version` (`10.0.111`) passed after transaction cleanup. Receipt `e9dc3522…` names `.rexec-contribution`, whose physical target is inside that immutable identity. Replacing it with an absolute link into the Go identity made setup check exit `3` and doctor exit `21`; setup repaired it, after which doctor and execution passed again. |
| #19 | A locally absent exact `[sync].preserve` path remains on the worker while a non-preserved sibling is deleted. Unsafe, duplicate, and overlapping declarations fail before SSH. Default `clean`, `--cache`, `--all`, and reclaim have the documented outcomes. | Complete in test repository `rexec-v07-issue19-68c69cada6a2`: worker-only `build/go-verify.stamp` retained `worker-state` while `stale-sibling.txt` was deleted. Absolute, duplicate, and overlapping declarations each exited `21` in the configuration phase against an intentionally unreachable host. Default clean removed the mirror, `--cache` retained the stamp, and `--all` removed the workspace. After isolated backdating, reclaim listed and removed only this test workspace. |
| #20 | A command creates an AF_UNIX socket below its assigned `TMPDIR`; the rexec-created base is no longer than 32 bytes and leaves 75 bytes of Linux's 107-byte pathname budget. The root is real, disk-backed, outside workspace/store, and an owner mismatch prevents cleanup. Leaf exit cleanup and clean/reclaim namespace cleanup succeed. | Complete. Unmodified `rexec -- uv run python scripts/check.py` in Project example-app, with no `PYTEST_ADDOPTS`, passed all 530 tests in 58.43 seconds, 92% coverage, and no known vulnerabilities. A direct socket bound at path length 107 below `/srv/rexec/s/9924fd9180/a85121fc`; TMPDIR was 32 bytes and its leaf was absent after exit. `/srv/rexec/s` is a real ZFS directory outside workspace/store. An altered `.owner` made `clean --all` exit `20` and retain the scratch parent; restoring the exact workspace owner let clean remove both workspace and namespace. |
| Coupled compatibility | v0.7.0 against a v1 manifest and v0.6.0 against a v2 manifest both fail before mutation or command start. | Complete. The candidate v0.7.0 doctor against v1 exited `21` before mutation; the captured v0.6.0 doctor against live v2 exited `21` on unknown `root_scratch` and skipped every remaining worker check. Each matched pair returned to ready during rollback rehearsal. |

## Publication and deployment

| Evidence | Required result | Status / recorded evidence |
| --- | --- | --- |
| Git tag and release workflow | `v0.7.0` tag points to the accepted source; release workflow succeeds and publishes both named artifacts plus checksums. | Complete. Signed tag object `archived-tag` targets `rev-002`. Self-hosted Release run `33590754032` passed and published both binaries plus `SHA256SUMS`. The first tag run `33590119263` failed before asset build/publication on the non-hermetic scratch fixture recorded above and was superseded before a release existed. |
| Published artifact verification | Downloaded release artifact hashes match the release checksum file before installation. | Complete. A fresh `gh release download v0.7.0` passed its published `SHA256SUMS`: Linux/amd64 `da5185aeb27273aee4061fd5de29004bd6f552942145c6f8737bf7b99707786d`; Darwin/arm64 `113b228c2035f555e60302de3f78f4816c24f14a6b3936e9385f564aa8a0e0c9`. The Linux build metadata names source revision `rev-002` with `vcs.modified=false`. |
| Deployment record | Installed version, checksums, baseline manifest version, deployment time, and post-deploy doctor output are recorded in the operational handoff. | Complete at 2026-09-02 01:00 EDT. `docs/handoff/deployed.md` records the installed published checksum, v2 worker contract, rollback capture, successful paired rehearsal, and final ready doctor. |
| Issue closure | #18, #19, and #20 receive links to completed acceptance evidence before closure. | Complete. Evidence comments were posted before closing [#18](https://github.com/L3DigitalNet/remote-execution/issues/18#issuecomment-5504677793), [#19](https://github.com/L3DigitalNet/remote-execution/issues/19#issuecomment-5504678048), and [#20](https://github.com/L3DigitalNet/remote-execution/issues/20#issuecomment-5504678418). All three issues are closed as completed. |

No row in this document authorizes a release, deployment, or issue closure by itself. Completion requires recorded command output and exit codes from the release owner.
