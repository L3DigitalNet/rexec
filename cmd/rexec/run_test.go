package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/L3DigitalNet/remote-execution/internal/lock"
	"github.com/L3DigitalNet/remote-execution/internal/remote"
)

func TestLocalModeNeverContactsTheHost(t *testing.T) {
	p := newInproc(t)

	if code := run([]string{"--local", "--", "sh", "-c", "echo local; exit 7"}); code != 7 {
		t.Errorf("exit status = %d, want the local command's 7", code)
	}
	stdout, _ := p.output()
	if !strings.Contains(stdout, "local") {
		t.Errorf("stdout = %q, want the command's output", stdout)
	}
	if got := p.sshCommands(t); got != "" {
		t.Errorf("--local used the transport: %q", got)
	}
	if got := p.rsyncCommands(t); got != "" {
		t.Errorf("--local synchronized: %q", got)
	}
}

// A local command that does not exist exits 127, exactly as a shell reports a
// missing program (spec §11.7.1). Reporting rexec's own client-failure status
// would make a typo indistinguishable from a broken rexec configuration.
func TestLocalModeReportsUnstartableCommand(t *testing.T) {
	p := newInproc(t)

	if code := run([]string{"--local", "--", "rexec-no-such-command"}); code != exitCommandNotFound {
		t.Errorf("exit status = %d, want %d", code, exitCommandNotFound)
	}
	_, stderr := p.output()
	if !strings.Contains(stderr, "rexec-no-such-command") {
		t.Errorf("stderr = %q, want a diagnostic naming the missing command", stderr)
	}
}

// The guarded fallback of spec §18.1: the same unavailable host either runs the
// command locally or refuses, depending on the invocation and configuration.
func TestUnavailableHostFallbackPolicy(t *testing.T) {
	for _, tc := range []struct {
		name       string
		extraTOML  string
		args       []string
		wantCode   int
		wantStderr string
		wantRanLo  bool
	}{
		{
			name:       "fallback runs the command locally",
			args:       []string{"--", "sh", "-c", "exit 9"},
			wantCode:   9,
			wantStderr: "unavailable; running locally",
			wantRanLo:  true,
		},
		{
			name:       "remote-only refuses",
			args:       []string{"--remote-only", "--", "sh", "-c", "exit 9"},
			wantCode:   remote.ExitRemoteUnavailable,
			wantStderr: "--remote-only was requested",
		},
		{
			name:       "disabled fallback refuses",
			extraTOML:  "fallback_to_local = false\n",
			args:       []string{"--", "sh", "-c", "exit 9"},
			wantCode:   remote.ExitRemoteUnavailable,
			wantStderr: "fallback_to_local = false",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newInproc(t)
			if tc.extraTOML != "" {
				p.writeConfig(t, "[default]\nhost = \""+fakeHost+"\"\n"+tc.extraTOML)
			}
			t.Setenv("REXEC_TEST_SSH_FAIL", "1")

			code := run(tc.args)
			if code != tc.wantCode {
				t.Errorf("exit status = %d, want %d", code, tc.wantCode)
			}
			_, stderr := p.output()
			if !strings.Contains(stderr, tc.wantStderr) {
				t.Errorf("stderr = %q, want it to contain %q", stderr, tc.wantStderr)
			}
			if !tc.wantRanLo && strings.Contains(stderr, "running locally") {
				t.Errorf("stderr = %q, want no fallback diagnostic", stderr)
			}
		})
	}
}

