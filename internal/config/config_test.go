package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

// writeFile writes content to a new file under dir and returns its path.
func writeFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("writing %s: %v", path, err)
	}
	return path
}

func TestLoad_DefaultsOnly(t *testing.T) {
	dir := t.TempDir()
	// Neither file exists: missing configuration files are not an error,
	// and Load must return exactly Defaults().
	got, err := Load(filepath.Join(dir, "missing-user.toml"), dir)
	if err != nil {
		t.Fatalf("Load: unexpected error: %v", err)
	}
	want := Defaults()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Load() = %+v, want Defaults() %+v", got, want)
	}
}

func TestLoad_UserOnly(t *testing.T) {
	dir := t.TempDir()
	userPath := writeFile(t, dir, "config.toml", `
[default]
host = "other-host"
max_sync_passes = 5

[ssh]
connect_timeout_seconds = 10

[execution]
jobs = 4

[sync]
exclude = ["build/"]
`)

	got, err := Load(userPath, dir) // repoRoot has no .rexec.toml
	if err != nil {
		t.Fatalf("Load: unexpected error: %v", err)
	}

	if got.Host != "other-host" {
		t.Errorf("Host = %q, want %q", got.Host, "other-host")
	}
	if got.MaxSyncPasses != 5 {
		t.Errorf("MaxSyncPasses = %d, want 5", got.MaxSyncPasses)
	}
	if got.SSH.ConnectTimeoutSeconds != 10 {
		t.Errorf("SSH.ConnectTimeoutSeconds = %d, want 10", got.SSH.ConnectTimeoutSeconds)
	}
	if got.Execution.Jobs != 4 {
		t.Errorf("Execution.Jobs = %d, want 4", got.Execution.Jobs)
	}
	if !reflect.DeepEqual(got.SyncExclude, []string{"build/"}) {
		t.Errorf("SyncExclude = %v, want [build/]", got.SyncExclude)
	}
	// Fields the user file did not set must retain their default values.
	if got.RemoteStateRoot != Defaults().RemoteStateRoot {
		t.Errorf("RemoteStateRoot = %q, want default %q", got.RemoteStateRoot, Defaults().RemoteStateRoot)
	}
	if got.SSH.BatchMode != Defaults().SSH.BatchMode {
		t.Errorf("SSH.BatchMode = %v, want default %v", got.SSH.BatchMode, Defaults().SSH.BatchMode)
	}
}

func TestLoad_RepoOnly(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, ".rexec.toml", `
[remote]
host = "repo-host"

[env]
UV_CACHE_DIR = "{remote_cache}/uv"

[sync]
exclude = [".env", "scratch/"]

[provision.fedora]
packages = ["git"]
`)

	got, err := Load(filepath.Join(dir, "missing-user.toml"), dir)
	if err != nil {
		t.Fatalf("Load: unexpected error: %v", err)
	}

	if got.Host != "repo-host" {
		t.Errorf("Host = %q, want %q", got.Host, "repo-host")
	}
	if got.Env["UV_CACHE_DIR"] != "{remote_cache}/uv" {
		t.Errorf("Env[UV_CACHE_DIR] = %q, want placeholder kept intact", got.Env["UV_CACHE_DIR"])
	}
	wantExclude := []string{".env", "scratch/"}
	if !reflect.DeepEqual(got.SyncExclude, wantExclude) {
		t.Errorf("SyncExclude = %v, want %v", got.SyncExclude, wantExclude)
	}
	if !reflect.DeepEqual(got.Provision.Fedora.Packages, []string{"git"}) {
		t.Errorf("Provision.Fedora.Packages = %v, want [git]", got.Provision.Fedora.Packages)
	}
	// Defaults not touched by the repo file must remain.
	if got.MaxSyncPasses != Defaults().MaxSyncPasses {
		t.Errorf("MaxSyncPasses = %d, want default %d", got.MaxSyncPasses, Defaults().MaxSyncPasses)
	}
}

