# Rexec v0.6.0 release acceptance

## Candidate artifact

This section records the candidate binary that every live FR-029 acceptance step must drive (T11, PV-T11-001/002/003, REQ-024). It is written by T11 only; the live-acceptance sections belong to T8 and are appended beneath it.

Built from the clean, committed tree at `rev-022` (T1–T7 integrated), with the version bound explicitly on the `make` command line so the recorded string carries no `git describe --dirty` suffix:

```text
rexec --pull dist -- make go-release-build VERSION=v0.6.0
Building linux/amd64...
Building darwin/arm64...
cd dist && sha256sum rexec-v0.6.0-* > SHA256SUMS
EXIT=0
```

Bound version: `v0.6.0`. The build ran on the reference worker; `--pull dist` returned both `RELEASE_PLATFORMS` artifacts and `SHA256SUMS` to this workstation.

| Item | Value |
| --- | --- |
| Candidate (`$CAND`), absolute path | `/home/dev/projects/remote-execution/.claude/worktrees/fr029-t11/dist/rexec-v0.6.0-linux-amd64` |
| Size | 4346018 bytes |
| SHA-256 | `89e58a2f2c3a56f4a23736507178d226f1d15ff57cc107c56d66ae4fa304e307` |
| `"$CAND" --version` | `rexec v0.6.0` (exit `0`) |
| Darwin/arm64 artifact | `dist/rexec-v0.6.0-darwin-arm64`, 4065602 bytes, sha256 `031128ac0ba56685157d47ef884196382e5457a1540c4ae4c74bb6a1cb0801ba`; per NFR-005 it is built and hashed only, never executed |

`dist/SHA256SUMS` carries exactly one entry per artifact and both verify against the pulled bytes:

```text
031128ac0ba56685157d47ef884196382e5457a1540c4ae4c74bb6a1cb0801ba  rexec-v0.6.0-darwin-arm64
89e58a2f2c3a56f4a23736507178d226f1d15ff57cc107c56d66ae4fa304e307  rexec-v0.6.0-linux-amd64

$ sha256sum -c SHA256SUMS
rexec-v0.6.0-darwin-arm64: OK
rexec-v0.6.0-linux-amd64: OK
CHECK_EXIT=0
```

The candidate is identified by absolute path **and** verified SHA-256, never by a directory listing: the sibling FR-031 plan builds its own candidate into the same gitignored `dist/` tree. Consumers (T8, T10) re-verify `89e58a2f…` before their first invocation; a mismatch or a missing file blocks the consuming task rather than being worked around. Nothing in this section depends on the sibling plan, and no artifact it produces is used here.

### Negative control: the v0.5.0 clients

A v0.5.0 client creates no Git-context reference at all, so it cannot satisfy PV-T8-001's single-inode assertion. This is why no live step may substitute the installed client or the retained rollback binary for the candidate.

| Client | Reading |
| --- | --- |
| Installed client | `command -v rexec` → `/home/dev/.local/bin/rexec`; `rexec --version` → `rexec v0.5.0`; sha256 `599115d31a32421e4e5fa8e5dee6d164a6c7eca142aa1598d0926f78378948af` |
| Released oracle | `/home/dev/projects/remote-execution/bin/rexec-v0.5.0.rollback --version` → `rexec v0.5.0`; sha256 `599115d31a32421e4e5fa8e5dee6d164a6c7eca142aa1598d0926f78378948af` |

The installed client remains in use only as the transport for repository gate workloads (`rexec -- make go-check`) and is never the client under test; `bin/rexec-v0.5.0.rollback` remains only the released-client oracle.

### Release status

The candidate is unpublished and uninstalled: nothing was tagged, published, installed, distributed, or copied onto a worker or any host, `bin/rexec` and the installed client are untouched, and `dist/` remains gitignored and uncommitted. The artifacts live in the build worktree's `dist/` tree recorded above; consuming tasks must invoke that path while it exists rather than re-deriving a location.
