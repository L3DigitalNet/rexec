# Bug 011 — bare `exec N>file`/`exec N<file` kills dash uncatchably

## Symptom

Several production shell sites opened a retained file descriptor (a lock, lease, or stamp file) with a bare `exec N>"$f"` or `exec N<"$f"` redirection guarded by a following `|| exit N`.

Under a failure (e.g. a missing directory, a permission error, or a symlinked target refused mid-open) the `|| exit N` clause never ran.

The shell exited immediately with no classification, no diagnostic, and the intended `lock_error`/`exit 6`-style contract never fired.

Diagnostics leaked raw shell error text to stderr instead.

Found by iterative adversarial Codex re-review during the FR-031 (#17) implementation: each round swept the tree for stragglers and found the same class at a new site, across four rounds, until a sweep came back empty.

## Cause

`exec` is a POSIX **special builtin** (POSIX XCU §2.14).

A redirection failure on a special builtin is required to terminate a non-interactive shell — this applies to `dash`, the shell backing the worker's `/bin/sh` — and the termination happens before the shell would evaluate any subsequent `||` list.

That makes `exec N>"$f" || exit N` unsound: the `||` operand is dead code for exactly the failure it exists to catch.

This is a general POSIX-shell defect class, not specific to any one lock or lease site; it recurred at every production site that opened a retained descriptor with bare `exec`.

## Fix

Applied at seven production sites across the FR-029/FR-031 work (converge lock, run/reclaim/exclusion lease opens, exclusion object probe, workspaces-root probe, stamp lease probe):

```sh
if ! { command exec 9>"$f"; } 2>/dev/null; then
    <classify and report the failure>
fi
```

- `command exec` strips the special-builtin fatality from `exec` for this invocation.
  - A redirection failure becomes an ordinary non-zero status instead of an uncatchable shell exit.
- The brace group `{ ...; }` (not a subshell `( ... )`) keeps the opened descriptor bound in the _current_ shell.
  - A retained lock/lease/stamp descriptor requires this — a subshell would close it on exit.
- Redirecting stderr on the group suppresses the leaked raw diagnostic; the `if` branch supplies the intended classified message instead.

Commits: `rev-246` (worker converge lock, last straggler, round-4 confirmation), `rev-286` (run/reclaim/exclusion lease opens), `rev-315` (exclusion object probe, bounded with `timeout`), `rev-338` (reclaim workspaces-root probe), `rev-128` (exclusion object probe), `rev-326` (stamp lease probe).

## Lesson

A bare `exec N>file`/`exec N<file` redirection failure is uncatchable in POSIX shells that honor the special-builtin termination rule (dash included) — `|| exit N` after it is dead code, not a safety net.

Any retained-descriptor open (lock, lease, exclusion object, stamp) written in shell must use `if ! { command exec N>"$f"; } 2>/dev/null; then <classify>; fi` from the start.

Adversarial review found this by sweeping repeatedly until a round found nothing — a single review pass is not sufficient to find every site of a defect class that recurs by copy-paste.</content>
