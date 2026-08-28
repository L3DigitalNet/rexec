package main

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// Fixtures are trimmed `tailscale status --json` documents: only the fields
// the classifier reads, so a test failure points at the decision rather than
// at fixture drift. The peer keys are node public keys in the real document
// and are never read, so they are placeholders here.

const fixtureNow = "2026-08-27T23:00:00Z"

func mustTime(t *testing.T, value string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		t.Fatalf("parse %q: %v", value, err)
	}
	return parsed
}

// statusJSON builds a one-peer document. lastSeen and lastHandshake are RFC3339
// strings so the zero time ("0001-01-01T00:00:00Z") — which tailscale emits
// rather than omitting the field — can be expressed literally.
func statusJSON(online bool, curAddr, relay, lastSeen, lastHandshake string) []byte {
	return fmt.Appendf(nil, `{
	  "Peer": {
	    "nodekey:aaaa": {
	      "DNSName": "rexec.team-a.example.",
	      "TailscaleIPs": ["192.0.2.42", "2001:db8::42"],
	      "Online": %t,
	      "CurAddr": %q,
	      "Relay": %q,
	      "LastSeen": %q,
	      "LastHandshake": %q
	    }
	  }
	}`, online, curAddr, relay, lastSeen, lastHandshake)
}

func TestClassifyTailnetPeer(t *testing.T) {
	now := mustTime(t, fixtureNow)
	fresh := now.Add(-30 * time.Second).UTC().Format(time.RFC3339)
	stale := now.Add(-11 * time.Minute).UTC().Format(time.RFC3339)
	zeroTime := "0001-01-01T00:00:00Z"

	// host is the single candidate for most cases; hosts overrides it where
	// the multi-candidate path (an ssh alias plus its resolved destination) is
	// what is under test.
	cases := []struct {
		name  string
		raw   []byte
		host  string
		hosts []string
		want  string
	}{
		{
			name: "offline peer reports its age",
			raw:  statusJSON(false, "", "hel", now.Add(-8*time.Minute).UTC().Format(time.RFC3339), stale),
			host: "rexec",
			want: "tailnet: peer offline (last seen 8m ago)",
		},
		{
			name: "active relay peer blames the ssh layer",
			raw:  statusJSON(true, "", "hel", zeroTime, fresh),
			host: "rexec",
			want: "tailnet: peer active via relay — ssh layer (sshd/host) is the suspect",
		},
		{
			name: "active direct peer blames the ssh layer",
			raw:  statusJSON(true, "198.51.100.7:63104", "hel", zeroTime, fresh),
			host: "rexec",
			want: "tailnet: peer active via direct — ssh layer (sshd/host) is the suspect",
		},
		{
			// The GitHub #12 outage itself: the control plane still advertised
			// the peer as Online minutes after the host stopped answering.
			name: "online peer with a stale handshake is a dead datapath",
			raw:  statusJSON(true, "198.51.100.7:63104", "hel", zeroTime, stale),
			host: "rexec",
			want: "tailnet: peer advertised online but last handshake 11m ago — datapath likely dead (host/container down); ssh layer cannot be judged",
		},
		{
			name: "online peer that never handshook is a dead datapath",
			raw:  statusJSON(true, "", "hel", zeroTime, zeroTime),
			host: "rexec",
			want: "tailnet: peer advertised online but no handshake on record — datapath likely dead (host/container down); ssh layer cannot be judged",
		},
		{
			name: "configured tailnet IP matches the peer",
			raw:  statusJSON(true, "", "hel", zeroTime, fresh),
			host: "192.0.2.42",
			want: "tailnet: peer active via relay — ssh layer (sshd/host) is the suspect",
		},
		{
			name: "full MagicDNS name matches case-insensitively",
			raw:  statusJSON(true, "", "hel", zeroTime, fresh),
			host: "REXEC.team-a.example",
			want: "tailnet: peer active via relay — ssh layer (sshd/host) is the suspect",
		},
		{
			name: "unknown host is reported as absent from the tailnet",
			raw:  statusJSON(true, "", "hel", zeroTime, fresh),
			host: "some-other-worker",
			want: "tailnet: host is not a tailnet peer",
		},
		{
			name: "a suffix of a peer label is not a match",
			raw:  statusJSON(true, "", "hel", zeroTime, fresh),
			host: "exec",
			want: "tailnet: host is not a tailnet peer",
		},
		{
			name: "empty peer set is reported as absent",
			raw:  []byte(`{"Peer": {}}`),
			host: "rexec",
			want: "tailnet: host is not a tailnet peer",
		},
		{
			// Codex review L11: a future handshake has a negative age, which
			// the old comparison read as fresh and reported as a healthy
			// datapath.
			name: "future handshake refuses to judge the layer",
			raw:  statusJSON(true, "198.51.100.7:63104", "hel", zeroTime, now.Add(90*time.Minute).UTC().Format(time.RFC3339)),
			host: "rexec",
			want: "tailnet: peer handshake time is in the future (clock skew?) — layer cannot be judged",
		},
		{
			// Codex review M7: an ssh alias that resembles no tailnet name is
			// matched through the destination `ssh -G` resolves it to.
			name:  "resolved destination matches when the alias does not",
			raw:   statusJSON(true, "", "hel", zeroTime, fresh),
			hosts: []string{"build-worker", "192.0.2.42"},
			want:  "tailnet: peer active via relay — ssh layer (sshd/host) is the suspect",
		},
		{
			name:  "no candidate matching is still reported as absent",
			raw:   statusJSON(true, "", "hel", zeroTime, fresh),
			hosts: []string{"build-worker", "192.0.2.10"},
			want:  "tailnet: host is not a tailnet peer",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hosts := tc.hosts
			if hosts == nil {
				hosts = []string{tc.host}
			}
			if got := classifyTailnetPeer(tc.raw, hosts, now); got != tc.want {
				t.Fatalf("classifyTailnetPeer() = %q, want %q", got, tc.want)
			}
		})
	}
}

