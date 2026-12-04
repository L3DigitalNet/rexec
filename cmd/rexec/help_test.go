package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/L3DigitalNet/rexec/internal/config"
	"github.com/L3DigitalNet/rexec/internal/runlog"
	"github.com/L3DigitalNet/rexec/internal/sync"
	"github.com/L3DigitalNet/rexec/internal/worker"
)

// TestHelpMentionsEveryFlag is the drift guard: a flag that exists but is not
// documented is a defect, because the help text is the only documentation a
// copied binary carries. The flag sets are enumerated rather than listed here so
// that adding a flag cannot also silently update the expectation.
//
// The enumeration is the target flag set, not the v0.1 one: help documents the
// surface the router dispatches on, so a guard that walked the legacy flag sets
// would demand documentation for the very flags v0.2 removed.
func TestHelpMentionsEveryFlag(t *testing.T) {
	t.Parallel()

	var o targetOptions
	assertFlagsDocumented(t, "rexec", newTargetGlobalFlagSet(&o), overviewHelp())

	for _, sub := range targetSubcommands {
		fs, ok := newTargetSubcommandFlagSet(sub, &o)
		if !ok {
			t.Fatalf("newTargetSubcommandFlagSet(%q) reported the name as unknown, but it is in targetSubcommands", sub)
		}
		text, ok := subcommandHelp[sub]
		if !ok {
			t.Fatalf("subcommand %q has no entry in subcommandHelp", sub)
		}
		assertFlagsDocumented(t, sub, fs, text)
	}
}

func TestHelpExplainsDebianPackageExtension(t *testing.T) {
	t.Parallel()
	configHelp := topicConfig()
	for _, want := range []string{"provision.debian.packages", "provision.debian.additional_packages", "extends the baseline or declared replacement"} {
		if !strings.Contains(configHelp, want) {
			t.Errorf("topicConfig() = %q, want %q", configHelp, want)
		}
	}
	setupHelp := helpSetup()
	for _, want := range []string{"additional_packages extends", "requires a Debian worker"} {
		if !strings.Contains(setupHelp, want) {
			t.Errorf("helpSetup() = %q, want %q", setupHelp, want)
		}
	}
}

func assertFlagsDocumented(t *testing.T, label string, fs *flag.FlagSet, help string) {
	t.Helper()
	fs.VisitAll(func(f *flag.Flag) {
		if !strings.Contains(help, "-"+f.Name) {
			t.Errorf("%s help does not document flag -%s", label, f.Name)
		}
	})
}

// Every option the hard cut removed must be absent from every page. A removed
// flag that survives in prose sends a reader to a command line the parser
// rejects by name, which is worse than no documentation at all.
func TestHelpAdvertisesNoRemovedSurface(t *testing.T) {
	t.Parallel()

	pages := helpPages()
	for name := range removedFlags {
		// The OPTIONS section names the removals once, deliberately, so the
		// overview is exempt from the flag scan; every other page is not.
		for label, text := range pages {
			if label == "overview" {
				continue
			}
			if strings.Contains(text, "--"+name) {
				t.Errorf("%s still documents the removed option --%s", label, name)
			}
		}
	}

	// Prose that survives a flag rename: the removed authorities themselves.
	for _, phrase := range []string{
		"fallback_to_local", "remote_state_root", "remote_cache_root",
		"~/.config/rexec", "XDG_CONFIG_HOME", "provision.fedora", "[provision.tools",
		`"core:`,
	} {
		for label, text := range pages {
			// The migrate topic is the one page that must name each removed
			// authority, because naming it is how a migration finds it.
			if label == "topic migrate" {
				continue
			}
			if strings.Contains(text, phrase) {
				t.Errorf("%s still presents the removed authority %q", label, phrase)
			}
		}
	}
}

// helpPages returns every rendered page keyed by a label, so a scan cannot miss
// one by forgetting to list it.
func helpPages() map[string]string {
	pages := map[string]string{"overview": overviewHelp(), "usage": usageText}
	for _, topic := range helpTopics {
		pages["topic "+topic.name] = topic.body
	}
	for sub, text := range subcommandHelp {
		pages["subcommand "+sub] = text
	}
	return pages
}

