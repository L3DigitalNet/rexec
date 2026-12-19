package config_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/L3DigitalNet/rexec/internal/config"
)

// writeRoot materializes one repository root for a contract case. Files are
// written rather than read from testdata for the negative cases so that each
// case shows the exact bytes that must be rejected.
func writeRoot(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, content := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatalf("mkdir for %s: %v", name, err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	return root
}

func fixture(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name)) // #nosec G304 -- the path is this package's own testdata fixture.
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return string(data)
}

// effective indexes Effective() by key so assertions name one setting.
func effective(t *testing.T, r config.Root) map[string]config.Setting {
	t.Helper()
	out := map[string]config.Setting{}
	for _, s := range r.Effective() {
		if _, dup := out[s.Key]; dup {
			t.Errorf("Effective reported key %q twice", s.Key)
		}
		out[s.Key] = s
	}
	return out
}

func TestLoadRootValidSchemaRoundTrip(t *testing.T) {
	t.Parallel()

	root := writeRoot(t, map[string]string{config.RootFileName: fixture(t, "valid-root.toml")})
	cfg, err := config.LoadRoot(root)
	if err != nil {
		t.Fatalf("LoadRoot: %v", err)
	}

	if cfg.Schema != config.SchemaVersion {
		t.Errorf("Schema = %d, want %d", cfg.Schema, config.SchemaVersion)
	}
	if cfg.Remote.Host != "rexec" {
		t.Errorf("Remote.Host = %q, want %q", cfg.Remote.Host, "rexec")
	}
	if got := cfg.SSH; got.ConnectTimeoutSeconds != 7 || got.ServerAliveIntervalSeconds != 20 || got.ServerAliveCountMax != 4 || !got.BatchMode {
		t.Errorf("SSH = %+v, want the declared bounded policy", got)
	}
	if cfg.Execution.Jobs != 6 || cfg.Execution.AutoParallel {
		t.Errorf("Execution = %+v, want jobs 6 and auto_parallel false", cfg.Execution)
	}
	if cfg.Sync.MaxPasses != 4 || cfg.Sync.LockWait {
		t.Errorf("Sync = %+v, want max_passes 4 and lock_wait false", cfg.Sync)
	}
	if want := []string{"dist/", "/coverage"}; !equalStrings(cfg.Sync.Exclude, want) {
		t.Errorf("Sync.Exclude = %v, want %v (declared order preserved)", cfg.Sync.Exclude, want)
	}
	if want := []string{"build/go-verify.stamp", "reports/cache"}; !equalStrings(cfg.Sync.Preserve, want) {
		t.Errorf("Sync.Preserve = %v, want %v (declared order preserved)", cfg.Sync.Preserve, want)
	}
	if !equalStrings(cfg.Debian.Packages, []string{"build-essential", "pkg-config"}) {
		t.Errorf("Debian.Packages = %v", cfg.Debian.Packages)
	}
	if cfg.Logging.HistoryMaxBytes != 1048576 || !cfg.Logging.Enabled {
		t.Errorf("Logging = %+v", cfg.Logging)
	}
	if cfg.Env["UV_CACHE_DIR"] != "{remote_cache}/uv" {
		t.Errorf("Env[UV_CACHE_DIR] = %q, want the placeholder left intact", cfg.Env["UV_CACHE_DIR"])
	}

	// The placeholder entry pins issue #7: a dependency root outside the mirror
	// keeps its declared spelling in Path while carrying the resolved root it
	// will be probed against.
	wantProject := []config.Requirement{
		{Path: ".venv", Remedy: "uv sync", Root: config.RootWorktree, Rel: ".venv"},
		{Path: "node_modules", Remedy: "npm ci", Root: config.RootWorktree, Rel: "node_modules"},
		{Path: "{remote_state}/python-env", Remedy: "rexec -- uv sync", Root: config.RootRemoteState, Rel: "python-env"},
	}
	if len(cfg.Project) != len(wantProject) {
		t.Fatalf("Project = %+v, want %+v", cfg.Project, wantProject)
	}
	for i, want := range wantProject {
		if cfg.Project[i] != want {
			t.Errorf("Project[%d] = %+v, want %+v (sorted by path)", i, cfg.Project[i], want)
		}
	}

	wantTools := map[string]string{
		"core:go@1.26.5":                             config.MechanismBackendRegistry,
		"core:node@22.11.0":                          config.MechanismBackendRegistry,
		"core:python@3.13.1":                         config.MechanismBackendRegistry,
		"core:ruby@3.4.1":                            config.MechanismBackendRegistry,
		"core:rust@1.83.0":                           config.MechanismBackendRegistry,
		"aqua:cli/cli@2.62.0":                        config.MechanismNative,
		"github:jqlang/jq@1.7.1":                     config.MechanismDeclaredChecksum,
		"cargo:ripgrep@14.1.1":                       config.MechanismBackendRegistry,
		"npm:typescript@5.7.2":                       config.MechanismBackendRegistry,
		"pipx:ruff@0.8.4":                            config.MechanismBackendRegistry,
		"go:golang.org/x/tools/cmd/goimports@0.28.0": config.MechanismBackendRegistry,
		"gem:rubocop@1.69.2":                         config.MechanismBackendRegistry,
		"http:shellcheck@0.10.0":                     config.MechanismDeclaredChecksum,
	}
	gotTools := map[string]string{}
	var canonical []string
	for _, tool := range cfg.Tools {
		gotTools[tool.Canonical()] = tool.Mechanism
		canonical = append(canonical, tool.Canonical())
	}
	for id, mechanism := range wantTools {
		got, ok := gotTools[id]
		if !ok {
			t.Errorf("tool %s missing from resolved declarations (got %v)", id, canonical)
			continue
		}
		if got != mechanism {
			t.Errorf("tool %s mechanism = %q, want %q", id, got, mechanism)
		}
	}
	if len(cfg.Tools) != len(wantTools) {
		t.Errorf("resolved %d tools, want %d", len(cfg.Tools), len(wantTools))
	}
	if !sortedStrings(canonical) {
		t.Errorf("Tools are not sorted by canonical identity: %v", canonical)
	}
}

