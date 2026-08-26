package sync

import (
	"errors"
	"os"
	osexec "os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/L3DigitalNet/remote-execution/internal/config"
)

// tempRepo returns a canonicalized, freshly initialized Git repository root.
//
// A bare t.TempDir() is no longer a valid exclusion-assembly input: assembly
// discovers nested worktrees and is fail-closed (FR-021, OQ-003), so it refuses
// a directory Git cannot answer for. rexec only ever assembles excludes for a
// repository it has already discovered, so a repository is also the honest
// fixture.
func tempRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	initRepoAt(t, dir)
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatalf("EvalSymlinks(%q): %v", dir, err)
	}
	return resolved
}

// initRepoAt makes dir a repository, creating it if needed. It is separate from
// tempRepo because some fixtures need the repository at a path they chose (a
// name with spaces, a subdirectory) rather than at a bare t.TempDir().
func initRepoAt(t *testing.T, dir string) {
	t.Helper()
	cmd := osexec.Command("git", "init", "--quiet", dir) // #nosec G204 -- the argument is this test's own temporary directory.
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init %s: %v\n%s", dir, err, out)
	}
}

func TestBuildExcludesOrderWithoutIgnoreFile(t *testing.T) {
	t.Parallel()

	got, err := BuildExcludes(tempRepo(t), []string{"secrets/", "  ", "tmp/"})
	if err != nil {
		t.Fatalf("BuildExcludes: %v", err)
	}

	want := append(MandatoryExcludes(), DefaultExcludes()...)
	want = append(want, "secrets/", "tmp/")
	if !slices.Equal(got, want) {
		t.Errorf("BuildExcludes\n got %q\nwant %q", got, want)
	}
}

func TestBuildExcludesMandatoryIsAlwaysFirst(t *testing.T) {
	t.Parallel()

	got, err := BuildExcludes(tempRepo(t), []string{"anything"})
	if err != nil {
		t.Fatalf("BuildExcludes: %v", err)
	}
	// Derived from the constant on purpose: this case owns the ordering
	// guarantee, and the pattern's exact spelling is pinned literally by
	// TestBuildRootExcludesDoesNotVaryWithGitContext, where the trailing slash
	// was the defect.
	if len(got) == 0 || got[0] != MandatoryExclude {
		t.Fatalf("first exclude = %q, want %q", got, MandatoryExclude)
	}
}

// Spec §9.3 explicitly forbids excluding generic build-output names, because
// repositories legitimately track source under them.
func TestDefaultExcludesOmitsGenericBuildOutputs(t *testing.T) {
	t.Parallel()

	for _, forbidden := range []string{"build/", "target/", "dist/", "out/"} {
		if slices.Contains(DefaultExcludes(), forbidden) {
			t.Errorf("DefaultExcludes must not contain %q", forbidden)
		}
	}
}

func TestDefaultExcludesMatchesSpec(t *testing.T) {
	t.Parallel()

	want := []string{
		".venv/", "__pycache__/", ".pytest_cache/", ".mypy_cache/",
		".ruff_cache/", ".tox/", ".nox/", "node_modules/", ".DS_Store",
	}
	if !slices.Equal(DefaultExcludes(), want) {
		t.Errorf("DefaultExcludes\n got %q\nwant %q", DefaultExcludes(), want)
	}
}

func TestBuildExcludesReadsIgnoreFile(t *testing.T) {
	t.Parallel()

	root := tempRepo(t)
	content := "" +
		"# local-only secrets\n" +
		".env\n" +
		".env.*\n" +
		"\n" +
		"   secrets/   \n" +
		"\t# indented comment\n" +
		"datasets/local/\n"
	writeFile(t, filepath.Join(root, IgnoreFileName), content)

	got, err := BuildExcludes(root, []string{"cfg/"})
	if err != nil {
		t.Fatalf("BuildExcludes: %v", err)
	}

	want := append(MandatoryExcludes(), DefaultExcludes()...)
	want = append(want, "cfg/", ".env", ".env.*", "secrets/", "datasets/local/")
	if !slices.Equal(got, want) {
		t.Errorf("BuildExcludes\n got %q\nwant %q", got, want)
	}
}