func TestUsageReferenceCoversThePublicSurface(t *testing.T) {
	t.Parallel()

	_, sourceFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller could not locate help_test.go")
	}
	path := filepath.Join(filepath.Dir(sourceFile), "..", "..", "docs", "usage.md")
	data, err := os.ReadFile(path) // #nosec G304 -- path is derived from this source file.
	if err != nil {
		t.Fatalf("read docs/usage.md: %v", err)
	}
	usage := string(data)

	var o targetOptions
	flagSets := []*flag.FlagSet{newTargetGlobalFlagSet(&o)}
	for _, sub := range targetSubcommands {
		if !strings.Contains(usage, "`rexec "+sub) {
			t.Errorf("usage reference does not document subcommand %q", sub)
		}
		fs, ok := newTargetSubcommandFlagSet(sub, &o)
		if !ok {
			t.Fatalf("subcommand %q has no flag set", sub)
		}
		flagSets = append(flagSets, fs)
	}
	for _, fs := range flagSets {
		fs.VisitAll(func(f *flag.Flag) {
			prefix := "--"
			if f.Name == "v" || f.Name == "vv" {
				prefix = "-"
			}
			if !strings.Contains(usage, "`"+prefix+f.Name) {
				t.Errorf("usage reference does not document flag %s%s", prefix, f.Name)
			}
		})
	}
	for _, topic := range topicNames() {
		if !strings.Contains(usage, "`"+topic+"`") {
			t.Errorf("usage reference does not name help topic %q", topic)
		}
	}
	for _, section := range []string{
		"[remote]", "[ssh]", "[tools]", "[execution]", "[env]", "[sync]", "[logging]",
		"[provision.debian]", "[project.requirements]",
	} {
		if !strings.Contains(usage, section) {
			t.Errorf("usage reference does not document configuration section %s", section)
		}
	}
	// No removed option may be presented as usable. The removed configuration
	// keys are exempt from this scan because the reference must name them once,
	// in its migration table: that naming is how a v0.1 repository finds what it
	// has to restate.
	for _, removed := range []string{"--local", "--remote-only", "--repo", "--fallback"} {
		if strings.Contains(usage, removed) {
			t.Errorf("usage reference still documents the removed option %q", removed)
		}
	}
	for _, legacy := range []string{
		"fallback_to_local", "remote_state_root", "remote_cache_root",
		"max_sync_passes", ".rexecignore", "probe",
	} {
		if !strings.Contains(usage, legacy) {
			t.Errorf("usage reference does not tell a v0.1 repository what replaced %q", legacy)
		}
	}
}

// Every subcommand must also be reachable from the overview, so that a user who
// only runs --help learns the whole surface.
func TestOverviewListsEverySubcommandAndTopic(t *testing.T) {
	t.Parallel()

	help := overviewHelp()
	for _, sub := range targetSubcommands {
		if !strings.Contains(help, sub) {
			t.Errorf("overview does not mention subcommand %q", sub)
		}
	}
	for _, name := range topicNames() {
		if !strings.Contains(help, name) {
			t.Errorf("overview does not mention topic %q", name)
		}
	}
	for _, section := range []string{
		"NAME", "SYNOPSIS", "DESCRIPTION", "SUBCOMMANDS", "OPTIONS",
		"CONFIGURATION", "PARALLELISM", "EXIT CODES", "PREREQUISITES", "TOPICS",
	} {
		if !strings.Contains(help, section+"\n") {
			t.Errorf("overview is missing the %s section", section)
		}
	}
}

// The overview must state the remote-only contract and the Git boundary, since
// both replace behavior a v0.1 user relied on.
//
// The metadata sentence is pinned together with its condition. It was once
// written as an unconditional claim and survived the arrival of
// [sync].git_context, telling every reader of the always-printed overview
// something the binary no longer did; the opt-in name below is what keeps a
// future reflow from dropping the qualifier again. "--pull" and ".git" are
// pinned for the same reason on the other side: the read-only guarantee the
// Git-context topic states depends on that refusal being real and stated.
func TestOverviewStatesTheRemoteOnlyAndGitBoundaries(t *testing.T) {
	t.Parallel()

	help := overviewHelp()
	for _, want := range []string{
		"no local execution path",
		"never retries",
		"no git metadata",
		"run git locally instead",
		"git_context",
		"--pull — which always refuses .git",
	} {
		if !strings.Contains(help, want) {
			t.Errorf("the overview does not state %q", want)
		}
	}
}

