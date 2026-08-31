package remote

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// FR-031's publication ordering, proved from inside the creation interval
// (plan T9, REQ-019; proof PV-T9-003).
//
// The property under test is that publication admits no partial read: a party
// that meets a bootstrap mid-publication either finds no object at all, or
// finds a complete token — never a prefix of one, and never a token it had to
// complete or repair itself. That is a property of the ORDER of the bootstrap's
// steps, so every case here pauses the real holder script at one named point
// inside that order and makes its observations there, rather than sampling a
// race.
//
// The pause is a `flock` shim on PATH matching one exact call site, which is
// the same staging convention cmd/rexec's exclusion_custody_test.go uses. It
// cannot recurse: the shim resolves util-linux flock by absolute path, captured
// before the shim directory reaches PATH.
//
// Requirements: Linux plus the worker baseline tools requireWorkerTools checks;
// a host without them skips, because their absence is not a defect here.

// pubGate is a rendezvous between this test and the paused shim: the shim
// reports arrival by creating `reached` and then blocks until this test creates
// `open`. Two files and no sleep on the test's side, so no observation below
// can pass because a timing guess happened to hold.
type pubGate struct{ reached, open string }

func newPubGate(t *testing.T) pubGate {
	t.Helper()
	dir := t.TempDir()
	return pubGate{reached: filepath.Join(dir, "reached"), open: filepath.Join(dir, "open")}
}

// shell renders the blocking snippet the shim embeds. `sleep` is the only
// external command it uses, and the shim never shadows that one.
func (g pubGate) shell() string {
	return "printf 'x\\n' > '" + g.reached + "'\n" +
		"while [ ! -e '" + g.open + "' ]; do sleep 0.05; done\n"
}

func (g pubGate) await(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(g.reached); err == nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the staged pause point inside the publication sequence was never reached")
}

func (g pubGate) release(t *testing.T) {
	t.Helper()
	if err := os.WriteFile(g.open, []byte("x"), 0o600); err != nil {
		t.Fatalf("release the staged pause: %v", err)
	}
}

