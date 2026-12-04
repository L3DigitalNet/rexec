//go:build loopback && linux

// These tests prove, against the real system OpenSSH client and a loopback
// sshd, the A-007 behaviors that FR-039, FR-040, and plan decision D-001
// build on (PV-T1-001). They assert on what the server observed — its
// connection log — and on the client's exit status and socket files, never
// on rexec code: no rexec transport exists yet, and a refuted behavior here
// reopens spec A-007 and D-022 rather than being adapted around.
package sshtest_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/L3DigitalNet/rexec/internal/sshtest"
)

// sunPathMax is Linux's AF_UNIX sun_path size including the terminating NUL,
// and bindSuffix is OpenSSH's temporary-bind suffix: "." plus 16 random
// characters appended to ControlPath (mux.c muxserver_listen). FR-039's
// 90-byte budget is exactly sunPathMax - 1 - bindSuffix.
const (
	sunPathMax = 108
	bindSuffix = 17
	pathBudget = 90
)

// controlPathOfLength returns a not-yet-existing socket path "<dir>/s" of
// exactly n bytes inside a fresh parent directory. The parent sits under a
// short /tmp base because the test runner's temporary directory (rexec's
// worker sets a long TMPDIR) could alone exceed the budget under test.
func controlPathOfLength(t *testing.T, n int, fill string) string {
	t.Helper()
	base := sshtest.ShortDir(t)
	padLen := n - len(base) - len("/") - len("/s")
	if padLen < 1 {
		t.Fatalf("controlPathOfLength(%d): base %q (%d bytes) leaves no room", n, base, len(base))
	}
	dir := filepath.Join(base, strings.Repeat(fill, padLen))
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := dir + "/s"
	if len(path) != n {
		t.Fatalf("controlPathOfLength(%d) built %q of %d bytes", n, path, len(path))
	}
	return path
}

func assertNoEntry(t *testing.T, what, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Errorf("%s %q: Lstat error = %v, want not-exist", what, path, err)
	}
}

// TestControlPathBindBoundary proves A-007's bind-suffix claim: a 90-byte
// ControlPath binds, and a 91-byte one fails at the temporary bind name, whose
// reported length is the ControlPath plus the 17-byte suffix.
func TestControlPathBindBoundary(t *testing.T) {
	srv := sshtest.Start(t)

	t.Run("90 binds", func(t *testing.T) {
		path := controlPathOfLength(t, pathBudget, "a")
		master := srv.StartSSH(t, srv.ConfigPath,
			"-o", "ControlMaster=yes", "-o", "ControlPath="+path, "-o", "ControlPersist=no", "-N", srv.Alias)
		srv.WaitMasterReady(t, master, srv.ConfigPath, path)
		info, err := os.Lstat(path)
		if err != nil {
			t.Fatalf("Lstat(%q) after master ready: %v", path, err)
		}
		if info.Mode().Type() != os.ModeSocket {
			t.Errorf("Lstat(%q).Mode() = %v, want a socket", path, info.Mode())
		}
		t.Logf("ControlPath of %d bytes bound: %s", len(path), path)
		exit := srv.Run(t, srv.ConfigPath, "-o", "ControlPath="+path, "-O", "exit", srv.Alias)
		if exit.ExitCode != 0 {
			t.Errorf("ssh -O exit = %d (stderr %q), want 0", exit.ExitCode, exit.Stderr)
		}
		res := master.Wait(t, 10*time.Second)
		t.Logf("master exit status %d after -O exit", res.ExitCode)
		assertNoEntry(t, "control socket after master exit", path)
	})

	t.Run("91 fails at bind", func(t *testing.T) {
		path := controlPathOfLength(t, pathBudget+1, "b")
		res := srv.Run(t, srv.ConfigPath,
			"-o", "ControlMaster=yes", "-o", "ControlPath="+path, "-o", "ControlPersist=no", "-N", srv.Alias)
		if res.ExitCode != 255 {
			t.Errorf("master with %d-byte ControlPath exit = %d, want 255; stderr %q", len(path), res.ExitCode, res.Stderr)
		}
		bindName, ok := quotedTooLongPath(res.Stderr)
		if !ok {
			t.Fatalf("master stderr = %q, want a 'too long for Unix domain socket' bind failure", res.Stderr)
		}
		if !strings.HasPrefix(bindName, path+".") {
			t.Errorf("failing bind name = %q, want the temporary name %q.<suffix>", bindName, path)
		}
		if got, want := len(bindName), len(path)+bindSuffix; got != want {
			t.Errorf("failing bind name length = %d, want %d (ControlPath %d + suffix %d)", got, want, len(path), bindSuffix)
		}
		if len(bindName)+1 <= sunPathMax {
			t.Errorf("failing bind name of %d bytes plus NUL fits sun_path %d; the failure is not the length limit", len(bindName), sunPathMax)
		}
		t.Logf("ControlPath of %d bytes: exit %d, bind name %d bytes", len(path), res.ExitCode, len(bindName))
		assertNoEntry(t, "control socket after failed bind", path)
	})
}

