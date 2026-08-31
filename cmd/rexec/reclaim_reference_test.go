package main

import (
	"context"
	"errors"
	"os"
	osexec "os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/L3DigitalNet/remote-execution/internal/config"
	"github.com/L3DigitalNet/remote-execution/internal/remote"
	"github.com/L3DigitalNet/remote-execution/internal/sync"
	"github.com/L3DigitalNet/remote-execution/internal/workspace"
)

// The shared Git-context reference as an ordinary `reclaim` entry (FR-029,
// REQ-011 and REQ-023; proofs PV-T5-001, PV-T5-002 and PV-T5-003).
//
// The claim these cases carry is a negative one: `reclaim` needs no code of its
// own for the reference. Nothing in cmd/rexec/reclaim.go knows a reference
// exists, so the reference must be dated by the same `stamp` signal, reported
// in the same table, and removed by the same rename-then-delete as any
// workspace — and it must be, because the reference has no collector of its
// own. If these cases ever require a change to reclaim.go, the compatibility
// argument behind FR-029 has failed rather than the test: raise it instead of
// special-casing the name there.
//
// The released half matters just as much. A v0.5.0 client that meets a
// reference on a shared worker must date, report and remove it exactly as this
// one does, because a released client that skipped the entry would leave the
// reference to accumulate forever with nothing able to reclaim it. The oracle of
// record for the released behavior is the retained binary
// `bin/rexec-v0.5.0.rollback` (sha256
// 599115d31a32421e4e5fa8e5dee6d164a6c7eca142aa1598d0926f78378948af, verified
// against the installed v0.5.0); the in-process assertions below run the
// listing and removal grammar that binary implements, extracted verbatim from
// `git show v0.5.0:cmd/rexec/reclaim.go` and embedded here as
// [releasedWorkspaceListScript], [releasedReclaimWorkspacesScript] and
// [releasedWorkspaceNamePattern] rather than referenced through this package's
// own constants — a copy is the point, since a case that read the current
// constants would keep passing after a future edit changed the released
// contract.
//
// Every case names the reference by calling [workspace.ReferenceID] instead of
// writing the rendered name, so a regression in the rendering (the
// basename-interpolating `.git-{12-hex}` R-011 guards against, above all) fails
// these cases too rather than quietly making them test a name nothing creates.

// releasedWorkspaceListScript is v0.5.0's workspaceListScript, with its two
// interpolated constants substituted by their v0.5.0 values: the stamp name
// `last-used` (v0.5.0 internal/remote/stamp.go) and the clock record name
// `#now` (v0.5.0 cmd/rexec/reclaim.go).
const releasedWorkspaceListScript = `set -u
root="$1"
[ -d "$root" ] || exit 0
now=$(date +%s) || exit 1
printf '#now\0%s\0\0\0' "$now"
for d in "$root"/*; do
  [ -d "$d" ] || continue
  base=${d##*/}
  case "$base" in ''|.|..) continue ;; esac
  idle=
  signal=subtree
  stamp="$d/last-used"
  if [ -f "$stamp" ]; then
    if idle=$(stat -c %Y -- "$stamp" 2>/dev/null) && [ -n "$idle" ]; then
      signal=stamp
    else
      idle=
    fi
  fi
  if [ -z "$idle" ] && scan=$(find "$d" -printf '%Ts\n' 2>/dev/null); then
    idle=$(printf '%s\n' "$scan" | awk 'BEGIN {m = 0} {if ($1 + 0 > m) m = $1 + 0} END {print m}')
  fi
  if size=$(du -sk -- "$d" 2>/dev/null); then
    size=$(printf '%s\n' "$size" | awk 'END {print $1 + 0}')
  else
    size=
  fi
  if [ -z "$idle" ] || [ -z "$size" ]; then
    signal=unmeasured
  fi
  printf '%s\0%s\0%s\0%s\0' "$base" "$size" "$idle" "$signal"
done`

