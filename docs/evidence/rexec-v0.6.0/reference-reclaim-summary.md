# Context reference as an ordinary `reclaim` entry (FR-029, EV-004)

Record for FR-030's §17.3 reference cases, produced by task T5 of the FR-029 plan on 2026-08-31. The cases live in `cmd/rexec/reclaim_reference_test.go` and prove REQ-011 and the reclaim half of REQ-023: the shared Git-context reference is dated, reported and removed as an ordinary workspace-root entry, by a current client and by the released v0.5.0 grammar alike.

`cmd/rexec/reclaim.go` is unchanged by this task. That is the claim, not an omission: FR-029's compatibility argument holds only if `reclaim` needs no knowledge that a reference exists.

## Released-client artifact

The oracle of record is the retained released binary `bin/rexec-v0.5.0.rollback`, a copy of the installed v0.5.0, verified before the cases were written:

| Item | Value |
| --- | --- |
| Path | `bin/rexec-v0.5.0.rollback` (untracked; `bin/` is Git-ignored) |
| sha256 | `599115d31a32421e4e5fa8e5dee6d164a6c7eca142aa1598d0926f78378948af` |
| Matches | The v0.5.0 Linux/amd64 release asset recorded in `docs/evidence/rexec-v0.5.0/release-acceptance.md` |

The in-process assertions run the listing and removal grammar that binary implements, extracted verbatim from `git show v0.5.0:cmd/rexec/reclaim.go` and embedded in the test file as its own constants. The embedded copies are deliberately independent of this package's current constants, so a future edit to `reclaim.go` cannot silently redefine what "the released client does" means. At the time of extraction `cmd/rexec/reclaim.go` was byte-identical between `v0.5.0` and this branch's base, so the embedded text is also the shipping text.

## Coverage was new

Before this task the reclaim suite held no reference case: `cmd/rexec/reclaim_test.go` contained no occurrence of `reference`, `git-context` or `git_context`. The three cases below add coverage rather than duplicating it.

## Cases

| Proof | Test | Decisive assertion or control |
| --- | --- | --- |
| PV-T5-001 | `TestReclaimReferenceIsDatedByItsStamp` | An end-to-end materialization creates the reference; with its `last-used` stamp removed the same entry is reported with the `subtree` signal, and with the stamp restored and backdated it is reported with `stamp`, removed, and reported removed by path. A second `reclaim` then reports nothing for the name and still exits 0. |
| PV-T5-002 | `TestReclaimReferenceReleasedClient` | The released listing script dates the reference `stamp` and the released grammar admits it, alongside two ordinary workspaces of the same repository; the released removal script reports `removed` and leaves both workspaces intact. Control: a sibling named `.git-{12-hex}` — the render a basename-interpolating implementation would produce — is never admitted, both because the released listing's glob skips a leading dot and because the released grammar rejects the name. |
| PV-T5-003 | `TestReclaimReferenceAftermath` | A checkout and a `git worktree` of one repository derive one reference and each share an object inode with it; after the reference is reclaimed both mirrors still resolve `HEAD^{commit}` to the synchronized revision and still read their history, and a later run rebuilds the reference and its sharing. Control: removing a mirror's own `objects` directory makes the same resolution fail. |

Every case names the reference by calling `workspace.ReferenceID` rather than writing the rendered name, so a rendering regression fails these cases too.

## Commands and outcomes

| Command | Outcome |
| --- | --- |
| `rexec -- go test ./cmd/rexec/ -run ReclaimReference -count=1` | exit 0, three cases pass |
| `rexec -- go test ./cmd/rexec/ -run Reclaim -count=1` | exit 0, whole reclaim suite green |
| `make go-format` | clean |
| `rexec -- make go-check` | exit 0 |

## Limitations

The released-client half is executed as the released grammar in process, not by launching `bin/rexec-v0.5.0.rollback` against a worker; the live two-client dry-run comparison is owed by the FR-031 plan's rollback rehearsal (T10.5). The end-to-end cases use the package's in-process worker harness with a real `rsync` and a real `git`, so they skip on a host without them.
