package sync

import (
	"bufio"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"

	"github.com/L3DigitalNet/remote-execution/internal/config"
	"github.com/L3DigitalNet/remote-execution/internal/workspace"
)

// MandatoryExclude is the one pattern rexec never lets a caller drop.
//
// The remote worktree must not contain a synchronized Git directory (spec §9.3,
// AC-03): the remote side is an execution mirror, not a clone, and copying the
// object store would both dwarf the source transfer and let a remote tool mutate
// history that only the local repository is authoritative for (D1, D3).
//
// It is spelled without a trailing slash, and that is load bearing rather than
// cosmetic. `.git/` matches only a directory, but in a `git worktree` checkout
// the local `.git` is a pointer *file* holding `gitdir: <absolute local path>`,
// so the trailing-slash form let that file through: it disclosed a local
// filesystem path and left an inert artifact on the worker (issue #8), and with
// `[sync].git_context` enabled it also overwrote the materialized context
// directory with a same-named file on every pass (verified against rsync 3.4.4).
// The slash-less form matches both shapes.
//
// Over-exclusion is impossible, which is what makes the broader pattern safe:
// Git refuses `.git` as a tracked path at every depth — `git update-index`
// answers "Invalid path '.git'" and `git add` ignores it (verified on Git
// 2.55.0) — so no repository can legitimately carry content this rule would
// withhold. rsync matches a slash-less pattern against the basename at any
// depth, so a nested `.git` (a submodule's pointer file, a vendored checkout) is
// covered too, and every one of those is Git metadata rather than tracked
// content.
//
// The `[sync].git_context` opt-in does not weaken this rule; it withholds the
// local Git directory just as strictly and materializes a separate, sanitized,
// disposable context instead (see gitcontext.go). Nothing under the local Git
// directory is ever transferred by this list.
const MandatoryExclude = ".git"

// RunLogExclude keeps rexec's own repository-local execution log out of the
// mirror.
//
// <repo>/.rexec holds history.jsonl and diagnostics.log (see internal/runlog),
// which are local records of what rexec did. Sending them would put a growing,
// constantly rewritten file into every transfer, and — because the remote side
// never writes it — the deletion pass would fight the local writer. It is
// mandatory rather than a default so that no configuration can turn it off.
const RunLogExclude = ".rexec/"

// MandatoryExcludes returns the fixed patterns rexec always applies first, in
// order. They are not configurable and cannot be dropped.
//
// It deliberately omits the nested-worktree rules, which depend on the
// repository being synchronized rather than on rexec's policy alone: this
// function is also what `rexec help` renders as the invariant exclusion list,
// and a per-repository rule has no place in that text. [mandatoryExcludes] is
// the assembly both exclusion authorities actually use.
func MandatoryExcludes() []string {
	return []string{MandatoryExclude, RunLogExclude}
}

// NestedWorktreeExcludes returns anchored rsync patterns withholding every
// linked `git worktree` checkout that lives strictly below repoRoot.
//
// A worktree nested inside the repository (this fleet uses
// `.claude/worktrees/<leg>` and `.workflow/worktrees/<leg>`) is an ordinary
// directory to rsync, so without these rules a sibling leg's entire checkout is
// mirrored as content of the parent workspace: it churns under convergence and
// strands directories the mirror can no longer reconcile (issue #11, fleet
// usage review 2026-08-26 rec 11). Discovery is local and needs no
// configuration; see [workspace.NestedWorktrees] for what it treats as an
// answerable repository.
//
// Each pattern carries a leading slash, which in rsync's filter syntax anchors
// it to the transfer root. Without it rsync matches the pattern against the end
// of every path, so a same-named directory deeper in the tree — a fixture
// called `.claude/worktrees/leg-a` inside a test corpus, say — would be
// withheld too, and the developer would see tracked content silently missing
// from the mirror.
//
// It fails rather than returning an empty list when discovery fails, so an
// unanswerable `git worktree list` stops the invocation before the mirror is
// built instead of quietly mirroring a sibling checkout (FR-021, OQ-003).
func NestedWorktreeExcludes(repoRoot string) ([]string, error) {
	nested, err := workspace.NestedWorktrees(repoRoot)
	if err != nil {
		return nil, fmt.Errorf("sync: discover nested worktrees: %w", err)
	}
	if len(nested) == 0 {
		return nil, nil
	}
	patterns := make([]string, 0, len(nested))
	for _, rel := range nested {
		patterns = append(patterns, "/"+rel)
	}
	return patterns, nil
}

// mandatoryExcludes is the single seam through which both [BuildExcludes] and
// [BuildRootExcludes] obtain the non-overridable rules.
//
// The two authorities must produce identical mandatory sets: `rexec sync` still
// builds its list through the v0.1 path while `rexec run` uses the schema-1
// one, and a rule present in only one of them would make consecutive commands
// disagree about the mirror's contents — each pass deleting or restoring what
// the other wrote. Add a mandatory rule here, never in one caller.
//
// The nested-worktree patterns come back separately as well, so a caller that
// must report them — the Syncer constructors, for the log line — does not run
// `git worktree list` a second time and risk naming a different set from the
// one rsync was given.
func mandatoryExcludes(repoRoot string) (all, nested []string, err error) {
	nested, err = NestedWorktreeExcludes(repoRoot)
	if err != nil {
		return nil, nil, err
	}
	return append(MandatoryExcludes(), nested...), nested, nil
}

// IgnoreFileName is the optional repository-root file holding project-specific
// rsync exclude patterns (spec §9.4).
const IgnoreFileName = ".rexecignore"

