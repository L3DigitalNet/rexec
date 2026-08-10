package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/L3DigitalNet/remote-execution/internal/config"
)

// TestConfigTemplatesParse is the template/parser drift guard. The templates are
// documentation and generated file in one, so a key spelled the way the docs
// would like it rather than the way internal/config decodes it would hand the
// user a file rexec itself rejects.
func TestConfigTemplatesParse(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	userPath := filepath.Join(dir, "config.toml")
	repoRoot := filepath.Join(dir, "repo")
	if err := os.MkdirAll(repoRoot, 0o750); err != nil {
		t.Fatalf("create repo dir: %v", err)
	}
	write := func(path, content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}
	write(userPath, userConfigTemplate)
	write(filepath.Join(repoRoot, ".rexec.toml"), repoConfigTemplate)

	cfg, err := config.Load(userPath, repoRoot)
	if err != nil {
		t.Fatalf("config.Load on the written templates failed: %v", err)
	}

	// The one active key must survive the round trip, and every commented key
	// must leave the built-in default in place.
	if cfg.Host != "rexec" {
		t.Errorf("Host = %q, want the template's active host", cfg.Host)
	}
	defaults := config.Defaults()
	if cfg.MaxSyncPasses != defaults.MaxSyncPasses || cfg.Execution.Jobs != defaults.Execution.Jobs {
		t.Errorf("a commented template key changed a default: %+v", cfg)
	}
	if !cfg.Execution.AutoParallel || !cfg.LockWait || !cfg.FallbackToLocal {
		t.Errorf("a commented template key disabled a default: %+v", cfg)
	}
}

func TestConfigTemplatesCoverEveryConfigurationSection(t *testing.T) {
	t.Parallel()

	required := []string{
		"[env]",
		"[sync]",
		"[ssh]",
		"[execution]",
		"[logging]",
		"[provision]",
		"[provision.fedora]",
		"[provision.debian]",
		"[provision.tools]",
	}
	for name, template := range map[string]string{
		"user":       userConfigTemplate,
		"repository": repoConfigTemplate,
	} {
		for _, section := range required {
			if !strings.Contains(template, section) {
				t.Errorf("%s template does not document %s", name, section)
			}
		}
	}
}

// Uncommenting the templates must also parse: the keys they suggest are the ones
// a user will actually enable, so a misspelled commented key is just as broken as
// a misspelled active one.
func TestConfigTemplatesParseWhenUncommented(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	repoRoot := filepath.Join(dir, "repo")
	if err := os.MkdirAll(repoRoot, 0o750); err != nil {
		t.Fatalf("create repo dir: %v", err)
	}
	userPath := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(userPath, []byte(uncomment(userConfigTemplate)), 0o600); err != nil {
		t.Fatalf("write user config: %v", err)
	}
	if err := os.WriteFile(filepath.Join(repoRoot, ".rexec.toml"), []byte(uncomment(repoConfigTemplate)), 0o600); err != nil {
		t.Fatalf("write repo config: %v", err)
	}

	cfg, err := config.Load(userPath, repoRoot)
	if err != nil {
		t.Fatalf("config.Load on the uncommented templates failed: %v", err)
	}
	if cfg.Execution.Jobs != 24 {
		t.Errorf("Execution.Jobs = %d, want the template's suggested 24", cfg.Execution.Jobs)
	}
	if cfg.Env["UV_CACHE_DIR"] != "{remote_cache}/uv" {
		t.Errorf("Env[UV_CACHE_DIR] = %q, want the template's placeholder value", cfg.Env["UV_CACHE_DIR"])
	}
	if len(cfg.Provision.Tools) == 0 {
		t.Error("the templates document no [provision.tools] entry that actually decodes")
	}
	if len(cfg.Provision.Fedora.Packages) == 0 {
		t.Error("the templates document no [provision.fedora] packages that actually decode")
	}
}

// uncomment turns every commented configuration line ("#key = value") back into
// an active one, leaving prose comments ("# sentence") alone.
func uncomment(template string) string {
	lines := strings.Split(template, "\n")
	for i, line := range lines {
		if !strings.HasPrefix(line, "#") || strings.HasPrefix(line, "# ") {
			continue
		}
		lines[i] = strings.TrimPrefix(line, "#")
	}
	return strings.Join(lines, "\n")
}

func TestConfigInitWritesUserConfig(t *testing.T) {
	p := newInproc(t)

	// The harness pre-writes a configuration, so the fresh-file path needs it
	// gone first; removing it also proves the parent directory is reused.
	target := filepath.Join(p.config, "rexec", "config.toml")
	if err := os.Remove(target); err != nil {
		t.Fatalf("remove seeded config: %v", err)
	}

	if code := run([]string{"config", "init"}); code != 0 {
		t.Fatalf("run(config init) = %d, want 0", code)
	}
	stdout, _ := p.output()
	if !strings.Contains(stdout, target) {
		t.Errorf("stdout = %q, want the written path %q", stdout, target)
	}

	written, err := os.ReadFile(target) // #nosec G304 -- the path is inside the test sandbox.
	if err != nil {
		t.Fatalf("read written config: %v", err)
	}
	if string(written) != userConfigTemplate {
		t.Error("the written file is not the template rexec help config prints")
	}
	if _, err := config.Load(target, ""); err != nil {
		t.Errorf("rexec cannot load the file it just wrote: %v", err)
	}
}

