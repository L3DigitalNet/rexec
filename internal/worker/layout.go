package worker

import (
	"crypto/sha256"
	"encoding/hex"
	"path"
	"regexp"
	"slices"
	"strings"
)

// Layout is the set of owned roots a worker reports (SPEC-8T82 IR-004).
//
// Repositories never contribute a path here and never infer one: schema 1
// rejects the legacy worker-path keys outright, so every path below originates
// with the operator-owned baseline and is validated by this client before use.
type Layout struct {
	// Workspaces holds one mutable directory per client workspace identity.
	Workspaces string

	// Scratch holds compact per-workspace command scratch namespaces.
	Scratch string

	// Tools holds published immutable installations, addressed by identity
	// digest.
	Tools string

	// Receipts holds published receipts, addressed by the same digest. A
	// receipt's presence is what makes an installation selectable.
	Receipts string

	// Cache is the shared content-addressed download cache. It is deliberately
	// outside the per-identity trees so that warm reuse survives, and it is
	// never published as part of an identity.
	Cache string

	// Temp holds inactive in-progress installs. Activation never searches it
	// (DR-003).
	Temp string

	// LockPath is the worker-wide advisory cold-mutation lock (FR-006).
	LockPath string
}

// storeScopedRoots are the roots that hold schema-versioned state. Each must
// carry the store schema as a path component: that is what makes a schema
// change land in a new root instead of reinterpreting the previous
// generation's bytes, and what lets a rollback leave prior receipts
// byte-identical (FR-016, EC-009).
func (l Layout) storeScopedRoots() map[string]string {
	return map[string]string{
		"tools":    l.Tools,
		"receipts": l.Receipts,
		"temp":     l.Temp,
	}
}

func (l Layout) allRoots() map[string]string {
	roots := l.storeScopedRoots()
	roots["workspaces"] = l.Workspaces
	roots["scratch"] = l.Scratch
	roots["cache"] = l.Cache
	roots["lock"] = l.LockPath
	return roots
}

// Validate checks every reported path before it can reach a remote command.
//
// The rules are structural rather than advisory: a relative root would resolve
// against whatever directory the SSH session happens to start in, a path with a
// newline could not survive the line-oriented protocol responses, and an
// unclean path defeats the containment comparison in [Layout.WorkspacePath].
func (l Layout) Validate() error {
	for name, p := range l.allRoots() {
		if err := validateRoot(name, p); err != nil {
			return err
		}
	}
	for name, p := range l.storeScopedRoots() {
		if !hasPathComponent(p, StoreSchema) {
			return failf(ReasonStoreSchemaMismatch, "layout", "",
				"the %s root %q does not lie under a %q store root; refusing to reuse another schema generation",
				name, p, StoreSchema)
		}
	}
	if len(l.Scratch) > scratchRootMaxBytes {
		return failf(ReasonLayoutInvalid, "layout", "",
			"the scratch root %q is %d bytes; at most %d bytes leave the promised AF_UNIX pathname budget",
			l.Scratch, len(l.Scratch), scratchRootMaxBytes)
	}
	for name, p := range l.allRoots() {
		if name == "scratch" {
			continue
		}
		if pathsOverlap(l.Scratch, p) {
			return failf(ReasonLayoutInvalid, "layout", "",
				"the scratch root %q overlaps the %s root %q", l.Scratch, name, p)
		}
	}
	return nil
}

func pathsOverlap(a, b string) bool {
	return a == b || strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/")
}

func validateRoot(name, p string) error {
	switch {
	case strings.TrimSpace(p) == "":
		return failf(ReasonLayoutInvalid, "layout", "", "the %s root is empty", name)
	case !path.IsAbs(p):
		return failf(ReasonLayoutInvalid, "layout", "", "the %s root %q is not absolute", name, p)
	case hasControlBytes(p):
		return failf(ReasonLayoutInvalid, "layout", "", "the %s root contains a control character", name)
	case path.Clean(p) != p:
		return failf(ReasonLayoutInvalid, "layout", "", "the %s root %q is not a clean path", name, p)
	case p == "/":
		return failf(ReasonLayoutInvalid, "layout", "", "the %s root must not be the filesystem root", name)
	}
	return nil
}

