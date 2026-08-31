package sync

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/L3DigitalNet/remote-execution/internal/exec"
	"github.com/L3DigitalNet/remote-execution/internal/workspace"
)

// The opt-in sanitized, disposable Git context (issue #6).
//
// Without it the mirror is a working tree with no Git metadata at all, which
// makes every whole-repository verification gate that shells out to git
// non-remotable. This file materializes the smallest metadata set those gates
// need — history, refs, HEAD and the index — under an allow-list, and never
// under a deny-list.
//
// Three properties are load bearing and every change here must preserve them:
//
//   - The allow-list is the sanitization boundary. `--exclude=*` is the last
//     filter rule in every pass, so a file this package does not name is not
//     transferred. `config` (credential helpers, remote URLs that can embed
//     tokens), `hooks/` (executable code), `logs/` and anything a future Git
//     version adds under the git directory therefore stay on the workstation
//     by default. Converting this to a deny-list would make every new Git file
//     a disclosure until someone noticed.
//
//   - The remote context is disposable. Pass one carries --delete-excluded, so
//     every non-object file the worker wrote under the context is removed and
//     rewritten on the next synchronization. Combined with the one-way
//     transfer and `--pull`-only returns, a worker-side commit, reset or
//     `git gc` can never reach the local repository.
//
//     The `--pull` half of that claim is not structural: it holds only because
//     [safety.ValidateRelativeArtifact] refuses an artifact rooted at `.git`.
//     Without that guard `rexec --pull .git` would rsync this very directory
//     back over the local repository's metadata with overwrite semantics and no
//     excludes. Anything that relaxes that validator breaks the read-only
//     guarantee stated here, in `rexec help git-context` and in docs/usage.md.
//
//   - HEAD and the index come from the *git directory* while objects and refs
//     come from the *common directory*. For an ordinary checkout the two are
//     the same path; for a `git worktree` checkout they are not, and taking
//     both from the common directory would materialize the main checkout's
//     branch and staged state instead of the caller's (issue #2).
const (
	// GitContextDirName is the directory the context is materialized into,
	// relative to the remote mirror root.
	//
	// Placing it inside the mirror rather than beside it is what makes ordinary
	// Git discovery find it: a command run in any subdirectory of the mirror,
	// and any child process it forks, walks up to this directory with no
	// environment variable involved. The rejected alternative was a sibling
	// git directory plus exported GIT_DIR/GIT_WORK_TREE. Those variables are
	// not scoped to one repository: they would also capture a `git init` in a
	// temporary directory, a vendored checkout, or a `git -C elsewhere`
	// invocation the command makes, silently pointing every one of them at the
	// mirror's metadata.
	//
	// Living inside the mirror means the mirror's own --delete pass would remove
	// it between synchronization and command start were it not excluded.
	// [MandatoryExclude] is what prevents that: it names this same directory, and
	// rsync protects an excluded entry from deletion. That rule is therefore a
	// cross-file contract, not merely a privacy measure — narrowing it back to a
	// directory-only pattern would both leak a worktree checkout's pointer file
	// and let that file overwrite this directory on the next pass.
	GitContextDirName = ".git"

	// UnbornHead is the sentinel [GitContext.Head] carries when the repository
	// has no commit yet. A repository with an unborn HEAD is still consistent —
	// both sides agree there is no commit — so it is compared as a value rather
	// than treated as a failure.
	UnbornHead = "unborn"
)

// gitContextObjectFilters is the allow-list for the pass that carries history.
//
// `/objects/***` matches the directory and everything below it; the leading
// slash anchors each rule at the transfer root so a `refs` directory nested
// inside the object store cannot be matched by accident. `packed-refs` and
// `shallow` are files rather than directories and are absent from most
// repositories, which costs nothing: rsync ignores an include that matches no
// source path.
//
// `shallow` is present because a shallow clone's history ends at the grafted
// boundary. Without it the remote repository would advertise commits whose
// parents are absent, and `git log` would fail with a missing-object error
// instead of stopping at the same boundary the local checkout stops at.
var gitContextObjectFilters = []string{
	"--include=/objects/***",
	"--include=/refs/***",
	"--include=/packed-refs",
	"--include=/shallow",
	"--exclude=*",
}

// gitContextStateFilters is the allow-list for the pass that carries the
// caller's own HEAD and staged state.
var gitContextStateFilters = []string{
	"--include=/HEAD",
	"--include=/index",
	"--exclude=*",
}