// pauseFlockAt installs a `flock` shim that pauses at one call site, either
// before or after the real lock operation, and puts it first on PATH for the
// rest of the case.
//
// Cross-file contract with the publication sequence in exclusionHolderScript:
// the patterns are the argv of its `flock -x 7` and `flock -u 7` call sites. A
// reshaped sequence stops matching, which is why every case also asserts that
// the pause was actually reached.
func pauseFlockAt(t *testing.T, pattern string, afterTheLock bool, g pubGate) {
	t.Helper()
	real, err := exec.LookPath("flock")
	if err != nil {
		t.Skipf("util-linux flock is not available here: %v", err)
	}
	dir := t.TempDir()
	body := "#!/bin/sh\ncase \"$*\" in\n" + pattern + ")\n"
	if afterTheLock {
		body += "'" + real + "' \"$@\"\nrc=$?\n" + g.shell() + "exit $rc\n"
	} else {
		body += g.shell() + "exec '" + real + "' \"$@\"\n"
	}
	body += ";;\nesac\nexec '" + real + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "flock"), []byte(body), 0o700); err != nil { // #nosec G306 -- the shim must be executable by this test's own user.
		t.Fatalf("write the flock shim: %v", err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// PV-T9-003: at every point inside the creation interval, the object's bytes
// are either absent or the complete token, and a shared acquirer meeting the
// bootstrap there either fails closed or acquires a complete token — it never
// reads, completes, or repairs a partial one.
func TestPublicationAdmitsNoPartialRead(t *testing.T) {
	for _, tc := range []struct {
		name    string
		pattern string
		after   bool
		// failsClosed is the disclosed micro-gap between the O_EXCL create and
		// the first exclusive flock (plan R-003): a shared acquirer that wins
		// the lock there finds an empty object, which is not a well-formed
		// token, and fails closed under ERR-012 rather than waiting for bytes
		// that are not yet there. It is the one point at which the reader does
		// not succeed, and it still never sees a partial token.
		failsClosed bool
		// wantBytes is what the object's own bytes must be at the pause point:
		// empty, or the complete published token. Any prefix of the token would
		// be a partial publication.
		wantEmpty bool
	}{
		{name: "between the exclusive create and the first exclusive lock", pattern: `"-x 7"`, failsClosed: true, wantEmpty: true},
		{name: "under the exclusive hold before the token is written", pattern: `"-x 7"`, after: true, wantEmpty: true},
		{name: "after the token is written, still under the exclusive hold", pattern: `"-u 7"`, wantEmpty: false},
		{name: "inside the unlock gap between the release and the shared re-acquisition", pattern: `"-u 7"`, after: true, wantEmpty: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requireWorkerTools(t)

			ctx := t.Context()
			root, workspace, worktree := holderTree(t)
			object := ExclusionObjectPath(workspace)

			g := newPubGate(t)
			pauseFlockAt(t, tc.pattern, tc.after, g)

			// The bootstrap is started asynchronously because it is the party
			// being paused: it reports its hold only after this test releases
			// the gate.
			type held struct {
				session *Session
				triple  IdentityTriple
				err     error
			}
			bootstrapped := make(chan held, 1)
			go func() {
				s, triple, err := startHolder(t, ctx, root, workspace, worktree)
				bootstrapped <- held{s, triple, err}
			}()
			g.await(t)

			// The object's own bytes at the staged point. Never a prefix: the
			// token reaches the file in one write under the exclusive hold, so
			// the only two states the interval can expose are "nothing yet" and
			// "all of it".
			body, err := os.ReadFile(object) // #nosec G304 -- the path is inside this test's sandbox.
			if err != nil {
				t.Fatalf("the object is missing at the staged point: %v", err)
			}
			switch {
			case tc.wantEmpty && len(body) != 0:
				t.Errorf("the object carries %q before the token was written, want no bytes at all", body)
			case !tc.wantEmpty && !ValidGenerationToken(strings.TrimSpace(string(body))):
				t.Errorf("the object carries the partial or malformed token %q", body)
			}

			// A second shared acquirer meets the bootstrap exactly here.
			readerDone := make(chan held, 1)
			go func() {
				s, triple, err := startHolder(t, ctx, root, workspace, worktree)
				readerDone <- held{s, triple, err}
			}()

			var reader held
			if tc.failsClosed {
				// The reader is not blocked at this point — the publisher holds
				// no lock yet — so its answer arrives without releasing the
				// gate, and it must be a refusal.
				reader = <-readerDone
				if reader.err == nil {
					reader.session.Close()
					t.Fatal("a shared acquirer accepted an object whose token had not been published")
				}
				g.release(t)
			} else {
				g.release(t)
				reader = <-readerDone
				if reader.err != nil {
					t.Fatalf("a shared acquirer meeting the publication failed: %v", reader.err)
				}
				defer reader.session.Close()
			}

			publisher := <-bootstrapped
			if publisher.err != nil {
				t.Fatalf("the paused bootstrap never completed: %v", publisher.err)
			}
			defer publisher.session.Close()
			if !ValidGenerationToken(publisher.triple.Token) {
				t.Fatalf("the bootstrap published the malformed token %q", publisher.triple.Token)
			}
			if !tc.failsClosed && !reader.triple.Equal(publisher.triple) {
				t.Errorf("the reader holds a different object than the publisher published")
			}
			final, err := os.ReadFile(object) // #nosec G304 -- the path is inside this test's sandbox.
			if err != nil || strings.TrimSpace(string(final)) != publisher.triple.Token {
				t.Errorf("the object's final bytes are %q, want the published token: %v", final, err)
			}
		})
	}
}

// PV-T9-003: the object is exclusively locked for the whole of the interval in
// which its bytes are incomplete, and free again once they are complete.
//
// This is the exclusion oracle a remover uses, taken from an independent
// process because an flock is held per open file description. It is the
// decisive control for the case above: without it, "the reader saw a complete
// token" could be explained by the reader having simply been late.
func TestPublicationHoldsTheObjectExclusivelyWhileItsBytesAreIncomplete(t *testing.T) {
	requireWorkerTools(t)

	ctx := t.Context()
	root, workspace, worktree := holderTree(t)
	object := ExclusionObjectPath(workspace)

	g := newPubGate(t)
	pauseFlockAt(t, `"-x 7"`, true, g)

	type held struct {
		session *Session
		triple  IdentityTriple
		err     error
	}
	done := make(chan held, 1)
	go func() {
		s, triple, err := startHolder(t, ctx, root, workspace, worktree)
		done <- held{s, triple, err}
	}()
	g.await(t)

	probe := exec.Command("flock", "-n", "-x", object, "true") // #nosec G204 -- flock comes from PATH and the operand is this test's fixture.
	if err := probe.Run(); err == nil {
		t.Error("the object was exclusively lockable while its token had not been written")
	}
	g.release(t)

	published := <-done
	if published.err != nil {
		t.Fatalf("the paused bootstrap never completed: %v", published.err)
	}
	if res := published.session.Close(); res.Err != nil {
		t.Fatalf("Close() = %+v", res)
	}
	after := exec.Command("flock", "-n", "-x", object, "true") // #nosec G204 -- flock comes from PATH and the operand is this test's fixture.
	if err := after.Run(); err != nil {
		t.Errorf("the object is still held after the publication ended and the span was released: %v", err)
	}
}
