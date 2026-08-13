package sync

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/L3DigitalNet/remote-execution/internal/config"
)

func TestBuildExcludesOrderWithoutIgnoreFile(t *testing.T) {
	t.Parallel()

	got, err := BuildExcludes(t.TempDir(), []string{"secrets/", "  ", "tmp/"})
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

	got, err := BuildExcludes(t.TempDir(), []string{"anything"})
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

	root := t.TempDir()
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

	if _, err := BuildExcludes(filepath.Join(t.TempDir(), "no-such-repo"), nil); err != nil {
		t.Fatalf("BuildExcludes with absent %s: %v", IgnoreFileName, err)
	}
}

func TestBuildExcludesRejectsIgnoreFileSymlink(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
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
	dir := t.TempDir()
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

	got := BuildRootExcludes(config.SyncPolicy{Exclude: []string{"custom/", "  ", "reports/"}})

	want := append(MandatoryExcludes(), DefaultExcludes()...)
	want = append(want, "custom/", "reports/")
	if !slices.Equal(got, want) {
		t.Errorf("BuildRootExcludes()\n got %q\nwant %q", got, want)
	}
}
