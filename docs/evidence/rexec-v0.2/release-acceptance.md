# Rexec v0.2.0 release acceptance (EV-002)

Sanitized record of the coordinated fleet cutover of 2026-08-10 (PV-T8-001),
executed under explicit operator authorization recorded in execution notes.

## Fleet validation

28 adopting repositories (every directory under the projects root with a root
`.rexec.toml`; 14 distinct prior configurations). For each, the full effective
v0.1.3 configuration was reconstructed from the released `v0.1.3` source
(compiled defaults plus the `Load` merge order — root-level lists merge with the
user layer as an ordered union, per `load.go` `unionStrings`) plus the exact
root and user-layer bytes, and schema-1 bytes were staged out of tree.

- Candidate `config show` validation: 28/28 exit 0 with correct per-value provenance.
- Exclusion preservation: every effective sequence reconstructed in `BuildExcludes`
  order (27 repos: the 11 built-ins; `sample-config`: 13, its two `.rexecignore`
  entries migrated into `[sync] exclude` in order). Candidate-generated rsync argv
  replayed through real `rsync --dry-run`: 28/28 canaries withheld, control files
  transferred.
- Deliberate deltas recorded per repo (fleet-deltas record retained with the plan
  evidence): legacy `fallback_to_local`, `provision.enabled`, `provision.fedora.*`
  and probe-only tool declarations removed; probes dropped rather than converted
  except where a repository source of truth pins an exact version (`go = "1.26.5"`
  from go.mod in the Go repositories, including `dotfiles` from its full-precision
  `go` directive). The largest behavior change fleet-wide: worker-unavailable runs
  now fail with a classified status instead of falling back locally.
- `sample-config` prerequisite honored: its `.rexecignore` was deleted in the same
  commit as the schema-1 bytes (schema 1 rejects the config while the file exists).

## Artifact and install identity

| Artifact | Identity |
| --- | --- |
| Accepted candidate (T7) | source `rev-033`, linux-amd64 `8dafbd31…`, darwin-arm64 `ea3c08f6…` |
| Installed client | `bin/rexec` built at cutover with `VERSION=v0.2.0`, sha256 `54cc18995df1534467384948eeab05d70f44deffc70eba484b99b5ed7e4f14cf`; `~/.local/bin/rexec` symlink unchanged; `rexec --version` → `rexec v0.2.0` |
| Code equality | no Go source changed between the accepted candidate commit and the release commit (docs/evidence only), so the installed client is the accepted behavior |
| v0.1.3 rollback assets | installed v0.1.3 binary copy retained (sha256 `1d29ea5d…f3a8397a`); GitHub v0.1.3 release sums captured (linux `6c8e6753…`, darwin `41a46de5…`); every prior config byte-recoverable from Git history; user-level config present but inactive, byte-identical (`78344182…`) |

## Cutover transaction

One maintenance transaction: `make build VERSION=v0.2.0` replaced `bin/rexec`,
then all 28 staged configs were installed with their live headers and the one
`.rexecignore` deleted. No legacy baseline component, schema root, or rollback
asset was removed.

## Post-install verification

- Four-command smoke on Linux/amd64: `rexec --version` (v0.2.0), `rexec config
  show` (schema-1 provenance), `rexec doctor` (initially failing truthfully on
  the not-yet-converged `go = "1.26.5"`, green after `rexec setup`), warm
  `rexec -- true` (16 s).
- `rexec setup` converged the declared toolchain and all 38 Debian packages
  reported installed; `rexec -- make go-check` passed end to end under the new
  client against the live worker.
- Fleet samples: `scripts` config show; `sample-config` full end-to-end run
  (the most complex migration: 39 packages, migrated ignore entries).
- All 28 configs validate under the installed client (`rexec config show` per
  repository, all exit 0).
- Stable post-install state: no rollback was required; the coupled rollback
  path (prior binary bytes + per-repo `git checkout` of prior configs + worker
  manifest-removal switch) was proven separately in EV-001.

## REQ-018 / NFR-005 deviation (owner-approved, permanent)

The Darwin/arm64 artifact is built and hash-recorded but was not executed: the
owner does not own and will never own Apple hardware, and approved this as a
permanent deviation. Harvest action recorded to remove Darwin/arm64 from the
specification's supported-platform matrix — the row was authoring boilerplate,
not a grounded requirement.

## Release channel

Tag `v0.2.0` on the closeout commit; the self-hosted release workflow publishes
the `linux-amd64`/`darwin-arm64` artifacts and `SHA256SUMS`, as through
`v0.1.3`. Release-artifact hashes are environment-sensitive (`GOEXPERIMENT`), so
CI-built artifact sums are authoritative for the release channel while the
locally built, locally verified client above is authoritative for this
workstation's install; both build the same accepted source.
