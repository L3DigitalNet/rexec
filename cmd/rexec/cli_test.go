package main

import (
	"errors"
	"flag"
	"log/slog"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/L3DigitalNet/remote-execution/internal/config"
)

func TestParseRunForms(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		args []string
		want invocation
	}{
		{
			name: "argv after separator",
			args: []string{"--", "uv", "run", "pytest"},
			want: invocation{argv: []string{"uv", "run", "pytest"}},
		},
		{
			name: "command options are not rexec options",
			args: []string{"--", "make", "-j4", "--jobs=2"},
			want: invocation{argv: []string{"make", "-j4", "--jobs=2"}},
		},
		{
			name: "policy flag before separator",
			args: []string{"--local", "--", "sh", "-c", "exit 37"},
			want: invocation{
				argv: []string{"sh", "-c", "exit 37"},
				opts: options{local: true},
			},
		},
		{
			name: "shell mode carries the command",
			args: []string{"--shell", "cmd1 && cmd2"},
			want: invocation{opts: options{shell: "cmd1 && cmd2", shellSet: true}},
		},
		{
			name: "repeatable flags accumulate in order",
			args: []string{"--env", "A=1", "--env", "B=2", "--pull", "dist/", "--pull", "reports/cov.xml", "--", "uv", "build"},
			want: invocation{
				argv: []string{"uv", "build"},
				opts: options{
					env:  []string{"A=1", "B=2"},
					pull: []string{"dist/", "reports/cov.xml"},
				},
			},
		},
		{
			name: "jobs and verbosity",
			args: []string{"--jobs", "12", "-vv", "--no-auto-parallel", "--no-wait", "--", "make"},
			want: invocation{
				argv: []string{"make"},
				opts: options{
					jobs: 12, jobsSet: true,
					noAutoParallel: true, noWait: true, veryVerbose: true,
				},
			},
		},
		{
			name: "empty env value is allowed",
			args: []string{"--env", "EMPTY=", "--", "true"},
			want: invocation{argv: []string{"true"}, opts: options{env: []string{"EMPTY="}}},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := parse(tc.args)
			if err != nil {
				t.Fatalf("parse(%q) returned error: %v", tc.args, err)
			}
			if got.sub != tc.want.sub {
				t.Errorf("sub = %q, want %q", got.sub, tc.want.sub)
			}
			if !slices.Equal(got.argv, tc.want.argv) {
				t.Errorf("argv = %q, want %q", got.argv, tc.want.argv)
			}
			if !optionsEqual(got.opts, tc.want.opts) {
				t.Errorf("opts = %+v, want %+v", got.opts, tc.want.opts)
			}
		})
	}
}

// optionsEqual compares options including its slice fields, which make the
// struct non-comparable with ==.
func optionsEqual(a, b options) bool {
	return reflect.DeepEqual(a, b)
}

func TestParseSubcommands(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		args []string
		sub  string
		opts options
	}{
		{name: "doctor", args: []string{"doctor"}, sub: "doctor"},
		{name: "doctor verbose", args: []string{"doctor", "-v"}, sub: "doctor", opts: options{verbose: true}},
		{name: "sync no-wait", args: []string{"sync", "--no-wait"}, sub: "sync", opts: options{noWait: true}},
		{name: "path", args: []string{"path"}, sub: "path"},
		{name: "clean default", args: []string{"clean"}, sub: "clean"},
		{name: "clean cache", args: []string{"clean", "--cache"}, sub: "clean", opts: options{cleanCache: true}},
		{name: "clean all", args: []string{"clean", "--all"}, sub: "clean", opts: options{cleanAll: true}},
		{name: "setup check", args: []string{"setup", "--check"}, sub: "setup", opts: options{setupCheck: true}},
		{name: "setup upgrade", args: []string{"setup", "--upgrade"}, sub: "setup", opts: options{setupUpgrade: true}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := parse(tc.args)
			if err != nil {
				t.Fatalf("parse(%q) returned error: %v", tc.args, err)
			}
			if got.sub != tc.sub {
				t.Fatalf("sub = %q, want %q", got.sub, tc.sub)
			}
			if got.isRun() {
				t.Error("isRun() = true for a subcommand invocation")
			}
			if !optionsEqual(got.opts, tc.opts) {
				t.Errorf("opts = %+v, want %+v", got.opts, tc.opts)
			}
		})
	}
}

