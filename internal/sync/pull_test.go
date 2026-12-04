package sync

import (
	"context"
	"errors"
	"fmt"
	"os"
	osexec "os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/L3DigitalNet/rexec/internal/exec"
	"github.com/L3DigitalNet/rexec/internal/safety"
)

func TestReviewArtifactCanonicalBasename(t *testing.T) {
	for _, directory := range []bool{false, true} {
		t.Run(fmt.Sprintf("directory=%t", directory), func(t *testing.T) {
			if _, err := osexec.LookPath(DefaultRsyncPath); err != nil {
				t.Fatalf("rsync required for destination regression: %v", err)
			}
			local, remote := t.TempDir(), t.TempDir()
			canonical := filepath.Join(remote, "build", "versioned")
			if directory {
				writeFile(t, filepath.Join(canonical, "payload.txt"), "artifact bytes")
			} else {
				writeFile(t, canonical, "artifact bytes")
			}
			if err := os.Symlink(canonical, filepath.Join(remote, "latest")); err != nil {
				t.Fatal(err)
			}
			s := &Syncer{LocalRoot: local, RemoteWorktree: remote}
			for iteration := range 2 {
				if directory && iteration == 1 {
					writeFile(t, filepath.Join(local, "latest", "local-only.txt"), "keep")
				}
				if err := s.Pull(t.Context(), []string{"latest"}, ""); err != nil {
					t.Fatalf("Pull(latest): %v", err)
				}
				payload := filepath.Join(local, "latest")
				if directory {
					payload = filepath.Join(payload, "payload.txt")
				}
				got, err := os.ReadFile(payload) // #nosec G304 -- fixed artifact name under this test's temporary destination.
				if err != nil || string(got) != "artifact bytes" {
					t.Fatalf("Pull(latest) payload = %q, error = %v, want artifact bytes at %s", got, err, payload)
				}
				if directory && iteration == 1 {
					got, err := os.ReadFile(filepath.Join(local, "latest", "local-only.txt")) // #nosec G304 -- fixed fixture name under this test's temporary destination.
					if err != nil || string(got) != "keep" {
						t.Errorf("Pull(latest) local-only payload = %q, error = %v, want keep", got, err)
					}
				}
			}
			if _, err := os.Lstat(filepath.Join(local, "versioned")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("Pull(latest) canonical basename exists, stat error = %v, want absent", err)
			}
		})
	}
}

func TestPullRenamedRemoteArtifact(t *testing.T) {
	for _, directory := range []bool{false, true} {
		t.Run(fmt.Sprintf("directory=%t", directory), func(t *testing.T) {
			f := &fakeRunner{passes: []pass{{code: 23}}}
			s, local := newPullSyncer(t, f)
			s.ResolveRemotePath = func(context.Context, string, string) (string, error) {
				return "/srv/rexec/wt/versioned", nil
			}
			s.RemoteArtifactIsDir = func(_ context.Context, root, relative string) (bool, error) {
				if root != s.RemoteWorktree || relative != "latest" {
					t.Fatalf("artifact type inputs = (%q, %q), want worktree and requested relative path", root, relative)
				}
				return directory, nil
			}
			if err := s.Pull(t.Context(), []string{"latest"}, ""); err == nil {
				t.Fatal("Pull(latest) with partial transfer = nil, want error")
			}
			argv := f.calls[0]
			wantSource, wantDest := "worker:/srv/rexec/wt/versioned", filepath.Join(local, "latest")
			if directory {
				wantSource += "/"
				wantDest += "/"
			}
			if got := argv[len(argv)-2:]; !slices.Equal(got, []string{wantSource, wantDest}) {
				t.Errorf("Pull(latest) operands = %q, want %q", got, []string{wantSource, wantDest})
			}
			if slices.Contains(argv, "--delete") {
				t.Errorf("Pull(latest) argv = %q, want no deletion", argv)
			}
		})
	}
}

