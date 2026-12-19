package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/L3DigitalNet/rexec/internal/config"
	"github.com/L3DigitalNet/rexec/internal/workspace"
)

// `rexec config init` writes the one configuration file this release has, and
// `rexec help config` prints the same bytes. Keeping a single copy is what makes
// the generated file trustworthy as documentation, and it is why
// TestConfigTemplatesParse loads the template through internal/config: a
// template that drifted from the parser would hand the user a file rexec itself
// rejects.
//
// There is deliberately no user-level template any more. Schema 1 makes the
// repository root file plus compiled defaults the whole of effective
// configuration, so a second scaffolded file would advertise an authority that
// no longer exists (DR-001, FR-016).

const configDirPerm fs.FileMode = 0o750

// configFilePerm keeps a written configuration readable by its owner only. The
// file is normally world-readable once committed, but rexec has no business
// creating it that way: git records no permission beyond the execute bit, so
// nothing downstream depends on the mode here.
const configFilePerm fs.FileMode = 0o600

// rootConfigTemplate is the annotated schema-1 root configuration.
//
// A new project requests no Debian packages and excludes common sensitive files.
// Keep those choices explicit so omitted keys in existing files retain their meaning.
const rootConfigTemplate = `# rexec repository configuration (.rexec.toml), committed with the repository.
#
# This is the only configuration rexec reads. It must be a regular file at the
# repository's Git root; there is no user-level file, no parent-directory lookup and
# no .rexecignore. Every command runs on the worker: rexec has no local execution path.
#
# Run "rexec config show" to see the effective values, or "rexec help config" for this
# reference without a file.

# schema: the configuration generation. Exactly 1 is accepted; a different value is
# rejected rather than interpreted.
schema = 1

[remote]

# host: the ssh alias of the worker, exactly as it appears in ~/.ssh/config. rexec
# passes it to ssh verbatim and never duplicates hostname, user, port or key settings.
# Worker directories are reported by the worker itself and cannot be declared here.
# "rexec" is also the compiled default; the line is written out so the destination is
# greppable, and a different alias is declared exactly here.
host = "rexec"

[ssh]

# batch_mode must stay true: a worker that would prompt for a password has to fail fast
# instead of hanging an unattended invocation.
#batch_mode = true

# connect_timeout_seconds (1-600), server_alive_interval_seconds (1-3600) and
# server_alive_count_max (1-255) bound the connection. Zero and negative values mean
# "disabled" to OpenSSH and are rejected.
#connect_timeout_seconds = 5
#server_alive_interval_seconds = 15
#server_alive_count_max = 3

[routing]

# rexec matches nothing against these entries and enforces no rule from them: the table
# is descriptive only, printed verbatim by "rexec routing" so a reader can see which
# commands the repository intends for the worker and which must stay local, and why.
#[[routing.remote]]
#command = "make go-check"
#reason = "run the Go checks on the worker to free local CPU"
#
#[[routing.local]]
#command = "git ..."
#reason = "mutates authoritative Git state"

[tools]

# The exact tool environment every invocation converges before the command starts.
# Versions are exact: a floating version, a range or a missing version is rejected.
#
# The pinned mise core names are used unqualified:
#go = "1.26.5"
#python = "3.14.0"
#node = "24.4.0"
#
# Everything else needs an explicit backend-qualified identity; registry shorthand is
# not accepted. Each backend states the integrity it can actually prove: aqua declares
# the native mechanism it expects, github takes that or a checksum, and http always
# needs a checksum. These sub-tables must come after the unqualified keys above.
#[tools."aqua:cli/cli"]
#version = "2.62.0"
#verify = "cosign"
#
#[tools."github:BurntSushi/ripgrep"]
#version = "14.1.1"
#checksum = "sha256:0000000000000000000000000000000000000000000000000000000000000000"

# A pipx Git source requires a full 40-hex commit, its installed distribution
# name/version and console command, plus exact python and astral-sh/uv tools.
# The uv declaration can use github with a real artifact checksum or aqua with
# observed native verification. Replace the placeholder checksum before use.
#[tools."github:astral-sh/uv"]
#version = "0.12.3"
#checksum = "sha256:0000000000000000000000000000000000000000000000000000000000000000"
#
#[tools."pipx:git+https://example.invalid/tools/example-cli.git"]
#version = "0123456789abcdef0123456789abcdef01234567"
#package = "example-cli"
#package_version = "5.29.0"
#executable = "example-cli"
#
#[tools."http:mytool"]
#version = "1.2.3"
#url = "https://example.invalid/mytool-1.2.3.tar.gz"
#checksum = "sha256:0000000000000000000000000000000000000000000000000000000000000000"

[env]

# Environment for the remote command only; nothing from your local environment is
# forwarded implicitly. {remote_state} and {remote_cache} expand to this workspace's
# worker directory and the worker's shared cache.
#
# .venv is already excluded from every transfer and excluded paths survive sync, so no
# redirect is needed for that. Putting the environment in {remote_state} keeps it beside
# the mirror, where it survives a plain "rexec clean"; "clean --cache" and "--all" still
# remove it. Caution: with UV_PROJECT_ENVIRONMENT set, "uv sync" never creates .venv in
# the mirror, so scripts that run .venv/bin/<tool> by path fail remotely — repositories
# that invoke tools that way should leave this key unset.
#UV_CACHE_DIR = "{remote_cache}/uv"
#UV_PROJECT_ENVIRONMENT = "{remote_state}/python-env"
#
# Never put a secret here: this file is committed.

[sync]

# exclude: extra rsync exclude patterns, applied after the mandatory .git and .rexec/
# rules and the built-in defaults. This is the only configured exclusion authority.
# Review this list before the first sync. .env.* also matches .env.example.
# Git-ignored files can transfer. Run "rexec preview" to check the paths.
exclude = [
  ".env", ".env.*", ".netrc", ".npmrc", ".ssh/", "*.key", "*.pem",
  "id_rsa", "id_dsa", "id_ecdsa", "id_ecdsa_sk", "id_ed25519", "id_ed25519_sk",
]

# preserve: exact repository-relative paths withheld from the sender and protected from
# receiver deletion, so worker-generated state remains when the path is absent locally.
# Unlike exclude, which is perishable when its local parent disappears, preserve keeps
# the named worker path. Do not use patterns here.
#preserve = ["build/go-verify.stamp"]

# max_passes: how many convergence passes may run while waiting for the source tree to
# stop changing. Exceeding it fails without starting the command.
#max_passes = 3

# lock_wait: wait for another rexec invocation on the same workspace to finish. false
# fails immediately instead; --no-wait forces false for one invocation.
#lock_wait = true

# git_context: materialize a sanitized, disposable Git context inside the mirror so remote commands
# can read history, refs and the index — what a whole-repository verification gate needs.
# Off by default: it costs a one-time transfer of the object store. Nothing that carries
# credentials is sent, and a replacement write (commit, reset, gc) is discarded on the next
# sync. This repository's workspaces share that context's object store by hardlink, never
# another repository's context and never your local checkout, so an in-place modification of
# a shared object is repaired, per workspace, only by re-materializing that workspace with a
# current client (rexec clean --all for a released pre-v0.6.0 client); a modification-time-
# only or ownership-only difference is repaired by no materialization and clears only once
# every entry naming the drifted inode, including the context reference via rexec reclaim,
# is removed. See rexec help git-context.
#git_context = true

[execution]

# auto_parallel: rewrite recognized commands (make, ninja, cmake --build, pytest) to use
# the worker's CPU count. A concurrency option you pass yourself always wins.
#auto_parallel = true

# jobs: fixed job count exported as REXEC_JOBS. Omit it to use the worker's effective
# CPU count. --jobs N overrides this for one invocation.
#jobs = 24

[logging]

# enabled: write the repository-local execution record under <repo>/.rexec:
# history.jsonl, one JSON record per invocation, and diagnostics.log, appended
# correlated diagnostics. The directory ignores itself and is never synchronized.
# Records hold no environment values, argument values, command output or file contents.
#enabled = true

# history_max_bytes: rotate history.jsonl once it grows past this size. Exactly one
# previous generation is kept. Diagnostics are append-only and are not rotated.
#history_max_bytes = 5242880

[provision.debian]

# packages: Debian packages that "rexec setup" may install on the worker. They are the
# only packages any rexec mode will ever install, they are installed with typed
# non-interactive apt, and no other command touches them. Upgrading mise, the baseline
# commands or the worker operating system is an operator procedure, never a rexec one.
#
# Omitted, this is the compiled worker baseline. A declared list REPLACES that baseline
# rather than extending it, so declaring one package converges exactly that package —
# which is how a repository deliberately narrows its worker.
# Start without package requests. For example, change [] to ["cmake", "ninja-build"].
packages = []

# additional_packages: extend whichever list applies above. When packages is omitted,
# these are added to the compiled baseline; when packages is declared (even empty),
# these are added to that replacement list. Overlap with the compiled baseline is
# ignored, but repeat names within or across declared lists are rejected. Package names
# follow Debian policy: at least two characters, starting with a lower-case letter or
# digit, then lower-case letters, digits, '+', '.' or '-'.
#additional_packages = ["libfoo-dev"]

[project]

# executables: bare command names this repository expects to find on the worker's PATH.
# "rexec doctor" resolves each one under the same PATH a command runs with, and a run
# refuses to start when one is missing, so a missing tool is a readiness verdict instead
# of an exit 127 partway through a build. rexec never installs them: name each entry in
# [tools], in [provision.debian] packages, or in the worker baseline, and declare it here
# so its absence is caught early. Each entry is one bare name — no path separator, no
# leading "-", no whitespace, no duplicates.
#executables = ["bats", "npm"]

[project.requirements]

# Paths whose absence "rexec doctor" and "rexec setup --check" report, each with a
# remedy. A path is relative to the mirror, or begins with {remote_state}/ or
# {remote_cache}/ — the same placeholders [env] expands — to name a dependency root
# beside the mirror or in the worker's shared cache, so an environment redirected
# with UV_PROJECT_ENVIRONMENT above can be declared here too. A placeholder anywhere
# else in the path is rejected. The remedy is display text: rexec prints it and never
# parses, expands or executes it, and cleanup that removes one of these paths says so
# before removing anything ("{remote_cache}" paths are shared state no clean removes).
#".venv" = "rexec -- uv sync"
#"{remote_state}/python-env" = "rexec -- uv sync"
`

