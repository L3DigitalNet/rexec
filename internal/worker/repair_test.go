package worker

// These tests use the shared shell/mise fixture to exercise real worker locking
// and snapshot comparison; they require the baseline tools newFakeWorker checks.

import (
	"context"
	"os"
	"testing"
)

// repairRaceTransport stages a receipt disappearing before the locked snapshot
// comparison. The real transaction must reject that stale repair authority.
type repairRaceTransport struct {
	inner  Transport
	before func()
}

func (r *repairRaceTransport) Run(ctx context.Context, op Op) (int, error) {
	if op.Name == "converge" && r.before != nil {
		before := r.before
		r.before = nil
		before()
	}
	return r.inner.Run(ctx, op)
}

func TestRepairExistingToolsNeverInstallsAbsentIdentities(t *testing.T) {
	for _, disappears := range []bool{false, true} {
		t.Run(map[bool]string{false: "missing_sibling", true: "stale_receipt_disappears"}[disappears], func(t *testing.T) {
			w := newFakeWorker(t)
			c := w.converger()
			prime := newRequest(t, w, coreTool("node", "22.11.0"))
			id := prime.Identities[0]
			if _, err := c.Converge(t.Context(), prime); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(w.receiptPath(id), []byte("not-json"), 0o600); err != nil {
				t.Fatal(err)
			}
			req := newRequest(t, w, coreTool("node", "22.11.0"), coreTool("go", "1.26.5"))
			if disappears {
				c.Transport = &repairRaceTransport{inner: c.Transport, before: func() {
					if err := os.Remove(w.receiptPath(id)); err != nil {
						t.Fatal(err)
					}
				}}
			}
			before := w.installCount(t)
			if _, err := c.Repair(t.Context(), req); err != nil {
				t.Fatalf("Repair(disappears=%t) = %v, want nil", disappears, err)
			}
			want := 1
			if disappears {
				want = 0
			}
			if got := w.installCount(t) - before; got != want {
				t.Errorf("Repair(disappears=%t) installs = %d, want %d", disappears, got, want)
			}
			found, _, err := c.Warm(t.Context(), req)
			if err != nil {
				t.Fatal(err)
			}
			if got := len(found); got != want {
				t.Errorf("Warm(disappears=%t) identities = %d, want %d", disappears, got, want)
			}
		})
	}
}