func TestParseRejectsAmbiguity(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		args []string
	}{
		{"no arguments", nil},
		{"missing separator", []string{"make"}},
		{"separator without command", []string{"--"}},
		{"remote-only with local", []string{"--remote-only", "--local", "--", "make"}},
		{"shell with separator", []string{"--shell", "a && b", "--", "make"}},
		{"shell with subcommand", []string{"--shell", "a && b", "doctor"}},
		{"empty shell expression", []string{"--shell", "  "}},
		{"run option with subcommand", []string{"--local", "doctor"}},
		{"no-wait with setup", []string{"--no-wait", "setup"}},
		{"no-wait with doctor", []string{"--no-wait", "doctor"}},
		{"no-wait with path", []string{"--no-wait", "path"}},
		{"no-wait with config", []string{"--no-wait", "config", "init"}},
		{"no-wait with help", []string{"--no-wait", "help"}},
		{"jobs below one", []string{"--jobs", "0", "--", "make"}},
		{"negative jobs", []string{"--jobs", "-3", "--", "make"}},
		{"env without value", []string{"--env", "NOVALUE", "--", "make"}},
		{"env with invalid name", []string{"--env", "1BAD=x", "--", "make"}},
		{"env with dashed name", []string{"--env", "A-B=x", "--", "make"}},
		{"pull escaping the workspace", []string{"--pull", "../outside", "--", "make"}},
		{"pull absolute", []string{"--pull", "/etc/passwd", "--", "make"}},
		{"pull git metadata", []string{"--pull", ".git", "--", "make"}},
		{"pull inside git metadata", []string{"--pull", ".git/HEAD", "--", "make"}},
		{"unknown subcommand", []string{"deploy"}},
		{"unknown flag", []string{"--wat", "--", "make"}},
		{"setup check and upgrade", []string{"setup", "--check", "--upgrade"}},
		{"clean cache and all", []string{"clean", "--cache", "--all"}},
		{"subcommand with positional", []string{"doctor", "extra"}},
		{"unknown subcommand flag", []string{"doctor", "--check"}},
		{"version with command", []string{"--version", "--", "make"}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			inv, err := parse(tc.args)
			if err == nil {
				t.Fatalf("parse(%q) = %+v, want a usage error", tc.args, inv)
			}
			var ue *usageError
			if !errors.As(err, &ue) {
				t.Fatalf("parse(%q) error %v is not a *usageError", tc.args, err)
			}
			if classify(err) != exitUsage {
				t.Errorf("classify(%v) = %d, want %d", err, classify(err), exitUsage)
			}
		})
	}
}

func TestParseVersion(t *testing.T) {
	t.Parallel()

	inv, err := parse([]string{"--version"})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if !inv.opts.version {
		t.Error("version flag was not recorded")
	}
}