// cmdConfigInitTarget implements `rexec config init`.
//
// It writes only the root `.rexec.toml` and replaces an existing file only with
// --force, so a carefully tuned configuration cannot be lost to a mistyped
// command (FR-016, AW-005).
func cmdConfigInitTarget(inv targetInvocation) (int, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return statusClientOrCancelled, fmt.Errorf("determine working directory: %w", err)
	}
	ws, err := workspace.Discover(cwd)
	if err != nil {
		return statusClientOrCancelled, err
	}
	target := filepath.Join(ws.Root, config.RootFileName)
	if err := writeConfigTemplate(target, rootConfigTemplate, inv.opts.configForce); err != nil {
		return statusClientOrCancelled, err
	}
	fmt.Printf("wrote %s\n", target)
	fmt.Println("review the worker and exclusions, then run: rexec preview")
	return 0, nil
}

// writeConfigTemplate writes content to path, refusing to replace an existing
// file unless force is set. Symbolic links are always refused: configuration
// scaffolding must never follow a link and overwrite its target.
//
// The refusal is the point: the file may hold a carefully tuned configuration,
// and silently overwriting it would be unrecoverable, so the caller must say so
// explicitly.
func writeConfigTemplate(path, content string, force bool) error {
	info, err := os.Lstat(path)
	switch {
	case err == nil && info.Mode()&os.ModeSymlink != 0:
		return fmt.Errorf("%s is a symbolic link; refusing to overwrite it", path)
	case err == nil && !force:
		return fmt.Errorf("%s already exists; pass --force to overwrite it", path)
	case err != nil && !errors.Is(err, os.ErrNotExist):
		return fmt.Errorf("inspect %s: %w", path, err)
	}
	if dir := filepath.Dir(path); dir != "." {
		if err := os.MkdirAll(dir, configDirPerm); err != nil {
			return fmt.Errorf("create %s: %w", dir, err)
		}
	}
	if !force {
		return createConfigTemplate(path, content)
	}
	return replaceConfigTemplate(path, content)
}

