package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/BurntSushi/toml"
)

// rawSection mirrors the scalar fields of a "[default]" or "[remote]" TOML
// table. Every field is a pointer so decoding can distinguish "absent from
// this file" (nil) from "explicitly set to the zero value" (non-nil),
// which merge relies on to avoid letting an unset repo field zero out a
// value the user config already set.
type rawSection struct {
	Host            *string `toml:"host"`
	RemoteStateRoot *string `toml:"remote_state_root"`
	RemoteCacheRoot *string `toml:"remote_cache_root"`
	MaxSyncPasses   *int    `toml:"max_sync_passes"`
	LockWait        *bool   `toml:"lock_wait"`
	FallbackToLocal *bool   `toml:"fallback_to_local"`
}

type rawSSH struct {
	BatchMode                  *bool `toml:"batch_mode"`
	ConnectTimeoutSeconds      *int  `toml:"connect_timeout_seconds"`
	ServerAliveIntervalSeconds *int  `toml:"server_alive_interval_seconds"`
	ServerAliveCountMax        *int  `toml:"server_alive_count_max"`
}

type rawExecution struct {
	AutoParallel *bool `toml:"auto_parallel"`
	Jobs         *int  `toml:"jobs"`
}

type rawSync struct {
	Exclude []string `toml:"exclude"`
}

// rawPackages is the decode target for a per-family package table
// ([provision.fedora], [provision.debian]); both tables have the same shape.
type rawPackages struct {
	Packages []string `toml:"packages"`
}

type rawLogging struct {
	Enabled         *bool  `toml:"enabled"`
	HistoryMaxBytes *int64 `toml:"history_max_bytes"`
}

type rawProvision struct {
	Enabled *bool                      `toml:"enabled"`
	Fedora  *rawPackages               `toml:"fedora"`
	Debian  *rawPackages               `toml:"debian"`
	Tools   map[string]ToolRequirement `toml:"tools"`
}

// rawConfig is the decode target for both the user config and the
// repository config. It accepts both a "[default]" table (used by the
// user config, spec §14.1) and a "[remote]" table (used by the repository
// config, spec §14.2) so either file layout decodes without error; fields
// present in both are merged with "remote" taking precedence within the
// same layer, matching the repo file overriding the user file overall.
type rawConfig struct {
	Default *rawSection `toml:"default"`
	Remote  *rawSection `toml:"remote"`

	SSH       *rawSSH           `toml:"ssh"`
	Execution *rawExecution     `toml:"execution"`
	Env       map[string]string `toml:"env"`
	Sync      *rawSync          `toml:"sync"`
	Logging   *rawLogging       `toml:"logging"`
	Provision *rawProvision     `toml:"provision"`
}

// Load builds the merged rexec configuration: Defaults() overlaid with the
// user config at userPath, then overlaid with the repository config
// (.rexec.toml) at repoRoot. Either path may be empty or point to a file
// that does not exist; missing configuration files are not an error. A
// present-but-malformed TOML file fails with an error naming that file.
func Load(userPath, repoRoot string) (Config, error) {
	cfg := Defaults()

	if userPath != "" {
		raw, err := decodeFile(userPath)
		if err != nil {
			return Config{}, err
		}
		if raw != nil {
			mergeInto(&cfg, *raw)
		}
	}

	if repoRoot != "" {
		repoPath := filepath.Join(repoRoot, ".rexec.toml")
		raw, err := decodeFile(repoPath)
		if err != nil {
			return Config{}, err
		}
		if raw != nil {
			mergeInto(&cfg, *raw)
		}
	}

	if err := validateHost(cfg.Host); err != nil {
		return Config{}, err
	}

	return cfg, nil
}

// decodeFile reads and decodes path as a rawConfig. It returns (nil, nil)
// when path does not exist, since missing configuration files are
// expected, not an error.
func decodeFile(path string) (*rawConfig, error) {
	data, err := os.ReadFile(path) // #nosec G304 -- reading a caller-supplied config path is this function's purpose.
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("config: reading %s: %w", path, err)
	}

	var raw rawConfig
	metadata, err := toml.Decode(string(data), &raw)
	if err != nil {
		return nil, fmt.Errorf("config: parsing %s: %w", path, err)
	}
	if undecoded := metadata.Undecoded(); len(undecoded) > 0 {
		keys := make([]string, 0, len(undecoded))
		for _, key := range undecoded {
			keys = append(keys, key.String())
		}
		return nil, fmt.Errorf("config: parsing %s: unknown configuration key(s): %s", path, strings.Join(keys, ", "))
	}
	return &raw, nil
}

// validateHost rejects values OpenSSH could interpret as command-line options
// instead of the single destination argument rexec intends to provide. An SSH
// destination is one argv element, so other punctuation remains available for
// aliases and user@host destinations.
func validateHost(host string) error {
	if host == "" {
		return errors.New("config: SSH host must not be empty")
	}
	if strings.HasPrefix(host, "-") {
		return fmt.Errorf("config: unsafe SSH host %q: values beginning with '-' are not allowed", host)
	}
	if strings.IndexFunc(host, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		return fmt.Errorf("config: unsafe SSH host %q: whitespace and control characters are not allowed", host)
	}
	return nil
}

