# Project Status

## Current snapshot

- [v0.10.3](https://github.com/L3DigitalNet/rexec/releases/tag/v0.10.3) is the first public binary release under the MIT license. It supports both the older rsync progress format and the byte suffix introduced in rsync 3.5.2. Linux amd64 has runtime coverage. The macOS arm64 build still needs runtime testing.
- The [contribution guide](../CONTRIBUTING.md) covers local checks. GitHub-hosted runners verify Go and documentation changes. GitHub secret scanning, push protection and Dependabot security updates are enabled.
- [v0.11.0](worker.md) adds an administrator-run Debian 13 x86-64 installer, a static manifest and a disposable SSH test. The v2 worker contract and mise pin are unchanged. Existing compatible workers need no migration.
- v0.12.0 adds a [local transfer preview](usage.md#rexec-preview), a starter with no package requests and specific worker diagnostics. Existing configurations retain their package and sync behavior.
- The [public installation test](https://github.com/L3DigitalNet/rexec/actions/runs/50551234071) passed on a fresh Debian 13.8 amd64 VM using the published Linux binaries. The [first installation trial](installation-trial.md) still needs an independent user.
- The development client adds troubleshooting hints for SSH session limits and scratch permissions. The v0.12.0 download retains its original diagnostics.
- Start maintenance work from the [handoff](handoff/state.md). The [deployment record](handoff/deployed.md) describes a reference installation and earlier private releases. Its paths, hardware and release numbers are specific to that installation.

## Current decisions

- Pytest recognition parity is proven; deduplicating its two decision tables remains an owner design decision in `docs/TODO.md`.
