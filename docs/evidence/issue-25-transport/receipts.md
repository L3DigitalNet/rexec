# NFR-007 receipts on the reference worker (EV-001)

Plan task T10 of `docs/plans/2026-12-04-rexec-issue-25-transport.md`, GitHub #25. Recorded 2026-12-04 with the spec §18.5 method. The live cancellation, master-loss, and client `SIGKILL` cases are in `live-acceptance.md` beside this file.

## Status

Green. Every NFR-007 criterion holds. The candidate's median total duration is below the baseline's for 0, 5, and 25 pulled paths, and its median retrieval duration is below the baseline's for 5 and 25. Every pulled file is byte-identical across the two builds and to the worker-side hash. Each candidate invocation opened exactly one network connection, and each candidate retrieval of direct paths used exactly two worker sessions. The baseline's per-session connections appear in the same shim log, which proves that the counter works.

## Builds

| Build | `rexec --version` | Origin | SHA-256 of the binary |
| --- | --- | --- | --- |
| Baseline | `rexec v0.9.0-67-grev-110` | The installed released client on `PATH`, unchanged | `740c53761fd311249dd6f0034b1e8134eb70b6a09ed60319207fcebbc8dfeb2d` |
| Candidate | `rexec v0.9.0-81-rev-085` | Commit `rev-085` (T1 to T9 integrated), built with `CGO_ENABLED=0 go build -trimpath` into a Git-ignored path and never installed | `fccf22c5e471ca9b167184c0372867d32fe32606489f822af98672d583acbfbc` |

The baseline differs from `v0.9.0`. Under plan assumption A-003 the comparison remains valid, because both builds ran in one session against one worker.

## Environment

| Item | Value |
| --- | --- |
| Client OS | Fedora Linux 45, kernel `7.3.6-300.fc45.x86_64` |
| Client OpenSSH | `OpenSSH_10.6p1, OpenSSL 4.0.3` |
| Client rsync | `3.5.2`, protocol 33 |
| Worker | Reference worker through the `rexec` alias: Debian GNU/Linux 13, 40 CPUs |
| Worker OpenSSH (client and server) | `OpenSSH_10.0p2 Debian-7+deb13u4` |
| Worker rsync | `3.5.0`, protocol 32 |
| Worker baseline identity | `worker-baseline-v2`, store `store-v2`, mise `2026.8.3`, platform `linux-x86_64`, as reported by `rexec doctor` |
| User SSH configuration | Unchanged throughout the session |

## Round-trip time

ICMP echo to the worker, 10 samples each, in milliseconds:

| When | Samples | Median |
| --- | --- | --: |
| Start, before the first invocation | 119 119 119 121 121 121 121 121 122 121 | 121 |
| End, after the last repeat invocation | 118 120 119 119 120 120 120 119 120 120 | 120 |

A third sampler ran every 5 s during the repeat series, but its pipeline buffered its output and lost it when the sampler was stopped. The start and end samples are the two the §18.5 method requires.

## Workload

- **Repository.** A disposable local clone of this repository at the candidate commit, with one local commit setting `[sync].git_context = true`. Both builds used the same clone and therefore the same worker workspace, so every invocation ran in sequence.
- **Command.** `--shell 'mkdir -p out && for i in $(seq 25); do echo "$i" > out/f$i.txt; done'` writes 25 one-line files on the worker.
- **Retrieval.** `--pull out/f1.txt` through `--pull out/fN.txt` for N = 0, 5, and 25, each path named explicitly. All are direct paths.
- **Artifacts.** 25 files, 66 bytes in total. Retrieving 5 pulls 10 bytes. The local `out/` directory was deleted before every invocation, so each invocation started from the same local tree.
- **Order.** The two initial-setup runs came first. Then five rounds each ran N = 0, 5, and 25 in turn, with the baseline then the candidate at each N. Every case has five repeat samples per build, interleaved.

## Counting method

A `PATH` shim named `ssh` wrapped `/usr/bin/ssh` for these runs and logged one line per process: its start time, duration, exit status, kind, and a short tail of its remote command. The kind was derived from argv:

- `ControlMaster=yes` is the candidate's master.
- `ControlMaster=no` with a `ControlPath` is a multiplexed session.
- `ControlPath=none` is the standalone termination connection.
- `-O <op>` is a local control request.
- Anything else is a direct session.

Only masters, standalone connections, and direct sessions open a network connection. rsync's remote shell passes through the same shim, so transfers are counted too. Sessions were assigned to phases in start-time order: those before the span holder, the span holder, the workspace bootstrap plus the two synchronization passes, everything from there to the command session, the command session, and everything after it.