func hasPathComponent(p, component string) bool {
	return slices.Contains(strings.Split(path.Clean(p), "/"), component)
}

func hasControlBytes(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f })
}

// workspaceSegment is the shape a client workspace identity must have. It is a
// single segment of a conservative alphabet, so joining it onto the reported
// root cannot escape it and cannot introduce shell- or protocol-hostile bytes.
var workspaceSegment = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

const (
	scratchRootMaxBytes       = 12
	scratchWorkspaceTokenLen  = 10
	scratchInvocationTokenLen = 8

	// ScratchOwnerFileName is the full-workspace-identity marker that fences a
	// truncated workspace token against a digest-prefix collision.
	ScratchOwnerFileName = ".owner"
)

func scratchToken(identity string, width int) string {
	digest := sha256.Sum256([]byte(identity))
	return hex.EncodeToString(digest[:])[:width]
}

// WorkspacePath returns the worker path for a client workspace identity.
//
// This is the only place the client contributes a path component at all, which
// is why the identity is checked against a closed alphabet rather than merely
// cleaned: rejecting "..", "/", absolute values and control bytes up front
// means no later containment check has to be trusted (IR-004, DR-004).
func (l Layout) WorkspacePath(identity string) (string, error) {
	if !workspaceSegment.MatchString(identity) || identity == "." || identity == ".." {
		return "", failf(ReasonWorkspaceUnsafe, "layout", "",
			"workspace identity must be one contained path segment of letters, digits, '.', '_' or '-'")
	}
	return path.Join(l.Workspaces, identity), nil
}

// ScratchWorkspacePath returns the compact namespace owned by one full
// workspace identity. The wrapper verifies ScratchOwnerFileName before use, so
// the deliberately truncated token cannot silently alias another identity.
func (l Layout) ScratchWorkspacePath(identity string) (string, error) {
	if !workspaceSegment.MatchString(identity) || identity == "." || identity == ".." {
		return "", failf(ReasonWorkspaceUnsafe, "layout", "",
			"workspace identity must be one contained path segment of letters, digits, '.', '_' or '-'")
	}
	return path.Join(l.Scratch, scratchToken(identity, scratchWorkspaceTokenLen)), nil
}

// ScratchPath returns the complete bounded TMPDIR for one invocation.
func (l Layout) ScratchPath(workspaceIdentity, invocationIdentity string) (string, error) {
	parent, err := l.ScratchWorkspacePath(workspaceIdentity)
	if err != nil {
		return "", err
	}
	if invocationIdentity == "" || hasControlBytes(invocationIdentity) {
		return "", failf(ReasonProtocolMalformed, "layout", "", "invocation identity is empty or contains a control character")
	}
	scratch := path.Join(parent, scratchToken(invocationIdentity, scratchInvocationTokenLen))
	if len(scratch) > 32 {
		return "", failf(ReasonLayoutInvalid, "layout", "", "rendered scratch path is %d bytes; maximum is 32", len(scratch))
	}
	return scratch, nil
}

var digestPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// ToolPath and ReceiptPath address published state by identity digest. Both
// reject a malformed digest rather than building a path from it, so a corrupted
// protocol response cannot steer a remove or publish.
func (l Layout) ToolPath(digest string) (string, error) {
	if !digestPattern.MatchString(digest) {
		return "", failf(ReasonProtocolMalformed, "layout", "", "identity digest is not 64 hex characters")
	}
	return path.Join(l.Tools, digest), nil
}

func (l Layout) ReceiptPath(digest string) (string, error) {
	if !digestPattern.MatchString(digest) {
		return "", failf(ReasonProtocolMalformed, "layout", "", "identity digest is not 64 hex characters")
	}
	return path.Join(l.Receipts, digest+".json"), nil
}
