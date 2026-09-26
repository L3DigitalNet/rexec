package worker

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/L3DigitalNet/rexec/internal/config"
)

func publishedReceipt(id Identity) Receipt {
	return Receipt{
		Schema:          ReceiptSchema,
		ProtocolSchema:  ProtocolSchema,
		Identity:        id,
		IdentityDigest:  id.Digest(),
		Mechanism:       id.Mechanism,
		Evidence:        EvidenceDeclaredChecksum,
		InstallRelPath:  contributionRelPath,
		HasBin:          true,
		PublishedAtUnix: 1_770_000_000,
		RequestID:       "req-1",
	}
}

func TestReceiptRoundTrips(t *testing.T) {
	id := sampleIdentity()
	raw, err := publishedReceipt(id).Encode()
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	decoded, err := DecodeReceipt(raw)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if err := decoded.Validate(id); err != nil {
		t.Fatalf("validate: %v", err)
	}
}

func TestDecodeReceiptRequiresOneCompleteDocument(t *testing.T) {
	raw, err := publishedReceipt(sampleIdentity()).Encode()
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	for _, tail := range []string{"{}", "null", "[]", "true", "123", `"text"`, "garbage", " \t\r\n{}", " \t\r\ngarbage"} {
		t.Run(tail, func(t *testing.T) {
			_, err := DecodeReceipt(append(append([]byte(nil), raw...), tail...))
			if got := ReasonOf(err); got != ReasonReceiptMalformed {
				t.Fatalf("DecodeReceipt with trailing %q: reason=%q err=%v, want %q", tail, got, err, ReasonReceiptMalformed)
			}
		})
	}
	decoded, err := DecodeReceipt(append(append([]byte(nil), raw...), " \t\r\n"...))
	if err != nil {
		t.Fatalf("DecodeReceipt with trailing JSON whitespace: %v", err)
	}
	if err := decoded.Validate(sampleIdentity()); err != nil {
		t.Fatalf("receipt with trailing JSON whitespace no longer validates: %v", err)
	}
}

func TestGitReceiptRequiresObservedCommitAndLauncherHash(t *testing.T) {
	id := IdentityFor(config.Tool{Backend: config.BackendPipx, Name: "git+https://example.invalid/tools/example-cli.git", Version: strings.Repeat("a", 40), Mechanism: config.MechanismGitCommit, Package: "example-cli", PackageVersion: "5.29.0", Executable: "example-cli"}, "linux-x86_64")
	id.PythonDigest = strings.Repeat("b", 64)
	id.UVDigest = strings.Repeat("c", 64)
	r := publishedReceipt(id)
	r.Evidence = EvidenceGitCommit
	if got := ReasonOf(r.Validate(id)); got != ReasonReceiptMalformed {
		t.Fatalf("missing launcher hash reason = %q, want %q", got, ReasonReceiptMalformed)
	}
	r.LauncherSHA256 = strings.Repeat("d", 64)
	if err := r.Validate(id); err != nil {
		t.Fatalf("valid Git receipt rejected: %v", err)
	}
	r.Evidence = EvidenceBackendRegistry
	if got := ReasonOf(r.Validate(id)); got != ReasonReceiptMismatch {
		t.Fatalf("wrong Git evidence reason = %q, want %q", got, ReasonReceiptMismatch)
	}
}

// A receipt edited after publication must never activate. The digest recorded
// alongside the identity is what makes the edit detectable.
func TestReceiptTamperDetection(t *testing.T) {
	id := sampleIdentity()
	receipt := publishedReceipt(id)
	receipt.Identity.Version = "9.9.9"
	if got := ReasonOf(receipt.Validate(id)); got != ReasonReceiptTampered {
		t.Fatalf("edited identity reason = %q", got)
	}

	receipt = publishedReceipt(id)
	receipt.Mechanism = MechanismNative
	receipt.Evidence = EvidenceCosign
	// Upgrading only the claim leaves the digest intact, so the check that
	// catches it is the closed mechanism vocabulary plus the identity match: the
	// claim must still describe the same declaration.
	if err := receipt.Validate(id); err != nil {
		t.Fatalf("mechanism upgrade must remain structurally valid here: %v", err)
	}
	receipt.Mechanism = "trust_me"
	if got := ReasonOf(receipt.Validate(id)); got != ReasonReceiptMalformed {
		t.Fatalf("unknown mechanism reason = %q", got)
	}
}

