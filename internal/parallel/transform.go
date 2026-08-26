package parallel

import (
	"fmt"
	"path"
	"strconv"
	"strings"
)

// Options carries the invocation-scoped facts an adapter needs beyond the argv
// itself.
type Options struct {
	// AutoParallel is false when the caller passed --no-auto-parallel. REXEC_JOBS
	// is still exported in that case; only argv rewriting is suppressed.
	AutoParallel bool
	// PytestXdistAvailable reports whether pytest-xdist was found in the selected
	// remote environment. rexec never installs it implicitly (spec §11.9.3), so a
	// false value means recognized pytest invocations run unchanged.
	PytestXdistAvailable bool
}

// Decision is the outcome of an argv transformation. Argv is always a fresh
// slice — the caller's argv is never aliased or mutated — and is equal to the
// input when Injected is false. Reason is always populated and is intended for
// verbose diagnostics.
type Decision struct {
	Argv     []string
	Injected bool
	Reason   string
}

// Reasons for a Decision that injected nothing.
const (
	reasonEmpty        = "empty command"
	reasonDisabled     = "automatic parallelism disabled"
	reasonNoJobs       = "no effective job count"
	reasonUnrecognized = "no parallelism adapter for this command"
	reasonExplicit     = "caller supplied explicit concurrency"
	reasonNoXdist      = "pytest-xdist not available in the remote environment"
)

// adapter describes how one recognized command form takes a concurrency flag.
type adapter struct {
	// name identifies the matched form in Decision.Reason.
	name string
	// flag is the option injected, always as two argv words: flag then count.
	flag string
	// insertAt is the index at which the two words are spliced in. It is the end
	// of the recognized command prefix rather than the end of argv, because a
	// trailing `--` (cmake's native-tool separator, for one) would otherwise
	// swallow the injected option.
	insertAt int
	// scanFrom is the first index examined when looking for caller-supplied
	// concurrency; earlier words are part of the command form itself.
	scanFrom int
	// explicit reports whether an argv word already sets this tool's concurrency.
	explicit func(word string) bool
	// requiresXdist marks forms that may only be rewritten when the plugin
	// providing the flag is installed remotely.
	requiresXdist bool
}

// Transform applies command-aware automatic parallelism per spec §11.9.3.
//
// It is deliberately conservative: an unrecognized command, a caller-supplied
// concurrency option, a non-positive job count, or AutoParallel == false all
// yield the original argv. Automatic tuning is a default, never an override
// (spec §11.9.4). cargo and the go toolchain are intentionally absent from the
// adapter table and so pass through unchanged.
func Transform(argv []string, jobs int, opts Options) Decision {
	out := append([]string(nil), argv...)

	switch {
	case len(argv) == 0:
		return Decision{Argv: out, Reason: reasonEmpty}
	case !opts.AutoParallel:
		return Decision{Argv: out, Reason: reasonDisabled}
	case jobs <= 0:
		return Decision{Argv: out, Reason: reasonNoJobs}
	}

	ad, ok := matchAdapter(argv)
	if !ok {
		return Decision{Argv: out, Reason: reasonUnrecognized}
	}
	if ad.requiresXdist && !opts.PytestXdistAvailable {
		return Decision{Argv: out, Reason: reasonNoXdist}
	}
	for _, word := range argv[ad.scanFrom:] {
		if ad.explicit(word) {
			return Decision{Argv: out, Reason: fmt.Sprintf("%s: %s (%s)", ad.name, reasonExplicit, word)}
		}
	}

	injected := make([]string, 0, len(out)+2)
	injected = append(injected, out[:ad.insertAt]...)
	injected = append(injected, ad.flag, strconv.Itoa(jobs))
	injected = append(injected, out[ad.insertAt:]...)
	return Decision{
		Argv:     injected,
		Injected: true,
		Reason:   fmt.Sprintf("%s: injected %s %d", ad.name, ad.flag, jobs),
	}
}

// matchAdapter recognizes the command forms listed in spec §11.9.3. argv[0] is
// matched on its base name so that absolute or relative interpreter paths
// (/usr/bin/make, ./ninja) are recognized too.
func matchAdapter(argv []string) (adapter, bool) {
	switch base(argv[0]) {
	case "make", "gmake":
		return adapter{name: "make", flag: "-j", insertAt: 1, scanFrom: 1, explicit: explicitMakeJobs}, true
	case "ninja":
		return adapter{name: "ninja", flag: "-j", insertAt: 1, scanFrom: 1, explicit: explicitMakeJobs}, true
	case "cmake":
		return cmakeAdapter(argv)
	case "pytest", "py.test":
		return pytestAdapter(1), true
	case "python", "python3":
		if isDashMPytest(argv, 1) {
			return pytestAdapter(3), true
		}
		// `python -m coverage run -m pytest ...`: the coverage wrapper adds four
		// words (`-m coverage run -m` … minus the shared `-m`) ahead of `pytest`.
		if isDashMCoverageRunPytest(argv, 1) {
			return pytestAdapter(6), true
		}
	case "coverage":
		// Bare `coverage run -m pytest ...`, resolved from whatever PATH finds —
		// mirrored in cmd/rexec/policy.go's xdistProbeArgv as the bare-pytest form.
		if isCoverageRunPytest(argv, 0) {
			return pytestAdapter(4), true
		}
	case "uv":
		// `uv run pytest ...`, `uv run python -m pytest ...`, and their coverage
		// wrapped counterparts (`uv run coverage run -m pytest ...`, `uv run
		// python -m coverage run -m pytest ...`); other uv subcommands, and `uv
		// run` with intervening options, are left alone.
		if len(argv) >= 3 && argv[1] == "run" {
			switch base(argv[2]) {
			case "pytest", "py.test":
				return pytestAdapter(3), true
			case "python", "python3":
				if isDashMPytest(argv, 3) {
					return pytestAdapter(5), true
				}
				if isDashMCoverageRunPytest(argv, 3) {
					return pytestAdapter(8), true
				}
			case "coverage":
				if isCoverageRunPytest(argv, 2) {
					return pytestAdapter(6), true
				}
			}
		}
	}
	return adapter{}, false
}

