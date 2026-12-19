package main

import (
	"fmt"
	"io"
	"strings"

	"github.com/L3DigitalNet/rexec/internal/config"
	"github.com/L3DigitalNet/rexec/internal/sync"
)

// The help text is the product's only documentation once the binary has been
// copied onto a PATH somewhere else: a user with no repository, no README and no
// network must be able to configure and drive every feature from `rexec --help`
// and `rexec help <topic>` alone. Anything added to the CLI belongs here in the
// same change; TestHelpMentionsEveryFlag enforces that for flags.
//
// The exit-code table, the core tool inventory, the SSH bounds and the
// exclusion list are generated from the constants the program itself applies,
// so help cannot drift into describing behaviour the binary does not have.
//
// This surface describes the v0.2 hard cut only. There is no local execution
// path, no fallback, no user-level configuration and no `.rexecignore`, so no
// page here may show one: help that still advertised a removed surface would
// send a reader to a command line the parser now rejects (SPEC-IUFN §17.1,
// §18.7).
//
// Help output carries no markup: it is read in a terminal, so command names are
// written plainly rather than quoted or backticked. Lines stay within 100
// columns so that no default terminal wraps them.

// exitCodeRow is one line of the EXIT CODES table.
type exitCodeRow struct {
	code int
	desc string
}

// exitCodeRows documents every status rexec produces on its own behalf. The
// numbers come from the target status constants statusForReason maps reasons
// onto, never from literals typed into prose.
var exitCodeRows = []exitCodeRow{
	{statusUsage, "usage: the command line could not be interpreted"},
	{statusCheckDrift, "rexec setup --check found drift; the worker was not changed"},
	{statusWorkerUnavailable, "the worker was unreachable or incompatible before the command started"},
	{statusClientOrCancelled, "client, configuration, lock or pre-command control failure, or cancellation"},
	{statusSyncFailure, "synchronization failed; the command was not started"},
	{statusCompletionUnknown, "the transport failed after the command may have started; completion unknown"},
	{statusPullOnly, "the command succeeded but --pull retrieval failed"},
	{statusSetupUnsatisfied, "declared tools, project requirements or required executables are still missing"},
}

// exitCodeTable renders the table shared by the overview and the exit-codes
// topic.
func exitCodeTable() string {
	var b strings.Builder
	b.WriteString("  0        the command succeeded on the worker\n")
	b.WriteString("  N        any status not listed below is your command's own, unchanged\n")
	for _, row := range exitCodeRows {
		fmt.Fprintf(&b, "  %-8d %s\n", row.code, row.desc)
	}
	return b.String()
}

// helpTopic is one `rexec help <name>` deep dive.
type helpTopic struct {
	name    string
	summary string
	body    string
}

// helpTopics is the ordered topic index. Order is presentation order, not
// alphabetical: configuration comes first because it is what a fresh install
// needs first, and migrate sits beside it because a v0.1 repository cannot run
// at all until it is migrated.
var helpTopics = []helpTopic{
	{"config", "complete annotated reference for the one configuration file", topicConfig()},
	{"tools", "the exact [tools] grammar, core names and qualified backends", topicTools()},
	{"migrate", "moving a v0.1 repository onto schema 1, and rolling back", topicMigrate},
	{"exclusions", "which paths are withheld from the worker, in the order applied", topicExclusions()},
	{"git-context", "the opt-in disposable Git context on the worker, and what it proves", topicGitContext},
	{"parallel", "REXEC_JOBS, automatic parallelism and its precedence rules", topicParallel},
	{"caches", "worker-reported layout and the [env] placeholders", topicCaches},
	{"logging", "the repository-local execution log under .rexec/", topicLogging},
	{"exit-codes", "every exit status rexec can produce", topicExitCodes()},
}

// lookupTopic finds a topic by exact name.
func lookupTopic(name string) (helpTopic, bool) {
	for _, t := range helpTopics {
		if t.name == name {
			return t, true
		}
	}
	return helpTopic{}, false
}

// topicNames lists the topic names in index order, for error messages.
func topicNames() []string {
	names := make([]string, 0, len(helpTopics))
	for _, t := range helpTopics {
		names = append(names, t.name)
	}
	return names
}

// topicIndex renders the TOPICS section.
func topicIndex() string {
	var b strings.Builder
	for _, t := range helpTopics {
		fmt.Fprintf(&b, "  %-11s %s\n", t.name, t.summary)
	}
	return b.String()
}

// printHelp writes the overview to w.
func printHelp(w io.Writer) {
	_, _ = fmt.Fprint(w, overviewHelp())
}

// printTopic writes one deep dive to w.
func printTopic(w io.Writer, t helpTopic) {
	_, _ = fmt.Fprint(w, t.body)
}

// printSubcommandHelp writes one subcommand's own help to w, falling back to the
// overview for a name parse would already have rejected.
func printSubcommandHelp(w io.Writer, sub string) {
	text, ok := subcommandHelp[sub]
	if !ok {
		printHelp(w)
		return
	}
	_, _ = fmt.Fprint(w, text)
}

