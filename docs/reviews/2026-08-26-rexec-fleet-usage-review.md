# rexec Fleet Usage Review

## Status and provenance

- Status: findings only; no code, configuration, or documentation was changed
- Date: 2026-08-26
- Reviewer: Claude Code session, with four delegated read-only analysis agents and one independent verification pass
- Scope: how `rexec` behaves in real coding-agent use across the repository fleet, not a code review of the tool
- Corpus: 1,421 `rexec` telemetry records and 4,468 `rexec` invocations mined from ~1,100 Claude Code and Codex session transcripts, 2026-08-09 to 2026-08-26
- Verification: every quantitative claim below was re-derived independently by a separate agent working from primary sources. Its refutations have been applied; see "Verification" at the end.

This review answers one question: where does `rexec` cost its users more than it should? It records evidence and recommendations. It is not an implementation plan, and nothing here has been acted on.

## Executive summary

`rexec` is reliable in the sense that matters most: its exit-code separation between tool failure and command failure holds without a single observed collision, and its configuration diagnostics are the best-designed messages in the tool. Its own infrastructure accounts for **3.2% of invocations** (46 of 1,421 exiting in its reserved 20-25 range) — low, but an order of magnitude above the impression the failure-free majority gives. No agent in the corpus responded to a `rexec` failure by quietly running the workload locally instead; the one substantial routing lapse found (Finding 8) was an unprompted choice, not a reaction to the tool failing.

The problems are elsewhere, and they are mostly economic rather than functional.

1. **The tool is being applied to work that cannot repay its overhead.** 68.5% of completed invocations ran a command for under five seconds, paying a **4.7:1** ratio of transport to payload — 10,292 s of synchronization and convergence to perform 2,206 s of work. Meanwhile the top 1% of invocations account for 72.1% of all remote execution time. `rexec` earns its keep on a narrow band of heavy gates and is being charged against everything else.
2. **One verified source defect fails unrelated work.** With `[sync] git_context = true`, the Git-context transfer treats rsync exit 24 ("some files vanished") as fatal, on the stated premise that the transferred content is append-only. That pass also carries `refs/***`, which is not append-only: any concurrent `git branch -d`, stash, or worktree removal deletes a ref mid-transfer and kills an unrelated remote gate. This is confirmed in source, and in at least one observed case the agent mistook the aborted gate for a passing one.
3. **Waiting for the workspace lock is completely silent.** One repository shows a 1.4-second command that waited 45 minutes for the lock, emitting nothing. Agents wrap `rexec` in timeouts; a silent queue is indistinguishable from a hung remote command.
4. **`--shell` has become the normal invocation form, and it disables the tool's own features.** It appears in 1,025 parsed expressions; 42% are `&&`-chains whose stages are individually expressible as argv. Every one of them is invisible to the auto-parallel recognizer, which fires in only 16% of invocations.
5. **Configuration is duplicated fleet-wide.** All 30 adopting repositories declare the same `[remote] host`, and 29 of 30 carry the same 38-entry Debian package list byte-identically.
6. **The real judgement cost is the worker environment, not the CLI.** Agents essentially never fumble `rexec`'s interface — retired flags and wrong subcommands produce near-zero errors, which is a design win. What they fumble is the worker's capability envelope: whether a tool exists there, whether Git works there. Each such fumble costs a full sync-and-run round trip.

The recommendations in this document are ordered by evidence strength, not ambition. The highest-value change is a ten-line fix to the Git-context transfer; the highest-leverage change is deciding, deliberately, which commands belong on the worker at all.

## Method and corpus

Two independent evidence bases were used, and they check each other.

**Tool telemetry.** Every adopting repository writes `<repo>/.rexec/history.jsonl`, one redacted JSON record per invocation with phase timings, exit code, and failure classification. **Thirty-six** such files were read, yielding **1,421 records** to the snapshot boundary of 2026-08-26T10:40 local. Six of those files, holding 219 records, live inside `.workflow/worktrees/` and are reachable only by walking dot-directories — an ordinary recursive glob silently skips them. That matters here because worktree dispatch is this fleet's dominant pattern, so a naive corpus under-counts precisely the population under study. Rotation is bounded at 5 MiB (`internal/config/config.go:85`) and the largest file holds 287 lines, so no rotation has occurred in the files that still exist. The corpus is nonetheless **not complete**: worktrees deleted before this review took their telemetry with them, and that loss is unquantifiable. Command arguments are redacted in this stream by design, so it establishes cost and outcome but not command text.

