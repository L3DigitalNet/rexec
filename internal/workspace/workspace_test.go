package workspace

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"github.com/L3DigitalNet/remote-execution/internal/config"
)

// TestID_PinnedFormat pins ID's exact output for a known input so the
// workspace_key layout, hash algorithm, and hash length (spec §7.1, §27.9)
// can never silently drift: any change to them would change every existing
// remote mirror path, so a change here must be a deliberate, reviewed
// decision rather than an incidental refactor.
func TestID_PinnedFormat(t *testing.T) {
	// Independently derived: sha256("client-a" + "\x00" + "/home/dev/projects/sample-config")
	// hex-encoded and truncated to 12 chars, per spec §7.1 example format
	// "sample-config-f22f9ebb0bc4".
	got := ID("client-a", "/home/dev/projects/sample-config")
	const want = "sample-config-f22f9ebb0bc4"
	if got != want {
		t.Fatalf("ID() = %q, want %q (pinned regression: workspace_key layout or hash truncation changed)", got, want)
	}
}

func TestID_SameBasenameDifferentRoot(t *testing.T) {
	a := ID("client-a", "/home/dev/projects/sample-config")
	b := ID("client-a", "/home/dev/other/sample-config")
	if a == b {
		t.Fatalf("ID collided for different roots sharing a basename: %q", a)
	}
}

func TestID_SameRootDifferentHost(t *testing.T) {
	a := ID("client-a", "/home/dev/projects/sample-config")
	b := ID("worker", "/home/dev/projects/sample-config")
	if a == b {
		t.Fatalf("ID collided for the same root on different source hosts: %q", a)
	}
}

func TestID_DistinguishesHostsThatSanitizeIdentically(t *testing.T) {
	const root = "/home/dev/projects/sample-config"
	a := ID("build_agent", root)
	b := ID("build-agent", root)
	if SanitizeHostname("build_agent") != SanitizeHostname("build-agent") {
		t.Fatal("test inputs no longer exercise a sanitizer collision")
	}
	if a == b {
		t.Fatalf("ID collided for distinct raw source hostnames: %q", a)
	}
}

func TestSanitizeHostname(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"already clean", "worker.local", "worker.local"},
		{"uppercase folded", "Worker", "worker"},
		{"underscore replaced", "my_host", "my-host"},
		{"space replaced", "my host", "my-host"},
		{"unicode replaced", "hőst", "h-st"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := SanitizeHostname(tt.in); got != tt.want {
				t.Errorf("SanitizeHostname(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

// initGitRepo creates a throwaway Git repository under t.TempDir() and
// returns its canonicalized root, so Discover has a real `git
// rev-parse --show-toplevel` to observe.
func initGitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	cmd := exec.Command("git", "init", "--quiet", dir) // #nosec G204 -- test runs git init against its own temp directory.
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	canonical, err := canonicalize(dir)
	if err != nil {
		t.Fatalf("canonicalize(%q): %v", dir, err)
	}
	return canonical
}

func TestDiscover_AtRoot(t *testing.T) {
	root := initGitRepo(t)

	ws, err := Discover(root)
	if err != nil {
		t.Fatalf("Discover(%q) error: %v", root, err)
	}
	if ws.Root != root {
		t.Errorf("Root = %q, want %q", ws.Root, root)
	}
	if ws.RelDir != "." {
		t.Errorf("RelDir = %q, want %q", ws.RelDir, ".")
	}
}

func TestDiscover_FromSubdirectory(t *testing.T) {
	root := initGitRepo(t)
	sub := filepath.Join(root, "packages", "api")
	if err := os.MkdirAll(sub, 0o750); err != nil {
		t.Fatalf("MkdirAll(%q): %v", sub, err)
	}

	ws, err := Discover(sub)
	if err != nil {
		t.Fatalf("Discover(%q) error: %v", sub, err)
	}
	if ws.Root != root {
		t.Errorf("Root = %q, want %q", ws.Root, root)
	}
	wantRel := filepath.Join("packages", "api")
	if ws.RelDir != wantRel {
		t.Errorf("RelDir = %q, want %q", ws.RelDir, wantRel)
	}
}

// TestDiscover_AbsFails covers Discover's filepath.Abs error branch: Abs
// falls back to os.Getwd for a relative path, and Getwd fails when the
// process's current directory has been removed out from under it.
func TestDiscover_AbsFails(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "gone")
	if err := os.Mkdir(sub, 0o750); err != nil {
		t.Fatalf("Mkdir(%q): %v", sub, err)
	}
	t.Chdir(sub)
	if err := os.Remove(sub); err != nil {
		t.Fatalf("Remove(%q): %v", sub, err)
	}

	_, err := Discover(".")
	if err == nil {
		t.Fatal("Discover(\".\") from a removed working directory: expected error, got nil")
	}
}

// TestCanonicalize_AbsFails exercises canonicalize's own filepath.Abs error
// branch directly (same mechanism as TestDiscover_AbsFails), since within
// Discover both calls to canonicalize always receive already-absolute
// input and so cannot themselves observe an Abs failure.
func TestCanonicalize_AbsFails(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "gone")
	if err := os.Mkdir(sub, 0o750); err != nil {
		t.Fatalf("Mkdir(%q): %v", sub, err)
	}
	t.Chdir(sub)
	if err := os.Remove(sub); err != nil {
		t.Fatalf("Remove(%q): %v", sub, err)
	}

	if _, err := canonicalize("."); err == nil {
		t.Fatal("canonicalize(\".\") from a removed working directory: expected error, got nil")
	}
}