func TestLoad_UserAndRepoPrecedence(t *testing.T) {
	dir := t.TempDir()
	userPath := writeFile(t, dir, "config.toml", `
[default]
host = "user-host"
max_sync_passes = 7
lock_wait = false

[ssh]
connect_timeout_seconds = 9

[sync]
exclude = ["user-only/"]
`)
	writeFile(t, dir, ".rexec.toml", `
[remote]
host = "repo-host"

[sync]
exclude = ["repo-only/", "user-only/"]
`)

	got, err := Load(userPath, dir)
	if err != nil {
		t.Fatalf("Load: unexpected error: %v", err)
	}

	// Repo wins for the field it sets.
	if got.Host != "repo-host" {
		t.Errorf("Host = %q, want repo value %q", got.Host, "repo-host")
	}
	// Repo does not set max_sync_passes or lock_wait: user values must
	// survive, not fall back to Defaults().
	if got.MaxSyncPasses != 7 {
		t.Errorf("MaxSyncPasses = %d, want user value 7 (repo must not zero it out)", got.MaxSyncPasses)
	}
	if got.LockWait != false {
		t.Errorf("LockWait = %v, want user value false (repo must not zero it out)", got.LockWait)
	}
	// Repo does not set ssh.connect_timeout_seconds: user value survives.
	if got.SSH.ConnectTimeoutSeconds != 9 {
		t.Errorf("SSH.ConnectTimeoutSeconds = %d, want user value 9", got.SSH.ConnectTimeoutSeconds)
	}
	// sync.exclude is a union across layers, de-duplicated, first-seen order.
	wantExclude := []string{"user-only/", "repo-only/"}
	if !reflect.DeepEqual(got.SyncExclude, wantExclude) {
		t.Errorf("SyncExclude = %v, want %v", got.SyncExclude, wantExclude)
	}
}

func TestLoad_MalformedTOML(t *testing.T) {
	dir := t.TempDir()
	userPath := writeFile(t, dir, "config.toml", `this is not valid toml [[[`)

	_, err := Load(userPath, dir)
	if err == nil {
		t.Fatal("Load: expected error for malformed TOML, got nil")
	}
	if got := err.Error(); !contains(got, userPath) {
		t.Errorf("Load error %q does not name the malformed file %q", got, userPath)
	}
}

func TestLoad_MalformedRepoTOML(t *testing.T) {
	dir := t.TempDir()
	repoPath := writeFile(t, dir, ".rexec.toml", `[env`)

	_, err := Load(filepath.Join(dir, "missing-user.toml"), dir)
	if err == nil {
		t.Fatal("Load: expected error for malformed repo TOML, got nil")
	}
	if got := err.Error(); !contains(got, repoPath) {
		t.Errorf("Load error %q does not name the malformed file %q", got, repoPath)
	}
}

func TestLoad_RejectsUnknownKeys(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		toml string
		want string
	}{
		{
			name: "misspelled scalar",
			toml: "[default]\nhots = \"worker\"\n",
			want: "default.hots",
		},
		{
			name: "unknown table",
			toml: "[artifact]\nenabled = true\n",
			want: "artifact",
		},
		{
			name: "unknown dynamic tool field",
			toml: "[provision.tools.uv]\nprobe = \"uv --version\"\ninstall = \"curl example.invalid\"\n",
			want: "provision.tools.uv.install",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			path := writeFile(t, dir, "config.toml", tc.toml)

			_, err := Load(path, dir)
			if err == nil {
				t.Fatal("Load accepted an unknown configuration key")
			}
			for _, want := range []string{path, "unknown configuration key", tc.want} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("Load error %q does not contain %q", err, want)
				}
			}
		})
	}
}

func TestLoad_RejectsUnsafeSSHHosts(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		host string
	}{
		{name: "empty", host: ""},
		{name: "option", host: "-oProxyCommand=touch /tmp/rexec-owned"},
		{name: "option terminator", host: "--"},
		{name: "space", host: "worker -v"},
		{name: "newline", host: "worker\nother"},
		{name: "delete", host: "worker\x7fother"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			path := writeFile(t, dir, "config.toml", "[default]\nhost = "+strconv.Quote(tc.host)+"\n")

			_, err := Load(path, dir)
			if err == nil {
				t.Fatalf("Load accepted unsafe SSH host %q", tc.host)
			}
			if !strings.Contains(err.Error(), "SSH host") {
				t.Errorf("Load error %q does not identify the SSH host", err)
			}
		})
	}
}

func TestLoad_AcceptsAtomicSSHDestinations(t *testing.T) {
	t.Parallel()

	for _, host := range []string{"worker", "build_agent", "user@worker.example", "192.0.2.1", "[2001:db8::1]"} {
		t.Run(host, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			path := writeFile(t, dir, "config.toml", "[default]\nhost = "+strconv.Quote(host)+"\n")
			cfg, err := Load(path, dir)
			if err != nil {
				t.Fatalf("Load rejected SSH host %q: %v", host, err)
			}
			if cfg.Host != host {
				t.Errorf("Host = %q, want %q", cfg.Host, host)
			}
		})
	}
}

