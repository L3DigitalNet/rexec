package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/L3DigitalNet/remote-execution/internal/remote"
	"github.com/L3DigitalNet/remote-execution/internal/workspace"
)

// The two templates below are the single source of the configuration reference:
// `rexec config init` writes them and `rexec help config` prints them. Keeping
// one copy is what makes the generated file trustworthy as documentation, and it
// is why TestConfigTemplatesParse loads both through internal/config — a
// template that drifts from the parser would hand the user a file that rexec
// itself rejects.
//
// Every key appears with its built-in default and a one-line explanation. The
// user template activates only `host`, because a fresh install must select its
// target; the repository template leaves every override commented out.

const configDirPerm fs.FileMode = 0o750

// configFilePerm keeps a written configuration readable by its owner only. The
// repository file is normally world-readable once committed, but rexec has no
// business creating it that way: git records no permission beyond the execute
// bit, so nothing downstream depends on the mode here.
const configFilePerm fs.FileMode = 0o600

const userConfigTemplate = `# rexec user configuration.
#
# Location: ~/.config/rexec/config.toml
#           ($XDG_CONFIG_HOME/rexec/config.toml when that variable is set)
#
# Precedence: built-in defaults < this file < <repo>/.rexec.toml < command-line options.
# Every key below is optional. Commented keys show the built-in default; uncomment to
# change one. Run "rexec help config" for the same reference without a file.

[default]

# host: the ssh alias to run on, exactly as it appears in ~/.ssh/config. rexec passes it
# to ssh verbatim and never duplicates hostname, user, port or key settings.
host = "rexec"

# remote_state_root: where the synchronized worktree lives on the remote host. A leading
# ~ is the remote ssh user's home directory.
#remote_state_root = "~/.local/state/rexec"

# remote_cache_root: where this workspace's remote caches live, deliberately outside the
# worktree so synchronization never deletes them.
#remote_cache_root = "~/.cache/rexec"

# max_sync_passes: how many extra rsync passes may run while waiting for the source tree
# to stop changing. Exceeding this fails without starting the command.
#max_sync_passes = 3

# lock_wait: wait for another rexec invocation on the same workspace to finish. false
# fails immediately instead; --no-wait forces false for one invocation.
#lock_wait = true

# fallback_to_local: run the command locally when the host is unavailable before the
# command starts. --remote-only refuses fallback for one invocation.
#fallback_to_local = true

[ssh]

# batch_mode: connect with BatchMode=yes so a host that would prompt for a password
# fails fast instead of hanging an unattended run.
#batch_mode = true

# connect_timeout_seconds: ssh ConnectTimeout, bounding how long an offline host costs
# before rexec falls back locally.
#connect_timeout_seconds = 5

# server_alive_interval_seconds / server_alive_count_max: ssh keepalives, so a dropped
# connection during a long command is detected rather than hanging.
#server_alive_interval_seconds = 15
#server_alive_count_max = 3

[execution]

# auto_parallel: rewrite recognized commands (make, ninja, cmake --build, pytest) to use
# the remote CPU count. A concurrency option you pass yourself always wins.
#auto_parallel = true

# jobs: fixed job count exported as REXEC_JOBS. Omit it to use all logical CPUs detected
# on the remote host. --jobs N overrides this for one invocation.
#jobs = 24

[env]

# Remote-command environment entries. Nothing from the local process environment is
# forwarded implicitly. These placeholders expand for the selected workspace.
#UV_CACHE_DIR = "{remote_cache}/uv"
#UV_PROJECT_ENVIRONMENT = "{remote_cache}/python-env"

[sync]

# Extra rsync exclude patterns after the mandatory and built-in rules. Repository-local
# personal rules may instead live in .rexecignore.
#exclude = [".env", ".env.*", "scratch/"]

[logging]

# enabled: write the repository-local execution log under <repo>/.rexec: history.jsonl,
# one JSON record per invocation, and diagnostics.log, appended correlated diagnostics.
# The directory ignores itself and is never synchronized to the remote host. Records
# hold no environment values, command output or file contents.
#enabled = true

# history_max_bytes: rotate history.jsonl to history.jsonl.1 once it grows past this
# size. Exactly one previous generation is kept.
#history_max_bytes = 5242880

[provision]

# enabled: allow "rexec setup" to converge this host. When false, setup refuses to run
# and doctor reports provisioning as disabled.
#enabled = true

[provision.fedora]

# packages: system packages "rexec setup" installs with dnf on Fedora hosts. This is the
# baseline every repository can rely on; a repository may add to it, never remove from it.
#packages = ["rsync", "git", "make", "gcc", "gcc-c++"]

[provision.debian]

# packages: the same baseline for Debian, Ubuntu and other Debian derivatives, installed
# with apt-get. rexec detects the remote distribution and uses only the matching list;
# packages declared for the other family are reported as not applicable, never installed.
#packages = ["rsync", "git", "make", "build-essential"]

[provision.tools]

# Shared tools that must be present, each with a probe command rexec runs to test for it.
# A probe is a command and its arguments (for example "uv --version"), not a shell
# expression: shell metacharacters are rejected with an error rather than executed.
# Tools are probed, never installed: if a probe fails after packages converge, setup
# reports it so you can install the tool or declare a package that provides it.
#[provision.tools.uv]
#probe = "uv --version"
#
#[provision.tools.python3]
#probe = "python3 --version"
`

