package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/L3DigitalNet/rexec/internal/config"
)

// TestRootTemplateParses is the template/parser drift guard. The template is
// documentation and generated file in one, so a key spelled the way the prose
// would like it rather than the way internal/config decodes it would hand the
// user a file rexec itself rejects.
func TestRootTemplateParses(t *testing.T) {
	t.Parallel()

	root := writeTemplate(t, rootConfigTemplate)
	cfg, err := config.LoadRoot(root)
	if err != nil {
		t.Fatalf("LoadRoot on the written template failed: %v", err)
	}

	// The active declarations must survive the round trip, and every
	// commented key must leave its compiled default in place.
	if cfg.Schema != config.SchemaVersion || cfg.Remote.Host != "rexec" {
		t.Errorf("schema/host = %d/%q, want the template's active declarations", cfg.Schema, cfg.Remote.Host)
	}
	if !cfg.Declared("provision.debian.packages") || len(cfg.Debian.Packages) != 0 {
		t.Errorf("new project must explicitly request no packages, got %v", cfg.Debian.Packages)
	}
	defaults := config.RootDefaults()
	if cfg.Sync.MaxPasses != defaults.Sync.MaxPasses || cfg.Execution.Jobs != defaults.Execution.Jobs {
		t.Errorf("a commented template key changed a default: %+v", cfg)
	}
	if !cfg.Execution.AutoParallel || !cfg.Sync.LockWait || !cfg.Logging.Enabled || !cfg.SSH.BatchMode {
		t.Errorf("a commented template key disabled a default: %+v", cfg)
	}
}

// FR-029 narrows FR-015: the git_context template comment must state the
// replacement-versus-in-place distinction, the blast radius (this
// repository's workspaces, never another repository's context or the local
// checkout), the repaired and unrepaired attributes, and the per-client
// recovery — never offering removal of the context reference as a repair,
// or `clean --all` alone as the metadata-drift remedy (D-010). v0.6.0 adds
// no configuration key, so this is a comment-only assertion (PV-T6-001).
func TestRootTemplateGitContextCommentStatesTheNarrowedBoundary(t *testing.T) {
	t.Parallel()

	for _, want := range []string{
		"a replacement write (commit, reset, gc) is discarded",
		"in-place modification of\n# a shared object is repaired, per workspace",
		"never\n# another repository's context and never your local checkout",
		"re-materializing that workspace with a\n# current client",
		"rexec clean --all for a released pre-v0.6.0 client",
		"repaired by no materialization",
		"context reference via rexec reclaim",
	} {
		if !strings.Contains(rootConfigTemplate, want) {
			t.Errorf("the root template's git_context comment does not state %q", want)
		}
	}
	if !strings.Contains(rootConfigTemplate, "#git_context = true") {
		t.Error("v0.6.0 must add no configuration key: git_context stays the sole, unchanged commented key")
	}
}

// Preserve is intentionally not another exclusion spelling: it withholds one
// exact worker-owned path from the sender and protects it from receiver
// deletion when its local parent vanishes (GitHub #19).
func TestRootTemplatePreserveStatesThePersistenceBoundary(t *testing.T) {
	t.Parallel()

	for _, want := range []string{
		"exact repository-relative paths",
		"withheld from the sender and protected from\n# receiver deletion",
		"remains when the path is absent locally",
		"exclude, which is perishable when its local parent disappears",
		"#preserve = [\"build/go-verify.stamp\"]",
	} {
		if !strings.Contains(rootConfigTemplate, want) {
			t.Errorf("the root template's preserve comment does not state %q", want)
		}
	}
}

// The template documents every section schema 1 accepts, because it is what a
// user reads before writing a configuration by hand.
func TestRootTemplateCoversEverySection(t *testing.T) {
	t.Parallel()

	for _, section := range []string{
		"schema = 1",
		"[remote]",
		"[ssh]",
		"[routing]",
		"[tools]",
		"[env]",
		"[sync]",
		"[execution]",
		"[logging]",
		"[provision.debian]",
		"[project.requirements]",
	} {
		if !strings.Contains(rootConfigTemplate, section) {
			t.Errorf("the root template does not document %s", section)
		}
	}
}

// The template must not resurrect a removed authority: a user who uncommented a
// legacy key would get a file the parser rejects. Only key spellings are
// forbidden — the prose deliberately names `.rexecignore` and the user-level
// file in order to say that neither is read any more.
func TestRootTemplateNamesNoRemovedAuthority(t *testing.T) {
	t.Parallel()

	for _, removed := range []string{
		"remote_state_root",
		"remote_cache_root",
		"fallback_to_local",
		"[provision.fedora]",
		"[provision.tools]",
		"[default]",
	} {
		if strings.Contains(rootConfigTemplate, removed) {
			t.Errorf("the root template still names the removed %q", removed)
		}
	}
}

