package main

import (
	"context"
	"encoding/json"
	"fmt"
	osexec "os/exec"
	"slices"
	"strings"
	"time"
)

// Layer attribution for a failed `doctor` reachability check (GitHub #12).
//
// A connect-level ssh failure to a tailnet worker has two very different
// causes that look identical in ssh's own message: the peer is not on the
// tailnet at all, or the peer is up and reachable and its sshd or host is the
// problem. Issue #12 recorded an outage where the operator had to run
// `tailscale status` by hand to tell them apart, and even then saw the peer
// flip from "offline" to "active" while ssh still timed out. Everything here
// exists to put that one distinction into the failure line itself.
//
// Three properties are contractual:
//
//  1. Diagnosis only, never verdict. The caller's check still reports [fail]
//     with the unmodified ssh error; this appends a suffix. No branch here can
//     turn a failure into a success or change an exit status.
//  2. It runs only on connect-level failures. An authentication or BatchMode
//     rejection already proves the packets reached sshd, so a tailnet report
//     there would be noise pointing at the wrong layer.
//  3. Every failure of the probe itself degrades to a sentence. Missing
//     binary, non-zero exit, timeout and malformed JSON all produce text; none
//     propagates an error, because a diagnostic aid must not be able to break
//     the diagnostic it decorates.

// tailscaleStatusTimeout bounds the local `tailscale status --json` probe. The
// operator is already waiting out an ssh timeout at this point, so the probe
// gets a deadline far shorter than the preflight it is explaining rather than
// the daemon's own (unbounded) patience.
const tailscaleStatusTimeout = 5 * time.Second

// lookPath resolves the tailscale binary. It is a package-level seam purely so
// tests can drive the "not installed" branch below without depending on the
// test host's real PATH; production always runs it unmodified as
// osexec.LookPath.
var lookPath = osexec.LookPath

// connectLevelMarkers are the lowercased ssh/OS phrases that mean no session
// was ever established. They are matched against the whole error text because
// the phrase arrives nested inside rexec's own wrapping ("remote-unavailable:
// ssh exited 255: ssh: connect to host ... Connection timed out").
//
// The list is deliberately an allowlist rather than a "not an auth failure"
// denylist: an unrecognized message produces no tailnet claim at all, which is
// the safe direction — a wrong layer attribution sends the operator to the
// wrong console, while a missing one leaves them exactly where they are today.
var connectLevelMarkers = []string{
	"connection timed out",
	"connection refused",
	"no route to host",
	"network is unreachable",
	"host is unreachable",
	"operation timed out",
	"i/o timeout",
	"context deadline exceeded",
	"timed out waiting",
}

// tailnetStatus is the minimal projection of `tailscale status --json` this
// file needs. Decoding into a narrow struct (rather than the real
// ipnstate.Status) keeps rexec free of a dependency on tailscale's module and
// tolerant of the many fields that come and go across daemon versions; unknown
// fields are ignored by encoding/json, so only a removal of these exact names
// could break the diagnosis, and that degrades to "no matching peer".
type tailnetStatus struct {
	Peer map[string]tailnetPeer `json:"Peer"`
}

type tailnetPeer struct {
	DNSName       string    `json:"DNSName"`
	TailscaleIPs  []string  `json:"TailscaleIPs"`
	Online        bool      `json:"Online"`
	CurAddr       string    `json:"CurAddr"`
	Relay         string    `json:"Relay"`
	LastSeen      time.Time `json:"LastSeen"`
	LastHandshake time.Time `json:"LastHandshake"`
}

// staleHandshake is the age past which an Online peer's WireGuard datapath is
// treated as dead rather than merely idle.
//
// Online is the control plane's opinion and lags reality: during the outage in
// GitHub #12 the peer reported Online for minutes after the host stopped
// answering, which is exactly the case that would otherwise be misreported as
// "ssh layer is the suspect". LastHandshake is the datapath's own evidence, so
// a stale one overrides Online. The threshold sits just above tailscale's
// ~2-minute rekey/keepalive cadence: below it, a healthy idle peer would be
// slandered as dead.
const staleHandshake = 2 * time.Minute

// tailnetNote returns the suffix to append to a failed reachability line, or
// "" when the failure is not connect-level and the tailnet layer therefore has
// nothing to say about it.
//
// The returned string is already formatted for concatenation onto the check
// text (it starts with a separator) so the call site stays a single format
// verb.
func tailnetNote(ctx context.Context, host string, failure error) string {
	if failure == nil || !isConnectLevelFailure(failure.Error()) {
		return ""
	}
	return " — " + tailnetDiagnosis(ctx, host)
}