func TestConfigInitRefusesToOverwrite(t *testing.T) {
	p := newInproc(t)
	target := filepath.Join(p.config, "rexec", "config.toml")

	before, err := os.ReadFile(target) // #nosec G304 -- the path is inside the test sandbox.
	if err != nil {
		t.Fatalf("read seeded config: %v", err)
	}

	if code := run([]string{"config", "init"}); code == 0 {
		t.Fatal("run(config init) overwrote an existing file")
	}
	_, stderr := p.output()
	if !strings.Contains(stderr, "--force") {
		t.Errorf("stderr = %q, want the --force remedy", stderr)
	}

	after, err := os.ReadFile(target) // #nosec G304 -- the path is inside the test sandbox.
	if err != nil {
		t.Fatalf("read config after refusal: %v", err)
	}
	if string(after) != string(before) {
		t.Error("the existing configuration was modified despite the refusal")
	}
}

func TestConfigInitForceOverwrites(t *testing.T) {
	p := newInproc(t)
	target := filepath.Join(p.config, "rexec", "config.toml")

	if code := run([]string{"config", "init", "--force"}); code != 0 {
		t.Fatalf("run(config init --force) = %d, want 0", code)
	}
	written, err := os.ReadFile(target) // #nosec G304 -- the path is inside the test sandbox.
	if err != nil {
		t.Fatalf("read written config: %v", err)
	}
	if string(written) != userConfigTemplate {
		t.Error("--force did not replace the file with the template")
	}
}

func TestWriteConfigTemplateRefusesSymlinks(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		dangling bool
		force    bool
	}{
		{name: "existing target"},
		{name: "existing target with force", force: true},
		{name: "dangling target", dangling: true},
		{name: "dangling target with force", dangling: true, force: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			target := filepath.Join(dir, "target.toml")
			link := filepath.Join(dir, "config.toml")
			original := "keep this"
			if !tc.dangling {
				if err := os.WriteFile(target, []byte(original), 0o600); err != nil {
					t.Fatalf("write target: %v", err)
				}
			}
			if err := os.Symlink(target, link); err != nil {
				t.Fatalf("create symlink: %v", err)
			}

			err := writeConfigTemplate(link, "replacement", tc.force)
			if err == nil || !strings.Contains(err.Error(), "symbolic link") {
				t.Fatalf("writeConfigTemplate() error = %v, want symbolic-link refusal", err)
			}
			if tc.dangling {
				if _, err := os.Stat(target); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("dangling target was created: %v", err)
				}
				return
			}
			got, err := os.ReadFile(target) // #nosec G304 -- target is inside the test sandbox.
			if err != nil {
				t.Fatalf("read target: %v", err)
			}
			if string(got) != original {
				t.Errorf("symlink target = %q, want %q", got, original)
			}
		})
	}
}

func TestConfigInitRepoScope(t *testing.T) {
	p := newInproc(t)

	if code := run([]string{"config", "init", "--repo"}); code != 0 {
		t.Fatalf("run(config init --repo) = %d, want 0", code)
	}

	target := filepath.Join(p.repo, ".rexec.toml")
	written, err := os.ReadFile(target) // #nosec G304 -- the path is inside the test sandbox.
	if err != nil {
		t.Fatalf("read written repository config: %v", err)
	}
	if string(written) != repoConfigTemplate {
		t.Error("--repo did not write the repository template")
	}
	stdout, _ := p.output()
	if !strings.Contains(stdout, target) {
		t.Errorf("stdout = %q, want the written path %q", stdout, target)
	}
	if _, err := config.Load("", p.repo); err != nil {
		t.Errorf("rexec cannot load the repository file it just wrote: %v", err)
	}
}

// --repo needs a repository root; outside one it must say so rather than writing
// a file into whatever directory the user happened to be in.
func TestConfigInitRepoScopeOutsideRepository(t *testing.T) {
	p := newInproc(t)
	t.Chdir(t.TempDir())

	if code := run([]string{"config", "init", "--repo"}); code == 0 {
		t.Fatal("run(config init --repo) succeeded outside a git repository")
	}
	_, stderr := p.output()
	if !strings.Contains(stderr, "Git repository") {
		t.Errorf("stderr = %q, want an explanation naming the missing repository", stderr)
	}
}

func TestConfigInitRejectsBadActions(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"no action", []string{"config"}, "requires an action"},
		{"unknown action", []string{"config", "reset"}, "unknown config action"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := parse(tc.args)
			if err == nil {
				t.Fatalf("parse(%q) succeeded, want a usage error", tc.args)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %q, want it to contain %q", err, tc.want)
			}
			if classify(err) != exitUsage {
				t.Errorf("classify = %d, want %d", classify(err), exitUsage)
			}
		})
	}
}

func TestParseConfigInitFlags(t *testing.T) {
	t.Parallel()

	inv, err := parse([]string{"config", "init", "--repo", "--force"})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if inv.sub != "config" || inv.action != "init" {
		t.Fatalf("sub/action = %q/%q, want config/init", inv.sub, inv.action)
	}
	if !inv.opts.configRepo || !inv.opts.configForce {
		t.Errorf("opts = %+v, want both --repo and --force recorded", inv.opts)
	}
}

// A stat failure that is not "does not exist" must be reported rather than
// treated as a free path to overwrite.
func TestWriteConfigTemplateReportsStatFailure(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	// A path that treats a regular file as a directory cannot be statted, and
	// cannot be created either.
	if err := writeConfigTemplate(filepath.Join(file, "config.toml"), "body", false); err == nil {
		t.Error("writeConfigTemplate succeeded through a non-directory path")
	}
}
