package sync

import (
	"slices"
	"strings"
	"testing"
)

func TestBuildArgsInitialPass(t *testing.T) {
	t.Parallel()

	got := BuildArgs("rsync", "/repo/", "worker:/remote/wt/", nil,
		FilterRules([]string{".git", "secrets/"}, nil), false)
	want := []string{
		"rsync", "-rlptD", "--delete", "--delete-delay", "-s",
		"--filter=-p .git", "--filter=-p secrets/",
		"--", "/repo/", "worker:/remote/wt/",
	}
	if !slices.Equal(got, want) {
		t.Errorf("BuildArgs\n got %q\nwant %q", got, want)
	}
}

func TestBuildArgsItemizePass(t *testing.T) {
	t.Parallel()

	got := BuildArgs("rsync", "/repo/", "worker:/remote/wt/", nil, nil, true)
	want := []string{
		"rsync", "-rlptD", "--delete", "--delete-delay", "-s",
		"--itemize-changes", "--", "/repo/", "worker:/remote/wt/",
	}
	if !slices.Equal(got, want) {
		t.Errorf("BuildArgs\n got %q\nwant %q", got, want)
	}
}

// Filter rules are order-sensitive because rsync applies the first matching
// rule, and the hide rules for nested worktrees must sit exactly where their
// patterns sat in the exclusion list rather than being grouped at either end.
func TestBuildArgsPreservesFilterOrder(t *testing.T) {
	t.Parallel()

	excludes := []string{"a/", "/.claude/worktrees/leg", "c/", "a/"}
	nested := []string{"/.claude/worktrees/leg"}
	got := BuildArgs("rsync", "/s/", "/d/", nil, FilterRules(excludes, nested), false)

	var seen []string
	for _, arg := range got {
		if rule, ok := strings.CutPrefix(arg, "--filter="); ok {
			seen = append(seen, rule)
		}
	}
	want := []string{"-p a/", "H /.claude/worktrees/leg", "-p c/", "-p a/"}
	if !slices.Equal(seen, want) {
		t.Errorf("filter order\n got %q\nwant %q", seen, want)
	}
}

// The rule kind comes from the nested-worktree list, never from the pattern's
// spelling: an anchored pattern that is merely a configured exclusion stays a
// perishable exclude, and a nested worktree stays hidden even next to an
// identically shaped neighbour.
func TestFilterRulesDeriveKindFromMembershipNotSpelling(t *testing.T) {
	t.Parallel()

	rules := FilterRules(
		[]string{"/vendor", "/.claude/worktrees/leg-a", ".venv/"},
		[]string{"/.claude/worktrees/leg-a"},
	)
	want := []FilterRule{
		{Kind: KindPerishable, Pattern: "/vendor"},
		{Kind: KindHide, Pattern: "/.claude/worktrees/leg-a"},
		{Kind: KindPerishable, Pattern: ".venv/"},
	}
	if !slices.Equal(rules, want) {
		t.Errorf("FilterRules\n got %+v\nwant %+v", rules, want)
	}
	if got := want[0].Arg(); got != "--filter=-p /vendor" {
		t.Errorf("perishable Arg() = %q", got)
	}
	if got := want[1].Arg(); got != "--filter=H /.claude/worktrees/leg-a" {
		t.Errorf("hide Arg() = %q", got)
	}
}

