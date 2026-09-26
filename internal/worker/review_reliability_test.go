package worker

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// These probes use the existing fake mise fixture and production shell scripts;
// no real tool download or configured worker mutation is part of the fixture.
func TestReviewTransactionDeadlineIncludesWhere(t *testing.T) {
	w := newFakeWorker(t)
	modified := strings.Replace(fakeMiseScript, "  where)\n", "  where)\n    sleep 4\n", 1)
	if err := os.WriteFile(filepath.Join(w.binDir, "mise"), []byte(modified), 0o755); err != nil { //nolint:gosec // fixture helper must be executable
		t.Fatal(err)
	}
	c := w.converger()
	c.Params = ConvergeParams{DeadlineSeconds: 1, GraceSeconds: 1, MinFreeKiB: 1}
	req := newRequest(t, w, coreTool("node", "22.11.0"))
	_, err := c.Converge(t.Context(), req)
	if got := ReasonOf(err); got != ReasonTimeout {
		t.Fatalf("post-install validation exceeding deadline: reason=%q err=%v, want %q", got, err, ReasonTimeout)
	}
	if _, err := os.Stat(w.receiptPath(req.Identities[0])); !os.IsNotExist(err) {
		t.Fatalf("receipt exists after whole-transaction deadline: %v", err)
	}
	assertColdLockReleased(t, w, 0)
}

func TestReviewCompatibilityProbeDoesNotCreateTools(t *testing.T) {
	w := newFakeWorker(t)
	manifest := w.writeManifest(nil)
	if err := os.Remove(w.layout.Tools); err != nil {
		t.Fatal(err)
	}
	_, err := w.transport().Run(t.Context(), Op{Name: "compatibility", Argv: CompatibilityArgv(manifest)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(w.layout.Tools); !os.IsNotExist(err) {
		t.Fatalf("read-only compatibility probe created missing tools root: %v", err)
	}
}

func TestReviewWarmRejectsMissingBin(t *testing.T) {
	w := newFakeWorker(t)
	c := w.converger()
	req := newRequest(t, w, coreTool("node", "22.11.0"))
	result, err := c.Converge(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(result.Entries[0].BinPath); err != nil {
		t.Fatal(err)
	}
	found, rejected, err := c.Warm(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 0 || rejected[req.Identities[0].Digest()] == "" {
		t.Fatalf("Warm after missing bin: found=%d rejected=%v, want rejected identity", len(found), rejected)
	}
}