// overviewHelp renders `rexec --help`.
func overviewHelp() string {
	return fmt.Sprintf(`NAME
  rexec - run a repository's own commands on a remote worker host, in an exact declared
  tool environment.

SYNOPSIS
  rexec [options] -- <command> [args...]
  rexec [options] --shell '<expression>'
  rexec <subcommand> [options]
  rexec help [topic]

DESCRIPTION
  rexec finds the git repository containing the current directory, validates the one
  configuration file at its git root, validates that the worker is the baseline this
  release was built against, converges the complete tool environment that file declares,
  mirrors the working tree with rsync, and runs the given command there over ssh from the
  worker directory matching the one you are in. Output streams back live and rexec exits
  with the command's own status.

  Every command runs on the worker. There is no local execution path and no fallback: if
  anything before the command start fails, the invocation fails with a classified status
  and your command provably never ran anywhere. Once the command may have started, rexec
  never retries it, because the worker may already have had side effects. To run something
  locally, run it directly; rexec is not in that path at all.

  The local checkout stays authoritative. Synchronization is one-way, .git is never
  transferred, and local deletions are mirrored except at exact worker-owned paths named
  by [sync].preserve. Nothing is copied back except the paths you name with
  --pull — which always refuses .git, so nothing can overwrite your local history. Unless
  [sync].git_context is enabled the mirror carries no git metadata, so a
  command that reads history, branches or the index fails on the worker and you should
  run git locally instead; see rexec help git-context.

  Only one rexec invocation may use a workspace at a time; a second one waits, or fails
  immediately with --no-wait.

SUBCOMMANDS
  setup [--check|--upgrade]
        Converge the worker to the declared Debian packages and the declared exact tools.
        --check reports drift and changes nothing; --upgrade also upgrades the declared
        packages. This is the only command permitted to install a system package, and apt
        on Debian is the only package manager it drives; running commands works on any
        POSIX worker that satisfies the baseline.
  doctor
        Run the environment checklist, printing [ok]/[warn]/[fail]/[skip] lines and ending
        in "ready". A [warn] line is advisory and does not change the verdict or the exit
        status. It reports a surviving user-level v0.1 file as present but inactive.
  preview
        List paths eligible for sync and the configured SSH destination locally.
  sync [--no-wait]
        Converge the declared tools and synchronize the workspace without running a
        command.
  path
        Print this workspace's mirror path on the worker. The path is reported by the
        worker, so this contacts it.
  clean [--cache|--all] [--no-wait]
        Remove the synchronized mirror. --cache removes the workspace's other state
        beside the mirror and its compact command-scratch namespace; --all removes both
        of those and the mirror. Shared tools, receipts and the shared cache are never
        removed. Every path is printed before removal, and declared project requirements
        a removal destroys are named with their remedy first.
  reclaim [--older-than D] [--dry-run] [--yes]
        Report every workspace on the worker that has been idle longer than D (default
        14d, minimum 1h) with its size and idle age, then remove them after confirmation.
        --dry-run reports and removes nothing; --yes skips the prompt, and is required
        when standard input is not a terminal. This repository's own workspace is listed
        but never removed. Shared tools, receipts, caches and install residue are outside
        its reach.
  config init [--force] | config show
        init writes the annotated schema-1 <repository-root>/.rexec.toml; show prints the
        effective configuration, naming each value's source.
  help [topic]
        Print this overview, or a deep dive on one topic; see TOPICS.
  version
        Print the rexec version and exit; identical to the --version flag.
  status
        Print the workspace identity, lock path, current lock holder (or free), and
        the worker mirror path; read-only, exit 0.
  routing
        Print the repository's declared [routing] classification of remote and local
        commands; descriptive only, exit 0.
  history [--last N] [--json]
        Print the newest N records from .rexec/history.jsonl, newest first; --json
        emits the records as JSON lines; read-only, exit 0.

OPTIONS
  --jobs N            Worker job count (N >= 1). Beats detection and [execution] jobs.
  --no-auto-parallel  Export REXEC_JOBS but never rewrite the command's argv.
  --env NAME=value    Add one environment entry to the remote command. Repeatable.
  --shell 'expr'      Run expr through the worker's shell instead of an argv. Not
                      combinable with the -- form.
  --pull path         Copy a worker path back after the command completes. Repeatable;
                      relative to the repository root; .. is rejected. See TRANSPORT.
  --no-wait           Fail immediately when another rexec invocation holds this
                      workspace, instead of waiting for it. Valid for run, sync and clean.
  -v, -vv             Diagnostics on stderr at info and debug level. Run and sync also
                      show phase progress; it is never mixed into command output.
  --version           Print the rexec version and exit.
  -h, --help          Print help and exit. Also valid after a subcommand.

  Options must appear before --; everything after it belongs to your command.

  With -v or -vv, run and sync write newline-delimited phase records to stderr: beginning,
  end, and at most one coalesced snapshot every five seconds. Snapshots use fixed phase,
  pass and elapsed fields. Transfer snapshots add pass-local processed_bytes and
  since_progress; they never provide a percentage, ETA, wire-byte count or overall total.
  An unchanged counter means only that no new rsync transfer progress was observed. The
  command-execution-starting boundary is an attempt, not confirmation that your command
  started; timer progress is silent while the wrapped command runs. An unsupported rsync
  capability probe leaves synchronization running with explicit phase-only progress.

  The v0.1 options --local, --remote-only and the fallback switches are removed. Each is
  rejected by name with the reason, rather than reported as an unknown flag.

CONFIGURATION
  repository config  <repository-root>/.rexec.toml, a regular file at the git root
  execution log      <repository-root>/.rexec/ (history.jsonl, diagnostics.log)
  precedence         compiled defaults < that one file < command line

  That file plus the compiled defaults are the whole of effective configuration. There is
  no user-level file, no parent-directory lookup, no environment override and no
  .rexecignore; a surviving .rexecignore fails loading with migration guidance instead of
  being read. Unknown keys fail loading, and a v0.1 key is rejected with the schema-1 key
  that replaced it.

  rexec config init writes a starter with no package requests and common exclusions.
  rexec config show prints the effective values, each labelled file or default.
  rexec help config prints the same complete reference without writing anything.

PARALLELISM
  rexec asks the worker for its effective logical CPU count and exports it to your command
  as REXEC_JOBS. By default it also rewrites recognized commands to use it: make, gmake
  and ninja (-j), cmake --build (--parallel), and pytest (-n), the last only when
  pytest-xdist can be imported in the worker environment the command would use. A
  concurrency option you supplied yourself is always kept as written; cargo and go are
  never rewritten. See rexec help parallel.

TRANSPORT
  Run and sync open one ssh multiplexing master per invocation and send every worker
  session through it, rsync's remote shell included, so an invocation pays one ssh
  handshake instead of one per step. The master belongs to that invocation alone and is
  stopped when it ends, including on Ctrl-C and SIGTERM. If rexec is killed with SIGKILL,
  the Linux parent-death signal stops the master too.

  The master's control socket lives in a private 0700 directory named
  rexec-mux-<pid>-<random> under $XDG_RUNTIME_DIR, else /tmp; $TMPDIR is never used. A
  killed client can leave that inert directory behind, and the next run or sync removes it.

  rexec places ControlMaster, ControlPath and ControlPersist on the command line, so for
  run and sync they override any connection-sharing setting in your ~/.ssh/config. There
  is no opt-out key and no direct fallback: a session that cannot reach the master fails
  instead of opening a connection of its own. Before the workspace is held, a dead master
  is replaced; once it is held, losing the master is transport loss, classified by phase
  like any other, and the diagnostic says the multiplexing master exited. The worker's
  sshd must allow at least three sessions per connection; the OpenSSH default MaxSessions
  of 10 is enough.

  --pull resolves every requested path in one round trip and sends all direct paths in
  one shared rsync. A path reached through a symlink, a duplicate, and a request that is a
  prefix of another go one at a time. If the shared transfer fails, each of its paths is
  retried once, so a failure is still reported against its own path.

  setup, doctor, clean, reclaim and the other management commands keep one direct
  connection per step.

  What remains: one ssh handshake per invocation, one round trip for each remaining step,
  one rsync startup for the shared pull plus one for each aliased path, the git context's
  sequential guard and transfer sessions (each still one round trip), and the
  worker-side work itself (file transfer, tool convergence and your command). The git
  context is the largest remaining phase. Durations depend on the round-trip time to the
  worker and are not guaranteed; the measured medians are in
  docs/evidence/issue-25-transport/receipts.md.

EXIT CODES
%s
PREREQUISITES
  * An ssh alias for the worker in ~/.ssh/config. rexec never duplicates hostname, user,
    port or key settings; it passes one validated destination operand to ssh. For run and
    sync it overrides your connection-sharing settings; see TRANSPORT.
  * Noninteractive key-based authentication: rexec connects with BatchMode=yes and will
    not answer a password prompt.
  * rsync and a POSIX shell on both machines, and git locally. Enabling [sync].git_context
    additionally requires git on the worker; the managed worker baseline guarantees it.
  * A worker running the baseline this release was built against, with the pinned mise
    release %s. An older or newer worker is refused before anything is changed.
  * rexec doctor checks all of the above and reports exactly what is missing.

TOPICS
%s
  Run: rexec help <topic>
`, exitCodeTable(), config.MiseVersion, topicIndex())
}

// subcommandHelp holds the per-subcommand help printed by `rexec <sub> --help`.
// Each entry repeats its own usage line and flags so that it stands alone.
var subcommandHelp = map[string]string{
	"setup":   helpSetup(),
	"doctor":  helpDoctor,
	"preview": helpPreview,
	"sync":    helpSync,
	"path":    helpPath,
	"clean":   helpClean,
	"reclaim": helpReclaim,
	"config":  helpConfig,
	"help":    helpHelp(),
	"version": helpVersion,
	"status":  helpStatus,
	"routing": helpRouting,
	"history": helpHistory,
}

func helpSetup() string {
	return fmt.Sprintf(`usage: rexec setup [--check | --upgrade] [-v|-vv]

Converge the worker to what this repository declares: the Debian packages under
[provision.debian] and the exact tools under [tools]. It is the only rexec command
permitted to install a system package.

[provision.debian].packages replaces the compiled baseline, including with an empty list.
additional_packages extends that list, or the baseline when packages is omitted. A
nonempty additional_packages list requires a Debian worker; setup and --check fail on
another worker family rather than reporting the explicit requirement as converged.

  --check     Report the plan and exit without changing the worker. Exits %d when the
              worker has drifted from the declaration, 0 when it is already converged.
  --upgrade   Also upgrade the declared packages, not just install the missing ones.
  -v, -vv     Diagnostics on stderr at info and debug level.

Setup keeps one direct ssh connection per step; only run and sync share a multiplexing
master (see rexec --help, TRANSPORT).

Packages are installed with non-interactive apt as separate argument values, never through
a shell. Doing so runs sudo on the worker and may prompt for a password on your terminal;
--check never mutates and therefore never prompts. Debian is the supported worker family:
no other package manager is driven, and upgrading mise, the baseline commands or the
container itself is an operator procedure rather than a rexec one.

Declared tools are converged, not merely probed. Each exact identity is installed once
into the worker's shared immutable store under a worker-wide lock, validated, and
published with a receipt. A receipt is usable only while its self-contained contribution
is still healthy inside that immutable identity; a broken contribution is reported as
drift rather than activated. --check reports that drift without mutation, while ordinary
setup repairs it under the same lock. Declared project requirements are probed only:
setup never applies a remedy. Any declared project requirement absent on the worker is
drift: --check reports it and exits %d without mutating, the same as a missing package or
tool. If packages converge but a declared tool cannot be resolved, or a declared project
requirement is still missing, setup exits %d and names it.

Setup is also the only mode that reclaims proven-orphan install residue, and it refuses to
mutate the shared store when the worker reports less than the required free space.

Declare the baseline with rexec config init, and read it with rexec help config.
`, statusCheckDrift, statusCheckDrift, statusSetupUnsatisfied)
}