func TestPullRenamedFileRejectsDirectoryDestination(t *testing.T) {
	f := &fakeRunner{}
	s, local := newPullSyncer(t, f)
	s.ResolveRemotePath = func(context.Context, string, string) (string, error) {
		return "/srv/rexec/wt/versioned", nil
	}
	s.RemoteArtifactIsDir = func(context.Context, string, string) (bool, error) {
		return false, nil
	}
	if err := os.Mkdir(filepath.Join(local, "latest"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := s.Pull(t.Context(), []string{"latest"}, ""); err == nil || len(f.calls) != 0 {
		t.Errorf("Pull(latest file into directory) = %v, rsync calls = %d, want error and zero calls", err, len(f.calls))
	}
}

func TestReviewArtifactOrdinaryDestinations(t *testing.T) {
	if _, err := osexec.LookPath(DefaultRsyncPath); err != nil {
		t.Fatalf("rsync required for destination mapping: %v", err)
	}
	local, remote := t.TempDir(), t.TempDir()
	writeFile(t, filepath.Join(remote, "out", "file.txt"), "file bytes")
	writeFile(t, filepath.Join(remote, "dist", "nested", "file.txt"), "directory bytes")
	writeFile(t, filepath.Join(local, "dist", "local-only.txt"), "local bytes")
	s := &Syncer{LocalRoot: filepath.Join(local, "ignored"), RemoteWorktree: remote}
	for range 2 {
		if err := s.Pull(t.Context(), []string{"out/file.txt/", "dist/"}, local); err != nil {
			t.Fatalf("Pull(out/file.txt/, dist/, explicit root): %v", err)
		}
	}
	for relative, want := range map[string]string{
		"out/file.txt":         "file bytes",
		"dist/nested/file.txt": "directory bytes",
		"dist/local-only.txt":  "local bytes",
	} {
		got, err := os.ReadFile(filepath.Join(local, relative)) // #nosec G304 -- relative names are test literals under a private temporary destination.
		if err != nil || string(got) != want {
			t.Errorf("Pull payload %s = %q, error = %v, want %q", relative, got, err, want)
		}
	}
	if _, err := os.Lstat(filepath.Join(local, "dist", "dist")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Pull(dist/) nested dist exists, stat error = %v, want absent", err)
	}
}

func newPullSyncer(t *testing.T, f *fakeRunner) (*Syncer, string) {
	t.Helper()
	root := t.TempDir()
	return &Syncer{
		Host:           "worker",
		LocalRoot:      root,
		RemoteWorktree: "/srv/rexec/wt",
		Run:            f.run,
		ResolveRemotePath: func(_ context.Context, remoteRoot, relative string) (string, error) {
			return path.Join(remoteRoot, relative), nil
		},
	}, root
}

func TestPullBuildsReverseArgs(t *testing.T) {
	t.Parallel()

	f := &fakeRunner{passes: []pass{{}}}
	s, root := newPullSyncer(t, f)

	if err := s.Pull(t.Context(), []string{"reports/coverage.xml"}, ""); err != nil {
		t.Fatalf("Pull: %v", err)
	}
	if len(f.calls) != 1 {
		t.Fatalf("rsync invocations = %d, want 1", len(f.calls))
	}

	argv := f.calls[0]
	wantSource := "worker:/srv/rexec/wt/reports/coverage.xml"
	wantDest := filepath.Join(root, "reports") + "/"
	if got := argv[len(argv)-2]; got != wantSource {
		t.Errorf("source = %q, want %q", got, wantSource)
	}
	// The destination is the parent directory, trailing-slashed, so files and
	// directories behave identically.
	if got := argv[len(argv)-1]; got != wantDest {
		t.Errorf("dest = %q, want %q", got, wantDest)
	}
	if slices.Contains(argv, "--delete") {
		t.Errorf("pull must not delete: %q", argv)
	}
}

// A pull creates the local parent directory, so a first-ever artifact retrieval
// does not fail merely because reports/ has never existed locally.
func TestPullCreatesParentDirectories(t *testing.T) {
	t.Parallel()

	f := &fakeRunner{passes: []pass{{}}}
	s, root := newPullSyncer(t, f)

	if err := s.Pull(t.Context(), []string{"a/b/c/artifact.bin"}, ""); err != nil {
		t.Fatalf("Pull: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "a", "b", "c")); err != nil {
		t.Errorf("parent directory not created: %v", err)
	}
}

func TestPullTrailingSlashIsNormalized(t *testing.T) {
	t.Parallel()

	f := &fakeRunner{passes: []pass{{}}}
	s, root := newPullSyncer(t, f)

	if err := s.Pull(t.Context(), []string{"dist/"}, ""); err != nil {
		t.Fatalf("Pull: %v", err)
	}
	argv := f.calls[0]
	// The source must lose its trailing slash (rsync would nest the directory's
	// contents into the parent instead of the directory itself).
	if got := argv[len(argv)-2]; got != "worker:/srv/rexec/wt/dist" {
		t.Errorf("source = %q, want %q", got, "worker:/srv/rexec/wt/dist")
	}
	if got := argv[len(argv)-1]; got != root+"/" {
		t.Errorf("dest = %q, want %q", got, root+"/")
	}
}

func TestPullUsesExplicitDestRoot(t *testing.T) {
	t.Parallel()

	f := &fakeRunner{passes: []pass{{}}}
	s, _ := newPullSyncer(t, f)
	other := t.TempDir()

	if err := s.Pull(t.Context(), []string{"dist"}, other); err != nil {
		t.Fatalf("Pull: %v", err)
	}
	if got := f.calls[0][len(f.calls[0])-1]; got != other+"/" {
		t.Errorf("dest = %q, want %q", got, other+"/")
	}
}

func TestPullLocalMode(t *testing.T) {
	t.Parallel()

	f := &fakeRunner{passes: []pass{{}}}
	s, _ := newPullSyncer(t, f)
	s.Host = ""
	remote := t.TempDir()
	writeFile(t, filepath.Join(remote, "dist"), "artifact")
	s.RemoteWorktree = remote

	if err := s.Pull(t.Context(), []string{"dist"}, ""); err != nil {
		t.Fatalf("Pull: %v", err)
	}
	if got := f.calls[0][len(f.calls[0])-2]; got != filepath.Join(remote, "dist") {
		t.Errorf("source = %q, want an unprefixed local path", got)
	}
}

func TestPullRequiresRemoteResolver(t *testing.T) {
	t.Parallel()

	f := &fakeRunner{}
	s, _ := newPullSyncer(t, f)
	s.ResolveRemotePath = nil

	err := s.Pull(t.Context(), []string{"dist"}, "")
	if err == nil || !strings.Contains(err.Error(), "remote artifact resolver is required") {
		t.Fatalf("Pull error = %v, want missing resolver failure", err)
	}
	if len(f.calls) != 0 {
		t.Fatalf("rsync invocations = %d, want 0", len(f.calls))
	}
}

func TestPullUsesCanonicalRemoteSource(t *testing.T) {
	t.Parallel()

	f := &fakeRunner{passes: []pass{{}}}
	s, _ := newPullSyncer(t, f)
	s.ResolveRemotePath = func(_ context.Context, root, relative string) (string, error) {
		if root != "/srv/rexec/wt" || relative != "reports/result.txt" {
			t.Fatalf("resolver inputs = (%q, %q)", root, relative)
		}
		return "/canonical/rexec/wt/reports/result.txt", nil
	}

	if err := s.Pull(t.Context(), []string{"reports/result.txt"}, ""); err != nil {
		t.Fatalf("Pull: %v", err)
	}
	if got := f.calls[0][len(f.calls[0])-2]; got != "worker:/canonical/rexec/wt/reports/result.txt" {
		t.Errorf("source = %q, want canonical remote source", got)
	}
}

func TestPullRejectsRemoteResolverFailure(t *testing.T) {
	t.Parallel()

	f := &fakeRunner{}
	s, _ := newPullSyncer(t, f)
	s.ResolveRemotePath = func(context.Context, string, string) (string, error) {
		return "", fmt.Errorf("candidate escaped: %w", safety.ErrEscapesRoot)
	}

	err := s.Pull(t.Context(), []string{"linked/secret"}, "")
	if !errors.Is(err, safety.ErrEscapesRoot) {
		t.Fatalf("Pull error = %v, want ErrEscapesRoot", err)
	}
	if len(f.calls) != 0 {
		t.Fatalf("rsync invocations = %d, want 0", len(f.calls))
	}
}

func TestPullLocalModeRejectsRemoteSymlinkEscape(t *testing.T) {
	t.Parallel()

	remote, outside := t.TempDir(), t.TempDir()
	writeFile(t, filepath.Join(outside, "secret.txt"), "not an artifact")
	if err := os.Symlink(outside, filepath.Join(remote, "linked")); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	f := &fakeRunner{}
	s, _ := newPullSyncer(t, f)
	s.Host = ""
	s.RemoteWorktree = remote
	err := s.Pull(t.Context(), []string{"linked/secret.txt"}, "")
	if !errors.Is(err, safety.ErrEscapesRoot) {
		t.Fatalf("Pull error = %v, want ErrEscapesRoot", err)
	}
	if len(f.calls) != 0 {
		t.Fatalf("rsync invocations = %d, want 0", len(f.calls))
	}
}

func TestPullRejectsLocalParentSymlink(t *testing.T) {
	t.Parallel()

	f := &fakeRunner{}
	s, root := newPullSyncer(t, f)
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "reports")); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	err := s.Pull(t.Context(), []string{"reports/result.txt"}, "")
	if err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Fatalf("Pull error = %v, want symlink rejection", err)
	}
	if len(f.calls) != 0 {
		t.Fatalf("rsync invocations = %d, want 0", len(f.calls))
	}
	if _, statErr := os.Stat(filepath.Join(outside, "result.txt")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("outside result stat error = %v, want not-exist", statErr)
	}
}

