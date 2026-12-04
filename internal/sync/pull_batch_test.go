package sync

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	osexec "os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	stdsync "sync"
	"testing"
	"time"

	"github.com/L3DigitalNet/rexec/internal/exec"
	"github.com/L3DigitalNet/rexec/internal/safety"
)

// PV-T7-001 (spec FR-041, D-024, EC-041 to EC-043). The oracle for every
// placement assertion is releasedPull, a verbatim local-mode copy of the
// per-path retrieval this package shipped before batching: whatever bytes,
// types, and locations it produces for a request set, the batched Pull must
// produce too.

func requirePullRsync(t *testing.T) {
	t.Helper()
	if _, err := osexec.LookPath(DefaultRsyncPath); err != nil {
		t.Fatalf("rsync required for batched pull parity: %v", err)
	}
}

// releasedPull is the per-path retrieval as released at rev-321, restricted
// to local mode: validate, resolve, prepare the destination, then one rsync
// per path, with the exact type-aware destination only when canonicalization
// renamed the basename. It deliberately shares nothing with the new Pull but
// the unchanged preparePullDestination and BuildPullArgs, so a regression in
// the batched path cannot also move the oracle.
func releasedPull(t *testing.T, remoteRoot, destRoot string, requests []string) map[string]error {
	t.Helper()
	failures := map[string]error{}
	for _, requested := range requests {
		if err := releasedPullOne(t.Context(), remoteRoot, destRoot, requested); err != nil {
			failures[requested] = err
		}
	}
	return failures
}

func releasedPullOne(ctx context.Context, remoteRoot, destRoot, requested string) error {
	rel, err := safety.ValidateRelativeArtifact(requested)
	if err != nil {
		return err
	}
	root, err := filepath.EvalSymlinks(remoteRoot)
	if err != nil {
		return err
	}
	sourcePath, err := filepath.EvalSymlinks(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		return err
	}
	if inside, relErr := filepath.Rel(root, sourcePath); relErr != nil || inside == "." || strings.HasPrefix(inside, "..") {
		return fmt.Errorf("artifact %q resolves outside remote worktree: %w", rel, safety.ErrEscapesRoot)
	}
	source := sourcePath
	localTarget := filepath.Join(destRoot, filepath.FromSlash(rel))
	parent, err := preparePullDestination(destRoot, localTarget)
	if err != nil {
		return err
	}
	destination := withTrailingSlash(parent)
	if path.Base(sourcePath) != path.Base(rel) {
		info, statErr := os.Stat(sourcePath)
		if statErr != nil {
			return statErr
		}
		destination = localTarget
		if info.IsDir() {
			source = withTrailingSlash(source)
			destination = withTrailingSlash(localTarget)
		} else if local, lstatErr := os.Lstat(localTarget); lstatErr == nil && local.IsDir() {
			return fmt.Errorf("artifact file destination %s is a directory", localTarget)
		}
	}
	argv := BuildPullArgs(DefaultRsyncPath, source, destination, nil)
	_, code, err := exec.Output(ctx, exec.Cmd{Argv: argv, Stderr: io.Discard})
	if err != nil {
		return err
	}
	if code != 0 {
		return &RsyncError{Argv: argv, Code: code}
	}
	return nil
}

// treeEntry is one local filesystem entry as a parity snapshot sees it.
// Only regular-file mtimes are compared. The directories Pull creates for
// parents are stamped with the moment of creation in each run, and rsync
// leaves a symlink's own mtime at creation time unless the receiver supports
// setting it, so neither is a property either implementation controls.
type treeEntry struct {
	Kind    string
	Perm    fs.FileMode
	Payload string
	ModTime time.Time
}

func snapshotTree(t *testing.T, root string) map[string]treeEntry {
	t.Helper()
	entries := map[string]treeEntry{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(root, p)
		if err != nil || rel == "." {
			return err
		}
		info, err := os.Lstat(p)
		if err != nil {
			return err
		}
		entry := treeEntry{Perm: info.Mode().Perm()}
		switch {
		case info.Mode()&fs.ModeSymlink != 0:
			entry.Kind = "symlink"
			entry.Payload, err = os.Readlink(p)
		case info.IsDir():
			entry.Kind = "dir"
		default:
			entry.Kind = "file"
			var data []byte
			data, err = os.ReadFile(p) // #nosec G304 G122 -- p is a regular file walked inside this test's private temporary destination; nothing else writes there.
			entry.Payload = string(data)
			entry.ModTime = info.ModTime()
		}
		entries[filepath.ToSlash(rel)] = entry
		return err
	})
	if err != nil {
		t.Fatalf("snapshot %s: %v", root, err)
	}
	return entries
}