func TestReceiptRejectsForeignIdentityAndSchema(t *testing.T) {
	id := sampleIdentity()
	other := id
	other.Version = "2.63.0"

	if got := ReasonOf(publishedReceipt(other).Validate(id)); got != ReasonReceiptMismatch {
		t.Fatalf("foreign identity reason = %q", got)
	}

	stale := publishedReceipt(id)
	stale.Schema = "receipt-v0"
	if got := ReasonOf(stale.Validate(id)); got != ReasonReceiptMismatch {
		t.Fatalf("foreign receipt schema reason = %q", got)
	}

	priorStore := id
	priorStore.StoreSchema = "store-v0"
	crossSchema := publishedReceipt(priorStore)
	if got := ReasonOf(crossSchema.Validate(priorStore)); got != ReasonStoreSchemaMismatch {
		t.Fatalf("cross-schema reuse reason = %q", got)
	}
}

// A receipt from a future client generation must fail closed rather than be
// partially understood: the ignored fields are exactly where a new integrity
// rule would live.
func TestDecodeReceiptRejectsUnknownFields(t *testing.T) {
	raw, err := publishedReceipt(sampleIdentity()).Encode()
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	var generic map[string]any
	if err := json.Unmarshal(raw, &generic); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	generic["attestation_bundle"] = "future"
	future, _ := json.Marshal(generic)
	if got := ReasonOf(mustFailDecode(t, future)); got != ReasonReceiptMalformed {
		t.Fatalf("unknown-field reason = %q", got)
	}
	if got := ReasonOf(mustFailDecode(t, []byte("{not json"))); got != ReasonReceiptMalformed {
		t.Fatalf("malformed reason = %q", got)
	}
}

func mustFailDecode(t *testing.T, raw []byte) error {
	t.Helper()
	if _, err := DecodeReceipt(raw); err != nil {
		return err
	}
	t.Fatalf("decode unexpectedly succeeded")
	return nil
}

// A receipt cannot steer activation outside its own identity directory.
func TestReceiptInstallPathContainment(t *testing.T) {
	id := sampleIdentity()
	for _, bad := range []string{"", "/abs/path", "../../etc", "installs/../../escape", "installs/./x", "in\nstalls"} {
		receipt := publishedReceipt(id)
		receipt.InstallRelPath = bad
		if got := ReasonOf(receipt.Validate(id)); got != ReasonReceiptMalformed {
			t.Fatalf("install path %q accepted (reason %q)", bad, got)
		}
	}
}

func TestAdmittedMechanismsMatchFrozenPolicy(t *testing.T) {
	want := map[string]bool{
		config.MechanismNative:           true,
		config.MechanismDeclaredChecksum: true,
		config.MechanismBackendRegistry:  true,
		config.MechanismGitCommit:        true,
	}
	if len(admittedMechanisms) != len(want) {
		t.Fatalf("mechanism vocabulary drifted: %v", admittedMechanisms)
	}
	for name := range want {
		if !admittedMechanisms[name] {
			t.Fatalf("mechanism %q missing", name)
		}
	}
}

// Errors leaving this package must stay safe to persist.
func TestErrorsCarryNoUntrustedText(t *testing.T) {
	id := sampleIdentity()
	id.URL = "https://user:hunter2@example.invalid/secret.tgz"
	receipt := publishedReceipt(id)
	receipt.InstallRelPath = "../escape"
	err := receipt.Validate(id)
	if err == nil {
		t.Fatal("expected rejection")
	}
	if strings.Contains(err.Error(), "hunter2") {
		t.Fatalf("diagnostic leaked a source credential: %v", err)
	}
}
