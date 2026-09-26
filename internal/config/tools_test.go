package config_test

import (
	"strings"
	"testing"

	"github.com/L3DigitalNet/rexec/internal/config"
)

// loadTools loads a root whose [tools] table is the only thing under test.
// runtimes supplies core declarations a case needs as ecosystem prerequisites.
func loadTools(t *testing.T, toolsBody string, runtimes ...string) (config.Root, error) {
	t.Helper()
	var b strings.Builder
	b.WriteString("schema = 1\n[remote]\nhost = \"rexec\"\n[tools]\n")
	for _, r := range runtimes {
		b.WriteString(r + "\n")
	}
	b.WriteString(toolsBody + "\n")
	root := writeRoot(t, map[string]string{config.RootFileName: b.String()})
	return config.LoadRoot(root)
}

func TestToolDeclarationsAcceptEveryPinnedCoreKey(t *testing.T) {
	t.Parallel()

	want := []string{"bun", "deno", "elixir", "erlang", "go", "java", "node", "python", "ruby", "rust", "swift", "zig"}
	if got := config.CoreTools(); !equalStrings(got, want) {
		t.Fatalf("CoreTools() = %v, want the twelve pinned mise %s core keys %v", got, config.MiseVersion, want)
	}

	var body strings.Builder
	for _, name := range want {
		body.WriteString(name + " = \"1.2.3\"\n")
	}
	cfg, err := loadTools(t, body.String())
	if err != nil {
		t.Fatalf("LoadRoot with every core key: %v", err)
	}
	if len(cfg.Tools) != len(want) {
		t.Fatalf("resolved %d tools, want %d", len(cfg.Tools), len(want))
	}
	for _, tool := range cfg.Tools {
		if tool.Backend != config.BackendCore {
			t.Errorf("%s resolved to backend %q, want %q", tool.Key, tool.Backend, config.BackendCore)
		}
		if tool.Mechanism != config.MechanismBackendRegistry {
			t.Errorf("%s mechanism = %q, want %q", tool.Key, tool.Mechanism, config.MechanismBackendRegistry)
		}
	}
}

func TestToolDeclarationNormalization(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name          string
		body          string
		runtimes      []string
		wantCanonical string
		wantMechanism string
	}{
		{
			name:          "core string form",
			body:          `go = "1.26.5"`,
			wantCanonical: "core:go@1.26.5",
			wantMechanism: config.MechanismBackendRegistry,
		},
		{
			name:          "core table form",
			body:          `python = { version = "3.13.1" }`,
			wantCanonical: "core:python@3.13.1",
			wantMechanism: config.MechanismBackendRegistry,
		},
		{
			name:          "aqua with a declared native mechanism",
			body:          `"aqua:cli/cli" = { version = "2.62.0", verify = "cosign" }`,
			wantCanonical: "aqua:cli/cli@2.62.0",
			wantMechanism: config.MechanismNative,
		},
		{
			name:          "github with attestation",
			body:          `"github:cli/cli" = { version = "2.62.0", verify = "github_attestation" }`,
			wantCanonical: "github:cli/cli@2.62.0",
			wantMechanism: config.MechanismNative,
		},
		{
			name:          "github with a declared checksum",
			body:          `"github:cli/cli" = { version = "2.62.0", checksum = "sha256:` + strings.Repeat("a", 64) + `" }`,
			wantCanonical: "github:cli/cli@2.62.0",
			wantMechanism: config.MechanismDeclaredChecksum,
		},
		{
			name:          "http with url and checksum",
			body:          `"http:shellcheck" = { version = "0.10.0", url = "https://example.invalid/s.tar.xz", checksum = "sha256:` + strings.Repeat("b", 64) + `" }`,
			wantCanonical: "http:shellcheck@0.10.0",
			wantMechanism: config.MechanismDeclaredChecksum,
		},
		{
			name:          "npm with its runtime declared",
			body:          `"npm:typescript" = "5.7.2"`,
			runtimes:      []string{`node = "22.11.0"`},
			wantCanonical: "npm:typescript@5.7.2",
			wantMechanism: config.MechanismBackendRegistry,
		},
		{
			name:          "go module",
			body:          `"go:golang.org/x/tools/cmd/goimports" = "0.28.0"`,
			runtimes:      []string{`go = "1.26.5"`},
			wantCanonical: "go:golang.org/x/tools/cmd/goimports@0.28.0",
			wantMechanism: config.MechanismBackendRegistry,
		},
		{
			name:          "gem",
			body:          `"gem:rubocop" = "1.69.2"`,
			runtimes:      []string{`ruby = "3.4.1"`},
			wantCanonical: "gem:rubocop@1.69.2",
			wantMechanism: config.MechanismBackendRegistry,
		},
		{
			name:          "pipx",
			body:          `"pipx:ruff" = "0.8.4"`,
			runtimes:      []string{`python = "3.13.1"`},
			wantCanonical: "pipx:ruff@0.8.4",
			wantMechanism: config.MechanismBackendRegistry,
		},
		{
			name:          "cargo",
			body:          `"cargo:ripgrep" = "14.1.1"`,
			runtimes:      []string{`rust = "1.83.0"`},
			wantCanonical: "cargo:ripgrep@14.1.1",
			wantMechanism: config.MechanismBackendRegistry,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg, err := loadTools(t, tc.body, tc.runtimes...)
			if err != nil {
				t.Fatalf("LoadRoot: %v", err)
			}
			var found *config.Tool
			for i := range cfg.Tools {
				if cfg.Tools[i].Canonical() == tc.wantCanonical {
					found = &cfg.Tools[i]
				}
			}
			if found == nil {
				t.Fatalf("no declaration resolved to %s (got %+v)", tc.wantCanonical, cfg.Tools)
			}
			if found.Mechanism != tc.wantMechanism {
				t.Errorf("mechanism = %q, want %q", found.Mechanism, tc.wantMechanism)
			}
		})
	}
}

