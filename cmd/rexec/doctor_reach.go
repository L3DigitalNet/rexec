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

// The wall-clock ceiling on everything this file does, split between the
// deadline and the post-cancellation grace so that the two together are the
// number FR-028 and docs/usage.md state ("bounded to 5 seconds in total").
//
// diagnosisTimeout is shared, not budgeted per probe: the `ssh -G` alias
// resolution and the `tailscale status --json` probe run under one deadline, so
// a slow resolver simply spends the tailscale probe's share and the clause
// degrades to "status unavailable" rather than extending the wait.
//
// probeWaitDelay is the grace os/exec gets after cancellation before it closes
// the probe's output plumbing; without it a descendant that inherited the
// stdout pipe can hold Output() open past the deadline (see
// isolateProbeProcessGroup in doctor_probe_unix.go for the other half of the
// bound). It is therefore additive: a probe cancelled at the deadline can still
// hold the caller for probeWaitDelay afterwards, which is why the deadline is 4
// seconds and not 5. Raising either constant without lowering the other makes
// the documented total false — [TestDiagnosisBudgetMatchesTheDocumentedBound]
// pins the sum.
const (
	diagnosisTimeout = 4 * time.Second
	probeWaitDelay   = time.Second

	// diagnosisBudget is the documented total the two constants must sum to.
	diagnosisBudget = 5 * time.Second
)

// lookPath resolves a probe binary (tailscale, ssh). It is a package-level
// seam purely so tests can drive the "not installed" branches below without
// depending on the test host's real PATH; production always runs it unmodified
// as osexec.LookPath.
var lookPath = osexec.LookPath

// resolveSSHHostname maps the configured host to the destination ssh would
// actually dial. It is a seam so tests can exercise the candidate assembly
// without an ssh binary or a real ~/.ssh/config; production is
// sshConfigHostname.
var resolveSSHHostname = sshConfigHostname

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
	ctx, cancel := context.WithTimeout(ctx, diagnosisTimeout)
	defer cancel()

	// Resolve before probing: an exhausted deadline must fall through to the
	// "status unavailable" clause rather than silently matching on the raw
	// alias alone.
	candidates := hostCandidates(ctx, host)

	// `--json` is read-only and requires no elevation; combined output is
	// discarded on failure in favour of the error, since the daemon prints its
	// diagnostics on stderr and they can be multi-line.
	raw, err := probeOutput(ctx, "tailscale", "status", "--json")
	if err != nil {
		return fmt.Sprintf("tailnet: status unavailable (%s)", firstLine(err.Error()))
	}
	return classifyTailnetPeer(raw, candidates, time.Now())
}

// probeOutput runs a bounded, read-only probe and returns its stdout.
//
// The deadline in ctx is not by itself a bound on this call: os/exec's default
// cancellation kills only the direct child, and Output() then keeps reading
// the stdout pipe for as long as any descendant holds the write end (Codex
// review M6). Process-group cancellation plus WaitDelay close both escapes, so
// the caller's deadline is the real ceiling.
func probeOutput(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := osexec.CommandContext(ctx, name, args...) // #nosec G204 -- name and args are literals at every call site.
	isolateProbeProcessGroup(cmd)
	cmd.WaitDelay = probeWaitDelay
	return cmd.Output()
}

// hostCandidates returns every name the tailnet peer may legitimately be
// matched against: the configured host as written, plus the destination
// `ssh -G` says that host actually resolves to.
//
// remote.host is an ssh destination, so it is routinely an OpenSSH alias whose
// text has nothing to do with any tailnet name (Codex review M7) — this
// repository's own `rexec` alias matched only because the alias happened to
// equal the MagicDNS label. Asking ssh for the effective hostname is the only
// correct expansion, since Host/Match blocks, Hostname rewrites and includes
// are ssh's private business. Resolution failure is not an error: the raw host
// is always a candidate, so the worst case is the pre-existing behaviour.
func hostCandidates(ctx context.Context, host string) []string {
	candidates := []string{host}
	resolved := resolveSSHHostname(ctx, host)
	if resolved != "" && !strings.EqualFold(resolved, host) {
		candidates = append(candidates, resolved)
	}
	return candidates
}