// Malformed input must not be reported as "not a tailnet peer": that claim
// would send the operator to the tailnet admin console over a decoder bug.
func TestClassifyTailnetPeerMalformed(t *testing.T) {
	got := classifyTailnetPeer([]byte(`{"Peer": [`), []string{"rexec"}, mustTime(t, fixtureNow))
	if !strings.HasPrefix(got, "tailnet: status unavailable (") {
		t.Fatalf("classifyTailnetPeer() = %q, want a status-unavailable clause", got)
	}
	if strings.Contains(got, "\n") {
		t.Fatalf("classifyTailnetPeer() = %q, want a single line", got)
	}
}

func TestIsConnectLevelFailure(t *testing.T) {
	cases := []struct {
		text string
		want bool
	}{
		// The exact text from the GitHub #12 report, wrapping and all.
		{"remote: preflight on rexec: remote-unavailable: ssh exited 255: ssh: connect to host 192.0.2.42 port 22: Connection timed out", true},
		{"ssh: connect to host rexec port 22: Connection refused", true},
		{"ssh: connect to host rexec port 22: No route to host", true},
		{"preflight on rexec: context deadline exceeded", true},
		// Authentication reached sshd, so the tailnet layer is proven fine and
		// must stay silent.
		{"ssh exited 255: rexec@worker: Permission denied (publickey).", false},
		{"ssh exited 255: Host key verification failed.", false},
		{"ssh exited 1: some remote command failed", false},
	}
	for _, tc := range cases {
		if got := isConnectLevelFailure(tc.text); got != tc.want {
			t.Errorf("isConnectLevelFailure(%q) = %t, want %t", tc.text, got, tc.want)
		}
	}
}

// The note must be empty for anything that is not a connect-level failure, so
// the check line is byte-for-byte unchanged in every pre-existing case.
func TestTailnetNoteSilentOffConnectPath(t *testing.T) {
	if got := tailnetNote(t.Context(), "rexec", nil); got != "" {
		t.Fatalf("tailnetNote(nil) = %q, want empty", got)
	}
	authErr := errors.New("ssh exited 255: Permission denied (publickey)")
	if got := tailnetNote(t.Context(), "rexec", authErr); got != "" {
		t.Fatalf("tailnetNote(auth failure) = %q, want empty", got)
	}
}

