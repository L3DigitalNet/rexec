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
		{"mutually exclusive modes", []string{"--remote-only", "--local", "--", "make"}},
		{"zero jobs", []string{"--jobs", "0", "--", "make"}},
		{"empty shell expression", []string{"--shell", "   "}},
		{"malformed env", []string{"--env", "NOT-A-NAME=1", "--", "make"}},
		{"traversing pull", []string{"--pull", "../escape", "--", "make"}},
		{"positional after subcommand", []string{"doctor", "extra"}},
		{"run option on subcommand", []string{"--local", "doctor"}},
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
	t.Setenv("REXEC_TEST_SSH_FAIL", "1")

	if code := run([]string{"-v", "sync"}); code != 20 {
		t.Errorf("run(sync) = %d, want 20 (ExitRemoteUnavailable)", code)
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
	code, err := dispatch(context.Background(), invocation{sub: "deploy"})
	if code != exitUsage {
		t.Errorf("code = %d, want %d", code, exitUsage)
	}
	var ue *usageError
	if !errors.As(err, &ue) {
		t.Errorf("err = %v, want a usageError", err)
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
