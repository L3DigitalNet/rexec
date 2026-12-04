package sync

import (
	"context"
	"errors"
	"fmt"
	"io"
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
			s.ResolveRemotePaths = func(_ context.Context, root string, relatives []string) (PullResolution, error) {
				if root != s.RemoteWorktree || !slices.Equal(relatives, []string{"latest"}) {
					t.Fatalf("resolution inputs = (%q, %q), want worktree and requested relative path", root, relatives)
				}
				return PullResolution{Root: root, Paths: []ResolvedPull{{Canonical: "/srv/rexec/wt/versioned", IsDir: directory}}}, nil
			}
			if err := s.Pull(t.Context(), []string{"latest"}, ""); err == nil {
				t.Fatal("Pull(latest) with partial transfer = nil, want error")
			}
			// A renamed path is aliased (D-011): its own per-path transfer, no
			// shared transfer, and no attribution retry after its failure.
			if len(f.calls) != 1 {
				t.Fatalf("rsync invocations = %d, want 1", len(f.calls))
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
	s.ResolveRemotePaths = func(_ context.Context, root string, _ []string) (PullResolution, error) {
		return PullResolution{Root: root, Paths: []ResolvedPull{{Canonical: "/srv/rexec/wt/versioned"}}}, nil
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
		ResolveRemotePaths: func(_ context.Context, remoteRoot string, relatives []string) (PullResolution, error) {
			res := PullResolution{Root: remoteRoot}
			for _, relative := range relatives {
				res.Paths = append(res.Paths, ResolvedPull{Canonical: path.Join(remoteRoot, relative)})
			}
			return res, nil
		},
	}, root
}

// listing records the --files-from list of each transfer the wrapped
// fakeRunner sees, in call order; a per-path transfer records "".
type listing struct {
	*fakeRunner
	lists []string
}

func (l *listing) run(ctx context.Context, c exec.Cmd) (string, int, error) {
	var list []byte
	if c.Stdin != nil {
		var err error
		if list, err = io.ReadAll(c.Stdin); err != nil {
			return "", -1, err
		}
	}
	l.lists = append(l.lists, string(list))
	return l.fakeRunner.run(ctx, c)
}

func TestPullBuildsReverseArgs(t *testing.T) {
	t.Parallel()

	f := &fakeRunner{passes: []pass{{}}}
	l := &listing{fakeRunner: f}
	s, root := newPullSyncer(t, f)
	s.Run = l.run

	if err := s.Pull(t.Context(), []string{"reports/coverage.xml"}, ""); err != nil {
		t.Fatalf("Pull: %v", err)
	}
	if len(f.calls) != 1 {
		t.Fatalf("rsync invocations = %d, want 1", len(f.calls))
	}

	// A direct path rides the shared transfer (D-010): canonical root and
	// destination root, both trailing-slashed, with the path listed relative
	// to them, so it lands where the per-path parent pairing put it.
	argv := f.calls[0]
	want := []string{DefaultRsyncPath, "-rlptD", "-s", "--no-implied-dirs", "--from0", "--files-from=-", "--", "worker:/srv/rexec/wt/", root + "/"}
	if !slices.Equal(argv, want) {
		t.Errorf("argv = %q, want %q", argv, want)
	}
	if got := l.lists[0]; got != "reports/coverage.xml\x00" {
		t.Errorf("files-from list = %q, want the requested relative path", got)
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
	l := &listing{fakeRunner: f}
	s, root := newPullSyncer(t, f)
	s.Run = l.run

	if err := s.Pull(t.Context(), []string{"dist/"}, ""); err != nil {
		t.Fatalf("Pull: %v", err)
	}
	argv := f.calls[0]
	// The listed path must lose its trailing slash: it names the directory
	// itself, which lands at <root>/dist, rather than its contents.
	if got := l.lists[0]; got != "dist\x00" {
		t.Errorf("files-from list = %q, want %q", got, "dist\x00")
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
	canonicalRemote, err := filepath.EvalSymlinks(remote)
	if err != nil {
		t.Fatal(err)
	}
	if got := f.calls[0][len(f.calls[0])-2]; got != canonicalRemote+"/" {
		t.Errorf("source = %q, want the unprefixed local canonical root %q", got, canonicalRemote+"/")
	}
}

func TestPullRequiresRemoteResolver(t *testing.T) {
	t.Parallel()

	f := &fakeRunner{}
	s, _ := newPullSyncer(t, f)
	s.ResolveRemotePaths = nil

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
	l := &listing{fakeRunner: f}
	s, _ := newPullSyncer(t, f)
	s.Run = l.run
	s.ResolveRemotePaths = func(_ context.Context, root string, relatives []string) (PullResolution, error) {
		if root != "/srv/rexec/wt" || !slices.Equal(relatives, []string{"reports/result.txt"}) {
			t.Fatalf("resolver inputs = (%q, %q)", root, relatives)
		}
		return PullResolution{Root: "/canonical/rexec/wt", Paths: []ResolvedPull{{Canonical: "/canonical/rexec/wt/reports/result.txt"}}}, nil
	}

	if err := s.Pull(t.Context(), []string{"reports/result.txt"}, ""); err != nil {
		t.Fatalf("Pull: %v", err)
	}
	// The source is the canonical root the resolver reported, never the
	// configured worktree spelling, with the path listed relative to it.
	if got := f.calls[0][len(f.calls[0])-2]; got != "worker:/canonical/rexec/wt/" {
		t.Errorf("source = %q, want canonical remote root", got)
	}
	if got := l.lists[0]; got != "reports/result.txt\x00" {
		t.Errorf("files-from list = %q, want the canonical relative path", got)
	}
}

func TestPullRejectsRemoteResolverFailure(t *testing.T) {
	t.Parallel()

	f := &fakeRunner{}
	s, _ := newPullSyncer(t, f)
	s.ResolveRemotePaths = func(_ context.Context, root string, _ []string) (PullResolution, error) {
		return PullResolution{Root: root, Paths: []ResolvedPull{{Err: fmt.Errorf("candidate escaped: %w", safety.ErrEscapesRoot)}}}, nil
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

	// The shared transfer fails, so the attribution pass retries each of its
	// paths once and only those retries decide each path's outcome.
	f := &fakeRunner{passes: []pass{{code: 23}, {code: 23}, {}, {code: 3}}}
	s, _ := newPullSyncer(t, f)

	err := s.Pull(t.Context(), []string{"first", "second", "third"}, "")
	if err == nil {
		t.Fatal("Pull = nil error, want failures")
	}
	if len(f.calls) != 4 {
		t.Errorf("rsync invocations = %d, want 4 (shared transfer, then every path attempted once)", len(f.calls))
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
		f := &fakeRunner{passes: []pass{{code: code}, {code: code}}}
		s, _ := newPullSyncer(t, f)
		if err := s.Pull(t.Context(), []string{"dist"}, ""); err == nil {
			t.Errorf("exit %d: Pull = nil error, want failure", code)
		}
	}
}

func TestPullStartFailure(t *testing.T) {
	t.Parallel()

	startErr := &exec.StartError{Argv: []string{"rsync"}, Err: errors.New("not found")}
	f := &fakeRunner{passes: []pass{{code: exec.ExitStartFailure, err: startErr}, {code: exec.ExitStartFailure, err: startErr}}}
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
