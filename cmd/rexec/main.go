// Command rexec runs a local repository's commands on a remote development
// worker, keeping the local checkout authoritative.
//
// A default invocation discovers the Git repository containing the working
// directory, mirrors it to the remote host, and executes the requested command
// from the remote directory corresponding to the caller's own, streaming its
// output and propagating its exit status. When the host is unavailable before
// the command starts, the command runs locally instead; once it has started, no
// fallback is ever attempted, because the remote side may already have had side
// effects (spec §D5, §18.6).
//
// This package is wiring only: policy lives in internal/ and is exercised there.
// The pieces that must stay testable without a network — command-line
// interpretation, remote path assembly, exit-code classification, and the
// fallback decisions — are pure functions in cli.go and policy.go.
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
	inv, err := parse(args)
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
	// children and unwinds through the deferred lock release (spec §27.13).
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
// error is a reported result (a failing remote command, doctor's "not ready")
// rather than a rexec failure.
func dispatch(ctx context.Context, inv invocation) (int, error) {
	if inv.isRun() {
		return cmdRun(ctx, inv)
	}
	switch inv.sub {
	case "setup":
		return cmdSetup(ctx, inv)
	case "doctor":
		return cmdDoctor(ctx, inv)
	case "sync":
		return cmdSync(ctx, inv)
	case "path":
		return cmdPath(ctx, inv)
	case "clean":
		return cmdClean(ctx, inv)
	case "config":
		return cmdConfigInit(ctx, inv)
	case "help":
		printHelpFor(os.Stdout, inv)
		return 0, nil
	default:
		// parse rejects unknown subcommands; reaching here is a routing defect.
		return exitUsage, usagef("unknown subcommand %q", inv.sub)
	}
}

// printHelpFor renders the help an invocation asked for: one topic, one
// subcommand's own page, or the overview.
func printHelpFor(w io.Writer, inv invocation) {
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
// clean (spec §27.14). Timestamps are dropped: rexec's log is a running
// commentary on one foreground invocation, not an archived event stream.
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