func diffTrees(t *testing.T, label string, want, got map[string]treeEntry) {
	t.Helper()
	for name, w := range want {
		g, ok := got[name]
		if !ok {
			t.Errorf("%s: %s missing, want %+v", label, name, w)
			continue
		}
		if g.Kind != w.Kind || g.Perm != w.Perm || g.Payload != w.Payload || !g.ModTime.Equal(w.ModTime) {
			t.Errorf("%s: %s = %+v, want %+v", label, name, g, w)
		}
	}
	for name, g := range got {
		if _, ok := want[name]; !ok {
			t.Errorf("%s: unexpected %s = %+v", label, name, g)
		}
	}
}

// pastTime is a fixed source mtime, so a preserved time is distinguishable
// from one rsync or the test stamped at run time.
var pastTime = time.Date(2001, 2, 3, 4, 5, 6, 0, time.UTC)

func writeFixture(t *testing.T, p, content string, perm fs.FileMode) {
	t.Helper()
	writeFile(t, p, content)
	if err := os.Chmod(p, perm); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, pastTime, pastTime); err != nil {
		t.Fatal(err)
	}
}

func symlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

// parityRequests covers every FR-041 acceptance shape. The comment on each
// names the class D-011 must give it; batchedDirect is the subset that must
// ride the shared transfer.
var parityRequests = []string{
	"out/file.txt",          // direct file under a pre-existing local directory
	"dist/",                 // direct directory, merged over local-only content
	"latest",                // aliased: renamed final-component symlink to a file
	"latestdir",             // aliased: renamed final-component symlink to a directory
	"alias/inner.txt",       // aliased: ancestor symlink resolving inside the root
	"nest",                  // aliased: prefix of the next request (EC-041)
	"nest/sub/x.txt",        // aliased: prefixed by the previous request
	"dup.txt",               // aliased: duplicate request (EC-041)
	"dup.txt",               // aliased: the duplicate itself
	"with space/a file.txt", // direct: spaces in every component
	"-dash.txt",             // direct: leading hyphen, file
	"-dashdir",              // direct: leading hyphen, directory
	"deep/a/b/c.txt",        // direct: parents created locally
}

var batchedDirect = []string{"out/file.txt", "dist", "with space/a file.txt", "-dash.txt", "-dashdir", "deep/a/b/c.txt"}

const parityAliasedTransfers = 7

func buildParityRemote(t *testing.T) string {
	t.Helper()
	remote := t.TempDir()
	writeFixture(t, filepath.Join(remote, "out", "file.txt"), "file bytes", 0o640)
	writeFixture(t, filepath.Join(remote, "dist", "nested", "file.txt"), "directory bytes", 0o644)
	symlink(t, "nested/file.txt", filepath.Join(remote, "dist", "link"))
	writeFixture(t, filepath.Join(remote, "build", "versioned.txt"), "renamed file bytes", 0o600)
	symlink(t, "build/versioned.txt", filepath.Join(remote, "latest"))
	writeFixture(t, filepath.Join(remote, "build", "vdir", "payload.txt"), "renamed dir bytes", 0o644)
	symlink(t, "build/vdir", filepath.Join(remote, "latestdir"))
	writeFixture(t, filepath.Join(remote, "real", "inner.txt"), "alias bytes", 0o644)
	symlink(t, "real", filepath.Join(remote, "alias"))
	writeFixture(t, filepath.Join(remote, "nest", "y.txt"), "nest y", 0o644)
	writeFixture(t, filepath.Join(remote, "nest", "sub", "x.txt"), "nest x", 0o644)
	writeFixture(t, filepath.Join(remote, "dup.txt"), "dup bytes", 0o644)
	writeFixture(t, filepath.Join(remote, "with space", "a file.txt"), "space bytes", 0o644)
	writeFixture(t, filepath.Join(remote, "-dash.txt"), "dash bytes", 0o644)
	writeFixture(t, filepath.Join(remote, "-dashdir", "z.txt"), "dashdir bytes", 0o644)
	writeFixture(t, filepath.Join(remote, "deep", "a", "b", "c.txt"), "deep bytes", 0o644)
	for _, dir := range []string{"dist", "dist/nested", "build/vdir", "nest", "nest/sub", "-dashdir"} {
		if err := os.Chmod(filepath.Join(remote, dir), 0o750); err != nil { // #nosec G302 -- fixture directories need a mode distinct from the 0700 Pull creates.
			t.Fatal(err)
		}
	}
	return remote
}