// Every exit status rexec can produce must appear in the table, and the table is
// generated from the target status constants, so this also proves the two cannot
// disagree.
func TestExitCodeTableCoversEveryStatus(t *testing.T) {
	t.Parallel()

	table := exitCodeTable()
	for _, row := range exitCodeRows {
		if !strings.Contains(table, strconv.Itoa(row.code)) {
			t.Errorf("exit code table omits %d", row.code)
		}
		if !strings.Contains(table, row.desc) {
			t.Errorf("exit code table omits the description of %d", row.code)
		}
	}
	if !strings.Contains(overviewHelp(), table) {
		t.Error("the overview does not embed the generated exit code table")
	}

	// Every reason with a fixed status must be representable in the table:
	// a status the classifier can return but help never lists is undocumented
	// behavior.
	for _, reason := range []outcomeReason{
		reasonUsage, reasonCheckDrift, reasonWorkerUnavailable, reasonClientConfig,
		reasonPreCommandCancelled, reasonSyncFailure, reasonCompletionUnknown,
		reasonCompletionUnknownCancelled, reasonPullFailure, reasonPullCancelled,
		reasonSetupUnsatisfied,
	} {
		status, ok := statusForReason(reason)
		if !ok {
			t.Fatalf("statusForReason(%q) reported no fixed status", reason)
		}
		if !strings.Contains(table, strconv.Itoa(status)) {
			t.Errorf("exit code table omits status %d, which reason %q returns", status, reason)
		}
	}
}

// Token-presence checks cannot prove that help preserves the safety semantics
// attached to a flag or shared exit code. Pin the distinctions where a
// plausible shorter description would mislead a user about destructive writes
// or whether their requested remote command may have started.
func TestHelpDocumentsSafetySemantics(t *testing.T) {
	t.Parallel()

	if !strings.Contains(helpConfig, "Symbolic-link targets are always") {
		t.Error("config help does not preserve the unconditional symbolic-link refusal")
	}
	if !strings.Contains(exitCodeTable(), "pre-command control failure") {
		t.Error("exit-code help does not include control failures in exit 21")
	}
	if !strings.Contains(exitCodeTable(), "may have started; completion unknown") {
		t.Error("exit-code help does not preserve uncertainty after transport failure")
	}
	if !strings.Contains(helpClean, "never executed") {
		t.Error("clean help does not preserve that a declared remedy is display text")
	}
	if !strings.Contains(helpClean, "was kept, retry when that run has finished") {
		t.Error("clean help does not preserve that --all contention on a live workspace is not a failure")
	}
	if !strings.Contains(helpDoctor, "tailnet") {
		t.Error("doctor help does not summarize the tailnet reachability clause")
	}
	if !strings.Contains(helpReclaim, "pre-v0.6.0 stamp and age rules alone decide it") {
		t.Error("reclaim help does not preserve the objectless-row annotation")
	}
	if !strings.Contains(helpSetup(), "--check never mutates") {
		t.Error("setup help does not preserve that --check cannot change the worker")
	}
}

// These clauses are the user-visible boundary between retained worker output
// and ordinary exclusion. A shorter "not synchronized" description would lose
// which side is hidden, which side is protected, and when cleanup is allowed.
func TestHelpDocumentsPreserveSemantics(t *testing.T) {
	t.Parallel()

	topic := topicExclusions()
	for claim, want := range map[string]string{
		"ordered exact paths":          "exact [sync].preserve paths, in declaration order",
		"sender and receiver behavior": "Each exact path is hidden from the sender and protected on the receiver.",
		"local absence":                "local absence does not delete worker state already\n  there",
		"validation boundary":          "absolute, non-canonical, whitespace-padded",
		"reserved metadata":            ".git or .rexec path\n  components",
		"overlap rejection":            "duplicates, and ancestor/descendant overlaps",
		"ordinary exclude distinction": "does not give the copy on\n  the worker [sync].preserve semantics",
		"workspace lifecycle":          "clean --all and reclaim remove it with the workspace",
	} {
		if !strings.Contains(topic, want) {
			t.Errorf("exclusions help does not state %s: got topic without %q", claim, want)
		}
	}
	for label, text := range map[string]string{"sync": helpSync, "clean": helpClean} {
		if !strings.Contains(text, "[sync].preserve") {
			t.Errorf("%s help does not connect synchronization or cleanup to [sync].preserve", label)
		}
	}
}

