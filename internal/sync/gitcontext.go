package sync

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/L3DigitalNet/rexec/internal/exec"
	"github.com/L3DigitalNet/rexec/internal/safety"
	"github.com/L3DigitalNet/rexec/internal/workspace"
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

// gitContextMetadataFilters is the allow-list for the pass that carries the
// mutable metadata: refs, `packed-refs` and `shallow`.
//
// The leading slash anchors each rule at the transfer root so a `refs`
// directory nested inside the object store cannot be matched by accident.
// `packed-refs` and `shallow` are files rather than directories and are absent
// from most repositories, which costs nothing: rsync ignores an include that
// matches no source path.
//
// `shallow` is present because a shallow clone's history ends at the grafted
// boundary. Without it the remote repository would advertise commits whose
// parents are absent, and `git log` would fail with a missing-object error
// instead of stopping at the same boundary the local checkout stops at.
//
// Objects deliberately do **not** travel here (FR-029, D-011): they have their
// own pass, which is the only one that may share files across workspaces. This
// pass keeps the released mode flags and comparator and is never given
// `--link-dest`, so every ref, `packed-refs` and `shallow` stays a private
// inode — a ref shared by hardlink would make one workspace's `git update-ref`,
// branch deletion or `gc`-driven ref packing instantly visible in every sibling
// workspace of the repository, which nothing in the specification authorizes or
// discloses.
//
// The leading protect rule is what keeps this pass's `--delete-excluded`
// sanitization compatible with that split. Deletion authority still lives here
// — after both passes the context holds nothing the allow-list does not name —
// but `objects` is now excluded from *this* pass, and without the protect rule
// `--delete-excluded` would delete the whole object store on every
// materialization and force a full re-transfer. It must precede the includes
// and the trailing `--exclude=*`, because rsync applies the first matching rule.
var gitContextMetadataFilters = []string{
	"--filter=P /objects/***",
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

// GitContextObjectsDirName is the object store's directory name, both inside
// the materialized context and inside the shared reference, where it is the
// entire content of `{reference}/context`.
//
// Cross-file contract with cmd/rexec/gitcontext.go, which bootstraps
// `{reference}/context` and its `last-used` stamp, and with the `--link-dest`
// argument below: rsync resolves a link-dest candidate as
// `{link-dest}/{path relative to the destination}`, so the reference's objects
// directory and the workspace's objects directory must be the two transfer
// roots for the paths to line up. Pointing either one a level higher silently
// stops matching and degrades every workspace to a private copy.
const GitContextObjectsDirName = "objects"

// gitContextObjectModeFlags are [modeFlags] without `-t` (FR-029, D-008).
//
// Times are dropped because an object file at the destination may be a hardlink
// shared with the context reference and with every sibling workspace of this
// repository: a `utime` on it is an in-place write on state this invocation
// does not own, reaching workspaces it is not materializing. `-p` is retained
// so a *newly created* entry carries the source mode, which is safe precisely
// because any mismatching entry is unlinked before the transfer runs and is
// therefore re-created rather than adjusted in place. Since the applying pass
// also carries `--ignore-existing`, `-p` can only ever reach an entry rsync
// itself has just created.
const gitContextObjectModeFlags = "-rlpD"

// BuildGitContextObjectArgs returns the argv for one object-store pass.
//
// The object store is transferred as its own pass, addressed at the `objects`
// directory on both ends, because that is the only granularity at which
// `--link-dest` can hardlink object files without also hardlinking the mutable
// metadata beside them (D-011).
//
// `--checksum` is the comparator, replacing rsync's default size-and-time
// heuristic: FR-029 forbids treating a matching size and modification time as
// proof that a destination object is intact, since an in-place write through
// one workspace can damage a shared object without changing either. It also
// makes the transfer decision content-based, which is why dropping `-t` from
// [gitContextObjectModeFlags] causes no re-transfer churn.
//
// detect selects the dry run whose `--itemize-changes` report names the
// destination entries to unlink. It deliberately carries no `--link-dest`: the
// question that pass asks is whether the *destination* entry still matches its
// source, and a link-dest candidate would answer about the reference instead.
//
// The applying pass — and only the applying pass — carries
// `--ignore-existing`, which is the structural half of the FR-029 invariant
// that no pass writes to an inode that may be shared. With it, rsync skips
// every destination file that exists at the moment it is reached: it applies no
// `chmod`, opens nothing for update, and can only create entries that are
// absent. The unlink of [gitContextRepairPaths] is what makes a mismatching
// entry absent, so repair still happens — as a fresh transfer or as a hardlink
// to the reference's repaired object, always on a new inode.
//
// The flag is what closes the detect-to-transfer race: a `chmod` landing after
// the dry run leaves that entry off the repair list, and without
// `--ignore-existing` the applying pass would then "fix" it in place on the
// shared inode. The cost is deliberate and bounded — drift that arrives inside
// that window is not repaired by *this* materialization, and is repaired by the
// next one, whose dry run does see it. FR-029 already specifies repair as
// eventual and per-workspace, while never touching a linked inode is absolute,
// so trading the first for the second is the only ordering the requirement
// permits. `--ignore-existing` must never be added to the detect pass: that
// pass exists to report on existing entries.
//
// It deliberately does *not* replace `-p`: dropping `--perms` would also stop
// rsync applying the source mode to files it creates, leaving every newly
// materialized object at the worker's umask.
//
// `--inplace`, `--append` and `--append-verify` are never emitted, here or
// anywhere in this package. rsync's default write-a-temporary-then-rename
// discipline is what makes concurrent materializations safe on a shared object
// store: a reader either sees a complete file or does not see it, and a
// replaced entry is a new inode rather than a partially rewritten shared one.
func BuildGitContextObjectArgs(rsyncPath, source, dest string, remoteShell []string, linkDest string, detect bool) []string {
	argv := make([]string, 0, 12)
	argv = append(argv, rsyncPath, gitContextObjectModeFlags, "--delete", "--checksum", secludedArgs)
	if rsh := remoteShellArg(remoteShell); rsh != "" {
		argv = append(argv, "--rsh="+rsh)
	}
	if linkDest != "" {
		argv = append(argv, "--link-dest="+linkDest)
	}
	if detect {
		argv = append(argv, "--itemize-changes", "--dry-run")
	} else {
		argv = append(argv, "--ignore-existing")
	}
	argv = append(argv, "--", source, dest)
	return argv
}

// gitContextRepairPaths returns the destination-relative paths an itemized dry
// run reported as differing from their source in content or in mode.
//
// rsync's itemization is `YXcstpoguax path`: position 0 is the update type,
// position 1 the file type, and the nine flags that follow name the attributes
// that differ. `c` (or `s`, when a checksum comparison is not what decided it)
// means the content differs and `p` means the permissions do; a file that does
// not exist at the destination itemizes as `+++++++++` and needs no unlink,
// which is why the flags are matched positively rather than by excluding `.`.
//
// Update type `.` is the trap this function existed to fall into. rsync uses it
// for a record where **no data is sent** and only attributes differ, which is
// exactly what a mode-only drift on an otherwise intact object produces:
// `.f...p..... pack/x.pack`. Accepting only the transferring update types `>`,
// `<` and `c` therefore silently dropped every readable mode drift, and the
// `-p` of the applying pass then repaired it with a `chmod` on the existing —
// possibly shared — inode, reaching sibling workspaces this invocation must
// not touch (FR-029; 2026-08-31 Codex review, finding 3). A `.` record is
// accepted only when `p` is among its flags: `t` (modification time), `o`, `g`,
// `a` and `x` are deliberately not repair triggers, because they are not
// comparison inputs and rewriting the entry for them would churn every shared
// object on every materialization (PV-T4-009).
//
// Both content and mode are repair triggers because a shared pack made
// unreadable is as broken as a truncated one, and mode cannot be corrected the
// cheap way: a `chmod` on an object shared by hardlink reaches every workspace
// naming that inode, including workspaces this invocation must not touch.
//
// This list is a *hint*, never the containment guarantee. It is computed by a
// dry run that finished before the applying pass starts, so it is stale by
// construction; the guarantee that no existing inode is written comes from
// `--ignore-existing` on the applying pass (see [BuildGitContextObjectArgs]).
func gitContextRepairPaths(itemized string) []string {
	var paths []string
	for line := range strings.SplitSeq(itemized, "\n") {
		line = strings.TrimRight(line, "\r")
		if len(line) < 13 || line[11] != ' ' {
			continue
		}
		if line[1] != 'f' {
			continue
		}
		flags := line[2:11]
		switch line[0] {
		case '>', '<', 'c':
			if !strings.ContainsAny(flags, "csp") {
				continue
			}
		case '.':
			if !strings.ContainsRune(flags, 'p') {
				continue
			}
		default:
			continue
		}
		if rel := strings.TrimSpace(line[12:]); rel != "" {
			paths = append(paths, rel)
		}
	}
	return paths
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
// Four passes run in a fixed order and all of them are required:
//
//  1. the reference object pass, transferring `objects/**` from the common
//     directory into `{reference}/objects`, when a reference is supplied;
//  2. the workspace object pass, transferring the same source into
//     `{mirror}/.git/objects` with `--link-dest` at the reference's objects
//     directory, so an object already materialized there arrives as a hardlink
//     rather than as a transfer (FR-029);
//  3. the mutable-metadata pass, which carries refs, `packed-refs` and
//     `shallow` with the released flags and comparator and owns the
//     `--delete-excluded` sanitization of the context as a whole;
//  4. the state pass, which restores this checkout's own HEAD and index.
//
// Ordering is load bearing in both directions. The metadata pass must follow
// the object passes and precede the state pass, because it deletes everything
// the allow-list does not name — running it last would delete what the state
// pass just wrote. Merging the metadata and state passes is impossible, because
// the two sources are different directories whenever the caller is in a
// `git worktree` checkout.
//
// reference is the absolute remote path of `{reference}/context`, already
// bootstrapped by the caller, or "" to materialize without sharing. Failure
// anywhere in the reference half is logged and swallowed: deduplication is an
// optimization and never a correctness precondition, so it may cost sharing and
// nothing else — never an exit status, a warning, a byte of the resulting
// context, or a byte on the caller's standard error. The workspace half keeps
// exactly the released fail-closed behavior, diagnostics included.
//
// A ref deleted while the metadata pass runs is absorbed rather than reported:
// see the exit-24 handling in runGitContextPass for why that is consistent and
// not a swallowed error.
//
// The config is deliberately not written here: the caller writes it remotely in
// the same round trip that proves consistency, because the metadata pass has
// just deleted it and a context without it must never be left behind as if it
// were usable.
func (s *Syncer) PushGitContext(ctx context.Context, gc GitContext, reference string) error {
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
	// The object pass is addressed at `{dest}/objects`, and rsync creates only
	// the final component of a destination path, so `{dest}` must exist before
	// it runs. Cross-file contract: cmd/rexec/gitcontext.go creates it with the
	// same control operation that bootstraps the reference. Local mode has no
	// control channel, so it creates the directory here — the same asymmetry
	// [Syncer.removeFromMirror] and Pull already apply to a host-less Syncer.
	if s.Host == "" {
		if err := ensureLocalGitContextDest(dest); err != nil {
			return err
		}
	}
	objectSource := withTrailingSlash(filepath.Join(gc.CommonDir, GitContextObjectsDirName))
	workspaceObjects := path.Join(dest, GitContextObjectsDirName)

	linkDest := s.materializeReferenceObjects(ctx, root, objectSource, reference, dest)

	if err := s.pushGitContextObjects(ctx, root, objectSource, workspaceObjects, linkDest, s.Stderr); err != nil {
		return err
	}

	passes := []struct {
		source         string
		filters        []string
		deleteExcluded bool
	}{
		{gc.CommonDir, gitContextMetadataFilters, true},
		{gc.GitDir, gitContextStateFilters, false},
	}
	for _, p := range passes {
		// Adjacent to the spawn, once per pass: the metadata pass carries
		// --delete-excluded, so a destination that became a symlink since the
		// last proof would have everything the allow-list does not name deleted
		// through it.
		if err := s.verifyPassDest(ctx, root, dest); err != nil {
			return err
		}
		argv := BuildGitContextArgs(
			s.rsyncPath(),
			withTrailingSlash(p.source),
			remoteSpec(s.Host, withTrailingSlash(dest)),
			s.RemoteShell,
			p.filters,
			p.deleteExcluded,
		)
		if _, err := s.runGitContextPass(ctx, argv, s.Stderr, gitContextMutablePass); err != nil {
			return err
		}
	}
	return nil
}

// verifyPassDest re-proves, immediately before one rsync pass is spawned, that
// the containment root and every component from it down to dest is still a
// directory and not a symlink.
//
// The pre-transfer proof -- remote.Client.EnsureContainedDirs for a hosted
// Syncer, [ensureLocalGitContextDest] for a local one -- answers about the
// instant it runs. Materialization is many round trips long, and the workspace
// is shared by design: run-mode spans share a workspace, so a concurrent shared
// holder's requested command can replace .git, objects or an ancestor with a
// symlink after that answer and before a pass follows it. rsync would then
// write, and on the --delete-excluded metadata pass delete, outside the
// workspace (2026-08-31 Codex re-review, finding 1). Moving the check to each
// spawn narrows the exposure from the whole materialization to one pass launch.
//
// RESIDUAL, structural and deliberate: this cannot be closed completely here.
// rsync addresses its destination by PATHNAME and offers no descriptor-anchored
// or no-follow traversal mode, so between this answer and the moment rsync's
// own traversal opens the destination there is a syscall-scale window in which
// a swap is still followed. The precondition is a concurrent hostile command in
// the SAME workspace, and the blast bound is what a shared holder of that
// workspace can already reach through its own mirror plus whatever a swapped
// component points at. The removal half narrows the same window in
// remote.RemoveManyUnderContainedRoot, and the residual is disclosed in
// docs/evidence/rexec-v0.6.0/fr031-proof-summary.md.
//
// A MISSING destination is accepted, and that is not a hole: the D-005
// pre-removal deletes the object store immediately before the pass that
// re-creates it, so absence is the ordinary state here, and rsync creates the
// final component itself. Absence is the ONLY thing accepted, though: a
// component that exists -- the terminal destination included -- must be a
// directory and must not be a symlink. A terminal regular file or FIFO would
// otherwise be handed to rsync as a destination directory, which is the same
// escape the symlink test refuses one step earlier.
//
// The root itself is proved before the walk, and it is not redundant with the
// pre-transfer proof above: the walk only ever inspects root-plus-a-component,
// so a RemoteWorktree replaced by a symlink is FOLLOWED by every lstat below it
// and no component test can see it (2026-08-31 Codex verification, F5).
//
// Hosted mode runs the same proof over the control channel through the
// [Syncer.VerifyRemotePath] hook, which cmd/rexec wires to
// remote.Client.VerifyContainedPath: one round trip that lstats the same
// component chain and accepts the same missing destination. Two shapes were
// tried and rejected before that hook existed, and neither may be reintroduced
// here -- the former ResolveRemotePath hook resolved with `realpath -e` and
// could not tell the legitimately absent destination above from a symlinked
// one, and reusing
// RemoveRemote as a probe makes a broken removal hook fail a materialization
// that must degrade instead
// (TestGitContextDegradesSilentlyWithoutTheReference). A nil hook is the
// released behavior, not a refusal; see the field's own documentation.
//
// Failure policy is the caller's, unchanged by the hosted half: this returns an
// error and the pass's own root decides. A reference-side refusal reaches
// [Syncer.materializeReferenceObjects], which degrades that workspace to a
// private object store; a workspace-side refusal fails the synchronization.
func (s *Syncer) verifyPassDest(ctx context.Context, root, dest string) error {
	if root == "" || dest == root {
		return nil
	}
	rel := strings.TrimPrefix(dest, root+"/")
	if rel == dest {
		return fmt.Errorf("sync: refusing to transfer into %q, which is not below %q", dest, root)
	}
	if s.Host != "" {
		if s.VerifyRemotePath == nil {
			return nil
		}
		if err := s.VerifyRemotePath(ctx, root, dest); err != nil {
			return fmt.Errorf("sync: refusing to transfer into %s: %w", dest, err)
		}
		return nil
	}
	if err := verifyLocalContainmentRoot(root); err != nil {
		return err
	}
	prefix := root
	for component := range strings.SplitSeq(rel, "/") {
		prefix = path.Join(prefix, component)
		info, err := os.Lstat(prefix)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("sync: inspect the Git context destination %q: %w", prefix, err)
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			return fmt.Errorf("sync: refusing to transfer into %q, reached through the symlink %q, which points outside the paths this invocation owns", dest, prefix)
		}
		if !info.IsDir() {
			return fmt.Errorf("sync: refusing to transfer into %q, because %q exists and is not a directory", dest, prefix)
		}
	}
	return nil
}

// verifyLocalContainmentRoot proves the host-less half of what
// verifyContainedPathScript's first test proves on a worker: the containment
// root exists, is a directory, and is not a symlink.
//
// Cross-file contract with that script in internal/remote/ops.go -- the hosted
// and host-less branches of [Syncer.verifyPassDest] must accept and refuse the
// same shapes, or the mode a caller happens to run in decides whether an escape
// is caught. A missing root is a refusal on both sides, unlike a missing
// component BELOW the root: rsync creates only the final component of its
// destination, so a materialization whose root is gone cannot succeed anyway,
// and the caller's failure policy (degrade for a reference, fail for a
// workspace) is the right place to absorb it.
func verifyLocalContainmentRoot(root string) error {
	info, err := os.Lstat(root)
	if err != nil {
		return fmt.Errorf("sync: inspect the containment root %q: %w", root, err)
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return fmt.Errorf("sync: refusing to materialize a Git context under the symlink %q, which points outside the paths this invocation owns", root)
	}
	if !info.IsDir() {
		return fmt.Errorf("sync: refusing to materialize a Git context under %q, which is not a directory", root)
	}
	return nil
}

// ensureLocalGitContextDest creates the context directory and its object store
// for a host-less Syncer, refusing to reach either one through a symlink — the
// mirror root they hang from included.
//
// The remote half of this proof is [remote.Client.EnsureContainedDirs], called
// by cmd/rexec before the transfer; this is the same guarantee for the local
// mode that has no control channel. Both exist because the context is
// disposable and the worker may run arbitrary commands inside the mirror: a
// `.git` or `.git/objects` replaced by a symlink would be adopted by an
// ordinary `MkdirAll`, and the D-005 pre-removal and the object passes would
// then delete and write through it, outside the workspace (2026-08-31 Codex
// review, finding 5).
//
// [os.Lstat] rather than Stat is the whole mechanism: Stat answers about the
// link's target and would accept the escape. The refusal is deliberate and not
// a silent repair — removing a path chosen by whatever wrote the link is a
// destructive act on unowned state, and this caller can fail closed instead.
func ensureLocalGitContextDest(dest string) error {
	root := filepath.Dir(dest)
	if err := os.MkdirAll(root, 0o750); err != nil {
		return fmt.Errorf("sync: create the local mirror root %q: %w", root, err)
	}
	// The root is proved AFTER the MkdirAll and before any directory is created
	// beneath it, because MkdirAll accepts an existing symlink-to-directory
	// silently -- it stats rather than lstats -- and creates nothing, so an
	// unchecked root would be followed by the two Mkdirs below and the whole
	// context would be materialized outside the mirror (2026-08-31 Codex
	// verification, F5). Checking first instead would have to special-case the
	// ordinary absent root this MkdirAll exists to create.
	if err := verifyLocalContainmentRoot(root); err != nil {
		return err
	}
	for _, dir := range []string{dest, filepath.Join(dest, GitContextObjectsDirName)} {
		info, err := os.Lstat(dir)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			if err := os.Mkdir(dir, 0o750); err != nil {
				return fmt.Errorf("sync: create the local Git context directory %q: %w", dir, err)
			}
		case err != nil:
			return fmt.Errorf("sync: inspect the local Git context directory %q: %w", dir, err)
		case info.Mode()&fs.ModeSymlink != 0:
			return fmt.Errorf("sync: refusing to materialize a Git context through the symlink %q, which points outside the paths this invocation owns", dir)
		case !info.IsDir():
			return fmt.Errorf("sync: refusing to materialize a Git context at %q, which is not a directory", dir)
		}
	}
	return nil
}