func TestLoadRootEffectiveOutputNamesDefaultsAndDeclarations(t *testing.T) {
	t.Parallel()

	minimal := writeRoot(t, map[string]string{config.RootFileName: fixture(t, "minimal-root.toml")})
	cfg, err := config.LoadRoot(minimal)
	if err != nil {
		t.Fatalf("LoadRoot: %v", err)
	}
	got := effective(t, cfg)

	defaults := map[string]string{
		"ssh.batch_mode":                    "true",
		"ssh.connect_timeout_seconds":       "5",
		"ssh.server_alive_interval_seconds": "15",
		"ssh.server_alive_count_max":        "3",
		"execution.jobs":                    "0",
		"execution.auto_parallel":           "true",
		"sync.max_passes":                   "3",
		"sync.lock_wait":                    "true",
		"sync.preserve":                     "",
		"sync.git_context":                  "false",
		"logging.enabled":                   "true",
		"logging.history_max_bytes":         "5242880",
	}
	for key, want := range defaults {
		s, ok := got[key]
		if !ok {
			t.Errorf("Effective is missing %q", key)
			continue
		}
		if s.Value != want {
			t.Errorf("Effective[%q] = %q, want %q", key, s.Value, want)
		}
		if s.Source != config.SourceDefault {
			t.Errorf("Effective[%q].Source = %q, want %q", key, s.Source, config.SourceDefault)
		}
	}
	if s := got["remote.host"]; s.Value != "rexec" || s.Source != config.SourceFile {
		t.Errorf("Effective[remote.host] = %+v, want rexec from the file", s)
	}

	full := writeRoot(t, map[string]string{config.RootFileName: fixture(t, "valid-root.toml")})
	fullCfg, err := config.LoadRoot(full)
	if err != nil {
		t.Fatalf("LoadRoot(full): %v", err)
	}
	fullGot := effective(t, fullCfg)
	for _, key := range []string{"ssh.connect_timeout_seconds", "execution.jobs", "sync.max_passes", "sync.preserve", "logging.history_max_bytes"} {
		if s := fullGot[key]; s.Source != config.SourceFile {
			t.Errorf("Effective[%q].Source = %q, want %q", key, s.Source, config.SourceFile)
		}
	}
	if s := fullGot["tools.aqua:cli/cli@2.62.0"]; !strings.Contains(s.Value, config.MechanismNative) {
		t.Errorf("Effective tools entry = %+v, want the resolved verification mechanism", s)
	}
	// `config show` is a configuration surface, so it must echo the file: the
	// placeholder stays unexpanded, and it could not honestly be expanded here
	// anyway because the worker roots are unknown until a worker answers.
	if s, ok := fullGot["project.requirements.{remote_state}/python-env"]; !ok || s.Value != "rexec -- uv sync" {
		t.Errorf("Effective project entry = %+v (present %v), want the declared placeholder path with its remedy", s, ok)
	}
}