**Agent transcripts.** Claude Code sessions under `~/.claude/projects` (1,693 files, 1.2 GB) and Codex rollouts under `~/.codex/sessions` (2,561 files, 5.0 GB) were scanned; ~1,100 files mention `rexec`. An extractor paired each shell command with its tool result across both transcript formats, yielding 6,591 commands that reference the string `rexec` — of which **4,468 (68%) contain an actual `rexec` invocation**. The remainder merely mention it: the SSH host alias is also `rexec`, as are config paths, package names, and commit messages. All invocation counts in this review use the strict 4,468 basis unless stated otherwise. Two further caveats apply to this stream: **26% of the invocations are repeats of an identical command string**, and exit status is unevenly recorded — Codex logs exit codes, Claude Code does not, so 816 invocations carry no status. Frequency claims drawn from transcript text alone are correspondingly softer than telemetry-derived ones.

Where the two disagree in precision, telemetry wins for counts and transcripts win for causes. Claims below state which source they rest on.

Analysis was split across four delegated read-only agents — failure taxonomy, workflow friction, CLI ergonomics, and configuration — each given a self-contained evidence digest, with quantitative work done in the primary session. All roles were dispatched from the local registry with explicit model overrides scoped to slice complexity: the failure and friction slices ran on Opus, the ergonomics and configuration slices on Sonnet. Findings were then re-derived independently by a verification pass.

## Finding 1: the economics are inverted

Source: telemetry, 1,344 completed invocations.

| Phase         | Median | p90    |
| ------------- | ------ | ------ |
| `sync_ms`     | 6,930  | 11,414 |
| `converge_ms` | 3,130  | 4,908  |
| `exec_ms`     | 2,977  | 25,333 |
| `duration_ms` | 23,287 | 54,924 |

The fixed tax per invocation — synchronization plus convergence plus preflight — has a median of **10.8 s**. The median command it carries runs for 3.0 s.

**68.5% of completed invocations (921 of 1,344) ran for under five seconds.** Excluding five lock-wait outliers, that group spent 10,292 s on transport to perform 2,206 s of work: **4.7 seconds of overhead for every second of computation**.

At the same time the value is extremely concentrated:

- the top 1% of invocations (13 runs) account for **72.1%** of all remote execution time;
- the top 5% account for 84.2%;
- one repository, `example-cli`, accounts for **69.6%** of all remote execution time.

A break-even model makes the consequence concrete. Treating the overhead as the price of remoteness and assuming the worker is _N_ times faster than the laptop:

| Worker speed advantage | Invocations that are a net wall-clock win |
| ---------------------- | ----------------------------------------- |
| 2×                     | 219 of 1,344 (16%)                        |
| 4×                     | 573 of 1,344 (43%)                        |
| 8×                     | 1,169 of 1,344 (87%)                      |

The worker has 40 CPUs, so an 8× advantage is plausible for a well-parallelised gate and implausible for a single-threaded lint of one file. The distribution above says most invocations are not the former.

This is not primarily a defect in `rexec`. The standing instruction to route "every moderate or heavy CPU repository workload" through the tool, combined with a threshold no one can evaluate cheaply, drives short commands onto a transport priced for long ones. The fix is partly in the tool and partly in the policy; both are covered in the recommendations.

### The parallelism that was supposed to pay for this rarely fires

`parallel_injected` is true in **233 of 1,421 invocations (16%)**, while `cpus_detected` reports the worker's real 40 CPUs in 1,281 of them. The headline feature that justifies the round trip is dormant in five invocations out of six.

The recognizer (`internal/parallel/transform.go:110-138`) covers `make`/`gmake`/`ninja`, `cmake --build`, and a fixed set of pytest spellings. Injected invocations are 96% `make` (223 of 233), with 9 `uv` and 1 `python`. Three large populations are structurally excluded:

- **333 `sh -c` invocations** — shell mode is never parsed for recognition, by design;
- **310 `go` invocations** — `go` and `cargo` are deliberately absent from the adapter table (`internal/parallel/transform.go:69`);
- **`uv run coverage run -m pytest`** — a common coverage-wrapped pytest idiom present verbatim in the corpus that the adapter does not match, because it keys on `uv run pytest` at fixed argv positions. This one is a genuine blind spot rather than a documented exclusion.

### Roughly seven seconds per invocation is unaccounted for

Comparing `duration_ms` against the sum of its own named phases (`sync`, `converge`, `preflight`, `lock_wait`, `exec`, `pull`) leaves a **median 7.4 s and a total of 12,447 s** attributed to nothing. No record has a negative gap, so this is unmeasured time rather than an accounting error.