// isConnectLevelFailure reports whether an ssh failure text means the
// connection never reached a usable sshd.
func isConnectLevelFailure(text string) bool {
	lower := strings.ToLower(text)
	for _, marker := range connectLevelMarkers {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// tailnetDiagnosis probes the local tailscale client and describes the
// configured host's peer state in one clause. It never returns an empty
// string: a probe that cannot answer says so.
func tailnetDiagnosis(ctx context.Context, host string) string {
	if _, err := lookPath("tailscale"); err != nil {
		return "tailnet: tailscale not installed"
	}
	ctx, cancel := context.WithTimeout(ctx, tailscaleStatusTimeout)
	defer cancel()

	// `--json` is read-only and requires no elevation; combined output is
	// discarded on failure in favour of the error, since the daemon prints its
	// diagnostics on stderr and they can be multi-line.
	raw, err := osexec.CommandContext(ctx, "tailscale", "status", "--json").Output()
	if err != nil {
		return fmt.Sprintf("tailnet: status unavailable (%s)", firstLine(err.Error()))
	}
	return classifyTailnetPeer(raw, host, time.Now())
}

// classifyTailnetPeer turns a `tailscale status --json` document into the
// operator-facing clause for host.
//
// It is pure so the whole decision table is testable from fixtures with no
// tailnet and no network; `now` is a parameter for the same reason. Malformed
// input is reported as unavailable status rather than as an absent peer,
// because "this host is not on your tailnet" is a strong claim that a parse
// failure does not support.
func classifyTailnetPeer(raw []byte, host string, now time.Time) string {
	var status tailnetStatus
	if err := json.Unmarshal(raw, &status); err != nil {
		return fmt.Sprintf("tailnet: status unavailable (%s)", firstLine(err.Error()))
	}
	for _, peer := range status.Peer {
		if !peerMatchesHost(peer, host) {
			continue
		}
		if !peer.Online {
			return fmt.Sprintf("tailnet: peer offline (last seen %s)", relativeLastSeen(peer.LastSeen, now))
		}
		if peer.LastHandshake.IsZero() || now.Sub(peer.LastHandshake) > staleHandshake {
			return fmt.Sprintf(
				"tailnet: peer advertised online but %s — datapath likely dead (host/container down); ssh layer cannot be judged",
				handshakePhrase(peer.LastHandshake, now))
		}
		return fmt.Sprintf("tailnet: peer active via %s — ssh layer (sshd/host) is the suspect", peerPath(peer))
	}
	return "tailnet: host is not a tailnet peer"
}

// peerMatchesHost decides whether a peer is the configured worker.
//
// The configured host may be an ssh alias, a bare tailnet name or a tailnet
// IP, and rexec never resolves it (the alias may only be meaningful to ssh's
// own config). Matching is therefore textual on both shapes tailscale reports:
// an exact IP, or the first DNSName label case-insensitively, which is what
// MagicDNS shortnames and the usual matching alias both look like. A miss
// costs only the weaker "not a tailnet peer" clause, never a wrong verdict.
func peerMatchesHost(peer tailnetPeer, host string) bool {
	host = strings.TrimSuffix(strings.TrimSpace(host), ".")
	if host == "" {
		return false
	}
	if slices.Contains(peer.TailscaleIPs, host) {
		return true
	}
	name := strings.TrimSuffix(peer.DNSName, ".")
	if name == "" {
		return false
	}
	if strings.EqualFold(name, host) {
		return true
	}
	label, _, _ := strings.Cut(name, ".")
	return label != "" && strings.EqualFold(label, host)
}

// peerPath reports how traffic to an online peer currently flows. CurAddr is
// the negotiated direct endpoint and is empty exactly when the connection is
// still going through a DERP relay, so it — not Relay, which names the home
// relay whether or not it carries traffic — is the direct/relayed test.
func peerPath(peer tailnetPeer) string {
	if peer.CurAddr != "" {
		return "direct"
	}
	return "relay"
}

// relativeLastSeen renders an offline peer's LastSeen as an age.
//
// Tailscale reports a never-seen peer as the JSON zero time rather than
// omitting the field, and a clock skew or a status snapshot taken a moment ago
// can put it slightly in the future; both are reported as "unknown" instead of
// a nonsense negative age.
func relativeLastSeen(lastSeen, now time.Time) string {
	if lastSeen.IsZero() {
		return "unknown"
	}
	d := now.Sub(lastSeen)
	if d < 0 {
		return "unknown"
	}
	return humanAge(d) + " ago"
}

// handshakePhrase describes an online peer's last WireGuard handshake. A zero
// LastHandshake means no session was ever established with this peer, which
// reads as an absence rather than an age.
func handshakePhrase(lastHandshake, now time.Time) string {
	d := now.Sub(lastHandshake)
	if lastHandshake.IsZero() || d < 0 {
		return "no handshake on record"
	}
	return "last handshake " + humanAge(d) + " ago"
}

// humanAge renders a non-negative duration at one significant unit, because
// the operator needs an order of magnitude ("minutes, not days"), not
// precision.
func humanAge(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
}

// firstLine keeps an embedded error to one checklist line: the checklist's
// format is one line per check, and a multi-line daemon or decoder message
// would break the report's shape.
func firstLine(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(line)
}