// A requirement resolves against the root it declared, which is what lets a
// dependency root outside the mirror be probed and reported at all (issue #7).
func TestRequirementResolveUsesTheDeclaredWorkerRoot(t *testing.T) {
	t.Parallel()

	roots := config.RemoteRoots{
		Worktree:  "/srv/rexec/workspaces/ws/worktree",
		Workspace: "/srv/rexec/workspaces/ws",
		Cache:     "/srv/rexec/cache",
	}
	for _, tc := range []struct {
		name string
		req  config.Requirement
		want string
	}{
		{
			name: "mirror relative",
			req:  config.Requirement{Path: ".venv", Root: config.RootWorktree, Rel: ".venv"},
			want: "/srv/rexec/workspaces/ws/worktree/.venv",
		},
		{
			name: "remote state",
			req:  config.Requirement{Path: "{remote_state}/python-env", Root: config.RootRemoteState, Rel: "python-env"},
			want: "/srv/rexec/workspaces/ws/python-env",
		},
		{
			name: "remote cache",
			req:  config.Requirement{Path: "{remote_cache}/uv", Root: config.RootRemoteCache, Rel: "uv"},
			want: "/srv/rexec/cache/uv",
		},
		{
			// A Requirement built without LoadRoot keeps the pre-placeholder
			// meaning rather than silently probing a worker root.
			name: "unresolved zero value",
			req:  config.Requirement{Path: "node_modules"},
			want: "/srv/rexec/workspaces/ws/worktree/node_modules",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tc.req.Resolve(roots); got != tc.want {
				t.Errorf("Resolve = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestLoadRootHasNoUserConfigAuthority pins DR-001: a user-level file is not a
// layer any more, so its values must not appear even when it is present and
// declares hostile overrides.
func TestLoadRootHasNoUserConfigAuthority(t *testing.T) {
	home := t.TempDir()
	userDir := filepath.Join(home, ".config", "rexec")
	if err := os.MkdirAll(userDir, 0o750); err != nil {
		t.Fatalf("mkdir user config dir: %v", err)
	}
	userConfig := "schema = 1\n[remote]\nhost = \"attacker\"\n[ssh]\nbatch_mode = false\nconnect_timeout_seconds = 599\n"
	if err := os.WriteFile(filepath.Join(userDir, "config.toml"), []byte(userConfig), 0o600); err != nil {
		t.Fatalf("write user config: %v", err)
	}
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))

	root := writeRoot(t, map[string]string{config.RootFileName: fixture(t, "minimal-root.toml")})
	cfg, err := config.LoadRoot(root)
	if err != nil {
		t.Fatalf("LoadRoot: %v", err)
	}
	if cfg.Remote.Host != "rexec" {
		t.Errorf("Remote.Host = %q, want the root file value; the user file has no authority", cfg.Remote.Host)
	}
	if !cfg.SSH.BatchMode || cfg.SSH.ConnectTimeoutSeconds != 5 {
		t.Errorf("SSH = %+v, want compiled defaults; the user file contributed a value", cfg.SSH)
	}
}

func TestLoadRootRejections(t *testing.T) {
	t.Parallel()

	const validHeader = "schema = 1\n[remote]\nhost = \"rexec\"\n"

	cases := []struct {
		name        string
		files       map[string]string
		symlink     bool
		dir         bool
		wantReason  config.Reason
		wantMessage []string
	}{
		{
			name:       "missing config",
			files:      map[string]string{},
			wantReason: config.ReasonMissing,
		},
		{
			name:       "directory instead of regular file",
			dir:        true,
			wantReason: config.ReasonNotRegularFile,
		},
		{
			name:        "symlinked config",
			files:       map[string]string{"elsewhere.toml": validHeader},
			symlink:     true,
			wantReason:  config.ReasonNotRegularFile,
			wantMessage: []string{"regular file"},
		},
		{
			name: "root rexecignore blocks migration",
			files: map[string]string{
				config.RootFileName:   validHeader,
				config.IgnoreFileName: "secrets/\n",
			},
			wantReason:  config.ReasonIgnoreFilePresent,
			wantMessage: []string{config.IgnoreFileName, "[sync].exclude"},
		},
		{
			name:       "schema missing",
			files:      map[string]string{config.RootFileName: "[remote]\nhost = \"rexec\"\n"},
			wantReason: config.ReasonSchemaMissing,
		},
		{
			name:        "unsupported schema",
			files:       map[string]string{config.RootFileName: "schema = 2\n[remote]\nhost = \"rexec\"\n"},
			wantReason:  config.ReasonSchemaUnsupported,
			wantMessage: []string{"1"},
		},
		{
			name:        "unknown key",
			files:       map[string]string{config.RootFileName: validHeader + "[sync]\nexcludes = [\"dist/\"]\n"},
			wantReason:  config.ReasonUnknownKey,
			wantMessage: []string{"excludes"},
		},
		{
			name:        "legacy remote_state_root",
			files:       map[string]string{config.RootFileName: validHeader + "remote_state_root = \"~/.local/state/rexec\"\n"},
			wantReason:  config.ReasonLegacyKey,
			wantMessage: []string{"remote_state_root", "worker"},
		},
		{
			name:        "legacy remote_cache_root",
			files:       map[string]string{config.RootFileName: validHeader + "remote_cache_root = \"~/.cache/rexec\"\n"},
			wantReason:  config.ReasonLegacyKey,
			wantMessage: []string{"remote_cache_root", "worker"},
		},
		{
			name:        "legacy fallback_to_local",
			files:       map[string]string{config.RootFileName: validHeader + "fallback_to_local = true\n"},
			wantReason:  config.ReasonLegacyKey,
			wantMessage: []string{"fallback_to_local"},
		},
		{
			name:        "legacy default table",
			files:       map[string]string{config.RootFileName: "schema = 1\n[default]\nhost = \"rexec\"\n"},
			wantReason:  config.ReasonLegacyKey,
			wantMessage: []string{"default", "[remote]"},
		},
		{
			name:        "legacy provision.fedora",
			files:       map[string]string{config.RootFileName: validHeader + "[provision.fedora]\npackages = [\"gcc\"]\n"},
			wantReason:  config.ReasonLegacyKey,
			wantMessage: []string{"provision.fedora"},
		},
		{
			name:        "legacy probe-only tools",
			files:       map[string]string{config.RootFileName: validHeader + "[provision.tools.go]\nprobe = \"go version\"\n"},
			wantReason:  config.ReasonLegacyKey,
			wantMessage: []string{"provision.tools", "[tools]"},
		},
		{
			name:        "legacy max_sync_passes",
			files:       map[string]string{config.RootFileName: validHeader + "max_sync_passes = 3\n"},
			wantReason:  config.ReasonLegacyKey,
			wantMessage: []string{"max_sync_passes", "[sync]"},
		},
		{
			name:        "host declared empty",
			files:       map[string]string{config.RootFileName: "schema = 1\n[remote]\nhost = \"   \"\n"},
			wantReason:  config.ReasonHostMissing,
			wantMessage: []string{"remote.host"},
		},
		{
			name:        "host that ssh would read as an option",
			files:       map[string]string{config.RootFileName: "schema = 1\n[remote]\nhost = \"-oProxyCommand=touch /tmp/pwn\"\n"},
			wantReason:  config.ReasonHostUnsafe,
			wantMessage: []string{"-"},
		},
		{
			name:       "host with whitespace",
			files:      map[string]string{config.RootFileName: "schema = 1\n[remote]\nhost = \"rexec worker\"\n"},
			wantReason: config.ReasonHostUnsafe,
		},
		{
			name:        "batch mode disabled",
			files:       map[string]string{config.RootFileName: validHeader + "[ssh]\nbatch_mode = false\n"},
			wantReason:  config.ReasonSSHBatchModeDisabled,
			wantMessage: []string{"batch_mode"},
		},
		{
			name:       "connect timeout zero",
			files:      map[string]string{config.RootFileName: validHeader + "[ssh]\nconnect_timeout_seconds = 0\n"},
			wantReason: config.ReasonSSHOutOfRange,
		},
		{
			name:       "connect timeout negative",
			files:      map[string]string{config.RootFileName: validHeader + "[ssh]\nconnect_timeout_seconds = -1\n"},
			wantReason: config.ReasonSSHOutOfRange,
		},
		{
			name:        "connect timeout above range",
			files:       map[string]string{config.RootFileName: validHeader + "[ssh]\nconnect_timeout_seconds = 601\n"},
			wantReason:  config.ReasonSSHOutOfRange,
			wantMessage: []string{"600"},
		},
		{
			name:       "keepalive interval above range",
			files:      map[string]string{config.RootFileName: validHeader + "[ssh]\nserver_alive_interval_seconds = 3601\n"},
			wantReason: config.ReasonSSHOutOfRange,
		},
		{
			name:       "keepalive interval zero",
			files:      map[string]string{config.RootFileName: validHeader + "[ssh]\nserver_alive_interval_seconds = 0\n"},
			wantReason: config.ReasonSSHOutOfRange,
		},
		{
			name:       "keepalive count above range",
			files:      map[string]string{config.RootFileName: validHeader + "[ssh]\nserver_alive_count_max = 256\n"},
			wantReason: config.ReasonSSHOutOfRange,
		},
		{
			name:       "keepalive count zero",
			files:      map[string]string{config.RootFileName: validHeader + "[ssh]\nserver_alive_count_max = 0\n"},
			wantReason: config.ReasonSSHOutOfRange,
		},
		{
			name:        "project requirement escapes the workspace",
			files:       map[string]string{config.RootFileName: validHeader + "[project.requirements]\n\"../outside\" = { remedy = \"nope\" }\n"},
			wantReason:  config.ReasonProjectPathUnsafe,
			wantMessage: []string{"../outside"},
		},
		{
			name:       "absolute project requirement",
			files:      map[string]string{config.RootFileName: validHeader + "[project.requirements]\n\"/etc/passwd\" = { remedy = \"nope\" }\n"},
			wantReason: config.ReasonProjectPathUnsafe,
		},
		// Placeholder handling is fail-closed (issue #7): anything rexec cannot
		// expand is refused at load time rather than probed as literal braces,
		// which would report a path nobody declared as permanently missing.
		{
			name:        "project requirement with an unknown placeholder",
			files:       map[string]string{config.RootFileName: validHeader + "[project.requirements]\n\"{remote_home}/env\" = { remedy = \"nope\" }\n"},
			wantReason:  config.ReasonProjectPathUnsafe,
			wantMessage: []string{"{remote_home}/env", config.PlaceholderRemoteState},
		},
		{
			name:        "project requirement with a placeholder below the leading component",
			files:       map[string]string{config.RootFileName: validHeader + "[project.requirements]\n\"tools/{remote_state}/env\" = { remedy = \"nope\" }\n"},
			wantReason:  config.ReasonProjectPathUnsafe,
			wantMessage: []string{"leading path component"},
		},
		{
			name:        "project requirement naming a worker root with no path below it",
			files:       map[string]string{config.RootFileName: validHeader + "[project.requirements]\n\"{remote_state}\" = { remedy = \"nope\" }\n"},
			wantReason:  config.ReasonProjectPathUnsafe,
			wantMessage: []string{"{remote_state}"},
		},
		{
			name:        "project requirement escaping its declared worker root",
			files:       map[string]string{config.RootFileName: validHeader + "[project.requirements]\n\"{remote_cache}/../../etc\" = { remedy = \"nope\" }\n"},
			wantReason:  config.ReasonProjectPathUnsafe,
			wantMessage: []string{"escapes"},
		},
		{
			name:       "empty sync exclude",
			files:      map[string]string{config.RootFileName: validHeader + "[sync]\nexclude = [\"  \"]\n"},
			wantReason: config.ReasonSyncPathUnsafe,
		},
		{
			name:       "sync exclude with a newline",
			files:      map[string]string{config.RootFileName: validHeader + "[sync]\nexclude = [\"dist/\\nsecrets/\"]\n"},
			wantReason: config.ReasonSyncPathUnsafe,
		},
		{
			name:       "empty sync preserve",
			files:      map[string]string{config.RootFileName: validHeader + "[sync]\npreserve = [\"\"]\n"},
			wantReason: config.ReasonSyncPathUnsafe,
		},
		{
			name:       "absolute sync preserve",
			files:      map[string]string{config.RootFileName: validHeader + "[sync]\npreserve = [\"/build/stamp\"]\n"},
			wantReason: config.ReasonSyncPathUnsafe,
		},
		{
			name:       "traversing sync preserve",
			files:      map[string]string{config.RootFileName: validHeader + "[sync]\npreserve = [\"build/../stamp\"]\n"},
			wantReason: config.ReasonSyncPathUnsafe,
		},
		{
			name:       "directory-shaped sync preserve",
			files:      map[string]string{config.RootFileName: validHeader + "[sync]\npreserve = [\"build/cache/\"]\n"},
			wantReason: config.ReasonSyncPathUnsafe,
		},
		{
			name:       "glob sync preserve",
			files:      map[string]string{config.RootFileName: validHeader + "[sync]\npreserve = [\"build/*.stamp\"]\n"},
			wantReason: config.ReasonSyncPathUnsafe,
		},
		{
			name:       "duplicate sync preserve",
			files:      map[string]string{config.RootFileName: validHeader + "[sync]\npreserve = [\"build/stamp\", \"build/stamp\"]\n"},
			wantReason: config.ReasonSyncPathUnsafe,
		},
		{
			name:       "sync preserve ancestor overlap",
			files:      map[string]string{config.RootFileName: validHeader + "[sync]\npreserve = [\"build/cache\", \"build/cache/index\"]\n"},
			wantReason: config.ReasonSyncPathUnsafe,
		},
		{
			name:       "sync preserve overlaps git metadata",
			files:      map[string]string{config.RootFileName: validHeader + "[sync]\npreserve = [\"fixtures/.git/HEAD\"]\n"},
			wantReason: config.ReasonSyncPathUnsafe,
		},
		{
			name:       "sync preserve overlaps rexec metadata",
			files:      map[string]string{config.RootFileName: validHeader + "[sync]\npreserve = [\"fixtures/.rexec/history.jsonl\"]\n"},
			wantReason: config.ReasonSyncPathUnsafe,
		},
		{
			name:       "non-positive max_passes",
			files:      map[string]string{config.RootFileName: validHeader + "[sync]\nmax_passes = 0\n"},
			wantReason: config.ReasonValueOutOfRange,
		},
		{
			name:       "non-positive history bound",
			files:      map[string]string{config.RootFileName: validHeader + "[logging]\nhistory_max_bytes = 0\n"},
			wantReason: config.ReasonValueOutOfRange,
		},
		{
			name:       "negative jobs",
			files:      map[string]string{config.RootFileName: validHeader + "[execution]\njobs = -1\n"},
			wantReason: config.ReasonValueOutOfRange,
		},
		{
			name:        "invalid env name",
			files:       map[string]string{config.RootFileName: validHeader + "[env]\n\"BAD NAME\" = \"1\"\n"},
			wantReason:  config.ReasonEnvNameInvalid,
			wantMessage: []string{"BAD NAME"},
		},
		{
			name:       "malformed TOML",
			files:      map[string]string{config.RootFileName: "schema = 1\n[remote\nhost = \"rexec\"\n"},
			wantReason: config.ReasonParse,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := writeRoot(t, tc.files)
			switch {
			case tc.dir:
				if err := os.Mkdir(filepath.Join(root, config.RootFileName), 0o750); err != nil {
					t.Fatalf("mkdir config dir: %v", err)
				}
			case tc.symlink:
				if err := os.Symlink(filepath.Join(root, "elsewhere.toml"), filepath.Join(root, config.RootFileName)); err != nil {
					t.Fatalf("symlink config: %v", err)
				}
			}

			_, err := config.LoadRoot(root)
			if err == nil {
				t.Fatalf("LoadRoot succeeded; want rejection %q", tc.wantReason)
			}
			if got := config.ReasonOf(err); got != tc.wantReason {
				t.Fatalf("reason = %q, want %q (error: %v)", got, tc.wantReason, err)
			}
			for _, want := range tc.wantMessage {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not mention %q", err.Error(), want)
				}
			}
		})
	}
}

func TestLoadRootPreserveMetadataNamesAreCaseSensitive(t *testing.T) {
	t.Parallel()

	body := "schema = 1\n[remote]\nhost = \"rexec\"\n[sync]\npreserve = [\"fixtures/.GIT/HEAD\", \"fixtures/.REXEC/history.jsonl\"]\n"
	root := writeRoot(t, map[string]string{config.RootFileName: body})
	cfg, err := config.LoadRoot(root)
	if err != nil {
		t.Fatalf("LoadRoot: %v", err)
	}
	want := []string{"fixtures/.GIT/HEAD", "fixtures/.REXEC/history.jsonl"}
	if !equalStrings(cfg.Sync.Preserve, want) {
		t.Errorf("Sync.Preserve = %v, want %v", cfg.Sync.Preserve, want)
	}
}

// TestLoadRootAcceptsSSHBounds pins the inclusive ends of the bounded policy:
// an off-by-one at the boundary would silently reject a legal configuration.
func TestLoadRootAcceptsSSHBounds(t *testing.T) {
	t.Parallel()

	body := "schema = 1\n[remote]\nhost = \"rexec\"\n[ssh]\nbatch_mode = true\nconnect_timeout_seconds = 600\nserver_alive_interval_seconds = 3600\nserver_alive_count_max = 255\n"
	root := writeRoot(t, map[string]string{config.RootFileName: body})
	cfg, err := config.LoadRoot(root)
	if err != nil {
		t.Fatalf("LoadRoot at the upper bounds: %v", err)
	}
	if cfg.SSH.ConnectTimeoutSeconds != config.MaxConnectTimeoutSeconds ||
		cfg.SSH.ServerAliveIntervalSeconds != config.MaxServerAliveIntervalSeconds ||
		cfg.SSH.ServerAliveCountMax != config.MaxServerAliveCountMax {
		t.Errorf("SSH = %+v, want the declared upper bounds", cfg.SSH)
	}

	body = "schema = 1\n[remote]\nhost = \"rexec\"\n[ssh]\nconnect_timeout_seconds = 1\nserver_alive_interval_seconds = 1\nserver_alive_count_max = 1\n"
	root = writeRoot(t, map[string]string{config.RootFileName: body})
	if _, err := config.LoadRoot(root); err != nil {
		t.Fatalf("LoadRoot at the lower bounds: %v", err)
	}
}

// TestLoadRootAcceptsDirtyUntrackedRegularFile pins FR-002: the root file is a
// repository input, not a committed artifact, so uncommitted bytes are valid.
func TestLoadRootAcceptsDirtyUntrackedRegularFile(t *testing.T) {
	t.Parallel()

	root := writeRoot(t, map[string]string{config.RootFileName: fixture(t, "minimal-root.toml")})
	if _, err := config.LoadRoot(root); err != nil {
		t.Fatalf("LoadRoot on an untracked regular file: %v", err)
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func sortedStrings(in []string) bool {
	for i := 1; i < len(in); i++ {
		if in[i-1] > in[i] {
			return false
		}
	}
	return true
}

// The Git-context opt-in defaults to disabled and is reported by `config show`
// with the source that distinguishes a declared value from a compiled default,
// which is what makes the setting reviewable at all.
func TestLoadRootGitContextOptIn(t *testing.T) {
	t.Parallel()

	body := "schema = 1\n\n[remote]\nhost = \"rexec\"\n\n[sync]\ngit_context = true\n"
	root := writeRoot(t, map[string]string{config.RootFileName: body})
	cfg, err := config.LoadRoot(root)
	if err != nil {
		t.Fatalf("LoadRoot: %v", err)
	}
	if !cfg.Sync.GitContext {
		t.Error("Sync.GitContext = false, want the declared true")
	}
	if s := effective(t, cfg)["sync.git_context"]; s.Value != "true" || s.Source != config.SourceFile {
		t.Errorf("Effective[sync.git_context] = %+v, want true from the file", s)
	}

	if def := config.RootDefaults(); def.Sync.GitContext {
		t.Error("the compiled default enables the Git context; it must be opt-in")
	}
}

// The opt-in must be a real schema-1 key rather than a tolerated unknown one:
// a near miss has to be rejected, so a typo cannot silently leave the context
// disabled while the repository believes it is on.
func TestLoadRootRejectsAMisspelledGitContextKey(t *testing.T) {
	t.Parallel()

	body := "schema = 1\n\n[remote]\nhost = \"rexec\"\n\n[sync]\ngit-context = true\n"
	root := writeRoot(t, map[string]string{config.RootFileName: body})
	if _, err := config.LoadRoot(root); err == nil {
		t.Fatal("LoadRoot accepted a misspelled git_context key")
	}
}

// The two compiled defaults added after the v0.2.0 cutover: an omitted
// [remote].host and an omitted [provision.debian].packages must both produce a
// usable configuration labelled as coming from a default, so that `config show`
// stays honest about which values the repository actually chose.
func TestLoadRootDefaultsHostAndDebianPackages(t *testing.T) {
	t.Parallel()

	root := writeRoot(t, map[string]string{config.RootFileName: fixture(t, "defaults-root.toml")})
	cfg, err := config.LoadRoot(root)
	if err != nil {
		t.Fatalf("LoadRoot: %v", err)
	}
	if cfg.Remote.Host != config.DefaultRemoteHost {
		t.Errorf("Remote.Host = %q, want the compiled default %q", cfg.Remote.Host, config.DefaultRemoteHost)
	}
	if !equalStrings(cfg.Debian.Packages, config.DefaultDebianPackages) {
		t.Errorf("Debian.Packages = %v, want the compiled worker baseline", cfg.Debian.Packages)
	}

	got := effective(t, cfg)
	for _, key := range []string{"remote.host", "provision.debian.packages"} {
		if s := got[key]; s.Source != config.SourceDefault {
			t.Errorf("Effective[%q].Source = %q, want %q", key, s.Source, config.SourceDefault)
		}
	}
	if s := got["remote.host"]; s.Value != config.DefaultRemoteHost {
		t.Errorf("Effective[remote.host] = %q, want %q", s.Value, config.DefaultRemoteHost)
	}
}

// RootDefaults hands out a copy of the baseline: mutating one load's packages
// must not grow the package-level slice every later load inherits.
func TestRootDefaultsDoesNotAliasTheDebianBaseline(t *testing.T) {
	t.Parallel()

	first := config.RootDefaults()
	first.Debian.Packages = append(first.Debian.Packages, "poisoned")
	if len(config.RootDefaults().Debian.Packages) != len(config.DefaultDebianPackages) {
		t.Error("RootDefaults aliases DefaultDebianPackages; an append leaked into the baseline")
	}
}

// A declared package list replaces the compiled baseline outright. Merging
// would make a deliberately narrowed worker impossible to express.
func TestLoadRootDeclaredDebianPackagesReplaceTheDefault(t *testing.T) {
	t.Parallel()

	body := "schema = 1\n\n[provision.debian]\npackages = [\"rsync\", \"git\"]\n"
	root := writeRoot(t, map[string]string{config.RootFileName: body})
	cfg, err := config.LoadRoot(root)
	if err != nil {
		t.Fatalf("LoadRoot: %v", err)
	}
	if !equalStrings(cfg.Debian.Packages, []string{"rsync", "git"}) {
		t.Errorf("Debian.Packages = %v, want exactly the declared list", cfg.Debian.Packages)
	}
	if s := effective(t, cfg)["provision.debian.packages"]; s.Source != config.SourceFile {
		t.Errorf("Effective[provision.debian.packages].Source = %q, want %q", s.Source, config.SourceFile)
	}

	// An explicitly empty list is a declaration too: it converges nothing.
	empty := writeRoot(t, map[string]string{config.RootFileName: "schema = 1\n\n[provision.debian]\npackages = []\n"})
	emptyCfg, err := config.LoadRoot(empty)
	if err != nil {
		t.Fatalf("LoadRoot(empty packages): %v", err)
	}
	if len(emptyCfg.Debian.Packages) != 0 {
		t.Errorf("Debian.Packages = %v, want the declared empty list", emptyCfg.Debian.Packages)
	}
}

func TestLoadRootAdditionalDebianPackages(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, body string
		want       []string
		wantSource string
	}{
		{"baseline plus new and overlapping", "additional_packages = [\"extra-dev\", \"rsync\"]", append(append([]string(nil), config.DefaultDebianPackages...), "extra-dev"), config.SourceMixed},
		{"explicit base plus addition", "packages = [\"git\"]\nadditional_packages = [\"extra-dev\"]", []string{"git", "extra-dev"}, config.SourceFile},
		{"explicit empty base plus addition", "packages = []\nadditional_packages = [\"extra-dev\"]", []string{"extra-dev"}, config.SourceFile},
		{"empty addition", "additional_packages = []", config.DefaultDebianPackages, config.SourceDefault},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := loadRootFrom(t, "schema = 1\n[provision.debian]\n"+tc.body+"\n")
			if !equalStrings(cfg.Debian.Packages, tc.want) {
				t.Errorf("LoadRoot(%q).Debian.Packages = %v, want %v", tc.body, cfg.Debian.Packages, tc.want)
			}
			if got := effective(t, cfg)["provision.debian.packages"].Source; got != tc.wantSource {
				t.Errorf("LoadRoot(%q).Effective packages source = %q, want %q", tc.body, got, tc.wantSource)
			}
			if !cfg.Declared("provision.debian.additional_packages") {
				t.Errorf("LoadRoot(%q).Declared(additional_packages) = false, want true", tc.body)
			}
		})
	}
}

