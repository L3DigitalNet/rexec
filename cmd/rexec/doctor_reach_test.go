package main

import (
	"errors"
	"fmt"
	"os/exec"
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

	cases := []struct {
		name string
		raw  []byte
		host string
		want string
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
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := classifyTailnetPeer(tc.raw, tc.host, now); got != tc.want {
				t.Fatalf("classifyTailnetPeer() = %q, want %q", got, tc.want)
			}
		})
	}
}

// Malformed input must not be reported as "not a tailnet peer": that claim
// would send the operator to the tailnet admin console over a decoder bug.
func TestClassifyTailnetPeerMalformed(t *testing.T) {
	got := classifyTailnetPeer([]byte(`{"Peer": [`), "rexec", mustTime(t, fixtureNow))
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
