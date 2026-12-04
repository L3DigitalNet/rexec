//go:build linux

package sync

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	osexec "os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	stdsync "sync"
	"syscall"
	"testing"
	"time"

	"github.com/L3DigitalNet/rexec/internal/config"
	"github.com/L3DigitalNet/rexec/internal/exec"
	"github.com/L3DigitalNet/rexec/internal/safety"
)

// FR-029 (issue #16) requirement-level proofs for the shared Git-context
// object store: sharing, silent degradation, eventual re-linking, worker-side
// mutation isolation, the disclosed in-place-write exposure with its per
// workspace eventual repair, the disclosed non-repair of metadata-only drift,
// and the objects-only boundary. Plan T4, proofs PV-T4-001 … PV-T4-011.
//
// Requirements: a Linux host with the real `git` and the real `rsync` in PATH.
// Only the real binaries can prove any of this — every property here is a
// statement about inodes rsync did or did not link, about attributes rsync did
// or did not write onto an existing entry, and about what Git can still read
// through a damaged object store. A scripted runner can pin the argv (it does,
// in gitcontext_test.go) but cannot observe an inode. The build tag is `linux`
// rather than `unix` because the assertions read `syscall.Stat_t` fields whose
// widths differ per platform, and because the ownership drift class below needs
// POSIX supplementary-group semantics; the Go gate for this repository runs on
// the Linux worker through `rexec -- go test`, so nothing is lost by it.
//
// Two conventions are load bearing across the whole file and a case that
// departs from either proves less than it appears to:
//
//   - Every repair case is driven against **three** workspaces (A, B, C) of one
//     repository sharing one reference, and asserts the subject object's state
//     in every workspace and in the reference after every step. A case that
//     inspected only the workspace it materialized would pass equally well on
//     the refuted propagation model in which a repair reaches every sibling, so
//     it would prove nothing about FR-029's per-workspace, eventual repair.
//
//   - Every repair assertion records **inode identity** (`ino`), not merely
//     content. "B is still damaged" is weak; "B still names the very inode it
//     named before A was materialized" is what excludes an implementation that
//     rebound a sibling's directory entry, and "A's entry is a different inode
//     than before" is what excludes a `chmod`/`utime`/write-through repair on
//     the shared inode.
//
// `rexec clean --all` and `rexec reclaim` have no in-process API, so the cases
// that need them model the only thing they do to these paths: they unlink the
// workspace mirror, respectively the reference, as a whole. That is exactly the
// operation whose consequence FR-029 discloses.

// dedupFixture is one source repository plus the workspaces root that holds
// every workspace mirror and the shared context reference for a case.
//
// The reference lives beside the workspaces rather than inside one of them,
// matching the worker layout where `{workspaces}/git-context/{key}/context` is
// a sibling of every workspace mirror: a reference nested inside a workspace
// would be removed by that workspace's own `clean --all` and would make the
// non-repair cases below untestable.
type dedupFixture struct {
	local     string // the authoritative local repository
	home      string // the private HOME every git invocation of this fixture uses
	root      string // the workspaces root: workspace mirrors plus the reference
	reference string // the absolute path of `{reference}/context`
	head      string // the local HEAD at fixture time, for the provability checks
	gc        GitContext
}

// newDedupFixture builds the source repository and the reference directory.
//
// packed selects a repository whose objects have been packed, which the mode
// case needs: only a pack file makes "unreadable object file" observable as a
// Git failure rather than as a silently ignored loose object.
func newDedupFixture(t *testing.T, packed bool) *dedupFixture {
	t.Helper()

	local, home := gitFixture(t)
	if packed {
		git(t, home, local, "gc", "--quiet")
	}

	root := t.TempDir()
	reference := filepath.Join(root, "git-context", "key", "context")
	if err := os.MkdirAll(reference, 0o750); err != nil {
		t.Fatalf("create the context reference %s: %v", reference, err)
	}

	gc, err := DiscoverGitContext(t.Context(), local)
	if err != nil {
		t.Fatalf("DiscoverGitContext: %v", err)
	}
	return &dedupFixture{local: local, home: home, root: root, reference: reference, head: gc.Head, gc: gc}
}

// workspace creates and returns one workspace mirror root under the fixture's
// workspaces root. Re-creating a removed workspace under the same name is what
// models the invocation that follows a `rexec clean --all`.
func (f *dedupFixture) workspace(t *testing.T, name string) string {
	t.Helper()
	ws := filepath.Join(f.root, name)
	if err := os.MkdirAll(ws, 0o750); err != nil {
		t.Fatalf("create workspace %s: %v", ws, err)
	}
	return ws
}

// materialization is one PushGitContext call's observable result: the argv of
// every rsync invocation it made, everything it wrote to the caller's standard
// error, and its error.
//
// The argv record is what lets a real-rsync case also assert an argument was
// *not* emitted — the degradation cases must show that `--link-dest` is
// withdrawn, which no filesystem observation can establish.
type materialization struct {
	argv   [][]string
	stderr string
	err    error
}

func (m materialization) linkDests() []string {
	var found []string
	for _, argv := range m.argv {
		for _, a := range argv {
			if strings.HasPrefix(a, "--link-dest=") {
				found = append(found, a)
			}
		}
	}
	return found
}

// push materializes the context into ws, optionally against reference, and
// records what it did. It never fails the test: the degradation cases assert on
// the returned error being nil, and one of them deliberately supplies a
// reference that cannot work.
//
// The generated config is written afterwards exactly as cmd/rexec writes it
// over the control channel, because the metadata pass deletes it on every
// materialization and Git must find a complete context here.
func (f *dedupFixture) push(t *testing.T, ws, reference string) materialization {
	t.Helper()
	return f.pushHooked(t, ws, reference, nil)
}

// pushHooked is push with a callback run after each rsync invocation returns,
// receiving that invocation's argv.
//
// It exists for one case: staging a mutation in the window between an object
// pass's detection dry run and its applying transfer. That window cannot be hit
// from outside — the two invocations are consecutive statements — so the only
// deterministic way to prove the applying pass is safe against a stale repair
// list is to interleave from inside the runner hook production already exposes.
func (f *dedupFixture) pushHooked(t *testing.T, ws, reference string, after func(argv []string)) materialization {
	t.Helper()

	var record [][]string
	var stderr strings.Builder
	s := &Syncer{
		LocalRoot:      f.local,
		RemoteWorktree: ws,
		Stderr:         &stderr,
		Run: func(ctx context.Context, c exec.Cmd) (string, int, error) {
			record = append(record, slices.Clone(c.Argv))
			out, code, err := exec.Output(ctx, c)
			if after != nil {
				after(c.Argv)
			}
			return out, code, err
		},
	}
	err := s.PushGitContext(t.Context(), f.gc, reference)
	if err == nil {
		writeFile(t, filepath.Join(s.GitContextDest(), "config"), RemoteGitConfig(f.gc.ObjectFormat))
	}
	return materialization{argv: record, stderr: stderr.String(), err: err}
}

// mustPush is push plus the two assertions every non-degradation case shares:
// the transfer succeeded and it said nothing to the caller.
func (f *dedupFixture) mustPush(t *testing.T, ws, reference string) materialization {
	t.Helper()
	m := f.push(t, ws, reference)
	if m.err != nil {
		t.Fatalf("PushGitContext into %s: %v", ws, m.err)
	}
	if m.stderr != "" {
		t.Errorf("materializing %s wrote to the caller's stderr: %q", ws, m.stderr)
	}
	return m
}

// contextDir, objectsDir and referenceObjects name the three roots every
// assertion below addresses. They exist so that a case never spells the layout
// out inline: the reference holds `context/objects` and nothing else, and a
// path built a level higher is the refuted construction (D-011).
func contextDir(ws string) string { return filepath.Join(ws, GitContextDirName) }
func objectsDir(ws string) string { return filepath.Join(contextDir(ws), GitContextObjectsDirName) }
func referenceObjects(ref string) string {
	return filepath.Join(ref, GitContextObjectsDirName)
}

// entryStat is one directory entry's identity and metadata, read through Lstat
// so a symlink is never followed into another tree.
//
// ino is the discriminator the whole file turns on. mode, mtime, uid and gid
// are the attributes FR-029 forbids any pass from writing onto an existing
// entry; nlink is what distinguishes a hardlink from a copy.
type entryStat struct {
	ino   uint64
	nlink uint64
	mode  os.FileMode
	mtime int64
	uid   uint32
	gid   uint32
	size  int64
}

func statEntry(t *testing.T, path string) entryStat {
	t.Helper()
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatalf("stat %s: no syscall.Stat_t", path)
	}
	return entryStat{
		ino:   uint64(st.Ino),
		nlink: uint64(st.Nlink),
		mode:  fi.Mode().Perm(),
		mtime: fi.ModTime().UnixNano(),
		uid:   st.Uid,
		gid:   st.Gid,
		size:  fi.Size(),
	}
}

