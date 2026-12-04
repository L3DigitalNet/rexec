package remote

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	iexec "github.com/L3DigitalNet/rexec/internal/exec"
)

// countingShRunner is shRunner that counts sessions, so PV-T6-001 can prove the
// batch costs one worker session whatever the path count while still executing
// the real script against a real tree.
type countingShRunner struct {
	shRunner
	sessions int
}

func (r *countingShRunner) Run(ctx context.Context, c iexec.Cmd) (int, error) {
	r.sessions++
	return r.shRunner.Run(ctx, c)
}

func (r *countingShRunner) Output(ctx context.Context, c iexec.Cmd) (string, int, error) {
	r.sessions++
	return r.shRunner.Output(ctx, c)
}

func (r *countingShRunner) Start(ctx context.Context, c iexec.Cmd) (iexec.Process, error) {
	r.sessions++
	return r.shRunner.Start(ctx, c)
}

func requireRealpath(t *testing.T) {
	t.Helper()
	for _, tool := range []string{"sh", "realpath"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("no %s available", tool)
		}
	}
}

// canonicalRoot returns a fresh workspace root and its canonical form: the
// temporary directory may itself sit below a symlink (/var on macOS), and every
// canonical path the resolvers report is spelled from the resolved root.
func canonicalRoot(t *testing.T) (root, canonical string) {
	t.Helper()
	root = filepath.Join(t.TempDir(), "ws")
	if err := os.Mkdir(root, 0o750); err != nil {
		t.Fatal(err)
	}
	canonical, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	return root, canonical
}

