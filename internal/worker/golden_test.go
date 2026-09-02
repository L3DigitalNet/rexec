package worker

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/L3DigitalNet/remote-execution/internal/config"
)

// goldenDir is the repository-level contract corpus. It lives outside this
// package on purpose: the worker baseline in the operations repository consumes
// the same fixtures, so client and worker prove the contract against one
// committed source rather than against each other's code (REQ-014).
const goldenDir = "../../testdata/worker-contract"

// updateGolden regenerates the corpus:
//
//	REXEC_UPDATE_GOLDEN=1 go test ./internal/worker -run Golden
var updateGolden = os.Getenv("REXEC_UPDATE_GOLDEN") == "1"

func goldenPath(name string) string { return filepath.Join(goldenDir, name) }

// JSON fixtures are tab-indented because the repository's Prettier
// configuration formats JSON with tabs, and these files are committed under the
// structured-config scope its check covers. A space-indented fixture would make
// the golden test and the formatting gate contradict each other.

func checkGolden(t *testing.T, name string, actual []byte) {
	t.Helper()
	path := goldenPath(name)
	if updateGolden {
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatalf("create golden dir: %v", err)
		}
		if err := os.WriteFile(path, actual, 0o644); err != nil { //nolint:gosec // committed fixture
			t.Fatalf("write golden: %v", err)
		}
		return
	}
	want, err := os.ReadFile(path) //nolint:gosec // fixed test corpus path
	if err != nil {
		t.Fatalf("read golden %s: %v", name, err)
	}
	if string(want) != string(actual) {
		t.Fatalf("golden %s drifted.\n--- want ---\n%s\n--- got ---\n%s", name, want, actual)
	}
}

// goldenTools is the fixture declaration set: every pinned core key plus one
// identity per qualified backend class, so the corpus exercises the whole
// accepted grammar rather than a convenient subset.
func goldenTools(t *testing.T) []config.Tool {
	t.Helper()
	tools := make([]config.Tool, 0, 20)
	for i, name := range config.CoreTools() {
		tools = append(tools, coreTool(name, versionForIndex(i)))
	}
	tools = append(tools,
		config.Tool{Key: "aqua:cli/cli", Backend: config.BackendAqua, Name: "cli/cli", Version: "2.62.0",
			Verify: config.VerifyCosign, Mechanism: config.MechanismNative},
		config.Tool{Key: "github:sharkdp/fd", Backend: config.BackendGitHub, Name: "sharkdp/fd", Version: "10.2.0",
			Checksum: "sha256:" + strings.Repeat("1", 64), Mechanism: config.MechanismDeclaredChecksum},
		config.Tool{Key: "cargo:ripgrep", Backend: config.BackendCargo, Name: "ripgrep", Version: "14.1.1",
			Mechanism: config.MechanismBackendRegistry},
		config.Tool{Key: "npm:typescript", Backend: config.BackendNPM, Name: "typescript", Version: "5.6.2",
			Mechanism: config.MechanismBackendRegistry},
		config.Tool{Key: "pipx:ruff", Backend: config.BackendPipx, Name: "ruff", Version: "0.6.9",
			Mechanism: config.MechanismBackendRegistry},
		config.Tool{Key: "go:golang.org/x/tools/cmd/goimports", Backend: config.BackendGo,
			Name: "golang.org/x/tools/cmd/goimports", Version: "0.25.0", Mechanism: config.MechanismBackendRegistry},
		config.Tool{Key: "gem:rubocop", Backend: config.BackendGem, Name: "rubocop", Version: "1.66.1",
			Mechanism: config.MechanismBackendRegistry},
		config.Tool{Key: "http:hello", Backend: config.BackendHTTP, Name: "hello", Version: "1.0.0",
			URL: "https://example.invalid/hello-1.0.0.tar.gz", Checksum: "sha256:" + strings.Repeat("2", 64),
			Mechanism: config.MechanismDeclaredChecksum},
	)
	return tools
}

func versionForIndex(i int) string {
	return "1." + string(rune('0'+i%10)) + ".0"
}

func goldenCompatibility() Compatibility {
	l := validLayout()
	return Compatibility{
		Record:         CompatibilityRecord,
		BaselineSchema: BaselineSchema,
		ProtocolSchema: ProtocolSchema,
		StoreSchema:    StoreSchema,
		ReceiptSchema:  ReceiptSchema,
		LayoutSchema:   LayoutSchema,
		MiseVersion:    config.MiseVersion,
		Platform:       "linux-x86_64",
		Backends:       []string{"aqua", "cargo", "core", "gem", "github", "go", "http", "npm", "pipx"},
		Layout:         l,
		CPUOnline:      40,
		CPUAffinity:    40,
		FreeBytes:      107374182400,
	}
}

