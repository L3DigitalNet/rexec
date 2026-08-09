package config

import (
	"os"
	"path/filepath"
	"reflect"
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
