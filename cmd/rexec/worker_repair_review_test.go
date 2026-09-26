// These caller-level repair tests use private stores and the run lifecycle
// harness. A POSIX shell is required to execute its fixture commands and fake
// SSH/rsync scripts; no configured worker or tool download participates.
package main

import (
	"context"
	"encoding/base64"
	"os"
	"strings"
	"testing"

	"github.com/L3DigitalNet/rexec/internal/remote"
	"github.com/L3DigitalNet/rexec/internal/worker"
)

// reviewRepairTransport extends the in-memory lifecycle fixture with replacement
// of an existing tree. Production's lock and snapshot checks remain covered by
// worker's shell fixtures; this seam proves the ordinary run requests repair.
type reviewRepairTransport struct {
	worker       *fakeWorker
	replacements int
}

func (r *reviewRepairTransport) Run(ctx context.Context, op worker.Op) (int, error) {
	if op.Name == "converge" && op.Argv[13] == "1" {
		digest, snapshot := op.Argv[9], op.Argv[16]
		r.worker.mu.Lock()
		current := r.worker.receipts[digest]
		r.worker.mu.Unlock()
		if snapshot != current {
			r.worker.t.Fatalf("repair snapshot=%q, want current rejected receipt %q", snapshot, current)
		}
		root, err := r.worker.layout.ToolPath(digest)
		if err != nil {
			r.worker.t.Fatal(err)
		}
		if err := os.RemoveAll(root); err != nil {
			r.worker.t.Fatal(err)
		}
		r.replacements++
	}
	return r.worker.Run(ctx, op)
}

func TestReviewOrdinaryRunRepairsRejectedExistingReceipt(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "\n[tools]\ngo = \"1.26.5\"\nnode = \"22.11.0\"\n")
	w := installFakeWorker(t)
	transport := &reviewRepairTransport{worker: w}
	newWorkerTransport = func(*remote.Client) worker.Transport { return transport }
	if code := run([]string{"--", "sh", "-c", "echo initial-command"}); code != 0 {
		t.Fatalf("initial run code=%d, want 0", code)
	}
	before := w.coldInstalls()
	w.mu.Lock()
	preserved := make(map[string]string, len(w.receipts))
	var damaged string
	for digest, payload := range w.receipts {
		preserved[digest] = payload
		if damaged == "" {
			damaged = digest
		}
	}
	w.mu.Unlock()
	if len(preserved) != 2 {
		t.Fatalf("published identities=%d, want 2", len(preserved))
	}
	raw, err := base64.StdEncoding.DecodeString(preserved[damaged])
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := worker.DecodeReceipt(raw)
	if err != nil {
		t.Fatal(err)
	}
	receipt.IdentityDigest = strings.Repeat("0", 64)
	raw, err = receipt.Encode()
	if err != nil {
		t.Fatal(err)
	}
	w.mu.Lock()
	w.receipts[damaged] = base64.StdEncoding.EncodeToString(raw)
	w.mu.Unlock()
	if code := run([]string{"--", "sh", "-c", "echo repaired-command"}); code != 0 {
		t.Fatalf("ordinary run with rejected receipt code=%d, want repaired command success", code)
	}
	if got := w.coldInstalls() - before; got != 1 || transport.replacements != 1 {
		t.Fatalf("repair cold installs=%d replacements=%d, want one of each", got, transport.replacements)
	}
	stdout, _ := p.output()
	if !strings.Contains(stdout, "repaired-command") {
		t.Fatalf("ordinary run output=%q, want repaired command execution", stdout)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for digest, payload := range preserved {
		if digest != damaged && w.receipts[digest] != payload {
			t.Errorf("unrelated receipt %s changed during repair", digest)
		}
	}
}
