package workspace

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strings"
	"testing"
)

// releasedSegmentGrammar is the worker's workspaceSegment and `reclaim`'s
// workspaceNamePattern, both of which are unexported in their own packages.
// internal/worker/layout_test.go applies the real one as the oracle; this copy
// keeps the reference package's own table cases self-contained. If the two ever
// disagree, the worker's is authoritative.
var releasedSegmentGrammar = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// TestReferenceIDKeyCompositionAndRender pins the hashed key and the rendered
// shape independently: the expected digests are computed from the documented
// byte sequence here, so a change to the separator, the role token, the field
// order, or the truncation length fails rather than silently renaming every
// reference on every worker.
func TestReferenceIDKeyCompositionAndRender(t *testing.T) {
	cases := []struct{ host, commonDir string }{
		{"client-a", "/home/dev/projects/sample-config/.git"},
		{"client-a", "/home/dev/projects/remote-execution/.git"},
		{"build_agent", "/srv/work/repo.git"},
	}
	for _, tc := range cases {
		sum := sha256.Sum256([]byte(tc.host + "\x00" + "git-context-reference" + "\x00" + tc.commonDir))
		want := "git-context-" + hex.EncodeToString(sum[:])[:12]
		got := ReferenceID(tc.host, tc.commonDir)
		if got != want {
			t.Fatalf("ReferenceID(%q, %q) = %q, want %q", tc.host, tc.commonDir, got, want)
		}
		if !releasedSegmentGrammar.MatchString(got) {
			t.Fatalf("ReferenceID(%q, %q) = %q, which the released segment grammar rejects", tc.host, tc.commonDir, got)
		}
	}
}

// TestReferenceIDPinnedFormat pins one value computed outside Go
// (printf '%s\0%s\0%s' | sha256sum), so the whole derivation — not merely its
// internal consistency — is fixed as a persistent path contract.
func TestReferenceIDPinnedFormat(t *testing.T) {
	got := ReferenceID("client-a", "/home/dev/projects/sample-config")
	const want = "git-context-8a1f05dddf7b"
	if got != want {
		t.Fatalf("ReferenceID() = %q, want %q (pinned regression: key layout or hash truncation changed)", got, want)
	}
}

// TestReferenceIDRoleSeparation is the adversarial case the role token exists
// for: a repository root that is byte-identical to another repository's Git
// common directory. Without the token the two keys are the same bytes, so the
// workspace mirror and the object-store reference would collide on the worker.
func TestReferenceIDRoleSeparation(t *testing.T) {
	const host, sharedPath = "client-a", "/srv/git/shared.git"

	workspaceName := ID(host, sharedPath)
	referenceName := ReferenceID(host, sharedPath)
	if workspaceName == referenceName {
		t.Fatalf("workspace and reference identities collided on %q: both %q", sharedPath, workspaceName)
	}

	// Negative control: a reference keyed without the role token hashes the
	// same bytes as the workspace key, so the two roles would share one digest.
	// The assertion below is what fails if the token ever leaves the key.
	sum := sha256.Sum256([]byte(host + "\x00" + sharedPath))
	tokenlessHash := hex.EncodeToString(sum[:])[:12]
	if !strings.HasSuffix(workspaceName, tokenlessHash) {
		t.Fatalf("the token-less control no longer reproduces the released workspace hash for %q", sharedPath)
	}
	if strings.HasSuffix(referenceName, tokenlessHash) {
		t.Fatalf("reference %q carries the token-less digest, so the role token is not in the key", referenceName)
	}
}

// TestReferenceBasenameIndependence walks common-directory basenames that are
// hostile to a name interpolated from them — the ordinary `.git` first, since
// that is the one every checkout has. Each must render the same
// git-context-{12-hex} shape and satisfy the grammar; only the digest may
// differ. A basename-interpolating implementation fails every row, and fails
// the `.git` row on the grammar rather than on a string comparison.
func TestReferenceBasenameIndependence(t *testing.T) {
	dirs := []string{
		"/home/dev/projects/sample-config/.git",
		"/srv/git/.hidden",
		"/srv/git/répertoire",
		"/srv/git/..evil",
		"/srv/git/" + strings.Repeat("n", 200),
		"/srv/git/name with spaces",
	}
	shape := regexp.MustCompile(`^git-context-[0-9a-f]{12}$`)
	seen := map[string]string{}
	for _, dir := range dirs {
		got := ReferenceID("client-a", dir)
		if !shape.MatchString(got) {
			t.Fatalf("ReferenceID(%q) = %q, which is not git-context-{12-hex}", dir, got)
		}
		if !releasedSegmentGrammar.MatchString(got) {
			t.Fatalf("ReferenceID(%q) = %q, which the released segment grammar rejects", dir, got)
		}
		if prev, ok := seen[got]; ok {
			t.Fatalf("ReferenceID collided for %q and %q: %q", prev, dir, got)
		}
		seen[got] = dir
	}
}

// TestCanonicalizeExportsTheIdentityCanonicalizer keeps the exported wrapper
// bound to the same function Discover uses; internal/sync depends on that
// identity, not merely on similar behavior (D-004).
func TestCanonicalizeExportsTheIdentityCanonicalizer(t *testing.T) {
	dir := t.TempDir()
	want, err := canonicalize(dir)
	if err != nil {
		t.Fatalf("canonicalize: %v", err)
	}
	got, err := Canonicalize(dir)
	if err != nil {
		t.Fatalf("Canonicalize: %v", err)
	}
	if got != want {
		t.Fatalf("Canonicalize(%q) = %q, want %q", dir, got, want)
	}
	if _, err := Canonicalize(dir + "/does-not-exist"); err == nil {
		t.Fatal("Canonicalize accepted a path that does not resolve; it must report the error rather than fall back")
	}
}