func mkfile(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func mklink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

// PV-T6-001 (FR-041, D-009): over one real tree, every batched record equals
// what the released single-path resolver and type probe report for the same
// request, including the per-path failures, and the whole batch is one session.
func TestResolveManyMatchesTheSinglePathResolver(t *testing.T) {
	requireRealpath(t)
	root, _ := canonicalRoot(t)
	outside := t.TempDir()
	mkfile(t, filepath.Join(outside, "secret"))

	mkfile(t, filepath.Join(root, "file.txt"))
	mkfile(t, filepath.Join(root, "dir", "nested.bin"))
	mkfile(t, filepath.Join(root, "with space", "inner file"))
	mkfile(t, filepath.Join(root, "-lead"))
	mkfile(t, filepath.Join(root, "-dash dir", "x"))
	// Shell metacharacters prove the targets travel as argv, never as script
	// text: interpolated, either name would break or rewrite the script.
	mkfile(t, filepath.Join(root, "it's $HOME `x`"))
	// The canonical path is the remainder of its record, so an embedded tab is
	// data, not a field separator.
	mkfile(t, filepath.Join(root, "has\ttab"))
	mklink(t, "file.txt", filepath.Join(root, "renamed-file"))
	mklink(t, "dir", filepath.Join(root, "renamed-dir"))
	mklink(t, "dir", filepath.Join(root, "alias"))
	mklink(t, outside, filepath.Join(root, "escape"))
	mklink(t, filepath.Join(outside, "secret"), filepath.Join(root, "escape-file"))
	// A FIFO is neither directory nor regular file; the released probe's
	// `[ -e ]` branch calls it a file, and so must the batch.
	if err := syscall.Mkfifo(filepath.Join(root, "fifo"), 0o600); err != nil {
		t.Fatal(err)
	}

	targets := []string{
		"file.txt",
		"dir",
		"dir/nested.bin",
		"with space/inner file",
		"with space",
		"-lead",
		"-dash dir",
		"it's $HOME `x`",
		"has\ttab",
		"renamed-file",
		"renamed-dir",
		"alias/nested.bin",
		"missing",
		"escape",
		"escape/secret",
		"escape-file",
		"fifo",
		"dir/missing",
	}

	runner := &countingShRunner{}
	c := testClient(runner)
	batch, err := c.ResolveManyUnderRoot(t.Context(), root, targets)
	if err != nil {
		t.Fatalf("ResolveManyUnderRoot() = %v", err)
	}
	if runner.sessions != 1 {
		t.Fatalf("sessions = %d, want 1", runner.sessions)
	}
	if len(batch.Paths) != len(targets) {
		t.Fatalf("records = %d, want %d", len(batch.Paths), len(targets))
	}

	single := testClient(shRunner{})
	failures := 0
	for i, target := range targets {
		got := batch.Paths[i]
		if got.Target != target {
			t.Errorf("record %d target = %q, want %q", i, got.Target, target)
		}
		wantPath, wantErr := single.ResolveUnderRoot(t.Context(), root, target)
		if wantErr != nil {
			failures++
			if got.Err == nil || KindOf(got.Err) != KindOf(wantErr) {
				t.Errorf("%q: batch err = %v (kind %v), single-path err = %v (kind %v)",
					target, got.Err, KindOf(got.Err), wantErr, KindOf(wantErr))
			}
			continue
		}
		wantDir, dirErr := single.ArtifactIsDirUnderRoot(t.Context(), root, target)
		if dirErr != nil {
			t.Fatalf("%q: single-path type probe = %v", target, dirErr)
		}
		if got.Err != nil || got.Canonical != wantPath || got.IsDir != wantDir {
			t.Errorf("%q: batch = (%q, dir %t, %v), single-path = (%q, dir %t)",
				target, got.Canonical, got.IsDir, got.Err, wantPath, wantDir)
		}
	}
	// Guards the fixture: the parity loop is vacuous for failures unless the
	// tree really produces the missing and escaping cases named above.
	if failures != 5 {
		t.Errorf("single-path failures = %d, want 5 (missing, escape, escape/secret, escape-file, dir/missing)", failures)
	}
}

// PV-T6-001 (FR-041, NFR-007): one session at 1, 5 and 25 paths.
func TestResolveManyUsesOneSessionRegardlessOfPathCount(t *testing.T) {
	requireRealpath(t)
	for _, n := range []int{1, 5, 25} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			root, canonical := canonicalRoot(t)
			targets := make([]string, n)
			for i := range targets {
				targets[i] = fmt.Sprintf("out/f%02d", i)
				mkfile(t, filepath.Join(root, targets[i]))
			}

			runner := &countingShRunner{}
			batch, err := testClient(runner).ResolveManyUnderRoot(t.Context(), root, targets)
			if err != nil {
				t.Fatalf("ResolveManyUnderRoot() = %v", err)
			}
			if runner.sessions != 1 {
				t.Errorf("sessions = %d, want 1", runner.sessions)
			}
			if batch.Root != canonical {
				t.Errorf("root = %q, want %q", batch.Root, canonical)
			}
			for i, got := range batch.Paths {
				want := canonical + "/" + targets[i]
				if got.Err != nil || got.Canonical != want || got.IsDir {
					t.Errorf("record %d = (%q, dir %t, %v), want (%q, file)", i, got.Canonical, got.IsDir, got.Err, want)
				}
			}
		})
	}
}

// A canonical path holding a newline cannot be framed as one record; the
// released resolver called it a ControlFailure for that one path, and the
// batch must too, without disturbing the neighbours.
func TestResolveManyReportsAnUnrepresentablePathOnItsOwn(t *testing.T) {
	requireRealpath(t)
	root, canonical := canonicalRoot(t)
	mkfile(t, filepath.Join(root, "we\nird", "f"))
	mklink(t, "we\nird", filepath.Join(root, "plain"))
	mkfile(t, filepath.Join(root, "ok"))

	batch, err := testClient(shRunner{}).ResolveManyUnderRoot(t.Context(), root, []string{"plain", "ok"})
	if err != nil {
		t.Fatalf("ResolveManyUnderRoot() = %v", err)
	}
	if _, singleErr := testClient(shRunner{}).ResolveUnderRoot(t.Context(), root, "plain"); KindOf(singleErr) != ControlFailure {
		t.Fatalf("single-path err = %v, want ControlFailure (fixture assumption)", singleErr)
	}
	if KindOf(batch.Paths[0].Err) != ControlFailure {
		t.Errorf("plain: err = %v, want ControlFailure", batch.Paths[0].Err)
	}
	if got := batch.Paths[1]; got.Err != nil || got.Canonical != canonical+"/ok" {
		t.Errorf("sibling = (%q, %v), want resolved", got.Canonical, got.Err)
	}
}