func TestLoadRootRejectsInvalidDebianPackageDeclarations(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, body, key string }{
		{"duplicate base", "packages = [\"git\", \"git\"]", "provision.debian.packages"},
		{"duplicate additions", "additional_packages = [\"extra\", \"extra\"]", "provision.debian.additional_packages"},
		{"cross-list duplicate", "packages = [\"extra\"]\nadditional_packages = [\"extra\"]", "provision.debian.additional_packages"},
		{"blank addition", "additional_packages = [\"\"]", "provision.debian.additional_packages"},
		{"invalid addition", "additional_packages = [\"libfoo:amd64\"]", "provision.debian.additional_packages"},
		{"uppercase addition", "additional_packages = [\"Libfoo\"]", "provision.debian.additional_packages"},
		{"underscore addition", "additional_packages = [\"lib_foo\"]", "provision.debian.additional_packages"},
		{"leading dot addition", "additional_packages = [\".libfoo\"]", "provision.debian.additional_packages"},
		{"one character addition", "additional_packages = [\"a\"]", "provision.debian.additional_packages"},
		{"uppercase base", "packages = [\"Libfoo\"]", "provision.debian.packages"},
		{"underscore base", "packages = [\"lib_foo\"]", "provision.debian.packages"},
		{"leading dot base", "packages = [\".libfoo\"]", "provision.debian.packages"},
		{"one character base", "packages = [\"a\"]", "provision.debian.packages"},
		{"nonstring addition", "additional_packages = [42]", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := config.LoadRoot(writeRoot(t, map[string]string{config.RootFileName: "schema = 1\n[provision.debian]\n" + tc.body + "\n"}))
			if err == nil {
				t.Fatalf("LoadRoot(%q) = nil, want rejection", tc.body)
			}
			if tc.key != "" && !strings.Contains(err.Error(), tc.key) {
				t.Errorf("LoadRoot(%q) error = %q, want key %q", tc.body, err, tc.key)
			}
		})
	}
}