// Receipt bytes alone are insufficient after an archive backend has lost the
// tree they name. Keep check, diagnosis, activation, and repair descriptions on
// the same health predicate so help never claims a broken tool is ready.
func TestHelpDocumentsDurableToolHealth(t *testing.T) {
	t.Parallel()

	setup := helpSetup()
	for _, want := range []string{
		"self-contained contribution",
		"broken contribution is reported as\ndrift rather than activated",
		"--check reports that drift without mutation",
		"ordinary\nsetup repairs it under the same lock",
	} {
		if !strings.Contains(setup, want) {
			t.Errorf("setup help does not preserve tool-health claim %q", want)
		}
	}
	tools := topicTools()
	if !strings.Contains(tools, "requires both that receipt and a healthy,\nself-contained contribution") {
		t.Error("tools help makes receipt presence sufficient without contribution health")
	}
	if !strings.Contains(helpDoctor, "Doctor reports repair attempts for rejected existing identities") ||
		!strings.Contains(helpDoctor, "Missing tools remain absent") ||
		!strings.Contains(helpDoctor, "Failed repair makes the") {
		t.Error("doctor help does not state repair scope and failed-repair readiness")
	}
}

// The compact pathname is a compatibility guarantee, not a configurable
// optimization: socket-using tools depend on its byte budget, while collision
// fencing and cleanup depend on the full-identity owner marker.
func TestHelpDocumentsCompactScratchContract(t *testing.T) {
	t.Parallel()

	topic := topicCaches
	for claim, want := range map[string]string{
		"fixed namespace":   "/srv/rexec/s/<workspace-token>/<invocation-token>",
		"base bound":        "base is at most 32\nbytes",
		"AF_UNIX budget":    "leaving 75 bytes in Linux's AF_UNIX pathname limit",
		"worker root":       "disk-backed state outside both the store and workspaces",
		"symlink refusal":   "real directory, not a symbolic\nlink",
		"collision fence":   "full workspace-identity owner\nmarker fences a token collision",
		"leaf lifecycle":    "removes that leaf when the wrapper exits",
		"cleanup lifecycle": "clean --cache and clean --all remove it only when the owner marker matches",
	} {
		if !strings.Contains(topic, want) {
			t.Errorf("caches help does not state %s: got topic without %q", claim, want)
		}
	}
	for _, schema := range []string{
		worker.CompatibilityRecord,
		worker.BaselineSchema,
		worker.ProtocolSchema,
		worker.StoreSchema,
		worker.LayoutSchema,
	} {
		if !strings.Contains(helpDoctor, schema) || !strings.Contains(topicMigrate, schema) {
			t.Errorf("v2 help does not bind doctor and rollback to schema %q", schema)
		}
	}
	if !strings.Contains(helpClean, "scratch ownership mismatch is refused") ||
		!strings.Contains(helpReclaim, "token collision is refused") {
		t.Error("clean and reclaim help do not preserve scratch collision custody")
	}
}

// Preserve and scratch are configuration and worker contracts. Advertising a
// flag for either would invent a second authority that the parser cannot honor.
func TestHelpDoesNotInventPreserveOrScratchFlags(t *testing.T) {
	t.Parallel()

	for label, text := range helpPages() {
		for _, flag := range []string{"--preserve", "--tmpdir", "--scratch-root", "--store-root"} {
			if strings.Contains(text, flag) {
				t.Errorf("%s advertises out-of-scope flag %q", label, flag)
			}
		}
	}
}

func TestTopicsRenderNonEmpty(t *testing.T) {
	t.Parallel()

	for _, topic := range helpTopics {
		if topic.summary == "" {
			t.Errorf("topic %q has no summary for the index", topic.name)
		}
		if len(strings.TrimSpace(topic.body)) < 200 {
			t.Errorf("topic %q body is too short to be a deep dive: %q", topic.name, topic.body)
		}
		if !strings.HasSuffix(topic.body, "\n") {
			t.Errorf("topic %q body does not end in a newline", topic.name)
		}
		if got, ok := lookupTopic(topic.name); !ok || got.name != topic.name {
			t.Errorf("lookupTopic(%q) did not return the topic", topic.name)
		}
	}
	if _, ok := lookupTopic("nope"); ok {
		t.Error("lookupTopic accepted an unknown topic")
	}
}

// The config topic must carry the whole reference, since it is what a user
// without the repository reads before writing a configuration file.
func TestConfigTopicEmbedsTheRootTemplate(t *testing.T) {
	t.Parallel()

	body, ok := lookupTopic("config")
	if !ok {
		t.Fatal("the config topic is missing")
	}
	if !strings.Contains(body.body, rootConfigTemplate) {
		t.Error("the config topic does not embed the template config init writes")
	}
}

