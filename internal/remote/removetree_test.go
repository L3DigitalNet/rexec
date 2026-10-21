package remote

import (
	"context"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// Bug 024 for the client's removal family: RemoveUnderRoot (`clean`),
// RemoveManyUnderRoot (mirror repair) and RemoveManyUnderContainedRoot
// (Git-context materialization) all deleted with a bare `rm -rf`, which the
// owner cannot complete inside a directory lacking the owner write bit. A Go
// module cache in the mirror -- every directory 0555 -- therefore failed every
// one of them on every retry.
//
// Each case also plants a symlink from the doomed tree to an external
// read-only directory, so the repair is proven to restore modes inside the
// tree it deletes and nowhere else.

func requireRemoveTreeTooling(t *testing.T) {
	t.Helper()
	for _, tool := range []string{"sh", "realpath", "find", "chmod", "rm"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not on PATH: %v", tool, err)
		}
	}
	if os.Geteuid() == 0 {
		t.Skip("running as root: the owner write bit does not constrain a privileged deleter")
	}
}

// stageReadOnlyModuleCache builds a Go-module-cache-shaped tree under dir and
// returns the external directory its planted symlink points at.
func stageReadOnlyModuleCache(t *testing.T, dir string) string {
	t.Helper()
	leaf := filepath.Join(dir, "pkg", "mod", "example.com", "m@v1.0.0", "internal")
	if err := os.MkdirAll(leaf, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(leaf, "file.go"), []byte("package internal\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	external := filepath.Join(t.TempDir(), "external")
	if err := os.MkdirAll(filepath.Join(external, "keep"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(external, filepath.Join(dir, "pkg", "mod", "link-out")); err != nil {
		t.Fatal(err)
	}
	for _, root := range []string{dir, external} {
		t.Cleanup(func() {
			_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
				if err == nil && d.IsDir() {
					_ = os.Chmod(p, 0o700) // #nosec G302 G122 -- test cleanup of the test's own fixture; nothing else writes it.
				}
				return nil
			})
		})
	}
	for _, d := range []string{
		leaf, filepath.Dir(leaf), filepath.Dir(filepath.Dir(leaf)), filepath.Join(dir, "pkg", "mod"),
		filepath.Join(external, "keep"), external,
	} {
		if err := os.Chmod(d, 0o555); err != nil { // #nosec G302 -- the read-only directory mode IS the fixture.
			t.Fatal(err)
		}
	}
	return external
}

func assertExternalStillReadOnly(t *testing.T, external string) {
	t.Helper()
	for _, d := range []string{external, filepath.Join(external, "keep")} {
		info, err := os.Stat(d)
		if err != nil {
			t.Errorf("the external directory %s did not survive: %v", d, err)
			continue
		}
		if got := info.Mode().Perm(); got != 0o555 {
			t.Errorf("the removal changed %s outside its tree: mode %o, want 555", d, got)
		}
	}
}

func TestRemovalFamilyRemovesReadOnlyTrees(t *testing.T) {
	requireRemoveTreeTooling(t)
	for name, remove := range map[string]func(c *Client, root, target string) error{
		"RemoveUnderRoot": func(c *Client, root, target string) error {
			return c.RemoveUnderRoot(context.Background(), root, target)
		},
		"RemoveManyUnderRoot": func(c *Client, root, target string) error {
			return c.RemoveManyUnderRoot(context.Background(), root, []string{target})
		},
		"RemoveManyUnderContainedRoot": func(c *Client, root, target string) error {
			return c.RemoveManyUnderContainedRoot(context.Background(), root, []string{target})
		},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			target := filepath.Join(root, "mirror", "go")
			external := stageReadOnlyModuleCache(t, target)
			sibling := filepath.Join(root, "mirror", "keep")
			if err := os.WriteFile(sibling, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}

			if err := remove(testClient(shRunner{}), root, target); err != nil {
				t.Fatalf("%s() = %v", name, err)
			}
			if _, err := os.Lstat(target); !os.IsNotExist(err) {
				t.Errorf("the read-only tree survived the removal (lstat error: %v)", err)
			}
			if _, err := os.Stat(sibling); err != nil {
				t.Errorf("the removal reached a sibling of its target: %v", err)
			}
			assertExternalStillReadOnly(t, external)
		})
	}
}

// The repair pass must never turn a removal that still failed into a success:
// callers that do report rm's status (the client's removal family) would
// otherwise tell the operator the space was freed.
func TestRemoveTreeShellFunctionsReportTheFinalRemoval(t *testing.T) {
	requireRemoveTreeTooling(t)
	dir := t.TempDir()
	stub := filepath.Join(dir, "bin")
	if err := os.Mkdir(stub, 0o750); err != nil {
		t.Fatal(err)
	}
	// An rm that never succeeds stands in for an entry the owner cannot remove
	// at all (another account's file, an immutable inode).
	if err := os.WriteFile(filepath.Join(stub, "rm"), []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil { // #nosec G306 -- the stub must be executable.
		t.Fatal(err)
	}
	target := filepath.Join(dir, "doomed")
	if err := os.Mkdir(target, 0o750); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "-c", RemoveTreeShellFunctions+`rexec_remove_tree "$1"`, "remove-tree", target) // #nosec G204 -- the script is this package's constant over the test's fixture.
	cmd.Env = append(os.Environ(), "PATH="+stub+string(os.PathListSeparator)+os.Getenv("PATH"))
	if out, err := cmd.CombinedOutput(); err == nil {
		t.Errorf("rexec_remove_tree reported success for a tree rm could not remove: %q", out)
	}
}