const helpDoctor = `usage: rexec doctor [-v|-vv]

Run the environment checklist and print one [ok], [warn], [fail] or [skip] line per check:
local git, rsync and ssh; the root configuration; connectivity and noninteractive
authentication to the worker; worker-compatibility-v2, worker-baseline-v2,
client-protocol-v2, store-v2 and worker-layout-v2; its mise release and platform; the
worker roots it reports, including a disk-backed, non-symlink compact scratch root;
storage categories and free space; declared tools; the executables [project] requires;
the effective Debian package list; declared project requirements; and whether the mirror
carries git metadata, which it does only when [sync] git_context is enabled. Doctor keeps one
direct ssh connection per step rather than a multiplexing master (see rexec --help,
TRANSPORT).

  -v, -vv     Diagnostics on stderr at info and debug level.

The report ends in "ready" and exit 0, or "not ready" and a non-zero exit. A [warn] line
is advisory capacity guidance — low free space or workspaces holding a large share of the
worker volume — and leaves both the verdict and the exit status alone. Doctor repairs
damaged existing declared tools after baseline validation. A failed ssh or baseline check
skips the checks that depend on it rather than reporting each as a separate failure.

Each name in [project] executables is resolved with "command -v" on the worker, under the
same PATH a command would run with. rexec never installs one: the list states what the
worker must already provide, so a missing name is reported with the places that could
provide it. That check is what turns a mid-run exit 127 into a "not ready" verdict.

A declared tool is [ok] only when its receipt and self-contained contribution are both
healthy. Doctor reports repair attempts for rejected existing identities, repairs them
under the worker-wide lock, and checks fresh health afterwards. Failed repair makes the
report "not ready". Missing tools remain absent; use rexec setup to install them.
Doctor does not install or upgrade Debian packages, or reclaim unrelated residue.

When [provision.debian] packages is left at the compiled worker baseline and the worker is
not Debian, the package check is skipped rather than failed: the baseline is rexec's own
expectation, not a declaration the repository made. A declared packages list or a
nonempty additional_packages list on a non-Debian worker stays a failure.

A v0.1 user-level configuration file that is still on disk is reported as present but
inactive: none of its values is read. Delete it when you are satisfied nothing needs it.

A failed reachability check appends a "-- tailnet: ..." clause when tailscale is present,
naming which of six states tailscale status found for the configured host: peer offline,
peer online but its handshake is stale, a handshake dated in the future, the peer reachable
so ssh itself is the suspect, the host not a tailnet peer, or the probe unavailable. It is
local, read-only, and can only add detail to an unchanged [fail] line.
`

const helpPreview = `usage: rexec preview [-v|-vv]

List the SSH alias, Git context setting and eligible paths relative to the Git
root. Uses local rsync in dry-run mode against an empty temporary directory.
No SSH connection, worker changes or run record. Set TMPDIR outside the checkout.

  -v, -vv     Diagnostics on stderr at info and debug level.

Git-ignored files can transfer. Review [sync].exclude before sending anything.
Git context transfers history separately. Exclusions cannot filter that history.
The list cannot predict remote changes or deletions. Old excluded copies may
remain on the worker. Save needed outputs before removing the mirror with rexec clean.
`

const helpSync = `usage: rexec sync [--no-wait] [-v|-vv]

Converge the declared tool environment and synchronize the repository to the worker
without running a command. Useful for prewarming a large repository or a cold tool
install, measuring synchronization cost, or debugging exclude rules. The workspace lock is
held for the transfer, exactly as it is during a run.

Like a run, sync opens one ssh multiplexing master for the invocation and sends every
worker session through it, overriding any connection-sharing setting in your ssh
configuration. The master's control socket is in a private rexec-mux-<pid>-<random>
directory under $XDG_RUNTIME_DIR, else /tmp, removed when sync ends. There is no opt-out
and no direct fallback. The remaining cost, one handshake plus a round trip per step, is
measured in docs/evidence/issue-25-transport/receipts.md and is not a guaranteed
duration. See rexec --help, TRANSPORT.

  --no-wait   Fail immediately when another rexec invocation holds this workspace.
  -v, -vv     Diagnostics on stderr at info and debug level.

Prints the mirror path on the worker and the number of rsync passes it took to reach a
quiescent tree. With -v or -vv, stderr records each phase's beginning and end and no more
than one coalesced snapshot every five seconds. A transfer snapshot has fixed phase, pass,
elapsed, processed_bytes and since_progress fields. processed_bytes is cumulative processed
or reconstructed rsync bytes for that pass, never a percentage, ETA, wire-byte count or
whole-invocation total. A counter that does not change only says that rsync reported no new
transfer progress; scanning and checksumming can continue. If the local rsync rejects the
capability probe, sync continues normally with an explicit phase-only notice and no counters.

Progress is stderr-only, works with logging disabled, adds no filenames, command arguments
or environment values, and is not diagnostic history by default. A progress-sink error stops
progress without changing the command's status. Exact paths in the ordered [sync].preserve
list are hidden from upload and protected from receiver deletion, so worker-generated state
remains even when absent locally; ordinary [sync].exclude patterns remain perishable. With
[sync].git_context enabled, sync also materializes and proves the Git context, exiting 22 if
the proof fails, so a later rexec run pays no extra cost for it.
`

const helpPath = `usage: rexec path [-v|-vv]

Print this workspace's mirror path on the worker.

  -v, -vv     Diagnostics on stderr at info and debug level; -v also reports the workspace
              id, the workspace directory and the worker's shared cache root.

The path is not derived locally. Worker directories are owned and reported by the worker,
and schema 1 has no key that could declare one, so this command validates the worker and
asks it. It creates nothing and changes nothing.
`

const helpClean = `usage: rexec clean [--cache | --all [--json]] [--no-wait] [-v|-vv]

Remove this workspace's state on the worker. With no flag it removes the synchronized
mirror, which the next run or rexec sync recreates from the local tree.

  --cache     Remove the workspace's state beside the mirror, such as a project
              environment, and its matching compact command-scratch namespace.
  --all       Remove the mirror, that workspace state and its compact scratch namespace.
  --json      With --all, emit one rexec-clean-v1 JSON object on success: schema, host,
              full workspace identity, and outcome removed, absent, or retained.
              Retained includes reason in_use. Failure emits no success object.
  --no-wait   Fail immediately when another rexec invocation holds this workspace.
  -v, -vv     Diagnostics on stderr at info and debug level.

In human mode, every path is printed before it is removed, and each is checked to lie inside the
workspaces root the worker reported before any removal command is built. The shared tool
store, its receipts and the shared download cache are outside that root and are never
removed by any variant: they are shared state that other workspaces rely on.

Removing workspace state discards project dependencies and build state, such as a project
environment placed there through [env], so the next run is slower but no less correct. A
declared [project.requirements] path that a removal would destroy is named first, with the
remedy that recreates it. The remedy is printed and never executed.

Plain clean removes every [sync].preserve path because those paths live inside the mirror;
--cache retains the mirror and therefore retains them. --all removes both the mirror and
its matching scratch namespace. A scratch ownership mismatch is refused rather than
deleting a namespace that a truncated token collision may belong to.

Clean keeps one direct ssh connection per step; only run and sync share a multiplexing
master (see rexec --help, TRANSPORT).

With --all, a workspace held by a live invocation is not removed: it is reported as in use
on the worker and was kept, retry when that run has finished, and the command still exits 0,
because a removal declined for that reason is not a failure.
`

