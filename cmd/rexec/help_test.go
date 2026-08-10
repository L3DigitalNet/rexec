package main

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/L3DigitalNet/remote-execution/internal/runlog"
	"github.com/L3DigitalNet/remote-execution/internal/sync"
)

// TestHelpMentionsEveryFlag is the drift guard: a flag that exists but is not
// documented is a defect, because the help text is the only documentation a
// copied binary carries. The flag sets are enumerated rather than listed here so
// that adding a flag cannot also silently update the expectation.
func TestHelpMentionsEveryFlag(t *testing.T) {
	t.Parallel()

	var o options
	assertFlagsDocumented(t, "rexec", newGlobalFlagSet(&o), overviewHelp())

	for _, sub := range subcommands {
		fs, ok := newSubcommandFlagSet(sub, &o)
		if !ok {
			t.Fatalf("newSubcommandFlagSet(%q) reported the name as unknown, but it is in subcommands", sub)
		}
		text, ok := subcommandHelp[sub]
		if !ok {
			t.Fatalf("subcommand %q has no entry in subcommandHelp", sub)
		}
		assertFlagsDocumented(t, sub, fs, text)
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

	var o options
	flagSets := []*flag.FlagSet{newGlobalFlagSet(&o)}
	for _, sub := range subcommands {
		if !strings.Contains(usage, "`rexec "+sub) {
			t.Errorf("usage reference does not document subcommand %q", sub)
		}
		fs, ok := newSubcommandFlagSet(sub, &o)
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
		"[ssh]", "[execution]", "[env]", "[sync]", "[logging]", "[provision]",
		"[provision.fedora]", "[provision.debian]", "[provision.tools",
	} {
		if !strings.Contains(usage, section) {
			t.Errorf("usage reference does not document configuration section %s", section)
		}
	}
}

// Every subcommand must also be reachable from the overview, so that a user who
// only runs --help learns the whole surface.
func TestOverviewListsEverySubcommandAndTopic(t *testing.T) {
	t.Parallel()

	help := overviewHelp()
	for _, sub := range subcommands {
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

// Every exit status rexec can produce must appear in the table, and the table is
// generated from the constants classify() applies, so this also proves the two
// cannot disagree.
func TestExitCodeTableCoversEveryStatus(t *testing.T) {
	t.Parallel()

	table := exitCodeTable()
	for _, row := range exitCodeRows {
		if !strings.Contains(table, itoa(row.code)) {
			t.Errorf("exit code table omits %d", row.code)
		}
		if !strings.Contains(table, row.desc) {
			t.Errorf("exit code table omits the description of %d", row.code)
		}
	}
	if !strings.Contains(overviewHelp(), table) {
		t.Error("the overview does not embed the generated exit code table")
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
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var digits []byte
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	return string(digits)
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
func TestConfigTopicEmbedsBothTemplates(t *testing.T) {
	t.Parallel()

	body, ok := lookupTopic("config")
	if !ok {
		t.Fatal("the config topic is missing")
	}
	for _, template := range []string{userConfigTemplate, repoConfigTemplate} {
		if !strings.Contains(body.body, template) {
			t.Error("the config topic does not embed the template config init writes")
		}
	}
}

// Help text is read in a terminal, so nothing may rely on a wide window.
func TestHelpTextStaysWithin100Columns(t *testing.T) {
	t.Parallel()

	texts := map[string]string{"overview": overviewHelp(), "usage": usageText}
	for _, topic := range helpTopics {
		texts["topic "+topic.name] = topic.body
	}
	for sub, text := range subcommandHelp {
		texts["subcommand "+sub] = text
	}

	for label, text := range texts {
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
		{name: "help after option", args: []string{"--local", "--help"}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			inv, err := parse(tc.args)
			if err != nil {
				t.Fatalf("parse(%q): %v", tc.args, err)
			}
			if !inv.opts.help {
				t.Fatalf("parse(%q) did not record a help request", tc.args)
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

	_, err := parse([]string{"help", "nonsense"})
	if err == nil {
		t.Fatal("parse(help nonsense) succeeded, want a usage error")
	}
	if classify(err) != exitUsage {
		t.Errorf("classify = %d, want %d", classify(err), exitUsage)
	}
	// The message has to name the alternatives: the user has no other index.
	for _, name := range topicNames() {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("error %q does not list topic %q", err, name)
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
		{"topic", []string{"help", "parallel"}, "REMOTE PARALLELISM"},
		{"config topic", []string{"help", "config"}, "CONFIGURATION REFERENCE"},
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

	for _, sub := range subcommands {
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

// The ignore topic tells users which rules they cannot override, so it must stay
// in step with the list internal/sync actually applies. This is the same drift
// guard as TestHelpMentionsEveryFlag, aimed at the other end of the contract.
func TestIgnoreTopicListsEveryMandatoryExclude(t *testing.T) {
	t.Parallel()

	topic, ok := lookupTopic("ignore")
	if !ok {
		t.Fatal("the ignore topic is missing")
	}
	for _, pattern := range sync.MandatoryExcludes() {
		if !strings.Contains(topic.body, pattern) {
			t.Errorf("the ignore topic does not mention the mandatory exclusion %q", pattern)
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

// setup is the one command with a host requirement beyond POSIX, so the overview
// must say which distributions it can converge.
func TestOverviewNamesSupportedProvisioningFamilies(t *testing.T) {
	t.Parallel()

	help := overviewHelp()
	for _, want := range []string{"Fedora", "Debian", "Ubuntu", "POSIX"} {
		if !strings.Contains(help, want) {
			t.Errorf("the overview does not mention %q as a provisioning host family", want)
		}
	}
}
