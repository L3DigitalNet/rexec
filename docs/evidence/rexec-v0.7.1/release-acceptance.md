# rexec v0.7.1 release acceptance

v0.7.1 is an identity and packaging patch, not a feature or fix release. `git diff v0.7.0..HEAD` over `*.go` contains zero changed lines that are not import-path lines; the only other non-documentation changes are `go.mod` (module path) and this repository's own `.rexec.toml`. The compiled client is functionally identical to v0.7.0. The tag exists so a version is installable under the new module path: nothing had ever been tagged as `github.com/L3DigitalNet/rexec`, and Go's module proxy compares the requested path against the declared one, so `go install github.com/L3DigitalNet/rexec/cmd/rexec@<version>` could not resolve before this release.

## Contents

Two commits since `v0.7.0`, tag pointing at the third:

| Commit | Change |
| --- | --- |
| `rev-108` | Module path moved to `github.com/L3DigitalNet/rexec` across 82 files; clone, release, and issue URLs corrected. Test fixtures using the old path as opaque input were deliberately left unchanged, including the golden identifier `remote-execution-44b577964e74` in `internal/workspace/workspace_test.go`, which is derived from that exact string. |
| `rev-254` | `[sync] exclude` narrowed from `.claude/` to `.claude/worktrees/`, `.claude/agent-memory/`, and `.claude/settings.local.json`, plus the unchanged `.workflow/`. Before this, two tracked files never reached the worker; the repository's own remote gate run covered 59 of 60 tracked Markdown files and no tracked JSON under that directory. After: `Linting: 60 files`, `0 issues`. |
| `rev-159` | Handoff closeout documentation. The signed tag points here. |

## Candidate gate

| Evidence | Required result | Status / recorded evidence |
| --- | --- | --- |
| `rexec -- make go-check` | Complete Go gate succeeds on the candidate source. | Complete at `rev-254`, exit `0`. All 13 packages pass, coverage 83.3%-100.0% per package, `go mod tidy -diff` clean, `go mod verify` reports all modules verified, golangci-lint `0 issues`, govulncheck `0 vulnerabilities` in called code (8 in required modules, none reachable). |

## Release and artifacts

| Item | Evidence |
| --- | --- |
| Signed tag | `v0.7.1` points at `rev-159` |
| Release workflow | Run `33710102215` on the self-hosted pool, head branch `v0.7.1`; conclusion success. All steps green: checkout, setup-go, `make go-tools`, `make go-check`, `make go-release-build VERSION=v0.7.1`, `gh release create`. One non-fatal annotation was emitted and is recorded rather than omitted: `Failed to restore: "/usr/bin/tar" failed with error: The process '/usr/bin/tar' failed with exit code 2`, a Go build-cache restore warning from `actions/setup-go`. The job proceeded and succeeded with the gate run on a cold cache. |
| Linux/amd64 | 4,542,626 bytes, sha256 `3b04862c5b1a038e3f9fbe2df253878528111bcbb950b8332f06baa2106bf23d` |
| Darwin/arm64 | 4,232,354 bytes, sha256 `2a30244ad5f01140831b284b81e90b41e3cb08849bcfdd9f33f13b50329422b4` |
| GitHub release | Published; both binaries plus `SHA256SUMS` (183 bytes) present |

Both artifacts were downloaded fresh to a clean directory and passed the published `SHA256SUMS` manifest under `sha256sum -c` (`OK` for both). The downloaded Linux binary reports `rexec v0.7.1`.

## Install and live acceptance

The published Linux asset's exact bytes were installed as `bin/rexec` (`install -m 0755`); the installed checksum was verified after install, not assumed, and equals the published `3b04862c…`. `~/.local/bin/rexec` symlinks to `/home/dev/projects/rexec/bin/rexec` and reports `rexec v0.7.1`.

A local `make build` of the same source produces a different digest (`f9fae283531279a8e364a82978f718a6051159f42c4c9a2d79c1dd7c16273bcd`) because the CI toolchain differs from this workstation's. The published bytes were deployed deliberately so the installed client is provably the released one; this repository makes no reproducible-build claim.

`rexec doctor` against worker reports `ready`, with no capacity advisories: 100.0 GiB total, 64.7 GiB free, workspaces 6.3 GiB.

## Rollback

`bin/rexec-v0.7.1-rollback/` holds the published v0.7.0 Linux client (checksum-verified against the v0.7.0 `SHA256SUMS`, runs and reports `rexec v0.7.0`), its `SHA256SUMS`, and a `README` giving the one-command restore. Unlike `bin/rexec-v0.7.0-rollback/`, it carries no `manifest-v1` or `release-v1`, because v0.7.1 advances no worker contract, store generation, or document schema — there is nothing worker-side to revert. `bin/` is untracked, so the unit is local to this workstation, matching how the v0.7.0 unit is held.

## Known red, pre-existing

The `Validate project specs` workflow is red on `main` from the `SV-APX-FULLONLY` finding on the tool specification, recorded as an owner decision in `docs/TODO.md`. It predates this release and was not addressed by it.

## Not performed

- No live worker-contract or baseline acceptance was run, because v0.7.1 changes no worker contract.
- No darwin/arm64 runtime verification was performed, as no arm64 macOS host was available; the artifact was checksum-verified only.
- No released-client interop matrix was run, since the client is functionally identical to v0.7.0.