func TestLoadRootAcceptsDebianPackageNameEdges(t *testing.T) {
	t.Parallel()
	cfg := loadRootFrom(t, "schema = 1\n[provision.debian]\npackages = [\"0a\", \"g++\"]\nadditional_packages = [\"libfoo2.0-dev\"]\n")
	want := []string{"0a", "g++", "libfoo2.0-dev"}
	if !equalStrings(cfg.Debian.Packages, want) {
		t.Errorf("LoadRoot(valid Debian names).Debian.Packages = %v, want %v", cfg.Debian.Packages, want)
	}
}

// A declared alias is validated exactly as before the default existed.
func TestLoadRootDeclaredHostStillOverridesAndValidates(t *testing.T) {
	t.Parallel()

	root := writeRoot(t, map[string]string{config.RootFileName: "schema = 1\n[remote]\nhost = \"build-worker\"\n"})
	cfg, err := config.LoadRoot(root)
	if err != nil {
		t.Fatalf("LoadRoot: %v", err)
	}
	if cfg.Remote.Host != "build-worker" {
		t.Errorf("Remote.Host = %q, want the declared alias", cfg.Remote.Host)
	}
	if s := effective(t, cfg)["remote.host"]; s.Source != config.SourceFile {
		t.Errorf("Effective[remote.host].Source = %q, want %q", s.Source, config.SourceFile)
	}
}