func TestBuildExcludesMissingIgnoreFileIsNotAnError(t *testing.T) {
	t.Parallel()

	if _, err := BuildExcludes(tempRepo(t), nil); err != nil {
		t.Fatalf("BuildExcludes with absent %s: %v", IgnoreFileName, err)
	}
}

func TestBuildExcludesRejectsIgnoreFileSymlink(t *testing.T) {
	t.Parallel()

	root := tempRepo(t)
	secret := filepath.Join(t.TempDir(), "private-filter-rules")
	const privatePattern = "outside-file-content-marker"
	writeFile(t, secret, privatePattern+"\n")
	if err := os.Symlink(secret, filepath.Join(root, IgnoreFileName)); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	_, err := BuildExcludes(root, nil)
	if err == nil {
		t.Fatal("BuildExcludes = nil error, want symlink rejection")
	}
	if strings.Contains(err.Error(), privatePattern) {
		t.Fatalf("error exposed symlink target contents: %v", err)
	}
}

func TestBuildExcludesRejectsDanglingIgnoreFileSymlink(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	if err := os.Symlink(filepath.Join(root, "absent"), filepath.Join(root, IgnoreFileName)); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	if _, err := BuildExcludes(root, nil); err == nil || errors.Is(err, os.ErrNotExist) {
		t.Fatalf("BuildExcludes error = %v, want dangling symlink rejection rather than absence", err)
	}
}