// A canonical name ending in a newline is the case `$()` hides: stripped, it
// names the different, existing "end" — here a symlink out of the root. The
// batch must report the path unrepresentable rather than resolve it to "end".
func TestResolveManyDoesNotTruncateATrailingNewline(t *testing.T) {
	requireRealpath(t)
	root, _ := canonicalRoot(t)
	outside := t.TempDir()
	mkfile(t, filepath.Join(root, "end\n"))
	mklink(t, outside, filepath.Join(root, "end"))
	mklink(t, "end\n", filepath.Join(root, "trail"))

	batch, err := testClient(shRunner{}).ResolveManyUnderRoot(t.Context(), root, []string{"trail"})
	if err != nil {
		t.Fatalf("ResolveManyUnderRoot() = %v", err)
	}
	if got := batch.Paths[0]; KindOf(got.Err) != ControlFailure {
		t.Errorf("trail = (%q, %v), want ControlFailure", got.Canonical, got.Err)
	}
}

// A target the local validator rejects fails on its own as a ClientFailure,
// exactly as ResolveUnderRoot reported it, and never reaches the worker.
func TestResolveManyRejectsInvalidTargetsLocallyAndPerPath(t *testing.T) {
	requireRealpath(t)
	root, canonical := canonicalRoot(t)
	mkfile(t, filepath.Join(root, "good"))

	runner := &countingShRunner{}
	targets := []string{"../escape", "good", "a\nb", ""}
	batch, err := testClient(runner).ResolveManyUnderRoot(t.Context(), root, targets)
	if err != nil {
		t.Fatalf("ResolveManyUnderRoot() = %v", err)
	}
	if runner.sessions != 1 {
		t.Errorf("sessions = %d, want 1", runner.sessions)
	}
	for _, i := range []int{0, 2, 3} {
		if KindOf(batch.Paths[i].Err) != ClientFailure {
			t.Errorf("%q: err = %v, want ClientFailure", targets[i], batch.Paths[i].Err)
		}
	}
	if got := batch.Paths[1]; got.Err != nil || got.Canonical != canonical+"/good" {
		t.Errorf("good = (%q, %v), want resolved", got.Canonical, got.Err)
	}

	// With nothing valid left there is nothing to ask the worker.
	none := &countingShRunner{}
	batch, err = testClient(none).ResolveManyUnderRoot(t.Context(), root, []string{"../x"})
	if err != nil || none.sessions != 0 || len(batch.Paths) != 1 || KindOf(batch.Paths[0].Err) != ClientFailure {
		t.Errorf("all-invalid batch = (%+v, %v), sessions %d; want one ClientFailure record and no session", batch, err, none.sessions)
	}
}

// A missing root fails every path, with the classification the released
// resolver gave each of them.
func TestResolveManyMissingRootFailsTheBatch(t *testing.T) {
	requireRealpath(t)
	root := filepath.Join(t.TempDir(), "absent")
	_, err := testClient(shRunner{}).ResolveManyUnderRoot(t.Context(), root, []string{"a", "b"})
	if KindOf(err) != RemoteExit {
		t.Fatalf("err = %v (kind %v), want RemoteExit", err, KindOf(err))
	}
	if _, single := testClient(shRunner{}).ResolveUnderRoot(t.Context(), root, "a"); KindOf(single) != RemoteExit {
		t.Fatalf("single-path err = %v, want RemoteExit (parity assumption)", single)
	}
}