// Every compiled default and every SSH bound must be visible in help, derived
// from the configuration package rather than retyped, so a changed default
// cannot leave help asserting the old one.
func TestConfigTopicPublishesEveryDefaultAndBound(t *testing.T) {
	t.Parallel()

	topic, ok := lookupTopic("config")
	if !ok {
		t.Fatal("the config topic is missing")
	}
	d := config.RootDefaults()
	for _, want := range []string{
		strconv.Itoa(d.SSH.ConnectTimeoutSeconds),
		strconv.Itoa(d.SSH.ServerAliveIntervalSeconds),
		strconv.Itoa(d.SSH.ServerAliveCountMax),
		strconv.Itoa(d.Sync.MaxPasses),
		strconv.FormatInt(d.Logging.HistoryMaxBytes, 10),
		fmt.Sprintf("%d-%d", config.MinConnectTimeoutSeconds, config.MaxConnectTimeoutSeconds),
		fmt.Sprintf("%d-%d", config.MinServerAliveIntervalSeconds, config.MaxServerAliveIntervalSeconds),
		fmt.Sprintf("%d-%d", config.MinServerAliveCountMax, config.MaxServerAliveCountMax),
	} {
		if !strings.Contains(topic.body, want) {
			t.Errorf("the config topic does not publish %q", want)
		}
	}
}

// The tools topic is the only place a copied binary explains the declaration
// grammar, so every accepted core name and every qualified backend must appear
// in it, enumerated from the configuration package.
func TestToolsTopicListsEveryCoreNameAndBackend(t *testing.T) {
	t.Parallel()

	topic, ok := lookupTopic("tools")
	if !ok {
		t.Fatal("the tools topic is missing")
	}
	core := config.CoreTools()
	if len(core) != 12 {
		t.Fatalf("expected the pinned release to publish 12 core names, got %d", len(core))
	}
	for _, name := range core {
		if !strings.Contains(topic.body, name) {
			t.Errorf("the tools topic does not list the core name %q", name)
		}
	}
	for _, backend := range qualifiedBackendNames {
		if backend == config.BackendCore {
			t.Fatal("core is a canonical identity, not a declarable backend")
		}
		if !strings.Contains(topic.body, backend) {
			t.Errorf("the tools topic does not list the backend %q", backend)
		}
	}
	if !strings.Contains(topic.body, config.MiseVersion) {
		t.Error("the tools topic does not name the pinned mise release the grammar is frozen against")
	}
	for _, want := range []string{"pipx:git+https://", "full lowercase 40-hex", "package_version", "astral-sh/uv", "PEP 610"} {
		if !strings.Contains(topic.body, want) {
			t.Errorf("the tools topic omits Git source guidance %q", want)
		}
	}
}

// Help must reach stdout with status 0. Routing it through the flag package's
// error path would put it on stderr behind a "flag: help requested" prefix and
// exit 2, which is what this asserts against.
func TestRunHelpWritesToStdoutAndSucceeds(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"overview", []string{"--help"}, "SYNOPSIS"},
		{"short form", []string{"-h"}, "SYNOPSIS"},
		{"help subcommand", []string{"help"}, "SYNOPSIS"},
		{"topic", []string{"help", "parallel"}, "WORKER PARALLELISM"},
		{"config topic", []string{"help", "config"}, "CONFIGURATION REFERENCE"},
		{"tools topic", []string{"help", "tools"}, "EXACT TOOL DECLARATIONS"},
		{"migrate topic", []string{"help", "migrate"}, "MIGRATING FROM v0.1"},
		{"exclusions topic", []string{"help", "exclusions"}, "WHAT IS WITHHELD FROM THE WORKER"},
		{"subcommand page", []string{"setup", "--help"}, "usage: rexec setup"},
		{"config page", []string{"config", "-h"}, "usage: rexec config init"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newInproc(t)

			if code := run(tc.args); code != 0 {
				t.Fatalf("run(%q) = %d, want 0", tc.args, code)
			}
			stdout, stderr := p.output()
			if !strings.Contains(stdout, tc.want) {
				t.Errorf("stdout = %q, want it to contain %q", stdout, tc.want)
			}
			if stderr != "" {
				t.Errorf("stderr = %q, want help on stdout only", stderr)
			}
			if got := p.sshCommands(t); got != "" {
				t.Errorf("help contacted the transport: %q", got)
			}
		})
	}
}

// Each subcommand page must stand alone: it is what `rexec <sub> --help` prints,
// with no overview around it.
func TestSubcommandHelpIsSelfContained(t *testing.T) {
	t.Parallel()

	for _, sub := range targetSubcommands {
		text := subcommandHelp[sub]
		if !strings.Contains(text, "usage: rexec "+sub) {
			t.Errorf("%s help does not open with its own usage line: %q", sub, text)
		}
	}
}