// DefaultExcludes returns the conservative built-in exclusions of spec §9.3:
// local machine state and regenerable heavyweight caches.
//
// Generic build-output names such as build/ and target/ are deliberately absent.
// Some repositories track source under exactly those names, and silently
// withholding tracked source would make the remote tree differ from the local
// one in a way no developer would think to look for (spec §9.3). Anyone who
// wants them excluded declares it in configuration or `.rexecignore`.
func DefaultExcludes() []string {
	return []string{
		".venv/",
		"__pycache__/",
		".pytest_cache/",
		".mypy_cache/",
		".ruff_cache/",
		".tox/",
		".nox/",
		"node_modules/",
		".DS_Store",
	}
}

// BuildRootExcludes assembles the ordered schema-1 exclusion list.
//
// Order is the policy, because rsync applies the first matching rule: the
// mandatory rules (`.git`, `.rexec/`, and the nested linked worktrees) come
// first and can never be overridden, then the built-in defaults, then
// `[sync].exclude` — most general to most
// project-specific. `.rexecignore` deliberately contributes nothing: schema 1
// rejects the file outright during configuration loading, so a repository that
// still carries one fails before this point rather than having its patterns
// silently dropped here.
//
// repoRoot is the repository being synchronized, needed only to discover the
// linked worktrees nested inside it (see [mandatoryExcludes]); unlike
// [BuildExcludes] this function never reads anything from that directory.
//
// The mandatory pair is what keeps `.rexec/history.jsonl` and
// `.rexec/diagnostics.log` — the two correlated record files — out of every
// transfer, so no configuration can push a repository-local record into the
// worker mirror.
//
// The list does not vary with policy.GitContext. The opt-in once appended a
// second, slash-less `.git` rule of its own, which meant the default path kept
// the narrower `.git/` and leaked a worktree checkout's pointer file (issue #8);
// [MandatoryExclude] now carries the slash-less form for every invocation, so
// there is one rule rather than two variants that can drift apart. policy is
// still the parameter because `[sync].exclude` comes from it.
func BuildRootExcludes(repoRoot string, policy config.SyncPolicy) ([]string, error) {
	mandatory, _, err := mandatoryExcludes(repoRoot)
	if err != nil {
		return nil, err
	}
	return rootExcludesFrom(mandatory, policy), nil
}

// rootExcludesFrom is the schema-1 assembly with the mandatory group already
// resolved, so [BuildRootExcludes] and [NewRoot] share one discovery pass and
// cannot produce different lists for the same repository.
func rootExcludesFrom(mandatory []string, policy config.SyncPolicy) []string {
	defaults := DefaultExcludes()
	excludes := make([]string, 0, len(defaults)+len(policy.Exclude)+len(mandatory))
	excludes = append(excludes, mandatory...)
	excludes = append(excludes, defaults...)
	for _, pattern := range policy.Exclude {
		if trimmed := strings.TrimSpace(pattern); trimmed != "" {
			excludes = append(excludes, trimmed)
		}
	}
	return excludes
}

// BuildExcludes assembles the full ordered exclude list for a repository.
//
// Order is the policy, because rsync applies the first matching rule: the
// mandatory rules (`.git`, `.rexec/`, and the nested linked worktrees) come
// first and can never be overridden, then the spec §9.3 defaults, then
// configured patterns, then `.rexecignore` from the repository root — most
// general to most project-specific.
//
// The mandatory group is shared with [BuildRootExcludes] through
// [mandatoryExcludes] precisely so `rexec sync` and `rexec run` withhold the
// same paths; see that function for what diverging would cost.
//
// A missing `.rexecignore` is normal and yields no error; any other read failure
// does, because silently continuing would mean transferring files the developer
// believed were withheld (AC-15). `.rexecignore` is not self-excluding: it
// synchronizes with the rest of the tree unless a rule excludes it (spec §9.4).
func BuildExcludes(repoRoot string, cfgExcludes []string) ([]string, error) {
	defaults := DefaultExcludes()
	mandatory, _, err := mandatoryExcludes(repoRoot)
	if err != nil {
		return nil, err
	}
	excludes := make([]string, 0, len(defaults)+len(cfgExcludes)+len(mandatory)+8)
	excludes = append(excludes, mandatory...)
	excludes = append(excludes, defaults...)

	for _, pattern := range cfgExcludes {
		// A blank configured pattern would become "--exclude=", which rsync
		// rejects; drop it rather than fail a whole run over dead config.
		if trimmed := strings.TrimSpace(pattern); trimmed != "" {
			excludes = append(excludes, trimmed)
		}
	}

	fromFile, err := readIgnoreFile(filepath.Join(repoRoot, IgnoreFileName))
	if err != nil {
		return nil, err
	}
	return append(excludes, fromFile...), nil
}

// readIgnoreFile parses `.rexecignore` into rsync exclude patterns.
//
// The syntax is rsync's own (spec §9.4); this function only strips the two
// conveniences the spec's example relies on — blank lines and `#` comments.
// It deliberately does not interpret, reorder, or validate the patterns, so a
// developer's rule reaches rsync exactly as written.
func readIgnoreFile(path string) ([]string, error) {
	// This file controls which repository content may leave the workstation.
	// Opening it with no-follow semantics prevents a repository symlink from
	// turning an arbitrary local file into rsync filter arguments and error
	// diagnostics. The open and no-follow check must be one operation; Lstat
	// followed by Open would leave a replacement race.
	f, err := openNoFollow(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("sync: read %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()

	var patterns []string
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		// Surrounding whitespace is stripped: rsync would treat a trailing
		// space as part of the pattern, which is never what an editor-inserted
		// space means.
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		patterns = append(patterns, line)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("sync: read %s: %w", path, err)
	}
	return patterns, nil
}
