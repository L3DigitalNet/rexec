package worker

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/L3DigitalNet/rexec/internal/config"
)

// An interruption between the installed tree landing in the store and the
// receipt rename must leave no active identity. The fault is injected by making
// the receipt directory unwritable for the duration of one transaction, which
// stops publication at exactly that boundary deterministically — a signal race
// would sometimes land on either side of it and prove nothing.
func TestInterruptedPublishLeavesNoActiveIdentity(t *testing.T) {
	w := newFakeWorker(t)
	c := w.converger()
	req := newRequest(t, w, coreTool("node", "22.11.0"))
	id := req.Identities[0]

	if err := os.Chmod(w.layout.Receipts, 0o500); err != nil { //nolint:gosec // the fault under test is an unwritable directory
		t.Fatalf("seal receipts directory: %v", err)
	}
	_, err := c.Converge(t.Context(), req)
	if err == nil {
		t.Fatal("interrupted publication reported success")
	}
	if got := ReasonOf(err); got != ReasonInstallFailed {
		t.Fatalf("reason = %q (err=%v)", got, err)
	}
	if _, statErr := os.Stat(w.receiptPath(id)); !os.IsNotExist(statErr) {
		t.Fatalf("a receipt survived the interruption: %v", statErr)
	}
	staged, _ := filepath.Glob(filepath.Join(w.layout.Receipts, ".*"))
	for _, path := range staged {
		if strings.HasSuffix(path, ".tmp") {
			t.Fatalf("staged receipt %q remained visible", path)
		}
	}
	// The moved tree is reclaimable residue, and it is inert: activation
	// resolves receipts, never directories.
	warm, _, warmErr := c.Warm(t.Context(), req)
	if warmErr != nil {
		t.Fatalf("warm after interruption: %v", warmErr)
	}
	if len(warm) != 0 {
		t.Fatal("residue was treated as an active identity")
	}

	if err := os.Chmod(w.layout.Receipts, 0o755); err != nil { //nolint:gosec // restores the directory the worker owns
		t.Fatalf("restore receipts directory: %v", err)
	}
	result, err := c.Converge(t.Context(), req)
	if err != nil {
		t.Fatalf("retry after interruption: %v", err)
	}
	if !result.Succeeded() {
		t.Fatalf("retry did not converge: %+v", result.Entries)
	}
	raw, err := os.ReadFile(w.receiptPath(id))
	if err != nil {
		t.Fatalf("read receipt: %v", err)
	}
	receipt, err := DecodeReceipt(raw)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if err := receipt.Validate(id); err != nil {
		t.Fatalf("republished receipt is invalid: %v", err)
	}
}