// materializeReferenceObjects transfers the object store into the shared
// reference and reports the `--link-dest` argument the workspace object pass
// should carry, or "" when the workspace must be materialized unshared.
//
// Two things are withdrawn together when this returns "": the `--link-dest`
// argument and the pre-pass removal below. Nothing else changes — the workspace
// object pass keeps `--checksum`, keeps no `-t`, and keeps its detect-then-
// unlink repair — because FR-029 requires *the object pass*, not merely the
// linked object pass, never to treat a matching size and modification time as
// proof that a destination object is intact. A private object damaged without
// changing its size or mtime must still be repaired when no reference is
// available; degradation costs sharing, never repair.
//
// The reference passes are run with their rsync diagnostics addressed at
// [io.Discard] rather than at Syncer.Stderr, which production wires to the
// process's own standard error. Only the bounded tail each pass keeps for its
// returned error survives, and that text reaches the degradation log below and
// nothing else. Relaying the stream instead — the released behavior of the
// workspace passes — printed rsync's "mkdir ... failed" and "File exists (17)"
// lines to the user's terminal on an invocation that then exited 0, which is
// the visible warning FR-029 forbids a degraded reference from producing.
//
// The pre-pass removal of the workspace's whole `objects` subtree is what makes
// re-linking reachable at all (D-005). rsync skips a destination file that
// already matches, so a workspace holding a private full copy from an earlier
// materialization would never become a hardlink: every object would match and
// nothing would be re-created through `--link-dest`. Removing the subtree first
// is cheap because the reference is already populated, so the pass that follows
// links rather than transfers. It is deliberately *not* unconditional: without a
// reference it would force a full re-transfer on every materialization, which is
// exactly the cost degradation must not have.
func (s *Syncer) materializeReferenceObjects(ctx context.Context, root, objectSource, reference, dest string) string {
	if reference == "" {
		return ""
	}
	referenceObjects := path.Join(reference, GitContextObjectsDirName)
	if err := s.pushGitContextObjects(ctx, reference, objectSource, referenceObjects, "", io.Discard); err != nil {
		slog.Info("git context object sharing unavailable; materializing a private object store",
			"reference", referenceObjects, "error", err)
		return ""
	}
	if err := s.removeGitContextEntries(ctx, root, dest, []string{GitContextObjectsDirName}); err != nil {
		slog.Info("git context objects could not be cleared for re-linking; materializing a private object store",
			"dest", dest, "error", err)
		return ""
	}
	return referenceObjects
}

