// Command rexec runs a local repository's commands on a remote development
// worker, keeping the local checkout authoritative.
//
// An invocation discovers the Git repository containing the working directory,
// validates its one schema-1 root configuration, validates the worker baseline,
// converges the complete declared tool environment, mirrors the saved worktree,
// and executes the requested command from the worker directory corresponding to
// the caller's own, streaming its output and propagating its exit status.
//
// There is no local execution path and no fallback. When anything before the
// command start fails, the invocation fails with a classified status and the
// requested command provably never ran anywhere; once it may have started, no
// retry is ever attempted, because the worker may already have had side effects
// (SPEC-IUFN FR-006, NFR-002).
//
// This package is wiring plus the management surface: run-lifecycle policy lives
// in run.go and internal/, and configuration, transport, synchronization and the
// worker protocol are exercised in their own packages. The pieces that must stay
// testable without a network — command-line interpretation, outcome
// classification and remote path assembly — are pure functions in cli.go and
// policy.go.
package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
)

// version is overridden at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	os.Exit(run(os.Args[1:]))
}

// run is main's testable body: it returns the process exit status instead of
// calling os.Exit.
func run(args []string) int {
	inv, err := parseTarget(args)
	if err != nil {
		fmt.Fprintf(os.Stderr, "rexec: %v\n", err)
		fmt.Fprint(os.Stderr, usageText)
		return exitUsage
	}
	// Help is a request, not an error: it goes to stdout and exits 0, so that
	// `rexec --help | less` works and a script can tell it from a usage mistake.
	if inv.opts.help {
		printHelpFor(os.Stdout, inv)
		return 0
	}
	if inv.opts.version {
		fmt.Println("rexec " + version)
		return 0
	}

	slog.SetDefault(slog.New(newLogHandler(os.Stderr, inv.opts.logLevel())))

	// SIGINT and SIGTERM cancel the context, which terminates the ssh and rsync
	// children and unwinds through the deferred lock release.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	code, err := dispatch(ctx, inv)
	if err != nil {
		fmt.Fprintf(os.Stderr, "rexec: %v\n", err)
		if code == 0 {
			code = classify(err)
		}
	}
	return code
}

// dispatch routes a parsed invocation to its command. Every command returns the
// process exit status plus an optional diagnostic; a non-zero status with a nil
// error is a reported result (a failing remote command, doctor's "not ready",
// `setup --check` drift) rather than a rexec failure.
func dispatch(ctx context.Context, inv targetInvocation) (int, error) {
	if inv.isRun() {
		warnDirectGit(os.Stderr, inv)
		return cmdRunTarget(ctx, inv)
	}
	switch inv.sub {
	case "setup":
		return cmdSetupTarget(ctx, inv)
	case "doctor":
		return cmdDoctorTarget(ctx, inv)
	case "sync":
		return cmdSyncTarget(ctx, inv)
	case "path":
		return cmdPathTarget(ctx, inv)
	case "clean":
		return cmdCleanTarget(ctx, inv)
	case "config":
		return cmdConfigTarget(ctx, inv)
	case "help":
		printHelpFor(os.Stdout, inv)
		return 0, nil
	default:
		// parseTarget rejects unknown subcommands; reaching here is a routing
		// defect.
		return exitUsage, usagef("unknown subcommand %q", inv.sub)
	}
}

// warnDirectGit names the Git limitation before a direct Git command runs.
//
// The mirror carries the saved working tree and no `.git` directory, so a Git
// command that needs history, branches or the index fails on the worker in a way
// that looks like a broken repository rather than an absent one (FR-015).
//
// The check is deliberately shallow: only the executable name of an argv
// invocation is inspected. A shell expression is never parsed and an indirect
// invocation is never guessed at, because a warning that claimed to detect those
// would be false. The command is not blocked either — a context-free
// `git --version` is legitimate and runs (EC-005).
func warnDirectGit(w io.Writer, inv targetInvocation) {
	if inv.opts.shellSet || len(inv.argv) == 0 {
		return
	}
	if commandBase(inv.argv[0]) != "git" {
		return
	}
	// A failed warning must not change what the invocation does: the command is
	// permitted either way, and a diagnostic that could not be printed is not a
	// reason to refuse it.
	_, _ = fmt.Fprintln(w, "rexec: the worker mirror carries no Git metadata, so history, branch and index "+
		"operations fail there; run Git locally instead")
}

// printHelpFor renders the help an invocation asked for: one topic, one
// subcommand's own page, or the overview.
func printHelpFor(w io.Writer, inv targetInvocation) {
	if inv.sub == "help" || inv.sub == "" {
		if topic, ok := lookupTopic(inv.topic); ok {
			printTopic(w, topic)
			return
		}
		printHelp(w)
		return
	}
	printSubcommandHelp(w, inv.sub)
}

// newLogHandler builds the diagnostic handler. Diagnostics go to stderr and are
// silent below warn by default, so the executed command's own streams stay
// clean. Timestamps are dropped: rexec's log is a running commentary on one
// foreground invocation, not an archived event stream.
func newLogHandler(w *os.File, level slog.Level) slog.Handler {
	return slog.NewTextHandler(w, &slog.HandlerOptions{
		Level: level,
		ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
			if len(groups) == 0 && a.Key == slog.TimeKey {
				return slog.Attr{}
			}
			return a
		},
	})
}
