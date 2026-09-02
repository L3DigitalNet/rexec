package sync

import (
	"path"
	"sort"
	"strings"
)

// FilterKind is the rsync filter-rule kind a pattern is emitted as.
//
// rexec deliberately stopped emitting plain `--exclude=` rules. An exclude rule
// does two things at once: it withholds the pattern's matches from the sender
// *and* protects matching content already present on the receiver from
// --delete. The second half is what made the mirror unrepairable in issues #10
// and #11, so each pattern now declares which of the two behaviours it wants
// (verified against rsync 3.5.0).
type FilterKind int

const (
	// KindPerishable emits `-p PATTERN`: an exclude whose receiver-side
	// protection is dropped inside a directory rsync is deleting.
	//
	// Without the perishable modifier, a locally removed directory whose only
	// remaining mirror content is excluded — `pkg/.ruff_cache/`, say — can
	// never be deleted: rsync protects the cache, so the parent stays
	// non-empty and every pass reports "cannot delete non-empty directory:
	// pkg" forever (issue #10). The protection is what a developer wants for a
	// directory that still exists locally, and worthless for one that does
	// not, which is exactly the distinction `p` encodes.
	KindPerishable FilterKind = iota

	// KindHide emits `H PATTERN`: the content is hidden from the sender and
	// left unprotected on the receiver, so a copy already on the mirror is
	// deleted as soon as its parent directory is visible to the transfer.
	//
	// This is the nested-worktree rule (issue #11). A linked worktree is
	// withheld because it is a sibling checkout, not because the mirror is
	// entitled to keep an old copy of it: the copy mirrored *before* the rule
	// existed is precisely the poison that has to go, and an exclude rule
	// would preserve it forever. Hiding leaves rexec free to delete it while
	// still never transferring the worktree itself.
	KindHide

	// KindProtect emits `P PATTERN`: a receiver-only rule that prevents
	// deletion without making the matching local path eligible for upload.
	KindProtect

	// KindRisk emits `R PATTERN`: receiver content matching it remains eligible
	// for deletion even below a protected ancestor.
	KindRisk
)

// FilterRule is one rsync filter rule: a pattern plus the kind it is applied
// as. The kind is carried explicitly rather than inferred from the pattern's
// spelling, because both groups can legitimately contain an anchored
// slash-prefixed pattern and a mis-inferred kind silently changes what the
// mirror deletes.
type FilterRule struct {
	Kind    FilterKind
	Pattern string
}

// Arg renders the rule as the single argv element rsync expects.
func (r FilterRule) Arg() string {
	prefix := "-p "
	switch r.Kind {
	case KindHide:
		prefix = "H "
	case KindProtect:
		prefix = "P "
	case KindRisk:
		prefix = "R "
	}
	return "--filter=" + prefix + r.Pattern
}

// FilterRules pairs each pattern in excludes with its rule kind, preserving the
// order of excludes exactly.
//
// Order is the policy: rsync applies the first matching rule, so the assembled
// exclusion order from [BuildRootExcludes]/[BuildExcludes] must survive
// untouched into argv. nested names the subset that is hidden rather than
// perishably excluded; it is the list the Syncer already carries for reporting,
// and every entry of it also appears in excludes (see [mandatoryExcludes]).
func FilterRules(excludes, nested []string) []FilterRule {
	if len(excludes) == 0 {
		return nil
	}
	hidden := make(map[string]struct{}, len(nested))
	for _, pattern := range nested {
		hidden[pattern] = struct{}{}
	}
	rules := make([]FilterRule, 0, len(excludes))
	for _, pattern := range excludes {
		kind := KindPerishable
		if _, ok := hidden[pattern]; ok {
			kind = KindHide
		}
		rules = append(rules, FilterRule{Kind: kind, Pattern: pattern})
	}
	return rules
}

// filterRules is the Syncer's complete ordered policy. Every exact hide/protect
// pair must precede every ancestor rule: otherwise one preserved path's broad
// ancestor risk would win first-match evaluation over a later preserved sibling.
// Risk then protect for each ancestor lets a live directory delete ordinary
// siblings without itself being removed. cleanupPreservedPaths supplies the
// corresponding directory scan when an ancestor is absent. The direct
// nested-worktree purge remains authoritative even for conflicting policy.
func (s *Syncer) filterRules() []FilterRule {
	rules := make([]FilterRule, 0, len(s.Preserve)*3+len(s.Excludes))
	for _, rel := range s.Preserve {
		pattern := "/" + rel
		rules = append(rules,
			FilterRule{Kind: KindHide, Pattern: pattern},
			FilterRule{Kind: KindProtect, Pattern: pattern},
		)
	}
	ancestorSet := make(map[string]struct{})
	for _, rel := range s.Preserve {
		for ancestor := path.Dir(rel); ancestor != "."; ancestor = path.Dir(ancestor) {
			ancestorSet[ancestor] = struct{}{}
		}
	}
	ancestors := make([]string, 0, len(ancestorSet))
	for ancestor := range ancestorSet {
		ancestors = append(ancestors, ancestor)
	}
	sort.Slice(ancestors, func(i, j int) bool {
		iDepth := strings.Count(ancestors[i], "/")
		jDepth := strings.Count(ancestors[j], "/")
		if iDepth != jDepth {
			return iDepth > jDepth
		}
		return ancestors[i] < ancestors[j]
	})
	for _, ancestor := range ancestors {
		rules = append(rules,
			FilterRule{Kind: KindRisk, Pattern: "/" + ancestor + "/**"},
			FilterRule{Kind: KindProtect, Pattern: "/" + ancestor},
		)
	}
	return append(rules, FilterRules(s.Excludes, s.NestedWorktrees)...)
}

// nestedWorktreeRels converts the anchored nested-worktree patterns
// (`/.claude/worktrees/leg-a`) into the root-relative paths the mirror removal
// hook takes. The leading slash is rsync anchoring syntax, not part of the
// path, and passing it through would make every target look absolute to
// safety.ValidateUnderRoot.
func nestedWorktreeRels(patterns []string) []string {
	if len(patterns) == 0 {
		return nil
	}
	rels := make([]string, 0, len(patterns))
	for _, pattern := range patterns {
		if rel := strings.TrimPrefix(pattern, "/"); rel != "" {
			rels = append(rels, rel)
		}
	}
	return rels
}