// printSubcommandHelp is reached with a name parse would have rejected only by a
// routing defect; it falls back to the overview rather than printing nothing.
func TestPrintSubcommandHelpFallsBackToOverview(t *testing.T) {
	t.Parallel()

	var b strings.Builder
	printSubcommandHelp(&b, "deploy")
	if !strings.Contains(b.String(), "SYNOPSIS") {
		t.Errorf("printSubcommandHelp(unknown) = %q, want the overview", b.String())
	}
}

// The exclusions topic tells users which rules they cannot override and in which
// order the rest apply, so it must stay in step with the lists internal/sync
// actually assembles. This is the same drift guard as TestHelpMentionsEveryFlag,
// aimed at the other end of the contract.
func TestExclusionsTopicListsEveryCompiledPattern(t *testing.T) {
	t.Parallel()

	topic, ok := lookupTopic("exclusions")
	if !ok {
		t.Fatal("the exclusions topic is missing")
	}
	for _, pattern := range sync.MandatoryExcludes() {
		if !strings.Contains(topic.body, pattern) {
			t.Errorf("the exclusions topic does not mention the mandatory exclusion %q", pattern)
		}
	}
	for _, pattern := range sync.DefaultExcludes() {
		if !strings.Contains(topic.body, pattern) {
			t.Errorf("the exclusions topic does not mention the built-in exclusion %q", pattern)
		}
	}
	// The migration of a surviving .rexecignore is the one exclusion rule a
	// v0.1 repository will hit first, and losing a pattern silently is the
	// failure the rejection exists to prevent.
	if !strings.Contains(topic.body, config.IgnoreFileName) {
		t.Error("the exclusions topic does not explain that .rexecignore is no longer read")
	}
	if !strings.Contains(topic.body, "[sync].exclude") {
		t.Error("the exclusions topic does not name the configured exclusion authority")
	}
}

// What withholding does to content already on the worker is the half of the
// contract the pattern lists cannot show, and the half issues #9/#10/#11 were
// misdiagnosed from. Each claim below is a distinct outcome, so a reader can
// tell which of them applies to the mirror in front of them.
func TestExclusionsTopicExplainsMirrorConsequences(t *testing.T) {
	t.Parallel()

	topic, ok := lookupTopic("exclusions")
	if !ok {
		t.Fatal("the exclusions topic is missing")
	}
	for _, want := range []struct {
		claim   string
		phrases []string
	}{
		{"exclusions are perishable", []string{"delete a directory locally", "removed from the mirror"}},
		{"nested worktrees are purged", []string{"purged from the mirror on every synchronization"}},
		// The removal happens once; the passes that judge it are the ordinary
		// ones max_passes has left plus one granted pass (FR-027, EC-016).
		// "A single retry" was the wording that contradicted the model.
		{"the removal happens once", []string{"exactly once per", "between one and 50"}},
		// Phrases are kept short enough to survive the topic's own line
		// wrapping, which splits longer claims across a newline and indent.
		{"the pass accounting after it", []string{"one granted pass", "not charged", "reports no changes at all"}},
		{"the failure modes", []string{"more than 50 paths are stuck", "exit 22"}},
		{"the residual case needs rexec clean", []string{"still exists locally", "rexec clean"}},
	} {
		for _, phrase := range want.phrases {
			if !strings.Contains(topic.body, phrase) {
				t.Errorf("the exclusions topic does not explain that %s: %q is missing", want.claim, phrase)
			}
		}
	}
}

// FR-029 narrows the FR-015 discard guarantee: it no longer covers an
// in-place modification of a shared object file, only a replacement write.
// The topic must state the replacement-versus-in-place distinction, the
// blast radius (this repository's workspaces, never another repository's
// context, never the local checkout), which attributes are repaired and
// which are not, and the recovery for each client generation — while never
// offering removal of the context reference as a repair, or `clean --all`
// alone as the metadata-drift remedy (D-010).
func TestGitContextTopicStatesTheNarrowedBoundary(t *testing.T) {
	t.Parallel()

	topic, ok := lookupTopic("git-context")
	if !ok {
		t.Fatal("the git-context topic is missing")
	}
	for _, want := range []string{
		// (a) replacement-versus-in-place distinction.
		"a replacement write",
		"in-place modification of a shared\n  object file",
		// (b) blast radius.
		"never another\n  repository's context, and never your local checkout",
		// (c) attributes repaired and not repaired.
		"content or mode is repaired",
		"modification-time-only or ownership-only\n  difference",
		"repaired by no materialization",
		// (d) per-client recovery.
		"re-materializing\n  the affected workspace with a current client",
		"rexec clean --all",
		"rexec reclaim",
	} {
		if !strings.Contains(topic.body, want) {
			t.Errorf("the git-context topic does not state %q", want)
		}
	}
	// Negative control (D-010): the reference is never offered as a repair,
	// and the metadata remedy is never `clean --all` alone.
	if !strings.Contains(topic.body, "Removing the context reference repairs nothing") {
		t.Error("the git-context topic does not state that removing the context reference repairs nothing")
	}
	if strings.Contains(topic.body, "clean --all alone") == false {
		t.Error("the git-context topic does not name the clean --all alone pitfall for metadata-only drift")
	}
}