// pushGitContextObjects runs one object-store destination as detect, unlink,
// then transfer (D-008, D-008a).
//
// The three steps exist because rsync decides *transfers* separately from
// *attribute application*: with `-p` retained, a mode-only difference would be
// repaired by a chmod on the existing destination file, and that file may be a
// hardlink shared with the context reference and with every sibling workspace
// of this repository. Such a write reaches workspaces this invocation does not
// own — it would silently repair, or damage, a workspace nobody asked it to
// touch — which is precisely the propagation FR-029 denies. Unlinking every
// mismatching entry first leaves rsync nothing to adjust in place: each repaired
// entry is re-created, as a fresh transfer or as a hardlink to the reference's
// already-repaired object, and therefore names a new inode carrying the correct
// content and mode while every surviving entry is left untouched.
//
// The unlink is a *repair* mechanism and not the isolation guarantee, because
// its input is a list the dry run finished computing before the transfer
// started. The isolation guarantee is `--ignore-existing` on the applying pass,
// which makes that pass incapable of touching an entry that exists when it is
// reached, however stale the list has become.
//
// The unlink is confined to destination-relative paths under this pass's own
// destination and validated for containment, so a hostile or malformed itemized
// line cannot name anything outside the object store being repaired.
//
// stderr is where rsync's diagnostics are relayed: Syncer.Stderr for a
// workspace destination, whose failures are reported, and [io.Discard] for the
// reference, whose failures are swallowed and must stay silent (FR-029).
func (s *Syncer) pushGitContextObjects(ctx context.Context, root, objectSource, dest, linkDest string, stderr io.Writer) error {
	if err := s.verifyPassDest(ctx, root, dest); err != nil {
		return err
	}
	detect := BuildGitContextObjectArgs(
		s.rsyncPath(), objectSource, remoteSpec(s.Host, withTrailingSlash(dest)), s.RemoteShell, "", true)
	itemized, err := s.runGitContextPass(ctx, detect, stderr, gitContextObjectPass)
	if err != nil {
		return err
	}
	if stale := gitContextRepairPaths(itemized); len(stale) > 0 {
		if err := s.removeGitContextEntries(ctx, root, dest, stale); err != nil {
			return fmt.Errorf("sync: repair the Git context object store at %s: %w", dest, err)
		}
	}
	// Re-proved here and not only above: the detect pass and the repair between
	// them are round trips, and the applying pass is the one that WRITES.
	if err := s.verifyPassDest(ctx, root, dest); err != nil {
		return err
	}
	argv := BuildGitContextObjectArgs(
		s.rsyncPath(), objectSource, remoteSpec(s.Host, withTrailingSlash(dest)), s.RemoteShell, linkDest, false)
	_, err = s.runGitContextPass(ctx, argv, stderr, gitContextObjectPass)
	return err
}