// quotedTooLongPath extracts the path from OpenSSH's unix_listener error
// `path "<p>" too long for Unix domain socket`.
func quotedTooLongPath(stderr string) (string, bool) {
	for line := range strings.SplitSeq(stderr, "\n") {
		if !strings.Contains(line, "too long for Unix domain socket") {
			continue
		}
		start := strings.Index(line, `"`)
		end := strings.LastIndex(line, `"`)
		if start < 0 || end <= start {
			continue
		}
		return line[start+1 : end], true
	}
	return "", false
}

// TestAbsentSocketFallbackAndGuard proves both halves of the FR-040 fallback
// claim with an absent control socket: an unguarded ControlMaster=no client
// silently connects directly (the positive control that keeps the guard case
// from passing vacuously), and the D-001 guard ProxyCommand=false turns that
// fallback into exit 255 with no connection reaching the server.
func TestAbsentSocketFallbackAndGuard(t *testing.T) {
	srv := sshtest.Start(t)
	path := filepath.Join(sshtest.ShortDir(t), "s")
	mux := []string{"-o", "ControlMaster=no", "-o", "ControlPath=" + path}

	before := srv.Connections(t)
	unguarded := srv.Run(t, srv.ConfigPath, append(mux, srv.Alias, "echo", "direct")...)
	afterUnguarded := srv.Connections(t)
	if unguarded.ExitCode != 0 || !strings.Contains(unguarded.Stdout, "direct") {
		t.Errorf("unguarded client = exit %d stdout %q stderr %q, want exit 0 printing direct", unguarded.ExitCode, unguarded.Stdout, unguarded.Stderr)
	}
	if got, want := afterUnguarded-before, 1; got != want {
		t.Errorf("unguarded client opened %d server connections, want %d", got, want)
	}

	guarded := srv.Run(t, srv.ConfigPath, append(mux, "-o", "ProxyCommand=false", srv.Alias, "echo", "direct")...)
	if guarded.ExitCode != 255 {
		t.Errorf("guarded client exit = %d (stdout %q stderr %q), want 255", guarded.ExitCode, guarded.Stdout, guarded.Stderr)
	}
	if strings.Contains(guarded.Stdout, "direct") {
		t.Errorf("guarded client ran the command: stdout %q", guarded.Stdout)
	}

	// A barrier connection after the guarded attempt: sshd logs connections
	// in accept order, so once the barrier's line is present any connection
	// the guarded client had opened would already be counted. This replaces a
	// sleep-and-hope wait with an ordering proof.
	barrier := srv.Run(t, srv.ConfigPath, srv.Alias, "true")
	if barrier.ExitCode != 0 {
		t.Fatalf("barrier client exit = %d (stderr %q), want 0", barrier.ExitCode, barrier.Stderr)
	}
	afterBarrier := srv.Connections(t)
	if got, want := afterBarrier-afterUnguarded, 1; got != want {
		t.Errorf("guarded client plus barrier opened %d server connections, want %d (barrier only)", got, want)
	}
	t.Logf("connections: before %d, after unguarded %d, after guarded+barrier %d; guarded exit %d",
		before, afterUnguarded, afterBarrier, guarded.ExitCode)
}

