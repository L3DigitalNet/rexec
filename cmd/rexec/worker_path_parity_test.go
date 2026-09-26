package main

// PATH parity uses the public convergence seam to exercise worker.entryFor.
// The transport returns valid warm receipts without a worker or tool download.

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/L3DigitalNet/rexec/internal/config"
	"github.com/L3DigitalNet/rexec/internal/worker"
)

type reviewWarmTransport struct{ output string }

func (r reviewWarmTransport) Run(_ context.Context, op worker.Op) (int, error) {
	if op.Name == "git-warm-validate" || op.Name == "activation-bins-validate" {
		return 0, nil
	}
	if op.Name != "warm" {
		return 0, fmt.Errorf("unexpected operation %q", op.Name)
	}
	_, err := io.WriteString(op.Stdout, r.output)
	return 0, err
}

func TestReviewDoctorWarmPathMatchesConvergedEntries(t *testing.T) {
	tools := make([]config.Tool, 0)
	for _, name := range config.CoreTools() {
		tools = append(tools, config.Tool{Backend: config.BackendCore, Name: name, Version: "1.2.3", Mechanism: config.MechanismBackendRegistry})
	}
	for _, backend := range []string{config.BackendAqua, config.BackendGitHub, config.BackendCargo, config.BackendNPM, config.BackendPipx, config.BackendGo, config.BackendGem, config.BackendHTTP} {
		tools = append(tools, config.Tool{Backend: backend, Name: "fixture-" + backend, Version: "1.2.3", Mechanism: config.MechanismBackendRegistry})
	}
	uv := config.Tool{Backend: config.BackendAqua, Name: "astral-sh/uv", Version: "1.2.3", Mechanism: config.MechanismBackendRegistry}
	tools = append(tools, uv, config.Tool{Backend: config.BackendPipx, Name: "git+https://example.invalid/review.git", Version: strings.Repeat("a", 40), Mechanism: config.MechanismGitCommit, PythonRef: "core:python@1.2.3", UVRef: uv.Canonical(), Package: "review", PackageVersion: "1.2.3", Executable: "review"})
	for platform := range worker.SupportedPlatforms {
		for _, hasBin := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/bin=%t", platform, hasBin), func(t *testing.T) {
				layout := worker.Layout{Tools: "/store-v2/root with 'quotes'/tools", Workspaces: "/workspaces"}
				req, err := worker.NewRequest(worker.Compatibility{Platform: platform, MiseVersion: config.MiseVersion, Layout: layout}, tools, "workspace", "review")
				if err != nil {
					t.Fatal(err)
				}
				found := make(map[string]worker.Receipt)
				var output strings.Builder
				for i := len(req.Identities) - 1; i >= 0; i-- {
					id := req.Identities[i]
					r := worker.Receipt{Schema: worker.ReceiptSchema, ProtocolSchema: worker.ProtocolSchema, Identity: id, IdentityDigest: id.Digest(), Mechanism: id.Mechanism, Evidence: worker.EvidenceBackendRegistry, InstallRelPath: ".rexec-contribution", HasBin: hasBin}
					if id.Installer == "uv" {
						r.Evidence = worker.EvidenceGitCommit
						r.LauncherSHA256 = strings.Repeat("d", 64)
					}
					found[id.Digest()] = r
					raw, err := r.Encode()
					if err != nil {
						t.Fatal(err)
					}
					fmt.Fprintf(&output, "rexec-receipt %s %s\n", id.Digest(), base64.StdEncoding.EncodeToString(raw))
				}
				c := worker.Converger{Layout: layout, Transport: reviewWarmTransport{output: output.String()}}
				result, err := c.Converge(t.Context(), req)
				if err != nil {
					t.Fatal(err)
				}
				got := warmPathEntries(layout, req, found)
				want := activationPathEntries(result)
				if !slices.Equal(got, want) || len(got) != len(req.Identities) {
					t.Fatalf("warm doctor PATH=%v, converged execution PATH=%v, want one path per identity", got, want)
				}
				for i, id := range req.Identities {
					expected := path.Join(layout.Tools, id.Digest(), ".rexec-contribution")
					if hasBin {
						expected = path.Join(expected, "bin")
					}
					if got[i] != expected {
						t.Errorf("identity %s path=%q, want %q", id.Canonical(), got[i], expected)
					}
				}
			})
		}
	}
}
