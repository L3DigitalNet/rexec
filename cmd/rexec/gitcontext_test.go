package main

import (
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/L3DigitalNet/remote-execution/internal/runlog"
)

// End-to-end coverage of the `[sync].git_context` opt-in through the whole run
// lifecycle.
//
// These tests replace the harness's transfer-nothing rsync with a real one (see
// [realRsyncScript]), because the property under test is what a Git command
// finds in the mirror — something no scripted transfer can prove. Everything
// else stays as it is elsewhere in this package: the worker protocol is
// answered in process and the fake ssh executes remote commands locally, which
// is exactly what makes `rexec -- git ...` observable here.

// realRsyncScript proxies to the system rsync after rewriting the invocation
// into a purely local transfer: the fake host prefix is stripped from every
// operand and --rsh is dropped. That mirrors what the fake ssh already does for
// commands, and it is the only way the argv rexec actually builds — filters,
// --delete-excluded and all — gets executed by the real binary inside this
// package's tests.
//
// Dropping --rsh is not optional. Left in place, rsync would launch the fake
// ssh, which answers by evaluating its *last* argument; rsync's remote command
// arrives as several arguments, so the fake would evaluate an option, speak no
// protocol, and rsync would wait for a peer that never replies until the test
// binary's timeout fires.
//
// The loop rotates argv exactly $# times, appending each rewritten argument and
// shifting the original off the front, so the original arguments are all
// consumed and only the rewritten ones remain.
//
// The system binary arrives in an environment variable rather than being
// substituted into these bytes, so nothing derived from the ambient PATH is
// ever written into a file.
const realRsyncScript = `#!/bin/sh
set -u
printf '%s\n' "$*" >> "$REXEC_TEST_RSYNC_LOG"
n=$#
i=0
while [ "$i" -lt "$n" ]; do
	case "$1" in
	--rsh=*) : ;;
	"$REXEC_TEST_FAKE_HOST":*) set -- "$@" "${1#*:}" ;;
	*) set -- "$@" "$1" ;;
	esac
	shift
	i=$(( i + 1 ))
done
exec "$REXEC_TEST_REAL_RSYNC" "$@"
`

// installRealRsync swaps the harness's scripted rsync for the proxy above.
//
// The system binary is located by searching PATH *without* the harness's own
// bin directory. A plain LookPath would resolve to the shim being installed —
// the harness has already put its bin directory first on PATH — and the proxy
// would exec itself until the test timed out.
func installRealRsync(t *testing.T, p *inproc) {
	t.Helper()

	real := ""
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if dir == p.bin || dir == "" {
			continue
		}
		candidate := filepath.Join(dir, "rsync")
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 { // #nosec G703 -- the candidate is a PATH entry joined with a fixed name, inspected only.
			real = candidate
			break
		}
	}
	if real == "" {
		t.Skip("rsync is required for git-context tests")
	}
	t.Setenv("REXEC_TEST_FAKE_HOST", fakeHost)
	t.Setenv("REXEC_TEST_REAL_RSYNC", real)
	p.script(t, "rsync", realRsyncScript)
}

// gitInSandbox runs git inside the sandbox's private HOME. The harness already
// redirects HOME, so the developer's own global configuration and hooks are out
// of reach; GIT_CONFIG_SYSTEM is replaced as well because a system-wide setting
// would otherwise decide whether the fixture can be committed at all.
func gitInSandbox(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := osexec.Command("git", args...) // #nosec G204 -- arguments are test literals.
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_CONFIG_SYSTEM="+os.DevNull,
		"GIT_CONFIG_GLOBAL="+filepath.Join(os.Getenv("HOME"), "gitconfig"),
		"GIT_AUTHOR_NAME=rexec test", "GIT_AUTHOR_EMAIL=test@example.invalid",
		"GIT_COMMITTER_NAME=rexec test", "GIT_COMMITTER_EMAIL=test@example.invalid",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s in %s: %v\n%s", strings.Join(args, " "), dir, err, out)
	}
	return strings.TrimSpace(string(out))
}

