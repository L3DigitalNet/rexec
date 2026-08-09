package main

import (
	"errors"
	"log/slog"
	"reflect"
	"slices"
	"testing"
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