One mechanism is confirmed in source: `git_context` materialization runs as its own phase (`cmd/rexec/run.go:194-196`, `phaseGitContext`) but is never timed into any `*_ms` field, unlike every neighbouring phase. Splitting the fleet by that flag:

| Repositories                            | Median unaccounted time |
| --------------------------------------- | ----------------------- |
| `git_context = true` (5 repos, n=866)   | **10,804 ms**           |
| `git_context = false` (25 repos, n=478) | 2,069 ms                |

**This split is correlational, not causal, and it is confounded.** Those same five repositories are the fleet's largest and busiest — they hold 866 of 1,344 completed invocations — so repository size, tree size, and workload shape all vary with the flag. The `.rexec.toml` files also record only current values, so it is not established that the flag was set for the whole window. What is established is the untimed phase itself; its share of the 7.4 s is an open question.

Either way, the conclusion for tooling holds: anyone tuning `rexec` from `history.jsonl` today is optimising against an incomplete picture, and instrumenting the phase is the cheapest way to close it.

## Finding 2: the Git-context transfer aborts on a vanished ref

Source: `internal/sync/gitcontext.go`, corroborated by six transcript exemplars.

This is the one verified source defect in this review, and it is small enough to fix precisely.

`PushGitContext` runs two rsync passes and treats any non-zero status as fatal:

```go
// Unlike the mirror transfer there is no churn to absorb: the object
// store is append-only and HEAD and index are single small files, so a
// partial-transfer status here is a real failure rather than a signal
// to converge.
if code != 0 {
    return &RsyncError{Argv: argv, Code: code}
}
```

The premise is wrong for the content actually shipped. The first pass's filter set is:

```go
var gitContextObjectFilters = []string{
    "--include=/objects/***",
    "--include=/refs/***",
    "--include=/packed-refs",
    "--include=/shallow",
    "--exclude=*",
}
```

`refs/` is not append-only. `git branch -d`, `git worktree remove`, and stash operations delete refs routinely. When one does so while the pass is running, rsync exits 24 — "some files vanished before they could be transferred" — and an unrelated remote gate dies at exit 22.

The mirror transfer already handles exactly this: `exitVanishedSource = 24` is defined and absorbed as expected churn (`internal/sync/sync.go:224-227`), with `isPersistentPartial` distinguishing genuine defects from churn. The Git-context pass shares none of that machinery.

Observed instances cluster where the fleet runs parallel subagents in sibling worktrees:

> `file has vanished: "/home/dev/projects/sample-config/.git/refs/heads/leg-issue-32"` `rsync warning: some files vanished before they could be transferred (code 24)` `level=ERROR msg="invocation failed" phase=git_context failure_kind=sync-failure error="the repository enables [sync].git_context, but the worker's Git context could not be established: rsync exited 24: ..."`

The severity is higher than the frequency suggests. In two of the six observed cases the agent had piped `rexec` through `tail`, so `$?` reported the pipeline's status and the agent recorded **`EXIT=0` for a gate that never ran**. A silently unrun gate reported as passing is the worst failure shape available to this tool.

**Direction:** absorb rsync 24 in the Git-context pass the way `Converge` already does, and remove the incorrect "append-only" comment. Separately, surface rsync's own `file has vanished: <path>` line in `rexec`'s diagnostic instead of leaving it to stderr, where `tail -n` routinely truncates it away behind 400 characters of rsync argv.

## Finding 3: silent lock waiting

Source: telemetry.

One invocation holds a repository's workspace at a time. Acquisition emits no diagnostic at any verbosity (`cmd/rexec/run.go:143-160`); only `lock_wait_ms` reaches the history file. Because `[sync] lock_wait` defaults to true, a queued invocation is indistinguishable from a slow one.

Contention is real: **119 invocations started while another invocation in the same repository was still running**, and 35 invocations waited more than a second, for a combined 3,150 s.

The clearest case is a single evening in `example-cli`, ordered by start time:

| Started  | Duration | Lock wait   | Command time | Outcome                       |
| -------- | -------- | ----------- | ------------ | ----------------------------- |
| 21:58:57 | 4,202 s  | 0           | 4,167 s      | died `transport-after-start`  |
| 21:59:22 | 5,434 s  | 0           | 5,413 s      | completed at 23:29:56         |
| 22:44:34 | 2,739 s  | **2,719 s** | **1.4 s**    | acquired the lock at 23:29:53 |

A 1.4-second command waited **45 minutes** in silence behind a 90-minute gate. Agents commonly wrap `rexec` in `timeout 900`; under that wrapper this invocation would have been killed as a hang, with no signal anywhere that it was merely queued.

