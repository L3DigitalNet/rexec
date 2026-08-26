package parallel

import (
	"slices"
	"strings"
	"testing"
)

// auto is the default option set: automatic parallelism on, xdist present.
var auto = Options{AutoParallel: true, PytestXdistAvailable: true}

func TestTransform(t *testing.T) {
	t.Parallel()

	const jobs = 8

	tests := []struct {
		name string
		argv []string
		jobs int
		opts Options
		want []string // nil means "unchanged"
	}{
		// Gating.
		{name: "empty argv", argv: nil, jobs: jobs, opts: auto},
		{name: "auto parallel disabled", argv: []string{"make"}, jobs: jobs,
			opts: Options{PytestXdistAvailable: true}},
		{name: "zero jobs", argv: []string{"make"}, jobs: 0, opts: auto},
		{name: "negative jobs", argv: []string{"make"}, jobs: -3, opts: auto},

		// make / gmake.
		{name: "make bare", argv: []string{"make"}, jobs: jobs, opts: auto,
			want: []string{"make", "-j", "8"}},
		{name: "make with target", argv: []string{"make", "all"}, jobs: jobs, opts: auto,
			want: []string{"make", "-j", "8", "all"}},
		{name: "gmake", argv: []string{"gmake", "test"}, jobs: jobs, opts: auto,
			want: []string{"gmake", "-j", "8", "test"}},
		{name: "make by absolute path", argv: []string{"/usr/bin/make"}, jobs: jobs, opts: auto,
			want: []string{"/usr/bin/make", "-j", "8"}},
		{name: "make with unrelated flags", argv: []string{"make", "-C", "sub", "-k"}, jobs: jobs, opts: auto,
			want: []string{"make", "-j", "8", "-C", "sub", "-k"}},

		// make explicit concurrency, every documented spelling.
		{name: "make -j", argv: []string{"make", "-j"}, jobs: jobs, opts: auto},
		{name: "make -j separate value", argv: []string{"make", "-j", "4"}, jobs: jobs, opts: auto},
		{name: "make -j4 combined", argv: []string{"make", "-j4"}, jobs: jobs, opts: auto},
		{name: "make --jobs", argv: []string{"make", "--jobs", "4"}, jobs: jobs, opts: auto},
		{name: "make --jobs=8 combined", argv: []string{"make", "--jobs=8"}, jobs: jobs, opts: auto},
		{name: "make explicit late in argv", argv: []string{"make", "-C", "sub", "all", "-j2"}, jobs: jobs, opts: auto},
		{name: "make target named j is not a flag", argv: []string{"make", "j"}, jobs: jobs, opts: auto,
			want: []string{"make", "-j", "8", "j"}},

		// ninja.
		{name: "ninja bare", argv: []string{"ninja"}, jobs: jobs, opts: auto,
			want: []string{"ninja", "-j", "8"}},
		{name: "ninja with target", argv: []string{"ninja", "-C", "build", "install"}, jobs: jobs, opts: auto,
			want: []string{"ninja", "-j", "8", "-C", "build", "install"}},
		{name: "ninja -j", argv: []string{"ninja", "-j", "2"}, jobs: jobs, opts: auto},
		{name: "ninja -j2", argv: []string{"ninja", "-j2"}, jobs: jobs, opts: auto},
		{name: "ninja --jobs=2", argv: []string{"ninja", "--jobs=2"}, jobs: jobs, opts: auto},

		// cmake build mode.
		{name: "cmake build", argv: []string{"cmake", "--build", "build"}, jobs: jobs, opts: auto,
			want: []string{"cmake", "--build", "build", "--parallel", "8"}},
		{name: "cmake build with target", argv: []string{"cmake", "--build", "build", "--target", "all"},
			jobs: jobs, opts: auto,
			want: []string{"cmake", "--build", "build", "--parallel", "8", "--target", "all"}},
		{name: "cmake build before native args", argv: []string{"cmake", "--build", "build", "--", "-k", "0"},
			jobs: jobs, opts: auto,
			want: []string{"cmake", "--build", "build", "--parallel", "8", "--", "-k", "0"}},
		{name: "cmake build without directory", argv: []string{"cmake", "--build"}, jobs: jobs, opts: auto,
			want: []string{"cmake", "--build", "--parallel", "8"}},
		{name: "cmake configure untouched", argv: []string{"cmake", "-S", ".", "-B", "build"},
			jobs: jobs, opts: auto},
		{name: "cmake generate untouched", argv: []string{"cmake", "..", "-G", "Ninja"}, jobs: jobs, opts: auto},
		{name: "cmake --parallel", argv: []string{"cmake", "--build", "build", "--parallel", "6"},
			jobs: jobs, opts: auto},
		{name: "cmake --parallel=6", argv: []string{"cmake", "--build", "build", "--parallel=6"},
			jobs: jobs, opts: auto},
		{name: "cmake -j alias", argv: []string{"cmake", "--build", "build", "-j", "6"}, jobs: jobs, opts: auto},
		{name: "cmake -j6 alias", argv: []string{"cmake", "--build", "build", "-j6"}, jobs: jobs, opts: auto},

		// pytest forms, xdist available.
		{name: "pytest bare", argv: []string{"pytest"}, jobs: jobs, opts: auto,
			want: []string{"pytest", "-n", "8"}},
		{name: "pytest with args", argv: []string{"pytest", "-q", "tests/"}, jobs: jobs, opts: auto,
			want: []string{"pytest", "-n", "8", "-q", "tests/"}},
		{name: "py.test", argv: []string{"py.test", "tests/"}, jobs: jobs, opts: auto,
			want: []string{"py.test", "-n", "8", "tests/"}},
		{name: "python -m pytest", argv: []string{"python", "-m", "pytest", "tests/"}, jobs: jobs, opts: auto,
			want: []string{"python", "-m", "pytest", "-n", "8", "tests/"}},
		{name: "python3 -m pytest", argv: []string{"python3", "-m", "pytest"}, jobs: jobs, opts: auto,
			want: []string{"python3", "-m", "pytest", "-n", "8"}},
		{name: "uv run pytest", argv: []string{"uv", "run", "pytest", "-x"}, jobs: jobs, opts: auto,
			want: []string{"uv", "run", "pytest", "-n", "8", "-x"}},
		{name: "uv run python -m pytest", argv: []string{"uv", "run", "python", "-m", "pytest", "tests/"},
			jobs: jobs, opts: auto,
			want: []string{"uv", "run", "python", "-m", "pytest", "-n", "8", "tests/"}},
		{name: "uv run python3 -m pytest", argv: []string{"uv", "run", "python3", "-m", "pytest"},
			jobs: jobs, opts: auto,
			want: []string{"uv", "run", "python3", "-m", "pytest", "-n", "8"}},
		{name: "coverage run -m pytest", argv: []string{"coverage", "run", "-m", "pytest", "tests/"},
			jobs: jobs, opts: auto,
			want: []string{"coverage", "run", "-m", "pytest", "-n", "8", "tests/"}},
		{name: "python -m coverage run -m pytest",
			argv: []string{"python", "-m", "coverage", "run", "-m", "pytest", "tests/"},
			jobs: jobs, opts: auto,
			want: []string{"python", "-m", "coverage", "run", "-m", "pytest", "-n", "8", "tests/"}},
		{name: "python3 -m coverage run -m pytest",
			argv: []string{"python3", "-m", "coverage", "run", "-m", "pytest"}, jobs: jobs, opts: auto,
			want: []string{"python3", "-m", "coverage", "run", "-m", "pytest", "-n", "8"}},
		{name: "uv run coverage run -m pytest",
			argv: []string{"uv", "run", "coverage", "run", "-m", "pytest", "tests/"},
			jobs: jobs, opts: auto,
			want: []string{"uv", "run", "coverage", "run", "-m", "pytest", "-n", "8", "tests/"}},
		{name: "uv run python -m coverage run -m pytest",
			argv: []string{"uv", "run", "python", "-m", "coverage", "run", "-m", "pytest", "tests/"},
			jobs: jobs, opts: auto,
			want: []string{"uv", "run", "python", "-m", "coverage", "run", "-m", "pytest", "-n", "8", "tests/"}},
		{name: "coverage run with intervening option is not recognized",
			argv: []string{"coverage", "run", "--branch", "-m", "pytest"}, jobs: jobs, opts: auto},
		{name: "coverage run --source= is not recognized",
			argv: []string{"coverage", "run", "--source=x", "-m", "pytest"}, jobs: jobs, opts: auto},

		// pytest explicit concurrency, every documented spelling.
		{name: "pytest -n", argv: []string{"pytest", "-n", "12"}, jobs: jobs, opts: auto},
		{name: "pytest -n12 combined", argv: []string{"pytest", "-n12"}, jobs: jobs, opts: auto},
		{name: "pytest -nauto", argv: []string{"pytest", "-nauto"}, jobs: jobs, opts: auto},
		{name: "pytest --numprocesses", argv: []string{"pytest", "--numprocesses", "3"}, jobs: jobs, opts: auto},
		{name: "pytest --numprocesses=3", argv: []string{"pytest", "--numprocesses=3"}, jobs: jobs, opts: auto},
		{name: "uv run pytest -n 12", argv: []string{"uv", "run", "pytest", "-n", "12"}, jobs: jobs, opts: auto},
		{name: "python -m pytest --numprocesses=2",
			argv: []string{"python", "-m", "pytest", "--numprocesses=2"}, jobs: jobs, opts: auto},
		{name: "pytest --no-header is not -n", argv: []string{"pytest", "--no-header"}, jobs: jobs, opts: auto,
			want: []string{"pytest", "-n", "8", "--no-header"}},

		// pytest without xdist: never rewritten, never installed implicitly.
		{name: "pytest no xdist", argv: []string{"pytest"}, jobs: jobs,
			opts: Options{AutoParallel: true}},
		{name: "uv run pytest no xdist", argv: []string{"uv", "run", "pytest"}, jobs: jobs,
			opts: Options{AutoParallel: true}},
		{name: "python -m pytest no xdist", argv: []string{"python", "-m", "pytest"}, jobs: jobs,
			opts: Options{AutoParallel: true}},
		{name: "coverage run -m pytest no xdist", argv: []string{"coverage", "run", "-m", "pytest"}, jobs: jobs,
			opts: Options{AutoParallel: true}},

		// Never-rewritten and unknown commands.
		{name: "cargo build", argv: []string{"cargo", "build", "--release"}, jobs: jobs, opts: auto},
		{name: "cargo test", argv: []string{"cargo", "test"}, jobs: jobs, opts: auto},
		{name: "go build", argv: []string{"go", "build", "./..."}, jobs: jobs, opts: auto},
		{name: "go test", argv: []string{"go", "test", "./..."}, jobs: jobs, opts: auto},
		{name: "unknown command", argv: []string{"bash", "-c", "make"}, jobs: jobs, opts: auto},
		{name: "python without -m pytest", argv: []string{"python", "script.py"}, jobs: jobs, opts: auto},
		{name: "python -m other module", argv: []string{"python", "-m", "unittest"}, jobs: jobs, opts: auto},
		{name: "python -m with no module", argv: []string{"python", "-m"}, jobs: jobs, opts: auto},
		{name: "uv non-run subcommand", argv: []string{"uv", "sync"}, jobs: jobs, opts: auto},
		{name: "uv run non-pytest", argv: []string{"uv", "run", "ruff", "check"}, jobs: jobs, opts: auto},
		{name: "uv run with intervening option", argv: []string{"uv", "run", "--with", "x", "pytest"},
			jobs: jobs, opts: auto},
		{name: "uv run alone", argv: []string{"uv", "run"}, jobs: jobs, opts: auto},
		{name: "command named makefile", argv: []string{"makefile"}, jobs: jobs, opts: auto},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			original := slices.Clone(tc.argv)
			got := Transform(tc.argv, tc.jobs, tc.opts)

			want := tc.want
			wantInjected := want != nil
			if want == nil {
				want = tc.argv
			}
			if !slices.Equal(got.Argv, want) {
				t.Errorf("Transform(%q, %d, %+v).Argv = %q, want %q",
					tc.argv, tc.jobs, tc.opts, got.Argv, want)
			}
			if got.Injected != wantInjected {
				t.Errorf("Transform(%q, ...).Injected = %v, want %v", tc.argv, got.Injected, wantInjected)
			}
			if got.Reason == "" {
				t.Errorf("Transform(%q, ...).Reason is empty", tc.argv)
			}
			if !slices.Equal(tc.argv, original) {
				t.Errorf("Transform mutated its input argv: %q, want %q", tc.argv, original)
			}
		})
	}
}

// TestTransformDoesNotAliasInput guards the contract that Decision.Argv is a
// fresh slice: a caller mutating the result must not corrupt the original argv
// used for the local-fallback path (spec §11.9.5).
func TestTransformDoesNotAliasInput(t *testing.T) {
	t.Parallel()

	argv := []string{"cargo", "build"}
	got := Transform(argv, 8, auto)
	got.Argv[0] = "mutated"
	if argv[0] != "cargo" {
		t.Fatalf("Transform result aliases input argv: argv = %q", argv)
	}
}

// TestTransformExplicitReasonNamesTheFlag keeps verbose diagnostics useful when
// injection is suppressed by a caller-supplied option.
func TestTransformExplicitReasonNamesTheFlag(t *testing.T) {
	t.Parallel()

	got := Transform([]string{"make", "-j4"}, 8, auto)
	if got.Injected {
		t.Fatalf("Transform injected over explicit -j4: %q", got.Argv)
	}
	if want := "-j4"; !strings.Contains(got.Reason, want) {
		t.Fatalf("Reason = %q, want it to mention %q", got.Reason, want)
	}
}