func TestPipxGitDeclarationRequiresExactSourceAndRuntime(t *testing.T) {
	t.Parallel()
	commit := strings.Repeat("a", 40)
	git := `"pipx:git+https://example.invalid/tools/example-cli.git" = { version = "` + commit + `", package = "example-cli", package_version = "5.29.0", executable = "example-cli" }`
	uv := `"github:astral-sh/uv" = { version = "0.12.3", checksum = "sha256:` + strings.Repeat("b", 64) + `" }`
	root, err := loadTools(t, git, `python = "3.14.0"`, uv)
	if err != nil {
		t.Fatalf("exact Git declaration rejected: %v", err)
	}
	for _, tool := range root.Tools {
		if !tool.IsGitPipx() {
			continue
		}
		if tool.Mechanism != config.MechanismGitCommit || tool.PythonRef != "core:python@3.14.0" || tool.UVRef != "github:astral-sh/uv@0.12.3" {
			t.Fatalf("Git resolution = %+v", tool)
		}
		shown := false
		for _, setting := range root.Effective() {
			if setting.Key != "tools."+tool.Canonical() {
				continue
			}
			shown = strings.Contains(setting.Value, "package=example-cli") && strings.Contains(setting.Value, "package_version=5.29.0") && strings.Contains(setting.Value, "executable=example-cli") && strings.Contains(setting.Value, "python=core:python@3.14.0") && strings.Contains(setting.Value, "uv=github:astral-sh/uv@0.12.3")
		}
		if !shown {
			t.Fatal("effective configuration omitted Git source expectations")
		}
		return
	}
	t.Fatal("Git tool absent")
}