func TestLogLevel(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		opts options
		want slog.Level
	}{
		{"default is quiet", options{}, slog.LevelWarn},
		{"-v is info", options{verbose: true}, slog.LevelInfo},
		{"-vv is debug", options{veryVerbose: true}, slog.LevelDebug},
		{"-vv wins over -v", options{verbose: true, veryVerbose: true}, slog.LevelDebug},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tc.opts.logLevel(); got != tc.want {
				t.Errorf("logLevel() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestEnvMap(t *testing.T) {
	t.Parallel()

	got := envMap([]string{"A=1", "B=x=y", "A=2", "EMPTY="})
	want := map[string]string{"A": "2", "B": "x=y", "EMPTY": ""}
	if len(got) != len(want) {
		t.Fatalf("envMap() = %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("envMap()[%q] = %q, want %q", k, got[k], v)
		}
	}
	if envMap(nil) != nil {
		t.Error("envMap(nil) should be nil so no empty environment is sent remotely")
	}
}

func TestAutoParallel(t *testing.T) {
	t.Parallel()

	if !(options{}).autoParallel(true) {
		t.Error("configuration default should enable auto-parallelism")
	}
	if (options{noAutoParallel: true}).autoParallel(true) {
		t.Error("--no-auto-parallel must disable argv rewriting")
	}
	if (options{}).autoParallel(false) {
		t.Error("auto_parallel = false in configuration must disable argv rewriting")
	}
}

// TestParseSubcommandKeepsGlobalFlags guards against the flag package's
// re-registration behaviour: `flag.BoolVar` writes its default as it registers,
// so a subcommand flag set that re-declares -v/-vv/--no-wait must not discard
// what the top-level set already parsed.
func TestParseSubcommandKeepsGlobalFlags(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		args []string
		want options
	}{
		{"verbose before subcommand", []string{"-v", "doctor"}, options{verbose: true}},
		{"very verbose before subcommand", []string{"-vv", "path"}, options{veryVerbose: true}},
		{"no-wait before subcommand", []string{"--no-wait", "sync"}, options{noWait: true}},
		{"no-wait before clean", []string{"--no-wait", "clean", "--cache"}, options{noWait: true, cleanCache: true}},
		{"verbose after subcommand", []string{"clean", "--all", "-v"}, options{verbose: true, cleanAll: true}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := parse(tc.args)
			if err != nil {
				t.Fatalf("parse(%q): %v", tc.args, err)
			}
			if !optionsEqual(got.opts, tc.want) {
				t.Errorf("opts = %+v, want %+v", got.opts, tc.want)
			}
		})
	}
}

// TestTargetParserAcceptsTheRunSurface pins the run-mode inventory of IR-001.
func TestTargetParserAcceptsTheRunSurface(t *testing.T) {
	t.Parallel()

	inv, err := parseTarget([]string{
		"-v", "--jobs", "4", "--no-auto-parallel",
		"--env", "A=1", "--env", "B=2",
		"--pull", "dist/report.xml", "--pull", "coverage",
		"--no-wait", "--", "make", "-C", "sub", "test",
	})
	if err != nil {
		t.Fatalf("parseTarget: %v", err)
	}
	if !inv.isRun() {
		t.Fatalf("invocation is not a run: sub=%q", inv.sub)
	}
	if got, want := strings.Join(inv.argv, " "), "make -C sub test"; got != want {
		t.Errorf("argv = %q, want %q", got, want)
	}
	if !inv.opts.jobsSet || inv.opts.jobs != 4 || !inv.opts.noAutoParallel || !inv.opts.noWait || !inv.opts.verbose {
		t.Errorf("options = %+v, want the declared run options", inv.opts)
	}
	if len(inv.opts.env) != 2 || len(inv.opts.pull) != 2 {
		t.Errorf("repeatable options = env %v pull %v, want both repeated twice", inv.opts.env, inv.opts.pull)
	}

	shellInv, err := parseTarget([]string{"--shell", "make test | tee log"})
	if err != nil {
		t.Fatalf("parseTarget --shell: %v", err)
	}
	if !shellInv.opts.shellSet || shellInv.opts.shell != "make test | tee log" {
		t.Errorf("shell invocation = %+v, want the expression preserved verbatim", shellInv.opts)
	}

	versionInv, err := parseTarget([]string{"--version"})
	if err != nil {
		t.Fatalf("parseTarget --version: %v", err)
	}
	if !versionInv.opts.version {
		t.Error("--version did not set the version option")
	}
}

