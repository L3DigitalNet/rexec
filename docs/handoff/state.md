# Maintainer handoff

## Current focus

- Use `v0.10.3` for live transfer progress with rsync 3.5.2. See the [adoption assessment](../reviews/2026-12-19-rexec-public-adoption.md) for the remaining worker setup gap.
- The deployed release is `v0.10.1`. Its release assets and issue history are in the original private archive.
- WH-005 covers Git-context round trips and remains the next performance investigation.
- Preserve local `review-*` branches and worktrees. There are no active incidents in this record.

## Where to look

- [Project status](../STATUS.md) and [open tasks](../TODO.md) for progress and priorities.
- [Architecture](architecture.md), [conventions](conventions.md), and [specifications and plans](specs-plans.md) for design and implementation.
- [Deployment record](deployed.md) and [bug index](bugs/INDEX.md) for operational evidence and known failure modes.
- [December 2026 session notes](sessions/2026-12.md) for recent decisions and verification.

Before handing off work, update the relevant status or task entry and record any new evidence in the deployment, bug, or session notes. Keep transient details out of this page and use [credential references](credentials.md) for any secret-related instructions.