func TestPipxGitRejectsUnsafeOrIncompleteSources(t *testing.T) {
	t.Parallel()
	commit := strings.Repeat("a", 40)
	options := `, package = "example-cli", package_version = "5.29.0", executable = "example-cli"`
	uv := `"github:astral-sh/uv" = { version = "0.12.3", checksum = "sha256:` + strings.Repeat("b", 64) + `" }`
	cases := []struct {
		name, source, version, suffix string
	}{
		{"moving ref", "https://example.invalid/tools/example-cli.git", "main", options},
		{"short ref", "https://example.invalid/tools/example-cli.git", "abc123", options},
		{"userinfo", "https://token@example.invalid/tools/example-cli.git", commit, options},
		{"query", "https://example.invalid/tools/example-cli.git?x=1", commit, options},
		{"fragment", "https://example.invalid/tools/example-cli.git#main", commit, options},
		{"non HTTPS", "http://example.invalid/tools/example-cli.git", commit, options},
		{"missing package", "https://example.invalid/tools/example-cli.git", commit, `, package_version = "5.29.0", executable = "example-cli"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := `"pipx:git+` + tc.source + `" = { version = "` + tc.version + `"` + tc.suffix + ` }`
			if _, err := loadTools(t, body, `python = "3.14.0"`, uv); err == nil {
				t.Fatalf("accepted %s", body)
			}
		})
	}
	valid := `"pipx:git+https://example.invalid/tools/example-cli.git" = { version = "` + commit + `"` + options + ` }`
	if _, err := loadTools(t, valid, `python = "3.14.0"`); config.ReasonOf(err) != config.ReasonToolRuntimeMissing {
		t.Fatalf("missing uv runtime reason = %q, want %q", config.ReasonOf(err), config.ReasonToolRuntimeMissing)
	}
}

func TestToolDeclarationRejections(t *testing.T) {
	t.Parallel()

	sha := "sha256:" + strings.Repeat("c", 64)

	cases := []struct {
		name        string
		body        string
		runtimes    []string
		wantReason  config.Reason
		wantMessage []string
	}{
		{
			name:        "registry shorthand for a non-core tool",
			body:        `ripgrep = "14.1.1"`,
			wantReason:  config.ReasonToolKeyShorthand,
			wantMessage: []string{"ripgrep", "aqua:"},
		},
		{
			name:        "core key carrying a core prefix",
			body:        `"core:go" = "1.26.5"`,
			wantReason:  config.ReasonToolKeyQualifiedCore,
			wantMessage: []string{"go"},
		},
		{
			name:        "core key carrying a backend prefix",
			body:        `"aqua:go" = { version = "1.26.5", verify = "cosign" }`,
			wantReason:  config.ReasonToolKeyQualifiedCore,
			wantMessage: []string{"go"},
		},
		{
			name:        "unsupported backend",
			body:        `"asdf:direnv" = "2.35.0"`,
			wantReason:  config.ReasonToolBackendUnsupported,
			wantMessage: []string{"asdf"},
		},
		{
			name:       "qualified key with no identity",
			body:       `"github:" = "1.0.0"`,
			wantReason: config.ReasonToolIncomplete,
		},
		{
			name:        "floating channel",
			body:        `go = "latest"`,
			wantReason:  config.ReasonToolVersionFloating,
			wantMessage: []string{"latest"},
		},
		{
			name:       "lts channel",
			body:       `node = "lts"`,
			wantReason: config.ReasonToolVersionFloating,
		},
		{
			name:       "range constraint",
			body:       `go = "^1.26"`,
			wantReason: config.ReasonToolVersionFloating,
		},
		{
			name:       "wildcard version",
			body:       `python = "3.13.x"`,
			wantReason: config.ReasonToolVersionFloating,
		},
		{
			name:       "ref selector",
			body:       `node = "ref:main"`,
			wantReason: config.ReasonToolVersionFloating,
		},
		{
			name:       "empty version",
			body:       `go = ""`,
			wantReason: config.ReasonToolIncomplete,
		},
		{
			name:       "table without a version",
			body:       `"github:cli/cli" = { verify = "cosign" }`,
			wantReason: config.ReasonToolIncomplete,
		},
		{
			name:        "unknown declaration field",
			body:        `go = { version = "1.26.5", install_script = "curl | sh" }`,
			wantReason:  config.ReasonUnknownKey,
			wantMessage: []string{"install_script"},
		},
		{
			name:        "npm without its runtime",
			body:        `"npm:typescript" = "5.7.2"`,
			wantReason:  config.ReasonToolRuntimeMissing,
			wantMessage: []string{"node"},
		},
		{
			name:        "pipx without its runtime",
			body:        `"pipx:ruff" = "0.8.4"`,
			wantReason:  config.ReasonToolRuntimeMissing,
			wantMessage: []string{"python"},
		},
		{
			name:        "pipx GitHub owner and repository",
			body:        `"pipx:astral-sh/ruff" = "0.8.4"`,
			runtimes:    []string{`python = "3.13.1"`},
			wantReason:  config.ReasonToolVerificationUnobservable,
			wantMessage: []string{"pipx:astral-sh/ruff", "immutable source verification"},
		},
		{
			name:        "pipx Git URL",
			body:        `"pipx:git+https://github.com/astral-sh/ruff.git" = "0.8.4"`,
			runtimes:    []string{`python = "3.13.1"`},
			wantReason:  config.ReasonToolVersionFloating,
			wantMessage: []string{"full lowercase 40-hex commit"},
		},
		{
			name:        "gem without its runtime",
			body:        `"gem:rubocop" = "1.69.2"`,
			wantReason:  config.ReasonToolRuntimeMissing,
			wantMessage: []string{"ruby"},
		},
		{
			name:        "cargo without its runtime",
			body:        `"cargo:ripgrep" = "14.1.1"`,
			wantReason:  config.ReasonToolRuntimeMissing,
			wantMessage: []string{"rust"},
		},
		{
			name:        "go module without its runtime",
			body:        `"go:golang.org/x/tools/cmd/goimports" = "0.28.0"`,
			wantReason:  config.ReasonToolRuntimeMissing,
			wantMessage: []string{"go"},
		},
		{
			// OQ-004: aqua's install exposes no mechanism rexec can observe, so
			// an undeclared one must fail rather than be assumed.
			name:        "aqua without a declared native mechanism",
			body:        `"aqua:cli/cli" = "2.62.0"`,
			wantReason:  config.ReasonToolVerificationUnobservable,
			wantMessage: []string{"verify", "cosign"},
		},
		{
			// OQ-004: aqua silently ignores checksum, so accepting one would
			// record integrity that never ran.
			name:        "aqua carrying a checksum",
			body:        `"aqua:cli/cli" = { version = "2.62.0", checksum = "` + sha + `" }`,
			wantReason:  config.ReasonToolChecksumUnsupported,
			wantMessage: []string{"aqua", "github"},
		},
		{
			name:        "github with neither mechanism nor checksum",
			body:        `"github:cli/cli" = "2.62.0"`,
			wantReason:  config.ReasonToolVerificationUnobservable,
			wantMessage: []string{"checksum"},
		},
		{
			name:       "github declaring both",
			body:       `"github:cli/cli" = { version = "2.62.0", verify = "cosign", checksum = "` + sha + `" }`,
			wantReason: config.ReasonToolVerificationInvalid,
		},
		{
			name:        "http without a checksum",
			body:        `"http:shellcheck" = { version = "0.10.0", url = "https://example.invalid/s.tar.xz" }`,
			wantReason:  config.ReasonToolVerificationUnobservable,
			wantMessage: []string{"checksum"},
		},
		{
			name:       "http without a url",
			body:       `"http:shellcheck" = { version = "0.10.0", checksum = "` + sha + `" }`,
			wantReason: config.ReasonToolIncomplete,
		},
		{
			name:       "checksum on a registry backend",
			body:       `"npm:typescript" = { version = "5.7.2", checksum = "` + sha + `" }`,
			runtimes:   []string{`node = "22.11.0"`},
			wantReason: config.ReasonToolChecksumUnsupported,
		},
		{
			name:       "native verify on a backend that has none",
			body:       `"npm:typescript" = { version = "5.7.2", verify = "cosign" }`,
			runtimes:   []string{`node = "22.11.0"`},
			wantReason: config.ReasonToolVerificationInvalid,
		},
		{
			name:       "unknown verification mechanism",
			body:       `"github:cli/cli" = { version = "2.62.0", verify = "trust-me" }`,
			wantReason: config.ReasonToolVerificationInvalid,
		},
		{
			name:       "malformed checksum",
			body:       `"github:cli/cli" = { version = "2.62.0", checksum = "abc123" }`,
			wantReason: config.ReasonToolVerificationInvalid,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadTools(t, tc.body, tc.runtimes...)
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