const helpReclaim = `usage: rexec reclaim [--workspace NAME ...] [--older-than D] [--dry-run] [--yes] [-v|-vv]

Remove workspaces on the worker that no local checkout is using any more. A workspace
outlives the branch, worktree or checkout that created it, and rexec clean cannot reach
one whose repository root is gone, so without this command they accumulate until the
worker's volume fills.

  --older-than D  Idle threshold: a Go duration, or days with a d suffix. Default 14d,
                  minimum 1h.
  --workspace NAME  Consider only this exact workspace identity. Repeat to select more.
                    A name missing from a readable listing is reported absent. Unreadable
                    listings cannot establish absence. The age and custody guards apply.
  --dry-run       Print the candidates and the totals, then exit without removing.
  --yes           Remove without prompting. Required when standard input is not a
                  terminal; without it a non-interactive invocation refuses with exit 2.
  -v, -vv         Diagnostics on stderr at info and debug level.

Every candidate is printed before anything is removed, one row per workspace with its
idle age, size and the signal that dated it. The signal is stamp when the workspace
carries the last-used marker every run and sync refreshes, and subtree when it does not
and the age came from the newest file anywhere below it. The workspace directory's own
timestamp is never used: it does not change when synchronization writes deeper in the
tree, so trusting it would delete mirrors that are in active use. A workspace the worker
could not date or size at all is reported as skipped, never as a candidate, and so is any
directory under the workspaces root whose name is not a workspace identity. A row for a
workspace carrying no exclusion object carries a parenthetical note beside its name saying
the pre-v0.6.0 stamp and age rules alone decide it.

Idle age must be strictly longer than the threshold; a workspace idle for exactly the
threshold is kept. Immediately before removing a workspace the worker rechecks it: one
held by a run in progress is reported as in use and kept, and one used again since the
listing is reported and kept. Both are the recheck working as intended, so they are
printed and the command still exits 0. A removal the worker attempted and could not
complete is different: it is named with its reason, and reclaim then exits 20, the same
status clean uses when a removal fails, so a partial reclamation is never reported as
success.

This repository's own workspace is listed like any other but is never removed, because
this invocation is using it. The shared tool store, its receipts, the shared download
cache and the install-residue root are never touched. Reclaim also removes the compact
scratch namespace paired with a reclaimed workspace, but only when its full-identity
owner marker agrees; a token collision is refused without removing either workspace.

Synchronization is now covered by the FR-031 exclusion object rather than by the lease
alone: from before synchronization begins through execution and any --pull, a current
client holds a shared lock on the workspace's exclusion object, and reclaim must acquire
that same object exclusively -- and re-check eligibility under the hold -- before it can
rename or delete the workspace, so a still-synchronizing workspace is kept regardless of
how slow that phase is. That closure holds only while every client touching the
workspace implements FR-031: a released pre-v0.6.0 client neither takes nor is blocked
by the exclusion lock, so a workspace it shares keeps exactly the lease-only exposure
below until every caller of that repository is upgraded -- that is the status quo, not a
regression, and it imposes no install ordering. A workspace with no exclusion object at
all is governed by the lease-only rules below until the first current-client invocation
creates one.

Reclaim keeps one direct ssh connection per step; only run and sync share a multiplexing
master (see rexec --help, TRANSPORT).

Two limitations the exclusion object does not close:

  * The lease is a lock on the last-used file itself. A remote command that unlinks and
    recreates that file defeats its own lease. The worker runs caller-authoritative code,
    and this is not a boundary reclaim defends -- and neither is an equivalent unlink or
    replacement of the exclusion object itself.
  * The workspace lock is local to the workstation that holds a checkout, so the worker
    cannot prove another machine is idle. The idle threshold is the safety property; keep
    it comfortably longer than the longest break you take from a branch.
`

const helpConfig = `usage: rexec config init [--force]
       rexec config show

init writes an annotated schema-1 starter for this repository. It explicitly requests
no Debian packages and excludes common sensitive files. Review it with rexec preview.
Omitting packages still selects the compiled Debian baseline.
show prints the effective configuration instead, one key per line, each labelled with the
source it came from: file or default.

  --force     Replace an existing regular file. Symbolic-link targets are always
              refused; without this flag any existing file is left untouched.
  -v, -vv     Diagnostics on stderr at info and debug level.

The target is always <repository-root>/.rexec.toml at the discovered git root, so the
current directory must be inside a git repository. There is no user-level file to write
and no repository-versus-user distinction to make.

Neither action contacts the worker. rexec help config prints the same reference as init
without writing a file, and rexec help migrate explains moving a v0.1 configuration onto
schema 1.
`

// helpVersion documents `rexec version --help`. It has no flags of its own
// beyond the global -v/-vv, so it stays a plain const like helpDoctor and
// helpPath rather than a Sprintf-built page.
const helpVersion = `usage: rexec version

Print the rexec version and exit; a subcommand alias of the --version flag, for a caller
that reaches for a subcommand instead of a flag. Output and exit status are identical
either way.

  -v, -vv     Accepted everywhere for consistency; version itself logs nothing.
`

// helpStatus documents `rexec status --help`. Like helpDoctor and helpPath it
// has no flags of its own, so it stays a plain const.
const helpStatus = `usage: rexec status

Report who holds this repository's workspace, one field per line in a fixed order:

  workspace <id>
  lock <path>
  holder free
  holder <invocation> pid <pid> since <time> <subcommand> <argv>

Only one of the two holder forms is printed. Attribution is best effort: an
invocation is named only when the lock is genuinely held, the recorded process is
still alive, and the record does not change while it is being read. Anything else --
a record left behind by a crashed invocation, a holder that published none, or one
run handing the lock to the next mid-read -- reports the lock as held by an
unidentified invocation, or as free when the lock itself is free. The argv shown is
the redacted form the history file records, never the literal command line.

  -v, -vv     Diagnostics on stderr at info and debug level.

Strictly local and read-only: it contacts no worker, starts no ssh, and writes
nothing, so it answers while the worker is down. It never waits for the lock either,
so it answers while the workspace is busy -- which is when it is worth asking. Use
rexec path for the worker's mirror path. Only a repository or configuration error
fails.
`

// helpRouting documents `rexec routing --help`.
const helpRouting = `usage: rexec routing

Print the repository's declared [routing] rules: which commands its own
configuration says belong on the worker, and which must stay local, each with
the recorded reason, for example:

  remote
    make go-check    run the Go checks on the worker to free local CPU
  local
    git ...          mutates authoritative Git state

Prints "no routing declared" when neither table has an entry.

  -v, -vv     Diagnostics on stderr at info and debug level.

Greppable and descriptive only: rexec matches nothing against a requested
command and enforces no rule from this table. Always exits 0; a configuration
load error is the only way to fail, and that follows the same path as
config show.
`

// helpHistory documents `rexec history --help`.
const helpHistory = `usage: rexec history [--last N] [--json]

Print the newest N records from .rexec/history.jsonl, newest first.

  --last N    Number of newest records to print; must be greater than 0 (default 20).
  --json      Emit the records as JSON lines instead of the default rendering.
  -v, -vv     Diagnostics on stderr at info and debug level.

The default rendering is one aligned row per record, under a header naming each column
after the record field it shows: started_at (your local time zone), invocation_id, mode,
exit_code, failure_kind ("-" when the invocation completed normally), duration_ms, sync_ms,
lock_wait_ms and exec_ms. Correlate a row with diagnostics.log by its invocation_id, and
read rexec help logging for the full record.

--json copies each selected record out verbatim, one JSON line per record, byte-identical
to the line history.jsonl stores — including any field a different rexec version wrote.
It prints nothing at all when there is no history, so a consumer parsing stdout never
meets a prose line; the default rendering says "no history recorded" instead.

Records continue into the rotated history.jsonl.1 when the current generation holds fewer
than N. Read-only and strictly local: it contacts no worker, takes no workspace lock, and
writes nothing, so it answers while a run holds the lock. It exits 0 whenever the log is
readable, including when there is none; a log that exists but cannot be read is a control
failure and exits with that status (see rexec help exit-codes).
`

func helpHelp() string {
	return `usage: rexec help [topic]

Print the rexec overview, or a deep dive on one topic. rexec --help and rexec -h print the
same overview, and rexec <subcommand> --help prints that subcommand's own help.

  -v, -vv     Accepted everywhere for consistency; help itself logs nothing.

topics:
` + topicIndex()
}