// An unreadable .rexecignore must fail loudly: continuing would transfer files
// the developer believes are withheld (AC-15).
func TestBuildExcludesUnreadableIgnoreFileFails(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	// A directory in .rexecignore's place opens successfully but fails on read,
	// which exercises the failure path without depending on file modes being
	// enforced for the test user.
	if err := os.Mkdir(filepath.Join(root, IgnoreFileName), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	if _, err := BuildExcludes(root, nil); err == nil {
		t.Fatal("BuildExcludes = nil error, want failure for unreadable ignore file")
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// rexec's own log directory must never reach the remote worktree, and no
// configuration may remove it.
func TestBuildExcludesAlwaysExcludesRunLog(t *testing.T) {
	dir := tempRepo(t)
	if err := os.WriteFile(filepath.Join(dir, IgnoreFileName), []byte("!.rexec/\n"), 0o600); err != nil {
		t.Fatalf("write ignore file: %v", err)
	}

	got, err := BuildExcludes(dir, []string{"custom/"})
	if err != nil {
		t.Fatalf("BuildExcludes: %v", err)
	}
	if len(got) < 2 || got[0] != MandatoryExclude || got[1] != RunLogExclude {
		t.Fatalf("excludes = %q, want the mandatory rules first", got)
	}
	if !slices.Contains(got, RunLogExclude) {
		t.Errorf("excludes = %q, want %q", got, RunLogExclude)
	}
}

// Schema 1 makes [sync].exclude the sole configured exclusion authority. A
// `.rexecignore` sitting beside the root configuration must contribute nothing:
// configuration loading rejects the file outright, so honouring it here would
// resurrect the second authority the hard cut removed (FR-008, DR-001).
func TestBuildRootExcludesIgnoresTheLegacyIgnoreFile(t *testing.T) {
	t.Parallel()

	got, err := BuildRootExcludes(tempRepo(t), config.SyncPolicy{Exclude: []string{"custom/", "  ", "reports/"}})
	if err != nil {
		t.Fatalf("BuildRootExcludes: %v", err)
	}

	want := append(MandatoryExcludes(), DefaultExcludes()...)
	want = append(want, "custom/", "reports/")
	if !slices.Equal(got, want) {
		t.Errorf("BuildRootExcludes()\n got %q\nwant %q", got, want)
	}
}

// nestedWorktreeFixture returns a repository root carrying one linked worktree
// at rel, and the isolated HOME its Git invocations use.
func nestedWorktreeFixture(t *testing.T, rel string) string {
	t.Helper()
	root, home := gitFixture(t)
	git(t, home, root, "worktree", "add", "--quiet", "-b", "leg-a", rel)
	return root
}

// Issue #11: the nested-worktree rules belong to the mandatory group, ahead of
// the defaults and of `[sync].exclude`, so no configuration can reinstate the
// leak by matching the same path first.
func TestBuildRootExcludesPlacesNestedWorktreesInTheMandatoryGroup(t *testing.T) {
	root := nestedWorktreeFixture(t, ".claude/worktrees/leg-a")

	got, err := BuildRootExcludes(root, config.SyncPolicy{Exclude: []string{"reports/"}})
	if err != nil {
		t.Fatalf("BuildRootExcludes: %v", err)
	}

	want := append(MandatoryExcludes(), "/.claude/worktrees/leg-a/")
	if len(got) < len(want) || !slices.Equal(got[:len(want)], want) {
		t.Fatalf("BuildRootExcludes prefix\n got %q\nwant %q", got, want)
	}
}

// The leading slash anchors the rule at the transfer root. Without it rsync
// matches the pattern against the end of every path, so a same-named directory
// deeper in the tree would be withheld as well — tracked content silently
// missing from the mirror.
func TestNestedWorktreeExcludesAreAnchoredAtTheRoot(t *testing.T) {
	root := nestedWorktreeFixture(t, ".claude/worktrees/leg-a")

	got, err := NestedWorktreeExcludes(root)
	if err != nil {
		t.Fatalf("NestedWorktreeExcludes: %v", err)
	}

	want := []string{"/.claude/worktrees/leg-a/"}
	if !slices.Equal(got, want) {
		t.Fatalf("NestedWorktreeExcludes(%q) = %q, want %q", root, got, want)
	}
}

// `rexec sync` builds its list through BuildExcludes while `rexec run` uses
// BuildRootExcludes. If only one of them withheld nested worktrees, consecutive
// commands would disagree about the mirror's contents and each would delete or
// restore what the other wrote.
func TestBothExclusionAuthoritiesWithholdTheSameNestedWorktrees(t *testing.T) {
	root := nestedWorktreeFixture(t, ".workflow/worktrees/leg-a")

	legacy, err := BuildExcludes(root, nil)
	if err != nil {
		t.Fatalf("BuildExcludes: %v", err)
	}
	schema1, err := BuildRootExcludes(root, config.SyncPolicy{})
	if err != nil {
		t.Fatalf("BuildRootExcludes: %v", err)
	}

	const want = "/.workflow/worktrees/leg-a/"
	if !slices.Contains(legacy, want) || !slices.Contains(schema1, want) {
		t.Fatalf("nested worktree rule %q missing from an authority:\n BuildExcludes     %q\n BuildRootExcludes %q", want, legacy, schema1)
	}
}

// A repository with no nested worktree must produce exactly the historical
// list: the implicit rule may not add noise, or every exclusion assertion in
// this package would be reasoning about a different filter than production.
func TestBuildRootExcludesAddsNothingWithoutNestedWorktrees(t *testing.T) {
	root, _ := gitFixture(t)

	got, err := BuildRootExcludes(root, config.SyncPolicy{})
	if err != nil {
		t.Fatalf("BuildRootExcludes: %v", err)
	}

	want := append(MandatoryExcludes(), DefaultExcludes()...)
	if !slices.Equal(got, want) {
		t.Errorf("BuildRootExcludes\n got %q\nwant %q", got, want)
	}
}

// Both authorities must refuse to assemble a list when nested-worktree
// discovery cannot answer, rather than fall back to the historical set: a list
// that looks complete is the one way this defect reaches rsync unnoticed
// (FR-021, OQ-003). rexec has already discovered a repository by the time
// excludes are assembled, so a directory that is not one is exactly the state
// that must not be synchronized.
func TestExclusionAuthoritiesFailClosedWhenDiscoveryFails(t *testing.T) {
	t.Parallel()

	notARepo := t.TempDir()

	if got, err := BuildRootExcludes(notARepo, config.SyncPolicy{}); err == nil {
		t.Errorf("BuildRootExcludes = %q, nil error; want failure", got)
	}
	if got, err := BuildExcludes(notARepo, nil); err == nil {
		t.Errorf("BuildExcludes = %q, nil error; want failure", got)
	}
}