// seedParityLocal gives both destinations the same pre-existing state: a
// local-only file a directory pull must merge around rather than delete.
func seedParityLocal(t *testing.T) string {
	t.Helper()
	local := t.TempDir()
	writeFixture(t, filepath.Join(local, "dist", "local-only.txt"), "local bytes", 0o600)
	if err := os.MkdirAll(filepath.Join(local, "out"), 0o750); err != nil {
		t.Fatal(err)
	}
	return local
}

// recordedCall is one rsync invocation and the --files-from list it read.
type recordedCall struct {
	argv  []string
	stdin []byte
}

// recordingRunner runs the real rsync and records each invocation. before,
// when set, runs ahead of call n (0-based) and may alter the source tree or
// cancel the context.
type recordingRunner struct {
	mu     stdsync.Mutex
	calls  []recordedCall
	before func(n int)
}

func (r *recordingRunner) run(ctx context.Context, c exec.Cmd) (string, int, error) {
	var stdin []byte
	if c.Stdin != nil {
		var err error
		if stdin, err = io.ReadAll(c.Stdin); err != nil {
			return "", -1, err
		}
		c.Stdin = bytes.NewReader(stdin)
	}
	r.mu.Lock()
	n := len(r.calls)
	r.calls = append(r.calls, recordedCall{argv: slices.Clone(c.Argv), stdin: stdin})
	r.mu.Unlock()
	if r.before != nil {
		r.before(n)
	}
	return exec.Output(ctx, c)
}

func (r *recordingRunner) sharedLists() [][]string {
	var lists [][]string
	for _, call := range r.calls {
		if slices.Contains(call.argv, "--files-from=-") {
			lists = append(lists, strings.Split(strings.TrimSuffix(string(call.stdin), "\x00"), "\x00"))
		}
	}
	return lists
}

// fakeWorkerShell is an rsync remote shell that counts sessions and runs the
// remote rsync locally: rsync invokes it as `SHELL HOST rsync --server ...`.
// It lets a hosted Syncer move real bytes through real rsync while every
// worker session it would open is observable.
const fakeWorkerShell = `#!/bin/sh
printf 'session\n' >> "$0.log"
shift
exec "$@"
`

// hostedPullSyncer is a hosted Syncer whose sessions are all countable: the
// resolution hook resolves locally the way remote.Client.ResolveManyUnderRoot
// does on the worker, and rsync reaches the "worker" through fakeWorkerShell.
type hostedPullSyncer struct {
	*Syncer
	runner       *recordingRunner
	shellLog     string
	resolutions  int
	afterResolve func()
}

func newHostedPullSyncer(t *testing.T, remote, local string) *hostedPullSyncer {
	t.Helper()
	shell := filepath.Join(t.TempDir(), "worker-shell")
	if err := os.WriteFile(shell, []byte(fakeWorkerShell), 0o700); err != nil { // #nosec G306 -- the fake remote shell must be executable.
		t.Fatal(err)
	}
	h := &hostedPullSyncer{runner: &recordingRunner{}, shellLog: shell + ".log"}
	h.Syncer = &Syncer{
		Host:           "worker",
		LocalRoot:      local,
		RemoteWorktree: remote,
		RemoteShell:    []string{shell},
		Stderr:         io.Discard,
		Run:            h.runner.run,
		ResolveRemotePaths: func(_ context.Context, root string, rels []string) (PullResolution, error) {
			h.resolutions++
			res := localResolution(t, root, rels)
			if h.afterResolve != nil {
				h.afterResolve()
			}
			return res, nil
		},
	}
	return h
}