**Direction:** emit one line to stderr when the lock is not immediately available, naming the holding invocation ID. This is the cheapest fix in this review and it converts an invisible failure mode into an obvious one.

## Finding 4: `--shell` has displaced the argv form

Source: transcripts, 1,025 parsed `--shell` expressions (both quote styles).

`docs/usage.md` frames `--shell` as the exception for when shell syntax is genuinely required. In practice it is the second most common invocation form after plain `--`.

Categories below are mutually exclusive, assigned in priority order:

| Category                                          | Count   | Share   |
| ------------------------------------------------- | ------- | ------- |
| **`&&`-chain only** (each stage argv-expressible) | **435** | **42%** |
| Contains a pipe                                   | 315     | 31%     |
| **No shell syntax at all**                        | **177** | **17%** |
| Contains a loop or sequence                       | 46      | 4%      |
| Contains a redirect                               | 38      | 4%      |
| Other / substitution                              | 14      | 1%      |

Median expression length is 145 characters; the longest is 1,958.

One caveat on the last row: an independent check parsing only single-quoted expressions immediately following `rexec` put the no-shell-syntax share nearer 9%. The figure above allows intervening flags and both quote styles. Treat the honest range as **9-17%**; the `&&`-chain finding, which carries the argument, reproduced under both methods.

The `&&`-chain population is the interesting one. A battery like `uv run ruff format --check … && uv run ruff check … && uv run basedpyright && uv run coverage run -m pytest` is four independent commands fused into one opaque string. Fusing them costs three things: each stage loses its individual eligibility for auto-parallel rewriting, the history record collapses to a single `command_mode=shell` entry with redacted argv, and the agent takes on quoting and escaping risk that `rexec -- <cmd>` exists to eliminate. The corpus contains multiple near-identical variants of the same battery differing only in escaping — the signature of iterative quoting debugging.

The expressions with no shell syntax at all (`npm ci`, `uv sync --all-groups --locked`, `git ls-files -z --`) are pure habit and should be `rexec -- …`.

Related surface observations: `rexec path` is invoked just 3 times in 4,468 invocations despite being documented; `--remote-only` (17 records) and `--local` (5) are still attempted despite removal in v0.2, a guaranteed usage error from stale muscle memory; and agents guessed at `rexec status`, `rexec run`, `rexec version`, and `rexec history`. The last two are worth noting — `version` is a near-universal convention that `rexec` spells `--version`, and `rexec history` is a feature request in disguise, since agents wanting to inspect `history.jsonl` resorted to `tail -c` on the raw file.

## Finding 5: tools are discovered to be missing by failing

Source: telemetry and 30 de-duplicated transcript exemplars.

Exit 127 — "the command exited 127 on rexec" — is the most common `rexec`-specific failure signature in the corpus (25 in telemetry, 27 recorded by Codex, 53 matching records overall). The causes break down as:

| Cause | Share of exemplars |
| --- | --- |
| Locally installed Python console script never declared in `[tools]` | 13 of 30 |
| Repo-local build artefact (`.tools/bin/golangci-lint`) not on the worker | 6 of 30 |
| Ambient global CLI never declared at all (`bats`, `npm`, `docker`, `actionlint`) | 7 of 30 |
| `.venv`-relative script, structurally unreachable because `.venv` is a mandatory sync exclusion | 1 of 30 |

Convergence itself is cheap and works: `tools_warm > 0` in 836 records against `tools_installed > 0` in only 2, with a median `converge_ms` of 2.9 s. The store design delivers what it promises. The gap is discovery, not installation.

There is no way to learn that a tool is undeclared other than running the command and reading the failure. `rexec doctor` does print `[ok] declared tools: none`, but that is a passive fact an agent must notice and correlate with a command it has not run yet. Nothing cross-references a specific argv against declared tools or the worker's PATH before executing.

The consequence is that agents work around the failure rather than fix it. One subagent tried `.tools/bin/golangci-lint`, then a `go list`-rewritten variant, then finally bootstrapped the tool inside the invocation with `rexec --shell 'make go-tools >/dev/null 2>&1; ./.tools/bin/golangci-lint run …'`. The same `example-cli: not found` failure recurs across three repositories from 2026-08-17 to 08-20 with no convergence fix, costing 25-30 s each time.

The current message is also a regression in usefulness. It was previously `rexec: "bats" was not found on rexec (exit 127)`; it is now a generic statement that _something_ could not be found. The change was deliberate and well-reasoned — a documented worker case had it blaming `sh` when `sh` was present — but the replacement names nothing.