// The request fixture pins every identity digest. A change to any identity
// field, to the field order, or to the digest construction re-keys the shared
// store, so it must be a deliberate, reviewed change rather than a silent one.
func TestGoldenConvergenceRequest(t *testing.T) {
	req, err := NewRequest(goldenCompatibility(), goldenTools(t), "repo-0a1b2c3d.host", "req-golden")
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	if len(req.Identities) != 20 {
		t.Fatalf("fixture covers %d identities, want twelve core plus eight qualified", len(req.Identities))
	}
	encoded, err := json.MarshalIndent(req, "", "\t")
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	checkGolden(t, "convergence-request-v1.json", append(encoded, '\n'))

	// The digest table is the half a worker baseline compares against without
	// parsing the request document.
	var digests strings.Builder
	for _, id := range req.Identities {
		digests.WriteString(id.Digest())
		digests.WriteString("  ")
		digests.WriteString(id.Canonical())
		digests.WriteString("\n")
	}
	checkGolden(t, "exact-tool-identity-v1.txt", []byte(digests.String()))
}

func TestGoldenReceiptAndResult(t *testing.T) {
	req, err := NewRequest(goldenCompatibility(), goldenTools(t), "repo-0a1b2c3d.host", "req-golden")
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	var id Identity
	for _, candidate := range req.Identities {
		if candidate.Canonical() == "core:bun@1.0.0" {
			id = candidate
			break
		}
	}
	if id.Name == "" {
		t.Fatal("golden request has no core:bun@1.0.0 identity")
	}
	receipt := Receipt{
		Schema:          ReceiptSchema,
		ProtocolSchema:  ProtocolSchema,
		Identity:        id,
		IdentityDigest:  id.Digest(),
		Mechanism:       MechanismBackendRegistry,
		Evidence:        EvidenceBackendRegistry,
		InstallRelPath:  contributionRelPath,
		HasBin:          true,
		PublishedAtUnix: 1_770_000_000,
		RequestID:       req.RequestID,
	}
	if err := receipt.Validate(id); err != nil {
		t.Fatalf("fixture receipt is invalid: %v", err)
	}
	encoded, err := json.MarshalIndent(receipt, "", "\t")
	if err != nil {
		t.Fatalf("marshal receipt: %v", err)
	}
	checkGolden(t, "receipt-v1.json", append(encoded, '\n'))

	c := &Converger{Layout: validLayout()}
	result := Result{
		Schema:    ResultSchema,
		RequestID: req.RequestID,
		Entries:   []Entry{c.entryFor(id, receipt, StatusInstalled)},
	}
	encodedResult, err := json.MarshalIndent(result, "", "\t")
	if err != nil {
		t.Fatalf("marshal result: %v", err)
	}
	checkGolden(t, "convergence-result-v1.json", append(encodedResult, '\n'))
}

// The compatibility fixture is the record a worker baseline must be able to
// produce, byte for byte, from its manifest plus live probes.
func TestGoldenCompatibilityRecord(t *testing.T) {
	fields := validRecord()
	var b strings.Builder
	keys := []string{
		"record", "baseline_schema", "protocol_schema", "store_schema", "receipt_schema",
		"layout_schema", "backends", "root_workspaces", "root_scratch", "root_tools", "root_receipts",
		"root_cache", "root_temp", "lock_path", "mise_version", "platform",
		"cpu_online", "cpu_affinity", "cpu_quota", "free_bytes",
	}
	for _, key := range keys {
		b.WriteString(key + "=" + fields[key] + "\n")
	}
	record := []byte(b.String())
	checkGolden(t, "worker-compatibility-v2.txt", record)

	parsed, err := ParseCompatibility(record)
	if err != nil {
		t.Fatalf("golden record does not parse: %v", err)
	}
	if err := parsed.Validate(RequiredBackends(goldenTools(t))); err != nil {
		t.Fatalf("golden record does not validate: %v", err)
	}
}

// The protocol scripts are part of the contract the worker baseline is tested
// against, so their bytes are pinned too: an edit that changes remote behavior
// cannot slip in as an invisible diff.
func TestGoldenProtocolScripts(t *testing.T) {
	checkGolden(t, "client-protocol-v2-compatibility.sh", []byte(compatibilityScript+"\n"))
	checkGolden(t, "client-protocol-v2-warm.sh", []byte(warmScript+"\n"))
	checkGolden(t, "client-protocol-v2-converge.sh", []byte(convergeScript+"\n"))
}

// Every value a repository controls must reach the worker as one argv element,
// never as command syntax.
func TestProtocolArgvKeepsHostileValuesAsData(t *testing.T) {
	id := IdentityFor(config.Tool{
		Backend:   config.BackendHTTP,
		Name:      "x; rm -rf / #",
		Version:   "1.0.0 $(id)",
		URL:       "https://example.invalid/`whoami`.tgz",
		Checksum:  "sha256:" + strings.Repeat("3", 64),
		Mechanism: config.MechanismDeclaredChecksum,
	}, "linux-x86_64")

	argv, err := ConvergeArgv(validLayout(), id, DefaultConvergeParams(), false)
	if err != nil {
		t.Fatalf("argv: %v", err)
	}
	if argv[0] != "sh" || argv[1] != "-c" || argv[2] != convergeScript {
		t.Fatalf("transaction is not the fixed client-owned script: %v", argv[:3])
	}
	// The hostile bytes must appear as their own elements, and the script text
	// must not contain them at all.
	if strings.Contains(argv[2], "rm -rf /") {
		t.Fatal("declaration bytes were interpolated into the script")
	}
	last := argv[len(argv)-2:]
	if last[0] != id.MiseKey() || last[1] != id.Version {
		t.Fatalf("declaration was not passed as trailing argv: %v", last)
	}
}