func topicConfig() string {
	d := config.RootDefaults()
	return fmt.Sprintf(`CONFIGURATION REFERENCE

rexec reads exactly one configuration file:

  <repository-root>/.rexec.toml    a regular file at the git root, committed with the code

Effective configuration is that file overlaid on the compiled defaults, and nothing else.
No user-level file, parent directory, environment variable or .rexecignore contributes a
value. The file is required: an invocation with no root configuration fails before any ssh
process exists. Write one with:

  rexec config init

Read the effective result, with each value labelled file or default, with:

  rexec config show

COMPILED DEFAULTS

  ssh.batch_mode                    %t     must stay true; false is rejected
  ssh.connect_timeout_seconds       %-6d range %d-%d
  ssh.server_alive_interval_seconds %-6d range %d-%d
  ssh.server_alive_count_max        %-6d range %d-%d
  sync.max_passes                   %-6d at least 1
  sync.lock_wait                    %t
  sync.git_context                  %-6t opt-in; see rexec help git-context
  sync.preserve                     []     ordered exact worker-owned paths; see exclusions
  execution.auto_parallel           %t
  execution.jobs                    %-6d 0 detects the worker's effective CPU count
  logging.enabled                   %t
  logging.history_max_bytes         %d
  remote.host                       %-6s the OpenSSH alias; declare a different one explicitly
  provision.debian.packages         the worker baseline (%d packages); a declared list replaces it
  provision.debian.additional_packages  [] extends the baseline or declared replacement

schema has no default: it is the one required declaration. Zero and negative values mean
"disabled" to OpenSSH, which is why the ranges above start at 1 rather than treating 0 as
"unset".

The [ssh] options apply to the one multiplexing master that run and sync open, and to
the direct connections of the management commands. For run and sync, rexec's own
ControlMaster, ControlPath and ControlPersist options override any connection-sharing
setting in ~/.ssh/config; there is no key to turn multiplexing off. See rexec --help,
TRANSPORT, and docs/evidence/issue-25-transport/receipts.md for what it costs and saves.

----------------------------------------------------------------------------------------
ROOT CONFIG: <repository-root>/.rexec.toml
----------------------------------------------------------------------------------------

%s
[routing] is printed verbatim above, in the template's own comment: it is descriptive
only, printed by rexec routing, and enforces nothing. See rexec routing --help.

Related topics: rexec help tools for the [tools] grammar, rexec help exclusions for
[sync].preserve and [sync].exclude, rexec help git-context for [sync].git_context, rexec
help caches for the [env] placeholders, rexec help parallel for [execution], rexec help
migrate for moving a v0.1 configuration here.
`,
		d.SSH.BatchMode,
		d.SSH.ConnectTimeoutSeconds, config.MinConnectTimeoutSeconds, config.MaxConnectTimeoutSeconds,
		d.SSH.ServerAliveIntervalSeconds, config.MinServerAliveIntervalSeconds, config.MaxServerAliveIntervalSeconds,
		d.SSH.ServerAliveCountMax, config.MinServerAliveCountMax, config.MaxServerAliveCountMax,
		d.Sync.MaxPasses, d.Sync.LockWait, d.Sync.GitContext,
		d.Execution.AutoParallel, d.Execution.Jobs,
		d.Logging.Enabled, d.Logging.HistoryMaxBytes,
		d.Remote.Host, len(config.DefaultDebianPackages),
		rootConfigTemplate)
}

// qualifiedBackendNames lists the backend prefixes a [tools] key may carry, in
// the order the topic presents them.
//
// The names are the exported configuration constants rather than literals, so a
// backend that is renamed cannot leave a stale name in help. core is absent by
// contract: it is a canonical identity, never a key a repository may spell.
var qualifiedBackendNames = []string{
	config.BackendAqua,
	config.BackendGitHub,
	config.BackendCargo,
	config.BackendNPM,
	config.BackendPipx,
	config.BackendGo,
	config.BackendGem,
	config.BackendHTTP,
}

func topicTools() string {
	return fmt.Sprintf(`EXACT TOOL DECLARATIONS

[tools] is the complete tool environment every invocation of this repository converges
before your command starts. It is a validated subset of the semantics of the pinned mise
release %s: the worker reports that exact release, and a worker reporting any other one is
refused before anything is installed.

Every declaration names one exact version. A range, a channel such as latest or lts, a
"3.12.x" form, a "ref:" selector and a missing version are all rejected at load time,
because a moving selector would make two invocations of the same commit converge different
bytes.

CORE NAMES, DECLARED UNQUALIFIED

  %s

  A core name is written bare and takes an exact version string:

    [tools]
    go = "1.26.5"
    python = "3.14.0"

  A key carrying the core: prefix is not one you may write. That prefix is the canonical
  identity these names normalize to internally, and a configuration that spells it is
  rejected rather than accepted silently. The set above is closed: a name outside it is
  either a qualified identity or registry shorthand, and shorthand is rejected because the
  registry it would resolve through is not pinned with the release.

QUALIFIED BACKENDS

  %s

  Everything that is not a core name needs an explicit "<backend>:<identity>" key. Each
  backend states the integrity it can actually prove, and a declaration may claim only
  what the backend demonstrates:

    aqua     must declare verify = "cosign" or verify = "github_attestation"; a checksum
             is rejected, because this backend silently ignores one
    github   must declare exactly one of that same verify option or
             checksum = "sha256:<64 hex characters>"
    http     must declare url and checksum; it has no native verification at all
    cargo, npm, pipx registry packages, go, gem
             accept neither option; their integrity is the authenticated registry they
             are fetched from, and a receipt says exactly that and no more

  pipx Git is an explicit second pipx form: the key is
  "pipx:git+https://host/repository.git" and version is a full lowercase 40-hex
  commit. Declare package, package_version, and executable so rexec can check
  the installed distribution metadata, PEP 610 URL and commit, console entry
  point, runtime Python, and launcher before publishing a Git receipt. Userinfo,
  query strings, fragments, non-HTTPS URLs, and moving refs are refused.
  Declare one exact python core tool and one exact aqua:astral-sh/uv or
  github:astral-sh/uv tool. Git installation uses that uv identity; changing
  either runtime changes the Git store address.

  A backend that runs under a core runtime requires that runtime to be declared too: npm
  under node, pipx under python, gem under ruby, cargo under rust and go modules under go.
  Declaration order in the file is not significant.

  The rust core tool activates the declared toolchain's own rustc and cargo, not
  rustup proxies, so a repository rust-toolchain.toml and "+toolchain" overrides
  do not apply; cargo's registry stays in the worker user's CARGO_HOME.

    [tools."aqua:cli/cli"]
    version = "2.62.0"
    verify = "cosign"

    [tools."github:BurntSushi/ripgrep"]
    version = "14.1.1"
    checksum = "sha256:0000000000000000000000000000000000000000000000000000000000000000"

    [tools."http:mytool"]
    version = "1.2.3"
    url = "https://example.invalid/mytool-1.2.3.tar.gz"
    checksum = "sha256:0000000000000000000000000000000000000000000000000000000000000000"

    [tools."pipx:git+https://example.invalid/tools/example-cli.git"]
    version = "0123456789abcdef0123456789abcdef01234567"
    package = "example-cli"
    package_version = "5.29.0"
    executable = "example-cli"

  Sub-tables must follow the unqualified keys, because TOML ends the [tools] table at the
  first sub-table header.

WHAT CONVERGENCE DOES

Each exact identity is installed once into the worker's shared immutable store, validated,
and published with a receipt. Reuse requires both that receipt and a healthy,
self-contained contribution that physically remains inside the same immutable identity;
a receipt pointing through missing or foreign state is broken, never active. Any later
invocation on any repository that declares the same healthy identity reuses those bytes
without taking the worker's mutation lock. Changing any field of a declaration is a
different identity and therefore different bytes: nothing is ever installed over anything.

rexec setup converges the same environment ahead of time. setup --check reports unhealthy
tools as drift without mutation. Doctor repairs damaged existing declared tools under the
worker-wide lock, then checks fresh health; missing tools still require rexec setup.
`, config.MiseVersion, strings.Join(config.CoreTools(), ", "), strings.Join(qualifiedBackendNames, ", "))
}

const topicMigrate = `MIGRATING FROM v0.1, AND ROLLING BACK

v0.2 is a hard cut. A v0.1 configuration is not upgraded in place and not partially
accepted: loading fails and names the schema-1 key that replaced each v0.1 declaration, so
a migration is a deliberate edit rather than a silent reinterpretation.

WHAT MOVED

  [default]                     -> [remote], with host as the only key
  ~/.config/rexec/config.toml   -> nothing; there is no user-level configuration. Every
                                   value it contributed must be restated in the root file
                                   of each repository that relied on it
  .rexecignore                  -> [sync].exclude, in the same order, then delete the file
  max_sync_passes               -> [sync].max_passes
  lock_wait                     -> [sync].lock_wait
  remote_state_root             -> nothing; worker directories are reported by the worker
  remote_cache_root             -> nothing; same reason
  fallback_to_local             -> nothing; every invocation is remote-only
  [provision] enabled           -> nothing; setup mutates only when you run it
  [provision.fedora]            -> nothing; the Debian worker baseline is the supported one
  [provision.tools] probe       -> [tools], as exact versions. A probe declares no version,
                                   so it cannot be converted mechanically: decide the exact
                                   version each tool must have

WHAT TO DO

  1. Record the effective v0.1 configuration of the repository, including the values its
     user-level file contributed. Both layers merged, so the root file alone is not it.
  2. Write the schema-1 file with rexec config init and restate every effective value,
     or decide deliberately that a value changes. schema = 1 is required; remote.host
     defaults to "rexec" and is declared only to name a different alias.
  3. Transcribe every .rexecignore pattern into [sync].exclude in the same order, then
     delete .rexecignore. Order is policy: rsync applies the first matching rule.
  4. Check the result with rexec config show, which labels every value file or default,
     and with rexec doctor.

Keep the previous configuration bytes. Worker preparation is additive and stays compatible
with the deployed v0.1 client, but the client and the configurations cut over together:
one generation is supported at a time. To roll back, restore the previous binary and every
previous configuration file together, and verify that combination before relying on it.

The current client applies the same exact-equality rule to worker-compatibility-v2,
worker-baseline-v2, client-protocol-v2, store-v2 and worker-layout-v2. A different
generation is refused before synchronization or installation. A rollback across that
boundary therefore restores the previous client binary and its matching worker manifest
together; existing store-v2 and compact-scratch residue may remain inert.
`

