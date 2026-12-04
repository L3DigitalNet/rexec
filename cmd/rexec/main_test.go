package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
)

func TestRunRejectsUnusableCommandLines(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"no arguments", nil},
		{"missing separator", []string{"make"}},
		{"unknown subcommand", []string{"deploy"}},
		{"removed local flag", []string{"--local", "--", "make"}},
		{"removed remote-only flag", []string{"--remote-only", "--", "make"}},
		{"removed config scope", []string{"config", "init", "--repo"}},
		{"zero jobs", []string{"--jobs", "0", "--", "make"}},
		{"empty shell expression", []string{"--shell", "   "}},
		{"malformed env", []string{"--env", "NOT-A-NAME=1", "--", "make"}},
		{"traversing pull", []string{"--pull", "../escape", "--", "make"}},
		{"positional after subcommand", []string{"doctor", "extra"}},
		{"run option on subcommand", []string{"--jobs", "2", "doctor"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newInproc(t)

			if code := run(tc.args); code != exitUsage {
				t.Errorf("run(%q) = %d, want %d", tc.args, code, exitUsage)
			}
			_, stderr := p.output()
			if !strings.Contains(stderr, "usage:") {
				t.Errorf("stderr = %q, want the usage text", stderr)
			}
			if got := p.sshCommands(t); got != "" {
				t.Errorf("a rejected command line reached the transport: %q", got)
			}
		})
	}
}

func TestRunVersionPrintsVersionOnly(t *testing.T) {
	p := newInproc(t)

	if code := run([]string{"--version"}); code != 0 {
		t.Fatalf("run(--version) = %d, want 0", code)
	}
	stdout, _ := p.output()
	if !strings.HasPrefix(stdout, "rexec ") {
		t.Errorf("stdout = %q, want it to start with %q", stdout, "rexec ")
	}
}

// A dispatch error must be printed and mapped onto an exit status even when the
// command itself reported none, which is what run's classify fallback does.
func TestRunReportsDispatchFailure(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "")
	t.Setenv("REXEC_TEST_SSH_FAIL", "1")

	if code := run([]string{"-v", "sync"}); code != statusWorkerUnavailable {
		t.Errorf("run(sync) = %d, want %d (worker unavailable)", code, statusWorkerUnavailable)
	}
	_, stderr := p.output()
	if !strings.Contains(stderr, "rexec: ") {
		t.Errorf("stderr = %q, want a diagnostic", stderr)
	}
	// -v raises the log level to info, so the workspace record must appear.
	if !strings.Contains(stderr, "workspace") {
		t.Errorf("stderr = %q, want the -v workspace diagnostic", stderr)
	}
}

// The parser rejects unknown subcommands, so dispatch's default branch is a
// routing guard rather than a reachable command line; it is exercised directly.
func TestDispatchRejectsUnknownSubcommand(t *testing.T) {
	code, err := dispatch(context.Background(), targetInvocation{sub: "deploy"})
	if code != exitUsage {
		t.Errorf("code = %d, want %d", code, exitUsage)
	}
	if _, ok := errors.AsType[*usageError](err); !ok {
		t.Errorf("err = %v, want a usageError", err)
	}
}

// FR-015: a direct Git invocation is warned about and still runs, because a
// context-free `git --version` is legitimate. The detection is deliberately
// limited to the argv's own executable name.
func TestDirectGitCommandsAreWarnedAboutButNotBlocked(t *testing.T) {
	for _, tc := range []struct {
		name     string
		inv      targetInvocation
		wantWarn bool
	}{
		{name: "direct git", inv: targetInvocation{argv: []string{"git", "--version"}}, wantWarn: true},
		{name: "absolute git", inv: targetInvocation{argv: []string{"/usr/bin/git", "log"}}, wantWarn: true},
		{name: "other command", inv: targetInvocation{argv: []string{"make", "test"}}},
		{
			name: "shell expression is never parsed",
			inv:  targetInvocation{opts: targetOptions{shell: "git log", shellSet: true}},
		},
		{name: "indirect invocation is not guessed at", inv: targetInvocation{argv: []string{"make", "git"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			warnDirectGit(&out, tc.inv, nil)
			if warned := strings.Contains(out.String(), "no Git metadata"); warned != tc.wantWarn {
				t.Errorf("warning = %q, want warned = %v", out.String(), tc.wantWarn)
			}
		})
	}
}

// FR-029 narrows FR-015: with the opt-in on, the direct-Git warning must state
// the replacement-versus-in-place distinction, the blast radius (this
// repository's workspaces, never another repository or the local checkout),
// the repaired and unrepaired attributes, and the per-client recovery —
// never offering removal of the context reference as a repair, or
// `clean --all` alone as the metadata-drift remedy (D-010).
func TestDirectGitWarningWithContextStatesTheNarrowedBoundary(t *testing.T) {
	var out bytes.Buffer
	warnDirectGit(&out, targetInvocation{argv: []string{"git", "log"}}, func() bool { return true })
	got := out.String()
	for _, want := range []string{
		"a write that replaces a file",
		"in-place modification of a shared object",
		"never another repository, never your local checkout",
		"repaired, per workspace, by re-materializing that workspace with a current client",
		"rexec clean --all for a released pre-v0.6.0 client",
		"a modification-time-only or ownership-only difference, which no materialization repairs",
		"rexec reclaim",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("warning = %q, want it to state %q", got, want)
		}
	}
}

// The warning accompanies the command rather than replacing it: the requested
// Git command still reaches the worker and returns its own status.
func TestDirectGitCommandStillRuns(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "")
	installFakeWorker(t)

	if code := run([]string{"--", "git", "--version"}); code != 0 {
		t.Fatalf("exit status = %d, want git's own 0", code)
	}
	_, stderr := p.output()
	if !strings.Contains(stderr, "no Git metadata") {
		t.Errorf("stderr = %q, want the Git limitation warning", stderr)
	}
	if !strings.Contains(p.sshCommands(t), "git") {
		t.Errorf("ssh log = %q, want the Git command to have run remotely", p.sshCommands(t))
	}
}

func TestNewLogHandlerDropsTimestamps(t *testing.T) {
	dir := t.TempDir()
	f := createTemp(t, dir+"/log")

	logger := slog.New(newLogHandler(f, slog.LevelInfo))
	logger.Info("hello", "key", "value")
	logger.Debug("invisible")
	if err := f.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	got := readLog(t, f.Name())
	if strings.Contains(got, "time=") {
		t.Errorf("log = %q, want no time attribute", got)
	}
	if !strings.Contains(got, "key=value") {
		t.Errorf("log = %q, want the logged attribute", got)
	}
	if strings.Contains(got, "invisible") {
		t.Errorf("log = %q, want debug records filtered out at info level", got)
	}
}

func TestNewLogHandlerKeepsGroupedAttributes(t *testing.T) {
	var buf bytes.Buffer
	dir := t.TempDir()
	f := createTemp(t, dir+"/log")

	slog.New(newLogHandler(f, slog.LevelDebug)).WithGroup("g").Debug("m", "time", "kept")
	if err := f.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	buf.WriteString(readLog(t, f.Name()))

	// The ReplaceAttr hook drops only the record's own timestamp; an attribute
	// named "time" inside a group is the caller's data and must survive.
	if !strings.Contains(buf.String(), "g.time=kept") {
		t.Errorf("log = %q, want the grouped attribute preserved", buf.String())
	}
}