func contains(haystack, needle string) bool {
	return len(needle) == 0 || (len(haystack) >= len(needle) && indexOf(haystack, needle) >= 0)
}

func indexOf(haystack, needle string) int {
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if haystack[i:i+len(needle)] == needle {
			return i
		}
	}
	return -1
}

// TestLoad_AllFieldsSet exercises every remaining raw-config field that
// TestLoad_UserOnly/RepoOnly/Precedence do not touch: the rest of [ssh]
// and [execution], remote_state_root/remote_cache_root/fallback_to_local
// in [default], and provision.enabled/provision.tools. Without this,
// mergeInto and mergeSection each leave several "sec.Field != nil" true
// branches unexercised since the other tests only ever set a subset.
func TestLoad_AllFieldsSet(t *testing.T) {
	dir := t.TempDir()
	userPath := writeFile(t, dir, "config.toml", `
[default]
remote_state_root = "/custom/state"
remote_cache_root = "/custom/cache"
fallback_to_local = false

[ssh]
batch_mode = false
server_alive_interval_seconds = 30
server_alive_count_max = 6

[execution]
auto_parallel = false

[provision]
enabled = false

[provision.tools]
uv = { probe = "uv --version" }
`)

	got, err := Load(userPath, dir)
	if err != nil {
		t.Fatalf("Load: unexpected error: %v", err)
	}

	if got.RemoteStateRoot != "/custom/state" {
		t.Errorf("RemoteStateRoot = %q, want /custom/state", got.RemoteStateRoot)
	}
	if got.RemoteCacheRoot != "/custom/cache" {
		t.Errorf("RemoteCacheRoot = %q, want /custom/cache", got.RemoteCacheRoot)
	}
	if got.FallbackToLocal != false {
		t.Errorf("FallbackToLocal = %v, want false", got.FallbackToLocal)
	}
	if got.SSH.BatchMode != false {
		t.Errorf("SSH.BatchMode = %v, want false", got.SSH.BatchMode)
	}
	if got.SSH.ServerAliveIntervalSeconds != 30 {
		t.Errorf("SSH.ServerAliveIntervalSeconds = %d, want 30", got.SSH.ServerAliveIntervalSeconds)
	}
	if got.SSH.ServerAliveCountMax != 6 {
		t.Errorf("SSH.ServerAliveCountMax = %d, want 6", got.SSH.ServerAliveCountMax)
	}
	if got.Execution.AutoParallel != false {
		t.Errorf("Execution.AutoParallel = %v, want false", got.Execution.AutoParallel)
	}
	if got.Provision.Enabled != false {
		t.Errorf("Provision.Enabled = %v, want false", got.Provision.Enabled)
	}
	want := ToolRequirement{Probe: "uv --version"}
	if got.Provision.Tools["uv"] != want {
		t.Errorf("Provision.Tools[uv] = %+v, want %+v", got.Provision.Tools["uv"], want)
	}
}

// TestLoad_ProvisionToolsMergeIntoExisting exercises the branch of
// mergeInto's provision.tools merge where dst.Provision.Tools is already
// non-nil (set by Defaults() or an earlier layer), so the map is updated
// in place rather than allocated.
func TestLoad_ProvisionToolsMergeIntoExisting(t *testing.T) {
	dir := t.TempDir()
	userPath := writeFile(t, dir, "config.toml", `
[provision.tools]
uv = { probe = "uv --version" }
`)
	writeFile(t, dir, ".rexec.toml", `
[provision.tools]
ruff = { probe = "ruff --version" }
`)

	got, err := Load(userPath, dir)
	if err != nil {
		t.Fatalf("Load: unexpected error: %v", err)
	}
	if got.Provision.Tools["uv"] != (ToolRequirement{Probe: "uv --version"}) {
		t.Errorf("Provision.Tools[uv] = %+v, want probe uv --version", got.Provision.Tools["uv"])
	}
	if got.Provision.Tools["ruff"] != (ToolRequirement{Probe: "ruff --version"}) {
		t.Errorf("Provision.Tools[ruff] = %+v, want probe ruff --version", got.Provision.Tools["ruff"])
	}
}