// sshConfigHostname reports the destination `ssh -G <host>` resolves host to,
// or "" when ssh is absent, fails, or reports no hostname. It runs no network
// I/O: `-G` prints the effective configuration and exits.
func sshConfigHostname(ctx context.Context, host string) string {
	if host == "" {
		return ""
	}
	if _, err := lookPath("ssh"); err != nil {
		return ""
	}
	// `--` keeps a host beginning with `-` from being read as a flag.
	raw, err := probeOutput(ctx, "ssh", "-G", "--", host)
	if err != nil {
		return ""
	}
	return parseSSHConfigHostname(raw)
}

// parseSSHConfigHostname extracts the effective destination from `ssh -G`
// output.
//
// The format is one lowercased keyword per line followed by its value. Only
// the first `hostname` line is honoured, matching ssh's own first-obtained-
// value rule; the keyword is compared case-insensitively because that is a
// property of ssh_config parsing rather than of this output format, and the
// cost of being wrong is falling back to the raw host.
func parseSSHConfigHostname(raw []byte) string {
	for line := range strings.Lines(string(raw)) {
		keyword, value, found := strings.Cut(strings.TrimSpace(line), " ")
		if !found || !strings.EqualFold(keyword, "hostname") {
			continue
		}
		if value = strings.TrimSpace(value); value != "" {
			return value
		}
	}
	return ""
}

// classifyTailnetPeer turns a `tailscale status --json` document into the
// operator-facing clause for the worker, which hosts names in the order
// hostCandidates built them (configured host first, ssh-resolved destination
// second). Which peer those names select, when more than one could, is
// [selectTailnetPeer]'s contract.
//
// It is pure so the whole decision table is testable from fixtures with no
// tailnet and no network; `now` is a parameter for the same reason. Malformed
// input is reported as unavailable status rather than as an absent peer,
// because "this host is not on your tailnet" is a strong claim that a parse
// failure does not support.
func classifyTailnetPeer(raw []byte, hosts []string, now time.Time) string {
	var status tailnetStatus
	if err := json.Unmarshal(raw, &status); err != nil {
		return fmt.Sprintf("tailnet: status unavailable (%s)", firstLine(err.Error()))
	}
	peer, ok := selectTailnetPeer(status, hosts)
	if !ok {
		return "tailnet: host is not a tailnet peer"
	}
	if !peer.Online {
		return fmt.Sprintf("tailnet: peer offline (last seen %s)", relativeLastSeen(peer.LastSeen, now))
	}
	// A handshake dated in the future makes every age below meaningless and
	// would otherwise read as "0 seconds old", i.e. a healthy datapath, on a
	// machine whose clock is simply wrong (Codex review L11). Refusing to judge
	// is the only honest answer.
	if peer.LastHandshake.After(now) {
		return "tailnet: peer handshake time is in the future (clock skew?) — layer cannot be judged"
	}
	if peer.LastHandshake.IsZero() || now.Sub(peer.LastHandshake) > staleHandshake {
		return fmt.Sprintf(
			"tailnet: peer advertised online but %s — datapath likely dead (host/container down); ssh layer cannot be judged",
			handshakePhrase(peer.LastHandshake, now))
	}
	return fmt.Sprintf("tailnet: peer active via %s — ssh layer (sshd/host) is the suspect", peerPath(peer))
}

// How strongly a candidate name identified a peer. The order is the selection
// precedence, strongest last, and it is the whole point of the type: a tailnet
// of any size contains short MagicDNS labels that collide with an unrelated
// ssh alias, so a label hit must never outrank an exact address or FQDN hit
// (Codex review M7).
type peerMatch int

const (
	matchNone peerMatch = iota
	matchLabel
	matchFQDN
	matchIP
)

