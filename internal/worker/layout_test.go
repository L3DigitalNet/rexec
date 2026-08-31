package worker

import (
	"testing"

	"github.com/L3DigitalNet/remote-execution/internal/workspace"
)

// TestWorkspacePathAcceptsAContextReferenceName applies this package's own
// grammar — the authority, not a copy of it — to the name FR-029's context
// reference is actually rendered with, for the common directory every ordinary
// checkout has. The reference is an ordinary workspaces-root entry, so a name
// this layout refuses is a reference the client could never create and
// `reclaim` could never see; that failure would be silent everywhere else.
func TestWorkspacePathAcceptsAContextReferenceName(t *testing.T) {
	l := Layout{Workspaces: "/srv/rexec/workspaces"}
	for _, commonDir := range []string{
		"/home/dev/projects/remote-execution/.git",
		"/srv/git/bare.git",
		"/srv/git/répertoire",
	} {
		name := workspace.ReferenceID("client-a", commonDir)
		got, err := l.WorkspacePath(name)
		if err != nil {
			t.Fatalf("WorkspacePath(%q) for common directory %q: %v", name, commonDir, err)
		}
		if want := "/srv/rexec/workspaces/" + name; got != want {
			t.Fatalf("WorkspacePath(%q) = %q, want %q", name, got, want)
		}
	}
}

// TestWorkspacePathRejectsABasenameInterpolatedReferenceName is the decisive
// control for the case above: it renders what a basename-interpolating
// implementation would produce for an ordinary `.git` common directory and
// shows the grammar refusing it. Without this the acceptance case could pass
// for an implementation that is one edit away from being uncreatable.
func TestWorkspacePathRejectsABasenameInterpolatedReferenceName(t *testing.T) {
	l := Layout{Workspaces: "/srv/rexec/workspaces"}
	if _, err := l.WorkspacePath(".git-8a1f05dddf7b"); err == nil {
		t.Fatal("WorkspacePath accepted a leading-dot reference name; the released grammar must reject it")
	}
}