**Direction:** a preflight check that cross-references argv against `[tools]` and the worker PATH would convert a runtime failure into a warning. Failing that, when `argv[0]` is a repository-relative path, say whether it exists in the mirror; `rexec` knows.

## Finding 6: configuration is duplicated across the fleet

Source: 30 `.rexec.toml` files and fleet Git history.

Thirty of thirty-four Git repositories under `~/projects` have a committed `.rexec.toml`. Two of the four non-adopters (`example-files`, `example-shop`) each hold exactly one telemetry record, both `client-failure` from attempting `rexec` with no config at the Git root. The non-adopters are `example-sandbox`, `example-org`, `example-shop`, and `example-files`.

Two values are byte-identical in essentially every file:

- **`[remote] host = "rexec"`** — present in all 30. Schema 1 defines no default, so every repository pays a mandatory line for a value that never varies.
- **`[provision.debian] packages`** — a 38-entry list appears byte-identically in 29 of 30 files; three repositories (`sample-config`, `example-service`, `example-server`) add one or two extras on top, and `example-app` declares no `packages` key at all. This is a worker baseline expressed as per-repository boilerplate.

Genuinely per-repository settings do exist and are correctly divergent: `[tools] go` tracks each repository's own `go.mod`, `[sync] exclude` is bespoke, and `example-service` has real extra needs. `git_context = true` is set in exactly 5 of 30, and those five are precisely the repositories doing whole-repository verification and worktree-based dispatch — a real distinguishing need, so off-by-default is the right call.

