package workspace

import (
	"os/exec"
	"path/filepath"
	"testing"
)

// Git permits trailing spaces in worktree paths. This fixture uses a real Git
// probe so trimming the protocol newline cannot conceal filename-byte loss.
func TestReviewDiscoverPreservesTrailingWhitespace(t *testing.T) {
	root := filepath.Join(t.TempDir(), "repo ")
	if out, err := exec.Command("git", "init", "--quiet", root).CombinedOutput(); err != nil { // #nosec G204 -- fixed Git operation on this test's temporary repository.
		t.Fatalf("git init: %v: %s", err, out)
	}
	want, err := canonicalize(root)
	if err != nil {
		t.Fatal(err)
	}
	ws, err := Discover(root)
	if err != nil {
		t.Fatalf("Discover(%q): %v", root, err)
	}
	if ws.Root != want || ws.RelDir != "." {
		t.Fatalf("Discover(%q) = %+v; want root %q, rel .", root, ws, want)
	}
}
