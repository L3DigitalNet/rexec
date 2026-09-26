//go:build unix

package lock

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// A child process bounds a writerless FIFO read without leaving a blocked test
// goroutine behind. The test requires Unix FIFO support, matching this package.
func TestReviewHolderFIFOIsNonblocking(t *testing.T) {
	if path := os.Getenv("REVIEW_HOLDER_FIFO_CHILD"); path != "" {
		if _, held, err := ReadHolder(path); held || err != nil {
			t.Fatalf("ReadHolder(%q) = held %t, error %v, want free lock", path, held, err)
		}
		return
	}
	path := filepath.Join(t.TempDir(), "workspace.lock")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(path+holderSuffix, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestReviewHolderFIFOIsNonblocking$") // #nosec G204 G702 -- reexecutes this test binary with a fixed test selector.
	// Race-instrumented processes otherwise sleep for one second at exit,
	// which would consume the entire nonblocking-read deadline.
	cmd.Env = append(os.Environ(), "REVIEW_HOLDER_FIFO_CHILD="+path, "GORACE=atexit_sleep_ms=0")
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("ReadHolder blocked on a writerless FIFO: %v", ctx.Err())
	}
	if err != nil {
		t.Fatalf("ReadHolder child failed: %v: %s", err, out)
	}
}
