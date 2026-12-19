# Project Status

## Current snapshot

- [v0.10.3](https://github.com/L3DigitalNet/rexec/releases/tag/v0.10.3) is the first public binary release under the MIT license. It supports both the older rsync progress format and the byte suffix introduced in rsync 3.5.2. Linux amd64 has runtime coverage. The macOS arm64 build still needs runtime testing.
- The [contribution guide](../CONTRIBUTING.md) covers local checks. GitHub-hosted runners verify Go and documentation changes. GitHub secret scanning, push protection and Dependabot security updates are enabled.
- The [worker contract](specs/rexec-worker-lxc.md) remains at v2. Operators must prepare a compatible worker before running `rexec setup`. The [adoption assessment](reviews/2026-12-19-rexec-public-adoption.md) describes what a public installer needs to provide.
- Start maintenance work from the [handoff](handoff/state.md). The [deployment record](handoff/deployed.md) describes a reference installation and earlier private releases. Its paths, hardware and release numbers are specific to that installation.

## Current decisions

- Pytest recognition parity is proven; deduplicating its two decision tables remains an owner design decision in `docs/TODO.md`.
