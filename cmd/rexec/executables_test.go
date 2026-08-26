package main

import (
	"strings"
	"testing"
)

// Required-executable proof (review 2026-08-26 Finding 5, recommendations 6
// and 13).
//
// The fake ssh script executes each remote command locally, so `command -v`
// really resolves against the harness PATH: a name the sandbox installs is
// present "on the worker" and an invented name is genuinely absent there. These
// are therefore end-to-end assertions about the real probe and its one round
// trip, not about a stubbed answer.
//
// The negative controls carry as much weight as the positive ones. A probe that
// fired in shell mode would ask about rexec's own `sh` wrapper, and a probe that
// fired for a declared [tools] name would duplicate a question convergence has
// already answered — both would cost a round trip before the workspace lock on
// every single invocation.

// absentExecutable is a name no worker can plausibly carry, so its absence is a
// property of the name rather than of the machine the suite runs on.
const absentExecutable = "rexec-absent-executable-xyz"

// executablesProbeMarker is the argv[0] the probe runs under, which is how a
// test asserts that the check did or did not reach the transport.
const executablesProbeMarker = "rexec-executables"

func TestDoctorChecksRequiredExecutables(t *testing.T) {
	for _, tc := range []struct {
		name     string
		config   string
		wantCode int
		wantLine string
	}{
		{
			name:     "none declared",
			config:   "",
			wantCode: 0,
			wantLine: "[skip] required executables: none declared",
		},
		{
			// Two present names also pin declaration order: the report follows
			// the file, not whatever order the worker printed.
			name:     "all present",
			config:   "\n[project]\nexecutables = [\"sh\", \"git\"]\n",
			wantCode: 0,
			wantLine: "[ok] required executables: sh, git",
		},
		{
			name:     "one missing of several",
			config:   "\n[project]\nexecutables = [\"git\", \"" + absentExecutable + "\"]\n",
			wantCode: statusClientOrCancelled,
			wantLine: "[fail] required executables missing on " + fakeHost + ": " + absentExecutable +
				" (declare it in [tools] or [provision.debian] packages, or add it to the worker baseline)",
		},
		{
			name:     "all missing",
			config:   "\n[project]\nexecutables = [\"" + absentExecutable + "\", \"" + absentExecutable + "-2\"]\n",
			wantCode: statusClientOrCancelled,
			wantLine: "[fail] required executables missing on " + fakeHost + ": " +
				absentExecutable + ", " + absentExecutable + "-2",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newInproc(t)
			p.rootConfig(t, tc.config)
			w := installFakeWorker(t)
			workerDirs(t, w)

			if code := run([]string{"doctor"}); code != tc.wantCode {
				stdout, stderr := p.output()
				t.Fatalf("exit status = %d, want %d\nstdout: %s\nstderr: %s", code, tc.wantCode, stdout, stderr)
			}
			stdout, _ := p.output()
			if !strings.Contains(stdout, tc.wantLine) {
				t.Errorf("doctor report = %q, want a line containing %q", stdout, tc.wantLine)
			}
			wantVerdict := "\nready\n"
			if tc.wantCode != 0 {
				wantVerdict = "\nnot ready\n"
			}
			if !strings.Contains(stdout, wantVerdict) {
				t.Errorf("doctor report = %q, want the verdict %q", stdout, wantVerdict)
			}
		})
	}
}

