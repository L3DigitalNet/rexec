package worker

import (
	"regexp"
	"strings"

	"github.com/L3DigitalNet/rexec/internal/config"
)

// Verification mechanisms a receipt may claim, re-exported from the frozen
// configuration policy so that receipt code has one vocabulary to compare
// against (verification-evidence-policy-v1).
const (
	MechanismNative           = config.MechanismNative
	MechanismDeclaredChecksum = config.MechanismDeclaredChecksum
	MechanismBackendRegistry  = config.MechanismBackendRegistry
	MechanismGitCommit        = config.MechanismGitCommit
)

// Evidence tokens recorded in receipts. They are a closed vocabulary rather
// than captured text: install stderr can contain artifact URLs and asset names,
// and a receipt is a durable record, so only these fixed tokens are ever
// persisted (NFR-006, SPEC-IUFN NFR-004).
const (
	EvidenceCosign            = "cosign_verified"
	EvidenceAttestation       = "github_attestation_verified"
	EvidenceSLSA              = "slsa_provenance_verified"
	EvidenceRegistryChecksum  = "registry_checksum_verified"
	EvidenceDeclaredChecksum  = "declared_checksum_enforced"
	EvidenceBackendRegistry   = "backend_registry_integrity"
	EvidenceGitCommit         = "git_commit_observed"
	evidenceLineLimit         = 512
	evidenceMaxObservedLines  = 400
	evidenceCollectionMarker  = "rexec-evidence:"
	evidenceTruncationWarning = "install evidence exceeded the collection bound"
)

// Positive verification markers observed in pinned mise v2026.8.3 debug stderr.
//
// The distinctions here are the whole point and were established empirically
// (plan OQ-004):
//
//   - Normal-verbosity "verify ..." lines are progress labels printed BEFORE an
//     attempt and appear even when nothing verifies. They are deliberately
//     absent from this table; matching them would let an unverified install
//     produce a "native" receipt.
//   - Cosign and GitHub attestation announce success explicitly.
//   - SLSA logs its success only at debug level, which is why the transaction
//     always installs with MISE_LOG_LEVEL=debug.
//   - A registry checksum run logs "checksum <asset>", while an unverified one
//     logs "generate checksum <asset>". The leading "generate" is the only
//     tell, so the pattern anchors on a line start that is not preceded by it.
var (
	cosignPattern     = regexp.MustCompile(`Cosign verified`)
	attestationPatter = regexp.MustCompile(`GitHub artifact attestations verified`)
	slsaPattern       = regexp.MustCompile(`SLSA provenance verified successfully`)
	checksumPattern   = regexp.MustCompile(`(^|\s)checksum\s+\S`)
	generatePattern   = regexp.MustCompile(`generate\s+checksum`)
)

// Observation is what one install's captured debug stderr proves ran.
type Observation struct {
	Cosign           bool
	Attestation      bool
	SLSA             bool
	RegistryChecksum bool
	GitCommit        bool

	// Truncated records that the worker stopped collecting evidence at the
	// bound. It never upgrades a claim; it exists so a fail-closed rejection can
	// say why nothing was observed.
	Truncated bool
}

// ObserveEvidence classifies captured install-stderr lines.
//
// Lines are matched, counted and discarded: nothing from this input is ever
// stored or returned, so an artifact URL or an error message containing a
// credential cannot survive into a receipt or a diagnostic.
func ObserveEvidence(lines []string) Observation {
	var o Observation
	for i, line := range lines {
		if i >= evidenceMaxObservedLines {
			o.Truncated = true
			break
		}
		if len(line) > evidenceLineLimit {
			line = line[:evidenceLineLimit]
		}
		switch {
		case line == EvidenceGitCommit:
			o.GitCommit = true
		case cosignPattern.MatchString(line):
			o.Cosign = true
		case attestationPatter.MatchString(line):
			o.Attestation = true
		case slsaPattern.MatchString(line):
			o.SLSA = true
		case checksumPattern.MatchString(line) && !generatePattern.MatchString(line):
			o.RegistryChecksum = true
		}
	}
	return o
}

// Mechanism decides what this install may honestly claim, or refuses to
// publish.
//
// The declaration's resolved policy mechanism sets the obligation:
//
//   - native — the declaration asked for a specific native mechanism, so that
//     exact mechanism must appear in the evidence. Absence is a hard failure
//     with no fallback, which is the fail-closed half of D-007: an aqua or
//     GitHub artifact whose verification did not demonstrably run must not
//     become active.
//   - declared_checksum — pinned mise's github and http backends enforce a
//     declared checksum by failing the install on mismatch, so a completed
//     install is itself the evidence. No stronger claim is derived even if a
//     native marker also appears, because the checksum is the control this
//     declaration bound.
//   - backend_registry — the registry is the integrity boundary. If the install
//     nevertheless demonstrated a native mechanism, that stronger observed fact
//     is recorded, since honesty forbids overclaiming but not underclaiming.
func (o Observation) Mechanism(id Identity) (mechanism, evidence string, err error) {
	tool := id.Canonical()
	switch id.Mechanism {
	case MechanismGitCommit:
		if !o.GitCommit {
			return "", "", o.unobserved(tool, MechanismGitCommit)
		}
		return MechanismGitCommit, EvidenceGitCommit, nil
	case MechanismNative:
		switch id.Verify {
		case config.VerifyCosign:
			if !o.Cosign {
				return "", "", o.unobserved(tool, config.VerifyCosign)
			}
			return MechanismNative, EvidenceCosign, nil
		case config.VerifyGitHubAttestation:
			if !o.Attestation {
				return "", "", o.unobserved(tool, config.VerifyGitHubAttestation)
			}
			return MechanismNative, EvidenceAttestation, nil
		default:
			return "", "", failf(ReasonRequestInvalid, "converge", tool,
				"declaration resolves to a native mechanism without naming one")
		}
	case MechanismDeclaredChecksum:
		return MechanismDeclaredChecksum, EvidenceDeclaredChecksum, nil
	case MechanismBackendRegistry:
		switch {
		case o.Cosign:
			return MechanismNative, EvidenceCosign, nil
		case o.Attestation:
			return MechanismNative, EvidenceAttestation, nil
		case o.SLSA:
			return MechanismNative, EvidenceSLSA, nil
		case o.RegistryChecksum:
			return MechanismNative, EvidenceRegistryChecksum, nil
		}
		return MechanismBackendRegistry, EvidenceBackendRegistry, nil
	default:
		return "", "", failf(ReasonRequestInvalid, "converge", tool,
			"declaration carries unknown verification policy %q", id.Mechanism)
	}
}

func (o Observation) unobserved(tool, want string) error {
	detail := ""
	if o.Truncated {
		detail = "; " + evidenceTruncationWarning
	}
	return failf(ReasonVerificationUnobserved, "converge", tool,
		"install completed without observable %s verification, so no receipt was published%s", want, detail)
}

// collectEvidenceLines extracts the evidence markers from a transaction's
// protocol output.
func collectEvidenceLines(out []string) []string {
	lines := make([]string, 0, len(out))
	for _, line := range out {
		if rest, ok := strings.CutPrefix(line, evidenceCollectionMarker); ok {
			lines = append(lines, rest)
		}
	}
	return lines
}