const repoConfigTemplate = `# rexec repository configuration (.rexec.toml), committed with the repository.
#
# It overrides the user config for anyone who runs rexec in this repository, and declares
# what this project needs on the remote host. It configures remote execution only: it is
# not a task runner and has no shell escape hatch.
#
# Every key below is optional and commented out. Run "rexec help config" for the full
# reference, or "rexec config init" to write the user-level file.

[remote]

# host: pin this repository to a specific ssh alias. Usually left to the user config.
#host = "rexec"

# The same keys the user config accepts are valid here and override it:
#remote_state_root = "~/.local/state/rexec"
#remote_cache_root = "~/.cache/rexec"
#max_sync_passes = 3
#lock_wait = true
#fallback_to_local = true

[ssh]

# batch_mode: connect with BatchMode=yes so unattended runs never wait for a password.
#batch_mode = true
#connect_timeout_seconds = 5
#server_alive_interval_seconds = 15
#server_alive_count_max = 3

[env]

# Environment for the remote command only; nothing from your local environment is
# forwarded implicitly. {remote_cache} and {remote_state} expand to this workspace's
# remote cache and state directories (see "rexec help caches").
#
# Keeping the uv environment in the cache keeps it out of the synchronized tree, so a
# local .venv is never transferred and the remote one is never deleted by a sync.
#UV_CACHE_DIR = "{remote_cache}/uv"
#UV_PROJECT_ENVIRONMENT = "{remote_cache}/python-env"
#
# Other tools follow the same shape:
#CCACHE_DIR = "{remote_cache}/ccache"
#CARGO_TARGET_DIR = "{remote_cache}/cargo-target"
#
# Never put a secret here: this file is committed.

[sync]

# exclude: extra rsync exclude patterns, applied after the mandatory .git/ rule and the
# built-in defaults. Per-developer rules belong in .rexecignore instead
# (see "rexec help ignore").
#exclude = [".env", ".env.*", "scratch/"]

[execution]

# auto_parallel = true
# jobs = 24

[logging]

# Turn the repository-local execution log off for everyone working in this repository,
# or give it a different rotation threshold.
#enabled = true
#history_max_bytes = 5242880

[provision]

# Permit setup to converge the declared packages and tools. false makes setup refuse
# without contacting the host, while doctor reports provisioning as disabled.
#enabled = true

[provision.fedora]

# packages: Fedora packages this repository needs, added to the user baseline.
#packages = ["cmake", "ninja-build"]

[provision.debian]

# packages: the same requirement spelled for Debian and its derivatives. Declare both
# when the repository must build on either family; only the detected family's list is
# installed.
#packages = ["cmake", "ninja-build"]

[provision.tools]

# Tools this repository needs, each with a probe command: a command and its arguments
# (for example "uv --version"), not a shell expression — metacharacters are rejected.
#[provision.tools.uv]
#probe = "uv --version"
`

// cmdConfigInit implements `rexec config init`.
func cmdConfigInit(_ context.Context, inv invocation) (int, error) {
	path, template, err := configInitTarget(inv.opts.configRepo)
	if err != nil {
		return remote.ExitClientFailure, err
	}
	if err := writeConfigTemplate(path, template, inv.opts.configForce); err != nil {
		return remote.ExitClientFailure, err
	}
	fmt.Printf("wrote %s\n", path)
	fmt.Println("edit it, then run: rexec doctor")
	return 0, nil
}

// configInitTarget resolves which file `config init` writes and with which
// template.
//
// The user-level file deliberately does not require a git repository: the first
// thing someone does with a freshly installed binary is write it, possibly from
// their home directory. Only --repo needs a repository, because only then is
// there a root to write into.
func configInitTarget(repoScope bool) (path, template string, err error) {
	if !repoScope {
		path, err = userConfigPath()
		return path, userConfigTemplate, err
	}

	cwd, err := os.Getwd()
	if err != nil {
		return "", "", fmt.Errorf("determine working directory: %w", err)
	}
	ws, err := workspace.Discover(cwd)
	if err != nil {
		return "", "", err
	}
	return filepath.Join(ws.Root, ".rexec.toml"), repoConfigTemplate, nil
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