// TestCanonicalize_EvalSymlinksFails covers canonicalize's EvalSymlinks
// error branch: a path that does not exist on disk.
func TestCanonicalize_EvalSymlinksFails(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "does-not-exist")

	if _, err := canonicalize(missing); err == nil {
		t.Fatalf("canonicalize(%q): expected error for nonexistent path, got nil", missing)
	}
}

func TestDiscover_OutsideGitRepo(t *testing.T) {
	// A bare temp directory with no git init anywhere in its ancestry
	// (t.TempDir() lives under the OS temp root, not inside this repo).
	dir := t.TempDir()

	_, err := Discover(dir)
	if err == nil {
		t.Fatalf("Discover(%q) succeeded, want error outside a Git repository", dir)
	}
}

// TestDiscover_FeedsRootConfigAuthority pins the boundary between Git-root
// discovery and configuration authority: the root Discover returns is the only
// directory whose .rexec.toml participates. A nested invocation must not reach
// a configuration above the repository, which is how a v0.1 layered setup would
// have silently kept working after the hard cut (SPEC-IUFN FR-002, DR-001).
func TestDiscover_FeedsRootConfigAuthority(t *testing.T) {
	root := initGitRepo(t)
	sub := filepath.Join(root, "services", "api")
	if err := os.MkdirAll(sub, 0o750); err != nil {
		t.Fatalf("MkdirAll(%q): %v", sub, err)
	}
	valid := "schema = 1\n[remote]\nhost = \"rexec\"\n"
	if err := os.WriteFile(filepath.Join(filepath.Dir(root), config.RootFileName), []byte(valid), 0o600); err != nil {
		t.Fatalf("write parent config: %v", err)
	}
	if err := os.WriteFile(filepath.Join(sub, config.RootFileName), []byte(valid), 0o600); err != nil {
		t.Fatalf("write subdirectory config: %v", err)
	}

	ws, err := Discover(sub)
	if err != nil {
		t.Fatalf("Discover(%q): %v", sub, err)
	}
	if _, err := config.LoadRoot(ws.Root); config.ReasonOf(err) != config.ReasonMissing {
		t.Fatalf("LoadRoot(%q) reason = %q, want %q: only the Git root's own file has authority",
			ws.Root, config.ReasonOf(err), config.ReasonMissing)
	}

	if err := os.WriteFile(filepath.Join(root, config.RootFileName), []byte(valid), 0o600); err != nil {
		t.Fatalf("write root config: %v", err)
	}
	cfg, err := config.LoadRoot(ws.Root)
	if err != nil {
		t.Fatalf("LoadRoot(%q) after adding the root file: %v", ws.Root, err)
	}
	if cfg.Remote.Host != "rexec" {
		t.Errorf("Remote.Host = %q, want the root file's value", cfg.Remote.Host)
	}
}

// worktreeFixture returns a canonicalized repository root carrying one commit,
// so `git worktree add` has a HEAD to check out, plus the isolated HOME its
// Git invocations must use.
//
// The environment is pinned rather than inherited: the developer's global Git
// configuration (a `worktree` extension setting, a template hook) would
// otherwise decide whether these cases can run at all.
func worktreeFixture(t *testing.T) (root, home string) {
	t.Helper()
	root = initGitRepo(t)
	home = t.TempDir()
	gitIn(t, home, root, "commit", "--allow-empty", "--quiet", "-m", "base")
	return root, home
}

func gitIn(t *testing.T, home, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...) // #nosec G204 -- arguments are test literals.
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"HOME="+home,
		"GIT_CONFIG_GLOBAL="+filepath.Join(home, "gitconfig"),
		"GIT_CONFIG_SYSTEM="+os.DevNull,
		"GIT_AUTHOR_NAME=rexec test",
		"GIT_AUTHOR_EMAIL=test@example.invalid",
		"GIT_COMMITTER_NAME=rexec test",
		"GIT_COMMITTER_EMAIL=test@example.invalid",
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v in %s: %v\n%s", args, dir, err, out)
	}
}

// Issue #11: a worktree created inside the repository is what leaks, because
// rsync sees an ordinary directory. The nesting depth here matches the fleet's
// own layout, since a single-segment result would not prove the relative path
// is built from the full path rather than the basename.
func TestNestedWorktreesReportsWorktreesInsideRoot(t *testing.T) {
	root, home := worktreeFixture(t)
	gitIn(t, home, root, "worktree", "add", "--quiet", "-b", "leg-a", ".claude/worktrees/leg-a")
	gitIn(t, home, root, "worktree", "add", "--quiet", "-b", "leg-b", ".workflow/worktrees/leg-b")

	got := NestedWorktrees(root)
	want := []string{".claude/worktrees/leg-a/", ".workflow/worktrees/leg-b/"}
	if !slices.Equal(got, want) {
		t.Errorf("NestedWorktrees(%q) = %q, want %q", root, got, want)
	}
}

// The main checkout is the first entry `git worktree list` reports, and
// excluding it would withhold the entire transfer.
func TestNestedWorktreesOmitsTheMainCheckoutAndExternalWorktrees(t *testing.T) {
	root, home := worktreeFixture(t)
	outside := filepath.Join(t.TempDir(), "sibling")
	gitIn(t, home, root, "worktree", "add", "--quiet", "-b", "sibling", outside)

	if got := NestedWorktrees(root); len(got) != 0 {
		t.Errorf("NestedWorktrees(%q) = %q, want none: the main checkout and an external worktree are both outside the mirror's scope", root, got)
	}
}

// Discovery degrades instead of failing: rexec must stay runnable where
// `git worktree list` cannot answer, at the cost of a fatter mirror only.
func TestNestedWorktreesDegradesOutsideARepository(t *testing.T) {
	if got := NestedWorktrees(t.TempDir()); got != nil {
		t.Errorf("NestedWorktrees outside a repository = %q, want nil", got)
	}
}