A second, independent count came from the kernel. A sampler recorded every 100 ms the set of established TCP connections from the client to the worker's port 22, holding only local port numbers in scratch. It covered the last three rounds; one baseline sample window at N = 25 began mid-run and is excluded.

## Initial-setup runs

Each build's first invocation ran with N = 0 in a fresh workspace. The baseline ran first. `rexec clean --all` then removed the workspace before the candidate's first invocation. `clean --all` keeps the clone's shared Git-context reference by design, so the candidate's initial run found that reference warm; its `git_context_ms` matches its repeat runs. Both exited `0`.

| Build | Total | Git context | Sync | Converge | Exec | Pull | Connections | Sessions |
| --- | --: | --: | --: | --: | --: | --: | --: | --: |
| Baseline | 45016 | 30349 | 5640 | 4265 | 1734 | 0 | 25 | 25 |
| Candidate | 15134 | 8659 | 3271 | 797 | 524 | 0 | 1 | 25 |

Durations are milliseconds from each invocation's `.rexec/history.jsonl` record. Total is `duration_ms`. Both records show `sync_passes` 2, `preflight_ms` 0, and `lock_wait_ms` 0.

## Repeat runs: medians

All 30 repeat invocations exited `0`/`command_exit`.

|   N | Build     |  Total | Git context | Sync | Converge | Exec |  Pull |
| --: | --------- | -----: | ----------: | ---: | -------: | ---: | ----: |
|   0 | Baseline  |  41783 |       28457 | 4416 |     4211 | 1725 |     0 |
|   0 | Candidate |  14018 |        8712 | 2107 |      797 |  544 |     0 |
|   5 | Baseline  |  60128 |       28474 | 4438 |     4228 | 1708 | 18334 |
|   5 | Candidate |  15402 |        8714 | 2104 |      791 |  549 |  1382 |
|  25 | Baseline  | 133567 |       28516 | 4408 |     4250 | 1716 | 91654 |
|  25 | Candidate |  15448 |        8709 | 2105 |      786 |  547 |  1401 |

Medians of five samples, in milliseconds.

| Criterion | N | Baseline | Candidate | Candidate / baseline | Result |
| --- | --: | --: | --: | --: | --- |
| Median total below baseline | 0 | 41783 | 14018 | 0.34 | Pass |
| Median total below baseline | 5 | 60128 | 15402 | 0.26 | Pass |
| Median total below baseline | 25 | 133567 | 15448 | 0.12 | Pass |
| Median retrieval below baseline | 5 | 18334 | 1382 | 0.075 | Pass |
| Median retrieval below baseline | 25 | 91654 | 1401 | 0.015 | Pass |

## Repeat runs: raw samples

Rounds 1 to 5, in run order, in milliseconds.

|   N | Build     | Phase       | Samples                            |
| --: | --------- | ----------- | ---------------------------------- |
|   0 | Baseline  | Total       | 42307 42308 41777 41783 41723      |
|   0 | Baseline  | Git context | 28823 28860 28457 28456 28437      |
|   0 | Baseline  | Sync        | 4451 4439 4411 4416 4409           |
|   0 | Baseline  | Converge    | 4276 4279 4204 4211 4205           |
|   0 | Baseline  | Exec        | 1725 1725 1711 1725 1704           |
|   0 | Baseline  | Pull        | 0 0 0 0 0                          |
|   0 | Candidate | Total       | 14199 14243 14018 13980 13980      |
|   0 | Candidate | Git context | 8798 8836 8712 8695 8679           |
|   0 | Candidate | Sync        | 2127 2128 2107 2100 2107           |
|   0 | Candidate | Converge    | 805 798 797 785 789                |
|   0 | Candidate | Exec        | 551 554 544 542 542                |
|   0 | Candidate | Pull        | 0 0 0 0 0                          |
|   5 | Baseline  | Total       | 60870 61061 60068 60128 60095      |
|   5 | Baseline  | Git context | 28836 28884 28474 28470 28460      |
|   5 | Baseline  | Sync        | 4438 4449 4404 4461 4392           |
|   5 | Baseline  | Converge    | 4264 4341 4219 4198 4228           |
|   5 | Baseline  | Exec        | 1738 1737 1700 1707 1708           |
|   5 | Baseline  | Pull        | 18592 18624 18289 18321 18334      |
|   5 | Candidate | Total       | 15604 15646 15402 15375 15389      |
|   5 | Candidate | Git context | 8804 8816 8714 8692 8712           |
|   5 | Candidate | Sync        | 2140 2144 2103 2103 2104           |
|   5 | Candidate | Converge    | 791 803 791 787 789                |
|   5 | Candidate | Exec        | 553 553 549 547 547                |
|   5 | Candidate | Pull        | 1392 1397 1373 1382 1376           |
|  25 | Baseline  | Total       | 134927 133854 133442 133267 133567 |
|  25 | Baseline  | Git context | 28822 28606 28500 28402 28516      |
|  25 | Baseline  | Sync        | 4434 4459 4394 4398 4408           |
|  25 | Baseline  | Converge    | 4272 4250 4231 4224 4306           |
|  25 | Baseline  | Exec        | 1732 1714 1701 1719 1716           |
|  25 | Baseline  | Pull        | 92660 91820 91648 91550 91654      |
|  25 | Candidate | Total       | 15619 15486 15380 15398 15448      |
|  25 | Candidate | Git context | 8817 8767 8682 8704 8709           |
|  25 | Candidate | Sync        | 2120 2124 2105 2101 2104           |
|  25 | Candidate | Converge    | 798 794 779 786 780                |
|  25 | Candidate | Exec        | 556 545 547 547 546                |
|  25 | Candidate | Pull        | 1404 1401 1397 1401 1400           |