// seedHistory gives the sandbox repository the history the opt-in is meant to
// make readable: a rename to follow and a staged addition the index carries but
// HEAD does not.
func seedHistory(t *testing.T, p *inproc) string {
	t.Helper()
	if _, err := osexec.LookPath("git"); err != nil {
		t.Skipf("git is required: %v", err)
	}
	writeSandboxFile(t, p, "before.txt", "one\n")
	gitInSandbox(t, p.repo, "add", "before.txt")
	gitInSandbox(t, p.repo, "commit", "--quiet", "-m", "one")
	gitInSandbox(t, p.repo, "mv", "before.txt", "after.txt")
	gitInSandbox(t, p.repo, "commit", "--quiet", "-m", "rename")
	writeSandboxFile(t, p, "staged.txt", "staged\n")
	gitInSandbox(t, p.repo, "add", "staged.txt")
	return gitInSandbox(t, p.repo, "rev-parse", "HEAD")
}

func writeSandboxFile(t *testing.T, p *inproc, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(p.repo, name), []byte(body), 0o600); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
}

// Issue #6: with the opt-in enabled, the three Git reads a whole-repository
// verification gate depends on succeed on the worker and agree with the local
// repository at the synchronized revision.
func TestGitContextMakesRemoteGitCommandsWork(t *testing.T) {
	p := newInproc(t)
	installRealRsync(t, p)
	p.rootConfig(t, "\n[sync]\ngit_context = true\n")
	w := installFakeWorker(t)
	head := seedHistory(t, p)

	if code := run([]string{"--", "git", "rev-parse", "HEAD"}); code != 0 {
		_, stderr := p.output()
		t.Fatalf("exit status = %d, want 0 (stderr: %s)", code, stderr)
	}
	stdout, _ := p.output()
	if !strings.Contains(stdout, head) {
		t.Errorf("remote `git rev-parse HEAD` printed %q, want the local HEAD %s", stdout, head)
	}

	// The mirror is now a repository in its own right, so the remaining reads
	// are made directly against it rather than through a second invocation.
	mirror := worktreeFor(w, t)
	if got := gitInSandbox(t, mirror, "ls-files"); strings.Fields(got) == nil ||
		!strings.Contains(got, "after.txt") || !strings.Contains(got, "staged.txt") {
		t.Errorf("mirror ls-files = %q, want the tracked file and the staged addition", got)
	}
	log := gitInSandbox(t, mirror, "log", "--follow", "--format=%s", "--", "after.txt")
	if strings.Fields(log) == nil || !strings.Contains(log, "one") {
		t.Errorf("mirror log --follow = %q, want the rename traced back to the original commit", log)
	}
	// Sanitization, at the level a repository actually observes it: the
	// materialized context carries only the generated config.
	config, err := os.ReadFile(filepath.Join(mirror, ".git", "config")) // #nosec G304 -- test sandbox path.
	if err != nil {
		t.Fatalf("read the generated remote config: %v", err)
	}
	if strings.Contains(string(config), "credential") || strings.Contains(string(config), "url") {
		t.Errorf("generated remote config = %q, want no local Git configuration", config)
	}
	if _, err := os.Stat(filepath.Join(mirror, ".git", "hooks")); !os.IsNotExist(err) {
		t.Errorf("hooks reached the worker copy (stat error: %v)", err)
	}
}

