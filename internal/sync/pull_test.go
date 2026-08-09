package sync

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/L3DigitalNet/remote-execution/internal/exec"
	"github.com/L3DigitalNet/remote-execution/internal/safety"
)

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

	var pe *PullError
	if !errors.As(err, &pe) {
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
