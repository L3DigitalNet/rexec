# Specifications and Plans

## Active artifacts

| Artifact | Status | Purpose |
| --- | --- | --- |
| `docs/designs/2026-08-09-lxc-toolchain-environments-design.md` | Approved | Source design for the hard-cut tool and worker contracts. |
| `docs/specs/rexec-tool.md` (`SPEC-IUFN`, revision 0.19 dated 2026-12-04) | Review; v0.10.0 released 2026-12-04 with the GitHub #25 rows (FR-038–FR-041), §17.3 `Recorded`; §17.1 #25 items all met | Client configuration, execution, synchronization, tools, and cleanup contract. |
| `docs/specs/rexec-worker-lxc.md` (`SPEC-8T82`, revision 0.10 dated 2026-12-13) | Review; GitHub #27 abandonment implemented, §17.3 `Recorded` from a source build, unreleased | v2 worker and LXC contract, including exact Git-source tool identities and request-stream abandonment. |
| `docs/plans/2026-08-09-rexec-v0-2.md` | Executed (T1-T13 complete, v0.2.0 released 2026-08-10) | One format-3 plan covering both specs; evidence under `docs/evidence/rexec-v0.2/`. |
| `docs/plans/2026-12-04-rexec-issue-25-transport.md` | Executed (T1–T15 complete); released in v0.10.0 | GitHub #25 per-invocation SSH multiplexing and batched `--pull` against SPEC-IUFN 0.15; evidence EV-001 to EV-004 under `docs/evidence/issue-25-transport/`. |
| `docs/plans/2026-12-13-rexec-issue-27-channel-loss.md` | Executed (T1–T9 complete); unreleased | GitHub #27 cold-transaction client-loss abandonment against SPEC-8T82 0.9; ended at live proof, no release; evidence EV-001 to EV-004 under `docs/evidence/issue-27-channel-loss/`. |