// [routing] is descriptive: it is parsed, validated and echoed, and nothing in
// rexec matches a command against it. The test therefore asserts the recorded
// content and declaration order, which is what a reader of `config show` and
// the routing report sees.
func TestLoadRootRoutingTableIsRecordedInDeclarationOrder(t *testing.T) {
	t.Parallel()

	root := writeRoot(t, map[string]string{config.RootFileName: fixture(t, "routing-root.toml")})
	cfg, err := config.LoadRoot(root)
	if err != nil {
		t.Fatalf("LoadRoot: %v", err)
	}
	wantRemote := []config.RoutingRule{
		{Command: "make go-check", Reason: "run the Go checks on the worker to free local CPU"},
		{Command: "go test ./...", Reason: "full suite is CPU-bound"},
	}
	if len(cfg.Routing.Remote) != len(wantRemote) {
		t.Fatalf("Routing.Remote = %+v, want %+v", cfg.Routing.Remote, wantRemote)
	}
	for i, want := range wantRemote {
		if cfg.Routing.Remote[i] != want {
			t.Errorf("Routing.Remote[%d] = %+v, want %+v", i, cfg.Routing.Remote[i], want)
		}
	}
	wantLocal := []config.RoutingRule{{Command: "git ...", Reason: "mutates authoritative Git state"}}
	if len(cfg.Routing.Local) != 1 || cfg.Routing.Local[0] != wantLocal[0] {
		t.Errorf("Routing.Local = %+v, want %+v", cfg.Routing.Local, wantLocal)
	}

	got := effective(t, cfg)
	if s := got["routing.remote"]; s.Value != "make go-check,go test ./..." || s.Source != config.SourceFile {
		t.Errorf("Effective[routing.remote] = %+v, want the declared commands from the file", s)
	}
	if s := got["routing.local"]; s.Value != "git ..." || s.Source != config.SourceFile {
		t.Errorf("Effective[routing.local] = %+v, want the declared commands from the file", s)
	}
}

