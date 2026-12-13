# Integrated gate results (EV-004)

Plan task T4 of `docs/plans/2026-12-13-rexec-issue-27-channel-loss.md`, GitHub #27. Recorded 2026-12-13.

## Status

Green. Every PV-T4-001 command exited `0` on the integrated tree, the loopback matrix completed all 33 cases, and the independent read ended with no open finding.

The task ran three times. The first two runs each ended in a correction task, and the results below are from the third.

## Integrated tree

The gates ran on commit `rev-093` (`git describe`: `v0.10.0-12-grev-093`). It contains every checkpoint that precedes this task:

| Task | Checkpoint | Content                                                    |
| ---- | ---------- | ---------------------------------------------------------- |
| T1   | `rev-297`  | Client-loss probe on the reference worker                  |
| T2   | `rev-265`  | Abandonment on request-stream end-of-input, with its tests |
| T3   | `rev-211`  | Client-loss cases in the real-OpenSSH loopback matrix      |
| T7   | `rev-227`  | Correction: single-shot signal trap; watcher lifetime test |
| T8   | `rev-093`  | Correction: signals ignored ahead of every remaining exit  |

`rev-255`, before T1, moves the toolchain to Go 1.27.5. It is not a plan task: the first gate run failed the vulnerability audit on the earlier toolchain (see [Reds on the way](#reds-on-the-way)).

## Prerequisite

The repository gate and the loopback matrix ran on the rexec worker container, where `/bin/sh` is dash and both `/usr/sbin/sshd` and the client are `OpenSSH_10.0p2 Debian-7+deb13u4`. The targeted local run covers bash, which is `/bin/sh` on the workstation.

## Gate commands

| Gate | Command | Exit | Result |
| --- | --- | --: | --- |
| Repository gate, dash | `rexec -- make go-check` | 0 | 13 packages `ok`, `internal/worker` among them; lint `0 issues`; `No vulnerabilities found.` |
| Abandonment tests, bash | `go test ./internal/worker/ -run 'ClientLoss\|SIGPIPE\|ChannelLoss\|Golden' -count=1` | 0 | `ok` |
| Whole worker package, bash | `go test ./internal/worker/ -count=1` | 0 | `ok` |
| Loopback matrix | `rexec -- go test -tags loopback ./cmd/rexec/ -run TestLoopbackMuxProofMatrix -count=1 -v` | 0 | `loopback proof matrix: 33 of 33 cases passed` |
| Worker specification | `legacy spec checker validate --strict docs/specs/rexec-worker-lxc.md` | 0 | Valid |
| Worker specification lint | `legacy spec checker lint --strict docs/specs/rexec-worker-lxc.md` | 0 | Clean |
| Plan | The plan helper's `validate` on this plan | 0 | `ok`: 8 tasks, 10 requirements, 10 proofs |
| Handoff | `legacy handoff checker validate --repo .` | 0 | No error |
| Formatting | The repository's Git-scoped `npx prettier --check` command | 0 | All matched files use Prettier code style |
| Markdown structure | The repository's Git-scoped `npx markdownlint-cli2 --no-globs` command | 0 | `0 error(s)` |

The whole-package bash row is not a §7 command. It is recorded because the corrections changed paths the `-run` filter does not select.

The three client-loss cases of the loopback matrix reported the mutation lock free 1.012 s, 1.014 s, and 1.011 s after `SIGKILL` of the direct session client, the multiplexed session client, and the master. The matrix asserts its own case count, so a skipped case fails the test.

## After this record: T9

Writing the FR-006 traceability row showed that no abandonment test drove a Git-source transaction. T9 (`rev-222`) adds `TestClientLossDuringGitSourceInstallRemovesItsOwnTree` and changes no other file.

| Gate | Command | Exit | Result |
| --- | --- | --: | --- |
| Repository gate, dash | `rexec -- make go-check` | 0 | 13 packages `ok`; lint `0 issues`; `No vulnerabilities found.` |
| Whole worker package, bash | `go test ./internal/worker/ -count=1` | 0 | `ok` |

The loopback matrix was not rerun, because T9 changes only a test in another package. Against a script whose failure path removes nothing, the new test fails on the surviving tree and work directory.

## Independent read

A verifier that had written none of the change read FR-006, FR-007, IR-003, EC-013, and EC-014 of SPEC-8T82 revision 0.9 first and the diff second. It ran the tests under bash only, so its statements about dash come from reading the script.

| Read | Tree | Conclusion |
| --- | --- | --- |
| First | `rev-211` | Six of eight claims confirmed. Three findings, corrected by T7: a second signal re-entered the trap and restarted the termination grace, a signal during the exit cleanup could skip the scratch-file removal, and no test showed the watcher stopped on a non-success exit. |
| Second | `rev-227` | Five of six claims confirmed. One left uncertain, corrected by T8: a signal that becomes deliverable as an exit starts could run the trap inside the exit cleanup and skip the scratch-file removal. The lock was released either way. |
| Third | `rev-093` | All four claims confirmed. No open finding. |

T8 has no failing-first test. The interleaving it removes lies inside the shell's `exit` builtin and cannot be staged, so its proof is that every existing assertion still passes under both shells and that the script's ordering leaves no exit reachable with a signal deliverable.

The reads also made three observations about behavior that predates this work. None is a GitHub #27 defect:

- **Git-source cleanup bound.** An abandoned Git-source transaction terminates its install within the grace and then removes its own incomplete tree and work directory under the lock, each removal bounded by the grace. The worst case, with a hung removal, is therefore longer than one grace. The code is unchanged; T6 makes the FR-006 wording say that each removal is bounded.
- **Deadline racing the success exit.** A deadline that fires after the transaction printed `installed` withdraws the receipt, prints `timeout`, and exits `3`. The client classifies a transaction by its exit status, so this is a coherent timeout and nothing is left published.
- **A signal after publication.** The success exit used to restore the default signal action, so a late signal killed the shell before its cleanup. T8 ignores the signals there instead.

## Reds on the way

| Red | Where | Resolution |
| --- | --- | --- |
| `TestConvergeLockOpenFailureIsClassified` failed under dash: the shell died before it could report `lock_error` | First `rexec -- make go-check` | Under a low descriptor limit, dash cannot save a descriptor it is about to redirect. The watcher now starts after the guarded lock open (`rev-265`). |
| `govulncheck` reported GO-2026-7038 in `encoding/json` at Go 1.27.4 | First `rexec -- make go-check` | Toolchain moved to Go 1.27.5 (`rev-255`). |
| `gosec` G204 on a fixed `sh` command in a test | Second `rexec -- make go-check` | Annotated with the reason; the command takes no external input (`rev-265`). |
| Verifier findings | First and second independent reads | T7 (`rev-227`) and T8 (`rev-093`). |
