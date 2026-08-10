// Package config loads and validates rexec's typed TOML configuration.
//
// Two surfaces live here during the v0.2 transition. Root/LoadRoot (root.go,
// rootload.go, tools.go, errors.go) is the target authority: one regular
// schema-1 .rexec.toml at the Git root, plus compiled defaults, and nothing
// else. Config/Load below is the v0.1 layered surface — built-in defaults, the
// user config (~/.config/rexec/config.toml), then the repository config — kept
// only until the lifecycle and management cutover consumes Root; it is not the
// authority for any target behavior and gains no new fields.
package config

// Config is the fully merged rexec configuration used by every other
// package. Values are concrete (never pointers): callers never need to
// distinguish "unset" from "zero value" once Load has merged all layers.
type Config struct {
	// Host is the SSH alias for the remote execution target (e.g. "rexec").
	// It SHALL be exactly the configured SSH alias; hostname/IP/user/key
	// details stay in ~/.ssh/config (spec §14.1).
	Host string

	// RemoteStateRoot is the remote directory rexec uses for per-workspace
	// state (locks, workspace metadata).
	RemoteStateRoot string

	// RemoteCacheRoot is the remote directory rexec uses for caches shared
	// across workspaces on the remote host.
	RemoteCacheRoot string

	// MaxSyncPasses bounds the number of rsync convergence passes before
	// sync is considered failed (spec §9.7).
	MaxSyncPasses int

	// LockWait selects whether rexec blocks on a held workspace lock
	// (true) or fails fast (false).
	LockWait bool

	// FallbackToLocal selects whether a failed remote-availability
	// preflight falls back to local execution instead of failing outright.
	FallbackToLocal bool

	SSH       SSHConfig
	Execution ExecutionConfig

	// Env holds [env] placeholder values (e.g. "{remote_cache}/uv") applied
	// to the remote command environment. Placeholders are left intact by
	// Load/merge and are only expanded by ExpandRemote, since expansion
	// requires the resolved remote cache/state directories that depend on
	// workspace identity.
	Env map[string]string

	// SyncExclude is the union of user- and repo-level rsync exclude
	// patterns, in first-seen order. It supplements, and never replaces,
	// the mandatory excludes (.git/, spec §9.3 defaults, .rexecignore)
	// assembled by internal/sync.
	SyncExclude []string

	Provision ProvisionConfig

	// Logging controls the repository-local execution log written under
	// <repo>/.rexec (internal/runlog).
	Logging LoggingConfig
}

// LoggingConfig controls rexec's repository-local execution log.
//
// The log records what rexec did, never what it saw: no environment values,
// command output or file contents. It is on by default because its value is
// mostly retrospective — the run whose history you want is always one that
// has already happened — and it is repository-local, self-ignoring and
// bounded, so enabling it by default costs a developer nothing.
type LoggingConfig struct {
	// Enabled selects whether <repo>/.rexec is created and written at all.
	// When false, rexec touches nothing.
	Enabled bool

	// HistoryMaxBytes is the size at which history.jsonl is rotated to
	// history.jsonl.1. A non-positive value selects the built-in default.
	HistoryMaxBytes int64
}

// DefaultHistoryMaxBytes is the built-in rotation threshold for
// history.jsonl, mirrored by runlog.DefaultHistoryMaxBytes. It lives here
// too so that Defaults() is complete on its own and configuration does not
// depend on the package that consumes it.
const DefaultHistoryMaxBytes int64 = 5 << 20

// SSHConfig controls the OpenSSH client options rexec applies to every
// remote invocation (spec §14.1, §27 SSH behavior).
type SSHConfig struct {
	// BatchMode forces ssh -o BatchMode=yes, disabling interactive prompts.
	BatchMode bool

	ConnectTimeoutSeconds      int
	ServerAliveIntervalSeconds int
	ServerAliveCountMax        int
}

// ExecutionConfig controls automatic parallelism injection (spec §11.9).
type ExecutionConfig struct {
	// AutoParallel enables detection-based -j/--parallel/-n injection for
	// recognized build/test commands.
	AutoParallel bool

	// Jobs is the configured job count. Zero means unset: callers fall
	// back to remote CPU-count detection (internal/parallel.EffectiveJobs).
	Jobs int
}

// ProvisionConfig declares remote setup prerequisites (spec §14.2, §14.3).
// It intentionally excludes any arbitrary-shell escape hatch; requirements
// are typed package/tool declarations only.
type ProvisionConfig struct {
	// Enabled selects whether `rexec setup`/preflight provisioning runs
	// at all.
	Enabled bool

	// Fedora and Debian declare system packages per host family. Both may be
	// populated at once: a configuration shared across machines names the
	// packages for each family, and the provisioner selects the list matching
	// the detected remote OS rather than failing on the other one.
	Fedora FedoraProvision
	Debian DebianProvision

	// Tools declares shared tool requirements keyed by tool name. Declarations
	// are merged in layer order, and the first declaration of a name wins so a
	// repository cannot weaken a user-wide baseline probe.
	Tools map[string]ToolRequirement
}

// FedoraProvision declares Fedora system packages required on the remote
// host, from the [provision.fedora] table.
type FedoraProvision struct {
	// Packages is the union of user- and repo-declared packages, in
	// first-seen order (repo extends the user baseline; it never removes
	// packages the user declared).
	Packages []string
}

// DebianProvision declares Debian/Ubuntu system packages required on the
// remote host, from the [provision.debian] table. Package names are apt
// package names; they are merged with the same ordered-union semantics as
// [FedoraProvision.Packages].
type DebianProvision struct {
	// Packages is the union of user- and repo-declared packages, in
	// first-seen order (repo extends the user baseline; it never removes
	// packages the user declared).
	Packages []string
}

// ToolRequirement is a minimal, typed tool prerequisite: a probe command
// used to check whether the tool is already present. It deliberately has
// no arbitrary-shell field; see spec §14.3 (no sudo_command escape hatch).
type ToolRequirement struct {
	// Probe is the command run on the remote host to check whether the
	// tool is already installed (exit 0 => satisfied).
	Probe string
}

// Defaults returns rexec's built-in configuration, matching the values in
// spec §14.1's recommended baseline. It is the base layer that Load merges
// user and repository configuration on top of.
func Defaults() Config {
	return Config{
		Host:            "rexec",
		RemoteStateRoot: "~/.local/state/rexec",
		RemoteCacheRoot: "~/.cache/rexec",
		MaxSyncPasses:   3,
		LockWait:        true,
		FallbackToLocal: true,
		SyncExclude:     nil,
		Env:             nil,
		SSH: SSHConfig{
			BatchMode:                  true,
			ConnectTimeoutSeconds:      5,
			ServerAliveIntervalSeconds: 15,
			ServerAliveCountMax:        3,
		},
		Execution: ExecutionConfig{
			AutoParallel: true,
			Jobs:         0, // unset -> dynamic detection
		},
		Provision: ProvisionConfig{
			Enabled: true,
		},
		Logging: LoggingConfig{
			Enabled:         true,
			HistoryMaxBytes: DefaultHistoryMaxBytes,
		},
	}
}
