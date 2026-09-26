package remote

import (
	"context"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"
)

// A line over the protocol limit must abort the transport. Leaving the writer
// alive after the only reader stopped makes holder acquisition wait forever.
func TestOversizedSessionLineTerminatesProtocol(t *testing.T) {
	requireShell(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s, err := testClient(shRunner{}).StartSession(ctx, Command{
		Argv:   []string{"sh", "-c", fmt.Sprintf("head -c %d /dev/zero; read ignored", 2*maxSessionLine)},
		Stderr: io.Discard,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Cancel()
	select {
	case <-s.drained:
	case <-time.After(5 * time.Second):
		t.Fatal("scanner never reached its line limit")
	}
	// Reaping follows internal/exec's two-second TERM grace. Allow scheduling
	// headroom while still bounding a transport abandoned by its only reader.
	select {
	case <-s.finished:
		if result := s.Wait(); result.Err == nil || !strings.Contains(result.Err.Error(), "token too long") {
			t.Errorf("oversized session result = %+v, want protocol failure", result)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("scanner stopped at oversized line but session stayed live with no stdout reader")
	}
}
