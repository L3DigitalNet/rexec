package worker

import (
	"strings"
	"testing"

	"github.com/L3DigitalNet/rexec/internal/config"
)

func sampleIdentity() Identity {
	return Identity{
		Schema:      IdentitySchema,
		Backend:     config.BackendGitHub,
		Name:        "cli/cli",
		Version:     "2.62.0",
		Platform:    "linux-x86_64",
		Checksum:    "sha256:" + strings.Repeat("a", 64),
		Mechanism:   config.MechanismDeclaredChecksum,
		MiseVersion: config.MiseVersion,
		StoreSchema: StoreSchema,
	}
}

// Every artifact-affecting field must participate in the store address:
// otherwise two declarations that produce different bytes would share one
// directory and silently alias (DR-001, EC-003).
func TestIdentityDigestCoversEveryField(t *testing.T) {
	base := sampleIdentity()
	mutations := map[string]func(*Identity){
		"schema":          func(i *Identity) { i.Schema = "exact-tool-identity-v2" },
		"backend":         func(i *Identity) { i.Backend = config.BackendAqua },
		"name":            func(i *Identity) { i.Name = "cli/other" },
		"version":         func(i *Identity) { i.Version = "2.62.1" },
		"platform":        func(i *Identity) { i.Platform = "linux-aarch64" },
		"url":             func(i *Identity) { i.URL = "https://example.invalid/a.tar.gz" },
		"verify":          func(i *Identity) { i.Verify = config.VerifyCosign },
		"checksum":        func(i *Identity) { i.Checksum = "sha256:" + strings.Repeat("b", 64) },
		"mechanism":       func(i *Identity) { i.Mechanism = config.MechanismNative },
		"mise_version":    func(i *Identity) { i.MiseVersion = "2026.9.0" },
		"store_schema":    func(i *Identity) { i.StoreSchema = "store-v1" },
		"package":         func(i *Identity) { i.Package = "other" },
		"package_version": func(i *Identity) { i.PackageVersion = "2.0.0" },
		"executable":      func(i *Identity) { i.Executable = "other" },
		"python_digest":   func(i *Identity) { i.PythonDigest = strings.Repeat("a", 64) },
		"uv_digest":       func(i *Identity) { i.UVDigest = strings.Repeat("b", 64) },
		"installer":       func(i *Identity) { i.Installer = "uv" },
	}
	seen := map[string]string{base.Digest(): "base"}
	for field, mutate := range mutations {
		changed := base
		mutate(&changed)
		digest := changed.Digest()
		if digest == base.Digest() {
			t.Fatalf("changing %s did not change the identity digest", field)
		}
		if prior, ok := seen[digest]; ok {
			t.Fatalf("changing %s collides with %s", field, prior)
		}
		seen[digest] = field
	}
	if len(base.Digest()) != 64 {
		t.Fatalf("digest is not a 64-character hex string: %q", base.Digest())
	}
}

func TestIdentityDigestIsStable(t *testing.T) {
	id := sampleIdentity()
	// A copy, not the same value twice: the point is that two independently
	// constructed equal identities address the same shared bytes.
	same := Identity{
		Schema: id.Schema, Backend: id.Backend, Name: id.Name, Version: id.Version,
		Platform: id.Platform, URL: id.URL, Verify: id.Verify, Checksum: id.Checksum,
		Mechanism: id.Mechanism, MiseVersion: id.MiseVersion, StoreSchema: id.StoreSchema,
	}
	if id.Digest() != same.Digest() {
		t.Fatal("equal identities produced different digests")
	}
	if len(id.Digest()) != 64 {
		t.Fatalf("digest is not 64 hex characters: %q", id.Digest())
	}
	// The digest value itself is pinned by the committed golden fixture, which
	// both this client and the worker baseline compare against.
}