// Uncommenting the template must also parse: the keys it suggests are the ones a
// user will actually enable, so a misspelled commented key is just as broken as
// a misspelled active one.
func TestRootTemplateParsesWhenUncommented(t *testing.T) {
	t.Parallel()

	root := writeTemplate(t, uncomment(rootConfigTemplate))
	cfg, err := config.LoadRoot(root)
	if err != nil {
		t.Fatalf("LoadRoot on the uncommented template failed: %v", err)
	}
	if cfg.Execution.Jobs != 24 {
		t.Errorf("execution.jobs = %d, want the template's suggested 24", cfg.Execution.Jobs)
	}
	if cfg.Env["UV_CACHE_DIR"] != "{remote_cache}/uv" {
		t.Errorf("env[UV_CACHE_DIR] = %q, want the template's placeholder value", cfg.Env["UV_CACHE_DIR"])
	}
	if got, want := cfg.Sync.Preserve, "build/go-verify.stamp"; len(got) != 1 || got[0] != want {
		t.Errorf("sync.preserve = %v, want [%q]", got, want)
	}
	if len(cfg.Tools) == 0 {
		t.Error("the template documents no [tools] declaration that actually decodes")
	}
	gitFound := false
	for _, tool := range cfg.Tools {
		if tool.IsGitPipx() {
			gitFound = tool.Mechanism == config.MechanismGitCommit && tool.PackageVersion == "5.29.0" && tool.UVRef != ""
		}
	}
	if !gitFound {
		t.Error("the uncommented template lacks a complete Git source declaration")
	}
	if !cfg.Declared("provision.debian.additional_packages") || len(cfg.Debian.AdditionalPackages) != 1 || cfg.Debian.AdditionalPackages[0] != "libfoo-dev" {
		t.Errorf("LoadRoot(uncommented template).Debian.AdditionalPackages = %v, want [libfoo-dev] from a declared key", cfg.Debian.AdditionalPackages)
	}
	if len(cfg.Project) == 0 {
		t.Error("the template documents no [project.requirements] entry that actually decodes")
	}
	if len(cfg.Routing.Remote) != 1 || len(cfg.Routing.Local) != 1 {
		t.Errorf("routing.remote/local = %d/%d rules, want the template's one suggested rule each",
			len(cfg.Routing.Remote), len(cfg.Routing.Local))
	}
}

func writeTemplate(t *testing.T, body string) string {
	t.Helper()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, config.RootFileName), []byte(body), 0o600); err != nil {
		t.Fatalf("write template: %v", err)
	}
	return root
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

func TestConfigInitWritesTheTemplateItDocuments(t *testing.T) {
	p := newInproc(t)

	if code := run([]string{"config", "init"}); code != 0 {
		t.Fatalf("run(config init) = %d, want 0", code)
	}
	target := filepath.Join(p.repo, config.RootFileName)
	stdout, _ := p.output()
	if !strings.Contains(stdout, target) {
		t.Errorf("stdout = %q, want the written path %q", stdout, target)
	}
	written, err := os.ReadFile(target) // #nosec G304 -- the path is inside the test sandbox.
	if err != nil {
		t.Fatalf("read written config: %v", err)
	}
	if string(written) != rootConfigTemplate {
		t.Error("the written file is not the template rexec help config prints")
	}
	if got := p.sshCommands(t); got != "" {
		t.Errorf("config init contacted the worker: %q", got)
	}
}

func TestConfigInitRefusesToOverwrite(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "")
	target := filepath.Join(p.repo, config.RootFileName)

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
	p.rootConfig(t, "")

	if code := run([]string{"config", "init", "--force"}); code != 0 {
		t.Fatalf("run(config init --force) = %d, want 0", code)
	}
	written, err := os.ReadFile(filepath.Join(p.repo, config.RootFileName)) // #nosec G304 -- test sandbox path.
	if err != nil {
		t.Fatalf("read written config: %v", err)
	}
	if string(written) != rootConfigTemplate {
		t.Error("--force did not replace the file with the template")
	}
}

// There is no user-level scope any more, so the removed flag must be rejected
// with guidance rather than quietly writing a second file.
func TestConfigInitRejectsTheRemovedRepoScope(t *testing.T) {
	p := newInproc(t)

	if code := run([]string{"config", "init", "--repo"}); code != exitUsage {
		t.Fatalf("run(config init --repo) = %d, want %d", code, exitUsage)
	}
	_, stderr := p.output()
	if !strings.Contains(stderr, "--repo") {
		t.Errorf("stderr = %q, want the removed-flag diagnostic", stderr)
	}
	if _, err := os.Stat(filepath.Join(p.repo, config.RootFileName)); !os.IsNotExist(err) {
		t.Errorf("a rejected config init wrote a configuration (stat error: %v)", err)
	}
}

// Outside a repository there is no root to write into, so init must say so
// rather than writing a file into whatever directory the user happened to be in.
func TestConfigInitOutsideARepository(t *testing.T) {
	p := newInproc(t)
	t.Chdir(t.TempDir())

	if code := run([]string{"config", "init"}); code == 0 {
		t.Fatal("run(config init) succeeded outside a git repository")
	}
	_, stderr := p.output()
	if !strings.Contains(stderr, "Git repository") {
		t.Errorf("stderr = %q, want an explanation naming the missing repository", stderr)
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
			link := filepath.Join(dir, config.RootFileName)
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

func TestConfigRejectsBadActions(t *testing.T) {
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
			_, err := parseTarget(tc.args)
			if err == nil {
				t.Fatalf("parseTarget(%q) succeeded, want a usage error", tc.args)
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