// GitContext is the resolved local Git metadata one materialization transfers.
type GitContext struct {
	// CommonDir is the absolute directory holding objects and refs. For a
	// `git worktree` checkout it is the main checkout's `.git`.
	CommonDir string

	// GitDir is the absolute directory holding this checkout's own HEAD and
	// index. It equals CommonDir for an ordinary checkout.
	GitDir string

	// ObjectFormat is "sha1" or "sha256"; it decides the generated remote
	// config, because a SHA-256 repository is unreadable without the matching
	// extensions declaration.
	ObjectFormat string

	// Head is the commit HEAD resolves to, or [UnbornHead].
	Head string
}

// ErrGitAlternates reports an object store that borrows objects from another
// repository through `objects/info/alternates`.
//
// It fails closed rather than transferring the alternates file: the borrowed
// store is a local absolute path that does not exist on the worker, so the
// remote repository would resolve HEAD correctly and then fail on the first
// history read — precisely the "looks like a broken repository" outcome the
// opt-in exists to remove.
var ErrGitAlternates = errors.New("sync: the object store borrows objects through objects/info/alternates, which cannot be materialized on the worker")

// DiscoverGitContext resolves the metadata backing the checkout at repoRoot.
//
// It resolves through `git rev-parse` rather than assuming `<repoRoot>/.git`,
// because that assumption is exactly what breaks a `git worktree` checkout,
// where `.git` is a pointer file and the real directories live elsewhere.
//
// Both returned directories are canonical: absolute with every symlink
// resolved, through the same [workspace.Canonicalize] the repository root
// passes through. CommonDir is the key of the shared Git-context reference
// (FR-029, D-004), so a repository reached through a symlinked path and
// through its real path must produce one string here — otherwise the two
// spellings derive two references and share nothing. Canonicalization failure
// is a discovery error and never falls back to the merely cleaned path: a
// silent fallback would restore exactly that split.
func DiscoverGitContext(ctx context.Context, repoRoot string) (GitContext, error) {
	gitDir, err := gitPath(ctx, repoRoot, "--absolute-git-dir")
	if err != nil {
		return GitContext{}, err
	}
	commonDir, err := gitPath(ctx, repoRoot, "--git-common-dir")
	if err != nil {
		return GitContext{}, err
	}

	format, _, err := gitOutput(ctx, repoRoot, "rev-parse", "--show-object-format")
	if err != nil {
		return GitContext{}, err
	}

	// An unborn HEAD is a legitimate state, not a failure: `git rev-parse HEAD`
	// exits non-zero in a repository whose first commit does not exist yet.
	head, code, err := gitOutput(ctx, repoRoot, "rev-parse", "HEAD")
	switch {
	case err != nil:
		return GitContext{}, err
	case code != 0:
		head = UnbornHead
	}

	if _, err := os.Lstat(filepath.Join(commonDir, "objects", "info", "alternates")); err == nil {
		return GitContext{}, ErrGitAlternates
	}

	return GitContext{CommonDir: commonDir, GitDir: gitDir, ObjectFormat: format, Head: head}, nil
}

// LocalHead re-reads HEAD from the local checkout.
//
// The consistency proof needs it twice: HEAD is captured before the transfer
// and re-read after it, because a rebase or checkout that lands between the two
// passes would leave objects and refs describing one revision and HEAD another.
func LocalHead(ctx context.Context, repoRoot string) (string, error) {
	head, code, err := gitOutput(ctx, repoRoot, "rev-parse", "HEAD")
	switch {
	case err != nil:
		return "", err
	case code != 0:
		return UnbornHead, nil
	}
	return head, nil
}

// gitPath runs one path-reporting `git rev-parse` flag and returns an absolute
// result. `--git-common-dir` answers relative to the working directory, so the
// caller's root is joined onto a relative answer rather than trusted as-is.
func gitPath(ctx context.Context, repoRoot, flag string) (string, error) {
	out, code, err := gitOutput(ctx, repoRoot, "rev-parse", flag)
	if err != nil {
		return "", err
	}
	if code != 0 || out == "" {
		return "", fmt.Errorf("sync: git rev-parse %s failed in %s", flag, repoRoot)
	}
	if !filepath.IsAbs(out) {
		out = filepath.Join(repoRoot, out)
	}
	canonical, err := workspace.Canonicalize(out)
	if err != nil {
		return "", fmt.Errorf("sync: canonicalize the path reported by git rev-parse %s in %s: %w", flag, repoRoot, err)
	}
	return canonical, nil
}