// A repository that declares no routing still reports both sides, as empty
// defaults, so the settings list stays the same shape for every document.
func TestLoadRootRoutingAbsentAndHeaderOnly(t *testing.T) {
	t.Parallel()

	for _, body := range []string{"schema = 1\n", "schema = 1\n\n[routing]\n"} {
		root := writeRoot(t, map[string]string{config.RootFileName: body})
		cfg, err := config.LoadRoot(root)
		if err != nil {
			t.Fatalf("LoadRoot(%q): %v", body, err)
		}
		if len(cfg.Routing.Remote) != 0 || len(cfg.Routing.Local) != 0 {
			t.Errorf("Routing = %+v for %q, want no rules", cfg.Routing, body)
		}
		got := effective(t, cfg)
		for _, key := range []string{"routing.remote", "routing.local"} {
			if s := got[key]; s.Value != "" || s.Source != config.SourceDefault {
				t.Errorf("Effective[%q] = %+v for %q, want an empty default", key, s, body)
			}
		}
	}
}

func TestLoadRootRoutingRejections(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name        string
		body        string
		wantReason  config.Reason
		wantMessage []string
	}{
		{
			name:        "rule without a command",
			body:        "schema = 1\n[[routing.remote]]\nreason = \"CPU-bound\"\n",
			wantReason:  config.ReasonRoutingIncomplete,
			wantMessage: []string{"routing.remote[0]", "command"},
		},
		{
			name:        "rule without a reason",
			body:        "schema = 1\n[[routing.local]]\ncommand = \"git push\"\n",
			wantReason:  config.ReasonRoutingIncomplete,
			wantMessage: []string{"routing.local[0]", "git push"},
		},
		{
			name:       "rule with a blank command",
			body:       "schema = 1\n[[routing.remote]]\ncommand = \"  \"\nreason = \"CPU-bound\"\n",
			wantReason: config.ReasonRoutingIncomplete,
		},
		{
			// The index must name the offending rule, not the first one: a
			// table of a dozen rules is otherwise unsearchable.
			name:        "second rule invalid",
			body:        "schema = 1\n[[routing.remote]]\ncommand = \"make go-check\"\nreason = \"CPU-bound\"\n[[routing.remote]]\ncommand = \"go build ./...\"\n",
			wantReason:  config.ReasonRoutingIncomplete,
			wantMessage: []string{"routing.remote[1]"},
		},
		{
			name:        "unknown field inside a rule",
			body:        "schema = 1\n[[routing.remote]]\ncommand = \"make go-check\"\nreason = \"CPU-bound\"\nwhen = \"always\"\n",
			wantReason:  config.ReasonUnknownKey,
			wantMessage: []string{"routing.remote.when"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := writeRoot(t, map[string]string{config.RootFileName: tc.body})
			_, err := config.LoadRoot(root)
			if err == nil {
				t.Fatalf("LoadRoot accepted %q", tc.body)
			}
			if got := config.ReasonOf(err); got != tc.wantReason {
				t.Errorf("ReasonOf = %q, want %q (err: %v)", got, tc.wantReason, err)
			}
			for _, want := range tc.wantMessage {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not mention %q", err.Error(), want)
				}
			}
		})
	}
}

