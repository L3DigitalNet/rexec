package sync

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/L3DigitalNet/remote-execution/internal/exec"
)

// The opt-in read-only Git context (issue #6).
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
	GitContextDirName = ".git"

	// GitContextExclude is the exclusion the main mirror transfer must carry
	// while the context is enabled, in addition to [MandatoryExclude].
	//
	// It is spelled without a trailing slash on purpose. `.git/` matches only a
	// directory, so in a `git worktree` checkout — where the local `.git` is a
	// pointer *file* — rsync transfers that file and, because the destination
	// already holds a directory of the same name, replaces the materialized
	// context with it on every pass (verified against rsync 3.4.4). The
	// slash-less form matches both shapes and, since rsync protects excluded
	// entries from --delete, is also what keeps the context alive across the
	// mirror's deletion pass.
	GitContextExclude = ".git"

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
	return filepath.Clean(out), nil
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
		_, code, err := s.run(ctx, exec.Cmd{Argv: argv, Stderr: s.Stderr})
		if err != nil {
			return fmt.Errorf("sync: git context transfer: %w", err)
		}
		// Unlike the mirror transfer there is no churn to absorb: the object
		// store is append-only and HEAD and index are single small files, so a
		// partial-transfer status here is a real failure rather than a signal
		// to converge.
		if code != 0 {
			return &RsyncError{Argv: argv, Code: code}
		}
	}
	return nil
}