// Fail-closed: when the materialized context cannot be proven to describe the
// synchronized revision, the invocation must end before the command starts,
// with the synchronization status and its own distinct recorded reason — never
// with the command's result.
func TestGitContextInconsistencyFailsBeforeTheCommandStarts(t *testing.T) {
	p := newInproc(t)
	installRealRsync(t, p)
	p.rootConfig(t, "\n[sync]\ngit_context = true\n")
	w := installFakeWorker(t)
	seedHistory(t, p)

	// One clean invocation first, so the mirror and its context exist; the
	// second is what the corruption below has to fail.
	if code := run([]string{"--", "true"}); code != 0 {
		_, stderr := p.output()
		t.Fatalf("preparing the mirror: exit status = %d (stderr: %s)", code, stderr)
	}

	// Rewinding the mirror's branch ref to the previous commit reproduces the
	// failure this check exists for: a context that is a perfectly valid
	// repository and describes the wrong revision. Nothing about it is
	// malformed, so only the HEAD comparison can catch it.
	//
	// The rewrite keeps the file's size and modification time, which is what
	// makes the case reachable at all and is not a trick: rsync's quick check
	// compares exactly those two, so a same-length ref written at the same
	// timestamp is invisible to the next transfer. That blind spot is the
	// reason the context is verified after being transferred rather than
	// assumed correct because rsync exited zero.
	mirror := worktreeFor(w, t)
	branch := gitInSandbox(t, p.repo, "rev-parse", "--abbrev-ref", "HEAD")
	previous := gitInSandbox(t, p.repo, "rev-parse", "HEAD~1")
	mirrorRef := filepath.Join(mirror, ".git", "refs", "heads", branch)
	stat, err := os.Stat(mirrorRef)
	if err != nil {
		t.Fatalf("stat the materialized branch ref: %v", err)
	}
	if err := os.WriteFile(mirrorRef, []byte(previous+"\n"), 0o600); err != nil {
		t.Fatalf("rewind the materialized branch ref: %v", err)
	}
	if err := os.Chtimes(mirrorRef, stat.ModTime(), stat.ModTime()); err != nil {
		t.Fatalf("restore the ref's modification time: %v", err)
	}
	// The canary: nothing may execute after the check fails.
	canary := filepath.Join(p.repo, "ran.txt")

	code := run([]string{"--", "sh", "-c", "echo ran > " + canary})
	if code != statusSyncFailure {
		t.Fatalf("exit status = %d, want %d for an unprovable Git context", code, statusSyncFailure)
	}
	if _, err := os.Stat(canary); !os.IsNotExist(err) {
		t.Errorf("the requested command ran despite an unprovable Git context (stat error: %v)", err)
	}
	_, stderr := p.output()
	if !strings.Contains(stderr, "[sync].git_context") {
		t.Errorf("stderr = %q, want a diagnostic naming the opt-in", stderr)
	}

	records := readHistory(t, p)
	last := records[len(records)-1]
	if last.Outcome != string(reasonGitContextFailure) {
		t.Errorf("recorded outcome = %q, want %q", last.Outcome, reasonGitContextFailure)
	}
	if last.Phase != phaseGitContext {
		t.Errorf("recorded phase = %q, want %q", last.Phase, phaseGitContext)
	}
}

// With the opt-in absent, nothing changes: no context is materialized, no extra
// transfer is attempted, and the two surfaces that describe the limitation keep
// saying the metadata is absent.
func TestWithoutTheOptInNothingIsMaterialized(t *testing.T) {
	p := newInproc(t)
	installRealRsync(t, p)
	p.rootConfig(t, "")
	w := installFakeWorker(t)
	seedHistory(t, p)

	if code := run([]string{"--", "git", "--version"}); code != 0 {
		_, stderr := p.output()
		t.Fatalf("exit status = %d, want 0 (stderr: %s)", code, stderr)
	}

	if _, err := os.Stat(filepath.Join(worktreeFor(w, t), ".git")); !os.IsNotExist(err) {
		t.Errorf("a Git context was materialized without the opt-in (stat error: %v)", err)
	}
	if got := p.rsyncCommands(t); strings.Contains(got, "--delete-excluded") {
		t.Errorf("rsync log = %q, want no git-context transfer", got)
	}
	_, stderr := p.output()
	if !strings.Contains(stderr, "no Git metadata") {
		t.Errorf("stderr = %q, want the unchanged Git limitation warning", stderr)
	}
	if rec := lastRecordOf(t, p); rec.Phase == phaseGitContext {
		t.Errorf("recorded phase = %q, want the git-context phase never to be entered", rec.Phase)
	}
}

