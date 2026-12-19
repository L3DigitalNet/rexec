package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestPreviewLocalFilters(t *testing.T) {
	if _, err := exec.LookPath("rsync"); err != nil {
		t.Skip("requires rsync")
	}
	for _, starter := range []bool{true, false} {
		name := "existing"
		if starter {
			name = "starter"
		}
		t.Run(name, func(t *testing.T) {
			p := newInproc(t)
			if err := os.Remove(filepath.Join(p.bin, "rsync")); err != nil {
				t.Fatal(err)
			}
			if starter {
				if code := run([]string{"config", "init"}); code != 0 {
					t.Fatalf("config init status %d", code)
				}
			} else {
				p.rootConfig(t, "[sync]\ngit_context = true\npreserve = [\"cache\"]\nexclude = [\"*.custom\"]\n")
			}
			for _, file := range []string{".gitignore", "ignored file", ".env", "nested/.env.example", ".netrc", ".npmrc", ".ssh/config", "id_rsa", "id_dsa", "id_ecdsa", "id_ecdsa_sk", "id_ed25519", "id_ed25519_sk", "a.key", "b.pem", "cache", "a.custom", ".venv/hidden", "line\nbreak"} {
				if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(file, []byte("ignored file\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			code := run([]string{"preview"})
			out, stderr := p.output()
			if code != 0 || p.sshArgvs(t) != "" || p.muxEvents(t) != "" {
				t.Fatalf("status %d, SSH %q, mux %q, stderr %q", code, p.sshArgvs(t), p.muxEvents(t), stderr)
			}
			if _, err := os.Stat(".rexec"); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("unexpected local records: %v", err)
			}
			want := []string{"\nignored file\n", "line\\#012break", ".rexec.toml"}
			omit := []string{".git/", ".venv/", "\nbreak"}
			if starter {
				want = append(want, "Git context: disabled", "SSH destination: \"rexec\"", "a.custom", "cache")
				omit = append(omit, ".env", ".netrc", ".npmrc", ".ssh/", "id_rsa", "id_dsa", "id_ecdsa", "id_ecdsa_sk", "id_ed25519", "id_ed25519_sk", ".key", ".pem")
			} else {
				want = append(want, "Git context: ENABLED", "history", fakeHost, ".env", "nested/.env.example")
				omit = append(omit, "cache", "a.custom")
			}
			for _, s := range want {
				if !strings.Contains(out, s) {
					t.Errorf("missing %q in %q", s, out)
				}
			}
			for _, s := range omit {
				if strings.Contains(out, s) {
					t.Errorf("unexpected %q in %q", s, out)
				}
			}
		})
	}
}

func TestPreviewFailsClosed(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "")
	p.script(t, "rsync", "#!/bin/sh\necho partial\nexit 23\n")
	code := run([]string{"preview"})
	out, stderr := p.output()
	if code != statusClientOrCancelled || out != "" || !strings.Contains(stderr, "23") || p.sshArgvs(t) != "" {
		t.Fatalf("status %d, stdout %q, stderr %q, SSH %q", code, out, stderr, p.sshArgvs(t))
	}
}