// TestTargetParserSubcommandInventory pins every retained subcommand and its
// mode-specific options, including the `config show` operation v0.1 lacked.
func TestTargetParserSubcommandInventory(t *testing.T) {
	t.Parallel()

	cases := []struct {
		args       []string
		wantSub    string
		wantAction string
		check      func(t *testing.T, inv targetInvocation)
	}{
		{args: []string{"setup"}, wantSub: "setup"},
		{args: []string{"setup", "--check"}, wantSub: "setup", check: func(t *testing.T, inv targetInvocation) {
			if !inv.opts.setupCheck {
				t.Error("setup --check did not set setupCheck")
			}
		}},
		{args: []string{"setup", "--upgrade"}, wantSub: "setup", check: func(t *testing.T, inv targetInvocation) {
			if !inv.opts.setupUpgrade {
				t.Error("setup --upgrade did not set setupUpgrade")
			}
		}},
		{args: []string{"doctor"}, wantSub: "doctor"},
		{args: []string{"sync", "--no-wait"}, wantSub: "sync", check: func(t *testing.T, inv targetInvocation) {
			if !inv.opts.noWait {
				t.Error("sync --no-wait did not set noWait")
			}
		}},
		{args: []string{"path"}, wantSub: "path"},
		{args: []string{"clean", "--cache"}, wantSub: "clean"},
		{args: []string{"clean", "--all", "--no-wait"}, wantSub: "clean"},
		{args: []string{"config", "init"}, wantSub: "config", wantAction: "init"},
		{args: []string{"config", "init", "--force"}, wantSub: "config", wantAction: "init", check: func(t *testing.T, inv targetInvocation) {
			if !inv.opts.configForce {
				t.Error("config init --force did not set configForce")
			}
		}},
		{args: []string{"config", "show"}, wantSub: "config", wantAction: "show"},
		{args: []string{"help"}, wantSub: "help"},
		{args: []string{"version"}, wantSub: "version"},
		{args: []string{"status"}, wantSub: "status"},
		{args: []string{"routing"}, wantSub: "routing"},
		{args: []string{"history"}, wantSub: "history", check: func(t *testing.T, inv targetInvocation) {
			if inv.opts.historyLast != 20 {
				t.Errorf("history default --last = %d, want 20", inv.opts.historyLast)
			}
			if inv.opts.historyJSON {
				t.Error("history default --json = true, want false")
			}
		}},
		{args: []string{"history", "--last", "3", "--json"}, wantSub: "history", check: func(t *testing.T, inv targetInvocation) {
			if inv.opts.historyLast != 3 {
				t.Errorf("history --last 3 = %d, want 3", inv.opts.historyLast)
			}
			if !inv.opts.historyJSON {
				t.Error("history --json did not set historyJSON")
			}
		}},
	}

	for _, tc := range cases {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			t.Parallel()
			inv, err := parseTarget(tc.args)
			if err != nil {
				t.Fatalf("parseTarget(%v): %v", tc.args, err)
			}
			if inv.sub != tc.wantSub {
				t.Errorf("sub = %q, want %q", inv.sub, tc.wantSub)
			}
			if inv.action != tc.wantAction {
				t.Errorf("action = %q, want %q", inv.action, tc.wantAction)
			}
			if tc.check != nil {
				tc.check(t, inv)
			}
		})
	}
}

// TestTargetParserGlobalOptionScope pins that -v/-vv/-h are valid everywhere,
// which is the half of IR-001 a per-subcommand flag set most easily loses.
func TestTargetParserGlobalOptionScope(t *testing.T) {
	t.Parallel()

	for _, sub := range targetSubcommands {
		// `config` is the one subcommand that also requires an action word, so
		// its cases carry the read-only one.
		tail := []string{sub}
		if sub == "config" {
			tail = []string{sub, "show"}
		}
		for _, args := range [][]string{
			append([]string{"-v"}, tail...),
			append(append([]string{}, tail...), "-v"),
			append([]string{"-vv"}, tail...),
			append(append([]string{}, tail...), "-vv"),
		} {
			inv, err := parseTarget(args)
			if err != nil {
				t.Fatalf("parseTarget(%v): %v", args, err)
			}
			if !inv.opts.verbose && !inv.opts.veryVerbose {
				t.Errorf("parseTarget(%v) recorded no verbosity: %+v", args, inv.opts)
			}
		}
		inv, err := parseTarget(append(append([]string{}, tail...), "--help"))
		if err != nil {
			t.Fatalf("parseTarget(%v --help): %v", sub, err)
		}
		if !inv.opts.help {
			t.Errorf("parseTarget(%q --help) did not request help", sub)
		}
	}

	inv, err := parseTarget([]string{"-vv", "--", "true"})
	if err != nil {
		t.Fatalf("parseTarget run -vv: %v", err)
	}
	if !inv.opts.veryVerbose {
		t.Error("run mode did not accept the global -vv option")
	}
}

