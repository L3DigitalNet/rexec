package main

import (
	"flag"
	"fmt"
	"io"
	"log/slog"
	"strings"

	"github.com/L3DigitalNet/remote-execution/internal/safety"
)

// usageText is printed after any command-line error and by `rexec help`.
const usageText = `usage:
  rexec [options] -- <command> [args...]
  rexec [options] --shell '<expression>'
  rexec <subcommand> [options]

subcommands:
  setup [--check|--upgrade]   converge the remote host to the declared baseline
  doctor                      run the environment checklist
  sync                        synchronize the workspace without executing
  path                        print the remote workspace path
  clean [--cache|--all]       remove remote workspace state

options:
  --remote-only        require remote execution; never fall back locally
  --local              execute locally; no ssh, sync or locking
  --jobs N             remote job count (N >= 1); overrides CPU detection
  --no-auto-parallel   export REXEC_JOBS but do not rewrite argv
  --env NAME=value     forward one environment entry remotely (repeatable)
  --shell 'expr'       run expr through the remote shell instead of an argv
  --pull path          copy a remote artifact back after execution (repeatable)
  --no-wait            fail immediately when the workspace lock is held
  -v, -vv              info- and debug-level diagnostics on stderr
  --version            print the rexec version
`

// usageError marks a command line that could not be interpreted. It is the one
// error class that prints usage and exits with exitUsage rather than one of the
// reserved runtime codes (spec §27.2: reject ambiguity, never guess).
type usageError struct{ msg string }

func (e *usageError) Error() string { return e.msg }

func usagef(format string, a ...any) error {
	return &usageError{msg: fmt.Sprintf(format, a...)}
}

// stringList collects a repeatable string flag in the order given.
type stringList []string

func (l *stringList) String() string { return strings.Join(*l, ",") }

func (l *stringList) Set(v string) error {
	*l = append(*l, v)
	return nil
}

// options holds every flag rexec accepts, across the top level and the
// subcommands. They share one struct because the verbosity flags are valid
// everywhere and because validation is a single pass over the whole invocation.
type options struct {
	remoteOnly     bool
	local          bool
	jobs           int
	jobsSet        bool
	noAutoParallel bool
	env            []string
	shell          string
	shellSet       bool
	pull           []string
	noWait         bool
	verbose        bool
	veryVerbose    bool
	version        bool

	setupCheck   bool
	setupUpgrade bool
	cleanCache   bool
	cleanAll     bool
}

// logLevel maps -v/-vv onto slog levels. The default is Warn so that an
// ordinary run's diagnostics never compete with the executed command's own
// output (spec §27.14).
func (o options) logLevel() slog.Level {
	switch {
	case o.veryVerbose:
		return slog.LevelDebug
	case o.verbose:
		return slog.LevelInfo
	default:
		return slog.LevelWarn
	}
}

// autoParallel reports whether argv rewriting is permitted for this invocation.
func (o options) autoParallel(cfgAutoParallel bool) bool {
	return cfgAutoParallel && !o.noAutoParallel
}

// invocation is the parsed command line: either a subcommand, or a run request
// carrying an argv (from `--`) or a shell expression.
type invocation struct {
	sub  string
	argv []string
	opts options
}

// isRun reports whether this invocation executes a user command.
func (inv invocation) isRun() bool { return inv.sub == "" }

// subcommands that take no positional arguments, listed for error messages.
var subcommands = []string{"setup", "doctor", "sync", "path", "clean"}