// An interrupt during the preflight probe must be reported as an interruption,
// not as an offline host, since announcing a fallback and then starting a
// command on the same dead context would produce a misleading diagnostic.
func TestPreflightCancellationIsNotFallback(t *testing.T) {
	p := newInproc(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	code, err := cmdRun(ctx, invocation{argv: []string{"true"}})
	if code != remote.ExitClientFailure {
		t.Errorf("exit status = %d, want %d (ExitClientFailure)", code, remote.ExitClientFailure)
	}
	if err == nil || !strings.Contains(err.Error(), "interrupted during preflight") {
		t.Errorf("err = %v, want an interruption diagnostic", err)
	}
	_, stderr := p.output()
	if strings.Contains(stderr, "running locally") {
		t.Errorf("stderr = %q, want no fallback diagnostic", stderr)
	}
}

func TestRemoteRunPropagatesExitStatus(t *testing.T) {
	p := newInproc(t)

	if code := run([]string{"--", "sh", "-c", "echo remote; exit 7"}); code != 7 {
		t.Errorf("exit status = %d, want the remote command's 7", code)
	}
	stdout, _ := p.output()
	if !strings.Contains(stdout, "remote") {
		t.Errorf("stdout = %q, want the command's streamed output", stdout)
	}
	if !strings.Contains(p.sshCommands(t), "exit 7") {
		t.Errorf("the command never reached the transport: %q", p.sshCommands(t))
	}
	if !strings.Contains(p.rsyncCommands(t), "--delete") {
		t.Errorf("the workspace was not synchronized: %q", p.rsyncCommands(t))
	}
}

func TestRemoteRunShellExpression(t *testing.T) {
	p := newInproc(t)

	if code := run([]string{"--shell", "echo one && exit 5"}); code != 5 {
		t.Errorf("exit status = %d, want 5", code)
	}
	stdout, _ := p.output()
	if !strings.Contains(stdout, "one") {
		t.Errorf("stdout = %q, want the expression's output", stdout)
	}
}

// The remote environment is assembled by rexec alone: the configured [env]
// entries with their placeholders expanded, --env forwarding on top, and
// REXEC_JOBS from the effective job count.
func TestRemoteRunBuildsTheEnvironment(t *testing.T) {
	p := newInproc(t)
	p.hostConfig(t, "\n[env]\nCACHE = \"{remote_cache}/uv\"\n")

	code := run([]string{"--jobs", "3", "--env", "FORWARDED=yes", "--",
		"sh", "-c", `printf '%s %s %s\n' "$REXEC_JOBS" "$FORWARDED" "$CACHE"`})
	if code != 0 {
		t.Fatalf("exit status = %d, want 0", code)
	}
	stdout, _ := p.output()
	if !strings.Contains(stdout, "3 yes ") {
		t.Errorf("stdout = %q, want the job count and forwarded value", stdout)
	}
	if !strings.Contains(stdout, "/uv") {
		t.Errorf("stdout = %q, want the expanded {remote_cache} placeholder", stdout)
	}
}

// A failed CPU probe disables automatic parallelism instead of failing the run
// (spec §11.9.1).
func TestRemoteRunSurvivesCPUDetectionFailure(t *testing.T) {
	p := newInproc(t)
	t.Setenv("REXEC_JOBS", "")
	t.Setenv("REXEC_TEST_NO_CPU", "1")

	code := run([]string{"--", "sh", "-c", `printf 'jobs=[%s]\n' "$REXEC_JOBS"`})
	if code != 0 {
		t.Fatalf("exit status = %d, want 0", code)
	}
	stdout, _ := p.output()
	if !strings.Contains(stdout, "jobs=[]") {
		t.Errorf("stdout = %q, want no REXEC_JOBS when detection failed", stdout)
	}
}

// Automatic parallelism for pytest depends on xdist actually being importable
// in the environment the pytest command would use (spec §11.9.3).
func TestPytestParallelismFollowsTheXdistProbe(t *testing.T) {
	for _, tc := range []struct {
		name       string
		hasXdist   bool
		wantInject bool
	}{
		{"xdist present", true, true},
		{"xdist absent", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newInproc(t)
			// The probe asks the resolved pytest itself for its --help, so the
			// stub answers it: an xdist-enabled pytest advertises
			// --numprocesses there, and one without it does not.
			p.script(t, "pytest", xdistStubPytest(tc.hasXdist))

			if code := run([]string{"--jobs", "4", "--", "pytest", "tests"}); code != 0 {
				t.Fatalf("exit status = %d, want 0", code)
			}
			stdout, _ := p.output()
			injected := strings.Contains(stdout, "pytest args: -n")
			if injected != tc.wantInject {
				t.Errorf("pytest invocation %q: injected -n = %v, want %v", stdout, injected, tc.wantInject)
			}
		})
	}
}