// Exit 22 covers two failures with opposite remedies, and the status alone
// cannot tell them apart: the topic must name the failure_kind that does.
func TestExitCodesTopicNamesBothSynchronizationFailures(t *testing.T) {
	t.Parallel()

	topic, ok := lookupTopic("exit-codes")
	if !ok {
		t.Fatal("the exit-codes topic is missing")
	}
	for _, want := range []string{"sync_failure", failureKindMirrorDivergence, "rexec clean"} {
		if !strings.Contains(topic.body, want) {
			t.Errorf("the exit-codes topic does not mention %q", want)
		}
	}
}

// The logging topic is the only documentation of the record format a copied
// binary carries, so every field name must appear in it.
func TestLoggingTopicDocumentsEveryRecordField(t *testing.T) {
	t.Parallel()

	topic, ok := lookupTopic("logging")
	if !ok {
		t.Fatal("the logging topic is missing")
	}

	data, err := json.Marshal(runlog.Record{})
	if err != nil {
		t.Fatalf("marshal record: %v", err)
	}
	var fields map[string]any
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatalf("unmarshal record: %v", err)
	}
	for name := range fields {
		if !strings.Contains(topic.body, name) {
			t.Errorf("the logging topic does not document the %q field", name)
		}
	}

	for _, want := range []string{
		runlog.HistoryName, runlog.RotatedHistoryName, runlog.DiagnosticsName,
		runlog.GitignoreName, "enabled", "history_max_bytes", "best-effort",
	} {
		if !strings.Contains(topic.body, want) {
			t.Errorf("the logging topic does not mention %q", want)
		}
	}
}

// setup is the one command with a worker requirement beyond POSIX, so the
// overview must say which family it can converge and which package manager it
// drives. Fedora support was removed with the hard cut; naming it again would
// promise a path that no longer exists.
func TestOverviewNamesTheSupportedProvisioningFamily(t *testing.T) {
	t.Parallel()

	help := overviewHelp()
	for _, want := range []string{"Debian", "apt", "POSIX"} {
		if !strings.Contains(help, want) {
			t.Errorf("the overview does not mention %q as part of the setup contract", want)
		}
	}
	if strings.Contains(help, "Fedora") || strings.Contains(help, "dnf") {
		t.Error("the overview still advertises the removed Fedora provisioning path")
	}
}

// Help text is read in a terminal, so nothing may rely on a wide window.
func TestHelpTextStaysWithin100Columns(t *testing.T) {
	t.Parallel()

	for label, text := range helpPages() {
		for i, line := range strings.Split(text, "\n") {
			if len(line) > 100 {
				t.Errorf("%s line %d is %d columns: %q", label, i+1, len(line), line)
			}
		}
	}
}

func TestParseHelpForms(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		args  []string
		sub   string
		topic string
	}{
		{name: "long form", args: []string{"--help"}},
		{name: "short form", args: []string{"-h"}},
		{name: "help subcommand", args: []string{"help"}, sub: "help"},
		{name: "help topic", args: []string{"help", "config"}, sub: "help", topic: "config"},
		{name: "help exit codes topic", args: []string{"help", "exit-codes"}, sub: "help", topic: "exit-codes"},
		{name: "subcommand long form", args: []string{"doctor", "--help"}, sub: "doctor"},
		{name: "subcommand short form", args: []string{"clean", "-h"}, sub: "clean"},
		{name: "config help", args: []string{"config", "--help"}, sub: "config"},
		{name: "help after option", args: []string{"--no-auto-parallel", "--help"}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			inv, err := parseTarget(tc.args)
			if err != nil {
				t.Fatalf("parseTarget(%q): %v", tc.args, err)
			}
			if !inv.opts.help {
				t.Fatalf("parseTarget(%q) did not record a help request", tc.args)
			}
			if inv.sub != tc.sub {
				t.Errorf("sub = %q, want %q", inv.sub, tc.sub)
			}
			if inv.topic != tc.topic {
				t.Errorf("topic = %q, want %q", inv.topic, tc.topic)
			}
		})
	}
}