// removeGitContextEntries unlinks root-relative paths under an object-store
// destination, in one round trip.
//
// It is the object pass's repair half and the D-005 pre-removal, and it is
// deliberately not [Syncer.removeFromMirror]: that helper is anchored at the
// mirror worktree, while a context reference lives outside every mirror. The
// containment guarantee is the same one, applied at this root — lexical
// validation for every path, and, in local mode, an [os.Root] so the kernel
// refuses a symlinked component rather than following it out of the store.
//
// containment is the root the pass itself is contained by (the mirror worktree,
// or the context reference), and root is the removal's own anchor below it. The
// two are separate arguments because [os.Root] cannot vouch for the chain that
// reaches its root; see the proof adjacent to the open below.
//
// The list is not bounded by count. Every path in it comes from rsync's own
// itemization of this destination against its source, and a large list means a
// badly damaged object store, which is exactly the case that must still be
// repaired; refusing there would leave the damage in place.
func (s *Syncer) removeGitContextEntries(ctx context.Context, containment, root string, rels []string) error {
	if len(rels) == 0 {
		return nil
	}
	for _, rel := range rels {
		if _, err := safety.ValidateUnderRoot(root, rel); err != nil {
			return fmt.Errorf("sync: remove %q under %q: %w", rel, root, err)
		}
	}
	if s.RemoveRemote != nil {
		return s.RemoveRemote(ctx, root, rels)
	}
	if s.Host != "" {
		return errors.New("sync: no removal hook for a hosted worker")
	}
	// Re-proved HERE, adjacent to the open, and not merely by the caller's
	// pre-pass check: every path into this function crosses at least one rsync
	// execution, so a proof taken before that pass leaves an unbounded window a
	// concurrent holder can schedule into. [os.OpenRoot] confines the paths
	// resolved BELOW the root it is handed and says nothing about how that root
	// was reached -- Go 1.26 documents that it follows a symlink in the root
	// name itself -- so a `.git`, an `objects`, or the mirror root swapped after
	// the pass would have the removals below delete beneath the link's target
	// (2026-08-31 Codex verification, third pass). The hosted branch above needs
	// no equivalent because remote.Client's removal re-proves containment per
	// target inside its own round trip (removeManyUnderContainedRootLoop in
	// internal/remote/ops.go); this is the local half of that guarantee.
	//
	// The syscall-scale residual between this lstat chain and the open below is
	// the accepted one disclosed at [Syncer.verifyPassDest]; only the unbounded
	// interval is closed here.
	if err := s.verifyPassDest(ctx, containment, root); err != nil {
		return err
	}
	osRoot, err := os.OpenRoot(root)
	if err != nil {
		// A destination that does not exist holds nothing to remove: this is
		// the cold path, before any pass has created it.
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("sync: open %q: %w", root, err)
	}
	defer func() { _ = osRoot.Close() }()
	for _, rel := range rels {
		if err := osRoot.RemoveAll(filepath.FromSlash(rel)); err != nil {
			return fmt.Errorf("sync: remove %q under %q: %w", rel, root, err)
		}
	}
	return nil
}