// [project].executables sits beside [project.requirements] in the same table,
// so the round-trip case also pins that adding a scalar list there does not
// disturb the requirements map's hand-rolled decoding.
func TestLoadRootProjectExecutables(t *testing.T) {
	t.Parallel()

	body := "schema = 1\n\n[project]\nexecutables = [\"uv\", \"shellcheck\"]\n\n[project.requirements]\n\".venv\" = \"uv sync\"\n"
	root := writeRoot(t, map[string]string{config.RootFileName: body})
	cfg, err := config.LoadRoot(root)
	if err != nil {
		t.Fatalf("LoadRoot: %v", err)
	}
	if !equalStrings(cfg.Executables, []string{"uv", "shellcheck"}) {
		t.Errorf("Executables = %v, want the declared order", cfg.Executables)
	}
	if len(cfg.Project) != 1 || cfg.Project[0].Path != ".venv" {
		t.Errorf("Project = %+v, want the requirement to survive alongside executables", cfg.Project)
	}
	if s := effective(t, cfg)["project.executables"]; s.Value != "uv,shellcheck" || s.Source != config.SourceFile {
		t.Errorf("Effective[project.executables] = %+v, want the declared list from the file", s)
	}

	absent := writeRoot(t, map[string]string{config.RootFileName: "schema = 1\n"})
	absentCfg, err := config.LoadRoot(absent)
	if err != nil {
		t.Fatalf("LoadRoot(absent): %v", err)
	}
	if len(absentCfg.Executables) != 0 {
		t.Errorf("Executables = %v, want none declared", absentCfg.Executables)
	}
	if s := effective(t, absentCfg)["project.executables"]; s.Value != "" || s.Source != config.SourceDefault {
		t.Errorf("Effective[project.executables] = %+v, want an empty default", s)
	}
}

// Every entry must stay one bare PATH name: anything that could become a path,
// an option or two arguments is refused rather than normalized.
func TestLoadRootProjectExecutablesRejections(t *testing.T) {
	t.Parallel()

	cases := map[string]string{
		"empty entry":     "[\"uv\", \"\"]",
		"path separator":  "[\"./tools/uv\"]",
		"absolute path":   "[\"/usr/bin/uv\"]",
		"option shaped":   "[\"-rf\"]",
		"embedded space":  "[\"uv sync\"]",
		"embedded tab":    "[\"uv\\tsync\"]",
		"duplicate entry": "[\"uv\", \"shellcheck\", \"uv\"]",
		"whitespace only": "[\"  \"]",
	}
	for name, list := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			body := "schema = 1\n\n[project]\nexecutables = " + list + "\n"
			root := writeRoot(t, map[string]string{config.RootFileName: body})
			_, err := config.LoadRoot(root)
			if err == nil {
				t.Fatalf("LoadRoot accepted %s", list)
			}
			if got := config.ReasonOf(err); got != config.ReasonProjectExecutableInvalid {
				t.Errorf("ReasonOf = %q, want %q (err: %v)", got, config.ReasonProjectExecutableInvalid, err)
			}
			if !strings.Contains(err.Error(), "project.executables") {
				t.Errorf("error %q does not name the key", err.Error())
			}
		})
	}
}

// Declared is the load-bearing distinction behind the Debian baseline's
// behaviour on a non-Debian worker, so it is pinned against both origins of one
// effective value rather than against the map it reads.
func TestRootDeclaredSeparatesFileValuesFromCompiledDefaults(t *testing.T) {
	t.Parallel()

	declared := loadRootFrom(t, "schema = 1\n\n[provision.debian]\npackages = [\"rsync\"]\n")
	if !declared.Declared("provision.debian.packages") {
		t.Error("Declared(provision.debian.packages) = false for a list the file declares")
	}
	if declared.Declared("remote.host") {
		t.Error("Declared(remote.host) = true for a host the file never names")
	}

	defaulted := loadRootFrom(t, "schema = 1\n")
	if defaulted.Declared("provision.debian.packages") {
		t.Error("Declared(provision.debian.packages) = true for the compiled baseline")
	}
	if !equalStrings(defaulted.Debian.Packages, config.DefaultDebianPackages) {
		t.Errorf("Debian.Packages = %v, want the compiled baseline", defaulted.Debian.Packages)
	}

	// An empty declared list is a declaration, not an absence: it is how a
	// repository says "converge no packages at all" instead of inheriting the
	// baseline, and Declared is what keeps those two apart.
	empty := loadRootFrom(t, "schema = 1\n\n[provision.debian]\npackages = []\n")
	if !empty.Declared("provision.debian.packages") {
		t.Error("Declared(provision.debian.packages) = false for an explicitly empty list")
	}
	if len(empty.Debian.Packages) != 0 {
		t.Errorf("Debian.Packages = %v, want none for an explicitly empty list", empty.Debian.Packages)
	}

	if defaulted.Declared("no.such.key") {
		t.Error("Declared(no.such.key) = true; an untracked key must degrade to \"default\"")
	}
}

// loadRootFrom loads one in-memory root document, so a case can show the exact
// bytes whose declared/defaulted split it asserts.
func loadRootFrom(t *testing.T, body string) config.Root {
	t.Helper()
	cfg, err := config.LoadRoot(writeRoot(t, map[string]string{config.RootFileName: body}))
	if err != nil {
		t.Fatalf("LoadRoot(%q): %v", body, err)
	}
	return cfg
}