// localResolution answers like the worker-side batch resolver: per-path
// `realpath -e` containment below the canonical root, with the type.
func localResolution(t *testing.T, root string, rels []string) PullResolution {
	t.Helper()
	canonicalRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatalf("resolve fixture root: %v", err)
	}
	res := PullResolution{Root: canonicalRoot, Paths: make([]ResolvedPull, len(rels))}
	for i, rel := range rels {
		canonical, err := filepath.EvalSymlinks(filepath.Join(canonicalRoot, rel))
		if err != nil {
			res.Paths[i].Err = err
			continue
		}
		if !strings.HasPrefix(canonical, canonicalRoot+"/") {
			res.Paths[i].Err = fmt.Errorf("refusing path outside %s: %w", canonicalRoot, safety.ErrEscapesRoot)
			continue
		}
		info, err := os.Stat(canonical)
		if err != nil {
			res.Paths[i].Err = err
			continue
		}
		res.Paths[i] = ResolvedPull{Canonical: canonical, IsDir: info.IsDir()}
	}
	return res
}

// sessions is every worker session the retrieval opened: the one resolution
// round trip per hook call plus one per rsync that reached the worker shell.
func (h *hostedPullSyncer) sessions(t *testing.T) int {
	t.Helper()
	data, err := os.ReadFile(h.shellLog)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	return h.resolutions + strings.Count(string(data), "session\n")
}

func pullErrors(err error) []*PullError {
	var out []*PullError
	if err == nil {
		return nil
	}
	joined, ok := err.(interface{ Unwrap() []error })
	if !ok {
		if pe, isPull := errors.AsType[*PullError](err); isPull {
			return []*PullError{pe}
		}
		return nil
	}
	for _, e := range joined.Unwrap() {
		if pe, isPull := errors.AsType[*PullError](e); isPull {
			out = append(out, pe)
		}
	}
	return out
}

func pullErrorPaths(err error) []string {
	var paths []string
	for _, pe := range pullErrors(err) {
		paths = append(paths, pe.Path)
	}
	return paths
}

// Byte-, type-, and placement-parity with the released per-path retrieval for
// every FR-041 shape, in local mode and through a hosted worker shell.
func TestPullBatchMatchesPerPathRetrieval(t *testing.T) {
	requirePullRsync(t)
	remote := buildParityRemote(t)

	reference := seedParityLocal(t)
	if failures := releasedPull(t, remote, reference, parityRequests); len(failures) != 0 {
		t.Fatalf("released per-path retrieval failed: %v", failures)
	}
	want := snapshotTree(t, reference)

	// The oracle itself must show the semantics under test, or parity with it
	// would prove nothing.
	for name, kind := range map[string]string{
		"latest": "file", "latestdir": "dir", "alias": "dir", "alias/inner.txt": "file",
		"dist/local-only.txt": "file", "dist/link": "symlink", "-dashdir/z.txt": "file",
	} {
		if want[name].Kind != kind {
			t.Fatalf("reference %s kind = %q, want %q", name, want[name].Kind, kind)
		}
	}
	if _, ok := want["versioned.txt"]; ok {
		t.Fatal("reference placed the canonical basename versioned.txt")
	}

	t.Run("local", func(t *testing.T) {
		local := seedParityLocal(t)
		runner := &recordingRunner{}
		s := &Syncer{LocalRoot: local, RemoteWorktree: remote, Stderr: io.Discard, Run: runner.run}
		if err := s.Pull(t.Context(), parityRequests, ""); err != nil {
			t.Fatalf("batched Pull: %v", err)
		}
		diffTrees(t, "local-mode batched vs released", want, snapshotTree(t, local))
		if lists := runner.sharedLists(); len(lists) != 1 || !slices.Equal(lists[0], batchedDirect) {
			t.Errorf("shared --files-from lists = %q, want exactly one list %q", lists, batchedDirect)
		}
		if got, wantCalls := len(runner.calls), 1+parityAliasedTransfers; got != wantCalls {
			t.Errorf("rsync invocations = %d, want %d (one shared plus one per aliased path)", got, wantCalls)
		}
	})

	t.Run("hosted", func(t *testing.T) {
		local := seedParityLocal(t)
		h := newHostedPullSyncer(t, remote, local)
		if err := h.Pull(t.Context(), parityRequests, ""); err != nil {
			t.Fatalf("batched Pull: %v", err)
		}
		diffTrees(t, "hosted batched vs released", want, snapshotTree(t, local))
		if got, wantSessions := h.sessions(t), 2+parityAliasedTransfers; got != wantSessions {
			t.Errorf("worker sessions = %d, want %d (resolve + shared + one per aliased path)", got, wantSessions)
		}
		if h.resolutions != 1 {
			t.Errorf("resolution round trips = %d, want 1", h.resolutions)
		}
	})
}