// releasedReclaimWorkspacesScript is v0.5.0's reclaimWorkspacesScript, with the
// same `last-used` substitution.
const releasedReclaimWorkspacesScript = `set -u
root="$1"
cutoff="$2"
shift 2
for leftover in "$root"/.reclaim-*; do
  [ -e "$leftover" ] || continue
  rm -rf -- "$leftover" || :
done
for base in "$@"; do
  case "$base" in ''|.|..|*/*) continue ;; esac
  target="$root/$base"
  if [ ! -d "$target" ]; then
    printf 'absent\0%s\0' "$base"
    continue
  fi
  stamp="$target/last-used"
  idle=
  leased=0
  if [ -f "$stamp" ]; then
    if ! : >>"$stamp" 2>/dev/null; then
      printf 'failed\0%s\0' "$base"
      continue
    fi
    exec 8>>"$stamp"
    leased=1
    flock -E 75 -n -x 8
    rc=$?
    if [ "$rc" -eq 75 ]; then
      exec 8>&-
      printf 'active\0%s\0' "$base"
      continue
    fi
    if [ "$rc" -ne 0 ]; then
      exec 8>&-
      printf 'failed\0%s\0' "$base"
      continue
    fi
    idle=$(stat -c %Y -- "$stamp" 2>/dev/null) || idle=
  elif scan=$(find "$target" -printf '%Ts\n' 2>/dev/null); then
    idle=$(printf '%s\n' "$scan" | awk 'BEGIN {m = 0} {if ($1 + 0 > m) m = $1 + 0} END {print m}')
  fi
  case "$idle" in
    ''|*[!0-9]*)
      [ "$leased" -eq 0 ] || exec 8>&-
      printf 'failed\0%s\0' "$base"
      continue
      ;;
  esac
  if [ "$idle" -ge "$cutoff" ]; then
    [ "$leased" -eq 0 ] || exec 8>&-
    printf 'skipped-newer\0%s\0' "$base"
    continue
  fi
  grave="$root/.reclaim-$base.$$"
  if mv -- "$target" "$grave"; then
    [ "$leased" -eq 0 ] || exec 8>&-
    rm -rf -- "$grave" || :
    if [ ! -e "$grave" ]; then
      printf 'removed\0%s\0' "$base"
    else
      printf 'failed\0%s\0' "$base"
    fi
  else
    [ "$leased" -eq 0 ] || exec 8>&-
    printf 'failed\0%s\0' "$base"
  fi
done`

// releasedWorkspaceNamePattern is v0.5.0's workspaceNamePattern: the grammar
// that decides which directories the released client admits as workspace
// identities at all. A reference name it rejects would be reported as an
// unreadable entry and never removed, which is the whole reason FR-029 fixes
// the reference stem instead of interpolating a basename.
var releasedWorkspaceNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// referenceIDFor derives the reference name for repoRoot the way the client
// does — [os.Hostname] plus the canonical Git common directory
// [sync.DiscoverGitContext] resolves — so the fixtures below never write the
// rendered name themselves.
func referenceIDFor(t *testing.T, repoRoot string) string {
	t.Helper()
	gc, err := sync.DiscoverGitContext(context.Background(), repoRoot)
	if err != nil {
		t.Fatalf("discover the Git context of %s: %v", repoRoot, err)
	}
	host, err := os.Hostname()
	if err != nil {
		t.Fatalf("local hostname: %v", err)
	}
	return workspace.ReferenceID(host, gc.CommonDir)
}

// reclaimReportRow returns the last reported row for name, split into fields.
//
// The report is read back from the accumulated stdout of every invocation in
// the test, so the *last* row is the one the most recent `reclaim` printed —
// which is what lets one fixture prove the stamp case and its signal-fallback
// control in sequence.
func reclaimReportRow(t *testing.T, stdout, name string) []string {
	t.Helper()
	var row []string
	for line := range strings.SplitSeq(stdout, "\n") {
		// A row may carry trailing annotations beside the name — the current
		// workspace's, and the pre-protocol guard note a reference always earns
		// because it carries no exclusion object (see preProtocolNote in
		// reclaim.go, which owns the other end of this shape). They are cut off
		// so the name stays the last field below.
		if at := strings.Index(line, "  ("); at >= 0 {
			line = line[:at]
		}
		fields := strings.Fields(line)
		// The row's own name is its last field; a row for a different
		// workspace whose report line merely mentions this one cannot match.
		if len(fields) >= 4 && fields[len(fields)-1] == name {
			row = fields
		}
	}
	if row == nil {
		t.Fatalf("no reclaim report row for %q in:\n%s", name, stdout)
	}
	return row
}