// The probe must run in the same environment the command will, --env forwarding
// included: a forwarded variable can select the very interpreter that decides
// whether xdist is there (spec §11.9.3, finding #6).
func TestXdistProbeSeesForwardedEnvironment(t *testing.T) {
	for _, tc := range []struct {
		name       string
		args       []string
		wantInject bool
	}{
		// The stub only advertises xdist when REXEC_TEST_XDIST_ENV reaches it,
		// so injection happens if and only if --env was forwarded to the probe.
		{name: "forwarded", args: []string{"--env", "REXEC_TEST_XDIST_ENV=yes"}, wantInject: true},
		{name: "not forwarded", wantInject: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newInproc(t)
			p.script(t, "pytest", `#!/bin/sh
case "$1" in
-p)
	if [ "${REXEC_TEST_XDIST_ENV:-}" = "yes" ]; then
		printf -- '  -n numprocesses, --numprocesses=numprocesses\n'
	fi
	exit 0
	;;
esac
printf 'pytest args: %s\n' "$*"
`)

			args := append([]string{"--jobs", "4"}, tc.args...)
			args = append(args, "--", "pytest", "tests")
			if code := run(args); code != 0 {
				t.Fatalf("exit status = %d, want 0", code)
			}
			stdout, _ := p.output()
			if injected := strings.Contains(stdout, "pytest args: -n"); injected != tc.wantInject {
				t.Errorf("pytest invocation %q: injected -n = %v, want %v", stdout, injected, tc.wantInject)
			}
		})
	}
}

// xdistStubPytest is a pytest that answers the --help probe the way an
// installation with, or without, pytest-xdist would, and otherwise echoes the
// argv it was given so a test can see what rexec injected.
func xdistStubPytest(withXdist bool) string {
	help := ""
	if withXdist {
		help = `printf -- '  -n numprocesses, --numprocesses=numprocesses\n'`
	}
	return `#!/bin/sh
case "$1" in
-p)
	` + help + `
	exit 0
	;;
esac
printf 'pytest args: %s\n' "$*"
`
}

// A shell expression is never rewritten: rexec does not parse shell syntax, so
// it cannot know which command the expression will run (spec §11.5).
func TestShellExpressionsAreNeverRewritten(t *testing.T) {
	p := newInproc(t)
	p.script(t, "pytest", "#!/bin/sh\nprintf 'pytest args: %s\\n' \"$*\"\n")

	if code := run([]string{"--jobs", "4", "--shell", "pytest tests"}); code != 0 {
		t.Fatalf("exit status = %d, want 0", code)
	}
	stdout, _ := p.output()
	if strings.Contains(stdout, "-n") {
		t.Errorf("stdout = %q, want the shell expression passed through unchanged", stdout)
	}
}

// Exit 127 passes through unchanged, augmented with the diagnostic that names
// `rexec setup` when the missing executable is a declared requirement.
func TestMissingRemoteToolIsReported(t *testing.T) {
	for _, tc := range []struct {
		name        string
		extraTOML   string
		wantAdvice  bool
		commandName string
	}{
		{name: "undeclared tool", commandName: "rexec-absent-tool"},
		{
			name:        "declared provisioning requirement",
			extraTOML:   "\n[provision.tools.rexec-absent-tool]\nprobe = \"command -v rexec-absent-tool\"\n",
			wantAdvice:  true,
			commandName: "rexec-absent-tool",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newInproc(t)
			p.hostConfig(t, tc.extraTOML)

			if code := run([]string{"--", tc.commandName}); code != exitCommandNotFound {
				t.Errorf("exit status = %d, want %d", code, exitCommandNotFound)
			}
			_, stderr := p.output()
			if !strings.Contains(stderr, "was not found on "+fakeHost) {
				t.Errorf("stderr = %q, want the missing-tool diagnostic", stderr)
			}
			advised := strings.Contains(stderr, "run `rexec setup`")
			if advised != tc.wantAdvice {
				t.Errorf("stderr = %q: setup advice = %v, want %v", stderr, advised, tc.wantAdvice)
			}
		})
	}
}