// Spec §13.1: paths escaping the workspace are rejected before rsync runs.
func TestPullRejectsUnsafePaths(t *testing.T) {
	t.Parallel()

	for _, bad := range []string{"/etc/passwd", "../outside", "dist/../../etc", ".", ""} {
		f := &fakeRunner{}
		s, _ := newPullSyncer(t, f)

		err := s.Pull(t.Context(), []string{bad}, "")
		if err == nil {
			t.Errorf("Pull(%q) = nil error, want rejection", bad)
			continue
		}
		if !errors.Is(err, safety.ErrEscapesRoot) && !errors.Is(err, safety.ErrEmptyPath) {
			t.Errorf("Pull(%q) error = %v, want a safety rejection", bad, err)
		}
		if len(f.calls) != 0 {
			t.Errorf("Pull(%q) invoked rsync %d times, want 0", bad, len(f.calls))
		}
	}
}

// Spec §18.7: every requested artifact is attempted and every failure reported.
func TestPullReportsAllFailures(t *testing.T) {
	t.Parallel()

	f := &fakeRunner{passes: []pass{{code: 23}, {}, {code: 3}}}
	s, _ := newPullSyncer(t, f)

	err := s.Pull(t.Context(), []string{"first", "second", "third"}, "")
	if err == nil {
		t.Fatal("Pull = nil error, want failures")
	}
	if len(f.calls) != 3 {
		t.Errorf("rsync invocations = %d, want 3 (all paths attempted)", len(f.calls))
	}

	msg := err.Error()
	for _, want := range []string{`"first"`, `"third"`} {
		if !strings.Contains(msg, want) {
			t.Errorf("error %q must name the failed path %s", msg, want)
		}
	}
	if strings.Contains(msg, `"second"`) {
		t.Errorf("error %q must not name the path that succeeded", msg)
	}

	if _, ok := errors.AsType[*PullError](err); !ok {
		t.Fatalf("error = %v, want a *PullError", err)
	}
	if code, ok := ExitCode(err); !ok || code != 23 {
		t.Errorf("ExitCode = (%d, %v), want the first failure's rsync status", code, ok)
	}
}