// D-010's exact argv and D-024's session economy: one resolution and one
// shared rsync for N direct paths at N = 1, 5, and 25, and one more transfer
// per aliased path with no resolution or type session of its own.
func TestPullBatchSessionCounts(t *testing.T) {
	requirePullRsync(t)
	for _, tc := range []struct {
		direct, aliased int
	}{
		{1, 0}, {5, 0}, {25, 0}, {5, 2}, {25, 3},
	} {
		t.Run(fmt.Sprintf("direct=%d/aliased=%d", tc.direct, tc.aliased), func(t *testing.T) {
			remote, local := t.TempDir(), t.TempDir()
			var requests []string
			for i := range tc.direct {
				rel := fmt.Sprintf("reports/r%02d.txt", i)
				writeFixture(t, filepath.Join(remote, filepath.FromSlash(rel)), rel, 0o644)
				requests = append(requests, rel)
			}
			for i := range tc.aliased {
				target := fmt.Sprintf("build/v%02d.txt", i)
				writeFixture(t, filepath.Join(remote, filepath.FromSlash(target)), target, 0o644)
				link := fmt.Sprintf("latest%02d", i)
				symlink(t, target, filepath.Join(remote, link))
				requests = append(requests, link)
			}
			h := newHostedPullSyncer(t, remote, local)
			if err := h.Pull(t.Context(), requests, ""); err != nil {
				t.Fatalf("Pull: %v", err)
			}
			if got, want := h.sessions(t), 2+tc.aliased; got != want {
				t.Errorf("worker sessions = %d, want %d", got, want)
			}
			canonicalRoot, err := filepath.EvalSymlinks(remote)
			if err != nil {
				t.Fatal(err)
			}
			shared := h.runner.calls[0].argv
			want := []string{DefaultRsyncPath, "-rlptD", "-s", "--rsh=" + h.RemoteShell[0], "--no-implied-dirs", "--from0", "--files-from=-", "--", "worker:" + canonicalRoot + "/", local + "/"}
			if !slices.Equal(shared, want) {
				t.Errorf("shared argv = %q, want %q", shared, want)
			}
			for i := range tc.aliased {
				target := fmt.Sprintf("build/v%02d.txt", i)
				got, err := os.ReadFile(filepath.Join(local, fmt.Sprintf("latest%02d", i))) // #nosec G304 -- fixed fixture name under this test's temporary destination.
				if err != nil || string(got) != target {
					t.Errorf("aliased latest%02d = %q, %v, want %q", i, got, err, target)
				}
			}
		})
	}
}