// selectTailnetPeer picks the one peer the configured worker refers to, or
// reports that no peer matches.
//
// Selection used to be "the first peer a Go map range happened to yield that
// matched any candidate under any rule". Both halves of that were bugs (M7):
// map iteration order is randomized per run, so a tailnet with two matching
// peers produced a different diagnosis clause on each `doctor` invocation, and
// a weak short-label match on one peer could beat an exact tailnet-IP match on
// another. Either makes the clause point the operator at the wrong host, which
// is worse than the missing clause this file exists to replace.
//
// The order is therefore total and explicit: strongest match kind first
// (exact tailnet IP, then exact MagicDNS FQDN, then short label); within a
// kind, the `ssh -G`-resolved destination outranks the raw configured host
// (Codex round-3 review), because the raw host is routinely an alias that
// only coincidentally collides with an unrelated peer's name — the resolved
// hostname is ssh's own authoritative answer for what that alias dials, so a
// match on it is the one to trust when both would otherwise tie. Peers within
// that are taken in a sorted order that does not depend on the map.
func selectTailnetPeer(status tailnetStatus, hosts []string) (tailnetPeer, bool) {
	peers := sortedPeers(status)
	// hostCandidates appends the resolved hostname after the raw host, so
	// iterating in reverse tries [resolved..., raw...] as this precedence
	// requires without hostCandidates needing to know about it.
	for _, want := range []peerMatch{matchIP, matchFQDN, matchLabel} {
		for _, host := range slices.Backward(hosts) {
			for _, peer := range peers {
				if peerMatchStrength(peer, host) == want {
					return peer, true
				}
			}
		}
	}
	return tailnetPeer{}, false
}

// sortedPeers flattens the status document's peer map into a stable order.
//
// The sort keys are the two fields a match can be made on, with the map key
// (the node's public key, unique per peer) as the final tiebreak so the order
// is total even for peers that share a name or report no addresses at all.
func sortedPeers(status tailnetStatus) []tailnetPeer {
	keys := make([]string, 0, len(status.Peer))
	for key := range status.Peer {
		keys = append(keys, key)
	}
	slices.SortFunc(keys, func(a, b string) int {
		pa, pb := status.Peer[a], status.Peer[b]
		if c := strings.Compare(pa.DNSName, pb.DNSName); c != 0 {
			return c
		}
		if c := strings.Compare(firstIP(pa), firstIP(pb)); c != 0 {
			return c
		}
		return strings.Compare(a, b)
	})
	peers := make([]tailnetPeer, 0, len(keys))
	for _, key := range keys {
		peers = append(peers, status.Peer[key])
	}
	return peers
}

func firstIP(peer tailnetPeer) string {
	if len(peer.TailscaleIPs) == 0 {
		return ""
	}
	return peer.TailscaleIPs[0]
}

// peerMatchStrength reports how a peer is identified by one candidate name, or
// matchNone.
//
// A candidate may be an ssh alias, a bare tailnet name, a full MagicDNS name or
// a tailnet IP. Matching is textual on both shapes tailscale reports. The short
// label is included because a MagicDNS shortname and a matching alias both look
// like it, but it is the weakest rule — see [peerMatch] — precisely because it
// is the one that collides. An alias that resembles nothing in the tailnet is
// handled upstream by hostCandidates asking ssh what it resolves to. A miss
// costs only the weaker "not a tailnet peer" clause, never a wrong verdict.
func peerMatchStrength(peer tailnetPeer, host string) peerMatch {
	host = strings.TrimSuffix(strings.TrimSpace(host), ".")
	if host == "" {
		return matchNone
	}
	if slices.Contains(peer.TailscaleIPs, host) {
		return matchIP
	}
	name := strings.TrimSuffix(peer.DNSName, ".")
	if name == "" {
		return matchNone
	}
	if strings.EqualFold(name, host) {
		return matchFQDN
	}
	if label, _, _ := strings.Cut(name, "."); label != "" && strings.EqualFold(label, host) {
		return matchLabel
	}
	return matchNone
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
//
// Callers must have rejected a future timestamp already (classifyTailnetPeer
// emits its own clock-skew clause), so the age here is non-negative.
func handshakePhrase(lastHandshake, now time.Time) string {
	if lastHandshake.IsZero() {
		return "no handshake on record"
	}
	return "last handshake " + humanAge(now.Sub(lastHandshake)) + " ago"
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