## Connections and sessions

Every one of the five repeat runs per case gave the same count; the table shows that one value.

| N | Build | Connections | Sessions | Before span | Span holder | Sync | Git context and command setup | Command | Retrieval |
| --: | --- | --: | --: | --: | --: | --: | --: | --: | --: |
| 0 | Baseline | 25 | 25 | 3 | 1 | 3 | 17 | 1 | 0 |
| 0 | Candidate | 1 | 25 | 3 | 1 | 3 | 17 | 1 | 0 |
| 5 | Baseline | 35 | 35 | 3 | 1 | 3 | 17 | 1 | 10 |
| 5 | Candidate | 1 | 27 | 3 | 1 | 3 | 17 | 1 | 2 |
| 25 | Baseline | 75 | 75 | 3 | 1 | 3 | 17 | 1 | 50 |
| 25 | Candidate | 1 | 27 | 3 | 1 | 3 | 17 | 1 | 2 |

- **Negative control.** Every baseline session opened its own connection, so the shim's connection count equals its session count: 25, 35, and 75. The counter therefore sees per-session connections when they exist.
- **Candidate structure.** The one connection is the master. Every session was multiplexed, with no direct and no standalone session. Retrieval of 5 or 25 direct paths took exactly two sessions: one batched resolution and one shared rsync transfer. The baseline used two per path.
- **Kernel cross-check.** In the ten candidate runs the TCP sampler covered, exactly one distinct connection to the worker's port 22 existed, and never more than one at a time. In the corresponding baseline runs it saw 25, 35, and 75 distinct connections, with up to two at once (the span holder plus the current session). With no invocation running, the count was 0.
- **Readiness polling.** Each candidate invocation also issued 24 to 25 local `-O check` requests while its master authenticated, plus one `-O exit` at teardown. These are local socket round trips with no network connection. The master's lifetime matched each invocation's duration (13977 ms to 15643 ms).

## Byte identity

| Set | Result |
| --- | --- |
| N = 25, all 10 repeat runs (5 per build) | The 25 SHA-256 values are identical across every run and both builds |
| N = 5, all 10 repeat runs (5 per build) | The 5 SHA-256 values are identical across every run and both builds |
| Worker-side source | One candidate invocation regenerated the 25 files and ran `sha256sum out/f*.txt` in the same remote command, from an empty local `out/`, so no pulled copy could be synchronized back first. All 25 hashes equal the pulled files' hashes from both builds, and the N = 5 hashes equal the first five |

## Commands

```text
rexec --pull dist/rexec-candidate -- env CGO_ENABLED=0 go build -trimpath -ldflags "-X main.version=v0.9.0-81-rev-085" -o dist/rexec-candidate ./cmd/rexec
<build> [--pull out/f1.txt ... --pull out/fN.txt] --shell 'mkdir -p out && for i in $(seq 25); do echo "$i" > out/f$i.txt; done'
<candidate> --shell 'rm -rf out && mkdir -p out && for i in $(seq 25); do echo "$i" > out/f$i.txt; done && sha256sum out/f*.txt'
rexec clean --all
rexec doctor
```

Each `<build>` invocation ran from the disposable clone with the shim directory first on `PATH`.
