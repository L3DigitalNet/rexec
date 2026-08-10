package worker

import (
	"strings"
	"testing"

	"github.com/L3DigitalNet/remote-execution/internal/config"
)

func evidenceFor(lines ...string) Observation {
	prefixed := make([]string, 0, len(lines))
	for _, l := range lines {
		prefixed = append(prefixed, evidenceCollectionMarker+l)
	}
	return ObserveEvidence(collectEvidenceLines(prefixed))
}

// Normal-verbosity "verify ..." lines are progress labels printed before an
// attempt and appear even when nothing verifies. Treating one as proof would
// let an unverified artifact activate, so this is the single most important
// negative case in the integrity contract.
func TestProgressLabelsAreNotEvidence(t *testing.T) {
	o := evidenceFor(
		"verify cli/cli 2.62.0",
		"verify aqua:cli/cli with cosign",
		"generate checksum cli_2.62.0_linux_amd64.tar.gz",
	)
	if o.Cosign || o.Attestation || o.SLSA || o.RegistryChecksum {
		t.Fatalf("progress labels were treated as verification: %+v", o)
	}
}

func TestObserveEvidenceRecognizesPositiveMarkers(t *testing.T) {
	cases := map[string]struct {
		line  string
		check func(Observation) bool
	}{
		"cosign":      {"✓ Cosign verified", func(o Observation) bool { return o.Cosign }},
		"attestation": {"✓ GitHub artifact attestations verified", func(o Observation) bool { return o.Attestation }},
		"slsa":        {"DEBUG SLSA provenance verified successfully", func(o Observation) bool { return o.SLSA }},
		"registry":    {"DEBUG checksum fd-v10.2.0-x86_64.tar.gz", func(o Observation) bool { return o.RegistryChecksum }},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if !tc.check(evidenceFor(tc.line)) {
				t.Fatalf("marker %q was not observed", tc.line)
			}
		})
	}
}

// An aqua or GitHub declaration that asked for a native mechanism must fail
// closed when the install produced no evidence that it ran.
func TestNativeVerificationFailsClosedWithoutEvidence(t *testing.T) {
	cases := map[string]config.Tool{
		"aqua cosign": {
			Backend: config.BackendAqua, Name: "cli/cli", Version: "2.62.0",
			Verify: config.VerifyCosign, Mechanism: config.MechanismNative,
		},
		"github attestation": {
			Backend: config.BackendGitHub, Name: "sharkdp/fd", Version: "10.2.0",
			Verify: config.VerifyGitHubAttestation, Mechanism: config.MechanismNative,
		},
	}
	for name, tool := range cases {
		t.Run(name, func(t *testing.T) {
			id := IdentityFor(tool, "linux-x86_64")
			_, _, err := evidenceFor("verify started", "downloading artifact").Mechanism(id)
			if got := ReasonOf(err); got != ReasonVerificationUnobserved {
				t.Fatalf("reason = %q (err=%v)", got, err)
			}
			// The wrong native mechanism must not satisfy the declaration either.
			other := "✓ Cosign verified"
			if tool.Verify == config.VerifyCosign {
				other = "✓ GitHub artifact attestations verified"
			}
			if _, _, err := evidenceFor(other).Mechanism(id); ReasonOf(err) != ReasonVerificationUnobserved {
				t.Fatalf("a different mechanism satisfied %q", tool.Verify)
			}
		})
	}
}

func TestMechanismClaimsAreHonest(t *testing.T) {
	cases := []struct {
		name          string
		tool          config.Tool
		lines         []string
		wantMechanism string
		wantEvidence  string
	}{
		{
			name: "aqua cosign observed",
			tool: config.Tool{Backend: config.BackendAqua, Name: "cli/cli", Version: "2.62.0",
				Verify: config.VerifyCosign, Mechanism: config.MechanismNative},
			lines:         []string{"✓ Cosign verified"},
			wantMechanism: MechanismNative,
			wantEvidence:  EvidenceCosign,
		},
		{
			name: "github attestation observed",
			tool: config.Tool{Backend: config.BackendGitHub, Name: "cli/cli", Version: "2.62.0",
				Verify: config.VerifyGitHubAttestation, Mechanism: config.MechanismNative},
			lines:         []string{"✓ GitHub artifact attestations verified"},
			wantMechanism: MechanismNative,
			wantEvidence:  EvidenceAttestation,
		},
		{
			name: "declared checksum enforced",
			tool: config.Tool{Backend: config.BackendHTTP, Name: "hello", Version: "1.0.0",
				URL: "https://example.invalid/h.tgz", Checksum: "sha256:" + strings.Repeat("a", 64),
				Mechanism: config.MechanismDeclaredChecksum},
			lines:         nil,
			wantMechanism: MechanismDeclaredChecksum,
			wantEvidence:  EvidenceDeclaredChecksum,
		},
		{
			name:          "registry backend with no native marker",
			tool:          coreTool("node", "22.11.0"),
			lines:         []string{"generate checksum node-v22.11.0-linux-x64.tar.gz"},
			wantMechanism: MechanismBackendRegistry,
			wantEvidence:  EvidenceBackendRegistry,
		},
		{
			name:          "registry backend records a stronger observed mechanism",
			tool:          coreTool("node", "22.11.0"),
			lines:         []string{"DEBUG SLSA provenance verified successfully"},
			wantMechanism: MechanismNative,
			wantEvidence:  EvidenceSLSA,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			id := IdentityFor(tc.tool, "linux-x86_64")
			mechanism, evidence, err := evidenceFor(tc.lines...).Mechanism(id)
			if err != nil {
				t.Fatalf("mechanism: %v", err)
			}
			if mechanism != tc.wantMechanism || evidence != tc.wantEvidence {
				t.Fatalf("got (%q,%q), want (%q,%q)", mechanism, evidence, tc.wantMechanism, tc.wantEvidence)
			}
		})
	}
}

// Evidence text never becomes a receipt or diagnostic value: only closed
// vocabulary tokens do.
func TestEvidenceTextIsNeverRetained(t *testing.T) {
	id := IdentityFor(coreTool("node", "22.11.0"), "linux-x86_64")
	secret := "https://token:s3cr3t@example.invalid/node.tar.gz" //nolint:gosec // fixture URL, not a credential
	_, evidence, err := evidenceFor("DEBUG downloading "+secret, "DEBUG checksum node.tar.gz").Mechanism(id)
	if err != nil {
		t.Fatalf("mechanism: %v", err)
	}
	if strings.Contains(evidence, "s3cr3t") || strings.Contains(evidence, "example.invalid") {
		t.Fatalf("evidence retained captured text: %q", evidence)
	}
}

func TestEvidenceCollectionIsBounded(t *testing.T) {
	lines := make([]string, evidenceMaxObservedLines+50)
	for i := range lines {
		lines[i] = "DEBUG noise"
	}
	lines[len(lines)-1] = "✓ Cosign verified"
	o := evidenceFor(lines...)
	if !o.Truncated {
		t.Fatal("expected truncation to be recorded")
	}
	if o.Cosign {
		t.Fatal("a marker beyond the collection bound must not be trusted")
	}
}