// createConfigTemplate uses O_EXCL so a file or link appearing after Lstat is
// refused instead of overwritten or followed.
func createConfigTemplate(path, content string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, configFilePerm) // #nosec G304 -- path is the selected config target.
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("%s already exists; pass --force to overwrite it", path)
		}
		return fmt.Errorf("create %s: %w", path, err)
	}
	// closed guards against a second Close from the cleanup path; complete
	// distinguishes "wrote the whole file" from every error return, which must
	// leave no half-written config behind.
	closed, complete := false, false
	defer func() {
		if !closed {
			_ = f.Close()
		}
		if !complete {
			_ = os.Remove(path)
		}
	}()
	if _, err := f.WriteString(content); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	// Closed explicitly rather than only in the defer: a buffered write can fail
	// at close time, and a deferred close has nowhere to report it.
	closed = true
	if err := f.Close(); err != nil {
		return fmt.Errorf("close %s: %w", path, err)
	}
	complete = true
	return nil
}

// replaceConfigTemplate writes beside the destination and renames over it.
// Rename replaces a raced symbolic link itself rather than opening its target.
func replaceConfigTemplate(path, content string) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".rexec-config-*")
	if err != nil {
		return fmt.Errorf("create temporary config beside %s: %w", path, err)
	}
	tmp := f.Name()
	// Once the rename succeeds the temporary name no longer exists, so removing
	// it would fail; renamed suppresses that, and closed prevents a second Close.
	closed, renamed := false, false
	defer func() {
		if !closed {
			_ = f.Close()
		}
		if !renamed {
			_ = os.Remove(tmp)
		}
	}()
	if err := f.Chmod(configFilePerm); err != nil {
		return fmt.Errorf("set permissions on temporary config for %s: %w", path, err)
	}
	if _, err := f.WriteString(content); err != nil {
		return fmt.Errorf("write temporary config for %s: %w", path, err)
	}
	closed = true
	if err := f.Close(); err != nil {
		return fmt.Errorf("close temporary config for %s: %w", path, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("replace %s: %w", path, err)
	}
	renamed = true
	return nil
}