// reclaimReportSignal reads the SIGNAL column out of a report row. The column
// sits immediately before the workspace name, which is stable regardless of how
// many whitespace-separated tokens the IDLE and SIZE columns render into.
func reclaimReportSignal(t *testing.T, stdout, name string) string {
	t.Helper()
	row := reclaimReportRow(t, stdout, name)
	return row[len(row)-2]
}

// ageTree backdates every file and directory in tree, so an entry with no stamp
// is dated by the subtree scan as old rather than as freshly written.
func ageTree(t *testing.T, tree string, age time.Duration) {
	t.Helper()
	when := time.Now().Add(-age)
	err := filepath.WalkDir(tree, func(path string, _ os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return os.Chtimes(path, when, when) // #nosec G122 -- tree is this test's own fixture directory, walked with no symlink in it.
	})
	if err != nil {
		t.Fatalf("age %s: %v", tree, err)
	}
}

// ageStamp backdates one entry's `last-used` stamp, which is what makes it a
// reclaim candidate under the `stamp` signal.
func ageStamp(t *testing.T, entry string, age time.Duration) {
	t.Helper()
	stamp := filepath.Join(entry, remote.WorkspaceStampName)
	if err := os.WriteFile(stamp, nil, 0o600); err != nil {
		t.Fatalf("write stamp %s: %v", stamp, err)
	}
	when := time.Now().Add(-age)
	if err := os.Chtimes(stamp, when, when); err != nil {
		t.Fatalf("age stamp %s: %v", stamp, err)
	}
}