// The two prose surfaces must tell the truth in both states rather than repeat
// a stale absence claim.
func TestGitContextChangesTheDirectGitWarning(t *testing.T) {
	for _, tc := range []struct {
		name    string
		enabled bool
		want    string
	}{
		{name: "absent", want: "no Git metadata"},
		{name: "enabled", enabled: true, want: "[sync].git_context"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out strings.Builder
			warnDirectGit(&out, targetInvocation{argv: []string{"git", "log"}}, func() bool { return tc.enabled })
			if !strings.Contains(out.String(), tc.want) {
				t.Errorf("warning = %q, want it to mention %q", out.String(), tc.want)
			}
		})
	}
}

// lastRecordOf returns the final history record written in this sandbox.
func lastRecordOf(t *testing.T, p *inproc) runlog.Record {
	t.Helper()
	records := readHistory(t, p)
	if len(records) == 0 {
		t.Fatal("no history record was written")
	}
	return records[len(records)-1]
}

// A truncated report must fail rather than default: the two fields are the
// consistency proof, so reading an absent one as empty would turn a lost line
// into a passing check.
func TestReadGitContextProbeRequiresBothFields(t *testing.T) {
	t.Parallel()

	for name, out := range map[string]string{
		"empty":             "",
		"prefix only":       "prefix=\n",
		"head only":         "head=abc\n",
		"unrelated chatter": "some unrelated worker chatter\n",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := readGitContextProbe(out); err == nil {
				t.Errorf("readGitContextProbe(%q) accepted an incomplete report", out)
			}
		})
	}

	probe, err := readGitContextProbe("prefix=packages/api/\nhead=abc123\n")
	if err != nil {
		t.Fatalf("readGitContextProbe: %v", err)
	}
	if probe.prefix != "packages/api/" || probe.head != "abc123" {
		t.Errorf("probe = %+v, want both fields parsed", probe)
	}
}

// The read-only guarantee stated in internal/sync/gitcontext.go, `rexec help
// git-context` and docs/usage.md rests on one guard: `--pull` refuses the Git
// metadata directory. Without it the pull path would rsync the worker's HEAD,
// index, refs and objects recursively over the local repository's own metadata,
// with overwrite semantics and no excludes, so a worker-side commit or reset
// would rewrite local history.
//
// The rejection is unconditional, so it is exercised with the opt-in both on
// and off: a guard that only held while the context existed would be one
// configuration edit away from letting the same transfer through.
func TestPullRefusesGitMetadataBeforeAnyTransfer(t *testing.T) {
	for _, tc := range []struct {
		name     string
		extra    string
		artifact string
	}{
		{name: "opt-in enabled", extra: "\n[sync]\ngit_context = true\n", artifact: ".git"},
		{name: "opt-in enabled, file inside", extra: "\n[sync]\ngit_context = true\n", artifact: ".git/HEAD"},
		{name: "opt-in absent", artifact: ".git"},
		{name: "opt-in absent, file inside", artifact: ".git/HEAD"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newInproc(t)
			p.rootConfig(t, tc.extra)
			installFakeWorker(t)
			seedHistory(t, p)

			// The canary proves the rejection happens before command start, not
			// merely before the pull that would follow it.
			canary := filepath.Join(p.repo, "ran.txt")
			code := run([]string{"--pull", tc.artifact, "--", "sh", "-c", "echo ran > " + canary})

			if code != exitUsage {
				t.Errorf("exit status = %d, want %d: an invalid --pull argument is a client-usage rejection, not a runtime failure", code, exitUsage)
			}
			if _, err := os.Stat(canary); !os.IsNotExist(err) {
				t.Errorf("the requested command ran despite the rejected --pull (stat error: %v)", err)
			}
			if got := p.rsyncCommands(t); got != "" {
				t.Errorf("rsync ran despite the rejected --pull: %q", got)
			}
			if got := p.sshCommands(t); got != "" {
				t.Errorf("ssh ran despite the rejected --pull: %q", got)
			}
			_, stderr := p.output()
			if !strings.Contains(stderr, ".git") || !strings.Contains(stderr, "authoritative") {
				t.Errorf("stderr = %q, want a diagnostic naming the path and why it is refused", stderr)
			}
		})
	}
}