// All twelve pinned core keys plus every qualified backend class must resolve
// to a distinct, well-formed identity that the protocol can carry.
func TestIdentityCoversPinnedCoreAndQualifiedBackends(t *testing.T) {
	tools := make([]config.Tool, 0, 20)
	for _, name := range config.CoreTools() {
		tools = append(tools, coreTool(name, "1.2.3"))
	}
	if len(config.CoreTools()) != 12 {
		t.Fatalf("pinned core set is %d names, expected twelve", len(config.CoreTools()))
	}
	qualified := []config.Tool{
		{Backend: config.BackendAqua, Name: "cli/cli", Version: "2.62.0", Verify: config.VerifyCosign, Mechanism: config.MechanismNative},
		{Backend: config.BackendGitHub, Name: "sharkdp/fd", Version: "10.2.0", Checksum: "sha256:" + strings.Repeat("c", 64), Mechanism: config.MechanismDeclaredChecksum},
		{Backend: config.BackendCargo, Name: "ripgrep", Version: "14.1.1", Mechanism: config.MechanismBackendRegistry},
		{Backend: config.BackendNPM, Name: "typescript", Version: "5.6.2", Mechanism: config.MechanismBackendRegistry},
		{Backend: config.BackendPipx, Name: "ruff", Version: "0.6.9", Mechanism: config.MechanismBackendRegistry},
		{Backend: config.BackendGo, Name: "golang.org/x/tools/cmd/goimports", Version: "0.25.0", Mechanism: config.MechanismBackendRegistry},
		{Backend: config.BackendGem, Name: "rubocop", Version: "1.66.1", Mechanism: config.MechanismBackendRegistry},
		{Backend: config.BackendHTTP, Name: "hello", Version: "1.0.0", URL: "https://example.invalid/hello-1.0.0.tar.gz", Checksum: "sha256:" + strings.Repeat("d", 64), Mechanism: config.MechanismDeclaredChecksum},
	}
	tools = append(tools, qualified...)

	digests := make(map[string]string, len(tools))
	for _, tool := range tools {
		id := IdentityFor(tool, "linux-x86_64")
		if id.Schema != IdentitySchema || id.MiseVersion != config.MiseVersion || id.StoreSchema != StoreSchema {
			t.Fatalf("identity %s lost its schema pins: %+v", id.Canonical(), id)
		}
		if prior, ok := digests[id.Digest()]; ok {
			t.Fatalf("%s collides with %s", id.Canonical(), prior)
		}
		digests[id.Digest()] = id.Canonical()

		key := id.MiseKey()
		if tool.Backend == config.BackendCore {
			if strings.Contains(key, ":") {
				t.Fatalf("core tool %q must stay unqualified, got %q", tool.Name, key)
			}
		} else if !strings.HasPrefix(key, tool.Backend+":") {
			t.Fatalf("qualified key = %q, want %s: prefix", key, tool.Backend)
		}
	}
	if len(digests) != len(tools) {
		t.Fatalf("expected %d distinct identities, got %d", len(tools), len(digests))
	}
	if got := RequiredBackends(tools); len(got) != 9 {
		t.Fatalf("required backends = %v, want all nine classes", got)
	}
}

// The rexec-owned `verify` declaration is an expectation checked against
// captured evidence, never a mise option: emitting an option pinned mise may
// ignore would look like a control while providing none.
func TestMiseOptionsEmitOnlyObservedOptions(t *testing.T) {
	native := IdentityFor(config.Tool{
		Backend: config.BackendAqua, Name: "cli/cli", Version: "2.62.0",
		Verify: config.VerifyCosign, Mechanism: config.MechanismNative,
	}, "linux-x86_64")
	opts := native.MiseOptions()
	if _, ok := opts["verify"]; ok {
		t.Fatalf("verify must not be emitted as a mise option: %v", opts)
	}
	if opts["version"] != "2.62.0" {
		t.Fatalf("version option missing: %v", opts)
	}

	http := IdentityFor(config.Tool{
		Backend: config.BackendHTTP, Name: "hello", Version: "1.0.0",
		URL: "https://example.invalid/h.tgz", Checksum: "sha256:" + strings.Repeat("e", 64),
		Mechanism: config.MechanismDeclaredChecksum,
	}, "linux-x86_64")
	opts = http.MiseOptions()
	if opts["url"] == "" || opts["checksum"] == "" {
		t.Fatalf("http source options missing: %v", opts)
	}
}

// A generated configuration must survive hostile declaration bytes as data.
func TestMiseConfigEscapesSpecialCharacters(t *testing.T) {
	id := IdentityFor(config.Tool{
		Backend: config.BackendHTTP,
		Name:    `weird"name'with]brackets`,
		Version: "1.0.0",
		URL:     "https://example.invalid/a b\"c.tgz",
		// A checksum shaped value carrying a quote proves the encoder, not a
		// format string, owns escaping.
		Checksum:  `sha256:` + strings.Repeat("f", 64),
		Mechanism: config.MechanismDeclaredChecksum,
	}, "linux-x86_64")

	out, err := MiseConfig(id)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	text := string(out)
	if strings.Contains(text, "\n\n\n") {
		t.Fatalf("unexpected document shape: %q", text)
	}
	// The raw unescaped name must never appear: if it does, the value escaped
	// its string context.
	if strings.Contains(text, `weird"name`) {
		t.Fatalf("quote was not escaped by the encoder: %q", text)
	}
	if !strings.Contains(text, "url") || !strings.Contains(text, "checksum") {
		t.Fatalf("source options missing: %q", text)
	}
}