func TestArtifactRetrieval(t *testing.T) {
	for _, tc := range []struct {
		name      string
		pullExit  string
		command   string
		wantCode  int
		wantError string
	}{
		{name: "successful pull keeps the command status", pullExit: "0", command: "mkdir -p reports; : > reports/cov.xml; exit 0"},
		{
			name:      "failed pull after a successful command",
			pullExit:  "5",
			command:   "mkdir -p reports; : > reports/cov.xml; exit 0",
			wantCode:  remote.ExitArtifactFailure,
			wantError: "artifact retrieval failed",
		},
		{
			name:      "failed pull after a failed command keeps the command status",
			pullExit:  "5",
			command:   "mkdir -p reports; : > reports/cov.xml; exit 4",
			wantCode:  4,
			wantError: "artifact retrieval also failed",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newInproc(t)
			t.Setenv("REXEC_TEST_RSYNC_PULL_EXIT", tc.pullExit)

			code := run([]string{"--pull", "reports/cov.xml", "--", "sh", "-c", tc.command})
			if code != tc.wantCode {
				t.Errorf("exit status = %d, want %d", code, tc.wantCode)
			}
			_, stderr := p.output()
			if tc.wantError != "" && !strings.Contains(stderr, tc.wantError) {
				t.Errorf("stderr = %q, want it to contain %q", stderr, tc.wantError)
			}
			if !strings.Contains(p.rsyncCommands(t), "cov.xml") {
				t.Errorf("rsync log = %q, want a pull for the requested artifact", p.rsyncCommands(t))
			}
		})
	}
}

// Spec §18.2: only an availability failure with the command provably not
// started may fall back locally; every other rsync failure must be reported.
func TestSynchronizationFailurePolicy(t *testing.T) {
	for _, tc := range []struct {
		name         string
		rsyncExit    string
		churn        bool
		args         []string
		wantCode     int
		wantFallback bool
	}{
		{
			name:         "host became unreachable mid-transfer",
			rsyncExit:    "255",
			args:         []string{"--", "sh", "-c", "exit 6"},
			wantCode:     6,
			wantFallback: true,
		},
		{
			name:      "configuration or permission failure",
			rsyncExit: "12",
			args:      []string{"--", "sh", "-c", "exit 6"},
			wantCode:  remote.ExitSyncFailure,
		},
		{
			name:      "unavailability with remote-only",
			rsyncExit: "255",
			args:      []string{"--remote-only", "--", "sh", "-c", "exit 6"},
			wantCode:  remote.ExitSyncFailure,
		},
		{
			name:      "source tree never quiesces",
			rsyncExit: "0",
			churn:     true,
			args:      []string{"--", "sh", "-c", "exit 6"},
			wantCode:  remote.ExitSyncFailure,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newInproc(t)
			t.Setenv("REXEC_TEST_RSYNC_EXIT", tc.rsyncExit)
			if tc.churn {
				t.Setenv("REXEC_TEST_RSYNC_CHURN", "1")
			}

			if code := run(tc.args); code != tc.wantCode {
				t.Errorf("exit status = %d, want %d", code, tc.wantCode)
			}
			_, stderr := p.output()
			fellBack := strings.Contains(stderr, "running locally")
			if fellBack != tc.wantFallback {
				t.Errorf("stderr = %q: fell back locally = %v, want %v", stderr, fellBack, tc.wantFallback)
			}
		})
	}
}