// The guard matches a whole leading component, so an ordinary artifact — and in
// particular one whose name merely begins with ".git" — still transfers.
func TestPullStillRetrievesOrdinaryArtifacts(t *testing.T) {
	p := newInproc(t)
	installRealRsync(t, p)
	p.rootConfig(t, "\n[sync]\ngit_context = true\n")
	w := installFakeWorker(t)
	seedHistory(t, p)

	// The artifact is created on the worker by the requested command itself, so
	// the pull retrieves something that exists only remotely.
	mirror := worktreeFor(w, t)
	code := run([]string{"--pull", ".github/report.xml", "--", "sh", "-c",
		"mkdir -p " + filepath.Join(mirror, ".github") + " && echo built > " + filepath.Join(mirror, ".github", "report.xml")})
	if code != 0 {
		_, stderr := p.output()
		t.Fatalf("exit status = %d, want 0 (stderr: %s)", code, stderr)
	}

	got, err := os.ReadFile(filepath.Join(p.repo, ".github", "report.xml")) // #nosec G304 -- test sandbox path.
	if err != nil {
		t.Fatalf("the pulled artifact did not arrive: %v", err)
	}
	if strings.TrimSpace(string(got)) != "built" {
		t.Errorf("pulled artifact = %q, want the bytes the remote command wrote", got)
	}
}

// Issue #16 (2026-08-31 Codex review, finding 5): a worker-side command that
// replaces the disposable context directory with a symlink must not turn the
// next materialization into a removal and a transfer outside the workspace.
//
// The context is the one directory the worker is expected to have written into,
// and `mkdir -p` adopts an existing symlink, so the released path resolved the
// planted link and then handed its target to the D-005 pre-removal and to the
// `--delete` object pass. The invocation must fail before the requested command
// starts, and the external directory must be untouched — a sentinel file, not
// merely the directory, because the failure mode is a recursive removal.
func TestGitContextRefusesASymlinkedContextDirectory(t *testing.T) {
	for name, target := range map[string]string{
		"the context directory itself": ".git",
		"the object store":             ".git/objects",
	} {
		t.Run(name, func(t *testing.T) {
			p := newInproc(t)
			installRealRsync(t, p)
			p.rootConfig(t, "\n[sync]\ngit_context = true\n")
			w := installFakeWorker(t)
			seedHistory(t, p)

			if code := run([]string{"--", "true"}); code != 0 {
				_, stderr := p.output()
				t.Fatalf("preparing the mirror: exit status = %d (stderr: %s)", code, stderr)
			}

			outside := t.TempDir()
			sentinel := filepath.Join(outside, "must-survive")
			if err := os.WriteFile(sentinel, []byte("sentinel"), 0o600); err != nil {
				t.Fatalf("write the sentinel: %v", err)
			}
			planted := filepath.Join(worktreeFor(w, t), filepath.FromSlash(target))
			if err := os.RemoveAll(planted); err != nil {
				t.Fatalf("clear %s: %v", planted, err)
			}
			if err := os.Symlink(outside, planted); err != nil {
				t.Fatalf("plant the symlink at %s: %v", planted, err)
			}

			canary := filepath.Join(p.repo, "ran.txt")
			if code := run([]string{"--", "sh", "-c", "echo ran > " + canary}); code != statusSyncFailure {
				t.Errorf("exit status = %d, want %d for a symlinked Git-context destination", code, statusSyncFailure)
			}
			if _, err := os.Stat(canary); !os.IsNotExist(err) {
				t.Errorf("the requested command ran despite a symlinked context destination (stat error: %v)", err)
			}
			if got, err := os.ReadFile(sentinel); err != nil || string(got) != "sentinel" { // #nosec G304 -- test sandbox path.
				t.Fatalf("the external target was reached: content %q, err %v", got, err)
			}
		})
	}
}