// PV-T5-001: a current client dates the reference by its `stamp` signal,
// reports it in the candidate table, and removes it — with no reclaim-side
// knowledge that the entry is a reference at all.
//
// The fixture is a real end-to-end materialization rather than a staged
// directory: the reference under test is the one `rexec` itself created, with
// the stamp [remote.Client.EnsureWorkspace] wrote, so the case cannot pass
// against a layout the client no longer produces.
func TestReclaimReferenceIsDatedByItsStamp(t *testing.T) {
	p := newInproc(t)
	installRealRsync(t, p)
	p.rootConfig(t, "\n[sync]\ngit_context = true\n")
	w := installFakeWorker(t)
	workerDirs(t, w)
	baselineDebianWorker(t)
	seedHistory(t, p)

	if code := run([]string{"--", "true"}); code != 0 {
		_, stderr := p.output()
		t.Fatalf("materializing the Git context: exit status = %d, want 0 (stderr: %s)", code, stderr)
	}

	name := referenceIDFor(t, p.repo)
	reference := filepath.Join(w.layout.Workspaces, name)
	if _, err := os.Stat(filepath.Join(reference, gitContextReferenceDirName, sync.GitContextObjectsDirName)); err != nil {
		t.Fatalf("the reference's shared object store is missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(reference, remote.WorkspaceStampName)); err != nil {
		t.Fatalf("the reference carries no %s stamp: %v", remote.WorkspaceStampName, err)
	}

	// Control first: with the stamp removed the same entry is dated by the
	// fallback subtree scan, so the `stamp` assertion below is detecting the
	// stamp rather than merely the entry's age.
	if err := os.Remove(filepath.Join(reference, remote.WorkspaceStampName)); err != nil {
		t.Fatalf("remove the reference stamp: %v", err)
	}
	ageTree(t, reference, 2*time.Hour)
	if code := run([]string{"reclaim", "--older-than", "1h", "--dry-run"}); code != 0 {
		_, stderr := p.output()
		t.Fatalf("reclaim --dry-run: exit status = %d, want 0 (stderr: %s)", code, stderr)
	}
	stdout, _ := p.output()
	if got := reclaimReportSignal(t, stdout, name); got != signalSubtree {
		t.Errorf("signal for a stampless reference = %q, want %q", got, signalSubtree)
	}

	ageStamp(t, reference, 2*time.Hour)
	if code := run([]string{"reclaim", "--older-than", "1h", "--yes"}); code != 0 {
		_, stderr := p.output()
		t.Fatalf("reclaim --yes: exit status = %d, want 0 (stderr: %s)", code, stderr)
	}
	stdout, _ = p.output()
	if got := reclaimReportSignal(t, stdout, name); got != signalStamp {
		t.Errorf("signal for a stamped reference = %q, want %q", got, signalStamp)
	}
	if !strings.Contains(stdout, "removed "+fakeHost+":"+reference) {
		t.Errorf("the reference was not reported as removed:\n%s", stdout)
	}
	if _, err := os.Stat(reference); !os.IsNotExist(err) {
		t.Errorf("the reference survived reclamation (stat error: %v)", err)
	}

	// Reclaiming again is a no-op rather than an error: a removed reference is
	// simply an entry that is no longer there, and nothing records that it once
	// was. An operator's second `reclaim` — or a scheduled one — must not go red
	// over it.
	before := len(stdout)
	if code := run([]string{"reclaim", "--older-than", "1h", "--yes"}); code != 0 {
		_, stderr := p.output()
		t.Fatalf("a second reclaim: exit status = %d, want 0 (stderr: %s)", code, stderr)
	}
	stdout, _ = p.output()
	again := stdout[before:]
	if strings.Contains(again, name) {
		t.Errorf("the removed reference was reported again:\n%s", again)
	}
	if !strings.Contains(again, "has been idle longer than") {
		t.Errorf("the second reclaim reported something other than an empty workspaces root:\n%s", again)
	}
}

// PV-T5-002, REQ-023: the released v0.5.0 listing and removal grammar dates,
// reports and removes a reference exactly as an ordinary workspace.
//
// The decisive control is the sibling named `.git-{12-hex}` — the name a
// basename-interpolating render would have produced for an ordinary `.git`
// common directory (R-011). It is staged identically to the reference, down to
// the same stamp and the same digest, so the stem is the only difference; and
// the released client never reports it, for two independent reasons that both
// belong to code this task must not change. The listing script's `"$root"/*`
// glob does not match a leading dot at all, so the entry is never enumerated,
// and [releasedWorkspaceNamePattern] would reject the name even if it were.
// That is what proves the fixed stem — not the digest, and nothing reclaim-side
// — is what makes a reference reclaimable by a released client.
func TestReclaimReferenceReleasedClient(t *testing.T) {
	requireShellTooling(t)
	if _, err := osexec.LookPath("flock"); err != nil {
		t.Skipf("flock is required by the released removal script: %v", err)
	}

	root := t.TempDir()
	host, err := os.Hostname()
	if err != nil {
		t.Fatalf("local hostname: %v", err)
	}
	// One repository, two workspaces of it, and its one reference: the layout a
	// released client meets on a worker shared with a v0.6.0 client.
	const commonDir = "/srv/checkouts/repo/.git"
	name := workspace.ReferenceID(host, commonDir)
	workspaces := []string{
		workspace.ID(host, "/srv/checkouts/repo"),
		workspace.ID(host, "/srv/checkouts/repo-worktree"),
	}
	// The interpolating render reuses the reference's own digest — taken as
	// whatever follows the rendered name's last separator, so the control needs
	// no copy of the stem — leaving the stem as the only difference between the
	// two names.
	interpolated := ".git-" + name[strings.LastIndex(name, "-")+1:]

	for _, entry := range append([]string{name, interpolated}, workspaces...) {
		dir := filepath.Join(root, entry)
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatalf("stage %s: %v", entry, err)
		}
		ageStamp(t, dir, 2*time.Hour)
	}

	out, err := osexec.Command("sh", "-c", releasedWorkspaceListScript, "rexec-workspace-list", root).Output() // #nosec G204 -- the released script is a fixed constant and the root is this test's own temporary directory.
	if err != nil {
		var exitErr *osexec.ExitError
		if errors.As(err, &exitErr) {
			t.Fatalf("released listing script exited %v, stderr: %s", err, exitErr.Stderr)
		}
		t.Fatalf("run the released listing script: %v", err)
	}

	// The released client's own admission rule, applied to the released
	// script's own output: name to signal for every entry it accepts.
	fields := strings.Split(string(out), "\x00")
	if len(fields) > 0 && fields[len(fields)-1] == "" {
		fields = fields[:len(fields)-1]
	}
	if len(fields)%4 != 0 || len(fields) < 4 || fields[0] != "#now" {
		t.Fatalf("released listing is not whole records led by its clock: %q", fields)
	}
	admitted := map[string]string{}
	dropped := map[string]bool{}
	for i := 4; i < len(fields); i += 4 {
		if releasedWorkspaceNamePattern.MatchString(fields[i]) {
			admitted[fields[i]] = fields[i+3]
			continue
		}
		dropped[fields[i]] = true
	}

	if signal, ok := admitted[name]; !ok || signal != signalStamp {
		t.Errorf("the released listing admitted %q with signal %q (present: %t), want it admitted with %q",
			name, signal, ok, signalStamp)
	}
	for _, ws := range workspaces {
		if _, ok := admitted[ws]; !ok {
			t.Errorf("the released listing dropped the ordinary workspace %q, so the fixture is wrong", ws)
		}
	}
	if _, ok := admitted[interpolated]; ok {
		t.Errorf("the released client admitted %q; the case can no longer tell the fixed stem from an interpolated basename", interpolated)
	}
	if !dropped[interpolated] && !releasedWorkspaceNamePattern.MatchString(interpolated) {
		t.Logf("the released listing never enumerated %q: its glob skips a leading dot before the grammar is consulted", interpolated)
	}
	if releasedWorkspaceNamePattern.MatchString(interpolated) {
		t.Errorf("the released grammar accepts %q, so a leading-dot render would be admissible after all", interpolated)
	}

	// Removal, through the released script and its own cutoff arithmetic: the
	// reference is one more authorized base name below the workspaces root.
	cutoff := time.Now().Add(-time.Hour).Unix()
	out, err = osexec.Command("sh", "-c", releasedReclaimWorkspacesScript, "rexec-reclaim-workspaces", // #nosec G204 -- the released script is a fixed constant and the arguments are this test's own fixture names.
		root, strconv.FormatInt(cutoff, 10), name).Output()
	if err != nil {
		var exitErr *osexec.ExitError
		if errors.As(err, &exitErr) {
			t.Fatalf("released removal script exited %v, stderr: %s", err, exitErr.Stderr)
		}
		t.Fatalf("run the released removal script: %v", err)
	}
	pairs := strings.Split(string(out), "\x00")
	if len(pairs) < 2 || pairs[0] != outcomeRemoved || pairs[1] != name {
		t.Fatalf("released removal reported %q, want %q then %q", pairs, outcomeRemoved, name)
	}
	if _, err := os.Stat(filepath.Join(root, name)); !os.IsNotExist(err) {
		t.Errorf("the released removal left the reference behind (stat error: %v)", err)
	}
	for _, ws := range workspaces {
		if _, err := os.Stat(filepath.Join(root, ws)); err != nil {
			t.Errorf("removing the reference disturbed the workspace %s: %v", ws, err)
		}
	}
}