// The negative control for D-011's rename rule: a naive --files-from of a
// renamed symlink misplaces it — at its canonical name when the list carries
// the canonical path, or as a link rather than the target's bytes when it
// carries the requested one — so Pull must keep it out of the shared list.
func TestPullBatchExcludesRenamedSymlinkFromSharedList(t *testing.T) {
	requirePullRsync(t)
	remote := t.TempDir()
	writeFixture(t, filepath.Join(remote, "build", "versioned.txt"), "renamed bytes", 0o644)
	symlink(t, "build/versioned.txt", filepath.Join(remote, "latest"))
	writeFixture(t, filepath.Join(remote, "plain.txt"), "plain bytes", 0o644)

	naive := func(entry string) string {
		dest := t.TempDir()
		argv := BuildSharedPullArgs(DefaultRsyncPath, remote+"/", dest+"/", nil)
		_, code, err := exec.Output(t.Context(), exec.Cmd{Argv: argv, Stdin: strings.NewReader(entry + "\x00"), Stderr: io.Discard})
		if err != nil || code != 0 {
			t.Fatalf("naive shared transfer of %q = %d, %v", entry, code, err)
		}
		return dest
	}
	canonicalList := naive("build/versioned.txt")
	if _, err := os.Lstat(filepath.Join(canonicalList, "latest")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("naive canonical list placed latest (stat error %v); the control must show misplacement", err)
	}
	if _, err := os.Stat(filepath.Join(canonicalList, "build", "versioned.txt")); err != nil {
		t.Errorf("naive canonical list did not land at the canonical name: %v", err)
	}
	requestedList := naive("latest")
	if info, err := os.Lstat(filepath.Join(requestedList, "latest")); err != nil || info.Mode()&fs.ModeSymlink == 0 {
		t.Errorf("naive requested list latest = %v, %v; the control must show a link instead of bytes", info, err)
	}

	local := t.TempDir()
	runner := &recordingRunner{}
	s := &Syncer{LocalRoot: local, RemoteWorktree: remote, Stderr: io.Discard, Run: runner.run}
	if err := s.Pull(t.Context(), []string{"latest", "plain.txt"}, ""); err != nil {
		t.Fatalf("Pull: %v", err)
	}
	if lists := runner.sharedLists(); len(lists) != 1 || !slices.Equal(lists[0], []string{"plain.txt"}) {
		t.Errorf("shared lists = %q, want only plain.txt", lists)
	}
	info, err := os.Lstat(filepath.Join(local, "latest"))
	if err != nil || !info.Mode().IsRegular() {
		t.Fatalf("latest = %v, %v, want a regular file", info, err)
	}
	if got, _ := os.ReadFile(filepath.Join(local, "latest")); string(got) != "renamed bytes" { // #nosec G304 -- fixed fixture name under this test's temporary destination.
		t.Errorf("latest = %q, want renamed bytes", got)
	}
}

// EC-043: a file that vanishes between resolution and the shared transfer
// fails the shared rsync; the attribution pass retries each of its paths once
// so only the vanished one reports a PullError.
func TestPullBatchAttributesSharedFailureToItsPath(t *testing.T) {
	requirePullRsync(t)
	remote, local := t.TempDir(), t.TempDir()
	for _, name := range []string{"a.txt", "b.txt", "c.txt"} {
		writeFixture(t, filepath.Join(remote, name), name, 0o644)
	}
	h := newHostedPullSyncer(t, remote, local)
	h.afterResolve = func() {
		if err := os.Remove(filepath.Join(remote, "b.txt")); err != nil {
			t.Error(err)
		}
	}

	err := h.Pull(t.Context(), []string{"a.txt", "b.txt", "c.txt"}, "")
	if got := pullErrorPaths(err); !slices.Equal(got, []string{"b.txt"}) {
		t.Fatalf("PullError paths = %q (error %v), want exactly [b.txt]", got, err)
	}
	if code, ok := ExitCode(err); !ok || code == 0 {
		t.Errorf("ExitCode = (%d, %v), want b.txt's own rsync failure", code, ok)
	}
	for _, name := range []string{"a.txt", "c.txt"} {
		if got, readErr := os.ReadFile(filepath.Join(local, name)); readErr != nil || string(got) != name { // #nosec G304 -- fixed fixture name under this test's temporary destination.
			t.Errorf("%s = %q, %v, want retrieved", name, got, readErr)
		}
	}
	// Resolve, the failed shared transfer, then each of its three paths once.
	if got := h.sessions(t); got != 1+1+3 {
		t.Errorf("worker sessions = %d, want 5 (resolve + shared + one attribution per path)", got)
	}
	if lists := h.runner.sharedLists(); len(lists) != 1 {
		t.Errorf("shared transfers = %d, want 1: the attribution pass is per path", len(lists))
	}
}

// Caller cancellation and span loss both arrive as a cancelled context (the
// span watcher in cmd/rexec cancels the retrieval's own context): neither may
// start the attribution pass, and every unconfirmed path gets its own error.
func TestPullBatchCancellationSkipsAttribution(t *testing.T) {
	f := &fakeRunner{passes: []pass{{code: 20, err: &exec.CancelError{Err: context.Canceled}}}}
	s, _ := newPullSyncer(t, f)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s.Run = func(runCtx context.Context, c exec.Cmd) (string, int, error) {
		cancel()
		return f.run(runCtx, c)
	}
	s.ResolveRemotePaths = func(_ context.Context, root string, rels []string) (PullResolution, error) {
		res := PullResolution{Root: root}
		for _, rel := range rels {
			canonical := path.Join(root, rel)
			if rel == "latest" {
				canonical = path.Join(root, "build/versioned.txt")
			}
			res.Paths = append(res.Paths, ResolvedPull{Canonical: canonical})
		}
		return res, nil
	}

	requests := []string{"a.txt", "b.txt", "c.txt", "latest"}
	err := s.Pull(ctx, requests, "")
	if got := pullErrorPaths(err); !slices.Equal(got, requests) {
		t.Errorf("PullError paths = %q, want one per request %q", got, requests)
	}
	if len(f.calls) != 1 {
		t.Errorf("rsync invocations = %d, want 1: no attribution pass and no aliased transfer after cancellation", len(f.calls))
	}
}