// attributes is the entry without its link count: the five readings FR-029
// forbids any pass from writing onto an existing entry.
//
// Link count deliberately does not participate. It falls as siblings are
// repaired onto new inodes, which is the correct per-workspace behavior these
// cases assert, not a change to the entry being inspected.
func (e entryStat) attributes() entryStat {
	e.nlink = 0
	return e
}

func (e entryStat) String() string {
	return fmt.Sprintf("ino=%d nlink=%d mode=%04o mtime=%d uid=%d gid=%d size=%d",
		e.ino, e.nlink, e.mode, e.mtime, e.uid, e.gid, e.size)
}

// objectFiles lists every regular file under an object store, as sorted
// store-relative slash paths, so two stores can be compared entry by entry.
func objectFiles(t *testing.T, objects string) []string {
	t.Helper()
	var rels []string
	err := filepath.WalkDir(objects, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, relErr := filepath.Rel(objects, p)
		if relErr != nil {
			return relErr
		}
		rels = append(rels, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", objects, err)
	}
	sort.Strings(rels)
	return rels
}

// subjectObject picks the object file a case damages and tracks.
//
// A loose object is preferred because it is a single self-contained file whose
// bytes can be compared against the local original; `objects/info` entries are
// generated per store and `objects/pack` entries are selected explicitly by the
// mode case, which needs the pack precisely because Git fails loudly on it.
func subjectObject(t *testing.T, objects string, exclude ...string) string {
	t.Helper()
	for _, rel := range objectFiles(t, objects) {
		if strings.HasPrefix(rel, "pack/") || strings.HasPrefix(rel, "info/") || slices.Contains(exclude, rel) {
			continue
		}
		return rel
	}
	t.Fatalf("no loose object file under %s", objects)
	return ""
}

// packObject returns the `.pack` file's store-relative path. The idx and rev
// files beside it are deliberately not candidates: Git can regenerate an index
// but not the pack, so only the pack proves unreadability as a read failure.
func packObject(t *testing.T, objects string) string {
	t.Helper()
	for _, rel := range objectFiles(t, objects) {
		if strings.HasPrefix(rel, "pack/") && strings.HasSuffix(rel, ".pack") {
			return rel
		}
	}
	t.Fatalf("no pack file under %s", objects)
	return ""
}

func readBytes(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path) // #nosec G304 -- the path is built by this test from t.TempDir().
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return data
}