// The Syncer resolves its own kinds from the two lists it carries, so a pass
// never has to be told them separately.
func TestSyncerFilterRulesMarkNestedWorktreesAsHidden(t *testing.T) {
	t.Parallel()

	s := &Syncer{
		Excludes:        []string{".git", ".rexec/", "/.workflow/worktrees/leg-b"},
		NestedWorktrees: []string{"/.workflow/worktrees/leg-b"},
	}
	got := s.filterRules()
	want := []FilterRule{
		{Kind: KindPerishable, Pattern: ".git"},
		{Kind: KindPerishable, Pattern: ".rexec/"},
		{Kind: KindHide, Pattern: "/.workflow/worktrees/leg-b"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("filterRules\n got %+v\nwant %+v", got, want)
	}
}

func TestSyncerFilterRulesPutExactPreservationBeforeExcludes(t *testing.T) {
	t.Parallel()

	s := &Syncer{
		Excludes: []string{"build/", "reports/"},
		Preserve: []string{"build/go-verify.stamp", "reports/cache"},
	}
	got := s.filterRules()
	want := []FilterRule{
		{Kind: KindHide, Pattern: "/build/go-verify.stamp"},
		{Kind: KindProtect, Pattern: "/build/go-verify.stamp"},
		{Kind: KindRisk, Pattern: "/build/**"},
		{Kind: KindProtect, Pattern: "/build"},
		{Kind: KindHide, Pattern: "/reports/cache"},
		{Kind: KindProtect, Pattern: "/reports/cache"},
		{Kind: KindRisk, Pattern: "/reports/**"},
		{Kind: KindProtect, Pattern: "/reports"},
		{Kind: KindPerishable, Pattern: "build/"},
		{Kind: KindPerishable, Pattern: "reports/"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("filterRules\n got %+v\nwant %+v", got, want)
	}
}

func TestBuildArgsOmitsCompressionAndArchive(t *testing.T) {
	t.Parallel()

	got := BuildArgs("rsync", "/s/", "/d/", nil, nil, false)
	for _, forbidden := range []string{"-z", "--compress", "-a", "--archive"} {
		if slices.Contains(got, forbidden) {
			t.Errorf("BuildArgs must not pass %q: %q", forbidden, got)
		}
	}
}

func TestBuildArgsCustomRsyncPath(t *testing.T) {
	t.Parallel()

	got := BuildArgs("/opt/bin/rsync", "/s/", "/d/", nil, nil, false)
	if got[0] != "/opt/bin/rsync" {
		t.Errorf("argv[0] = %q, want %q", got[0], "/opt/bin/rsync")
	}
}

func TestBuildPullArgs(t *testing.T) {
	t.Parallel()

	got := BuildPullArgs("rsync", "worker:/remote/wt/dist", "/repo/", nil)
	want := []string{"rsync", "-rlptD", "-s", "--", "worker:/remote/wt/dist", "/repo/"}
	if !slices.Equal(got, want) {
		t.Errorf("BuildPullArgs\n got %q\nwant %q", got, want)
	}
}

// The local tree is authoritative, so a pull must never delete local files.
func TestBuildPullArgsNeverDeletes(t *testing.T) {
	t.Parallel()

	got := BuildPullArgs("rsync", "host:/wt/dist", "/repo/", nil)
	for _, forbidden := range []string{"--delete", "--delete-delay", "--delete-after"} {
		if slices.Contains(got, forbidden) {
			t.Errorf("BuildPullArgs must not pass %q: %q", forbidden, got)
		}
	}
}

func TestRemoteSpec(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		host string
		path string
		want string
	}{
		{name: "with host", host: "worker", path: "/wt/", want: "worker:/wt/"},
		{name: "local mode", host: "", path: "/wt/", want: "/wt/"},
		{name: "path with spaces", host: "worker", path: "/my wt/", want: "worker:/my wt/"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := remoteSpec(tc.host, tc.path); got != tc.want {
				t.Errorf("remoteSpec(%q, %q) = %q, want %q", tc.host, tc.path, got, tc.want)
			}
		})
	}
}

// Paths containing spaces reach rsync as single argv elements and are never
// quoted for a remote shell, because -s keeps them off the shell command line.
func TestSyncerPathsWithSpacesAreNotQuoted(t *testing.T) {
	t.Parallel()

	s := &Syncer{
		Host:           "worker",
		LocalRoot:      "/home/dev/my repo",
		RemoteWorktree: "/srv/rexec/work trees/abc",
	}
	argv := BuildArgs(s.rsyncPath(), s.source(), s.destination(), nil, nil, false)

	source, dest := argv[len(argv)-2], argv[len(argv)-1]
	if source != "/home/dev/my repo/" {
		t.Errorf("source = %q, want %q", source, "/home/dev/my repo/")
	}
	if dest != "worker:/srv/rexec/work trees/abc/" {
		t.Errorf("dest = %q, want %q", dest, "worker:/srv/rexec/work trees/abc/")
	}
	if !slices.Contains(argv, "-s") {
		t.Errorf("argv must carry -s so remote paths bypass the remote shell: %q", argv)
	}
}