// mergeInto overlays raw onto dst, applying only the fields raw actually
// set. Absent fields (nil pointers, nil slices/maps) leave dst untouched,
// so a repo config that only sets a subset of fields never zeroes out
// values the user config already established.
func mergeInto(dst *Config, raw rawConfig) {
	mergeSection(dst, raw.Default)
	mergeSection(dst, raw.Remote)

	if raw.SSH != nil {
		if raw.SSH.BatchMode != nil {
			dst.SSH.BatchMode = *raw.SSH.BatchMode
		}
		if raw.SSH.ConnectTimeoutSeconds != nil {
			dst.SSH.ConnectTimeoutSeconds = *raw.SSH.ConnectTimeoutSeconds
		}
		if raw.SSH.ServerAliveIntervalSeconds != nil {
			dst.SSH.ServerAliveIntervalSeconds = *raw.SSH.ServerAliveIntervalSeconds
		}
		if raw.SSH.ServerAliveCountMax != nil {
			dst.SSH.ServerAliveCountMax = *raw.SSH.ServerAliveCountMax
		}
	}

	if raw.Execution != nil {
		if raw.Execution.AutoParallel != nil {
			dst.Execution.AutoParallel = *raw.Execution.AutoParallel
		}
		if raw.Execution.Jobs != nil {
			dst.Execution.Jobs = *raw.Execution.Jobs
		}
	}

	if len(raw.Env) > 0 {
		if dst.Env == nil {
			dst.Env = make(map[string]string, len(raw.Env))
		}
		for k, v := range raw.Env {
			dst.Env[k] = v
		}
	}

	if raw.Sync != nil && len(raw.Sync.Exclude) > 0 {
		dst.SyncExclude = unionStrings(dst.SyncExclude, raw.Sync.Exclude)
	}

	if raw.Logging != nil {
		if raw.Logging.Enabled != nil {
			dst.Logging.Enabled = *raw.Logging.Enabled
		}
		if raw.Logging.HistoryMaxBytes != nil {
			dst.Logging.HistoryMaxBytes = *raw.Logging.HistoryMaxBytes
		}
	}

	if raw.Provision != nil {
		if raw.Provision.Enabled != nil {
			dst.Provision.Enabled = *raw.Provision.Enabled
		}
		if raw.Provision.Fedora != nil && len(raw.Provision.Fedora.Packages) > 0 {
			dst.Provision.Fedora.Packages = unionStrings(dst.Provision.Fedora.Packages, raw.Provision.Fedora.Packages)
		}
		if raw.Provision.Debian != nil && len(raw.Provision.Debian.Packages) > 0 {
			dst.Provision.Debian.Packages = unionStrings(dst.Provision.Debian.Packages, raw.Provision.Debian.Packages)
		}
		if len(raw.Provision.Tools) > 0 {
			if dst.Provision.Tools == nil {
				dst.Provision.Tools = make(map[string]ToolRequirement, len(raw.Provision.Tools))
			}
			for name, req := range raw.Provision.Tools {
				if _, exists := dst.Provision.Tools[name]; exists {
					continue
				}
				dst.Provision.Tools[name] = req
			}
		}
	}
}

// mergeSection applies the non-nil scalar fields of sec onto dst.
func mergeSection(dst *Config, sec *rawSection) {
	if sec == nil {
		return
	}
	if sec.Host != nil {
		dst.Host = *sec.Host
	}
	if sec.RemoteStateRoot != nil {
		dst.RemoteStateRoot = *sec.RemoteStateRoot
	}
	if sec.RemoteCacheRoot != nil {
		dst.RemoteCacheRoot = *sec.RemoteCacheRoot
	}
	if sec.MaxSyncPasses != nil {
		dst.MaxSyncPasses = *sec.MaxSyncPasses
	}
	if sec.LockWait != nil {
		dst.LockWait = *sec.LockWait
	}
	if sec.FallbackToLocal != nil {
		dst.FallbackToLocal = *sec.FallbackToLocal
	}
}

// unionStrings appends elements of add to base that are not already
// present in base, preserving first-seen order. Used for sync excludes
// and per-family provisioning packages, which extend across layers rather
// than replace.
func unionStrings(base, add []string) []string {
	seen := make(map[string]struct{}, len(base)+len(add))
	for _, v := range base {
		seen[v] = struct{}{}
	}
	out := base
	for _, v := range add {
		if _, ok := seen[v]; ok {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	return out
}

// ExpandRemote expands the "{remote_cache}" and "{remote_state}"
// placeholders in v with remoteCacheDir and remoteStateDir respectively.
// [env] values keep placeholders intact through Load/merge; callers expand
// them only once the workspace-specific remote cache/state directories are
// known (spec §14.2 [env] example).
func ExpandRemote(v, remoteCacheDir, remoteStateDir string) string {
	r := strings.NewReplacer(
		"{remote_cache}", remoteCacheDir,
		"{remote_state}", remoteStateDir,
	)
	return r.Replace(v)
}
