package main

import (
	"fmt"
	"io"
	"strings"

	"github.com/L3DigitalNet/remote-execution/internal/remote"
)

// The help text is the product's only documentation once the binary has been
// copied onto a PATH somewhere else: a user with no repository, no README and no
// network must be able to configure and drive every feature from `rexec --help`
// and `rexec help <topic>` alone. Anything added to the CLI belongs here in the
// same change; TestHelpMentionsEveryFlag enforces that for flags.
//
// The exit-code table and the configuration reference are generated from the
// constants and template strings the program itself uses, so help cannot drift
// into describing behaviour the binary does not have.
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
// numbers come from the constants classify() applies, never from literals typed
// into prose.
var exitCodeRows = []exitCodeRow{
	{exitUsage, "usage: the command line could not be interpreted"},
	{exitSetupDrift, "rexec setup --check found drift; the host was not changed"},
	{remote.ExitRemoteUnavailable, "the remote host was unavailable before the command started"},
	{remote.ExitClientFailure, "client, configuration, lock or pre-command control failure"},
	{remote.ExitSyncFailure, "synchronization failed; the command was not started"},
	{remote.ExitTransportAfterStart, "ssh failed after the command may have started; completion unknown"},
	{remote.ExitArtifactFailure, "the command succeeded but --pull retrieval failed"},
	{exitSetupUnsatisfied, "packages converged but declared tools are still missing"},
}