func gitOutput(ctx context.Context, dir string, args ...string) (string, int, error) {
	out, code, err := exec.Output(ctx, exec.Cmd{
		Argv:   append([]string{"git"}, args...),
		Dir:    dir,
		Stderr: nil,
	})
	if err != nil {
		return "", 0, fmt.Errorf("sync: run git %s in %s: %w", strings.Join(args, " "), dir, err)
	}
	return strings.TrimSpace(out), code, nil
}

// BuildGitContextArgs returns the argv for one git-context transfer pass.
//
// filters are emitted before the source and destination operands and are
// order-significant, exactly as in [BuildArgs]: rsync applies the first
// matching rule, so the trailing `--exclude=*` of each list is what makes the
// preceding includes an allow-list rather than a hint.
//
// deleteExcluded is set on the pass that owns the destination's shape. It
// carries --delete-excluded rather than plain --delete because rsync protects
// excluded entries from deletion, so `--delete` alone would leave every file a
// worker-side Git command wrote — a config, a reflog, an ORIG_HEAD — in place
// forever.
func BuildGitContextArgs(rsyncPath, source, dest string, remoteShell, filters []string, deleteExcluded bool) []string {
	argv := make([]string, 0, len(filters)+8)
	argv = append(argv, rsyncPath, modeFlags)
	if deleteExcluded {
		argv = append(argv, "--delete", "--delete-excluded")
	}
	argv = append(argv, secludedArgs)
	if rsh := remoteShellArg(remoteShell); rsh != "" {
		argv = append(argv, "--rsh="+rsh)
	}
	argv = append(argv, filters...)
	argv = append(argv, "--", source, dest)
	return argv
}

// RemoteGitConfig renders the minimal configuration written into the
// materialized context.
//
// Nothing is copied from the local config: that file is where credential
// helpers, tokens embedded in remote URLs, signing keys and hook paths live.
// The three settings below are the ones Git cannot infer.
// `repositoryformatversion`/`extensions.objectFormat` must match the object
// store or a SHA-256 repository is unreadable; `bare = false` states what the
// heuristic would otherwise have to guess; `logallrefupdates = false` keeps the
// worker from accumulating reflogs in a context that is rewritten on every
// synchronization anyway.
func RemoteGitConfig(objectFormat string) string {
	if objectFormat == "sha256" {
		return "[core]\n\trepositoryformatversion = 1\n\tbare = false\n\tlogallrefupdates = false\n" +
			"[extensions]\n\tobjectformat = sha256\n"
	}
	return "[core]\n\trepositoryformatversion = 0\n\tbare = false\n\tlogallrefupdates = false\n"
}

// GitContextDest returns the remote path the context is materialized at.
func (s *Syncer) GitContextDest() string {
	return path.Join(s.RemoteWorktree, GitContextDirName)
}