// topicExclusions renders the synchronization filter contract. The static
// mandatory rules and built-in defaults are printed from sync.MandatoryExcludes
// and sync.DefaultExcludes rather than retyped, so a rule added there cannot go
// undocumented. The mandatory group also carries a per-repository rule — every
// nested linked worktree, discovered fresh each run — that has no fixed pattern
// to print here and is described in prose instead; see sync.MandatoryExcludes'
// own doc comment for why it is excluded from that list.
//
// The prose after the lists describes what withholding does to content already
// on the worker, which is not derivable from the patterns: exclusions are
// perishable, nested worktrees are hidden and purged, divergence is recovered
// once, and one residual case still needs `rexec clean`. Those four claims are
// the contract of internal/sync's filter kinds and mirror repair — change one
// there and this text is wrong.
func topicExclusions() string {
	var b strings.Builder
	b.WriteString(`WHAT IS WITHHELD FROM THE WORKER

Synchronization mirrors the saved working tree. The policy is ordered because rsync
applies the first matching rule, and rexec assembles it in exactly this order:

  1. exact [sync].preserve paths, in declaration order, then their ancestor guards
  2. the mandatory rules, which no configuration can drop
  3. the built-in defaults: local machine state and regenerable caches
  4. [sync].exclude from .rexec.toml, in the order written

[sync].preserve

  An optional ordered list of exact repository-root-relative paths generated on the
  worker and intentionally retained across synchronization:

    [sync]
    preserve = ["build/go-verify.stamp", "reports/cache"]

  Each exact path is hidden from the sender and protected on the receiver. A local path
  at that name is never uploaded, and local absence does not delete worker state already
  there. Ancestor guards still let rsync delete ordinary siblings beneath a live parent;
  if the parent is absent locally, rexec removes those non-preserved siblings explicitly.
  These are exact paths, not patterns: absolute, non-canonical, whitespace-padded,
  backslash-containing and glob-shaped entries are rejected, as are .git or .rexec path
  components, duplicates, and ancestor/descendant overlaps. A discovered nested linked
  worktree is still purged; preserve cannot turn another checkout into worker state.

  Preserve is not durable storage outside workspace lifecycle. Plain rexec clean removes
  the mirror and every preserved path in it; clean --cache retains the mirror, while
  clean --all and reclaim remove it with the workspace. Use preserve only for bounded
  worker-generated state whose loss has the same consequence as rebuilding the mirror.

MANDATORY
`)
	for _, pattern := range sync.MandatoryExcludes() {
		fmt.Fprintf(&b, "  %s\n", pattern)
	}
	b.WriteString(`
  .git is mandatory because the worker side is an execution mirror, not a clone: copying
  the object store would dwarf the source transfer and let a remote tool mutate history
  only the local repository is authoritative for. It is also why git commands that need
  history, branches or the index fail on the worker. Your local .git is never transferred
  by this list; the [sync].git_context opt-in materializes a separate, sanitized,
  disposable context instead — see rexec help git-context.
  The rule carries no trailing slash so that it matches both shapes: in a git worktree
  checkout .git is a pointer file rather than a directory, and a directory-only rule sent
  it. Nothing legitimate is over-excluded, because git refuses .git as a tracked path.
  .rexec/ is mandatory because it is this machine's own execution log, which the worker
  never writes and the deletion pass would fight.
  Every linked git worktree checkout nested strictly under the repository root is also
  mandatory, though it has no fixed pattern to print above: rexec discovers it fresh each
  run with git worktree list --porcelain, anchors the exclusion at the repository root,
  and logs it at info. Such a checkout is hidden from the transfer and additionally
  purged from the mirror on every synchronization, so a sibling checkout copied there
  before these rules existed is removed rather than kept forever. A worktree list that
  cannot be answered fails the invocation with exit 21 rather than risk mirroring a
  sibling checkout into this workspace.

BUILT-IN DEFAULTS
`)
	for _, pattern := range sync.DefaultExcludes() {
		fmt.Fprintf(&b, "  %s\n", pattern)
	}
	b.WriteString(`
  Generic build-output names such as build/ and target/ are deliberately absent: some
  repositories track source under exactly those names, and withholding tracked source
  would make the mirror differ from your checkout in a way nobody would think to look for.

[sync].exclude

  The configured perishable withholding authority. Patterns are rsync's own syntax, one
  per array entry, applied in the order written:

    [sync]
    exclude = [".env", ".env.*", "secrets/", "data/fixtures-large/"]

  A trailing / matches a directory. An empty pattern, or one containing a newline, is
  rejected rather than passed to rsync.

.rexecignore IS NOT READ

  A .rexecignore file at the git root fails configuration loading with guidance: move
  every pattern into [sync].exclude in the same order and delete the file. It is a
  failure rather than a merge so that no pattern can be silently dropped or reordered
  during migration. .gitignore is not reused either: a file can be untracked and still
  needed on the worker, and rexec will not guess.

EXCLUSION IS PERISHABLE; PRESERVE IS NOT AN EXCLUSION

  An ordinary [sync].exclude stops a file from being sent. It does not give the copy on
  the worker [sync].preserve semantics: when you delete a directory locally, the whole of
  it is removed from the mirror, including any excluded content sitting inside it. A
  local build cache under a package you deleted leaves with the package rather than
  pinning an undeletable directory on the worker forever.

MIRROR RECOVERY

  A mirror can still end up holding content the transfer cannot reconcile — a directory
  the worker refuses to delete, or a path re-reported by every pass while the local file
  under it never changes. rexec removes those paths from the worker exactly once per
  invocation, whenever the pass that finds them names between one and 50 of them.

  The removal is not a single retry. Synchronization then continues over whatever
  ordinary passes max_passes has left, followed by one granted pass that is not charged
  to max_passes — so at the default of 3, a mirror diagnosed on pass 2 still gets passes
  3 and 4, and one diagnosed on pass 3 gets pass 4 alone. The grant exists because the
  evidence can appear on the last pass, and it is a proof rather than a reprieve: the run
  succeeds only when one of those passes reports no changes at all, never because the
  budget ran out. Expect the pass right after a removal to re-send whatever still exists
  locally.

  When more than 50 paths are stuck, when the removal itself fails, or when no pass after
  it comes back clean, the run fails with exit 22, names the paths, and says they did not
  change locally, so the failure is never mistaken for something your editor did. Rebuild
  the workspace with:

  rexec clean

WHEN rexec clean IS STILL REQUIRED

  One case recovery deliberately cannot repair: content excluded *after* it was already
  mirrored, under a directory that still exists locally. Nothing removes that directory,
  so the deletion pass has no reason to descend into it and the stale copy stays on the
  worker. After newly excluding a secret that has already been synchronized, run rexec
  clean so that the next synchronization rebuilds the mirror without it.

That is also why a mirror created before the .git rule dropped its trailing slash may
still hold a .git pointer file from a git worktree checkout. It is inert — nothing reads
it, and no later sync adds one — and rexec clean removes it with the rest of the mirror.

EXCLUDED DEPENDENCY DIRECTORIES ARE NEVER RECONSTITUTED

  Directories such as .venv/ and node_modules/ are commonly excluded (see BUILT-IN
  DEFAULTS above) because they are regenerable and large, not because the command that
  needs them can do without them. Nothing on the worker regenerates an excluded
  directory: it must exist there before a command that depends on it can run, so it has
  to be created on the worker once, and created again after ` + "`rexec clean`" + ` removes it, since
  clean deletes the whole mirror including anything built on the worker side.

  Declare the paths a command depends on under [project.requirements] so their absence
  is reported rather than discovered as a mid-run failure: ` + "`rexec doctor`" + ` and
  ` + "`rexec setup --check`" + ` both probe every declared path and report it missing, alongside its
  remedy text, without ever running that remedy for you. A declared path is relative to
  the mirror, or begins with {remote_state}/ or {remote_cache}/ for a dependency root
  kept outside the mirror — see ` + "`rexec help caches`" + `.
`)
	return b.String()
}

