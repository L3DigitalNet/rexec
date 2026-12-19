package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"strings"

	"github.com/L3DigitalNet/rexec/internal/config"
	"github.com/L3DigitalNet/rexec/internal/safety"
)

// usageText is the short reminder printed to stderr after a command-line error.
// The full manual lives in help.go and is reached with --help, which prints to
// stdout and exits 0; this text exists only to orient someone who mistyped.
//
// It lists the target surface only. This text is what a caller sees at the
// moment their command line was rejected, so an option here that the parser
// removed would answer a usage error with a second one.
const usageText = `usage:
  rexec [options] -- <command> [args...]
  rexec [options] --shell '<expression>'
  rexec <subcommand> [options]
  rexec help [topic]

subcommands:
  setup [--check|--upgrade]   converge the worker to the declared baseline
  doctor                      run the environment checklist
  sync [--no-wait]            synchronize the workspace without executing
  path                        print this workspace's path on the worker
  clean [--cache|--all [--json]] [--no-wait]
                              remove workspace state on the worker
  reclaim [--workspace NAME ...] [--older-than D] [--dry-run] [--yes]
                              remove worker workspaces idle longer than D
  config init [--force]       write the annotated root configuration file
  config show                 print the effective configuration and each value's source
  help [topic]                print the full manual, or one topic

options:
  --jobs N             worker job count (N >= 1); overrides CPU detection
  --no-auto-parallel   export REXEC_JOBS but do not rewrite argv
  --env NAME=value     forward one environment entry to the worker (repeatable)
  --shell 'expr'       run expr through the worker's shell instead of an argv
  --pull path          copy a worker artifact back after execution (repeatable)
  --no-wait            fail immediately when the workspace lock is held (run/sync/clean)
  -v, -vv              info- and debug-level diagnostics on stderr
  --version            print the rexec version
  -h, --help           print the full manual (also valid after a subcommand)

Run "rexec --help" for the complete reference.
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

	help bool

	setupCheck   bool
	setupUpgrade bool
	cleanCache   bool
	cleanAll     bool
	configRepo   bool
	configForce  bool

	historyLast int
	historyJSON bool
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

	// action is the word following a subcommand that takes one, such as the
	// "init" in `rexec config init`. Only `config` requires it.
	action string

	// topic is the optional argument of `rexec help <topic>`, validated at parse
	// time against the topic index.
	topic string
}

// isRun reports whether this invocation executes a user command.
func (inv invocation) isRun() bool { return inv.sub == "" }

// subcommands recognized by parse, in help order and used for error messages.
var subcommands = []string{"setup", "doctor", "sync", "path", "clean", "config", "help", "version", "status", "routing", "history"}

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

	fs := newGlobalFlagSet(o)

	if err := fs.Parse(args); err != nil {
		// -h/--help are not registered anywhere: the flag package reports them
		// as ErrHelp, which is the one "error" that is really a request. Routing
		// it here keeps help on stdout with status 0 instead of the stderr-and-2
		// path every genuine usage error takes.
		if errors.Is(err, flag.ErrHelp) {
			o.help = true
			return inv, nil
		}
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
		if inv.sub == "help" {
			inv.opts.help = true
		}
	case o.shellSet:
		// The shell expression itself is the command; nothing follows it.
	default:
		return invocation{}, usagef("missing `--` before the command (try `rexec -- <command> [args...]`)")
	}

	if inv.opts.help {
		return inv, nil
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

// newGlobalFlagSet builds the top-level flag set. It is a function rather than
// inline code in parse so that the help drift guard can enumerate the registered
// flags and prove each one is documented.
func newGlobalFlagSet(o *options) *flag.FlagSet {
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
	return fs
}

// newSubcommandFlagSet builds the flag set for one subcommand, reporting false
// for a name that is not a subcommand at all.
func newSubcommandFlagSet(sub string, o *options) (*flag.FlagSet, bool) {
	fs := flag.NewFlagSet("rexec "+sub, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	registerCommon(fs, o)

	switch sub {
	case "setup":
		fs.BoolVar(&o.setupCheck, "check", false, "report drift without changing the host")
		fs.BoolVar(&o.setupUpgrade, "upgrade", false, "upgrade the declared packages")
	case "clean":
		fs.BoolVar(&o.cleanCache, "cache", false, "remove the workspace cache directory")
		fs.BoolVar(&o.cleanAll, "all", false, "remove both worktree and cache")
		fs.BoolVar(&o.noWait, "no-wait", false, "fail when the workspace is busy")
	case "sync":
		fs.BoolVar(&o.noWait, "no-wait", false, "fail when the workspace is busy")
	case "config":
		fs.BoolVar(&o.configRepo, "repo", false, "write the repository configuration file")
		fs.BoolVar(&o.configForce, "force", false, "overwrite an existing file")
	case "history":
		fs.IntVar(&o.historyLast, "last", 20, "number of newest history records to print")
		fs.BoolVar(&o.historyJSON, "json", false, "emit the records as JSON lines")
	case "doctor", "path", "help", "version", "status", "routing":
	default:
		return nil, false
	}
	return fs, true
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
		case "v", "vv":
		case "no-wait":
			if inv.sub != "sync" && inv.sub != "clean" {
				return usagef("option --no-wait is not valid with subcommand %q", inv.sub)
			}
		default:
			return usagef("option --%s is not valid with subcommand %q", name, inv.sub)
		}
	}

	// flag.BoolVar writes the default into its target as it registers, so
	// re-registering the shared flags on the subcommand's set would silently
	// erase what the top-level set already parsed out of `rexec -v doctor`.
	// The pre-subcommand values are therefore folded back in after parsing.
	before := *o

	// `config init` and `help <topic>` take one positional word. It is peeled off
	// before parsing because the flag package stops at the first non-flag
	// argument, which would leave the flags that follow it unparsed.
	args = peelAction(inv, args)

	fs, ok := newSubcommandFlagSet(inv.sub, o)
	if !ok {
		return usagef("unknown subcommand %q (expected one of: %s)", inv.sub, strings.Join(subcommands, ", "))
	}

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			o.help = true
			return nil
		}
		return usagef("%v", err)
	}
	o.verbose = o.verbose || before.verbose
	o.veryVerbose = o.veryVerbose || before.veryVerbose
	o.noWait = o.noWait || before.noWait
	if fs.NArg() > 0 {
		return usagef("subcommand %q takes no positional arguments (got %q)", inv.sub, fs.Arg(0))
	}
	return validateSubcommand(inv)
}

// peelAction removes the leading positional word of a subcommand that takes one,
// recording it on inv. Subcommands without one are left untouched, so their
// positional arguments still reach the "takes no positional arguments" check.
func peelAction(inv *invocation, args []string) []string {
	switch inv.sub {
	case "config", "help":
	default:
		return args
	}
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return args
	}
	switch inv.sub {
	case "config":
		inv.action = args[0]
	case "help":
		inv.topic = args[0]
	}
	return args[1:]
}

// validateSubcommand checks the positional word each subcommand requires. It runs
// after flag parsing so that `rexec config --help` reports help rather than a
// missing action.
func validateSubcommand(inv *invocation) error {
	if inv.opts.help {
		return nil
	}
	switch inv.sub {
	case "config":
		switch inv.action {
		case "init":
		case "":
			return usagef("`rexec config` requires an action (try `rexec config init`)")
		default:
			return usagef("unknown config action %q (expected: init)", inv.action)
		}
	case "help":
		// `rexec help` with no topic prints the overview.
		if inv.topic == "" {
			return nil
		}
		if _, ok := lookupTopic(inv.topic); !ok {
			return usagef("unknown help topic %q (expected one of: %s)", inv.topic, strings.Join(topicNames(), ", "))
		}
	case "history":
		if inv.opts.historyLast <= 0 {
			return usagef("--last must be greater than 0 (got %d)", inv.opts.historyLast)
		}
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

// ---- v0.2 target surface (target-cli-v1, exit-reason-map-v1) ----
//
// Everything below is the frozen target CLI and outcome contract. It exists
// beside the v0.1 parser above only until the lifecycle and management cutover
// switches dispatch onto it; the legacy parser keeps `--local`,
// `--remote-only` and `config init --repo` alive for code that has not been
// cut over yet and carries no authority. Nothing here may grow a removed
// surface back: the removed-flag table is a contract, not a convenience.

// targetOptions holds every option the target CLI accepts. The removed
// fallback and user-config controls have no field, so no consumer can reach
// them by accident.
type targetOptions struct {
	jobs           int
	jobsSet        bool
	noAutoParallel bool
	env            []string
	pull           []string
	noWait         bool
	shell          string
	shellSet       bool
	version        bool

	verbose     bool
	veryVerbose bool
	help        bool

	setupCheck   bool
	setupUpgrade bool
	cleanCache   bool
	cleanAll     bool
	cleanJSON    bool
	configForce  bool

	// reclaim options. reclaimOlderThan is kept as the caller's text rather
	// than a parsed duration so that the report can echo the threshold exactly
	// as it was requested; parseReclaimAge owns its interpretation and is run
	// once here at validation time and once by the command.
	reclaimOlderThan  string
	reclaimDryRun     bool
	reclaimYes        bool
	reclaimWorkspaces []string

	historyLast int
	historyJSON bool
}

// targetInvocation is one parsed target command line.
type targetInvocation struct {
	// sub is the subcommand name, empty for a run invocation.
	sub string

	// action is the word a subcommand requires, such as the "show" in
	// `rexec config show`.
	action string

	// topic is the optional argument of `rexec help <topic>`.
	topic string

	// argv is the requested command from `--`; a shell invocation carries its
	// expression in opts.shell instead.
	argv []string

	opts targetOptions
}

func (inv targetInvocation) isRun() bool { return inv.sub == "" }

// targetSubcommands is the complete target subcommand inventory (IR-001).
var targetSubcommands = []string{"setup", "doctor", "sync", "preview", "path", "clean", "reclaim", "config", "help", "version", "status", "routing", "history"}

// removedFlags names each v0.1 option the hard cut deletes, with the guidance
// its rejection must carry. They are matched before flag parsing so the error
// explains the removal instead of the flag package's bare "not defined": a
// caller whose script still passes --local needs to know rexec no longer has a
// local path at all, not that a name was misspelled.
var removedFlags = map[string]string{
	"local":             "rexec has no local execution path in v0.2; run the command directly to execute it locally",
	"remote-only":       "remote-only execution is now the only rexec policy, so the flag has no meaning",
	"fallback":          "automatic local fallback is removed; a worker failure now fails the invocation",
	"no-fallback":       "automatic local fallback is removed; a worker failure now fails the invocation",
	"fallback-to-local": "automatic local fallback is removed; a worker failure now fails the invocation",
	"repo":              "`rexec config init` writes only the root .rexec.toml, so --repo is redundant",
	"user":              "there is no user-level rexec configuration in v0.2",
}

// registerTargetCommon registers the global options, which IR-001 makes valid
// in run mode and on every subcommand alike.
func registerTargetCommon(fs *flag.FlagSet, o *targetOptions) {
	fs.BoolVar(&o.verbose, "v", false, "info-level diagnostics")
	fs.BoolVar(&o.veryVerbose, "vv", false, "debug-level diagnostics")
}

// newTargetGlobalFlagSet builds the run-mode flag set: global options plus the
// options IR-001 scopes to a run invocation.
func newTargetGlobalFlagSet(o *targetOptions) *flag.FlagSet {
	fs := flag.NewFlagSet("rexec", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	registerTargetCommon(fs, o)
	fs.IntVar(&o.jobs, "jobs", 0, "remote job count")
	fs.BoolVar(&o.noAutoParallel, "no-auto-parallel", false, "do not rewrite argv")
	fs.Var((*stringList)(&o.env), "env", "forward NAME=value remotely")
	fs.StringVar(&o.shell, "shell", "", "remote shell expression")
	fs.Var((*stringList)(&o.pull), "pull", "artifact to copy back")
	fs.BoolVar(&o.noWait, "no-wait", false, "fail when the workspace is busy")
	fs.BoolVar(&o.version, "version", false, "print the rexec version")
	return fs
}

// newTargetSubcommandFlagSet builds one subcommand's flag set, reporting false
// for a name that is not a target subcommand.
func newTargetSubcommandFlagSet(sub string, o *targetOptions) (*flag.FlagSet, bool) {
	fs := flag.NewFlagSet("rexec "+sub, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	registerTargetCommon(fs, o)

	switch sub {
	case "setup":
		fs.BoolVar(&o.setupCheck, "check", false, "report drift without changing the worker")
		fs.BoolVar(&o.setupUpgrade, "upgrade", false, "upgrade the declared packages")
	case "sync":
		fs.BoolVar(&o.noWait, "no-wait", false, "fail when the workspace is busy")
	case "clean":
		fs.BoolVar(&o.cleanCache, "cache", false, "remove the workspace cache directory")
		fs.BoolVar(&o.cleanAll, "all", false, "remove both worktree and cache")
		fs.BoolVar(&o.cleanJSON, "json", false, "emit one versioned removal outcome")
		fs.BoolVar(&o.noWait, "no-wait", false, "fail when the workspace is busy")
	case "reclaim":
		fs.Var((*stringList)(&o.reclaimWorkspaces), "workspace", "exact workspace identity to consider (repeatable)")
		fs.StringVar(&o.reclaimOlderThan, "older-than", reclaimDefaultAge, "idle threshold, such as 14d or 36h")
		fs.BoolVar(&o.reclaimDryRun, "dry-run", false, "report the candidates and remove nothing")
		fs.BoolVar(&o.reclaimYes, "yes", false, "remove without the confirmation prompt")
	case "config":
		fs.BoolVar(&o.configForce, "force", false, "replace an existing root configuration")
	case "history":
		fs.IntVar(&o.historyLast, "last", 20, "number of newest history records to print")
		fs.BoolVar(&o.historyJSON, "json", false, "emit the records as JSON lines")
	case "doctor", "path", "help", "version", "status", "routing", "preview":
	default:
		return nil, false
	}
	return fs, true
}

// targetValueFlags are the target options that consume the following argument.
// The removed-flag scan needs them so that a value which happens to look like a
// removed option (`--pull --local`) is not misread as one.
var targetValueFlags = map[string]bool{"jobs": true, "env": true, "pull": true, "shell": true, "workspace": true, "older-than": true}

// rejectRemovedFlags reports the first removed v0.1 option on the command line.
//
// It runs before flag parsing so the diagnostic can explain the removal. The
// scan stops at the `--` separator: everything after it belongs to the
// requested command, and rexec never reinterprets a caller's argv.
func rejectRemovedFlags(args []string) error {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			return nil
		}
		if len(arg) < 2 || arg[0] != '-' {
			continue
		}
		name := strings.TrimLeft(arg, "-")
		name, hasValue := cutFlagValue(name)
		if guidance, removed := removedFlags[name]; removed {
			return usagef("option --%s was removed in rexec v0.2: %s", name, guidance)
		}
		if !hasValue && targetValueFlags[name] {
			i++
		}
	}
	return nil
}

func cutFlagValue(name string) (string, bool) {
	if before, _, ok := strings.Cut(name, "="); ok {
		return before, true
	}
	return name, false
}

// parseTarget interprets a target command line. Like parse it performs no I/O,
// so every scope and inventory rule is unit-testable without a worker.
//
// The flag package consumes the terminator without reporting it. The scan
// skips option values so an opaque shell expression equal to -- remains data.
func parseTarget(args []string) (targetInvocation, error) {
	if err := rejectRemovedFlags(args); err != nil {
		return targetInvocation{}, err
	}

	var inv targetInvocation
	o := &inv.opts
	fs := newTargetGlobalFlagSet(o)

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			o.help = true
			return inv, nil
		}
		return targetInvocation{}, usagef("%v", err)
	}

	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	o.jobsSet = set["jobs"]
	o.shellSet = set["shell"]

	rest := fs.Args()
	hasSeparator := targetHasSeparator(args[:len(args)-len(rest)])

	if o.version {
		if hasSeparator || len(rest) > 0 {
			return targetInvocation{}, usagef("--version takes no other arguments")
		}
		return inv, nil
	}

	switch {
	case hasSeparator:
		if len(rest) == 0 {
			return targetInvocation{}, usagef("no command given after `--`")
		}
		inv.argv = rest
	case len(rest) > 0:
		inv.sub = rest[0]
		if err := parseTargetSubcommand(&inv, rest[1:], set); err != nil {
			return targetInvocation{}, err
		}
		if inv.sub == "help" {
			inv.opts.help = true
		}
	case o.shellSet:
		// The shell expression itself is the command; nothing follows it.
	default:
		return targetInvocation{}, usagef("missing `--` before the command (try `rexec -- <command> [args...]`)")
	}

	if inv.opts.help {
		return inv, nil
	}
	if err := validateTarget(inv, hasSeparator); err != nil {
		return targetInvocation{}, err
	}
	return inv, nil
}

func targetHasSeparator(consumed []string) bool {
	for i := 0; i < len(consumed); i++ {
		arg := consumed[i]
		if arg == "--" {
			return true
		}
		name, hasValue := cutFlagValue(strings.TrimLeft(arg, "-"))
		if !hasValue && targetValueFlags[name] {
			i++
		}
	}
	return false
}

// parseTargetSubcommand parses what follows a subcommand name and rejects every
// run-mode option that reached the top-level flag set first: the flag package
// stops at the first non-flag argument, so `rexec --jobs 2 doctor` would
// otherwise parse --jobs and silently ignore it.
func parseTargetSubcommand(inv *targetInvocation, args []string, globalSet map[string]bool) error {
	o := &inv.opts

	for name := range globalSet {
		switch name {
		case "v", "vv":
		case "no-wait":
			if inv.sub != "sync" && inv.sub != "clean" {
				return usagef("option --no-wait is not valid with subcommand %q", inv.sub)
			}
		default:
			return usagef("option --%s is not valid with subcommand %q", name, inv.sub)
		}
	}

	// flag.BoolVar writes its default as it registers, so re-registering the
	// global flags on the subcommand set would erase what the top-level set
	// already parsed out of `rexec -v doctor`.
	before := *o

	args = peelTargetAction(inv, args)

	fs, ok := newTargetSubcommandFlagSet(inv.sub, o)
	if !ok {
		return usagef("unknown subcommand %q (expected one of: %s)", inv.sub, strings.Join(targetSubcommands, ", "))
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			o.help = true
			return nil
		}
		return usagef("%v", err)
	}
	o.verbose = o.verbose || before.verbose
	o.veryVerbose = o.veryVerbose || before.veryVerbose
	o.noWait = o.noWait || before.noWait
	if fs.NArg() > 0 {
		return usagef("subcommand %q takes no positional arguments (got %q)", inv.sub, fs.Arg(0))
	}
	return validateTargetSubcommand(inv)
}

// peelTargetAction removes the leading positional word of the two subcommands
// that take one. It is peeled before parsing because the flag package stops at
// the first non-flag argument, which would leave `--force` unparsed in
// `config init --force`.
func peelTargetAction(inv *targetInvocation, args []string) []string {
	switch inv.sub {
	case "config", "help":
	default:
		return args
	}
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return args
	}
	switch inv.sub {
	case "config":
		inv.action = args[0]
	case "help":
		inv.topic = args[0]
	}
	return args[1:]
}

func validateTargetSubcommand(inv *targetInvocation) error {
	if inv.opts.help {
		return nil
	}
	switch inv.sub {
	case "config":
		switch inv.action {
		case "init":
		case "show":
			if inv.opts.configForce {
				return usagef("--force applies only to `rexec config init`")
			}
		case "":
			return usagef("`rexec config` requires an action (expected: init, show)")
		default:
			return usagef("unknown config action %q (expected: init, show)", inv.action)
		}
	case "help":
		if inv.topic == "" {
			return nil
		}
		if _, ok := lookupTopic(inv.topic); !ok {
			return usagef("unknown help topic %q (expected one of: %s)", inv.topic, strings.Join(topicNames(), ", "))
		}
	case "reclaim":
		if err := validateReclaimNames(inv.opts.reclaimWorkspaces); err != nil {
			return err
		}
		// The threshold is interpreted before any worker contact, so a mistyped
		// duration is a usage error rather than a connection followed by one.
		if _, err := parseReclaimAge(inv.opts.reclaimOlderThan); err != nil {
			return err
		}
	case "history":
		if inv.opts.historyLast <= 0 {
			return usagef("--last must be greater than 0 (got %d)", inv.opts.historyLast)
		}
	}
	return nil
}

// validateTarget enforces the exclusions and value rules the flag package
// cannot express. Every check here runs before any worker contact, so an
// unusable command line never reaches SSH (FR-003, NFR-002).
func validateTarget(inv targetInvocation, hasSeparator bool) error {
	o := inv.opts

	if o.setupCheck && o.setupUpgrade {
		return usagef("--check and --upgrade are mutually exclusive")
	}
	if o.cleanCache && o.cleanAll {
		return usagef("--cache and --all are mutually exclusive")
	}
	if o.cleanJSON && !o.cleanAll {
		return usagef("--json requires `rexec clean --all`")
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
		// Rejecting traversal here keeps a bad --pull from reaching the worker
		// at all; internal/sync validates again at transfer time.
		if _, err := safety.ValidateRelativeArtifact(p); err != nil {
			return usagef("--pull %q: %v", p, err)
		}
	}
	return nil
}

// Target client exit statuses (IR-005, plan OQ-002).
//
// A completed command's own status is returned unchanged even when it collides
// with one of these, so the numeric status alone never identifies a rexec
// failure: the correlated reason does.
const (
	statusUsage             = 2
	statusCheckDrift        = 3
	statusWorkerUnavailable = 20
	statusClientOrCancelled = 21
	statusSyncFailure       = 22
	statusCompletionUnknown = 23
	statusPullOnly          = 24
	statusSetupUnsatisfied  = 25
)

// outcomeReason is the correlated classification recorded with every outcome.
// It is the disambiguator for a colliding status, so the vocabulary is closed
// and stable across releases.
type outcomeReason string

const (
	// reasonCommandExit means the requested command ran to completion and its
	// own status is being returned, whatever that status is.
	reasonCommandExit outcomeReason = "command_exit"

	reasonUsage             outcomeReason = "usage"
	reasonCheckDrift        outcomeReason = "check_drift"
	reasonWorkerUnavailable outcomeReason = "worker_unavailable"
	reasonClientConfig      outcomeReason = "client_config"

	// reasonPreCommandCancelled and reasonCompletionUnknownCancelled sit on
	// opposite sides of the command-start boundary: the first guarantees the
	// command never started, the second guarantees only that completion was
	// never observed, which is why it forbids retry and pull (ERR-008,
	// ERR-009).
	reasonPreCommandCancelled outcomeReason = "pre_command_cancelled"
	reasonSyncFailure         outcomeReason = "sync_failure"

	// reasonGitContextFailure means the `[sync].git_context` opt-in could not
	// be honoured: the metadata was not materialized, or the worker's copy
	// could not be proven to describe the synchronized revision. It shares
	// statusSyncFailure with reasonSyncFailure — it is a synchronization step,
	// and a rexec-owned failure must never be mistaken for the command's own
	// status — while staying a distinct reason, because the two are fixed in
	// different places.
	reasonGitContextFailure outcomeReason = "git_context_failure"

	reasonCompletionUnknown          outcomeReason = "completion_unknown"
	reasonCompletionUnknownCancelled outcomeReason = "completion_unknown_cancelled"
	reasonPullFailure                outcomeReason = "pull_failure"
	reasonPullCancelled              outcomeReason = "pull_cancelled"
	reasonSetupUnsatisfied           outcomeReason = "setup_unsatisfied"

	// reasonExclusionLost means the FR-031 exclusion hold was already observed
	// lost when the client had to decide, so nothing further was transferred,
	// started or retrieved (ERR-012). It is the one reason with no fixed
	// status: the status is the observing phase's, resolved by
	// [exclusionLostStatus] rather than by [statusForReason] (plan D-003).
	reasonExclusionLost outcomeReason = "exclusion_lost"

	// reasonPullRefusedExclusionLost means the requested command ran and its
	// status is known, and the retrieval that would have followed was refused
	// or aborted because the hold covering it was gone (ERR-013). Its status is
	// ERR-007's precedence, resolved by [pullRefusedExclusionLostStatus].
	reasonPullRefusedExclusionLost outcomeReason = "pull_refused_exclusion_lost"
)

// exclusionLostStatus resolves reasonExclusionLost's phase-dependent status.
//
// ERR-012 splits on where the client OBSERVED the loss, not on where the holder
// died: a loss observed inside synchronization — or inside the Git-context
// materialization that runs within it — is a synchronization failure at
// statusSyncFailure, and one observed anywhere later, up to and including the
// client's answer to the wrapper's proven-hold report, is
// statusClientOrCancelled. Both sides are pre-command: the go-ahead is withheld
// in the second case, so the requested command provably never ran and neither
// status may ever be completion-unknown.
//
// Giving the reason a fixed status in [statusForReason] instead would make one
// of the two phases wrong, which is why it is resolved here.
func exclusionLostStatus(phase string) int {
	switch phase {
	case phaseSync, phaseGitContext:
		return statusSyncFailure
	default:
		return statusClientOrCancelled
	}
}

// pullRefusedExclusionLostStatus applies ERR-007's precedence to a retrieval
// refused or aborted after the hold was lost: a failing command status is
// preserved, because that is the failure the caller must see first, and a
// successful command becomes statusPullOnly, because reporting 0 would claim
// outputs the caller does not have.
func pullRefusedExclusionLostStatus(commandStatus int) int {
	if commandStatus != 0 {
		return commandStatus
	}
	return statusPullOnly
}

// statusForReason returns the fixed client status a rexec failure reason
// carries. It reports false for reasonCommandExit, whose status comes from the
// executed program rather than from this table, and for the two FR-031 holder-
// loss reasons, whose statuses come from [exclusionLostStatus] and
// [pullRefusedExclusionLostStatus] because neither is fixed.
func statusForReason(r outcomeReason) (int, bool) {
	switch r {
	case reasonUsage:
		return statusUsage, true
	case reasonCheckDrift:
		return statusCheckDrift, true
	case reasonWorkerUnavailable:
		return statusWorkerUnavailable, true
	case reasonClientConfig, reasonPreCommandCancelled:
		return statusClientOrCancelled, true
	case reasonSyncFailure, reasonGitContextFailure:
		return statusSyncFailure, true
	case reasonCompletionUnknown, reasonCompletionUnknownCancelled:
		return statusCompletionUnknown, true
	case reasonPullFailure, reasonPullCancelled:
		return statusPullOnly, true
	case reasonSetupUnsatisfied:
		return statusSetupUnsatisfied, true
	default:
		return 0, false
	}
}

// commandOutcome classifies a completed command's status. It always passes the
// status through with reasonCommandExit, including for the values rexec also
// uses for its own failures (EC-003).
func commandOutcome(status int) (int, outcomeReason) {
	return status, reasonCommandExit
}

// jobsDecision is the effective parallelism contract for one invocation
// (FR-018).
type jobsDecision struct {
	// Count is the effective job count; zero means REXEC_JOBS stays unset.
	Count int

	// ExportJobs reports whether REXEC_JOBS is exported.
	ExportJobs bool

	// RewriteArgv reports whether conservative concurrency flags may be added.
	RewriteArgv bool
}

// targetEffectiveJobs applies the FR-018 precedence: --jobs over [execution].jobs
// over detected worker CPUs. detectedOK is false when CPU detection failed,
// which degrades the probe rather than the invocation: with no explicit or
// configured count the variable stays unset and rewriting is disabled, instead
// of the run failing over an optional optimization.
func targetEffectiveJobs(o targetOptions, cfg config.ExecutionPolicy, detected int, detectedOK bool) jobsDecision {
	count := 0
	switch {
	case o.jobsSet && o.jobs > 0:
		count = o.jobs
	case cfg.Jobs > 0:
		count = cfg.Jobs
	case detectedOK && detected > 0:
		count = detected
	}
	if count <= 0 {
		return jobsDecision{}
	}
	return jobsDecision{
		Count:       count,
		ExportJobs:  true,
		RewriteArgv: cfg.AutoParallel && !o.noAutoParallel,
	}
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