// PushGitContext materializes gc under the remote mirror.
//
// The two passes are ordered and both are required. Pass one rebuilds the
// destination from the common directory and, through --delete-excluded,
// removes everything the allow-list does not name — including the HEAD, index
// and config left by the previous invocation. Pass two then restores this
// checkout's own HEAD and index. Reversing them would delete what pass two just
// wrote; merging them is impossible, because the two sources are different
// directories whenever the caller is in a `git worktree` checkout.
//
// A ref deleted while pass one runs is absorbed rather than reported: see the
// exit-24 handling below for why that is consistent and not a swallowed error.
//
// The config is deliberately not written here: the caller writes it remotely in
// the same round trip that proves consistency, because pass one has just
// deleted it and a context without it must never be left behind as if it were
// usable.
func (s *Syncer) PushGitContext(ctx context.Context, gc GitContext) error {
	// A misderived mirror root would hand --delete-excluded somewhere other than
	// the context directory, and --delete-excluded removes everything the
	// allow-list does not name. The mirror path is built from the
	// worker-reported layout and is already validated there, so this is a
	// fail-closed assertion rather than a routine path: a zero-value or
	// relative RemoteWorktree would otherwise resolve against whatever
	// directory the transfer happens to start in.
	root := s.RemoteWorktree
	if !path.IsAbs(root) || path.Clean(root) != root || root == "/" {
		return fmt.Errorf("sync: refusing to materialize a Git context under %q, which is not a clean absolute mirror path", root)
	}
	dest := s.GitContextDest()

	passes := []struct {
		source         string
		filters        []string
		deleteExcluded bool
	}{
		{gc.CommonDir, gitContextObjectFilters, true},
		{gc.GitDir, gitContextStateFilters, false},
	}
	for _, p := range passes {
		argv := BuildGitContextArgs(
			s.rsyncPath(),
			withTrailingSlash(p.source),
			remoteSpec(s.Host, withTrailingSlash(dest)),
			s.RemoteShell,
			p.filters,
			p.deleteExcluded,
		)
		// gitContextRetries bounds the churn retry to a single extra attempt:
		// one retry is enough to rebuild a file list without the vanished ref,
		// and looping further would let a repository under continuous ref
		// activity stall the transfer instead of proceeding with a context that
		// is already consistent.
		const gitContextRetries = 1
		for attempt := 0; ; attempt++ {
			tail := &stderrTail{w: s.Stderr}
			_, code, err := s.run(ctx, exec.Cmd{Argv: argv, Stderr: tail})
			if err != nil {
				return fmt.Errorf("sync: git context transfer: %w", err)
			}
			if code == 0 {
				break
			}
			// Exit 24 is source-tree churn, not failure. `/refs/***` is part of
			// pass one's allow-list and refs are mutable: `git branch -d`, a
			// stash, `git worktree remove`, or a background fetch can delete one
			// between rsync's file list and the transfer, which is precisely
			// what 24 reports. Failing the pass on it killed unrelated remote
			// gates at rexec exit 22 (Finding 2 of
			// docs/reviews/2026-08-26-rexec-fleet-usage-review.md). One retry is
			// attempted so the rebuilt file list can also --delete the now-absent ref from the worker; if the
			// retry churns again the pass is accepted, because a ref that no
			// longer exists locally cannot make the remote context wrong about
			// any revision the caller can name.
			//
			// Exit 23 stays fatal here. The mirror's convergence loop can tell
			// churn from a standing defect by re-running an itemized pass; this
			// transfer has no such loop, and pass one carries
			// --delete-excluded, so accepting an unexplained partial transfer
			// would leave a half-deleted, half-rewritten Git directory behind
			// and present it as usable.
			if code == exitVanishedSource {
				if attempt < gitContextRetries {
					continue
				}
				break
			}
			rerr := &RsyncError{Argv: argv, Code: code}
			if diag := tail.highlights(); diag != "" {
				// The diagnostic precedes the argv-bearing RsyncError text on
				// purpose: rexec output is commonly read through `tail -n`, and
				// the argv of a git-context pass is long enough to push the one
				// line that names the cause off the end.
				return fmt.Errorf("sync: git context transfer failed (%s): %w", diag, rerr)
			}
			return rerr
		}
	}
	return nil
}

// stderrTailLimit bounds the retained copy of rsync's diagnostics. rsync can
// emit one line per unreadable file, and this buffer exists only to quote the
// cause in an error message, so the tail is kept and the head discarded.
const stderrTailLimit = 8192

// stderrTailLines is how many diagnostic lines a failure quotes. More than a
// few turns the error into a log dump and defeats the reason it is inlined.
const stderrTailLines = 3

// stderrTail relays rsync's standard error to the caller's writer while keeping
// a bounded copy of the tail for [stderrTail.highlights].
//
// It exists because [exec.Cmd] never buffers output for replay: without this
// tee the line naming the failed path is streamed past and the returned error
// can only report an exit code. A nil w is written to os.Stderr, matching
// exec.Cmd's own nil-Stderr contract — wrapping without that fallback would
// silently swallow rsync's diagnostics for any caller that left Stderr unset.
type stderrTail struct {
	w   io.Writer
	buf []byte
}

func (t *stderrTail) Write(p []byte) (int, error) {
	t.buf = append(t.buf, p...)
	if len(t.buf) > stderrTailLimit {
		t.buf = t.buf[len(t.buf)-stderrTailLimit:]
	}
	if t.w == nil {
		return os.Stderr.Write(p)
	}
	return t.w.Write(p)
}

// highlights returns the diagnostic lines worth quoting in an error, joined by
// "; ", or "" when rsync said nothing.
//
// rsync prefixes its own messages with "rsync:" (and the vanished-file notice
// with "file has vanished:"), while progress and summary noise does not carry
// that prefix, so those lines are preferred. When none match — an unfamiliar
// rsync version, or a message from the remote shell — the last lines are
// quoted rather than nothing, because an unexplained exit code is the failure
// mode this whole mechanism exists to remove.
func (t *stderrTail) highlights() string {
	var lines, all []string
	for line := range strings.SplitSeq(string(t.buf), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		all = append(all, line)
		if strings.Contains(line, "rsync:") || strings.Contains(line, "file has vanished:") {
			lines = append(lines, line)
		}
	}
	if len(lines) == 0 {
		lines = all
	}
	if len(lines) > stderrTailLines {
		lines = lines[len(lines)-stderrTailLines:]
	}
	return strings.Join(lines, "; ")
}
