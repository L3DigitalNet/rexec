package worker

import (
	"bytes"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// These probes use the existing fake mise fixture and production shell scripts;
// no real tool download or configured worker mutation is part of the fixture.
func TestReviewTransactionDeadlineIncludesWhere(t *testing.T) {
	w := newFakeWorker(t)
	modified := strings.Replace(fakeMiseScript, "  where)\n", "  where)\n    sleep 30 &\n    child=$!\n    printf '%s\\n' \"$child\" >\"$MISE_DATA_DIR/../grandchild.pid\"\n    wait \"$child\"\n", 1)
	if err := os.WriteFile(filepath.Join(w.binDir, "mise"), []byte(modified), 0o755); err != nil { //nolint:gosec // fixture helper must be executable
		t.Fatal(err)
	}
	c := w.converger()
	c.Params = ConvergeParams{DeadlineSeconds: 1, GraceSeconds: 1, MinFreeKiB: 1}
	req := newRequest(t, w, coreTool("node", "22.11.0"))
	started := time.Now()
	_, err := c.Converge(t.Context(), req)
	if got := ReasonOf(err); got != ReasonTimeout {
		t.Fatalf("post-install validation exceeding deadline: reason=%q err=%v, want %q", got, err, ReasonTimeout)
	}
	if _, err := os.Stat(w.receiptPath(req.Identities[0])); !os.IsNotExist(err) {
		t.Fatalf("receipt exists after whole-transaction deadline: %v", err)
	}
	if elapsed := time.Since(started); elapsed > 6*time.Second {
		t.Fatalf("blocked lookup took %s, want at most 6s", elapsed)
	}
	assertGrandchildTerminated(t, w)
	assertColdLockReleased(t, w, 0)
}

func TestReviewTransactionTimeoutIncludesClientReceiptResponse(t *testing.T) {
	w := newFakeWorker(t)
	req := newRequest(t, w, coreTool("node", "22.11.0"))
	id := req.Identities[0]
	argv, err := ConvergeArgv(w.layout, id, ConvergeParams{DeadlineSeconds: 1, GraceSeconds: 1, MinFreeKiB: 1}, false)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := MiseConfig(id)
	if err != nil {
		t.Fatal(err)
	}
	input, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := input.Close(); err != nil {
			t.Errorf("close fixture input: %v", err)
		}
		if err := writer.Close(); err != nil {
			t.Errorf("close fixture writer: %v", err)
		}
	})
	// Keep the client channel open after configuration without supplying a receipt.
	// EOF would be read as a lost client rather than exercise the bounded handshake wait.
	if _, err := writer.WriteString(base64.StdEncoding.EncodeToString(cfg) + "\n"); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	started := time.Now()
	code, err := w.transport().Run(t.Context(), Op{Name: "converge", Argv: argv, Stdin: input, Stdout: &output})
	if err != nil || code != statusTimeout {
		t.Fatalf("blocked receipt response: code=%d err=%v output=%q, want code %d", code, err, output.String(), statusTimeout)
	}
	if !strings.Contains(output.String(), markerReady) || !strings.Contains(output.String(), markerStatus+"timeout") {
		t.Fatalf("blocked receipt response output=%q, want ready then timeout", output.String())
	}
	if elapsed := time.Since(started); elapsed > 6*time.Second {
		t.Fatalf("blocked receipt response took %s, want at most 6s", elapsed)
	}
	if _, err := os.Stat(w.receiptPath(id)); !os.IsNotExist(err) {
		t.Fatalf("receipt exists after response timeout: %v", err)
	}
	assertColdLockReleased(t, w, 0)
}

func TestReviewTransactionTimeoutIncludesPublication(t *testing.T) {
	w := newFakeWorker(t)
	// Pause only the atomic receipt rename; moving the inactive tool tree proceeds.
	script := `#!/bin/sh
for target do :; done
case "$target" in
  *.json)
    sleep 30 &
    child=$!
    printf '%s\n' "$child" >"$(dirname "$MISE_CONFIG_FILE")/grandchild.pid"
    wait "$child"
    ;;
esac
exec /usr/bin/mv "$@"
`
	if err := os.WriteFile(filepath.Join(w.binDir, "mv"), []byte(script), 0o755); err != nil { //nolint:gosec // private executable fixture
		t.Fatal(err)
	}
	c := w.converger()
	c.Params = ConvergeParams{DeadlineSeconds: 1, GraceSeconds: 1, MinFreeKiB: 1}
	req := newRequest(t, w, coreTool("node", "22.11.0"))
	started := time.Now()
	_, err := c.Converge(t.Context(), req)
	if got := ReasonOf(err); got != ReasonTimeout {
		t.Fatalf("blocked receipt publication: reason=%q err=%v, want %q", got, err, ReasonTimeout)
	}
	if elapsed := time.Since(started); elapsed > 6*time.Second {
		t.Fatalf("blocked publication took %s, want at most 6s", elapsed)
	}
	if _, err := os.Stat(w.receiptPath(req.Identities[0])); !os.IsNotExist(err) {
		t.Fatalf("receipt exists after publication timeout: %v", err)
	}
	if _, err := os.Stat(filepath.Join(w.layout.Receipts, "."+req.Identities[0].Digest()+".tmp")); !os.IsNotExist(err) {
		t.Fatalf("temporary receipt exists after publication timeout: %v", err)
	}
	assertGrandchildTerminated(t, w)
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
	req := newRequest(t, w, coreTool("node", "22.11.0"), coreTool("python", "3.13.0"))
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
	if len(found) != 1 || rejected[req.Identities[0].Digest()] == "" {
		t.Fatalf("Warm after missing bin: found=%d rejected=%v, want one healthy and one rejected identity", len(found), rejected)
	}
	id := req.Identities[0]
	raw, err := os.ReadFile(w.receiptPath(id))
	if err != nil {
		t.Fatal(err)
	}
	// Escaped JSON field names have the same decoded meaning as Encode's spelling.
	// The remote path check must use that typed meaning rather than search JSON text.
	raw = []byte(strings.Replace(string(raw), `"has_bin":true`, `"has_\u0062in" : true`, 1))
	if err := os.WriteFile(w.receiptPath(id), raw, 0o600); err != nil { //nolint:gosec // fixture receipt path is derived from its validated identity digest
		t.Fatal(err)
	}
	receipt, err := DecodeReceipt(raw)
	if err != nil {
		t.Fatal(err)
	}
	if !receipt.HasBin {
		t.Fatal("escaped has_bin field decoded false, want true")
	}
	found, rejected, err = c.Warm(t.Context(), req)
	if err != nil || len(found) != 1 || rejected[id.Digest()] != ReasonInstallFailed {
		t.Fatalf("Warm with escaped has_bin and missing bin: found=%d rejected=%v err=%v, want one healthy and one rejected identity", len(found), rejected, err)
	}
	// A binless identity uses the contribution directory itself for activation.
	receipt.HasBin = false
	raw, err = receipt.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(w.receiptPath(id), raw, 0o600); err != nil { //nolint:gosec // fixture receipt path is derived from its validated identity digest
		t.Fatal(err)
	}
	found, rejected, err = c.Warm(t.Context(), req)
	if err != nil || len(found) != 2 || len(rejected) != 0 {
		t.Fatalf("Warm with valid binless receipt: found=%d rejected=%v err=%v, want two valid identities", len(found), rejected, err)
	}
}