func digest(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// damageInPlace performs the exposure FR-029 discloses: a write through one
// workspace's directory entry that lands on the shared inode.
//
// Size and modification time are preserved deliberately, and that is the whole
// point of the case: rsync's released size-and-time heuristic cannot see this
// damage, so a pass that kept it would leave the corrupted bytes in place
// forever. The object's own mode is restored too, so the only difference the
// repairing pass can detect is content.
func damageInPlace(t *testing.T, path string) {
	t.Helper()
	before := statEntry(t, path)
	data := readBytes(t, path)
	if len(data) == 0 {
		t.Fatalf("object %s is empty; it cannot carry a size-preserving in-place write", path)
	}
	mutated := slices.Clone(data)
	mutated[len(mutated)-1] ^= 0xff

	// Loose objects are mode 0444: the write needs the bit back, and the
	// original mode is restored immediately so mode is not a second difference.
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatalf("chmod %s: %v", path, err)
	}
	// O_WRONLY without O_TRUNC and without O_CREATE: the existing inode is
	// overwritten in place, which is what every sibling naming it must observe.
	f, err := os.OpenFile(path, os.O_WRONLY, 0) // #nosec G304 -- test-controlled path under t.TempDir().
	if err != nil {
		t.Fatalf("open %s for the in-place write: %v", path, err)
	}
	if _, err := f.Write(mutated); err != nil {
		_ = f.Close()
		t.Fatalf("write %s: %v", path, err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close %s: %v", path, err)
	}
	if err := os.Chmod(path, before.mode); err != nil {
		t.Fatalf("restore the mode of %s: %v", path, err)
	}
	when := time.Unix(0, before.mtime)
	if err := os.Chtimes(path, when, when); err != nil {
		t.Fatalf("restore the mtime of %s: %v", path, err)
	}

	after := statEntry(t, path)
	if after.ino != before.ino || after.size != before.size || after.mtime != before.mtime || after.mode != before.mode {
		t.Fatalf("the in-place write did not preserve inode, size, mtime and mode: before %s, after %s", before, after)
	}
}

// assertBytes reports content equality at one path against an expected digest,
// naming the workspace so a three-workspace case says which sibling failed.
func assertBytes(t *testing.T, where, path, wantDigest string, want bool) {
	t.Helper()
	got := digest(readBytes(t, path))
	if want && got != wantDigest {
		t.Errorf("%s: %s has unexpected content (digest %s, want %s)", where, path, got, wantDigest)
	}
	if !want && got == wantDigest {
		t.Errorf("%s: %s unexpectedly holds the content with digest %s", where, path, wantDigest)
	}
}

// gitTry runs git and returns its combined output and error rather than
// failing the test, for the cases that must prove Git *cannot* read something.
func gitTry(home, dir string, args ...string) (string, error) {
	cmd := osexec.Command("git", args...) // #nosec G204 -- arguments are test literals.
	cmd.Dir = dir
	cmd.Env = gitEnv(home)
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// assertProvable is the "complete and provable context" check every
// degradation and repair case ends on: Git resolves the synchronized revision
// and the object store passes its own integrity check.
func (f *dedupFixture) assertProvable(t *testing.T, ws string) {
	t.Helper()
	head, err := gitTry(f.home, ws, "rev-parse", "HEAD")
	if err != nil {
		t.Fatalf("git rev-parse HEAD in %s: %v\n%s", ws, err, head)
	}
	if head != f.head {
		t.Errorf("git rev-parse HEAD in %s = %s, want %s", ws, head, f.head)
	}
	if out, err := gitTry(f.home, ws, "fsck", "--no-progress"); err != nil {
		t.Errorf("git fsck in %s: %v\n%s", ws, err, out)
	}
}

// objectDigests maps every object file's store-relative path to its digest, so
// a degraded materialization can be compared byte for byte against one produced
// with the feature switched off.
func objectDigests(t *testing.T, objects string) map[string]string {
	t.Helper()
	out := make(map[string]string)
	for _, rel := range objectFiles(t, objects) {
		out[rel] = digest(readBytes(t, filepath.Join(objects, filepath.FromSlash(rel))))
	}
	return out
}

func assertSameDigests(t *testing.T, where string, want, got map[string]string) {
	t.Helper()
	if len(want) != len(got) {
		t.Errorf("%s: object store holds %d files, want %d", where, len(got), len(want))
	}
	for rel, wantDigest := range want {
		gotDigest, ok := got[rel]
		if !ok {
			t.Errorf("%s: object %s is missing", where, rel)
			continue
		}
		if gotDigest != wantDigest {
			t.Errorf("%s: object %s differs from the unshared materialization", where, rel)
		}
	}
}

// treeBytes reports the apparent size of the given trees twice: once counting
// every directory entry (naive), and once counting each inode only on its first
// appearance across all of them (unique).
//
// The pair is the "grows by one copy rather than two" measurement of REQ-006.
// Neither number alone means anything: unique alone cannot distinguish sharing
// from a smaller repository, and naive alone cannot see sharing at all.
//
// Callers measure the object stores rather than the whole workspaces root,
// because the root also holds the per-workspace files that are private by
// design — HEAD, the index, refs, the generated config (PV-T4-011). Those bytes
// are real growth and must not be attributed to the object store: in a fixture
// repository they are a sizeable fraction of a small object store and would
// swamp the ratio being asserted, while in the repositories this exists for they
// are negligible.
func treeBytes(t *testing.T, roots ...string) (naive, unique int64) {
	t.Helper()
	seen := make(map[uint64]bool)
	for _, root := range roots {
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			fi, statErr := d.Info()
			if statErr != nil {
				return statErr
			}
			st, ok := fi.Sys().(*syscall.Stat_t)
			if !ok {
				return fmt.Errorf("no syscall.Stat_t for %s", p)
			}
			naive += fi.Size()
			if !seen[uint64(st.Ino)] {
				seen[uint64(st.Ino)] = true
				unique += fi.Size()
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", root, err)
		}
	}
	return naive, unique
}

// assertObjectsOnly is PV-T4-011's assertion, factored out because the T4
// invariants require every case that establishes sharing to carry it: no proof
// of sharing may pass while a mutable file is also shared.
//
// Every non-object file in each context must be a private inode with link count
// exactly 1 — a ref shared by hardlink, `packed-refs`, `shallow`, HEAD, index or the
// generated config would export one workspace's `git update-ref`, branch
// deletion or `gc`-driven ref packing into every sibling of the repository,
// which nothing in the specification authorizes or discloses (D-011).
func assertObjectsOnly(t *testing.T, reference string, workspaces ...string) {
	t.Helper()
	if len(workspaces) < 2 {
		t.Fatalf("assertObjectsOnly needs at least two workspaces, got %d", len(workspaces))
	}
	for i, ws := range workspaces {
		ctxDir := contextDir(ws)
		err := filepath.WalkDir(ctxDir, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			rel, relErr := filepath.Rel(ctxDir, p)
			if relErr != nil {
				return relErr
			}
			rel = filepath.ToSlash(rel)
			if strings.HasPrefix(rel, GitContextObjectsDirName+"/") {
				return nil
			}
			st := statEntry(t, p)
			if st.nlink != 1 {
				t.Errorf("%s: %s has link count %d, want exactly 1: only object files may be shared", ws, rel, st.nlink)
			}
			if sameFile(t, p, filepath.Join(reference, filepath.FromSlash(rel))) {
				t.Errorf("%s: %s shares an inode with the context reference", ws, rel)
			}
			for j, other := range workspaces {
				if i == j {
					continue
				}
				if sameFile(t, p, filepath.Join(contextDir(other), filepath.FromSlash(rel))) {
					t.Errorf("%s: %s shares an inode with sibling workspace %s", ws, rel, other)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", ctxDir, err)
		}
		// The reference is objects-only by construction; asserting it here keeps
		// the boundary provable even if a future pass gained a new destination.
		mustNotExist(t, filepath.Join(reference, "refs"))
		mustNotExist(t, filepath.Join(reference, "HEAD"))
		mustNotExist(t, filepath.Join(reference, "index"))
		mustNotExist(t, filepath.Join(reference, "config"))
		mustNotExist(t, filepath.Join(reference, "packed-refs"))
	}
}

// PV-T4-001 (REQ-005, REQ-006): two workspaces of one repository hold each
// identical object file at a single inode, and the workspaces root grows by one
// copy rather than by one per workspace.
//
// The negative control is the same fixture materialized with no reference: it
// must show link count 1 and the full second copy, so the sharing assertion
// cannot pass vacuously on a host whose rsync silently declined to link.
func TestIntegrationDedupSharingLinksOneCopy(t *testing.T) {
	f := newDedupFixture(t, false)
	a, b := f.workspace(t, "a"), f.workspace(t, "b")
	f.mustPush(t, a, f.reference)
	f.mustPush(t, b, f.reference)

	objects := objectsDir(a)
	rels := objectFiles(t, objects)
	if len(rels) == 0 {
		t.Fatal("no object files were materialized")
	}
	for _, rel := range rels {
		path := filepath.Join(objects, filepath.FromSlash(rel))
		st := statEntry(t, path)
		if st.nlink < 2 {
			t.Errorf("object %s has link count %d, want at least 2", rel, st.nlink)
		}
		if !sameFile(t, path, filepath.Join(referenceObjects(f.reference), filepath.FromSlash(rel))) {
			t.Errorf("object %s does not share an inode with the reference", rel)
		}
		if !sameFile(t, path, filepath.Join(objectsDir(b), filepath.FromSlash(rel))) {
			t.Errorf("object %s does not share an inode with the sibling workspace", rel)
		}
	}

	oneCopy, _ := treeBytes(t, objects)
	naive, unique := treeBytes(t, objects, objectsDir(b), referenceObjects(f.reference))
	if naive <= 2*oneCopy {
		t.Errorf("the workspaces root names %d bytes of object files, want more than two copies (%d): the fixture is not exercising sharing", naive, 2*oneCopy)
	}
	if unique > oneCopy*3/2 {
		t.Errorf("the workspaces root occupies %d unique-inode bytes of objects, want about one copy (%d)", unique, oneCopy)
	}

	assertObjectsOnly(t, f.reference, a, b)

	t.Run("negative control: without a reference each workspace holds its own copy", func(t *testing.T) {
		g := newDedupFixture(t, false)
		c, d := g.workspace(t, "c"), g.workspace(t, "d")
		g.mustPush(t, c, "")
		g.mustPush(t, d, "")
		for _, rel := range objectFiles(t, objectsDir(c)) {
			if st := statEntry(t, filepath.Join(objectsDir(c), filepath.FromSlash(rel))); st.nlink != 1 {
				t.Errorf("unshared object %s has link count %d, want 1", rel, st.nlink)
			}
		}
		control, _ := treeBytes(t, objectsDir(c))
		_, controlUnique := treeBytes(t, objectsDir(c), objectsDir(d))
		if controlUnique <= control*3/2 {
			t.Errorf("the unshared root occupies %d unique-inode bytes of objects, want about two copies (%d)", controlUnique, 2*control)
		}
	})
}

// PV-T4-002 (REQ-007, REQ-019): an absent, unusable, partially written or
// concurrently used reference each yields a complete, provable context that is
// byte-identical to one materialized with the feature switched off, at exit 0
// and with nothing said to the caller.
//
// The second half is the case that refutes the "degradation runs exactly as
// today" reading: with no reference at all, a private workspace object damaged
// so that its size and modification time still match, and separately one
// damaged by chmod alone, are both still repaired. Degradation withdraws the
// `--link-dest` argument and the pre-removal, never the comparator.
func TestIntegrationDedupDegradedReferenceStillMaterializes(t *testing.T) {
	f := newDedupFixture(t, false)

	baselineWS := f.workspace(t, "baseline")
	f.mustPush(t, baselineWS, "")
	baseline := objectDigests(t, objectsDir(baselineWS))

	t.Run("absent reference", func(t *testing.T) {
		ws := f.workspace(t, "absent")
		m := f.mustPush(t, ws, "")
		if got := m.linkDests(); len(got) != 0 {
			t.Errorf("a materialization without a reference emitted %v", got)
		}
		f.assertProvable(t, ws)
		assertSameDigests(t, ws, baseline, objectDigests(t, objectsDir(ws)))
	})

	t.Run("unusable reference degrades silently", func(t *testing.T) {
		ws := f.workspace(t, "unusable")
		// A reference under a directory that does not exist: rsync creates only
		// the final component of a destination path, so the reference pass fails
		// for a reason no privilege level can mask.
		bad := filepath.Join(f.root, "no-such-parent", "deeper", "context")
		m := f.mustPush(t, ws, bad)
		if got := m.linkDests(); len(got) != 0 {
			t.Errorf("a failed reference pass still emitted %v", got)
		}
		mustNotExist(t, bad)
		f.assertProvable(t, ws)
		assertSameDigests(t, ws, baseline, objectDigests(t, objectsDir(ws)))
	})

	t.Run("partially written reference", func(t *testing.T) {
		partial := filepath.Join(f.root, "partial-ref", "context")
		partialObjects := referenceObjects(partial)
		if err := os.MkdirAll(partialObjects, 0o750); err != nil {
			t.Fatalf("create %s: %v", partialObjects, err)
		}
		// Half the objects present, and one of them truncated: the state a
		// reference is left in when a previous materialization was interrupted.
		source := filepath.Join(f.gc.CommonDir, GitContextObjectsDirName)
		rels := objectFiles(t, source)
		for i, rel := range rels {
			if i%2 == 1 {
				continue
			}
			data := readBytes(t, filepath.Join(source, filepath.FromSlash(rel)))
			if i == 0 && len(data) > 1 {
				data = data[:len(data)-1]
			}
			dst := filepath.Join(partialObjects, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
				t.Fatalf("create %s: %v", filepath.Dir(dst), err)
			}
			if err := os.WriteFile(dst, data, 0o600); err != nil {
				t.Fatalf("write %s: %v", dst, err)
			}
		}

		ws := f.workspace(t, "partial")
		f.mustPush(t, ws, partial)
		f.assertProvable(t, ws)
		assertSameDigests(t, ws, baseline, objectDigests(t, objectsDir(ws)))
		// The truncated object must have been repaired at the reference too,
		// otherwise the workspace would have linked damaged bytes.
		assertSameDigests(t, partial, baseline, objectDigests(t, partialObjects))
	})

	t.Run("three concurrent materializations share one reference", func(t *testing.T) {
		shared := filepath.Join(f.root, "concurrent-ref", "context")
		if err := os.MkdirAll(shared, 0o750); err != nil {
			t.Fatalf("create %s: %v", shared, err)
		}
		names := []string{"cc1", "cc2", "cc3"}
		results := make([]materialization, len(names))
		spaces := make([]string, len(names))
		for i, name := range names {
			spaces[i] = f.workspace(t, name)
		}
		var wg stdsync.WaitGroup
		for i := range names {
			wg.Go(func() {
				results[i] = f.push(t, spaces[i], shared)
			})
		}
		wg.Wait()
		for i, ws := range spaces {
			if results[i].err != nil {
				t.Fatalf("concurrent materialization of %s: %v", ws, results[i].err)
			}
			if results[i].stderr != "" {
				t.Errorf("concurrent materialization of %s wrote %q to stderr", ws, results[i].stderr)
			}
			f.assertProvable(t, ws)
			assertSameDigests(t, ws, baseline, objectDigests(t, objectsDir(ws)))
		}
	})

	t.Run("a damaged private object is repaired with no reference", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			damage func(t *testing.T, path string)
		}{
			{"content damage preserving size and mtime", damageInPlace},
			{"mode damage alone", func(t *testing.T, path string) {
				t.Helper()
				if err := os.Chmod(path, 0o000); err != nil {
					t.Fatalf("chmod %s: %v", path, err)
				}
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				ws := f.workspace(t, "private-"+strings.ReplaceAll(tc.name, " ", "-"))
				f.mustPush(t, ws, "")
				rel := subjectObject(t, objectsDir(ws))
				path := filepath.Join(objectsDir(ws), filepath.FromSlash(rel))
				sourcePath := filepath.Join(f.gc.CommonDir, GitContextObjectsDirName, filepath.FromSlash(rel))
				want := digest(readBytes(t, sourcePath))
				wantMode := statEntry(t, sourcePath).mode

				// The witness hardlink pins the damaged inode for the whole
				// case. Without it, unlink-and-recreate frees the inode
				// before rsync writes the replacement, and a filesystem that
				// reuses freed inode numbers (ext4 on the release runner)
				// hands the new entry the old number — a correct repair then
				// fails a bare inode comparison. Pinned, an equal inode can
				// only mean a genuine in-place write, and the witness also
				// proves the repair never reached through the old inode.
				witness := filepath.Join(f.root, "witness-"+strings.ReplaceAll(tc.name, " ", "-"))
				if err := os.Link(path, witness); err != nil {
					t.Fatalf("pin %s with a witness link: %v", path, err)
				}
				before := statEntry(t, path)
				tc.damage(t, path)
				damagedMode := statEntry(t, path).mode
				// Mode damage can leave the inode unreadable; the content
				// half of the witness proof only applies where it can read.
				var damaged string
				if damagedMode&0o400 != 0 {
					damaged = digest(readBytes(t, path))
				}

				m := f.mustPush(t, ws, "")
				if got := m.linkDests(); len(got) != 0 {
					t.Errorf("the degraded repair emitted %v", got)
				}
				after := statEntry(t, path)
				if after.ino == before.ino {
					t.Errorf("%s was repaired in place on inode %d; the entry must be unlinked and re-created", rel, after.ino)
				}
				witnessAfter := statEntry(t, witness)
				if witnessAfter.ino != before.ino {
					t.Fatalf("the witness link moved from inode %d to %d; the pin is broken and the case proves nothing", before.ino, witnessAfter.ino)
				}
				if damaged != "" {
					if got := digest(readBytes(t, witness)); got != damaged {
						t.Errorf("the repair wrote through the damaged inode: the witness digest changed from the staged damage")
					}
				}
				if witnessAfter.mode != damagedMode {
					t.Errorf("the repair changed the damaged inode's mode to %04o; it must leave the old inode untouched", witnessAfter.mode)
				}
				if after.mode != wantMode {
					t.Errorf("%s has mode %04o, want the source mode %04o", rel, after.mode, wantMode)
				}
				assertBytes(t, ws, path, want, true)
				f.assertProvable(t, ws)
			})
		}
	})
}

// PV-T4-003 (REQ-008): sharing is eventual. A workspace that materialized
// unshared — because the reference was unavailable at the time — becomes shared
// on a later materialization, which is only reachable because the object pass
// clears the workspace's object store before a linked pass (D-005): rsync skips
// a destination file that already matches, so a full private copy would
// otherwise never become a hardlink.
func TestIntegrationDedupRelinkEventuallyShares(t *testing.T) {
	f := newDedupFixture(t, false)
	a, b := f.workspace(t, "a"), f.workspace(t, "b")

	f.mustPush(t, a, "")
	rel := subjectObject(t, objectsDir(a))
	path := filepath.Join(objectsDir(a), filepath.FromSlash(rel))
	if st := statEntry(t, path); st.nlink != 1 {
		t.Fatalf("the unshared materialization already reports link count %d for %s", st.nlink, rel)
	}

	f.mustPush(t, a, f.reference)
	f.mustPush(t, b, f.reference)

	for _, rel := range objectFiles(t, objectsDir(a)) {
		p := filepath.Join(objectsDir(a), filepath.FromSlash(rel))
		if st := statEntry(t, p); st.nlink < 2 {
			t.Errorf("after re-linking, object %s still has link count %d", rel, st.nlink)
		}
		if !sameFile(t, p, filepath.Join(referenceObjects(f.reference), filepath.FromSlash(rel))) {
			t.Errorf("after re-linking, object %s does not share the reference's inode", rel)
		}
	}
	f.assertProvable(t, a)
	assertObjectsOnly(t, f.reference, a, b)
}

// PV-T4-004 (REQ-012): worker-side Git in one workspace leaves every sibling
// readable, provable and byte-identical, and leaves the shared object files'
// content, mode and modification time untouched.
//
// This is the property that makes a shared object store safe for the gates
// rexec exists to run: `git gc`, `repack`, `commit`, `reset` and `prune` all
// create and unlink directory entries rather than rewriting object files, and
// unlinking a hardlink rebinds only the entry it is performed on.
func TestIntegrationDedupIsolationSurvivesWorkerSideGit(t *testing.T) {
	f := newDedupFixture(t, false)
	a, b, c := f.workspace(t, "a"), f.workspace(t, "b"), f.workspace(t, "c")
	for _, ws := range []string{a, b, c} {
		f.mustPush(t, ws, f.reference)
	}

	type record struct {
		stat   entryStat
		digest string
	}
	before := make(map[string]record)
	for _, rel := range objectFiles(t, objectsDir(b)) {
		p := filepath.Join(objectsDir(b), filepath.FromSlash(rel))
		before[rel] = record{stat: statEntry(t, p), digest: digest(readBytes(t, p))}
	}

	// The full worker-side mutation set REQ-012 names, run against A's context.
	git(t, f.home, a, "commit", "--allow-empty", "--quiet", "-m", "worker-side commit")
	git(t, f.home, a, "reset", "--soft", "HEAD~1")
	git(t, f.home, a, "repack", "-a", "-d", "--quiet")
	git(t, f.home, a, "prune", "--expire=now")
	git(t, f.home, a, "gc", "--quiet", "--prune=now")

	for _, ws := range []string{b, c} {
		f.assertProvable(t, ws)
		for rel, want := range before {
			p := filepath.Join(objectsDir(ws), filepath.FromSlash(rel))
			got := statEntry(t, p)
			if got.ino != want.stat.ino || got.mode != want.stat.mode || got.mtime != want.stat.mtime {
				t.Errorf("%s: object %s changed under a sibling's Git activity: before %s, after %s", ws, rel, want.stat, got)
			}
			assertBytes(t, ws, p, want.digest, true)
		}
	}

	t.Run("non-vacuity: an in-place write through a sibling is visible", func(t *testing.T) {
		// Without this control the assertions above could pass on a fixture that
		// never shared anything at all.
		g := newDedupFixture(t, false)
		x, y := g.workspace(t, "x"), g.workspace(t, "y")
		g.mustPush(t, x, g.reference)
		g.mustPush(t, y, g.reference)
		rel := subjectObject(t, objectsDir(x))
		original := digest(readBytes(t, filepath.Join(objectsDir(y), filepath.FromSlash(rel))))
		damageInPlace(t, filepath.Join(objectsDir(x), filepath.FromSlash(rel)))
		assertBytes(t, y, filepath.Join(objectsDir(y), filepath.FromSlash(rel)), original, false)
	})
}

// PV-T4-005 (REQ-013): the EC-021 exposure bound and the per-workspace eventual
// repair of a content difference.
//
// The bound has three halves and all three are asserted: the write is visible
// in every sibling workspace of the same repository and in the reference; it is
// visible in no workspace of any other repository; and it reaches no local
// state. Repair is then walked step by step, with inode identity recorded at
// every step, because "still damaged" alone would not exclude an implementation
// that rebound a sibling's entry to a fresh damaged copy.
func TestIntegrationDedupInPlaceExposureRepairsPerWorkspace(t *testing.T) {
	f := newDedupFixture(t, false)
	a, b, c := f.workspace(t, "a"), f.workspace(t, "b"), f.workspace(t, "c")
	for _, ws := range []string{a, b, c} {
		f.mustPush(t, ws, f.reference)
	}

	// A second repository with its own reference: the exposure must stop at the
	// boundary of one repository's shared store.
	other := newDedupFixture(t, false)
	d := other.workspace(t, "d")
	other.mustPush(t, d, other.reference)

	rel := subjectObject(t, objectsDir(a))
	sourcePath := filepath.Join(f.gc.CommonDir, GitContextObjectsDirName, filepath.FromSlash(rel))
	sourceDigest := digest(readBytes(t, sourcePath))
	sourceBefore := statEntry(t, sourcePath)
	otherRel := subjectObject(t, objectsDir(d))
	otherDigest := digest(readBytes(t, filepath.Join(objectsDir(d), filepath.FromSlash(otherRel))))

	inWorkspace := func(ws string) string { return filepath.Join(objectsDir(ws), filepath.FromSlash(rel)) }
	inReference := filepath.Join(referenceObjects(f.reference), filepath.FromSlash(rel))

	damageInPlace(t, inWorkspace(a))
	damaged := digest(readBytes(t, inWorkspace(a)))

	for _, ws := range []string{a, b, c} {
		assertBytes(t, ws, inWorkspace(ws), damaged, true)
	}
	assertBytes(t, "reference", inReference, damaged, true)
	assertBytes(t, d, filepath.Join(objectsDir(d), filepath.FromSlash(otherRel)), otherDigest, true)
	assertBytes(t, "local repository", sourcePath, sourceDigest, true)
	if got := statEntry(t, sourcePath); got.ino != sourceBefore.ino || got.mtime != sourceBefore.mtime || got.mode != sourceBefore.mode {
		t.Errorf("the local object file changed: before %s, after %s", sourceBefore, got)
	}

	beforeB, beforeC := statEntry(t, inWorkspace(b)), statEntry(t, inWorkspace(c))

	// Step 1: materializing A repairs A and the reference, on new inodes, and
	// leaves the siblings naming the damaged inode they already named.
	f.mustPush(t, a, f.reference)
	afterA, afterRef := statEntry(t, inWorkspace(a)), statEntry(t, inReference)
	if afterA.ino == beforeB.ino {
		t.Errorf("A was repaired on the shared inode %d rather than by re-creating its entry", afterA.ino)
	}
	if afterRef.ino == beforeB.ino {
		t.Errorf("the reference was repaired on the shared inode %d rather than by re-creating its entry", afterRef.ino)
	}
	assertBytes(t, a, inWorkspace(a), sourceDigest, true)
	assertBytes(t, "reference", inReference, sourceDigest, true)
	for _, tc := range []struct {
		ws     string
		before entryStat
	}{{b, beforeB}, {c, beforeC}} {
		got := statEntry(t, inWorkspace(tc.ws))
		if got.ino != tc.before.ino {
			t.Errorf("%s: repairing A rebound the sibling's entry from inode %d to %d", tc.ws, tc.before.ino, got.ino)
		}
		assertBytes(t, tc.ws, inWorkspace(tc.ws), damaged, true)
	}

	// Step 2: materializing B repairs B alone.
	f.mustPush(t, b, f.reference)
	assertBytes(t, b, inWorkspace(b), sourceDigest, true)
	if got := statEntry(t, inWorkspace(b)); got.ino == beforeB.ino {
		t.Errorf("B was repaired in place on inode %d", got.ino)
	}
	if got := statEntry(t, inWorkspace(c)); got.ino != beforeC.ino {
		t.Errorf("C: repairing B rebound the sibling's entry from inode %d to %d", beforeC.ino, got.ino)
	}
	assertBytes(t, c, inWorkspace(c), damaged, true)

	// Step 3: removing the context reference repairs nothing. This is the step a
	// document or an implementation offering reference removal as the recovery
	// path fails on — unlinking a hardlink rebinds only that entry.
	if err := os.RemoveAll(f.reference); err != nil {
		t.Fatalf("remove the context reference: %v", err)
	}
	if got := statEntry(t, inWorkspace(c)); got.ino != beforeC.ino {
		t.Errorf("C: removing the reference rebound the entry from inode %d to %d", beforeC.ino, got.ino)
	}
	assertBytes(t, c, inWorkspace(c), damaged, true)

	// Step 4: `rexec clean --all` in the still-damaged workspace removes it
	// outright, and its next materialization yields a correct context.
	if err := os.RemoveAll(c); err != nil {
		t.Fatalf("clean the workspace %s: %v", c, err)
	}
	mustNotExist(t, contextDir(c))
	if err := os.MkdirAll(f.reference, 0o750); err != nil {
		t.Fatalf("re-create the context reference: %v", err)
	}
	c = f.workspace(t, "c")
	f.mustPush(t, c, f.reference)
	assertBytes(t, c, inWorkspace(c), sourceDigest, true)
	f.assertProvable(t, c)
}

// PV-T4-007 (REQ-019): the comparator itself. A shared object modified in place
// with size and modification time preserved is replaced on the next
// materialization of that workspace, and at the reference, each on a new inode.
//
// The released size-and-time heuristic cannot see this difference at all, which
// is why FR-029 states the comparator in terms: this case is what the released
// comparator fails.
func TestIntegrationDedupContentComparisonReplacesDamagedObjects(t *testing.T) {
	f := newDedupFixture(t, false)
	a, b := f.workspace(t, "a"), f.workspace(t, "b")
	f.mustPush(t, a, f.reference)
	f.mustPush(t, b, f.reference)

	rel := subjectObject(t, objectsDir(a))
	path := filepath.Join(objectsDir(a), filepath.FromSlash(rel))
	refPath := filepath.Join(referenceObjects(f.reference), filepath.FromSlash(rel))
	sourceDigest := digest(readBytes(t, filepath.Join(f.gc.CommonDir, GitContextObjectsDirName, filepath.FromSlash(rel))))

	before := statEntry(t, path)
	damageInPlace(t, path)

	f.mustPush(t, a, f.reference)

	after, afterRef := statEntry(t, path), statEntry(t, refPath)
	if after.ino == before.ino {
		t.Errorf("the workspace entry was repaired in place on inode %d", after.ino)
	}
	if afterRef.ino == before.ino {
		t.Errorf("the reference entry was repaired in place on inode %d", afterRef.ino)
	}
	assertBytes(t, a, path, sourceDigest, true)
	assertBytes(t, "reference", refPath, sourceDigest, true)
	f.assertProvable(t, a)
}

// PV-T4-008 (REQ-019, REQ-013, REQ-021): the same ordering for a mode-only
// difference, which a content-only comparison would miss entirely — a shared
// pack made unreadable is as broken as a truncated one.
//
// Decisive control: B is asserted to remain unreadable after A is materialized.
// An implementation that restored readability by chmod-ing the existing linked
// inode would make B readable without B ever being materialized, which is
// precisely the propagation FR-029 denies.
func TestIntegrationDedupModeRepairIsPerWorkspace(t *testing.T) {
	f := newDedupFixture(t, true)
	if os.Geteuid() == 0 {
		t.Fatal("this case must not run as root: mode 000 does not deny a privileged reader, so the unreadability assertions would be vacuous")
	}
	a, b, c := f.workspace(t, "a"), f.workspace(t, "b"), f.workspace(t, "c")
	for _, ws := range []string{a, b, c} {
		f.mustPush(t, ws, f.reference)
	}

	rel := packObject(t, objectsDir(a))
	inWorkspace := func(ws string) string { return filepath.Join(objectsDir(ws), filepath.FromSlash(rel)) }
	inReference := filepath.Join(referenceObjects(f.reference), filepath.FromSlash(rel))
	sourceMode := statEntry(t, filepath.Join(f.gc.CommonDir, GitContextObjectsDirName, filepath.FromSlash(rel))).mode

	if err := os.Chmod(inWorkspace(a), 0o000); err != nil {
		t.Fatalf("chmod the shared pack: %v", err)
	}
	for _, ws := range []string{a, b, c} {
		if got := statEntry(t, inWorkspace(ws)).mode; got != 0 {
			t.Errorf("%s: the shared pack has mode %04o, want 000: the exposure is not being observed", ws, got)
		}
		if out, err := gitTry(f.home, ws, "log", "--oneline"); err == nil {
			t.Errorf("%s: git read the unreadable pack:\n%s", ws, out)
		}
	}
	if got := statEntry(t, inReference).mode; got != 0 {
		t.Errorf("the reference's pack has mode %04o, want 000", got)
	}

	beforeB, beforeC := statEntry(t, inWorkspace(b)), statEntry(t, inWorkspace(c))

	f.mustPush(t, a, f.reference)

	afterA, afterRef := statEntry(t, inWorkspace(a)), statEntry(t, inReference)
	if afterA.ino == beforeB.ino {
		t.Errorf("A's pack was repaired on the shared inode %d instead of being re-created", afterA.ino)
	}
	if afterA.mode != sourceMode {
		t.Errorf("A's pack has mode %04o, want the source mode %04o", afterA.mode, sourceMode)
	}
	if afterRef.ino == beforeB.ino {
		t.Errorf("the reference's pack was repaired on the shared inode %d", afterRef.ino)
	}
	if afterRef.mode != sourceMode {
		t.Errorf("the reference's pack has mode %04o, want %04o", afterRef.mode, sourceMode)
	}
	f.assertProvable(t, a)

	if got := statEntry(t, inWorkspace(b)); got.ino != beforeB.ino || got.mode != 0 {
		t.Errorf("B's pack changed without B being materialized: before %s, after %s", beforeB, got)
	}
	if out, err := gitTry(f.home, b, "log", "--oneline"); err == nil {
		t.Errorf("B became readable without being materialized — the repair reached a workspace the invocation does not own:\n%s", out)
	}

	f.mustPush(t, b, f.reference)
	f.assertProvable(t, b)
	if got := statEntry(t, inWorkspace(c)); got.ino != beforeC.ino || got.mode != 0 {
		t.Errorf("C's pack changed while B was repaired: before %s, after %s", beforeC, got)
	}
	if out, err := gitTry(f.home, c, "log", "--oneline"); err == nil {
		t.Errorf("C became readable without being materialized:\n%s", out)
	}
}

// supplementaryGroup returns a group the account running the test belongs to
// other than its primary group, and **fails** when it has none.
//
// It is deliberately not a skip. §17.1 requires the ownership drift class to be
// proven, and a skip would let a green run silently omit it; the plan records
// the operator remedy named in the failure message, which T8.1 verifies as a
// live precondition on the worker before acceptance proceeds. The account read
// here is the worker's rexec account, because this gate runs through
// `rexec -- go test ./internal/sync/`.
func supplementaryGroup(t *testing.T) int {
	t.Helper()
	groups, err := os.Getgroups()
	if err != nil {
		t.Fatalf("read the supplementary groups of the account running this test: %v", err)
	}
	primary := os.Getegid()
	for _, gid := range groups {
		if gid != primary {
			return gid
		}
	}
	t.Fatalf("the account running this test (uid %d, primary gid %d) has no supplementary group, "+
		"so the ownership-only drift class of PV-T4-009 cannot be produced. "+
		"Operator remedy: grant the worker's rexec account a secondary group "+
		"(for example `usermod -aG <group> <account>`) and re-run; this case must not be skipped.",
		os.Geteuid(), primary)
	return -1
}

// PV-T4-009 (REQ-021): metadata-only drift is not repaired, survives a single
// `rexec clean --all`, and clears only when every entry naming the inode — each
// workspace and the context reference — has been unlinked.
//
// This is the disclosed contract, not a defect: modification time and ownership
// are deliberately not comparison inputs and are never written onto an existing
// entry, because such a write would land on an inode shared with workspaces the
// invocation does not own.
//
// Both drift classes run; neither may be skipped. The ownership class needs a
// supplementary group and fails with the operator remedy when the account has
// none (see supplementaryGroup).
func TestIntegrationDedupMetadataDriftIsNotRepaired(t *testing.T) {
	driftedMtime := time.Date(2001, time.September, 9, 1, 46, 40, 0, time.UTC)

	cases := []struct {
		name   string
		drift  func(t *testing.T, path string)
		assert func(t *testing.T, where string, st entryStat, want bool)
	}{
		{
			name: "modification time only",
			drift: func(t *testing.T, path string) {
				t.Helper()
				if err := os.Chtimes(path, driftedMtime, driftedMtime); err != nil {
					t.Fatalf("set the modification time of %s: %v", path, err)
				}
			},
			assert: func(t *testing.T, where string, st entryStat, want bool) {
				t.Helper()
				drifted := st.mtime == driftedMtime.UnixNano()
				if drifted != want {
					t.Errorf("%s: modification-time drift present = %v, want %v (%s)", where, drifted, want, st)
				}
			},
		},
		{
			name: "ownership only",
			drift: func(t *testing.T, path string) {
				t.Helper()
				if err := os.Chown(path, -1, supplementaryGroup(t)); err != nil {
					t.Fatalf("re-group %s: %v", path, err)
				}
			},
			assert: func(t *testing.T, where string, st entryStat, want bool) {
				t.Helper()
				drifted := int(st.gid) != os.Getegid()
				if drifted != want {
					t.Errorf("%s: ownership drift present = %v, want %v (%s)", where, drifted, want, st)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "ownership only" {
				supplementaryGroup(t) // fail before building a fixture we cannot use
			}
			f := newDedupFixture(t, false)
			a, b, c := f.workspace(t, "a"), f.workspace(t, "b"), f.workspace(t, "c")
			for _, ws := range []string{a, b, c} {
				f.mustPush(t, ws, f.reference)
			}

			rel := subjectObject(t, objectsDir(a))
			inWorkspace := func(ws string) string { return filepath.Join(objectsDir(ws), filepath.FromSlash(rel)) }
			inReference := filepath.Join(referenceObjects(f.reference), filepath.FromSlash(rel))

			original := statEntry(t, inWorkspace(a))
			tc.drift(t, inWorkspace(a))
			drifted := statEntry(t, inWorkspace(a))
			if drifted.ino != original.ino {
				t.Fatalf("the drift replaced the inode (%d -> %d); it must be a metadata-only change", original.ino, drifted.ino)
			}

			// Observed everywhere, because every entry names one inode.
			for _, ws := range []string{a, b, c} {
				tc.assert(t, ws, statEntry(t, inWorkspace(ws)), true)
			}
			tc.assert(t, "reference", statEntry(t, inReference), true)

			// No materialization repairs it, and none of them rebinds an entry:
			// the object's content still matches its source, so the comparator
			// has nothing to replace, and no pass applies metadata to an
			// existing entry.
			for _, ws := range []string{a, b, c} {
				f.mustPush(t, ws, f.reference)
			}
			for _, ws := range []string{a, b, c} {
				st := statEntry(t, inWorkspace(ws))
				if st.ino != drifted.ino {
					t.Errorf("%s: a materialization rebound the drifted entry from inode %d to %d", ws, drifted.ino, st.ino)
				}
				tc.assert(t, ws, st, true)
			}
			tc.assert(t, "reference", statEntry(t, inReference), true)

			// `rexec clean --all` in one workspace does not clear it: the cleaned
			// workspace's next materialization hardlinks the very same inode back
			// from the surviving reference. Inode identity is what proves it, and
			// it is why no surface may offer `clean --all` as the remedy.
			if err := os.RemoveAll(a); err != nil {
				t.Fatalf("clean %s: %v", a, err)
			}
			a = f.workspace(t, "a")
			f.mustPush(t, a, f.reference)
			relinked := statEntry(t, inWorkspace(a))
			if relinked.ino != drifted.ino {
				t.Errorf("after clean --all the workspace holds inode %d, want the surviving drifted inode %d", relinked.ino, drifted.ino)
			}
			tc.assert(t, a, relinked, true)

			// It clears only when every entry naming the inode is gone: each
			// workspace and, through `rexec reclaim`, the reference itself.
			//
			// The descriptor pins the drifted inode while its last name is
			// unlinked. Without it the filesystem may hand the freed number
			// straight to the fresh object, and the inequality below would
			// fail on a recycled number rather than on a surviving inode.
			pin, err := os.Open(inWorkspace(a))
			if err != nil {
				t.Fatalf("pin the drifted inode: %v", err)
			}
			defer func() { _ = pin.Close() }()
			for _, ws := range []string{a, b, c} {
				if err := os.RemoveAll(ws); err != nil {
					t.Fatalf("clean %s: %v", ws, err)
				}
			}
			if err := os.RemoveAll(f.reference); err != nil {
				t.Fatalf("reclaim the context reference: %v", err)
			}
			if err := os.MkdirAll(f.reference, 0o750); err != nil {
				t.Fatalf("re-create the context reference: %v", err)
			}
			a = f.workspace(t, "a")
			f.mustPush(t, a, f.reference)
			fresh := statEntry(t, inWorkspace(a))
			if fresh.ino == drifted.ino {
				t.Errorf("the object is still on the drifted inode %d after every entry was unlinked", fresh.ino)
			}
			tc.assert(t, a, fresh, false)
			f.assertProvable(t, a)
		})
	}
}

// PV-T4-010 (REQ-021): no pass changes the mode, owner or timestamps of an
// existing linked inode, so an untouched sibling's entry is exactly as it was
// while another workspace and the reference are repaired.
//
// The assertion is on all five readings at once — inode, mode, mtime, uid and
// gid — because an implementation that applied attributes to an existing entry
// would reach every workspace naming that inode, including ones the invocation
// was never asked to touch.
func TestIntegrationDedupNoMetadataWriteReachesASibling(t *testing.T) {
	f := newDedupFixture(t, false)
	a, b, c := f.workspace(t, "a"), f.workspace(t, "b"), f.workspace(t, "c")
	for _, ws := range []string{a, b, c} {
		f.mustPush(t, ws, f.reference)
	}

	rel := subjectObject(t, objectsDir(a))
	inWorkspace := func(ws string) string { return filepath.Join(objectsDir(ws), filepath.FromSlash(rel)) }

	// A second object, never damaged, carries the metadata-drift half below: the
	// damaged one is legitimately re-created in every workspace that is
	// materialized afterwards, which would confuse the two questions.
	rel2 := subjectObject(t, objectsDir(a), rel)
	drifted2 := func(ws string) string { return filepath.Join(objectsDir(ws), filepath.FromSlash(rel2)) }

	before := statEntry(t, inWorkspace(c))
	damageInPlace(t, inWorkspace(a))
	f.mustPush(t, a, f.reference)
	f.mustPush(t, b, f.reference)

	if after := statEntry(t, inWorkspace(c)); after.attributes() != before.attributes() {
		t.Errorf("the untouched sibling's entry changed while A and B were repaired: before %s, after %s", before, after)
	}

	// The same guarantee for an entry that is merely metadata-drifted: its
	// content still matches its source, so the comparator has nothing to
	// replace, and a pass that "helpfully" applied times would rewrite an inode
	// three workspaces name.
	when := time.Date(2003, time.March, 3, 3, 3, 3, 0, time.UTC)
	if err := os.Chtimes(drifted2(a), when, when); err != nil {
		t.Fatalf("set the modification time: %v", err)
	}
	beforeDrift := statEntry(t, drifted2(c))
	f.mustPush(t, a, f.reference)
	f.mustPush(t, b, f.reference)
	if after := statEntry(t, drifted2(c)); after.attributes() != beforeDrift.attributes() {
		t.Errorf("a materialization wrote metadata onto the shared inode: before %s, after %s", beforeDrift, after)
	}
}

// PV-T4-011 (REQ-022): sharing is objects-only.
//
// Every non-object file in every context — packed and unpacked refs,
// `packed-refs`, `shallow` where present, HEAD, the index and the generated
// config — holds link count exactly 1 and shares an inode with neither the
// reference nor the sibling, while the object files are shared. The
// `git update-ref` half is the behavioral form of the same boundary and is what
// a reader can check without stat: a ref update in one workspace is invisible in
// its sibling.
//
// The refuted construction this case exists to fail is `--link-dest` at the
// whole `{reference}/context` on a combined objects-and-refs pass, which would
// hardlink every unchanged regular file.
func TestIntegrationDedupObjectsOnlyKeepsMutableFilesPrivate(t *testing.T) {
	f := newDedupFixture(t, false)

	// A packed ref and an unpacked one, so both ref representations are present:
	// `packed-refs` is a single mutable file shared by every branch, which makes
	// it the most damaging file that could ever be shared by hardlink.
	git(t, f.home, f.local, "branch", "packed-branch")
	git(t, f.home, f.local, "pack-refs", "--all")
	git(t, f.home, f.local, "branch", "loose-branch")
	// `shallow` is absent from a full clone; the walk asserts on whatever the
	// allow-list actually materialized rather than requiring it to exist.
	gc, err := DiscoverGitContext(t.Context(), f.local)
	if err != nil {
		t.Fatalf("DiscoverGitContext: %v", err)
	}
	f.gc = gc

	a, b := f.workspace(t, "a"), f.workspace(t, "b")
	f.mustPush(t, a, f.reference)
	f.mustPush(t, b, f.reference)

	mustExist(t, filepath.Join(contextDir(a), "packed-refs"))
	mustExist(t, filepath.Join(contextDir(a), "refs", "heads", "loose-branch"))
	mustExist(t, filepath.Join(contextDir(a), "HEAD"))
	mustExist(t, filepath.Join(contextDir(a), "index"))
	mustExist(t, filepath.Join(contextDir(a), "config"))
	assertObjectsOnly(t, f.reference, a, b)

	for _, rel := range objectFiles(t, objectsDir(a)) {
		if !sameFile(t, filepath.Join(objectsDir(a), filepath.FromSlash(rel)), filepath.Join(objectsDir(b), filepath.FromSlash(rel))) {
			t.Errorf("object %s is not shared between the two workspaces", rel)
		}
	}

	// The behavioral form: a worker-side ref update in one workspace must not
	// appear in its sibling.
	git(t, f.home, a, "update-ref", "refs/heads/probe", f.head)
	if out, err := gitTry(f.home, b, "rev-parse", "--verify", "refs/heads/probe"); err == nil {
		t.Errorf("a ref created in one workspace is visible in its sibling as %s", out)
	}
	if out, err := gitTry(f.home, a, "rev-parse", "--verify", "refs/heads/probe"); err != nil {
		t.Errorf("the ref update did not take effect in its own workspace: %v\n%s", err, out)
	}
}

// PV-T4-006 (REQ-014): the FR-015 invariants are unchanged when the context is
// materialized against a shared reference.
//
// The reference introduces a new destination and a new argument at the rsync and
// removal boundaries, so the four properties the released opt-in rests on are
// re-proven with sharing switched on: the allow-list still decides disclosure,
// `--pull .git` is still refused in both opt-in states, the pre-command
// consistency proof still holds, and the local `.git` is still byte-identical
// afterwards — the transfer is one-way and nothing returns.
func TestIntegrationDedupPreservesTheFR015Invariants(t *testing.T) {
	f := newDedupFixture(t, false)
	ws := f.workspace(t, "a")

	localBefore := treeDigest(t, filepath.Join(f.local, ".git"))
	headBefore, err := LocalHead(t.Context(), f.local)
	if err != nil {
		t.Fatalf("LocalHead: %v", err)
	}

	excludes, err := BuildRootExcludes(f.local, config.SyncPolicy{GitContext: true})
	if err != nil {
		t.Fatalf("BuildRootExcludes: %v", err)
	}
	s := &Syncer{LocalRoot: f.local, RemoteWorktree: ws, Excludes: excludes, MaxPasses: 3, Stderr: os.Stderr}
	if _, err := s.Converge(t.Context()); err != nil {
		t.Fatalf("Converge: %v", err)
	}
	if err := s.PushGitContext(t.Context(), f.gc, f.reference); err != nil {
		t.Fatalf("PushGitContext: %v", err)
	}
	writeFile(t, filepath.Join(s.GitContextDest(), "config"), RemoteGitConfig(f.gc.ObjectFormat))

	// The allow-list still decides disclosure: the credential-bearing config and
	// the executable hook stay on the workstation, in the mirror and in the
	// reference alike.
	dest := s.GitContextDest()
	mustNotExist(t, filepath.Join(dest, "hooks"))
	mustNotExist(t, filepath.Join(dest, "logs"))
	for _, root := range []string{ws, f.reference} {
		if found := grepTree(t, root, "HOOKANDCONFIGSECRET"); len(found) > 0 {
			t.Errorf("local Git config or hook content reached %s at %v", root, found)
		}
	}
	if got := readBytes(t, filepath.Join(dest, "config")); string(got) != RemoteGitConfig(f.gc.ObjectFormat) {
		t.Error("the materialized config is not the generated one")
	}

	// The `--pull .git` refusal is unchanged, and it is what keeps the context
	// one-way: without it the whole directory could be rsynced back over the
	// local repository's metadata.
	for _, artifact := range []string{".git", ".git/objects", "./.git/config"} {
		if _, err := safety.ValidateRelativeArtifact(artifact); !errors.Is(err, safety.ErrGitMetadata) {
			t.Errorf("ValidateRelativeArtifact(%q) error = %v, want ErrGitMetadata", artifact, err)
		}
	}

	// The pre-command consistency proof still holds, and the local repository is
	// byte-identical afterwards.
	headAfter, err := LocalHead(t.Context(), f.local)
	if err != nil {
		t.Fatalf("LocalHead: %v", err)
	}
	if headAfter != headBefore {
		t.Errorf("local HEAD moved during the transfer: %s -> %s", headBefore, headAfter)
	}
	remoteHead := strings.TrimSpace(string(readBytes(t, filepath.Join(dest, "HEAD"))))
	if resolved, err := gitTry(f.home, ws, "rev-parse", "HEAD"); err != nil {
		t.Errorf("git rev-parse HEAD on the mirror: %v\n%s", err, resolved)
	} else if resolved != headBefore {
		t.Errorf("the mirror resolves HEAD to %s, want %s (remote HEAD file: %q)", resolved, headBefore, remoteHead)
	}
	if after := treeDigest(t, filepath.Join(f.local, ".git")); after != localBefore {
		t.Error("the local .git changed during a materialization; the transfer must be one-way")
	}
}

// treeDigest reduces a whole directory tree to one digest over its sorted
// relative paths, modes and contents, so "byte-identical afterwards" is a single
// comparison rather than a walk in every caller.
func treeDigest(t *testing.T, root string) string {
	t.Helper()
	h := sha256.New()
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, relErr := filepath.Rel(root, p)
		if relErr != nil {
			return relErr
		}
		fi, infoErr := d.Info()
		if infoErr != nil {
			return infoErr
		}
		// hash.Hash.Write never returns an error, so the digest is accumulated
		// through Write rather than Fprintf, which would leave an error the
		// repository's errcheck gate insists on handling for no gain.
		h.Write(fmt.Appendf(nil, "%s\x00%04o\x00", filepath.ToSlash(rel), fi.Mode().Perm()))
		if fi.Mode().IsRegular() {
			h.Write(readBytes(t, p))
		}
		h.Write([]byte{0})
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// PV-T4-012 (REQ-021; 2026-08-31 Codex review, finding 3): a **readable**
// mode-only drift is repaired onto a new inode in the materialized workspace
// and in the reference, while every sibling keeps the old inode and the drifted
// mode.
//
// The distinction from TestIntegrationDedupModeRepairIsPerWorkspace is the
// whole point of this case and is not a duplicate: that one stages mode 000,
// which the detection pass cannot read at all, so rsync reports it as a content
// difference (`>f.st......`) and the repair parser accepted it for the wrong
// reason. A readable drift such as 444 -> 777 itemizes as an attribute-only
// record (`.f...p.....`), which the released parser dropped — leaving the
// applying pass to `chmod` the shared inode and export the correction to every
// sibling workspace. 777 is chosen rather than 555 so the drift is unambiguous
// in both directions and cannot coincide with the source mode.
func TestIntegrationDedupReadableModeDriftRepairsOnANewInode(t *testing.T) {
	f := newDedupFixture(t, false)
	a, b, c := f.workspace(t, "a"), f.workspace(t, "b"), f.workspace(t, "c")
	for _, ws := range []string{a, b, c} {
		f.mustPush(t, ws, f.reference)
	}

	rel := subjectObject(t, objectsDir(a))
	inWorkspace := func(ws string) string { return filepath.Join(objectsDir(ws), filepath.FromSlash(rel)) }
	inReference := filepath.Join(referenceObjects(f.reference), filepath.FromSlash(rel))
	sourceMode := statEntry(t, filepath.Join(f.gc.CommonDir, GitContextObjectsDirName, filepath.FromSlash(rel))).mode
	if sourceMode == 0o777 {
		t.Fatalf("the source object is already mode 777; the staged drift would be invisible")
	}

	const drifted = os.FileMode(0o777)
	if err := os.Chmod(inWorkspace(a), drifted); err != nil {
		t.Fatalf("chmod the shared object: %v", err)
	}
	for _, ws := range []string{a, b, c} {
		if got := statEntry(t, inWorkspace(ws)).mode; got != drifted {
			t.Fatalf("%s: the shared object has mode %04o, want %04o: the exposure is not being observed", ws, got, drifted)
		}
	}
	beforeB, beforeC := statEntry(t, inWorkspace(b)), statEntry(t, inWorkspace(c))
	if got := statEntry(t, inReference).mode; got != drifted {
		t.Fatalf("the reference's object has mode %04o, want %04o", got, drifted)
	}

	f.mustPush(t, a, f.reference)

	afterA, afterRef := statEntry(t, inWorkspace(a)), statEntry(t, inReference)
	if afterA.ino == beforeB.ino {
		t.Errorf("A's object was repaired on the shared inode %d instead of being re-created", afterA.ino)
	}
	if afterA.mode != sourceMode {
		t.Errorf("A's object has mode %04o, want the source mode %04o: the drift was not repaired", afterA.mode, sourceMode)
	}
	if afterRef.ino == beforeB.ino {
		t.Errorf("the reference's object was repaired on the shared inode %d", afterRef.ino)
	}
	if afterRef.mode != sourceMode {
		t.Errorf("the reference's object has mode %04o, want %04o", afterRef.mode, sourceMode)
	}
	f.assertProvable(t, a)

	for name, before := range map[string]entryStat{b: beforeB, c: beforeC} {
		if got := statEntry(t, inWorkspace(name)); got.ino != before.ino || got.mode != drifted {
			t.Errorf("%s changed without being materialized: before %s, after %s", name, before, got)
		}
	}

	// Eventual, per-workspace repair: B clears its own drift and C keeps it.
	f.mustPush(t, b, f.reference)
	if got := statEntry(t, inWorkspace(b)); got.mode != sourceMode || got.ino == beforeB.ino {
		t.Errorf("B was not repaired by its own materialization: %s", got)
	}
	if got := statEntry(t, inWorkspace(c)); got.ino != beforeC.ino || got.mode != drifted {
		t.Errorf("C changed while B was repaired: before %s, after %s", beforeC, got)
	}
}

// PV-T4-013 (REQ-021; 2026-08-31 Codex review, finding 3): a `chmod` landing
// **between** an object pass's detection dry run and its applying transfer
// still reaches no existing inode.
//
// The repair list is computed by a dry run that has already finished, so it is
// stale by construction and a parser fix alone leaves the exposure intact. The
// drift is staged on the reference's entry rather than on the workspace's,
// because the D-005 pre-removal empties the workspace's object store before its
// own detection runs, so the reference pass is the one that faces a populated
// destination and a stale list.
//
// The invariant proven is not "the drift is repaired now" — FR-029 specifies
// repair as eventual — but "no sibling's inode was written". The second
// materialization then shows the deferred repair actually arrives.
func TestIntegrationDedupChmodBetweenDetectionAndTransferReachesNoInode(t *testing.T) {
	f := newDedupFixture(t, false)
	a, b, c := f.workspace(t, "a"), f.workspace(t, "b"), f.workspace(t, "c")
	for _, ws := range []string{a, b, c} {
		f.mustPush(t, ws, f.reference)
	}

	rel := subjectObject(t, objectsDir(a))
	inWorkspace := func(ws string) string { return filepath.Join(objectsDir(ws), filepath.FromSlash(rel)) }
	inReference := filepath.Join(referenceObjects(f.reference), filepath.FromSlash(rel))
	sourceMode := statEntry(t, filepath.Join(f.gc.CommonDir, GitContextObjectsDirName, filepath.FromSlash(rel))).mode
	before := statEntry(t, inReference)

	const drifted = os.FileMode(0o777)
	referenceDetect := withTrailingSlash(referenceObjects(f.reference))
	var staged bool
	m := f.pushHooked(t, a, f.reference, func(argv []string) {
		if staged || !slices.Contains(argv, "--dry-run") || argv[len(argv)-1] != referenceDetect {
			return
		}
		staged = true
		if err := os.Chmod(inReference, drifted); err != nil {
			t.Errorf("stage the racing chmod: %v", err)
		}
	})
	if m.err != nil {
		t.Fatalf("PushGitContext into %s: %v", a, m.err)
	}
	if !staged {
		t.Fatalf("the reference's detection pass never ran, so the race was never staged; argv recorded: %v", m.argv)
	}

	// The applying pass met an entry that had drifted since the dry run. It
	// must have skipped it entirely: same inode, still carrying the drift.
	after := statEntry(t, inReference)
	if after.ino != before.ino {
		t.Errorf("the reference's entry was rebound from inode %d to %d; nothing in this window may replace it", before.ino, after.ino)
	}
	if after.mode != drifted {
		t.Errorf("the reference's entry was chmod-ed in place to %04o; that write reaches every workspace naming inode %d",
			after.mode, before.ino)
	}
	for _, ws := range []string{b, c} {
		got := statEntry(t, inWorkspace(ws))
		if got.ino != before.ino || got.mode != drifted {
			t.Errorf("%s was reached by the racing materialization: want inode %d mode %04o, got %s",
				ws, before.ino, drifted, got)
		}
	}

	// Eventual repair: the next materialization's dry run does see the drift.
	f.mustPush(t, a, f.reference)
	repaired := statEntry(t, inReference)
	if repaired.ino == before.ino || repaired.mode != sourceMode {
		t.Errorf("the deferred repair did not arrive on the next materialization: %s", repaired)
	}
	f.assertProvable(t, a)
}