// A partial artifact transfer is a failure: the caller asked for the artifact.
func TestPullTreatsPartialTransferAsFailure(t *testing.T) {
	t.Parallel()

	for _, code := range []int{exitPartialTransfer, exitVanishedSource} {
		f := &fakeRunner{passes: []pass{{code: code}}}
		s, _ := newPullSyncer(t, f)
		if err := s.Pull(t.Context(), []string{"dist"}, ""); err == nil {
			t.Errorf("exit %d: Pull = nil error, want failure", code)
		}
	}
}

func TestPullStartFailure(t *testing.T) {
	t.Parallel()

	startErr := &exec.StartError{Argv: []string{"rsync"}, Err: errors.New("not found")}
	f := &fakeRunner{passes: []pass{{code: exec.ExitStartFailure, err: startErr}}}
	s, _ := newPullSyncer(t, f)

	if err := s.Pull(t.Context(), []string{"dist"}, ""); !exec.IsStartFailure(err) {
		t.Fatalf("Pull error = %v, want a start failure", err)
	}
}

func TestPullNoPathsIsNoOp(t *testing.T) {
	t.Parallel()

	f := &fakeRunner{}
	s, _ := newPullSyncer(t, f)
	if err := s.Pull(t.Context(), nil, ""); err != nil {
		t.Fatalf("Pull(nil) = %v, want nil", err)
	}
	if len(f.calls) != 0 {
		t.Errorf("rsync invocations = %d, want 0", len(f.calls))
	}
}