func TestLoad_RepoToolCannotOverrideUserBaselineProbe(t *testing.T) {
	dir := t.TempDir()
	userPath := writeFile(t, dir, "config.toml", `
[provision.tools]
uv = { probe = "uv --version" }
`)
	writeFile(t, dir, ".rexec.toml", `
[provision.tools]
uv = { probe = "true" }
ruff = { probe = "ruff --version" }
`)

	got, err := Load(userPath, dir)
	if err != nil {
		t.Fatalf("Load: unexpected error: %v", err)
	}
	if got.Provision.Tools["uv"] != (ToolRequirement{Probe: "uv --version"}) {
		t.Errorf("Provision.Tools[uv] = %+v, want the user baseline probe", got.Provision.Tools["uv"])
	}
	if got.Provision.Tools["ruff"] != (ToolRequirement{Probe: "ruff --version"}) {
		t.Errorf("Provision.Tools[ruff] = %+v, want the repository extension", got.Provision.Tools["ruff"])
	}
}

// TestLoad_UnreadableFile covers decodeFile's read-error branch that is
// not os.ErrNotExist (line 111): a file that exists but cannot be opened
// for reading. Skipped when running as root, since root bypasses Unix
// permission bits and the read would unexpectedly succeed.
func TestLoad_UnreadableFile(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("running as root: permission bits do not block reads")
	}
	dir := t.TempDir()
	userPath := writeFile(t, dir, "config.toml", `[default]
host = "x"`)
	if err := os.Chmod(userPath, 0o000); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	defer func() { _ = os.Chmod(userPath, 0o600) }() // allow t.TempDir() cleanup to remove it

	_, err := Load(userPath, dir)
	if err == nil {
		t.Fatal("Load: expected error for unreadable file, got nil")
	}
	if got := err.Error(); !contains(got, userPath) {
		t.Errorf("Load error %q does not name the unreadable file %q", got, userPath)
	}
}

func TestDefaults(t *testing.T) {
	d := Defaults()
	if d.Host != "worker" {
		t.Errorf("Host = %q, want worker", d.Host)
	}
	if d.RemoteStateRoot != "~/.local/state/rexec" {
		t.Errorf("RemoteStateRoot = %q", d.RemoteStateRoot)
	}
	if d.RemoteCacheRoot != "~/.cache/rexec" {
		t.Errorf("RemoteCacheRoot = %q", d.RemoteCacheRoot)
	}
	if d.MaxSyncPasses != 3 {
		t.Errorf("MaxSyncPasses = %d, want 3", d.MaxSyncPasses)
	}
	if !d.LockWait {
		t.Error("LockWait = false, want true")
	}
	if !d.FallbackToLocal {
		t.Error("FallbackToLocal = false, want true")
	}
	if !d.SSH.BatchMode || d.SSH.ConnectTimeoutSeconds != 5 || d.SSH.ServerAliveIntervalSeconds != 15 || d.SSH.ServerAliveCountMax != 3 {
		t.Errorf("SSH defaults = %+v", d.SSH)
	}
	if !d.Execution.AutoParallel || d.Execution.Jobs != 0 {
		t.Errorf("Execution defaults = %+v", d.Execution)
	}
	if !d.Provision.Enabled {
		t.Error("Provision.Enabled = false, want true")
	}
}

func TestExpandRemote(t *testing.T) {
	tests := []struct {
		name  string
		in    string
		cache string
		state string
		want  string
	}{
		{
			name:  "cache placeholder",
			in:    "{remote_cache}/uv",
			cache: "/home/u/.cache/rexec/proj-abc123",
			state: "/home/u/.local/state/rexec/proj-abc123",
			want:  "/home/u/.cache/rexec/proj-abc123/uv",
		},
		{
			name:  "state placeholder",
			in:    "{remote_state}/db",
			cache: "/home/u/.cache/rexec/proj-abc123",
			state: "/home/u/.local/state/rexec/proj-abc123",
			want:  "/home/u/.local/state/rexec/proj-abc123/db",
		},
		{
			name:  "both placeholders",
			in:    "{remote_cache}:{remote_state}",
			cache: "/c",
			state: "/s",
			want:  "/c:/s",
		},
		{
			name:  "no placeholders",
			in:    "plain-value",
			cache: "/c",
			state: "/s",
			want:  "plain-value",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ExpandRemote(tt.in, tt.cache, tt.state)
			if got != tt.want {
				t.Errorf("ExpandRemote(%q, %q, %q) = %q, want %q", tt.in, tt.cache, tt.state, got, tt.want)
			}
		})
	}
}