// TestTargetParserRejectsRemovedSurface is the hard-cut guard: each removed
// option must fail with guidance rather than be silently ignored or accepted.
func TestTargetParserRejectsRemovedSurface(t *testing.T) {
	t.Parallel()

	cases := []struct {
		args        []string
		wantMessage string
	}{
		{args: []string{"--local", "--", "true"}, wantMessage: "local"},
		{args: []string{"--remote-only", "--", "true"}, wantMessage: "remote-only"},
		{args: []string{"--no-fallback", "--", "true"}, wantMessage: "fallback"},
		{args: []string{"--fallback-to-local", "--", "true"}, wantMessage: "fallback"},
		{args: []string{"config", "init", "--repo"}, wantMessage: "root .rexec.toml"},
		{args: []string{"config", "init", "--user"}, wantMessage: "user-level"},
		{args: []string{"--local", "doctor"}, wantMessage: "local"},
	}

	for _, tc := range cases {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			t.Parallel()
			_, err := parseTarget(tc.args)
			if err == nil {
				t.Fatalf("parseTarget(%v) succeeded; the option is removed", tc.args)
			}
			var ue *usageError
			if !errors.As(err, &ue) {
				t.Errorf("error %v is not a *usageError", err)
			}
			if !strings.Contains(err.Error(), tc.wantMessage) {
				t.Errorf("error %q does not explain the removal (want %q)", err.Error(), tc.wantMessage)
			}
		})
	}
}

// TestTargetParserRejectsOutOfScopeOptions pins that a mode-specific option
// outside its named mode fails instead of being ignored.
func TestTargetParserRejectsOutOfScopeOptions(t *testing.T) {
	t.Parallel()

	cases := [][]string{
		{"--jobs", "2", "doctor"},
		{"doctor", "--jobs", "2"},
		{"--pull", "dist", "doctor"},
		{"--env", "A=1", "path"},
		{"--no-wait", "doctor"},
		{"--check", "--", "true"},
		{"--cache", "--", "true"},
		{"sync", "--cache"},
		{"clean", "--check"},
		{"path", "--force"},
		{"--shell", "true", "doctor"},
		{"--no-auto-parallel", "path"},
	}

	for _, args := range cases {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			t.Parallel()
			if _, err := parseTarget(args); err == nil {
				t.Fatalf("parseTarget(%v) succeeded; the option is out of scope", args)
			}
		})
	}
}

// TestTargetParserRejectsAmbiguousRunRequests keeps the argv/shell boundary and
// the value rules the flag package cannot express.
func TestTargetParserRejectsAmbiguousRunRequests(t *testing.T) {
	t.Parallel()

	cases := [][]string{
		{},
		{"--"},
		{"--shell", "make", "--", "make"},
		{"--shell", "   "},
		{"--jobs", "0", "--", "true"},
		{"--jobs", "-1", "--", "true"},
		{"--env", "NOTANASSIGNMENT", "--", "true"},
		{"--env", "BAD NAME=1", "--", "true"},
		{"--pull", "../escape", "--", "true"},
		{"--pull", "/etc/passwd", "--", "true"},
		{"--pull", ".git", "--", "true"},
		{"--pull", ".git/HEAD", "--", "true"},
		{"setup", "--check", "--upgrade"},
		{"clean", "--cache", "--all"},
		{"config"},
		{"config", "reload"},
		{"help", "nonexistent-topic"},
		{"nonsense"},
		{"doctor", "extra"},
	}

	for _, args := range cases {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			t.Parallel()
			if _, err := parseTarget(args); err == nil {
				t.Fatalf("parseTarget(%v) succeeded; want a usage rejection", args)
			}
		})
	}
}