// PV-T5-003: after the reference is reclaimed, every workspace that linked it
// is still a readable, provable repository, and a later materialization
// rebuilds the reference.
//
// This is the property that makes reclaiming a reference safe at all: a
// workspace's object files are hardlinks, so removing the reference only drops
// one name for each inode. The two workspaces are a checkout and a `git
// worktree` of the same repository, which is the case that actually shares a
// reference — one repository, one common directory, two workspace identities.
//
// The control at the end removes a workspace's own `objects` directory instead:
// the same assertion then fails, which is what proves it discriminates rather
// than merely observing that a ref file still parses.
func TestReclaimReferenceAftermath(t *testing.T) {
	p := newInproc(t)
	installRealRsync(t, p)
	p.rootConfig(t, "\n[sync]\ngit_context = true\n")
	w := installFakeWorker(t)
	workerDirs(t, w)
	baselineDebianWorker(t)
	head := seedHistory(t, p)

	if code := run([]string{"--", "true"}); code != 0 {
		_, stderr := p.output()
		t.Fatalf("materializing the first workspace: exit status = %d, want 0 (stderr: %s)", code, stderr)
	}
	mirrors := []string{worktreeFor(w, t)}

	linked := filepath.Join(filepath.Dir(p.repo), "linked")
	gitInSandbox(t, p.repo, "worktree", "add", "--quiet", linked, "-b", "linked")
	// The linked worktree is its own repository root, so it needs its own root
	// configuration; without one `rexec` would resolve no worker at all.
	if err := os.WriteFile(filepath.Join(linked, config.RootFileName),
		[]byte("schema = 1\n\n[remote]\nhost = \""+fakeHost+"\"\n\n[ssh]\nconnect_timeout_seconds = 1\n\n[sync]\ngit_context = true\n"),
		0o600); err != nil {
		t.Fatalf("write the linked worktree's root config: %v", err)
	}
	t.Chdir(linked)
	if code := run([]string{"--", "true"}); code != 0 {
		_, stderr := p.output()
		t.Fatalf("materializing the linked workspace: exit status = %d, want 0 (stderr: %s)", code, stderr)
	}
	mirrors = append(mirrors, worktreeFor(w, t))

	name := referenceIDFor(t, linked)
	reference := filepath.Join(w.layout.Workspaces, name)
	if referenceIDFor(t, p.repo) != name {
		t.Fatalf("the checkout and its linked worktree derived different references, so nothing is shared")
	}
	for _, mirror := range mirrors {
		requireSharedObject(t, reference, mirror)
	}

	ageStamp(t, reference, 2*time.Hour)
	if code := run([]string{"reclaim", "--older-than", "1h", "--yes"}); code != 0 {
		_, stderr := p.output()
		t.Fatalf("reclaim --yes: exit status = %d, want 0 (stderr: %s)", code, stderr)
	}
	if _, err := os.Stat(reference); !os.IsNotExist(err) {
		t.Fatalf("the reference survived reclamation (stat error: %v), so the aftermath is untested", err)
	}

	for _, mirror := range mirrors {
		if got := gitInSandbox(t, mirror, "rev-parse", "HEAD^{commit}"); got != head {
			t.Errorf("%s resolves HEAD to %q after the reference was reclaimed, want %s", mirror, got, head)
		}
		if got := gitInSandbox(t, mirror, "log", "--format=%s", "-1"); got == "" {
			t.Errorf("%s cannot read its history after the reference was reclaimed", mirror)
		}
	}

	// A later materialization rebuilds the reference: nothing about the removal
	// is sticky, and no state records that the reference once existed.
	if code := run([]string{"--", "true"}); code != 0 {
		_, stderr := p.output()
		t.Fatalf("re-materializing after reclamation: exit status = %d, want 0 (stderr: %s)", code, stderr)
	}
	requireSharedObject(t, reference, mirrors[len(mirrors)-1])

	// Control: the same assertion against a workspace whose own object store is
	// gone must fail.
	broken := mirrors[0]
	if err := os.RemoveAll(filepath.Join(broken, ".git", sync.GitContextObjectsDirName)); err != nil {
		t.Fatalf("remove the mirror's own object store: %v", err)
	}
	if _, err := gitAllowingFailure(t, broken, "rev-parse", "HEAD^{commit}"); err == nil {
		t.Error("a mirror with no object store still resolved HEAD, so the aftermath assertion proves nothing")
	}
}