// A Git transaction owns the final tree only after lock acquisition and its
// own replacement. Failure before that point must preserve published bytes.
func TestGitPrelockFailuresPreservePublishedTree(t *testing.T) {
	for _, mode := range []string{"bad input", "lock unavailable"} {
		t.Run(mode, func(t *testing.T) {
			w := newFakeWorker(t)
			id := IdentityFor(config.Tool{Backend: config.BackendPipx, Name: "git+https://example.invalid/tools/example-cli.git", Version: strings.Repeat("a", 40), Mechanism: config.MechanismGitCommit, Package: "example-cli", PackageVersion: "5.29.0", Executable: "example-cli"}, "linux-x86_64")
			id.PythonDigest = strings.Repeat("b", 64)
			id.UVDigest = strings.Repeat("c", 64)
			root, err := w.layout.ToolPath(id.Digest())
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(root, 0o700); err != nil {
				t.Fatal(err)
			}
			sentinel := filepath.Join(root, "keep")
			if err := os.WriteFile(sentinel, []byte("published"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(w.layout.Receipts, 0o700); err != nil {
				t.Fatal(err)
			}
			receipt := filepath.Join(w.layout.Receipts, id.Digest()+".json")
			if err := os.WriteFile(receipt, []byte("keep"), 0o600); err != nil {
				t.Fatal(err)
			}
			layout := w.layout
			input := "\n"
			if mode == "lock unavailable" {
				layout.LockPath = w.root // Opening a directory as the lock file fails before ownership.
				cfg, err := MiseConfig(id)
				if err != nil {
					t.Fatal(err)
				}
				input = base64.StdEncoding.EncodeToString(cfg) + "\n"
			}
			argv, err := ConvergeArgv(layout, id, DefaultConvergeParams(), true, "a2VlcA==")
			if err != nil {
				t.Fatal(err)
			}
			var stdout strings.Builder
			code, err := w.transport().Run(t.Context(), Op{Name: "converge", Argv: argv, Stdin: strings.NewReader(input), Stdout: &stdout, Stderr: io.Discard})
			if err != nil {
				t.Fatal(err)
			}
			if code == 0 {
				t.Fatalf("%s unexpectedly succeeded: %s", mode, stdout.String())
			}
			got, err := os.ReadFile(sentinel) //nolint:gosec // fixture path is beneath the private fake-worker root
			if err != nil || string(got) != "published" {
				t.Fatalf("%s changed published tree: %q, %v", mode, got, err)
			}
			got, err = os.ReadFile(receipt) //nolint:gosec // fixture path is beneath the private fake-worker root
			if err != nil || string(got) != "keep" {
				t.Fatalf("%s changed receipt: %q, %v", mode, got, err)
			}
		})
	}
}

// The rejected snapshot is checked after flock. A caller that waited while
// another caller repaired the same identity may not replace the newer tree.
func TestGitForcedRepairDoesNotDeleteConcurrentPublication(t *testing.T) {
	w := newFakeWorker(t)
	id := IdentityFor(config.Tool{Backend: config.BackendPipx, Name: "git+https://example.invalid/tools/example-cli.git", Version: strings.Repeat("a", 40), Mechanism: config.MechanismGitCommit, Package: "example-cli", PackageVersion: "5.29.0", Executable: "example-cli"}, "linux-x86_64")
	id.PythonDigest = strings.Repeat("b", 64)
	id.UVDigest = strings.Repeat("c", 64)
	root, err := w.layout.ToolPath(id.Digest())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(root, "published")
	if err := os.WriteFile(sentinel, []byte("new tree"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(w.layout.Receipts, 0o700); err != nil {
		t.Fatal(err)
	}
	old := []byte("old rejected receipt")
	newReceipt := []byte("new published receipt")
	recpath := filepath.Join(w.layout.Receipts, id.Digest()+".json")
	if err := os.WriteFile(recpath, old, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(w.layout.LockPath), 0o700); err != nil {
		t.Fatal(err)
	}
	lock, err := os.OpenFile(w.layout.LockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := lock.Close(); err != nil {
			t.Errorf("close worker lock: %v", err)
		}
	}()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_UN); err != nil {
			t.Errorf("release worker lock: %v", err)
		}
	}()
	argv, err := ConvergeArgv(w.layout, id, DefaultConvergeParams(), true, base64.StdEncoding.EncodeToString(old))
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := MiseConfig(id)
	if err != nil {
		t.Fatal(err)
	}
	var stdout strings.Builder
	transport := w.transport()
	type outcome struct {
		code int
		err  error
	}
	// The request stream stays open while the caller waits for the lock, as the
	// real client's does: end-of-input in the queue is an abandoned transaction,
	// which leaves the queue instead of reaching the comparison under test.
	input, request, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = input.Close()
		_ = request.Close()
	})
	if _, err := request.WriteString(base64.StdEncoding.EncodeToString(cfg) + "\n"); err != nil {
		t.Fatal(err)
	}
	done := make(chan outcome, 1)
	go func() {
		code, runErr := transport.Run(t.Context(), Op{Name: "converge", Argv: argv, Stdin: input, Stdout: &stdout, Stderr: io.Discard})
		done <- outcome{code, runErr}
	}()
	deadline := time.After(5 * time.Second)
	for transport.lastPGID() == 0 {
		select {
		case result := <-done:
			t.Fatalf("forced caller exited before starting: (%d,%v)", result.code, result.err)
		case <-deadline:
			t.Fatal("forced caller did not start")
		case <-time.After(10 * time.Millisecond):
		}
	}
	// The held flock guarantees the forced transaction cannot pass the CAS
	// while this test publishes newer bytes, regardless of scheduler order.
	if err := os.WriteFile(recpath, newReceipt, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	select {
	case result := <-done:
		if result.err != nil || result.code != statusStale {
			t.Fatalf("forced caller = (%d,%v), want stale; output=%q", result.code, result.err, stdout.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("forced caller did not finish after lock release")
	}
	got, err := os.ReadFile(recpath) //nolint:gosec // fixture path is beneath the private fake-worker root
	if err != nil || string(got) != string(newReceipt) {
		t.Fatalf("new receipt changed: %q, %v", got, err)
	}
	got, err = os.ReadFile(sentinel) //nolint:gosec // fixture path is beneath the private fake-worker root
	if err != nil || string(got) != "new tree" {
		t.Fatalf("new tree changed: %q, %v", got, err)
	}
}

// A receipt edited on the worker must not activate; the identity reconverges
// instead.
func TestTamperedReceiptForcesReconvergence(t *testing.T) {
	w := newFakeWorker(t)
	c := w.converger()
	req := newRequest(t, w, coreTool("node", "22.11.0"))
	id := req.Identities[0]
	if _, err := c.Converge(t.Context(), req); err != nil {
		t.Fatalf("prime: %v", err)
	}

	raw, err := os.ReadFile(w.receiptPath(id))
	if err != nil {
		t.Fatalf("read receipt: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	identity, _ := doc["identity"].(map[string]any)
	identity["version"] = "99.0.0"
	tampered, _ := json.Marshal(doc)
	if err := os.WriteFile(w.receiptPath(id), tampered, 0o600); err != nil {
		t.Fatalf("write tampered receipt: %v", err)
	}

	_, rejected, err := c.Warm(t.Context(), req)
	if err != nil {
		t.Fatalf("warm: %v", err)
	}
	if got := rejected[id.Digest()]; got != ReasonReceiptTampered {
		t.Fatalf("rejection reason = %q", got)
	}

	countBefore := w.installCount(t)
	result, err := c.Converge(t.Context(), req)
	if err != nil {
		t.Fatalf("reconverge: %v", err)
	}
	if result.Entries[0].Status != StatusInstalled {
		t.Fatalf("tampered receipt was reused: %+v", result.Entries[0])
	}
	if w.installCount(t) != countBefore+1 {
		t.Fatal("reconvergence did not reinstall")
	}
}

func TestMissingBrokenOrEscapedContributionForcesReconvergence(t *testing.T) {
	for _, damage := range []string{"missing", "broken", "escaped"} {
		t.Run(damage, func(t *testing.T) {
			w := newFakeWorker(t)
			c := w.converger()
			req := newRequest(t, w, coreTool("node", "22.11.0"))
			id := req.Identities[0]
			if _, err := c.Converge(t.Context(), req); err != nil {
				t.Fatalf("Converge() prime error = %v, want nil", err)
			}

			contribution := filepath.Join(w.toolPath(id), contributionRelPath)
			switch damage {
			case "missing":
				if err := os.Remove(contribution); err != nil {
					t.Fatalf("Remove(%q) error = %v, want nil", contribution, err)
				}
			case "broken":
				resolved, err := filepath.EvalSymlinks(contribution)
				if err != nil {
					t.Fatalf("EvalSymlinks(%q) error = %v, want nil", contribution, err)
				}
				if err := os.RemoveAll(resolved); err != nil {
					t.Fatalf("RemoveAll(%q) error = %v, want nil", resolved, err)
				}
			case "escaped":
				if err := os.Remove(contribution); err != nil {
					t.Fatalf("Remove(%q) error = %v, want nil", contribution, err)
				}
				if err := os.Symlink(w.root, contribution); err != nil {
					t.Fatalf("Symlink(%q, %q) error = %v, want nil", w.root, contribution, err)
				}
			}

			found, rejected, err := c.Warm(t.Context(), req)
			if err != nil {
				t.Fatalf("Warm() error = %v, want nil", err)
			}
			if len(found) != 0 || rejected[id.Digest()] != ReasonInstallFailed {
				t.Fatalf("Warm() found = %v, rejected = %v, want no warm receipt and %q", found, rejected, ReasonInstallFailed)
			}

			countBefore := w.installCount(t)
			result, err := c.Converge(t.Context(), req)
			if err != nil {
				t.Fatalf("Converge() repair error = %v, want nil", err)
			}
			if result.Entries[0].Status != StatusInstalled || w.installCount(t) != countBefore+1 {
				t.Fatalf("Converge() repair entry = %+v, install count = %d, want installed and %d", result.Entries[0], w.installCount(t), countBefore+1)
			}
			if _, err := c.Activate(req, result); err != nil {
				t.Fatalf("Activate() after repair error = %v, want nil", err)
			}
		})
	}
}

// Receipts written under a prior store schema are never reinterpreted: the
// target client installs into its own root and leaves the prior one alone.
func TestPriorSchemaReceiptsAreNeverReused(t *testing.T) {
	w := newFakeWorker(t)
	c := w.converger()
	req := newRequest(t, w, coreTool("node", "22.11.0"))
	id := req.Identities[0]

	prior := publishedReceipt(id)
	prior.Identity.StoreSchema = "store-v0"
	prior.IdentityDigest = prior.Identity.Digest()
	raw, err := prior.Encode()
	if err != nil {
		t.Fatalf("encode prior receipt: %v", err)
	}
	if err := os.WriteFile(w.receiptPath(id), raw, 0o600); err != nil {
		t.Fatalf("stage prior receipt: %v", err)
	}
	priorBytes, err := os.ReadFile(w.receiptPath(id))
	if err != nil {
		t.Fatalf("read staged receipt: %v", err)
	}

	found, rejected, err := c.Warm(t.Context(), req)
	if err != nil {
		t.Fatalf("warm: %v", err)
	}
	if len(found) != 0 {
		t.Fatal("a prior-schema receipt was accepted")
	}
	if got := rejected[id.Digest()]; got != ReasonStoreSchemaMismatch && got != ReasonReceiptMismatch {
		t.Fatalf("rejection reason = %q", got)
	}
	after, err := os.ReadFile(w.receiptPath(id))
	if err != nil || string(after) != string(priorBytes) {
		t.Fatal("the prior-schema receipt was not left byte-identical")
	}
}

func TestWarmRejectsUnrequestedAndMalformedResponses(t *testing.T) {
	w := newFakeWorker(t)
	req := newRequest(t, w, coreTool("node", "22.11.0"))

	cases := map[string]struct {
		out    string
		code   int
		reason Reason
	}{
		"unrequested digest": {
			out:    markerReceipt + strings.Repeat("0", 64) + " " + base64.StdEncoding.EncodeToString([]byte("{}")) + "\n",
			reason: ReasonProtocolMalformed,
		},
		"non-zero exit": {
			out:    "",
			code:   4,
			reason: ReasonProtocolMalformed,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			c := &Converger{
				Transport: &scriptedTransport{warmOut: tc.out, warmCode: tc.code},
				Layout:    w.layout,
				Params:    testParams(),
			}
			_, _, err := c.Warm(t.Context(), req)
			if got := ReasonOf(err); got != tc.reason {
				t.Fatalf("reason = %q (err=%v)", got, err)
			}
		})
	}

	// A well-formed but undecodable receipt is a rejection, not a hard failure:
	// the identity simply reconverges.
	c := &Converger{
		Transport: &scriptedTransport{warmOut: markerReceipt + req.Identities[0].Digest() + " not-base64!\n"},
		Layout:    w.layout,
		Params:    testParams(),
	}
	found, rejected, err := c.Warm(t.Context(), req)
	if err != nil {
		t.Fatalf("warm: %v", err)
	}
	if len(found) != 0 || rejected[req.Identities[0].Digest()] != ReasonReceiptMalformed {
		t.Fatalf("found=%v rejected=%v", found, rejected)
	}
}

func TestCancellationIsClassifiedBeforePublication(t *testing.T) {
	w := newFakeWorker(t)
	w.configureMise(map[string]string{"FAKE_SLEEP": "30"})
	c := &Converger{Transport: w.transport(), Layout: w.layout, Params: ConvergeParams{DeadlineSeconds: 60, GraceSeconds: 1, MinFreeKiB: 1}}
	req := newRequest(t, w, coreTool("node", "22.11.0"))

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := c.Converge(ctx, req)
		done <- err
	}()
	waitFor(t, 5*time.Second, func() bool {
		matches, _ := filepath.Glob(filepath.Join(w.layout.Temp, "*", "grandchild.pid"))
		return len(matches) > 0
	})
	cancel()

	select {
	case err := <-done:
		if got := ReasonOf(err); got != ReasonCancelled && got != ReasonTransportLost {
			t.Fatalf("reason = %q (err=%v)", got, err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("cancellation was not honored")
	}
	if _, err := os.Stat(w.receiptPath(req.Identities[0])); !os.IsNotExist(err) {
		t.Fatal("a receipt was published after cancellation")
	}
}

// Protocol failures must classify without leaking the transport's own message,
// which can embed a full command line.
func TestTransportFailuresAreClassifiedAndRedacted(t *testing.T) {
	secret := "ssh -o Secret=hunter2 worker sh -c ..." //nolint:gosec // fixture command text, not a credential
	c := &Converger{
		Transport: &scriptedTransport{convergeFn: func(Op) (int, error) {
			// A real transport error can embed the whole ssh command line; this
			// one does, so the assertion below proves the classification does not
			// forward it.
			return 0, fmt.Errorf("%s: %w", secret, io.ErrUnexpectedEOF)
		}},
		Layout: validLayout(),
		Params: testParams(),
	}
	w := newFakeWorker(t)
	req := newRequest(t, w, coreTool("node", "22.11.0"))
	_, err := c.Converge(t.Context(), req)
	if err == nil {
		t.Fatal("expected a classified failure")
	}
	if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "hunter2") {
		t.Fatalf("diagnostic leaked transport detail: %v", err)
	}
}