func TestBusyWorkspaceFailsFastWithNoWait(t *testing.T) {
	p := newInproc(t)
	holdWorkspaceLock(t)

	code := run([]string{"--no-wait", "--", "sh", "-c", "exit 0"})
	if code != remote.ExitClientFailure {
		t.Errorf("exit status = %d, want %d (ExitClientFailure)", code, remote.ExitClientFailure)
	}
	_, stderr := p.output()
	if !strings.Contains(stderr, "is busy") {
		t.Errorf("stderr = %q, want the busy-workspace diagnostic", stderr)
	}
	records := readHistory(t, p)
	if len(records) != 1 {
		t.Fatalf("history holds %d records, want the lock failure", len(records))
	}
	failed := records[0]
	if failed.Phase != "lock" || failed.FailureKind != "client-failure" ||
		!strings.Contains(failed.Reason, "is busy") || failed.LockWaitMS < 0 {
		t.Errorf("lock failure record = %+v, want actionable exit-21 evidence", failed)
	}
}

// holdWorkspaceLock takes the workspace lock for the rest of the test, so the
// invocation under test observes a busy workspace. flock is held per open file
// description, so a second acquisition from this same process is refused
// exactly as another process's would be.
func holdWorkspaceLock(t *testing.T) {
	t.Helper()

	a := newTestApp(t)
	path, err := a.lockPath()
	if err != nil {
		t.Fatalf("lockPath: %v", err)
	}
	held, err := lock.Acquire(context.Background(), path, false)
	if err != nil {
		t.Fatalf("acquire workspace lock: %v", err)
	}
	t.Cleanup(func() {
		if err := held.Release(); err != nil {
			t.Errorf("release workspace lock: %v", err)
		}
	})
}

// A repository configuration that cannot produce a valid remote layout fails
// before anything is transferred.
func TestRemoteRunRejectsUnusableRemoteRoot(t *testing.T) {
	p := newInproc(t)
	if err := os.WriteFile(filepath.Join(p.repo, ".rexec.toml"),
		[]byte("[remote]\nremote_state_root = \"~other/state\"\n"), 0o600); err != nil {
		t.Fatalf("write repository config: %v", err)
	}

	if code := run([]string{"--", "true"}); code != remote.ExitClientFailure {
		t.Errorf("exit status = %d, want %d (ExitClientFailure)", code, remote.ExitClientFailure)
	}
	if strings.Contains(p.rsyncCommands(t), "--delete") {
		t.Errorf("synchronization started despite an unusable remote root: %q", p.rsyncCommands(t))
	}
}

// A transport failure while creating the remote layout stops the run before
// anything is transferred.
func TestRemoteRunReportsDirectoryCreationFailure(t *testing.T) {
	p := newInproc(t)
	t.Setenv("REXEC_TEST_SSH_FAIL_MATCH", "mkdir*")

	// Creating the layout is a control operation that runs before the requested
	// command exists, so its failure is a client failure rather than the
	// "completion is unknown" status (finding #8).
	if code := run([]string{"--", "true"}); code != remote.ExitClientFailure {
		t.Errorf("exit status = %d, want %d (ExitClientFailure)", code, remote.ExitClientFailure)
	}
	if strings.Contains(p.rsyncCommands(t), "--delete") {
		t.Errorf("synchronization started after the layout failed: %q", p.rsyncCommands(t))
	}
}

// Once the command has started, completion is unknown: the status says so and
// no artifacts are pulled, because a partially written output copied back would
// look authoritative (spec §18.6).
func TestTransportFailureDuringExecutionSkipsArtifacts(t *testing.T) {
	p := newInproc(t)
	t.Setenv("REXEC_TEST_SSH_FAIL_MATCH", "cd *")

	code := run([]string{"--pull", "reports/cov.xml", "--", "true"})
	if code != remote.ExitTransportAfterStart {
		t.Errorf("exit status = %d, want %d (ExitTransportAfterStart)", code, remote.ExitTransportAfterStart)
	}
	if strings.Contains(p.rsyncCommands(t), "cov.xml") {
		t.Errorf("artifacts were pulled after an unknown completion: %q", p.rsyncCommands(t))
	}
	_, stderr := p.output()
	if strings.Contains(stderr, "running locally") {
		t.Errorf("stderr = %q, want no fallback once the command may have started", stderr)
	}
}