// requireSharedObject proves the mirror's object store shares an inode with the
// reference's — the precondition that makes the aftermath case meaningful, and
// the reason a workspace survives the reference's removal.
func requireSharedObject(t *testing.T, reference, mirror string) {
	t.Helper()
	referenceObjects := filepath.Join(reference, gitContextReferenceDirName, sync.GitContextObjectsDirName)
	shared := false
	err := filepath.WalkDir(referenceObjects, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() || shared {
			return err
		}
		relative, err := filepath.Rel(referenceObjects, path)
		if err != nil {
			return err
		}
		mirrored, err := os.Stat(filepath.Join(mirror, ".git", sync.GitContextObjectsDirName, relative))
		if err != nil {
			return nil //nolint:nilerr // an object the mirror does not carry is simply not the shared one.
		}
		referenced, err := os.Stat(path)
		if err != nil {
			return err
		}
		shared = os.SameFile(referenced, mirrored)
		return nil
	})
	if err != nil {
		t.Fatalf("walk the reference object store %s: %v", referenceObjects, err)
	}
	if !shared {
		t.Fatalf("%s shares no object inode with the reference at %s", mirror, referenceObjects)
	}
}

// gitAllowingFailure runs git in the sandbox and returns its failure instead of
// ending the test, which is what a negative control needs.
func gitAllowingFailure(t *testing.T, dir string, args ...string) (string, error) {
	t.Helper()
	cmd := osexec.Command("git", args...) // #nosec G204 -- arguments are test literals.
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_CONFIG_SYSTEM="+os.DevNull,
		"GIT_CONFIG_GLOBAL="+filepath.Join(os.Getenv("HOME"), "gitconfig"),
	)
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}