// cmakeAdapter matches build-mode CMake only. Configure/generate invocations
// carry no --build and are never rewritten (spec §11.9.3).
func cmakeAdapter(argv []string) (adapter, bool) {
	for i, word := range argv[1:] {
		if word != "--build" {
			continue
		}
		idx := i + 1
		// --build consumes the following word as the build directory, so both
		// the injection point and the start of the explicit-concurrency scan sit
		// after that pair: the directory is part of the recognized command form,
		// not a caller-supplied option, and scanning it would let a directory
		// named "-j..." suppress injection. min() keeps both indices in range for
		// a trailing `--build` with no directory after it.
		afterBuildDir := min(idx+2, len(argv))
		return adapter{
			name:     "cmake --build",
			flag:     "--parallel",
			insertAt: afterBuildDir,
			scanFrom: afterBuildDir,
			explicit: explicitCMakeParallel,
		}, true
	}
	return adapter{}, false
}

func pytestAdapter(prefixLen int) adapter {
	return adapter{
		name:          "pytest",
		flag:          "-n",
		insertAt:      prefixLen,
		scanFrom:      prefixLen,
		explicit:      explicitPytestWorkers,
		requiresXdist: true,
	}
}

// isDashMPytest reports whether argv holds `-m pytest` at index i, i.e. whether
// the interpreter at i-1 is being used to launch pytest as a module.
func isDashMPytest(argv []string, i int) bool {
	return len(argv) > i+1 && argv[i] == "-m" && argv[i+1] == "pytest"
}

// isCoverageRunPytest reports whether argv holds the fixed `coverage run -m
// pytest` sequence starting at i. Any coverage option between `run` and `-m
// pytest` (e.g. `--branch`, `--source=x`) fails this exact match and so is
// deliberately left unrecognized, matching the conservative stance the other
// adapters already take toward intervening options.
func isCoverageRunPytest(argv []string, i int) bool {
	return len(argv) > i+3 &&
		argv[i] == "coverage" && argv[i+1] == "run" &&
		argv[i+2] == "-m" && argv[i+3] == "pytest"
}

// isDashMCoverageRunPytest reports whether argv holds `-m coverage run -m
// pytest` at index i, i.e. whether the interpreter at i-1 is being used to
// launch coverage as a module, which in turn launches pytest as a module.
// `coverage` is the module name here rather than the leading word of the
// sequence isCoverageRunPytest matches, so the remaining `run -m pytest` is
// checked directly instead of delegating to it.
func isDashMCoverageRunPytest(argv []string, i int) bool {
	return len(argv) > i+4 &&
		argv[i] == "-m" && argv[i+1] == "coverage" &&
		argv[i+2] == "run" && argv[i+3] == "-m" && argv[i+4] == "pytest"
}

// explicitMakeJobs covers every spelling make and ninja accept for a job count:
// `-j`, `-jN`, `--jobs`, and `--jobs=N`.
func explicitMakeJobs(word string) bool {
	return strings.HasPrefix(word, "-j") ||
		word == "--jobs" ||
		strings.HasPrefix(word, "--jobs=")
}

// explicitCMakeParallel covers `--parallel`, `--parallel=N`, and the `-j`/`-jN`
// aliases cmake --build also honors. Recognizing the aliases only ever
// suppresses injection, so it cannot override a caller.
func explicitCMakeParallel(word string) bool {
	return word == "--parallel" ||
		strings.HasPrefix(word, "--parallel=") ||
		strings.HasPrefix(word, "-j")
}

// explicitPytestWorkers covers xdist's `-n`, `-nN` (including `-nauto`),
// `--numprocesses`, and `--numprocesses=N`. `--numprocesses` does not collide
// with the `-n` prefix test because its second character is a dash.
func explicitPytestWorkers(word string) bool {
	return strings.HasPrefix(word, "-n") ||
		word == "--numprocesses" ||
		strings.HasPrefix(word, "--numprocesses=")
}

// base returns the command name without any directory prefix, leaving bare
// names untouched.
func base(cmd string) string {
	if cmd == "" || !strings.ContainsRune(cmd, '/') {
		return cmd
	}
	return path.Base(cmd)
}