// TestCommandLineBeatsUserConfigMaster proves that command-line
// connection-sharing options take precedence over a -F user configuration that
// declares its own master: ControlMaster auto, a different ControlPath, and
// ControlPersist 10m. If the file won, ssh would background a persistent
// master (the foreground process would exit at once) or bind the file's
// ControlPath. It also proves the positive path of D-001: a guarded session
// through the live master succeeds without a new server connection.
func TestCommandLineBeatsUserConfigMaster(t *testing.T) {
	srv := sshtest.Start(t)
	userPath := filepath.Join(sshtest.ShortDir(t), "user-master")
	config := srv.WriteConfig(t, "user-master.conf",
		"ControlMaster auto", "ControlPath "+userPath, "ControlPersist 10m")
	path := filepath.Join(sshtest.ShortDir(t), "s")
	rexecOpts := []string{"-o", "ControlMaster=yes", "-o", "ControlPath=" + path, "-o", "ControlPersist=no"}

	before := srv.Connections(t)
	master := srv.StartSSH(t, config, append(rexecOpts, "-N", srv.Alias)...)
	srv.WaitMasterReady(t, master, config, path)
	afterMaster := srv.Connections(t)
	if got, want := afterMaster-before, 1; got != want {
		t.Errorf("master opened %d server connections, want %d", got, want)
	}
	assertNoEntry(t, "user-config ControlPath while master is live", userPath)

	session := []string{"-o", "ControlMaster=no", "-o", "ControlPath=" + path, "-o", "ControlPersist=no", "-o", "ProxyCommand=false"}
	for i := range 2 {
		res := srv.Run(t, config, append(session, srv.Alias, "echo", "muxed")...)
		if res.ExitCode != 0 || !strings.Contains(res.Stdout, "muxed") {
			t.Errorf("guarded session %d through live master = exit %d stdout %q stderr %q, want exit 0 printing muxed", i, res.ExitCode, res.Stdout, res.Stderr)
		}
	}
	afterSessions := srv.Connections(t)
	if got := afterSessions - afterMaster; got != 0 {
		t.Errorf("guarded sessions through the master opened %d server connections, want 0", got)
	}
	if master.Exited() {
		t.Errorf("master exited before -O exit; ControlPersist from the user config backgrounded it")
	}

	exit := srv.Run(t, config, "-o", "ControlPath="+path, "-O", "exit", srv.Alias)
	if exit.ExitCode != 0 {
		t.Errorf("ssh -O exit = %d (stderr %q), want 0", exit.ExitCode, exit.Stderr)
	}
	res := master.Wait(t, 10*time.Second)

	// Every ssh process in this test carries the private config path on its
	// command line, so a backgrounded master would still mention it.
	if pids := sshtest.ProcessesMentioning(t, config); len(pids) != 0 {
		t.Errorf("processes still mentioning %q after the master exited: %v, want none", config, pids)
	}
	assertNoEntry(t, "user-config ControlPath after master exit", userPath)
	assertNoEntry(t, "rexec ControlPath after master exit", path)
	t.Logf("connections: before %d, after master %d, after 2 guarded sessions %d; master exit %d",
		before, afterMaster, afterSessions, res.ExitCode)
}

// TestShimPrependsHarnessConfig proves the PATH shim later tasks use to drive
// rexec's own argv at the harness: a bare `ssh <alias>` through it reaches the
// loopback server, so the user's passwd-home configuration is never consulted.
func TestShimPrependsHarnessConfig(t *testing.T) {
	srv := sshtest.Start(t)
	shim := filepath.Join(srv.ShimDir(t), "ssh")
	before := srv.Connections(t)
	res := sshtest.RunCommand(t, shim, srv.Alias, "echo", "shim")
	if res.ExitCode != 0 || !strings.Contains(res.Stdout, "shim") {
		t.Errorf("%s %s echo shim = exit %d stdout %q stderr %q, want exit 0 printing shim", shim, srv.Alias, res.ExitCode, res.Stdout, res.Stderr)
	}
	if got, want := srv.Connections(t)-before, 1; got != want {
		t.Errorf("shim session opened %d server connections, want %d", got, want)
	}
}