const topicGitContext = `THE OPT-IN GIT CONTEXT

By default the mirror is a working tree with no Git metadata, so anything that reads
history, refs or the index fails on the worker. That is what makes whole-repository
verification gates non-remotable. Turning the opt-in on materializes a disposable Git
context beside the mirror instead:

  [sync]
  git_context = true

It is off unless you write that line, and an older rexec rejects a configuration that
declares it rather than running with the context silently absent.

WHAT WORKS WITH IT ON

  git rev-parse, git ls-files, git log --follow, git diff --cached, git show and every
  other read of history, refs or the index, run from any directory of the mirror. No
  environment variable and no change to how you invoke the command: the context is a real
  .git directory inside the mirror, so ordinary Git discovery finds it, including from a
  child process your build or test runner forks.

  git worktree checkouts are covered. HEAD and the index come from the checkout's own Git
  directory and the objects and refs from the one it shares, so the worker sees your
  branch and your staged state, not the main checkout's.

WHAT CONSISTENT MEANS

  Before your command starts, rexec proves that history, refs, HEAD and the index on the
  worker describe the same revision and staged state the mirror was taken from. The
  working tree may still differ from HEAD on the worker — exactly as it does in your
  checkout, because uncommitted modifications are synchronized like every other file.

  What is proven, in order: your local HEAD did not move while the context was being
  transferred; the worker resolves HEAD to that same commit; and it resolves it through
  the materialized context rather than some enclosing repository on the worker. If any of
  those cannot be proven the invocation fails with status 22 before the command starts,
  so a gate can never pass against a stale or foreign repository.

WHAT IS NEVER SENT

  The transfer is an allow-list: objects, refs, packed-refs, shallow, HEAD and index, and
  nothing else. Your .git/config never leaves the workstation, so no credential helper, no
  signing key and no remote URL — which can carry a token — reaches the worker. Neither do
  hooks, which are executable code, nor reflogs. rexec generates a minimal config on the
  worker declaring only the object format and that the repository is not bare.

WHAT IT COSTS, AND WHAT IT CANNOT DO

  The first synchronization after enabling it transfers the object store, which for a
  large repository dwarfs the source transfer. Later ones are incremental, because packs
  are immutable and rsync sends only what is new.

  The context is disposable, not read-only: a worker-side Git write, such as a commit,
  reset or gc, succeeds rather than being refused. It just can never reach your checkout —
  synchronization is one way, only --pull returns anything, and --pull refuses .git
  outright — and the whole context is rebuilt from your local state on the next
  synchronization, so the write is discarded rather than accumulated. There is no remote
  configured on the worker, so nothing can be pushed or fetched there.

  git status works but is slow the first time: the index carries your machine's stat data,
  which never matches the worker's, so Git re-reads file contents to decide what changed.

WHAT FAILS RATHER THAN GUESSES

  Transfer churn is tolerated only where it is safe to be. A ref, packed-refs, shallow,
  HEAD or the index vanishing mid-transfer is an ordinary local Git operation and cannot
  make the context wrong about any revision you can name, so that churn is retried once
  and then accepted. An object-store pass whose retry still churns fails instead, because
  a concurrent git gc can prune a reachable object out from under the transfer without
  the consistency proof noticing: status 22 before the command starts when it is the
  workspace's own pass, a degrade to a private, unshared object store for that workspace
  when it is the context reference's pass.

  A symlink standing in for a Git-context directory is refused, never followed. If the
  worker-side .git, .git/objects, or the context reference's own directory or objects
  child has been replaced with a symlink, the pass fails rather than adopting the link's
  target as the containment root and materializing or deleting objects there. As above, a
  reference-side refusal degrades that workspace to a private object store; a
  workspace-side refusal fails the invocation before the command starts.

WHAT SHARING BETWEEN WORKSPACES CHANGES

  The discard guarantee above covers a replacement write, which is what Git performs: a
  commit, reset or gc creates new object files and unlinks the old ones, and
  re-materialization removes them. The workspaces of one repository — never another
  repository's context, and never your local checkout — share that repository's object
  store by hardlink through a context reference, so an in-place modification of a shared
  object file is visible in every one of them and in the reference, and
  re-materialization does not necessarily detect it.

  A difference in the object's content or mode is repaired, per workspace: re-materializing
  the affected workspace with a current client repairs that workspace and the context
  reference, and no sibling; a released pre-v0.6.0 client repairs it too, without ever
  detecting the difference -- its comparator sees every object of that workspace as
  changed once a v0.6.0 pass has touched it, because that pass writes the transfer time
  rather than the source's, so the released client's own re-materialization replaces
  every object with a private copy, leaving that workspace correct but un-shared while
  the context reference and every sibling it does not re-materialize keep both their
  links and the damage. A modification-time-only or ownership-only
  difference lives on the shared inode and is repaired by no materialization; it clears
  only once every entry naming that inode is removed — each affected workspace by
  rexec clean --all or rexec reclaim, and the context reference by rexec reclaim, never
  rexec clean --all alone, which leaves the reference to hardlink the same inode back.
  Removing the context reference repairs nothing.

  A repository whose object store borrows from another through objects/info/alternates is
  refused, because the borrowed store does not exist on the worker and history reads would
  fail after HEAD resolved correctly.

Related topics: rexec help exclusions for what else is withheld, rexec help exit-codes for
status 22.
`

const topicParallel = `WORKER PARALLELISM

After the worker passes its compatibility check and before your command starts, rexec
reads the worker's effective logical CPU count: online CPUs, the process affinity mask and
any cgroup quota, whichever binds first. That count, or an override, is the effective job
count:

  effective jobs = --jobs N  >  [execution] jobs in configuration  >  detected CPU count

The effective value is always exported to the remote command as REXEC_JOBS, so a project
script can use it whether or not rexec rewrites anything.

Automatic rewriting, on by default, adds a concurrency option to recognized commands:

  make, gmake         -j <jobs>
  ninja               -j <jobs>
  cmake --build ...   --parallel <jobs>    (configure/generate runs are left alone)
  pytest              -n <jobs>, only when pytest-xdist can be imported in the same worker
                      environment the command would use; otherwise pytest runs unchanged.
                      Recognized forms: pytest, py.test, python -m pytest,
                      uv run pytest, uv run python -m pytest, coverage run -m pytest,
                      python -m coverage run -m pytest, uv run coverage run -m pytest
                      and uv run python -m coverage run -m pytest. rexec never installs
                      xdist itself.
  cargo, go           never rewritten: both already parallelize internally, and a blanket
                      setting would be wrong as often as right. REXEC_JOBS is still there.
  anything else       never rewritten.

Your own settings always win. rexec adds nothing when the command already carries -j, -jN,
--jobs, --jobs=N, --parallel, --parallel=N, -n, -nN or --numprocesses. Automatic tuning is
a default, not an override.

  --jobs N              use N instead of the detected count (N >= 1)
  --no-auto-parallel    export REXEC_JOBS but leave every argv exactly as written
  [execution]
  auto_parallel = false same as passing --no-auto-parallel every time
  jobs = 24             a fixed job count for this repository

If CPU detection fails the run continues with automatic parallelism disabled and no
REXEC_JOBS, and -v explains why: the optimization degrades, the invocation does not fail.
A --shell expression is never rewritten, because rexec does not parse shell syntax and
cannot know what the expression will run.
`

