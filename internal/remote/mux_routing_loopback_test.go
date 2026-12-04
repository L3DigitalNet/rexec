//go:build loopback && linux

// PV-T4-001's real-OpenSSH case: a Client bound to a real multiplexing master
// routes its sessions over that master's one connection. It asserts on what
// the loopback sshd observed, not on argv, so it proves the FR-040 options and
// the D-001 guard actually attach to the master rather than merely appear.
//
// Requirements: the `loopback` build tag and internal/sshtest's (an OpenSSH
// server binary, ssh and ssh-keygen on PATH, Linux); the harness skips with
// its reason only when no server binary exists.

package remote

import (
	"os"
	"strings"
	"testing"

	"github.com/L3DigitalNet/rexec/internal/config"
	"github.com/L3DigitalNet/rexec/internal/sshtest"
)

func TestMuxLoopbackTwoSessionsShareOneConnection(t *testing.T) {
	srv := sshtest.Start(t)
	// rexec passes no -F; the shim supplies the harness configuration so the
	// client never reads the developer's own ~/.ssh/config.
	t.Setenv("PATH", srv.ShimDir(t)+string(os.PathListSeparator)+os.Getenv("PATH"))

	// The control directory must sit directly under /tmp: t.TempDir() follows
	// $TMPDIR, which on the remote worker alone exceeds the 90-byte budget.
	dir, err := CreateControlDir(testControlOptions("", sshtest.ShortDir(t)))
	if err != nil {
		t.Fatalf("CreateControlDir() = %v", err)
	}
	c := &Client{Host: srv.Alias, SSH: config.SSHConfig{BatchMode: true, ConnectTimeoutSeconds: 10}}
	m, err := c.StartMaster(dir)
	if err != nil {
		t.Fatalf("StartMaster() = %v", err)
	}
	c.Mux = NewMuxBinding(dir, m)
	t.Cleanup(func() {
		for _, d := range c.Mux.Teardown() {
			t.Errorf("teardown: %s", d)
		}
	})
	if err := m.WaitReady(t.Context()); err != nil {
		t.Fatalf("WaitReady() = %v", err)
	}
	before := srv.Connections(t)

	var out strings.Builder
	if code, err := c.Run(t.Context(), Command{Argv: []string{"echo", "one"}, Stdout: &out}); err != nil || code != 0 {
		t.Fatalf("first session Run() = %d, %v", code, err)
	}
	s, err := c.StartSession(t.Context(), Command{Argv: []string{"echo", "two"}})
	if err != nil {
		t.Fatalf("second session StartSession() = %v", err)
	}
	line, lineErr := s.NextLine(t.Context())
	if res := s.Wait(); res.Err != nil || res.Code != 0 {
		t.Fatalf("second session = %+v", res)
	}
	if lineErr != nil || line != "two" || strings.TrimSpace(out.String()) != "one" {
		t.Fatalf("session output = %q / %q (%v), want one / two", out.String(), line, lineErr)
	}

	// Both sessions exited successfully, so sshd has logged any connection
	// they opened (sshtest.Connections): zero new connections means both rode
	// the master, and the master's own is the invocation's only one.
	if got := srv.Connections(t) - before; got != 0 {
		t.Errorf("new server connections for two bound sessions = %d, want 0", got)
	}
	if got := srv.Connections(t); got != 1 {
		t.Errorf("server connections in total = %d, want 1 (the master's)", got)
	}
	if res, exited := c.Mux.Master().Exit(); exited {
		t.Errorf("master exited during the sessions: %+v; stderr: %s", res, c.Mux.Master().Stderr())
	}
}