// A missing required executable stops the run inside convergence: before the
// workspace lock and before a single byte is synchronized, which is the whole
// point of checking rather than letting the command reach exit 127.
func TestRunRefusesAMissingRequiredExecutable(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "\n[project]\nexecutables = [\"git\", \""+absentExecutable+"\"]\n")
	installFakeWorker(t)

	if code := run([]string{"--", "true"}); code != statusSetupUnsatisfied {
		stdout, stderr := p.output()
		t.Fatalf("exit status = %d, want %d\nstdout: %s\nstderr: %s",
			code, statusSetupUnsatisfied, stdout, stderr)
	}
	_, stderr := p.output()
	for _, want := range []string{
		"[project] executables declared by this repository are missing on " + fakeHost,
		absentExecutable,
		"declare it in [tools] or [provision.debian] packages, or add it to the worker baseline",
	} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr = %q, want it to contain %q", stderr, want)
		}
	}
	if strings.Contains(stderr, "git") {
		t.Errorf("stderr = %q, want only the missing name reported", stderr)
	}
	if strings.Contains(p.rsyncCommands(t), "--delete") {
		t.Errorf("the workspace was synchronized despite an unsatisfied requirement: %q", p.rsyncCommands(t))
	}
	if rec := onlyRecord(t, p); rec.Outcome != string(reasonSetupUnsatisfied) {
		t.Errorf("record = %+v, want the setup-unsatisfied outcome", rec)
	}
}

// An undeclared bare argv[0] the worker cannot resolve earns exactly one
// warning and still runs: rexec has not proved the command will fail, and
// refusing it would break invocations that work today.
func TestUndeclaredArgv0WarnsExactlyOnceAndStillRuns(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "")
	installFakeWorker(t)

	if code := run([]string{"--", absentExecutable}); code != exitCommandNotFound {
		stdout, stderr := p.output()
		t.Fatalf("exit status = %d, want the command's %d\nstdout: %s\nstderr: %s",
			code, exitCommandNotFound, stdout, stderr)
	}
	_, stderr := p.output()
	want := `rexec: warning: "` + absentExecutable + `" is neither declared in [tools] nor [project] executables ` +
		`and is not on the worker PATH; the command may exit 127`
	if got := strings.Count(stderr, want); got != 1 {
		t.Errorf("stderr = %q, want exactly one occurrence of %q (got %d)", stderr, want, got)
	}
}

// A resolvable argv[0] is not warned about, and the declared list it shares the
// probe with is answered in the same round trip.
func TestResolvableArgv0IsNotWarnedAbout(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "\n[project]\nexecutables = [\"git\"]\n")
	installFakeWorker(t)

	if code := run([]string{"--", "true"}); code != 0 {
		stdout, stderr := p.output()
		t.Fatalf("exit status = %d, want 0\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}
	_, stderr := p.output()
	if strings.Contains(stderr, "rexec: warning:") {
		t.Errorf("stderr = %q, want no warning for a resolvable argv[0]", stderr)
	}
	if got := strings.Count(p.sshCommands(t), executablesProbeMarker); got != 1 {
		t.Errorf("ssh log ran the executables probe %d times, want exactly 1: %q", got, p.sshCommands(t))
	}
}

// Cases where no name needs an answer must issue no probe at all. The check
// sits on the pre-command path of every invocation, so an unnecessary round
// trip here is latency paid by every run.
func TestNoExecutablesProbeWhenNothingNeedsOne(t *testing.T) {
	for _, tc := range []struct {
		name   string
		config string
		args   []string
		// stub names a command to shadow with an inert script before the run.
		// The fake ssh evaluates the requested command line for real, so
		// without a stub a case whose argv[0] names a program installed on this
		// machine executes that program.
		stub string
	}{
		{
			// Shell mode: argv[0] is rexec's own `sh` wrapper, never a name the
			// caller wrote.
			name: "shell mode",
			args: []string{"--shell", "true"},
		},
		{
			// A declared tool is convergence's business; asking the PATH about
			// it would duplicate a question already answered.
			name:   "argv0 declared in tools",
			config: "\n[tools]\ngo = \"1.26.5\"\n",
			args:   []string{"--", "go"},
			// The real `go` must not run here: it writes telemetry counters
			// under $XDG_CONFIG_HOME/go, and it does so from a child that
			// outlives the invocation, so the writes race t.TempDir cleanup and
			// fail the test with "TempDir RemoveAll cleanup: ... directory not
			// empty". What this case asserts is rexec's own probe decision, for
			// which any executable named `go` will do.
			stub: "go",
		},
		{
			// A path-form argv[0] is a filesystem lookup, not a PATH lookup.
			name: "path-form argv0",
			args: []string{"--", "./" + absentExecutable},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newInproc(t)
			p.rootConfig(t, tc.config)
			installFakeWorker(t)
			if tc.stub != "" {
				p.script(t, tc.stub, "#!/bin/sh\nexit 0\n")
			}

			run(tc.args)
			if strings.Contains(p.sshCommands(t), executablesProbeMarker) {
				t.Errorf("ssh log issued an executables probe: %q", p.sshCommands(t))
			}
			_, stderr := p.output()
			if strings.Contains(stderr, "rexec: warning:") {
				t.Errorf("stderr = %q, want no undeclared-argv0 warning", stderr)
			}
		})
	}
}