func TestSyncerAddsTrailingSlashOnlyOnce(t *testing.T) {
	t.Parallel()

	s := &Syncer{Host: "h", LocalRoot: "/repo/", RemoteWorktree: "/wt/"}
	if got := s.source(); got != "/repo/" {
		t.Errorf("source = %q, want %q", got, "/repo/")
	}
	if got := s.destination(); got != "h:/wt/" {
		t.Errorf("destination = %q, want %q", got, "h:/wt/")
	}
}

// IR-004: the effective SSH options must reach both rsync directions, and a
// token rsync would word-split is dropped rather than silently becoming two
// arguments.
func TestRemoteShellArg(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		given []string
		want  string
	}{
		{name: "none", given: nil, want: ""},
		{
			name:  "options survive in order",
			given: []string{"ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=5"},
			want:  "ssh -o BatchMode=yes -o ConnectTimeout=5",
		},
		{
			name:  "a splittable token is dropped",
			given: []string{"ssh", "-o", "Proxy Command=evil"},
			want:  "ssh -o",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := remoteShellArg(tc.given); got != tc.want {
				t.Errorf("remoteShellArg(%q) = %q, want %q", tc.given, got, tc.want)
			}
		})
	}
}

func TestBuildArgsCarriesTheRemoteShellInBothDirections(t *testing.T) {
	t.Parallel()

	shell := []string{"ssh", "-o", "BatchMode=yes"}
	push := BuildArgs("rsync", "/repo/", "worker:/wt/", shell, nil, false)
	pull := BuildPullArgs("rsync", "worker:/wt/dist", "/repo/", shell)
	for name, argv := range map[string][]string{"push": push, "pull": pull} {
		if !slices.Contains(argv, "--rsh=ssh -o BatchMode=yes") {
			t.Errorf("%s argv = %q, want the remote shell option", name, argv)
		}
	}

	// A local (host-less) transfer involves no shell at all, so rsync's own
	// default must not be overridden.
	local := BuildArgs("rsync", "/a/", "/b/", nil, nil, false)
	for _, arg := range local {
		if strings.HasPrefix(arg, "--rsh=") {
			t.Errorf("local argv = %q, want no remote shell", local)
		}
	}
}

// A configured pattern may legitimately begin with a byte rsync's filter
// language also uses — `+`, `-`, and `!` are the merge-file rule prefixes and
// the list-clearing token — and it may contain spaces. Each rule must reach
// rsync as exactly one argv element, with the pattern intact after the "-p "
// or "H " prefix rexec adds: rexec never builds a shell command line for the
// transfer, so nothing re-splits these, and a pattern that arrived split or
// re-quoted would silently withhold the wrong paths.
func TestFilterArgsKeepMetacharacterPatternsInOneElement(t *testing.T) {
	t.Parallel()

	excludes := []string{"+dir/", "-dir/", "!", "- with space/", "+ /anchored"}
	got := BuildArgs("rsync", "/s/", "/d/", nil, FilterRules(excludes, nil), false)

	var seen []string
	for _, arg := range got {
		if rule, ok := strings.CutPrefix(arg, "--filter="); ok {
			seen = append(seen, rule)
		}
	}
	want := []string{"-p +dir/", "-p -dir/", "-p !", "-p - with space/", "-p + /anchored"}
	if !slices.Equal(seen, want) {
		t.Errorf("filter rules\n got %q\nwant %q", seen, want)
	}
	if len(seen) != len(excludes) {
		t.Errorf("got %d filter arguments for %d patterns: each pattern must be one element", len(seen), len(excludes))
	}
}