// TestTargetFlagsAreNotSilentlyAccepted proves the target flag sets register no
// removed option, so an accidental re-addition fails here rather than in help.
func TestTargetFlagsAreNotSilentlyAccepted(t *testing.T) {
	t.Parallel()

	var o targetOptions
	sets := []*flag.FlagSet{newTargetGlobalFlagSet(&o)}
	for _, sub := range targetSubcommands {
		fs, ok := newTargetSubcommandFlagSet(sub, &o)
		if !ok {
			t.Fatalf("newTargetSubcommandFlagSet(%q) reported an unknown subcommand", sub)
		}
		sets = append(sets, fs)
	}
	for _, fs := range sets {
		fs.VisitAll(func(f *flag.Flag) {
			if _, removed := removedFlags[f.Name]; removed {
				t.Errorf("flag set %q registers removed flag -%s", fs.Name(), f.Name)
			}
		})
	}
}

// TestOutcomeTaxonomy pins every rexec status/reason pair and the pass-through
// rule for the statuses a completed command can share with them (OQ-002).
func TestOutcomeTaxonomy(t *testing.T) {
	t.Parallel()

	want := map[outcomeReason]int{
		reasonUsage:                      statusUsage,
		reasonCheckDrift:                 statusCheckDrift,
		reasonWorkerUnavailable:          statusWorkerUnavailable,
		reasonClientConfig:               statusClientOrCancelled,
		reasonPreCommandCancelled:        statusClientOrCancelled,
		reasonSyncFailure:                statusSyncFailure,
		reasonCompletionUnknown:          statusCompletionUnknown,
		reasonCompletionUnknownCancelled: statusCompletionUnknown,
		reasonPullFailure:                statusPullOnly,
		reasonPullCancelled:              statusPullOnly,
		reasonSetupUnsatisfied:           statusSetupUnsatisfied,
	}
	for reason, wantStatus := range want {
		got, ok := statusForReason(reason)
		if !ok {
			t.Errorf("statusForReason(%q) reported no fixed status", reason)
			continue
		}
		if got != wantStatus {
			t.Errorf("statusForReason(%q) = %d, want %d", reason, got, wantStatus)
		}
	}

	if _, ok := statusForReason(reasonCommandExit); ok {
		t.Error("statusForReason(command_exit) claimed a fixed status; the command owns it")
	}

	// Numeric values rexec also uses for its own failures must survive as the
	// command's own result, disambiguated only by the reason.
	for _, status := range []int{0, 1, 2, 3, 20, 21, 22, 23, 24, 25, 127, 137} {
		gotStatus, gotReason := commandOutcome(status)
		if gotStatus != status {
			t.Errorf("commandOutcome(%d) status = %d, want it unchanged", status, gotStatus)
		}
		if gotReason != reasonCommandExit {
			t.Errorf("commandOutcome(%d) reason = %q, want %q", status, gotReason, reasonCommandExit)
		}
	}
}