// withLookPath overrides the lookPath seam (doctor_reach.go) for the rest of
// the test, restoring the production osexec.LookPath on cleanup.
func withLookPath(t *testing.T, fn func(string) (string, error)) {
	t.Helper()
	previous := lookPath
	lookPath = fn
	t.Cleanup(func() { lookPath = previous })
}

// tailscale absent: lookPath itself fails, so tailnetDiagnosis must not even
// attempt to run the binary.
func TestTailnetDiagnosisBinaryAbsent(t *testing.T) {
	withLookPath(t, func(string) (string, error) {
		return "", exec.ErrNotFound
	})
	if got := tailnetDiagnosis(t.Context(), "rexec"); got != "tailnet: tailscale not installed" {
		t.Fatalf("tailnetDiagnosis() = %q, want the not-installed clause", got)
	}
}

// tailscale present per lookPath but not actually runnable: PATH is emptied so
// `tailscale status --json` fails at exec time regardless of what is
// installed on the machine running this test, reaching the exec-failure
// branch deterministically.
func TestTailnetDiagnosisExecFailure(t *testing.T) {
	withLookPath(t, func(string) (string, error) {
		return "/nonexistent/tailscale", nil
	})
	t.Setenv("PATH", t.TempDir())

	got := tailnetDiagnosis(t.Context(), "rexec")
	if !strings.HasPrefix(got, "tailnet: status unavailable (") {
		t.Fatalf("tailnetDiagnosis() = %q, want a status-unavailable clause", got)
	}
	if strings.Contains(got, "\n") {
		t.Fatalf("tailnetDiagnosis() = %q, want a single line", got)
	}
}