// FR-023 makes the undeclared-argv[0] lookup best-effort: a probe that cannot
// be answered produces neither a warning nor a failure. These cases drive the
// transport failure through the probe alone — convergence and the command
// itself still succeed — so what is under test is the classification of the
// unanswered question, not a broken worker.
//
// The fake ssh matches on the remote command string, so a pattern naming the
// undeclared argv[0] fails exactly the batched probe that carries it and lets a
// declared-names-only re-ask through. That is what separates "the optional
// question went unanswered" from "the required one did".
func TestUnansweredOptionalArgv0ProbeDoesNotFailTheRun(t *testing.T) {
	for _, tc := range []struct {
		name   string
		config string
	}{
		{name: "no declared executables", config: ""},
		{name: "declared executables present", config: "\n[project]\nexecutables = [\"git\"]\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newInproc(t)
			p.rootConfig(t, tc.config)
			installFakeWorker(t)
			// The pattern must name the probe as well as the undeclared name:
			// the requested command line carries that name too, and matching it
			// alone would drop the command's own connection instead.
			t.Setenv("REXEC_TEST_SSH_FAIL_MATCH", "*"+executablesProbeMarker+"*"+absentExecutable+"*")

			if code := run([]string{"--", absentExecutable}); code != exitCommandNotFound {
				stdout, stderr := p.output()
				t.Fatalf("exit status = %d, want the command's %d\nstdout: %s\nstderr: %s",
					code, exitCommandNotFound, stdout, stderr)
			}
			_, stderr := p.output()
			if strings.Contains(stderr, "rexec: warning:") {
				t.Errorf("stderr = %q, want no warning for an unanswered optional probe", stderr)
			}
			if rec := onlyRecord(t, p); rec.Outcome != string(reasonCommandExit) {
				t.Errorf("record = %+v, want the command's own outcome", rec)
			}
		})
	}
}

// The required half keeps its old weight: when the declared names themselves
// go unanswered the run is refused as worker-unavailable (exit 20), not as an
// unsatisfied setup — rexec has proven nothing about the repository's
// configuration, only that the worker could not answer.
func TestUnansweredRequiredExecutablesProbeFailsTheRun(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "\n[project]\nexecutables = [\"git\"]\n")
	installFakeWorker(t)
	t.Setenv("REXEC_TEST_SSH_FAIL_MATCH", "*"+executablesProbeMarker+"*")

	if code := run([]string{"--", absentExecutable}); code != statusWorkerUnavailable {
		stdout, stderr := p.output()
		t.Fatalf("exit status = %d, want %d\nstdout: %s\nstderr: %s",
			code, statusWorkerUnavailable, stdout, stderr)
	}
	if rec := onlyRecord(t, p); rec.Outcome != string(reasonWorkerUnavailable) {
		t.Errorf("record = %+v, want the worker-unavailable outcome", rec)
	}
	if strings.Contains(p.rsyncCommands(t), "--delete") {
		t.Errorf("the workspace was synchronized despite an unanswered probe: %q", p.rsyncCommands(t))
	}
}