func TestParseRejectsUnknownTopic(t *testing.T) {
	t.Parallel()

	_, err := parseTarget([]string{"help", "nonsense"})
	if err == nil {
		t.Fatal("parseTarget(help nonsense) succeeded, want a usage error")
	}
	if classify(err) != statusUsage {
		t.Errorf("classify = %d, want %d", classify(err), statusUsage)
	}
	// The message has to name the alternatives: the user has no other index.
	for _, name := range topicNames() {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("error %q does not list topic %q", err, name)
		}
	}
}

// evidenceReceipts is the EV-001 document every help text that states a transport
// cost must name; TestHelpTransportEvidenceExists checks that the file is real.
const evidenceReceipts = "docs/evidence/issue-25-transport/receipts.md"

// TestHelpDocumentsMultiplexedTransport pins the GitHub #25 deliverables (SPEC-IUFN
// §18.7) in the overview, which owns the full statement: one master per run or sync,
// the control-directory location and residue, precedence over the user's ssh
// configuration, no fallback, the MaxSessions dependency, batched retrieval with its
// aliased-path exception, and the costs that remain with their evidence.
func TestHelpDocumentsMultiplexedTransport(t *testing.T) {
	t.Parallel()

	overview := overviewHelp()
	for _, want := range []string{
		"TRANSPORT",
		"one ssh multiplexing master per invocation",
		"rexec-mux-<pid>-<random>",
		"$XDG_RUNTIME_DIR, else /tmp; $TMPDIR is never used",
		"0700",
		"parent-death signal",
		"next run or sync removes it",
		"override any connection-sharing setting in your ~/.ssh/config",
		"no opt-out key and no direct fallback",
		"MaxSessions",
		"one round trip",
		"one shared rsync",
		"retried once",
		"prefix of another",
		"keep one direct\n  connection per step",
		"What remains",
		"sequential guard and transfer sessions",
		"worker-side work itself",
		"not guaranteed",
		evidenceReceipts,
	} {
		if !strings.Contains(overview, want) {
			t.Errorf("the overview does not state %q", want)
		}
	}
}

// TestHelpTransportReachesEveryAffectedTopic is the T11.1 inventory made
// executable: every help page that describes the transport, ssh configuration or
// --pull carries the transport statement that applies to it.
func TestHelpTransportReachesEveryAffectedTopic(t *testing.T) {
	t.Parallel()

	config, _ := lookupTopic("config")
	logging, _ := lookupTopic("logging")
	exitCodes, _ := lookupTopic("exit-codes")
	cases := []struct {
		name string
		text string
		want []string
	}{
		{"sync", subcommandHelp["sync"], []string{
			"one ssh multiplexing master", "overriding any connection-sharing setting",
			"no opt-out", "no direct fallback", "rexec-mux-<pid>-<random>", evidenceReceipts,
		}},
		{"setup", subcommandHelp["setup"], []string{"one direct ssh connection per step", "TRANSPORT"}},
		{"doctor", subcommandHelp["doctor"], []string{"direct ssh connection per step", "TRANSPORT"}},
		{"clean", subcommandHelp["clean"], []string{"one direct ssh connection per step", "TRANSPORT"}},
		{"reclaim", subcommandHelp["reclaim"], []string{"one direct ssh connection per step", "TRANSPORT"}},
		{"config topic", config.body, []string{
			"multiplexing master", "override any connection-sharing", "no key to turn multiplexing off", evidenceReceipts,
		}},
		{"logging topic", logging.body, []string{"multiplexing master's life", "teardown"}},
		{"exit-codes topic", exitCodes.body, []string{
			"multiplexing master cannot be set up", "client_config", "worker_unavailable",
			"pre_command_cancelled", "the diagnostic says the master exited",
		}},
	}
	for _, c := range cases {
		for _, want := range c.want {
			if !strings.Contains(c.text, want) {
				t.Errorf("%s help does not state %q", c.name, want)
			}
		}
	}
}

// TestHelpTransportEvidenceExists keeps the cited cost evidence real: a help text that
// names a receipts path must name a file that exists in the repository.
func TestHelpTransportEvidenceExists(t *testing.T) {
	t.Parallel()

	if _, err := os.Stat(filepath.Join("..", "..", filepath.FromSlash(evidenceReceipts))); err != nil {
		t.Errorf("cited evidence %s: %v", evidenceReceipts, err)
	}
}