One caveat on that default: `git_context` being off does bite. Eighty transcript records show git-absent failures on the worker, including real test failures where a suite shells out to `git` and gets `fatal: not a git repository`. These are working-as-designed rather than defects — the affected repositories never enabled the flag — but the discovery path is again "run it and fail". Note that the separate worktree-gitdir defect (issue #2) is genuinely fixed; failures after 2026-08-13 are all in repositories that never enabled `git_context`.

**Migration cost was real.** Twenty-seven of the 30 adopting repositories carry a `migrate rexec configuration` commit. Because the user-level config file stopped being read in v0.2, each migration required reconstructing effective configuration by hand from compiled defaults plus two files. The hard-failure-on-unknown-key behaviour helped rather than hurt — errors name the offending key and its replacement, and agents fixed them immediately in every observed case — but there was no automatic migrator, so the archaeology was repeated 27 times.

## Finding 7: relayed output carries worker paths

Source: transcripts.

`rexec` relays worker output verbatim and performs no path rewriting. Because it `cd`s into the mirror before running, tools that emit repository-relative paths produce usable output. Tools that emit absolute paths leak `/srv/rexec/workspaces/<id>/worktree/…`.

The volume is high but the cost is mostly zero: the overwhelming majority is `make[1]: Entering directory` noise. Two cases do matter — a `golangci-lint` typechecking error whose nonsense path (mirror root concatenated with an import path) is much harder to recognise as a tool bug when prefixed with 50 characters of mirror, and a Go golden-file test that captured the absolute mirror path into recorded expected output, corrupting a durable artefact.

No case was found where an agent edited the wrong file because of a leaked path.

**Direction:** do not add a rewriting filter. A filter that mangled a legitimate `/srv/` reference, or a test that asserts on absolute paths, would be a worse defect than the one it fixes. Documenting the mirror prefix so agents strip it reflexively is sufficient.

## Finding 8: where the tool costs judgement rather than cycles

Source: 619 de-duplicated narrative windows from agent and operator prose.

### A scoping correction on the operator's voice

In Claude Code transcripts, `role=user` is almost never the human — those records are subagent task briefs and result payloads. Genuine operator speech appears in only **eight statements** across the whole corpus. Every claim below about what the operator said rests on those eight, and no sentiment is inferred beyond them.

Their distribution is itself a finding. The operator intervened about **compliance** (why heavy jobs were not using `rexec`), **availability** (a worker restart), and **escalation hygiene** (file the issue upstream) — and **never once complained that `rexec` was hard to use**. The friction documented in this review is being absorbed by agents rather than reported upward.

### The threshold is a tension the policy created, not a misreading

Both halves of the routing rule are operator-authored, five days apart:

> "make rexec use required for any moderate or heavy cpu loads"

And five days earlier:

> "just because there is a `.rexec.toml` doesn't mean all executions are done with rexec; trivial tasks should still be able run locally"

Neither defines the boundary. Agents deliberate about it visibly in only ~2-3% of windows, so the per-command reasoning cost is low. The cost has instead been **displaced into orchestrator briefs**: at least twelve distinct briefs across four repositories hand-enumerate per-gate routing in prose, and one worker's final report carries a `Runner` column because it had to make the local/remote call for every row. The threshold is operable only because humans and orchestrators keep re-deriving a per-repository routing table — which then goes stale.

### The interface is fine; the capability envelope is not

Searching for retired v0.1 flags, unknown subcommands, and wrong options found **no agent guessing wrong** — every hit is a design discussion or a deliberate removal test. Rejecting removed flags by name with a reason demonstrably works and should be generalised.

What agents do mis-remember is whether Git works remotely, a capability that changed three times. Seven distinct stale-capability incidents appear across four repositories, propagated through repository `CLAUDE.md`, `STATUS.md`, the shared wiki, and closed issues. One agent skipped a suite because "rexec pytest is broken per #167"; a later empirical re-run found it fully remote-green at 470/470. Capability facts live in prose in five places with no machine-readable source.

This review found the same drift in this repository: `README.md:24` still pins the v0.2.0 release artefact and `docs/STATUS.md:5` still states "v0.2.0 is released and installed", while `v0.3.0` is tagged and is the version in every recent telemetry record.

### Policy deviation is rare; over-compliance also happens

One genuine, costly lapse appears: a worker ran a compatibility suite locally — twice concurrently — that takes 28 minutes on the 40-core worker, recorded afterwards as roughly four to five hours of local time against 28 minutes remote. The orchestrator's post-mortem accepted part of the blame for an ambiguous instruction, and its conclusion is the most consequential sentence in the corpus: _the strongest options are mechanical; the prose ones only help a worker that reads and obeys._ The remedy shipped as a `PreToolUse` guard (`sample-config` `7f031117`) that denies heavy local pytest for worker roles unless wrapped in `rexec`.

Every other local run was defensible and, in most cases, the tool made the choice by failing: the command needed `.git`, the tool was absent on the worker, or the command mutates authoritative Git state. The mirror-image failure also occurs once — an agent refused to deviate and left an acceptance gate unrun rather than work around a missing worker tool, producing an unverified artefact.

### Workarounds cluster around the lock and the environment

Four recurring coping patterns, beyond the `--shell` batching quantified in Finding 4:

- **Manual scheduling around the single workspace** (~10 windows, three repositories). Agents idle other work so the lock is free, discard overlapped results, and in one case committed prebuilt binaries specifically to avoid "11 concurrent `go build`/`rexec` calls all serializing on the single-workspace lock" — an architectural decision taken to route around the tool.
- **Restructuring commands to avoid Git discovery**, such as passing explicit file lists to an analyser that would otherwise try repository discovery.
- **Staging the working tree so the remote index matches** — an agent mutating authoritative Git state to satisfy the sanitised-context model.
- **Re-running to converge artefacts**, because `.venv` is a mandatory exclusion, so the first remote battery after a dependency bump runs against the previous installed distribution.

### The batching workaround can turn a red gate green

Finding 4's `&&`-chaining has a correctness consequence, not just a cost one. Briefs now carry warnings like "NEVER pipe a gate through `tail`/`head`/anything that masks `$?`" — because it happened: a chained battery returned zero after a Git error, and only the agent's own scepticism caught it. This is the same failure shape as the silently-unrun gates in Finding 2, reached by a different route.

### The corpus states the environment problem better than this review can

> "`doctor` prints `ready` about a worker where the project cannot run."

And, on why that is a closure failure rather than a missing feature:

> "correct exclusion is exactly what creates an obligation to reconstitute, and nothing in `setup`, `doctor`, or the config vocabulary discharges it."

Nineteen lines across five repositories record a missing worker tool. An exit 127 or a wrong pinned tool version is indistinguishable at first sight from a genuine gate failure, so every occurrence forces an agent to stop, classify, verify worker health, and decide whether the deviation is its own to fix. Every orchestrator brief in the corpus contains a paragraph teaching that classification. That paragraph is the symptom.

### A conflict worth resolving in policy

The README states there is no local fallback. The operator, facing a worker restart, told an agent "you can do the work here if rexec goes down". Both are correct at different layers — the _tool_ has no fallback, the _policy_ does — but no artefact says so, and briefs bridge the gap with invented prose, including one agent that continued locally "per the documented fallback" that does not exist. This belongs in `AGENTS.md`, not in each brief.

## Relationship to open issues

Three open issues already cover the mirror-staleness class and this review's evidence quantifies their cost rather than adding new causes:

- **#9** (transport-killed run wedges the mirror until `rexec clean`) and **#10** (excluded-content-only orphan misreported as local instability) together explain the shape of the 24 telemetry sync failures. Those failures are not 24 independent events; they are roughly five wedge episodes, each of which fails _every_ subsequent invocation until cleaned. The 2026-08-15 and 08-16 clusters in `example-cli` show 5 and 8 consecutive failures, each burning 15-18 s of sync before failing.
- **#11** (worker workspace leaks sibling worktree content matching a configured exclude) explains the `golangci-lint` typechecking errors noted in Finding 7.

The `changed continuously` message is the highest-leverage message defect in the tool, and it is what makes these issues expensive. It says "source tree", which sends the agent to `git status --porcelain`; that comes back clean, because the churn is in caches and metadata or in the mirror rather than in tracked source. It names no path, so there is nothing to exclude. One session abandoned a verification gate as unobtained after two identical failures; another wrote a durable lessons file concluding that `rexec` gates must be serialized against all tree activity.

Worth recording for context: **37% of invocations (1,643 of 4,468) originate from a Git worktree directory**, overwhelmingly `.workflow/worktrees/`. One caveat on generalising this: 98% of them come from Codex rollouts in three repositories (`example-wiki`, `example-cli`, `scripts`), so it characterises that harness's orchestration style more than every agent's. The fleet's parallel-dispatch pattern and `rexec`'s one-workspace-at-a-time model are in direct tension, and that tension is the common root of the lock contention in Finding 3, the vanished-ref defect in Finding 2, and issues #9-#11.

## Recommendations

Ordered by evidence strength and cost-to-value, not by ambition.

### Fix now — small, verified, high value

1. **Absorb rsync exit 24 in the Git-context pass** (`internal/sync/gitcontext.go:325`), mirroring `Converge`, and delete the incorrect "append-only" comment. Verified defect; silently unrun gates are its worst outcome.
2. **Emit a stderr line when the workspace lock is not immediately available**, naming the holder. One line of output removes a 45-minute invisible stall.
3. **Time the `git_context` phase into telemetry.** It is the most expensive optional feature in the tool and currently accounts for a median 6 s that the history file attributes to nothing.
4. **Name the non-converging paths in the exit-22 diagnostic** and stop calling it "source tree". This directly serves open issues #9 and #10.

### Fix next — moderate work, clear payoff

5. **Restore actionable content to the exit-127 message** without restoring the false blame: state whether `argv[0]` is a mirror-relative path and whether it exists in the mirror.
6. **Add a preflight tool check** — cross-reference argv against `[tools]` and the worker PATH before executing, converting the most common `rexec`-specific failure into a warning.
7. **Extend the auto-parallel recognizer** to `uv run coverage run -m pytest`, a confirmed blind spot. Whether to admit `go test` is a design decision, not an oversight, but it is 211 invocations' worth of decision.
8. **Alias `rexec version`**, and consider `rexec history` — agents guessed at both, and the latter is a real gap.

### Decide deliberately — policy and design, not quick fixes

9. **Give `[remote] host` and the Debian package baseline a compiled or worker-supplied default.** Thirty repositories declaring identical values is the definition of a wrong default.
10. **Make the routing decision data rather than prose.** The current wording produces a 4.7:1 overhead ratio on the 68.5% of invocations that run for under five seconds, and its ambiguity is being paid twelve times over in hand-written brief tables that then drift. Committing the repository's own classification — which gates are remote-required, which are local by design, and why — into `.rexec.toml` would give briefs something to cite instead of re-derive. `rexec` need not enforce it; a single greppable source is most of the value. Note that the operator's team has already concluded prose does not hold this line and shipped a `PreToolUse` guard instead; that precedent should inform the design.
11. **Reconcile parallel-worktree dispatch with the one-workspace-at-a-time model.** At 37% of invocations originating in worktrees, this is the fleet's dominant usage pattern and the tool's least-supported one. Per-worktree workspaces would address the lock contention in Finding 3 and share a root cause with issues #10 and #11.
12. **Expose the queue.** `doctor` or a new `status` should report who holds the workspace, since when, and with what argv. Agents are currently reduced to reading `rexec` process tables to infer contention.
13. **Make the worker environment a checkable contract.** Extend `[project.requirements]` to declare required executables and enforce it at preflight, so a missing tool is a `not ready` verdict before sync rather than an exit 127 mid-run. This is the change that would most reduce agent judgement load, and it is what makes `doctor`'s "ready" a claim worth trusting.
14. **Correct the stale version claims** in `README.md:24` and `docs/STATUS.md:5`, which still describe v0.2.0 as current. Stale capability facts in repository documentation are a documented, recurring source of wrong agent decisions.

## Limitations

- **Telemetry covers 17 days** (2026-08-09 to 2026-08-26), the period since fleet adoption. It is short and spans a v0.1→v0.3 transition, so per-version comparisons are not separable.
- **The telemetry corpus is not complete.** Six history files live inside `.workflow/worktrees/` and were missed by the first pass; they are included now. Worktrees deleted before this review took their telemetry with them, and that loss cannot be quantified. Every figure here is therefore a lower bound on total `rexec` usage.
- **The transcript corpus over-counts unless filtered.** Of 6,591 commands mentioning `rexec`, only 4,468 are actual invocations; the SSH alias shares the tool's name. 26% of those invocations repeat an identical command string, so distinct-work counts are lower still.
- **The `git_context` latency attribution is confounded** by repository size, as noted in Finding 1. The untimed phase is confirmed in source; its share of the unaccounted 7.4 s is not.
- **Claude Code transcripts record no exit codes.** 816 of 4,468 invocations carry no status, so transcript-derived frequencies are lower bounds resting on message-text matching.
- **Telemetry redacts command arguments**, so cost data and command text come from different streams and cannot always be joined per invocation.
- **The break-even model assumes a uniform worker speed advantage**, which is false in detail: a parallel gate may see far more than 8× while a single-threaded lint sees roughly 1×. It is offered as a shape, not a measurement.
- **No causal claim is made about downstream consequences.** Where a gate was silently unrun, this review can show the gate did not run; it cannot show what merged as a result.
- **Operator statements are eight in total.** In Claude Code transcripts `role=user` is usually a subagent brief, not the human. Nothing here infers operator sentiment beyond those eight statements.
- **Narrative counts are line matches over a de-duplicated digest**, not distinct sessions; treat them as relative magnitudes rather than exact frequencies. Where a number is drawn from telemetry instead, the text says so.
- Three questions could not be settled from the corpus: whether the non-adopting repositories `example-sandbox` and `example-org` run heavy CPU work at all; the true per-sub-kind frequency of leaked worker paths; and whether the shipped `agent-command-guard` rule reduced local heavy runs, since the corpus ends two days after it landed.

## Verification

Every quantitative claim in this document was re-derived by a separate agent working from primary sources — the raw `history.jsonl` files, the transcript trees, the Go source, and `gh` issue state — rather than from this review's intermediates. Its brief was to refute, not to confirm.

Of 23 adjudicated claims, 19 were confirmed outright, 2 were refuted, 1 was confirmed with a corrected sub-count, and 1 was left uncertain. All refutations have been applied above rather than argued with:

- **Telemetry completeness was refuted.** The original corpus missed 219 records in six worktree-local history files, because a recursive glob does not descend into dot-directories. This was the most consequential error found: it under-counted the exact population — worktree dispatch — that Findings 3 and 8 and Recommendation 11 identify as dominant. All telemetry figures were recomputed on the full 1,421-record corpus.
- **The "6,591 invocations" framing was refuted.** Roughly a third were commands that merely mention `rexec`. Counts now use the strict 4,468 basis.
- **The executive summary's "0.2% infrastructure failure" was refuted** as unsourced and an order of magnitude low; the correct figure from telemetry is 3.2%.
- Smaller corrections applied: the Debian package list is 38 entries identical in 29 of 30 repositories (not "37-38 in all"); the two non-adopters have one failure record each, not "repeated" ones; `rexec path` is used 3 times, not zero; `--remote-only` appears 17 times, not 13; the Finding 3 table had mixed a completion timestamp into a "Started" column; and the `--shell` no-syntax share is uncertain between 9% and 17%.
- The verifier also flagged the `git_context` size confound and the worktree finding's Codex concentration, both of which are now stated inline.

Claims that survived unchanged include the Finding 2 source defect — independently corroborated against six distinct vanished refs in primary transcripts — every source-code claim, the configuration census, and the issue states.

One verification gap remains: a command guard blocked the verifier's Python, so it could not independently re-extract the transcript corpus and checked Findings 4 and 8 against this review's intermediates plus targeted `grep`. Transcript-derived figures therefore carry less independent support than telemetry-derived ones.

## Reproducing this analysis

The extraction and aggregation scripts were written to `/tmp/rexec-analysis/` and are not retained in the repository. The method is reproducible from this description: pair `rexec` invocations with tool results across both transcript formats, and aggregate `.rexec/history.jsonl` across the fleet. Note that `find` on this workstation is `bfs`, which mis-parses the leading-dash directory names under `~/.claude/projects`; use `glob` instead.
