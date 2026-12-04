# Specifications and Plans

## Active artifacts

| Artifact | Status | Purpose |
| --- | --- | --- |
| `docs/designs/2026-08-09-lxc-toolchain-environments-design.md` | Approved | Source design for the hard-cut tool and worker contracts. |
| `docs/specs/rexec-tool.md` (`SPEC-IUFN`, revision 0.17 dated 2026-12-04) | Review; source deployed, unreleased; GitHub #25 rows (FR-038–FR-041) implemented, unreleased, §17.3 `Recorded`; §17.1 items 2 and 4 open | Client configuration, execution, synchronization, tools, and cleanup contract. |
| `docs/specs/rexec-worker-lxc.md` (`SPEC-8T82`, revision 0.8 dated 2026-09-26) | Review; source deployed, unreleased | v2 worker and LXC contract, including exact Git-source tool identities. |
| `docs/plans/2026-08-09-rexec-v0-2.md` | Executed (T1-T13 complete, v0.2.0 released 2026-08-10) | One format-3 plan covering both specs; evidence under `docs/evidence/rexec-v0.2/`. |
| `docs/plans/2026-12-04-rexec-issue-25-transport.md` | Executed (T1–T12 complete); unreleased; spec §17.1 items 2 and 4 open | GitHub #25 per-invocation SSH multiplexing and batched `--pull` against SPEC-IUFN 0.15; evidence EV-001 to EV-004 under `docs/evidence/issue-25-transport/`. |
