package worker

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/L3DigitalNet/rexec/internal/config"
)

func TestGitWarmRejectsChangedMetadataLauncherAndPython(t *testing.T) {
	w := newFakeWorker(t)
	py := coreTool("python", "3.14.0")
	uv := config.Tool{Backend: config.BackendGitHub, Name: "astral-sh/uv", Version: "0.12.3", Checksum: "sha256:" + strings.Repeat("a", 64), Mechanism: config.MechanismDeclaredChecksum}
	git := config.Tool{Backend: config.BackendPipx, Name: "git+https://example.invalid/tools/example-cli.git", Version: strings.Repeat("b", 40), Mechanism: config.MechanismGitCommit, Package: "example-cli", PackageVersion: "5.29.0", Executable: "example-cli", PythonRef: py.Canonical(), UVRef: uv.Canonical()}
	req := newRequest(t, w, git, uv, py)
	var gitID Identity
	var pyContrib, uvContrib, gitContrib string
	for _, id := range req.Identities {
		root, err := w.layout.ToolPath(id.Digest())
		if err != nil {
			t.Fatal(err)
		}
		contrib := filepath.Join(root, "installs", "package")
		if err := os.MkdirAll(filepath.Join(contrib, "bin"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("installs/package", filepath.Join(root, contributionRelPath)); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(w.layout.Receipts, 0o700); err != nil {
			t.Fatal(err)
		}
		receipt := publishedReceipt(id)
		if id.Installer == "uv" {
			gitID = id
			gitContrib = contrib
			continue
		}
		if id.Backend == config.BackendCore {
			pyContrib = contrib
		} else if id.Name == "astral-sh/uv" {
			uvContrib = contrib
		}
		raw, err := receipt.Encode()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(w.layout.Receipts, id.Digest()+".json"), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("/usr/bin/python3", filepath.Join(pyContrib, "bin", "python3")); err != nil {
		t.Fatal(err)
	}
	uvExecutable := filepath.Join(uvContrib, "uv")
	if err := os.WriteFile(uvExecutable, []byte("#!/bin/sh\nexit 0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	//nolint:gosec // The private test fixture must be executable for the warm check.
	if err := os.Chmod(uvExecutable, 0o700); err != nil {
		t.Fatal(err)
	}
	venv := filepath.Join(gitContrib, "example-cli")
	if err := os.MkdirAll(filepath.Join(venv, "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/usr/bin/python3", filepath.Join(venv, "bin", "python")); err != nil {
		t.Fatal(err)
	}
	launcher := filepath.Join(venv, "bin", "example-cli")
	goodLauncher := []byte("#!/bin/sh\n'''exec' " + filepath.Join(venv, "bin", "python") + " \"$0\" \"$@\"\n' '''\n" +
		"# -*- coding: utf-8 -*-\nimport sys\nfrom example_cli.cli import main\n" +
		"if __name__ == \"__main__\":\n    if sys.argv[0].endswith(\"-script.pyw\"):\n" +
		"        sys.argv[0] = sys.argv[0][:-11]\n    elif sys.argv[0].endswith(\".exe\"):\n" +
		"        sys.argv[0] = sys.argv[0][:-4]\n    sys.exit(main())\n")
	if err := os.WriteFile(launcher, goodLauncher, 0o600); err != nil {
		t.Fatal(err)
	}
	//nolint:gosec // The private test fixture must be executable for the warm check.
	if err := os.Chmod(launcher, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../example-cli/bin/example-cli", filepath.Join(gitContrib, "bin", "example-cli")); err != nil {
		t.Fatal(err)
	}
	metaDir := filepath.Join(venv, "lib", "python3.14", "site-packages", "example_cli-5.29.0.dist-info")
	if err := os.MkdirAll(metaDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(metaDir, "METADATA"), []byte("Name: example-cli\nVersion: 5.29.0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(metaDir, "entry_points.txt"), []byte("[console_scripts]\nexample-cli = example_cli.cli:main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	direct := filepath.Join(metaDir, "direct_url.json")
	goodURL := []byte(`{"url":"https://example.invalid/tools/example-cli.git","vcs_info":{"vcs":"git","commit_id":"` + git.Version + `"}}`)
	if err := os.WriteFile(direct, goodURL, 0o600); err != nil {
		t.Fatal(err)
	}
	gitReceipt := publishedReceipt(gitID)
	gitReceipt.Evidence = EvidenceGitCommit
	launcherSum := sha256.Sum256(goodLauncher)
	gitReceipt.LauncherSHA256 = hex.EncodeToString(launcherSum[:])
	rawReceipt, err := gitReceipt.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(w.layout.Receipts, gitID.Digest()+".json"), rawReceipt, 0o600); err != nil {
		t.Fatal(err)
	}

	c := w.converger()
	check := func(wantWarm bool) {
		t.Helper()
		found, rejected, err := c.Warm(t.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		_, warm := found[gitID.Digest()]
		if warm != wantWarm {
			t.Fatalf("Git warm = %t, want %t; rejected=%v", warm, wantWarm, rejected)
		}
		if !wantWarm && rejected[gitID.Digest()] != ReasonInstallFailed {
			t.Fatalf("Git rejection = %q, want %q", rejected[gitID.Digest()], ReasonInstallFailed)
		}
	}
	check(true)
	if err := os.Remove(uvExecutable); err != nil {
		t.Fatal(err)
	}
	check(false)
	if err := os.WriteFile(uvExecutable, []byte("#!/bin/sh\nexit 0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	//nolint:gosec // Restoring the private executable tests subsequent metadata checks.
	if err := os.Chmod(uvExecutable, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(direct, []byte(strings.Replace(string(goodURL), git.Version, strings.Repeat("c", 40), 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	check(false)
	if err := os.WriteFile(direct, goodURL, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(launcher, []byte("#!/bin/sh\n# "+filepath.Join(venv, "bin", "python")+"\nexec /bin/true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	check(false)
	if err := os.WriteFile(launcher, goodLauncher, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(venv, "bin", "python")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/bin/true", filepath.Join(venv, "bin", "python")); err != nil {
		t.Fatal(err)
	}
	check(false)
}