// A malformed resolution answer fails every path closed before any transfer.
func TestPullBatchMalformedResolutionFailsEveryPath(t *testing.T) {
	for name, answer := range map[string]func(root string, rels []string) (PullResolution, error){
		"batch error": func(string, []string) (PullResolution, error) {
			return PullResolution{}, errors.New("malformed batch resolution response")
		},
		"short": func(root string, rels []string) (PullResolution, error) {
			return PullResolution{Root: root, Paths: []ResolvedPull{{Canonical: path.Join(root, rels[0])}}}, nil
		},
		"relative canonical": func(root string, rels []string) (PullResolution, error) {
			res := PullResolution{Root: root}
			for _, rel := range rels {
				res.Paths = append(res.Paths, ResolvedPull{Canonical: rel})
			}
			return res, nil
		},
		"canonical outside root": func(root string, rels []string) (PullResolution, error) {
			res := PullResolution{Root: root}
			for _, rel := range rels {
				res.Paths = append(res.Paths, ResolvedPull{Canonical: path.Join("/elsewhere", rel)})
			}
			return res, nil
		},
		"relative root": func(_ string, rels []string) (PullResolution, error) {
			res := PullResolution{Root: "srv/rexec/wt"}
			for _, rel := range rels {
				res.Paths = append(res.Paths, ResolvedPull{Canonical: path.Join("/srv/rexec/wt", rel)})
			}
			return res, nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := &fakeRunner{}
			s, _ := newPullSyncer(t, f)
			s.ResolveRemotePaths = func(_ context.Context, root string, rels []string) (PullResolution, error) {
				return answer(root, rels)
			}
			requests := []string{"a.txt", "dir/b.txt", "c.txt"}
			err := s.Pull(t.Context(), requests, "")
			if got := pullErrorPaths(err); !slices.Equal(got, requests) {
				t.Errorf("PullError paths = %q (error %v), want every path %q", got, err, requests)
			}
			if len(f.calls) != 0 {
				t.Errorf("rsync invocations = %d, want 0", len(f.calls))
			}
		})
	}
}

// FR-041: a missing path, an escaping symlink, and a local symlinked parent
// each fail only their own path; every sibling is still retrieved.
func TestPullBatchPerPathFailuresSpareSiblings(t *testing.T) {
	requirePullRsync(t)
	remote, outside := t.TempDir(), t.TempDir()
	writeFixture(t, filepath.Join(remote, "good.txt"), "good", 0o644)
	writeFixture(t, filepath.Join(remote, "linkparent", "x.txt"), "x", 0o644)
	writeFixture(t, filepath.Join(outside, "secret.txt"), "secret", 0o644)
	symlink(t, filepath.Join(outside, "secret.txt"), filepath.Join(remote, "escape"))

	for _, hosted := range []bool{false, true} {
		t.Run(fmt.Sprintf("hosted=%t", hosted), func(t *testing.T) {
			dest := t.TempDir()
			if err := os.Symlink(outside, filepath.Join(dest, "linkparent")); err != nil {
				t.Fatal(err)
			}
			s := &Syncer{LocalRoot: dest, RemoteWorktree: remote, Stderr: io.Discard}
			if hosted {
				s = newHostedPullSyncer(t, remote, dest).Syncer
			}
			err := s.Pull(t.Context(), []string{"good.txt", "missing.txt", "escape", "linkparent/x.txt"}, "")
			if got, want := pullErrorPaths(err), []string{"missing.txt", "escape", "linkparent/x.txt"}; !slices.Equal(got, want) {
				t.Errorf("PullError paths = %q (error %v), want %q", got, err, want)
			}
			if got, readErr := os.ReadFile(filepath.Join(dest, "good.txt")); readErr != nil || string(got) != "good" { // #nosec G304 -- fixed fixture name under this test's temporary destination.
				t.Errorf("good.txt = %q, %v, want retrieved", got, readErr)
			}
			if _, statErr := os.Stat(filepath.Join(outside, "x.txt")); !errors.Is(statErr, fs.ErrNotExist) {
				t.Errorf("a pull wrote through the local parent symlink: %v", statErr)
			}
		})
	}
}