// exitCodeTable renders the table shared by the overview and the exit-codes
// topic.
func exitCodeTable() string {
	var b strings.Builder
	b.WriteString("  0        the command succeeded (remotely, or locally after fallback)\n")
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
// needs first.
var helpTopics = []helpTopic{
	{"config", "complete annotated reference for both configuration files", topicConfig()},
	{"ignore", ".rexecignore syntax, and what exclusion does not remove", topicIgnore},
	{"parallel", "REXEC_JOBS, automatic parallelism and its precedence rules", topicParallel},
	{"caches", "remote workspace layout and the [env] cache placeholders", topicCaches},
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
  rexec - run a repository's own commands on a remote worker host, with transparent local
  fallback.

SYNOPSIS
  rexec [options] -- <command> [args...]
  rexec [options] --shell '<expression>'
  rexec <subcommand> [options]
  rexec help [topic]

DESCRIPTION
  rexec finds the git repository containing the current directory, mirrors it to the
  configured remote host with rsync, and runs the given command there over ssh, from the
  remote directory matching the one you are in. Output streams back live and rexec exits
  with the command's own status.

  The local checkout stays authoritative. Synchronization is one-way, .git is never
  transferred, local deletions are mirrored, and nothing is copied back except the paths
  you name with --pull.

  If the host cannot be reached before the command starts, rexec prints one diagnostic
  line to stderr and runs the command locally instead, unmodified. Once the remote command
  has started, rexec never retries it locally: the remote side may already have had side
  effects.

  Only one rexec invocation may use a workspace at a time; a second one waits, or fails
  immediately with --no-wait.

SUBCOMMANDS
  setup [--check|--upgrade]
        Converge the remote host to the declared package and tool baseline. --check
        reports drift and changes nothing; --upgrade also upgrades declared packages.
        This is the only command that may install anything. It supports Fedora (dnf)
        and Debian/Ubuntu (apt), detected automatically, and refuses other
        distributions; running commands works on any POSIX host.
  doctor
        Run the environment checklist, printing [ok]/[fail] lines and ending in "ready".
  sync [--no-wait]
        Synchronize the workspace to the remote host without running a command.
  path
        Print the remote worktree path for this repository. Contacts nothing.
  clean [--cache|--all] [--no-wait]
        Remove the remote worktree. --cache removes this workspace's remote cache
        directory instead; --all removes both. Each path is printed before removal.
  config init [--repo] [--force]
        Write an annotated starter configuration file: the user config by default, or
        <repository-root>/.rexec.toml with --repo. Refuses symbolic-link targets always,
        and refuses other existing files without --force.
  help [topic]
        Print this overview, or a deep dive on one topic; see TOPICS.

OPTIONS
  --remote-only       Require remote execution; fail rather than falling back locally.
  --local             Run locally: no ssh, no synchronization, no locking.
  --jobs N            Remote job count (N >= 1). Beats detection and [execution] jobs.
  --no-auto-parallel  Export REXEC_JOBS but never rewrite the command's argv.
  --env NAME=value    Add one environment entry to the remote command. Repeatable.
  --shell 'expr'      Run expr through the remote shell instead of an argv. Not
                      combinable with the -- form.
  --pull path         Copy a remote path back after the command completes. Repeatable;
                      relative to the repository root; .. is rejected.
  --no-wait           Fail immediately when another rexec invocation holds this
                      workspace, instead of waiting for it. Valid for run, sync and clean.
  -v, -vv             Diagnostics on stderr at info and debug level. Never mixed into
                      the command's own output.
  --version           Print the rexec version and exit.
  -h, --help          Print help and exit. Also valid after a subcommand.

  Options must appear before --; everything after it belongs to your command.

CONFIGURATION
  user config        ~/.config/rexec/config.toml
                     ($XDG_CONFIG_HOME/rexec/config.toml when that variable is set)
  repository config  <repository-root>/.rexec.toml
  exclude rules      <repository-root>/.rexecignore
  execution log      <repository-root>/.rexec/ (history.jsonl, diagnostics.log)
  precedence         built-in defaults < user config < repository config < command line

  rexec config init writes an annotated starter file with every key and its default.
  rexec help config prints that same complete reference without writing anything.
  Unknown keys fail loading. The ssh host must be one argument and cannot begin with -.

PARALLELISM
  rexec detects the remote logical CPU count and exports it to your command as REXEC_JOBS.
  By default it also rewrites recognized commands to use it: make, gmake and ninja (-j),
  cmake --build (--parallel), and pytest (-n), the last only when pytest-xdist can be
  imported in the remote environment the command would use. A concurrency option you
  supplied yourself is always kept as written; cargo and go are never rewritten. A local
  fallback run is never rewritten and gets no REXEC_JOBS. See rexec help parallel.

EXIT CODES
%s
PREREQUISITES
  * An ssh alias for the remote host in ~/.ssh/config. rexec never duplicates hostname,
    user, port or key settings; it passes one validated destination operand to ssh.
  * Noninteractive key-based authentication: rexec connects with BatchMode=yes and will
    not answer a password prompt.
  * rsync and a POSIX shell on both machines, and git locally. Any POSIX host can run
    commands; only rexec setup needs a supported family (Fedora/dnf, Debian or Ubuntu/apt).
  * rexec doctor checks all of the above and reports exactly what is missing.

TOPICS
%s
  Run: rexec help <topic>
`, exitCodeTable(), topicIndex())
}

// subcommandHelp holds the per-subcommand help printed by `rexec <sub> --help`.
// Each entry repeats its own usage line and flags so that it stands alone.
var subcommandHelp = map[string]string{
	"setup":  helpSetup(),
	"doctor": helpDoctor,
	"sync":   helpSync,
	"path":   helpPath,
	"clean":  helpClean,
	"config": helpConfig,
	"help":   helpHelp(),
}

func helpSetup() string {
	return fmt.Sprintf(`usage: rexec setup [--check | --upgrade] [-v|-vv]

Converge the remote host to the baseline declared under [provision] in configuration:
system packages, shared tools, and the rexec state and cache roots. It is the only rexec
command allowed to install anything, and it refuses to run when [provision] enabled=false.

  --check     Report the plan and exit without changing the host. Exits %d when the host
              has drifted from the declaration, 0 when it is already converged.
  --upgrade   Also upgrade the declared packages, not just install the missing ones.
  -v, -vv     Diagnostics on stderr at info and debug level.

Package installation runs sudo on the remote host and may prompt for a password on your
terminal. Declared tools are probed, never installed: a tool that no declared package
provides is reported with exit %d, for you to install or to declare a package for. A probe
is a command and its arguments, such as "uv --version", not a shell expression; shell
metacharacters are rejected rather than executed.

Declare the baseline with rexec config init and rexec help config.
`, exitSetupDrift, exitSetupUnsatisfied)
}

const helpDoctor = `usage: rexec doctor [-v|-vv]

Run the environment checklist and print one [ok] or [fail] line per check: local git, rsync
and ssh; connectivity and noninteractive authentication to the host; remote rsync and bash;
the remote state and cache directories and whether they are writable; remote free space, OS,
architecture and logical CPU count; the declared provisioning baseline; and whether
rexec setup would change anything.

  -v, -vv     Diagnostics on stderr at info and debug level.

The report ends in "ready" and exit 0, or "not ready" and a non-zero exit. A failed ssh
check skips the remote checks rather than reporting each of them as a separate failure.
`

const helpSync = `usage: rexec sync [--no-wait] [-v|-vv]

Synchronize the repository to the remote worktree without running a command. Useful for
prewarming a large repository, measuring synchronization cost, or debugging exclude rules.
The workspace lock is held for the transfer, exactly as it is during a run.

  --no-wait   Fail immediately when another rexec invocation holds this workspace.
  -v, -vv     Diagnostics on stderr at info and debug level.

Prints the remote worktree path and the number of rsync passes it took to reach a
quiescent tree.
`

const helpPath = `usage: rexec path [-v|-vv]

Print the remote worktree path for the repository containing the current directory.

  -v, -vv     Diagnostics on stderr at info and debug level; -v also reports the workspace
              id, the mapped remote working directory and the cache directory.

This command contacts nothing, so it is safe in shell prompts and editor tasks. Because it
does not connect, a configured root beginning with ~ is printed literally: the tilde is the
home directory of the ssh user on the remote host.
`

const helpClean = `usage: rexec clean [--cache | --all] [--no-wait] [-v|-vv]

Remove this workspace's remote state. With no flag it removes the synchronized worktree,
which the next run or rexec sync recreates from the local tree.

  --cache     Remove this workspace's remote cache directory instead of the worktree.
  --all       Remove both the worktree and the cache directory.
  --no-wait   Fail immediately when another rexec invocation holds this workspace.
  -v, -vv     Diagnostics on stderr at info and debug level.

Every path is printed before it is removed, and each is checked to lie inside the
configured remote state or cache root before any removal command is built.

Removing the cache discards dependency and build caches, such as the remote uv environment,
so the next run is slower but no less correct.
`

const helpConfig = `usage: rexec config init [--repo] [--force]

Write an annotated starter configuration file. Every key is present with its default and a
one-line explanation, so the file doubles as the reference.

  --repo      Write <repository-root>/.rexec.toml instead of the user configuration file.
              Requires the current directory to be inside a git repository.
  --force     Overwrite an existing regular file. Symbolic-link targets are always
              refused; without this flag any existing file is left untouched.
  -v, -vv     Diagnostics on stderr at info and debug level.

Without --repo the target is ~/.config/rexec/config.toml, or the equivalent under
$XDG_CONFIG_HOME. Parent directories are created as needed and the path written is printed.

rexec help config prints the same reference without writing a file.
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
	return `CONFIGURATION REFERENCE

rexec merges three layers, each overriding the one before it:

  built-in defaults < user config < repository config < command-line options

  user config        ~/.config/rexec/config.toml
                     ($XDG_CONFIG_HOME/rexec/config.toml when that variable is set)
  repository config  <repository-root>/.rexec.toml

Both files are TOML and every key is optional; a missing file is normal. The user config
answers "which host, and how do I reach it". The repository config answers "what does this
project need remotely", and is meant to be committed. Write either one with:

  rexec config init            the user config
  rexec config init --repo     <repository-root>/.rexec.toml

The user config spells the top table [default] and the repository config spells it
[remote]; both files accept either spelling.

System packages are declared per host family, in [provision.fedora] and
[provision.debian]. rexec detects the remote distribution (Fedora, or Debian and its
derivatives such as Ubuntu) and installs only the matching list; packages declared for
the other family are reported as not applicable rather than installed or silently
dropped. Declare both lists when a repository must build on either family.

----------------------------------------------------------------------------------------
USER CONFIG: ~/.config/rexec/config.toml
----------------------------------------------------------------------------------------

` + userConfigTemplate + `
----------------------------------------------------------------------------------------
REPOSITORY CONFIG: <repository-root>/.rexec.toml
----------------------------------------------------------------------------------------

` + repoConfigTemplate + `
Related topics: rexec help caches for the placeholder values, rexec help ignore for
.rexecignore, rexec help parallel for [execution].
`
}

const topicIgnore = `.rexecignore

An optional file at the repository root listing extra rsync exclude patterns for files that
must stay on this machine, such as local secrets or bulky generated data.

  * One pattern per line, in rsync's pattern syntax.
  * Blank lines are ignored; a line beginning with # is a comment.
  * A trailing / matches a directory, for example: scratch/
  * Patterns apply in order, after the mandatory .git/ and .rexec/ exclusions, the
    built-in defaults (.venv/, __pycache__/, .pytest_cache/, .mypy_cache/, .ruff_cache/,
    .tox/, .nox/, node_modules/, .DS_Store) and any [sync] exclude entries from
    .rexec.toml. The two mandatory rules cannot be overridden: the remote side is an
    execution mirror, not a clone, and .rexec/ is this machine's own run log.

Example:

  # local-only secrets
  .env
  .env.*
  secrets/

  # large local generated data
  data/fixtures-large/

.gitignore is NOT reused as an exclude list: a file can be untracked and still needed
remotely, and rexec will not guess. .rexecignore itself synchronizes like any other file
unless a rule excludes it.

IMPORTANT: exclusion applies at synchronization time only. It stops a file from being
sent; it does not remove one that is already there. A file added to .rexecignore after it
has already been mirrored stays in the remote worktree, because the new rule also hides it
from the deletion pass. After newly excluding a secret, run:

  rexec clean

so that the next synchronization rebuilds the worktree without it.
`

const topicParallel = `REMOTE PARALLELISM

After the host passes preflight and before your command starts, rexec asks it how many
logical CPUs it has (nproc, falling back to getconf _NPROCESSORS_ONLN). That count, or an
override, is the effective job count:

  effective jobs = --jobs N  >  [execution] jobs in configuration  >  detected CPU count

The effective value is always exported to the remote command as REXEC_JOBS, so a project
script can use it whether or not rexec rewrites anything.

Automatic rewriting, on by default, adds a concurrency option to recognized commands:

  make, gmake         -j <jobs>
  ninja               -j <jobs>
  cmake --build ...   --parallel <jobs>    (configure/generate runs are left alone)
  pytest              -n <jobs>, only when pytest-xdist can be imported in the same remote
                      environment the command would use; otherwise pytest runs unchanged.
                      Recognized forms: pytest, python -m pytest, uv run pytest and
                      uv run python -m pytest. rexec never installs xdist itself.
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
  jobs = 24             a fixed job count for this user or repository

If CPU detection fails the run continues with automatic parallelism disabled, and -v
explains why. A --shell expression is never rewritten, because rexec does not parse shell
syntax and cannot know what the expression will run.

A local fallback run is never rewritten and gets no REXEC_JOBS: falling back changes where
your command runs, never how much of your own machine it consumes.
`

const topicCaches = `REMOTE LAYOUT AND CACHES

Each local checkout maps to one remote workspace, identified by a stable id derived from
your hostname and the canonical path of the repository root, so two clones of the same
repository never collide:

  <remote_state_root>/workspaces/<source-host>/<workspace-id>/worktree
  <remote_cache_root>/<workspace-id>/

The worktree is the rsync mirror of your repository and is rebuilt from it, so treat it as
disposable. The cache directory sits deliberately outside the worktree, so synchronization
never deletes it and a local .venv is never transferred. Both persist between runs.

Caches are performance state only. A build that must be clean has to ask its own build
system for that; rexec makes no claim that a retained cache is valid across toolchain
changes.

Point a tool's cache at the workspace cache directory with [env] in .rexec.toml. Two
placeholders are expanded per invocation:

  {remote_cache}   this workspace's remote cache directory
  {remote_state}   this workspace's remote state directory (the worktree's parent)

Python/uv example, which keeps the interpreter environment off the synchronized tree:

  [env]
  UV_CACHE_DIR = "{remote_cache}/uv"
  UV_PROJECT_ENVIRONMENT = "{remote_cache}/python-env"

Other tools follow the same shape, for example CCACHE_DIR, SCCACHE_DIR, CARGO_TARGET_DIR,
GOMODCACHE or GOCACHE. Keep them opt-in per repository: which caches are safe to share
between runs is a project decision.

[env] values reach the remote command only. Nothing from your local environment is
forwarded implicitly; use --env NAME=value for a one-off, and never put a secret in a
committed .rexec.toml.

  rexec path           print this workspace's remote worktree path
  rexec clean          remove the worktree (rebuilt on the next run)
  rexec clean --cache  remove the cache directory
  rexec clean --all    remove both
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

Each history record carries:

  invocation_id     correlation key shared with diagnostics.log
  started_at, ts    start and completion times, RFC 3339
  duration_ms       total invocation duration
  version           the rexec build that wrote the record
  workspace_id      stable per-checkout identifier
  host              the ssh alias
  mode              remote
  command_mode      argv or shell
  argv              redacted effective command summary after parallelism rewriting
  rel_dir           your directory relative to the repository root
  sync_passes       rsync passes convergence needed
  sync_ms           synchronization duration
  converge_ms       worker compatibility and tool convergence duration
  tools_warm        declared tools reused from a published receipt
  tools_installed   declared tools acquired by this invocation
  cpus_detected     remote logical CPUs, 0 when detection did not run or failed
  jobs_effective    the value exported as REXEC_JOBS, 0 when none was
  parallel_injected whether the argv was rewritten with a concurrency option
  exec_ms           command duration
  phase             last pipeline phase reached, or complete
  reason            bounded single-line diagnostic when rexec records an error
  remote_execution  not-started, started or possibly-started
  command_exit_code requested command status; null when no result is known
  outcome           correlated reason that disambiguates exit_code
  pull_outcome      artifact-retrieval reason, separate from outcome
  preflight_ms      remote availability-check duration
  lock_wait_ms      workspace-lock acquisition duration
  exit_code         the status rexec returned
  failure_kind      rexec-level failure class; empty when only your command failed
  artifacts         the --pull paths requested
  pull_ms           artifact retrieval duration

Records and diagnostics.log retain no command argument values, shell source, environment
values, command output, file contents or credentials.

Configuration, in either TOML file:

  [logging]
  enabled = true              write the log at all; false creates no .rexec/ directory
  history_max_bytes = 5242880 rotate history.jsonl to history.jsonl.1 past this size

history_max_bytes does not rotate diagnostics.log; that file remains append-only.
If configuration itself is invalid, rexec cannot trust its logging setting and uses the
built-in best-effort default while recording the configuration failure.

The directory never leaves this machine: .rexec/ is a mandatory rsync exclusion beside
.git/, so no configuration can push it to the remote worktree, and its own .gitignore
keeps it out of git status.

Logging is best-effort and can never fail a command. If the log cannot be written — an
unwritable repository, a full disk — the run proceeds exactly as it would have, and the
reason is reported only under -v.

To diagnose a failure, select its history record and use invocation_id to find every
matching line in diagnostics.log. The reason and phase fields classify common failures
without requiring the diagnostic file.
`

func topicExitCodes() string {
	return fmt.Sprintf(`EXIT CODES

rexec propagates your command's exit status unchanged, so a failing test suite looks
exactly as it would locally. The statuses below are rexec's own, chosen to sit outside the
ranges programs and shells normally use.

%s
Notes:

  * A non-zero status from your command is a result, not a rexec failure: rexec never
    re-runs a command locally because it failed, which would hide a real remote defect.
  * A command missing on the remote host exits 127, exactly as a shell would report it.
    rexec adds a diagnostic and, when the command is a declared provisioning requirement,
    suggests rexec setup.
  * %d means the connection failed after the command may have started. Completion is
    unknown, so rexec neither claims success nor re-runs the command locally.
  * %d is used only when the command itself succeeded. If the command failed and --pull
    also failed, the command's status is kept and both problems are reported.
`, exitCodeTable(), remote.ExitTransportAfterStart, remote.ExitArtifactFailure)
}