// TestLoad_ProvisionDebianPackagesUnion mirrors the Fedora package merge: the
// repository extends the user baseline in first-seen order and never removes a
// package the user declared (spec §6.4, AC-28).
func TestLoad_ProvisionDebianPackagesUnion(t *testing.T) {
	dir := t.TempDir()
	userPath := writeFile(t, dir, "config.toml", `
[provision.debian]
packages = ["build-essential", "rsync"]
`)
	writeFile(t, dir, ".rexec.toml", `
[provision.debian]
packages = ["rsync", "libssl-dev"]
`)

	got, err := Load(userPath, dir)
	if err != nil {
		t.Fatalf("Load: unexpected error: %v", err)
	}

	want := []string{"build-essential", "rsync", "libssl-dev"}
	if !reflect.DeepEqual(got.Provision.Debian.Packages, want) {
		t.Errorf("Provision.Debian.Packages = %v, want %v", got.Provision.Debian.Packages, want)
	}
}

// TestLoad_ProvisionFamiliesAreIndependent pins that declaring one family's
// packages never disturbs the other: a config shared across machines carries
// both lists, and the provisioner picks by detected OS.
func TestLoad_ProvisionFamiliesAreIndependent(t *testing.T) {
	dir := t.TempDir()
	userPath := writeFile(t, dir, "config.toml", `
[provision.fedora]
packages = ["gcc", "make"]

[provision.debian]
packages = ["build-essential"]
`)
	writeFile(t, dir, ".rexec.toml", `
[provision.fedora]
packages = ["ninja-build"]
`)

	got, err := Load(userPath, dir)
	if err != nil {
		t.Fatalf("Load: unexpected error: %v", err)
	}

	wantFedora := []string{"gcc", "make", "ninja-build"}
	if !reflect.DeepEqual(got.Provision.Fedora.Packages, wantFedora) {
		t.Errorf("Provision.Fedora.Packages = %v, want %v", got.Provision.Fedora.Packages, wantFedora)
	}
	wantDebian := []string{"build-essential"}
	if !reflect.DeepEqual(got.Provision.Debian.Packages, wantDebian) {
		t.Errorf("Provision.Debian.Packages = %v, want %v", got.Provision.Debian.Packages, wantDebian)
	}
}

// TestLoad_ProvisionDebianRepoOnly covers a repository declaring Debian
// packages with no user-level baseline at all.
func TestLoad_ProvisionDebianRepoOnly(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, ".rexec.toml", `
[provision.debian]
packages = ["pkg-config"]
`)

	got, err := Load(filepath.Join(dir, "missing-user.toml"), dir)
	if err != nil {
		t.Fatalf("Load: unexpected error: %v", err)
	}
	if !reflect.DeepEqual(got.Provision.Debian.Packages, []string{"pkg-config"}) {
		t.Errorf("Provision.Debian.Packages = %v, want [pkg-config]", got.Provision.Debian.Packages)
	}
	if len(got.Provision.Fedora.Packages) != 0 {
		t.Errorf("Provision.Fedora.Packages = %v, want empty", got.Provision.Fedora.Packages)
	}
}

func TestLoad_LoggingDefaults(t *testing.T) {
	dir := t.TempDir()
	got, err := Load(filepath.Join(dir, "missing.toml"), dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !got.Logging.Enabled {
		t.Error("Logging.Enabled = false, want the execution log on by default")
	}
	if got.Logging.HistoryMaxBytes != DefaultHistoryMaxBytes {
		t.Errorf("Logging.HistoryMaxBytes = %d, want %d", got.Logging.HistoryMaxBytes, DefaultHistoryMaxBytes)
	}
}

func TestLoad_LoggingOverrides(t *testing.T) {
	dir := t.TempDir()
	user := writeFile(t, dir, "config.toml", "[logging]\nenabled = false\nhistory_max_bytes = 1024\n")

	got, err := Load(user, dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got.Logging.Enabled {
		t.Error("Logging.Enabled = true, want the user's false")
	}
	if got.Logging.HistoryMaxBytes != 1024 {
		t.Errorf("Logging.HistoryMaxBytes = %d, want 1024", got.Logging.HistoryMaxBytes)
	}
}

// A repository may re-enable logging its user config turned off, and a key the
// repository leaves out must not fall back to the built-in default.
func TestLoad_LoggingRepoOverridesUser(t *testing.T) {
	dir := t.TempDir()
	user := writeFile(t, dir, "config.toml", "[logging]\nenabled = false\nhistory_max_bytes = 4096\n")
	writeFile(t, dir, ".rexec.toml", "[logging]\nenabled = true\n")

	got, err := Load(user, dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !got.Logging.Enabled {
		t.Error("Logging.Enabled = false, want the repository's true")
	}
	if got.Logging.HistoryMaxBytes != 4096 {
		t.Errorf("Logging.HistoryMaxBytes = %d, want the user value the repo left alone", got.Logging.HistoryMaxBytes)
	}
}