// PV-T6-001 negative controls: worker output is untrusted, so any framing
// deviation fails every path as one ControlFailure rather than attributing a
// record to the wrong path. Each response answers three targets under
// /srv/ws.
func TestResolveManyFailsClosedOnMalformedResponses(t *testing.T) {
	const (
		head = "root\t/srv/ws\n"
		a    = "ok\tf\t/srv/ws/a\n"
		b    = "ok\td\t/srv/ws/b\n"
		c    = "err\tunresolvable\n"
	)
	for name, stdout := range map[string]string{
		"empty":                   "",
		"short":                   head + a + b,
		"long":                    head + a + b + c + c,
		"header missing":          a + b + c,
		"header reordered last":   a + b + c + head,
		"header after one record": a + head + b + c,
		"duplicate header":        head + head + a + b,
		"unknown status token":    head + "OK\tf\t/srv/ws/a\n" + b + c,
		"unknown type token":      head + "ok\tx\t/srv/ws/a\n" + b + c,
		"ok without path":         head + "ok\tf\t\n" + b + c,
		"ok without fields":       head + "ok\n" + b + c,
		"relative path":           head + "ok\tf\tsrv/ws/a\n" + b + c,
		"path outside root":       head + "ok\tf\t/etc/passwd\n" + b + c,
		"path is the root":        head + "ok\td\t/srv/ws\n" + b + c,
		"sibling-prefix root":     head + "ok\tf\t/srv/ws-evil/a\n" + b + c,
		"unknown err reason":      head + a + b + "err\tmaybe\n",
		"err reason missing":      head + a + b + "err\n",
		"unterminated last line":  head + a + b + strings.TrimSuffix(c, "\n"),
		"carriage return in path": head + "ok\tf\t/srv/ws/a\r\n" + b + c,
		"relative header root":    "root\tsrv/ws\n" + a + b + c,
		"empty header root":       "root\t\n" + a + b + c,
		"header root is slash":    "root\t/\n" + "ok\tf\t/a\n" + b + c,
	} {
		t.Run(name, func(t *testing.T) {
			f := &fakeRunner{responses: []response{{stdout: stdout}}}
			batch, err := testClient(f).ResolveManyUnderRoot(t.Context(), "/srv/ws", []string{"a", "b", "c"})
			if KindOf(err) != ControlFailure {
				t.Fatalf("err = %v (kind %v), want ControlFailure", err, KindOf(err))
			}
			if batch.Paths != nil {
				t.Errorf("records = %+v, want none: a malformed response attributes nothing", batch.Paths)
			}
			if len(f.calls) != 1 {
				t.Errorf("sessions = %d, want 1", len(f.calls))
			}
		})
	}

	// Positive control for the fixture above: the same three records, well
	// framed, parse.
	f := &fakeRunner{responses: []response{{stdout: head + a + b + c}}}
	batch, err := testClient(f).ResolveManyUnderRoot(t.Context(), "/srv/ws", []string{"a", "b", "c"})
	if err != nil {
		t.Fatalf("well-formed response: %v", err)
	}
	if batch.Root != "/srv/ws" || batch.Paths[0].Canonical != "/srv/ws/a" || batch.Paths[0].IsDir ||
		!batch.Paths[1].IsDir || KindOf(batch.Paths[2].Err) != RemoteExit {
		t.Errorf("well-formed response parsed as %+v", batch)
	}
}

// The batch is one control session: it is built by the same pre-session choke
// point as every other session, so a bound client sends it over the master.
func TestResolveManyRoutesThroughTheBoundMaster(t *testing.T) {
	f := newBoundFixture(t)
	f.client.Mux.Seal()

	// The routing runner answers sessions with no output, which is itself a
	// malformed response.
	if _, err := f.client.ResolveManyUnderRoot(t.Context(), "/srv/ws", []string{"a", "b", "c"}); KindOf(err) != ControlFailure {
		t.Errorf("err = %v, want ControlFailure for an empty response", err)
	}
	got := f.runner.recorded()
	if len(got) != 1 {
		t.Fatalf("sessions = %q, want exactly one", got)
	}
	if !slices.Contains(got[0], "ControlPath="+f.dir.SocketPath) || !slices.Contains(got[0], "ProxyCommand=false") {
		t.Errorf("argv = %q, want the bound session options", got[0])
	}
}