// gitContextPassKind selects the exit-24 policy a pass runs under. The two
// kinds are not interchangeable and the distinction is a correctness one, not a
// tidiness one — see the exit-24 handling in [Syncer.runGitContextPass].
type gitContextPassKind int

const (
	// gitContextMutablePass carries refs, `packed-refs`, `shallow`, HEAD and
	// the index: files whose disappearance mid-transfer is an ordinary local
	// Git operation and cannot make the remote context wrong about any
	// revision the caller can name.
	gitContextMutablePass gitContextPassKind = iota

	// gitContextObjectPass carries the object store, where a vanished file is
	// a missing object rather than a deleted name.
	gitContextObjectPass
)

// runGitContextPass runs one git-context rsync invocation and returns its
// standard output, applying the churn retry and exit-status discipline of the
// given pass kind.
//
// stderr receives rsync's diagnostics as they stream; it is the caller's choice
// and not Syncer.Stderr, because a pass whose failure the caller swallows must
// not reach the user's terminal (see [Syncer.materializeReferenceObjects]).
// The bounded tail quoted in the returned error is kept either way.
func (s *Syncer) runGitContextPass(ctx context.Context, argv []string, stderr io.Writer, kind gitContextPassKind) (string, error) {
	// gitContextRetries bounds the churn retry to a single extra attempt:
	// one retry is enough to rebuild a file list without the vanished ref,
	// and looping further would let a repository under continuous ref
	// activity stall the transfer instead of proceeding with a context that
	// is already consistent.
	const gitContextRetries = 1
	for attempt := 0; ; attempt++ {
		tail := &stderrTail{w: stderr}
		phase := "git-context-transfer"
		if slices.Contains(argv, "--dry-run") {
			phase = "git-context-proof"
		}
		out, code, err := s.runProgress(ctx, exec.Cmd{Argv: argv, Stderr: tail}, phase)
		if err != nil {
			return "", fmt.Errorf("sync: git context transfer: %w", err)
		}
		if code == 0 {
			return out, nil
		}
		// Exit 24 is source-tree churn, not failure. `/refs/***` is part of
		// the metadata pass's allow-list and refs are mutable: `git branch -d`,
		// a stash, `git worktree remove`, or a background fetch can delete one
		// between rsync's file list and the transfer, which is precisely
		// what 24 reports. Failing the pass on it killed unrelated remote
		// gates at rexec exit 22 (Finding 2 of
		// docs/reviews/2026-08-26-rexec-fleet-usage-review.md). One retry is
		// attempted so the rebuilt file list can also --delete the now-absent ref from the worker.
		//
		// Whether an exhausted retry may then be *accepted* depends on which
		// pass churned, and only the mutable pass's tolerance is sound. A ref,
		// HEAD or index entry that no longer exists locally cannot make the
		// remote context wrong about any revision the caller can name — the
		// vanished name is simply gone on both sides, and cmd/rexec's HEAD
		// re-read and remote `rev-parse` proof still bound what the worker may
		// report.
		//
		// The object store also churns — a concurrent `git gc` repacks and then
		// prunes loose objects — but there the same tolerance is unsound
		// (2026-08-31 Codex review, finding 4). A reachable loose object can
		// vanish after the second file list while the pack that replaced it is
		// absent from that list, leaving the context missing an object the
		// caller's own HEAD needs. Nothing downstream catches it: the
		// consistency proof compares HEAD *text* and need not read the commit
		// object, so an incomplete store would be declared ready and the
		// requested Git command would fail with a missing object. An object
		// pass whose retry churns again therefore fails, which for a workspace
		// pass fails the invocation before the command starts and for a
		// reference pass degrades to a private object store
		// ([Syncer.materializeReferenceObjects]) — both fail-closed outcomes.
		//
		// Exit 23 stays fatal here. The mirror's convergence loop can tell
		// churn from a standing defect by re-running an itemized pass; this
		// transfer has no such loop, and the metadata pass carries
		// --delete-excluded, so accepting an unexplained partial transfer
		// would leave a half-deleted, half-rewritten Git directory behind
		// and present it as usable.
		if code == exitVanishedSource {
			if attempt < gitContextRetries {
				continue
			}
			if kind == gitContextMutablePass {
				return out, nil
			}
		}
		rerr := &RsyncError{Argv: argv, Code: code}
		if diag := tail.highlights(); diag != "" {
			// The diagnostic precedes the argv-bearing RsyncError text on
			// purpose: rexec output is commonly read through `tail -n`, and
			// the argv of a git-context pass is long enough to push the one
			// line that names the cause off the end.
			return "", fmt.Errorf("sync: git context transfer failed (%s): %w", diag, rerr)
		}
		return "", rerr
	}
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