func TestRelativeLastSeen(t *testing.T) {
	now := mustTime(t, fixtureNow)
	cases := []struct {
		name string
		when time.Time
		want string
	}{
		{"zero time", time.Time{}, "unknown"},
		{"future timestamp", now.Add(time.Minute), "unknown"},
		{"seconds", now.Add(-30 * time.Second), "30s ago"},
		{"minutes", now.Add(-8 * time.Minute), "8m ago"},
		{"hours", now.Add(-3 * time.Hour), "3h ago"},
		{"days", now.Add(-50 * time.Hour), "2d ago"},
	}
	for _, tc := range cases {
		if got := relativeLastSeen(tc.when, now); got != tc.want {
			t.Errorf("relativeLastSeen(%s) = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// Fixture is trimmed real `ssh -G` output: the keyword/value line shape and
// the leading `user`/`hostname` ordering are what the parser depends on.
func TestParseSSHConfigHostname(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{
			name: "alias resolves to a tailnet IP",
			raw:  "user developer\nhostname 192.0.2.42\nport 22\naddressfamily any\n",
			want: "192.0.2.42",
		},
		{
			name: "first hostname wins",
			raw:  "hostname worker.example\nhostname later.example\n",
			want: "worker.example",
		},
		{
			name: "keyword case is not significant",
			raw:  "HostName worker.example\n",
			want: "worker.example",
		},
		{
			// No trailing newline: ssh -G always emits one, but a truncated
			// read must not lose the value.
			name: "final line without a newline is read",
			raw:  "port 22\nhostname worker.example",
			want: "worker.example",
		},
		{
			name: "a keyword merely starting with hostname is not a match",
			raw:  "hostkeyalias other.example\nhostbasedauthentication no\n",
			want: "",
		},
		{
			name: "empty output yields no hostname",
			raw:  "",
			want: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := parseSSHConfigHostname([]byte(tc.raw)); got != tc.want {
				t.Fatalf("parseSSHConfigHostname() = %q, want %q", got, tc.want)
			}
		})
	}
}

// withResolveSSHHostname overrides the resolver seam (doctor_reach.go) for the
// rest of the test.
func withResolveSSHHostname(t *testing.T, fn func(context.Context, string) string) {
	t.Helper()
	previous := resolveSSHHostname
	resolveSSHHostname = fn
	t.Cleanup(func() { resolveSSHHostname = previous })
}

func TestHostCandidates(t *testing.T) {
	cases := []struct {
		name     string
		host     string
		resolved string
		want     []string
	}{
		{
			name:     "alias adds its resolved destination",
			host:     "rexec",
			resolved: "192.0.2.42",
			want:     []string{"rexec", "192.0.2.42"},
		},
		{
			// The overwhelmingly common case: remote.host is already the real
			// destination and ssh echoes it back.
			name:     "identical resolution is not duplicated",
			host:     "worker.example",
			resolved: "WORKER.EXAMPLE",
			want:     []string{"worker.example"},
		},
		{
			// Resolution failure must be invisible: the raw host alone is
			// exactly the pre-M7 behaviour.
			name:     "failed resolution leaves the raw host",
			host:     "rexec",
			resolved: "",
			want:     []string{"rexec"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			withResolveSSHHostname(t, func(_ context.Context, host string) string {
				if host != tc.host {
					t.Errorf("resolver called with %q, want %q", host, tc.host)
				}
				return tc.resolved
			})
			if got := hostCandidates(t.Context(), tc.host); !slices.Equal(got, tc.want) {
				t.Fatalf("hostCandidates() = %v, want %v", got, tc.want)
			}
		})
	}
}

// sshConfigHostname must not attempt to run ssh when it is absent, and must
// report no resolution rather than an error.
func TestSSHConfigHostnameBinaryAbsent(t *testing.T) {
	withLookPath(t, func(string) (string, error) {
		return "", exec.ErrNotFound
	})
	if got := sshConfigHostname(t.Context(), "rexec"); got != "" {
		t.Fatalf("sshConfigHostname() = %q, want empty", got)
	}
}

// Codex review M6: the probe's deadline is only a real bound if a descendant
// holding the inherited stdout pipe cannot keep Output() reading after the
// kill. The helper backgrounds a long sleep that inherits stdout and then
// exits, which is exactly the shape `tailscale status` takes when the daemon
// forks; without process-group cancellation and WaitDelay this call blocks for
// the sleep's full 300 seconds.
func TestProbeOutputBoundedByDeadlineDespiteLingeringChild(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell helper")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()

	done := make(chan time.Duration, 1)
	go func() {
		start := time.Now()
		_, _ = probeOutput(ctx, "sh", "-c", "sleep 300 & sleep 60")
		done <- time.Since(start)
	}()

	select {
	case elapsed := <-done:
		if elapsed > 2*time.Second {
			t.Fatalf("probeOutput() returned after %v, want the deadline to bound it", elapsed)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("probeOutput() did not return: the deadline is not a bound")
	}
}

// The documented bound in FR-028 and docs/usage.md is a total, and os/exec's
// WaitDelay runs *after* the deadline fires, so the two constants add. Pinning
// the sum is the only thing that stops a future edit to either one from making
// the published number quietly false.
func TestDiagnosisBudgetMatchesTheDocumentedBound(t *testing.T) {
	t.Parallel()

	if got := diagnosisTimeout + probeWaitDelay; got != diagnosisBudget {
		t.Errorf("diagnosisTimeout + probeWaitDelay = %v, want the documented %v", got, diagnosisBudget)
	}
}

// collidingStatus is the shape M7 is about: two peers whose MagicDNS shortname
// is the same label, on different tailnets, one of which is also identified by
// the exact address `ssh -G` resolved the alias to. Only the address makes the
// choice unambiguous, and the states are made opposite so the clause names
// which peer won.
const collidingStatus = `{
  "Peer": {
    "nodekey:aaaa": {
      "DNSName": "rexec.team-a.example.",
      "TailscaleIPs": ["192.0.2.42"],
      "Online": true,
      "CurAddr": "203.0.113.7:41641",
      "LastSeen": "2026-08-27T22:59:30Z",
      "LastHandshake": "2026-08-27T22:59:30Z"
    },
    "nodekey:bbbb": {
      "DNSName": "rexec.team-b.example.",
      "TailscaleIPs": ["192.0.2.43"],
      "Online": false,
      "LastSeen": "2026-08-27T22:00:00Z",
      "LastHandshake": "0001-01-01T00:00:00Z"
    }
  }
}`

// resolvedVsRawStatus is the shape the Codex round-3 fixture needs: two peers
// with distinct MagicDNS FQDNs, so both a raw host and a resolved host can hit
// the same matchFQDN strength on different peers, and the clause reveals which
// one selectTailnetPeer preferred.
const resolvedVsRawStatus = `{
  "Peer": {
    "nodekey:aaaa": {
      "DNSName": "peer-a.team-a.example.",
      "TailscaleIPs": ["192.0.2.42"],
      "Online": false,
      "LastSeen": "2026-08-27T22:00:00Z",
      "LastHandshake": "0001-01-01T00:00:00Z"
    },
    "nodekey:bbbb": {
      "DNSName": "peer-b.team-a.example.",
      "TailscaleIPs": ["192.0.2.43"],
      "Online": true,
      "CurAddr": "203.0.113.7:41641",
      "LastSeen": "2026-08-27T22:59:30Z",
      "LastHandshake": "2026-08-27T22:59:30Z"
    }
  }
}`

// A raw configured host that happens to equal one peer's FQDN must lose to the
// `ssh -G`-resolved destination when it equals a different peer's FQDN
// (Codex round-3 review): the resolved name is ssh's own authoritative answer
// for what the raw alias actually dials, so it is the one to trust at equal
// match strength. Peer B (online, resolved) must win over peer A (offline,
// raw) — the opposite of what "first candidate wins" would pick, since raw
// comes first in hostCandidates — so this fixture cannot pass by accident.
func TestClassifyTailnetPeerPrefersResolvedOverRawAtEqualStrength(t *testing.T) {
	t.Parallel()

	now := mustTime(t, fixtureNow)
	// hostCandidates order: raw host first, ssh -G-resolved destination
	// second. Raw equals peer A's FQDN; resolved equals peer B's FQDN.
	hosts := []string{"peer-a.team-a.example", "peer-b.team-a.example"}

	want := "tailnet: peer active via direct — ssh layer (sshd/host) is the suspect"
	if got := classifyTailnetPeer([]byte(resolvedVsRawStatus), hosts, now); got != want {
		t.Fatalf("classifyTailnetPeer() = %q, want %q (resolved peer B should win over raw peer A)", got, want)
	}
}

// An exact tailnet-IP match must beat a short-label match on another peer, and
// the answer must not depend on Go's randomized map iteration order (M7).
func TestClassifyTailnetPeerPrefersTheStrongestMatch(t *testing.T) {
	t.Parallel()

	now := mustTime(t, fixtureNow)
	// hostCandidates order: the configured alias first, the ssh-resolved
	// destination second. The alias label matches both peers; the resolved
	// address matches only the second.
	hosts := []string{"rexec", "192.0.2.43"}

	want := "tailnet: peer offline (last seen 1h ago)"
	// Repeated because the bug this pins was intermittent by construction: a
	// single pass could pick the right peer by luck.
	for i := range 50 {
		if got := classifyTailnetPeer([]byte(collidingStatus), hosts, now); got != want {
			t.Fatalf("pass %d: classifyTailnetPeer() = %q, want %q", i, got, want)
		}
	}
}

// With no address to disambiguate them, two label-colliding peers must still
// produce the same clause on every run: an operator cannot act on a diagnosis
// that names a different host each time they retry.
func TestClassifyTailnetPeerIsStableAcrossRuns(t *testing.T) {
	t.Parallel()

	now := mustTime(t, fixtureNow)
	first := classifyTailnetPeer([]byte(collidingStatus), []string{"rexec"}, now)
	for i := range 50 {
		if got := classifyTailnetPeer([]byte(collidingStatus), []string{"rexec"}, now); got != first {
			t.Fatalf("pass %d: classifyTailnetPeer() = %q, want the stable %q", i, got, first)
		}
	}
}