// D-010's --no-implied-dirs: a pre-existing local ancestor keeps its mode and
// modification time through the shared transfer, as it did per path. The
// naive shared transfer without the flag is the negative control.
func TestPullBatchPreservesLocalAncestorAttributes(t *testing.T) {
	requirePullRsync(t)
	remote := t.TempDir()
	writeFixture(t, filepath.Join(remote, "pre", "sub", "x.txt"), "x", 0o644)
	writeFixture(t, filepath.Join(remote, "pre", "sub", "y.txt"), "y", 0o644)
	for _, dir := range []string{"pre", "pre/sub"} {
		if err := os.Chmod(filepath.Join(remote, dir), 0o755); err != nil { // #nosec G302 -- the remote ancestor mode must differ from the local one it must not overwrite.
			t.Fatal(err)
		}
	}
	remoteTime := time.Date(2011, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := os.Chtimes(filepath.Join(remote, "pre"), remoteTime, remoteTime); err != nil {
		t.Fatal(err)
	}
	localTime := time.Date(1999, 9, 9, 9, 9, 9, 0, time.UTC)
	seed := func(t *testing.T) string {
		t.Helper()
		local := t.TempDir()
		if err := os.MkdirAll(filepath.Join(local, "pre", "sub"), 0o700); err != nil {
			t.Fatal(err)
		}
		for dir, mode := range map[string]fs.FileMode{"pre": 0o711, "pre/sub": 0o750} {
			if err := os.Chmod(filepath.Join(local, dir), mode); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Chtimes(filepath.Join(local, "pre"), localTime, localTime); err != nil {
			t.Fatal(err)
		}
		return local
	}
	ancestor := func(t *testing.T, local string) (fs.FileMode, fs.FileMode, time.Time) {
		t.Helper()
		pre, err := os.Stat(filepath.Join(local, "pre"))
		if err != nil {
			t.Fatal(err)
		}
		sub, err := os.Stat(filepath.Join(local, "pre", "sub"))
		if err != nil {
			t.Fatal(err)
		}
		return pre.Mode().Perm(), sub.Mode().Perm(), pre.ModTime()
	}

	control := seed(t)
	argv := []string{DefaultRsyncPath, modeFlags, "--from0", "--files-from=-", "--", remote + "/", control + "/"}
	if _, code, err := exec.Output(t.Context(), exec.Cmd{Argv: argv, Stdin: strings.NewReader("pre/sub/x.txt\x00"), Stderr: io.Discard}); err != nil || code != 0 {
		t.Fatalf("control transfer = %d, %v", code, err)
	}
	if preMode, _, preTime := ancestor(t, control); preMode == 0o711 && preTime.Equal(localTime) {
		t.Fatal("control: a shared transfer without --no-implied-dirs left the ancestor untouched; the test would be vacuous")
	}

	for _, hosted := range []bool{false, true} {
		t.Run(fmt.Sprintf("hosted=%t", hosted), func(t *testing.T) {
			local := seed(t)
			s := &Syncer{LocalRoot: local, RemoteWorktree: remote, Stderr: io.Discard}
			if hosted {
				s = newHostedPullSyncer(t, remote, local).Syncer
			}
			if err := s.Pull(t.Context(), []string{"pre/sub/x.txt", "pre/sub/y.txt"}, ""); err != nil {
				t.Fatalf("Pull: %v", err)
			}
			preMode, subMode, preTime := ancestor(t, local)
			if preMode != 0o711 || subMode != 0o750 || !preTime.Equal(localTime) {
				t.Errorf("ancestors after Pull: pre %v %v, pre/sub %v; want pre 0711 %v and pre/sub 0750", preMode, preTime, subMode, localTime)
			}
		})
	}
}