// TestTargetEffectiveJobsPrecedence pins FR-018: flag over configuration over
// detection, with probe failure degrading the optimization rather than the run.
func TestTargetEffectiveJobsPrecedence(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name       string
		opts       targetOptions
		cfg        config.ExecutionPolicy
		detected   int
		detectedOK bool
		want       jobsDecision
	}{
		{
			name:       "flag outranks configuration and detection",
			opts:       targetOptions{jobs: 3, jobsSet: true},
			cfg:        config.ExecutionPolicy{Jobs: 8, AutoParallel: true},
			detected:   16,
			detectedOK: true,
			want:       jobsDecision{Count: 3, ExportJobs: true, RewriteArgv: true},
		},
		{
			name:       "configuration outranks detection",
			cfg:        config.ExecutionPolicy{Jobs: 8, AutoParallel: true},
			detected:   16,
			detectedOK: true,
			want:       jobsDecision{Count: 8, ExportJobs: true, RewriteArgv: true},
		},
		{
			name:       "detection is the fallback",
			cfg:        config.ExecutionPolicy{AutoParallel: true},
			detected:   16,
			detectedOK: true,
			want:       jobsDecision{Count: 16, ExportJobs: true, RewriteArgv: true},
		},
		{
			name: "failed detection leaves the variable unset and disables rewriting",
			cfg:  config.ExecutionPolicy{AutoParallel: true},
			want: jobsDecision{},
		},
		{
			name:       "failed detection still honors an explicit count",
			opts:       targetOptions{jobs: 2, jobsSet: true},
			cfg:        config.ExecutionPolicy{AutoParallel: true},
			detectedOK: false,
			want:       jobsDecision{Count: 2, ExportJobs: true, RewriteArgv: true},
		},
		{
			name:       "--no-auto-parallel suppresses rewriting but not the variable",
			opts:       targetOptions{noAutoParallel: true},
			cfg:        config.ExecutionPolicy{Jobs: 4, AutoParallel: true},
			detected:   16,
			detectedOK: true,
			want:       jobsDecision{Count: 4, ExportJobs: true, RewriteArgv: false},
		},
		{
			name:       "configured auto_parallel=false suppresses rewriting",
			cfg:        config.ExecutionPolicy{Jobs: 4},
			detected:   16,
			detectedOK: true,
			want:       jobsDecision{Count: 4, ExportJobs: true, RewriteArgv: false},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := targetEffectiveJobs(tc.opts, tc.cfg, tc.detected, tc.detectedOK)
			if got != tc.want {
				t.Errorf("targetEffectiveJobs = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// ---- PV-T5-004: the two FR-031 reason tokens and their status rules ----

// `exclusion_lost` and `pull_refused_exclusion_lost` carry the statuses IR-005
// gives them, and every status they can return is one the published exit-code
// table documents (REQ-013, ERR-012, ERR-013).
//
// The phase and command-status cases are enumerated rather than sampled because
// the whole point of the two reasons is that neither status is fixed: a
// classifier that answered from a constant would pass one case and fail the
// other.
func TestExclusionLostReasonStatusRules(t *testing.T) {
	t.Parallel()

	if reasonExclusionLost != "exclusion_lost" {
		t.Errorf("reasonExclusionLost = %q, want exclusion_lost", reasonExclusionLost)
	}
	if reasonPullRefusedExclusionLost != "pull_refused_exclusion_lost" {
		t.Errorf("reasonPullRefusedExclusionLost = %q, want pull_refused_exclusion_lost", reasonPullRefusedExclusionLost)
	}

	// Neither reason may join the fixed-status table: doing so would make one
	// of the phase or precedence cases below permanently wrong (plan D-003).
	for _, reason := range []outcomeReason{reasonExclusionLost, reasonPullRefusedExclusionLost} {
		if status, ok := statusForReason(reason); ok {
			t.Errorf("statusForReason(%q) = %d, fixed; want no fixed status", reason, status)
		}
	}

	for _, tc := range []struct {
		phase string
		want  int
	}{
		{phase: phaseSync, want: statusSyncFailure},
		{phase: phaseGitContext, want: statusSyncFailure},
		{phase: phaseExecute, want: statusClientOrCancelled},
		{phase: phaseLock, want: statusClientOrCancelled},
		{phase: phaseLayout, want: statusClientOrCancelled},
	} {
		if got := exclusionLostStatus(tc.phase); got != tc.want {
			t.Errorf("exclusionLostStatus(%q) = %d, want %d", tc.phase, got, tc.want)
		}
	}

	// ERR-007's precedence: a failing command status is preserved and a
	// successful one becomes pull-only, including for a command status that
	// collides with a rexec status (EC-003).
	for _, tc := range []struct{ command, want int }{
		{command: 0, want: statusPullOnly},
		{command: 3, want: 3},
		{command: statusPullOnly, want: statusPullOnly},
		{command: 127, want: 127},
	} {
		if got := pullRefusedExclusionLostStatus(tc.command); got != tc.want {
			t.Errorf("pullRefusedExclusionLostStatus(%d) = %d, want %d", tc.command, got, tc.want)
		}
	}

	// Every status either reason can return must be documented, which is the
	// same contract TestExitCodeTableCoversEveryStatus enforces for the fixed
	// reasons.
	table := exitCodeTable()
	for _, status := range []int{statusSyncFailure, statusClientOrCancelled, statusPullOnly} {
		if !strings.Contains(table, strconv.Itoa(status)) {
			t.Errorf("exit code table omits status %d, which the FR-031 holder-loss reasons return", status)
		}
	}
}