const topicCaches = `WORKER LAYOUT AND CACHES

Every directory rexec uses on the worker is owned and reported by the worker. Schema 1 has
no key that could declare one, so a repository can neither choose nor infer these paths;
rexec validates the reported roots and appends only its own workspace identity.

  <workspaces>/<workspace-id>/worktree   the rsync mirror of your repository
  <workspaces>/<workspace-id>/           this workspace's own mutable state, beside it
  <tools>/<identity-digest>/             shared immutable installations
  <receipts>/<identity-digest>.json      the receipt that makes one installation usable
  <cache>/                               the shared download cache, used by every workspace
  /srv/rexec/s/<workspace-token>/<invocation-token>
                                         one command's compact private TMPDIR

The workspace id is derived from your hostname and the canonical path of the repository
root, so two clones of the same repository, or the same path on two machines, never
collide.

The mirror is rebuilt from your checkout, so treat it as disposable. Everything shared
lives outside every workspace, so no ordinary run and no clean variant can remove it.

Caches are performance state only. A build that must be clean has to ask its own build
system for that; rexec makes no claim that a retained cache is valid across toolchain
changes.

Point a tool's cache or environment at worker-owned space with [env] in .rexec.toml. Two
placeholders are expanded per invocation, once the worker has reported its roots:

  {remote_state}   this workspace's directory, the mirror's parent
  {remote_cache}   the worker's shared download cache root

Python/uv example. .venv is already excluded from every transfer and excluded paths
survive sync regardless of this setting; the real benefit of UV_PROJECT_ENVIRONMENT is
that {remote_state} keeps the environment beside the mirror, where it survives a plain
"rexec clean" ("clean --cache" and "--all" still remove it). Caution: once set, uv sync
never creates .venv in the mirror, so a script that runs .venv/bin/<tool> by path fails
remotely — leave the key unset for a repository that does that.

  [env]
  UV_CACHE_DIR = "{remote_cache}/uv"
  UV_PROJECT_ENVIRONMENT = "{remote_state}/python-env"

A dependency root created this way can be declared as a requirement, using the same two
placeholders as its leading component, so its absence is reported rather than discovered
mid-run:

  [project.requirements]
  "{remote_state}/python-env" = "rexec -- uv sync"

"clean --cache" and "--all" then name it as state they will destroy. A
"{remote_cache}"-rooted requirement is never named there, because no clean variant
removes shared cache state.

Other tools follow the same shape, for example CCACHE_DIR, SCCACHE_DIR, CARGO_TARGET_DIR,
GOMODCACHE or GOCACHE. Which caches are safe to share between workspaces is a project
decision, so keep them opt-in per repository.

[env] values reach the remote command only. Nothing from your local environment is
forwarded implicitly; use --env NAME=value for a one-off, and never put a secret in a
committed .rexec.toml. TMPDIR is reserved and cannot be supplied by [env] or --env.

The v2 worker layout gives each command a private compact TMPDIR at
/srv/rexec/s/<workspace-token>/<invocation-token>. Its rexec-owned base is at most 32
bytes, leaving 75 bytes in Linux's AF_UNIX pathname limit for a tool's socket suffix. The
scratch root is worker-owned, disk-backed state outside both the store and workspaces; the
compatibility probe requires the reported root to be a real directory, not a symbolic
link. Tokens are deterministic and deliberately short. A full workspace-identity owner
marker fences a token collision: rexec refuses the namespace instead of sharing or
deleting another workspace's scratch.

The wrapper creates the invocation directory with mode 0700, exports it only to that
command, and removes that leaf when the wrapper exits. A leaf can remain after an
untrappable termination. Plain rexec clean leaves that compact workspace namespace;
clean --cache and clean --all remove it only when the owner marker matches, and reclaim
removes the matching namespace with an eligible workspace. None of those operations can
reach another workspace's namespace through a collision.

  rexec path           print this workspace's mirror path
  rexec clean          remove the mirror (rebuilt on the next run)
  rexec clean --cache  remove this workspace's state beside the mirror
  rexec clean --all    remove the whole workspace
`

const topicLogging = `EXECUTION LOG

rexec records what it did in the repository it did it in, under <repo>/.rexec/:

  history.jsonl    one JSON record appended per invocation
  history.jsonl.1  the single previous generation, kept after rotation
  diagnostics.log  appended redacted debug diagnostics, correlated by invocation_id
  .gitignore       "*", written on first use, so the directory ignores itself

diagnostics.log always appends debug-level detail whatever -v you passed. Concurrent
invocations may interleave lines, but invocation_id ties every line to its history record.
The terminal keeps the level you asked for.

For run and sync, diagnostics.log also records the multiplexing master's life: the control
directory base chosen, its start, readiness and exit, any replacement, and the teardown
result. No history field is added for it. See rexec --help, TRANSPORT.

Each history record carries:

  invocation_id     correlation key shared with diagnostics.log
  started_at, ts    start and completion times, RFC 3339
  duration_ms       total invocation duration
  version           the rexec build that wrote the record
  workspace_id      stable per-checkout identifier
  host              the ssh alias
  mode              remote, sync, clean, setup or doctor
  command_mode      argv or shell
  argv              redacted effective command summary after parallelism rewriting
  rel_dir           your directory relative to the repository root
  sync_passes       rsync passes convergence needed
  sync_ms           synchronization duration
  converge_ms       worker compatibility and tool convergence duration
  tools_warm        declared tools reused from a published receipt
  tools_installed   declared tools acquired by this invocation
  cpus_detected     worker logical CPUs, 0 when detection did not run or failed
  jobs_effective    the value exported as REXEC_JOBS, 0 when none was
  parallel_injected whether the argv was rewritten with a concurrency option
  exec_ms           command duration
  phase             last pipeline phase reached, or complete
  reason            bounded single-line diagnostic when rexec records an error
  remote_execution  not-started, started or possibly-started
  command_exit_code requested command status; null when no result is known
  outcome           correlated reason that disambiguates exit_code
  pull_outcome      artifact-retrieval reason, separate from outcome
  preflight_ms      worker availability-check duration
  lock_wait_ms      workspace-lock acquisition duration
  git_context_ms    Git-context materialization duration, 0 when git_context is off
  exit_code         the status rexec returned
  failure_kind      rexec-level failure class; empty when only your command failed
  artifacts         the --pull paths requested
  pull_ms           artifact retrieval duration

Records and diagnostics.log retain no command argument values, shell source, environment
values, command output, file contents or credentials.

Configuration, in .rexec.toml:

  [logging]
  enabled = true              write the log at all; false creates no .rexec/ directory
  history_max_bytes = 5242880 rotate history.jsonl to history.jsonl.1 past this size

history_max_bytes does not rotate diagnostics.log; that file remains append-only.
If configuration itself is invalid, rexec cannot trust its logging setting and uses the
built-in best-effort default while recording the configuration failure.

The directory never leaves this machine: .rexec/ is a mandatory rsync exclusion beside
the unconditional .git rule, so no configuration can push it to the mirror, and its own
.gitignore keeps it out of git status.

Logging is best-effort and can never fail a command. If the log cannot be written — an
unwritable repository, a full disk — the run proceeds exactly as it would have, and the
reason is reported only under -v.

To diagnose a failure, select its history record and use invocation_id to find every
matching line in diagnostics.log. The reason, phase and outcome fields classify common
failures without requiring the diagnostic file.
`

func topicExitCodes() string {
	return fmt.Sprintf(`EXIT CODES

rexec propagates your command's exit status unchanged, so a failing test suite looks
exactly as it would locally. The statuses below are rexec's own, chosen to sit outside the
ranges programs and shells normally use.

%s
A completed command's status is always returned as it is, including when it collides with
one of these numbers. The number alone therefore never identifies a rexec failure: the
correlated reason recorded with it does, and rexec's own diagnostic is on stderr.

Notes:

  * A non-zero status from your command is a result, not a rexec failure. rexec never
    re-runs a command anywhere: there is no local execution path to retry it in.
  * A command missing on the worker exits 127, exactly as a shell would report it.
  * %d covers every failure before the command could start, including a cancelled
    invocation: your command provably never ran.
  * %d covers two different synchronization failures, told apart by the failure_kind in
    the history record: sync_failure means the local tree kept changing under the
    transfer and wants an exclusion, while mirror_divergence means the worker's copy
    held content rexec could not reconcile or remove — run rexec clean for that one.
  * %d means the connection failed after the command may have started. Completion is
    unknown, so rexec neither claims success nor retries, and no --pull is attempted.
  * %d is used only when the command itself succeeded. If the command failed and --pull
    also failed, the command's status is kept and both problems are reported.
  * %d or %d also covers reason exclusion_lost (ERR-012): the FR-031 workspace-exclusion
    hold could not be acquired, or was already observed lost before the client had to
    decide, so nothing further was transferred, started, or retrieved. %d is used when
    the loss was observed inside synchronization or its Git-context materialization, %d
    otherwise; either way the command provably never started.
  * A run or sync whose ssh multiplexing master cannot be set up exits %d with reason
    client_config (no usable control directory, or an ssh that cannot be started), %d with
    worker_unavailable (it cannot connect or authenticate), or %d with pre_command_cancelled
    (cancelled while waiting for it). Nothing is transferred and no command starts. A
    master lost later adds no status or reason: each session it carried is classified by
    its phase, and the diagnostic says the master exited.
  * %d also covers reason pull_refused_exclusion_lost (ERR-013): the command had already
    started under its own wrapper hold and runs to completion, but the retrieval that
    would follow is refused before it begins or aborted in flight, because the hold that
    covered it ended with the wrapper. The command's status is preserved in the
    diagnostic and in history.jsonl, and any artifact bytes already retrieved are left in
    place rather than deleted.
`, exitCodeTable(), statusClientOrCancelled, statusSyncFailure, statusCompletionUnknown, statusPullOnly,
		statusClientOrCancelled, statusSyncFailure, statusSyncFailure, statusClientOrCancelled,
		statusClientOrCancelled, statusWorkerUnavailable, statusClientOrCancelled, statusPullOnly)
}