// parse interprets a raw argument list. It performs no I/O, so every ambiguity
// rule below is unit-testable.
//
// The `--` separator is recovered by position rather than by scanning: the Go
// flag package consumes it as a terminator without reporting it, but it always
// leaves the remainder as a suffix of the input, so the element immediately
// before that suffix is the separator when one was used. Scanning for the first
// literal "--" instead would misread it as a separator when it is the value of
// a preceding option.
func parse(args []string) (invocation, error) {
	var inv invocation
	o := &inv.opts

	fs := flag.NewFlagSet("rexec", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	registerCommon(fs, o)
	fs.BoolVar(&o.remoteOnly, "remote-only", false, "require remote execution")
	fs.BoolVar(&o.local, "local", false, "execute locally")
	fs.IntVar(&o.jobs, "jobs", 0, "remote job count")
	fs.BoolVar(&o.noAutoParallel, "no-auto-parallel", false, "do not rewrite argv")
	fs.Var((*stringList)(&o.env), "env", "forward NAME=value remotely")
	fs.StringVar(&o.shell, "shell", "", "remote shell expression")
	fs.Var((*stringList)(&o.pull), "pull", "artifact to copy back")
	fs.BoolVar(&o.noWait, "no-wait", false, "fail when the workspace is busy")
	fs.BoolVar(&o.version, "version", false, "print the rexec version")

	if err := fs.Parse(args); err != nil {
		return invocation{}, usagef("%v", err)
	}

	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	o.jobsSet = set["jobs"]
	o.shellSet = set["shell"]

	rest := fs.Args()
	sepIndex := len(args) - len(rest) - 1
	hasSeparator := sepIndex >= 0 && args[sepIndex] == "--"

	if o.version {
		if hasSeparator || len(rest) > 0 {
			return invocation{}, usagef("--version takes no other arguments")
		}
		return inv, nil
	}

	switch {
	case hasSeparator:
		if len(rest) == 0 {
			return invocation{}, usagef("no command given after `--`")
		}
		inv.argv = rest
	case len(rest) > 0:
		inv.sub = rest[0]
		if err := parseSubcommand(&inv, rest[1:], set); err != nil {
			return invocation{}, err
		}
	case o.shellSet:
		// The shell expression itself is the command; nothing follows it.
	default:
		return invocation{}, usagef("missing `--` before the command (try `rexec -- <command> [args...]`)")
	}

	if err := validate(inv, hasSeparator); err != nil {
		return invocation{}, err
	}
	return inv, nil
}

// registerCommon registers the flags accepted both at the top level and by
// every subcommand.
func registerCommon(fs *flag.FlagSet, o *options) {
	fs.BoolVar(&o.verbose, "v", false, "info-level diagnostics")
	fs.BoolVar(&o.veryVerbose, "vv", false, "debug-level diagnostics")
}

// parseSubcommand parses the arguments that follow a subcommand name, and
// rejects top-level run options that the subcommand does not implement.
//
// globalSet names the flags already consumed by the top-level flag set: the Go
// flag package stops at the first non-flag argument, so `rexec --local doctor`
// parses --local globally and would otherwise be silently ignored.
func parseSubcommand(inv *invocation, args []string, globalSet map[string]bool) error {
	o := &inv.opts

	for name := range globalSet {
		switch name {
		case "v", "vv", "no-wait":
		default:
			return usagef("option --%s is not valid with subcommand %q", name, inv.sub)
		}
	}

	// flag.BoolVar writes the default into its target as it registers, so
	// re-registering the shared flags on the subcommand's set would silently
	// erase what the top-level set already parsed out of `rexec -v doctor`.
	// The pre-subcommand values are therefore folded back in after parsing.
	before := *o

	fs := flag.NewFlagSet("rexec "+inv.sub, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	registerCommon(fs, o)

	switch inv.sub {
	case "setup":
		fs.BoolVar(&o.setupCheck, "check", false, "report drift without changing the host")
		fs.BoolVar(&o.setupUpgrade, "upgrade", false, "upgrade the declared packages")
	case "clean":
		fs.BoolVar(&o.cleanCache, "cache", false, "remove the workspace cache directory")
		fs.BoolVar(&o.cleanAll, "all", false, "remove both worktree and cache")
		fs.BoolVar(&o.noWait, "no-wait", false, "fail when the workspace is busy")
	case "sync":
		fs.BoolVar(&o.noWait, "no-wait", false, "fail when the workspace is busy")
	case "doctor", "path":
	default:
		return usagef("unknown subcommand %q (expected one of: %s)", inv.sub, strings.Join(subcommands, ", "))
	}

	if err := fs.Parse(args); err != nil {
		return usagef("%v", err)
	}
	o.verbose = o.verbose || before.verbose
	o.veryVerbose = o.veryVerbose || before.veryVerbose
	o.noWait = o.noWait || before.noWait
	if fs.NArg() > 0 {
		return usagef("subcommand %q takes no positional arguments (got %q)", inv.sub, fs.Arg(0))
	}
	return nil
}

// validate enforces the mutual exclusions and value constraints that the flag
// package cannot express.
func validate(inv invocation, hasSeparator bool) error {
	o := inv.opts

	if o.remoteOnly && o.local {
		return usagef("--remote-only and --local are mutually exclusive")
	}
	if o.setupCheck && o.setupUpgrade {
		return usagef("--check and --upgrade are mutually exclusive")
	}
	if o.cleanCache && o.cleanAll {
		return usagef("--cache and --all are mutually exclusive")
	}
	if o.shellSet {
		if hasSeparator {
			return usagef("--shell and `-- <command>` are mutually exclusive")
		}
		if inv.sub != "" {
			return usagef("--shell is not valid with subcommand %q", inv.sub)
		}
		if strings.TrimSpace(o.shell) == "" {
			return usagef("--shell requires a non-empty expression")
		}
	}
	if o.jobsSet && o.jobs < 1 {
		return usagef("--jobs must be at least 1 (got %d)", o.jobs)
	}
	for _, e := range o.env {
		if err := validateEnvAssignment(e); err != nil {
			return err
		}
	}
	for _, p := range o.pull {
		// Rejecting traversal here keeps a bad --pull from reaching the remote
		// host at all; internal/sync validates again at transfer time.
		if _, err := safety.ValidateRelativeArtifact(p); err != nil {
			return usagef("--pull %q: %v", p, err)
		}
	}
	return nil
}

// validateEnvAssignment checks one --env value. The name must be a POSIX shell
// name because the remote command applies the environment as a shell assignment
// prefix (see internal/remote.BuildCommand); rejecting it here names the flag
// that is wrong instead of failing deep inside command construction.
func validateEnvAssignment(s string) error {
	name, _, ok := strings.Cut(s, "=")
	if !ok {
		return usagef("--env %q must be NAME=value", s)
	}
	if !isShellName(name) {
		return usagef("--env %q: %q is not a valid environment variable name", s, name)
	}
	return nil
}

func isShellName(name string) bool {
	if name == "" {
		return false
	}
	for i := range len(name) {
		c := name[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c == '_':
		case c >= '0' && c <= '9' && i > 0:
		default:
			return false
		}
	}
	return true
}

// envMap turns the validated --env list into the map internal/remote expects.
// A repeated name keeps the last occurrence, matching shell assignment order.
func envMap(entries []string) map[string]string {
	if len(entries) == 0 {
		return nil
	}
	out := make(map[string]string, len(entries))
	for _, e := range entries {
		name, value, _ := strings.Cut(e, "=")
		out[name] = value
	}
	return out
}