// Killing the local ssh client while the command runs is a transport failure,
// not a remote result. Reporting the shell's 128+N status would be
// indistinguishable from the remote program itself dying of a signal, while the
// remote process very likely keeps running (spec §18.6, §27.12, AC-13).
func TestLocallyKilledSSHIsReportedAsTransportFailure(t *testing.T) {
	p := newInproc(t)
	t.Setenv("REXEC_TEST_SSH_KILL_MATCH", "cd *")

	code := run([]string{"--pull", "reports/cov.xml", "--", "true"})
	if code != remote.ExitTransportAfterStart {
		t.Errorf("exit status = %d, want %d (ExitTransportAfterStart)", code, remote.ExitTransportAfterStart)
	}
	_, stderr := p.output()
	if !strings.Contains(stderr, "completion is unknown") {
		t.Errorf("stderr = %q, want a diagnostic stating that remote completion is unknown", stderr)
	}
	if strings.Contains(stderr, "running locally") {
		t.Errorf("stderr = %q, want no local re-run once the command may have started", stderr)
	}
	if strings.Contains(p.rsyncCommands(t), "cov.xml") {
		t.Errorf("artifacts were pulled after an unknown completion: %q", p.rsyncCommands(t))
	}
}

// The reclassification is confined to the ssh child: a local command killed by
// a signal reports the shell's own 128+N status, exactly as running it without
// rexec would (spec §11.7).
func TestLocalExecutionKilledBySignalKeepsItsStatus(t *testing.T) {
	newInproc(t)

	const wantSIGKILL = 128 + 9
	if code := run([]string{"--local", "--", "sh", "-c", "kill -KILL $$"}); code != wantSIGKILL {
		t.Errorf("exit status = %d, want %d (128+SIGKILL passthrough)", code, wantSIGKILL)
	}
}

// A synchronization killed mid-flight is a synchronization failure, not an
// unclassified client fault: nothing has started on the host, but the mirror is
// in an unknown state, so the run stops rather than falling back (spec §18.2).
func TestKilledSynchronizationReportsSyncFailure(t *testing.T) {
	p := newInproc(t)
	t.Setenv("REXEC_TEST_RSYNC_KILL", "1")

	code := run([]string{"--", "true"})
	if code != remote.ExitSyncFailure {
		t.Errorf("exit status = %d, want %d (ExitSyncFailure)", code, remote.ExitSyncFailure)
	}
	_, stderr := p.output()
	if strings.Contains(stderr, "running locally") {
		t.Errorf("stderr = %q, want no local fallback for a killed transfer", stderr)
	}
}

// Without a resolvable configuration directory there is no way to know which
// configuration applies, so the invocation fails rather than guessing.
func TestNewAppRequiresAResolvableConfigDirectory(t *testing.T) {
	newInproc(t)
	t.Setenv("HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")

	if _, err := newApp(); err == nil {
		t.Fatal("newApp succeeded with no resolvable user configuration directory")
	}
}

func TestLockPathRequiresAResolvableCacheDirectory(t *testing.T) {
	newInproc(t)
	a := newTestApp(t)
	t.Setenv("HOME", "")
	t.Setenv("XDG_CACHE_HOME", "")

	if _, err := a.lockPath(); err == nil {
		t.Fatal("lockPath succeeded with no resolvable user cache directory")
	}
}

// A --local command that does not exist is the program's own 127, so the history
// record classifies no rexec-level failure — exactly as a remote command-not-found
// does (spec §18.5).
func TestUnstartableLocalCommandIsRecordedAsAResult(t *testing.T) {
	p := newInproc(t)

	if code := run([]string{"--local", "--", "rexec-no-such-command"}); code != exitCommandNotFound {
		t.Fatalf("exit status = %d, want %d", code, exitCommandNotFound)
	}

	records := readHistory(t, p)
	if len(records) != 1 {
		t.Fatalf("history holds %d records, want 1", len(records))
	}
	if got := records[0].FailureKind; got != "" {
		t.Errorf("failure_kind = %q, want it empty for a missing program", got)
	}
	if records[0].ExitCode != exitCommandNotFound {
		t.Errorf("exit_code = %d, want %d", records[0].ExitCode, exitCommandNotFound)
	}
}
