package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/L3DigitalNet/remote-execution/internal/lock"
	"github.com/L3DigitalNet/remote-execution/internal/provision"
	"github.com/L3DigitalNet/remote-execution/internal/remote"
	"github.com/L3DigitalNet/remote-execution/internal/runlog"
)

func TestCmdSyncSynchronizesWithoutExecuting(t *testing.T) {
	p := newInproc(t)

	if code := run([]string{"sync"}); code != 0 {
		t.Fatalf("exit status = %d, want 0", code)
	}
	stdout, _ := p.output()
	if !strings.Contains(stdout, "synchronized "+fakeHost+":") {
		t.Errorf("stdout = %q, want the synchronization report", stdout)
	}
	if !strings.Contains(stdout, "pass(es)") {
		t.Errorf("stdout = %q, want the pass count", stdout)
	}
	if !strings.Contains(p.rsyncCommands(t), "--itemize-changes") {
		t.Errorf("rsync log = %q, want a convergence pass", p.rsyncCommands(t))
	}
}

func TestCmdSyncReportsFailures(t *testing.T) {
	for _, tc := range []struct {
		name     string
		env      map[string]string
		wantCode int
		wantErr  string
	}{
		{
			name:     "unreachable host",
			env:      map[string]string{"REXEC_TEST_SSH_FAIL": "1"},
			wantCode: remote.ExitRemoteUnavailable,
			wantErr:  "preflight",
		},
		{
			name:     "rsync failure",
			env:      map[string]string{"REXEC_TEST_RSYNC_EXIT": "12"},
			wantCode: remote.ExitSyncFailure,
			wantErr:  "synchronization failed after",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newInproc(t)
			for name, value := range tc.env {
				t.Setenv(name, value)
			}

			if code := run([]string{"sync"}); code != tc.wantCode {
				t.Errorf("exit status = %d, want %d", code, tc.wantCode)
			}
			_, stderr := p.output()
			if !strings.Contains(stderr, tc.wantErr) {
				t.Errorf("stderr = %q, want it to contain %q", stderr, tc.wantErr)
			}
		})
	}
}

func TestCmdSyncFailsFastOnABusyWorkspace(t *testing.T) {
	p := newInproc(t)
	holdWorkspaceLock(t)

	if code := run([]string{"sync", "--no-wait"}); code != remote.ExitClientFailure {
		t.Errorf("exit status = %d, want %d (ExitClientFailure)", code, remote.ExitClientFailure)
	}
	_, stderr := p.output()
	if !strings.Contains(stderr, "is busy") {
		t.Errorf("stderr = %q, want the busy-workspace diagnostic", stderr)
	}
}

// `rexec path` must answer from local information alone, because it is used in
// editor tasks and shell prompts where a connection timeout is unacceptable.
func TestCmdPathPerformsNoSSH(t *testing.T) {
	p := newInproc(t)
	a := newTestApp(t)

	if code := run([]string{"path"}); code != 0 {
		t.Fatalf("exit status = %d, want 0", code)
	}
	stdout, stderr := p.output()
	line := strings.TrimSpace(stdout)
	if !strings.Contains(line, a.id) || !strings.HasSuffix(line, "/worktree") {
		t.Errorf("path = %q, want the workspace worktree path for id %q", line, a.id)
	}
	if got := p.sshCommands(t); got != "" {
		t.Errorf("path contacted the host: %q", got)
	}
	// The unexpanded tilde is only meaningful once the account it belongs to is
	// named, so the default configuration must print that note.
	if !strings.Contains(stderr, "home directory of the ssh user") {
		t.Errorf("stderr = %q, want the tilde note", stderr)
	}
}

func TestCmdPathOmitsTheTildeNoteForAbsoluteRoots(t *testing.T) {
	p := newInproc(t)
	p.writeConfig(t, "[default]\nhost = \""+fakeHost+"\"\nremote_state_root = \"/srv/state\"\n")

	if code := run([]string{"path"}); code != 0 {
		t.Fatalf("exit status = %d, want 0", code)
	}
	stdout, stderr := p.output()
	if !strings.HasPrefix(strings.TrimSpace(stdout), "/srv/state/") {
		t.Errorf("path = %q, want it under the configured state root", stdout)
	}
	if strings.Contains(stderr, "home directory of the ssh user") {
		t.Errorf("stderr = %q, want no tilde note", stderr)
	}
}

func TestCmdPathFailsOutsideAGitRepository(t *testing.T) {
	newInproc(t)
	t.Chdir(t.TempDir())

	if code := run([]string{"path"}); code != remote.ExitClientFailure {
		t.Errorf("exit status = %d, want %d (ExitClientFailure)", code, remote.ExitClientFailure)
	}
}

func TestCmdCleanRemovesTheSelectedTargets(t *testing.T) {
	for _, tc := range []struct {
		name        string
		args        []string
		wantRemoved []string
		wantKept    []string
	}{
		{
			name:        "default removes the worktree only",
			args:        []string{"clean"},
			wantRemoved: []string{"/worktree"},
			wantKept:    []string{".cache/rexec"},
		},
		{
			name:        "cache removes the cache only",
			args:        []string{"clean", "--cache"},
			wantRemoved: []string{".cache/rexec"},
			wantKept:    []string{"/worktree"},
		},
		{
			name:        "all removes both",
			args:        []string{"clean", "--all"},
			wantRemoved: []string{"/worktree", ".cache/rexec"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newInproc(t)

			if code := run(tc.args); code != 0 {
				t.Fatalf("exit status = %d, want 0", code)
			}
			stdout, _ := p.output()
			removals := removalLines(stdout)
			for _, want := range tc.wantRemoved {
				if !strings.Contains(removals, want) {
					t.Errorf("removals = %q, want one naming %q", removals, want)
				}
			}
			for _, unwanted := range tc.wantKept {
				if strings.Contains(removals, unwanted) {
					t.Errorf("removals = %q, want nothing naming %q", removals, unwanted)
				}
			}
			if !strings.Contains(p.sshCommands(t), "rm -rf --") {
				t.Errorf("ssh log = %q, want the removal command", p.sshCommands(t))
			}
		})
	}
}

// removalLines keeps only the "removing host:path" lines, so an assertion about
// what was removed cannot be satisfied by an unrelated diagnostic.
func removalLines(stdout string) string {
	var kept []string
	for line := range strings.SplitSeq(stdout, "\n") {
		if strings.HasPrefix(line, "removing ") {
			kept = append(kept, line)
		}
	}
	return strings.Join(kept, "\n")
}

func TestCmdCleanRequiresAReachableHost(t *testing.T) {
	newInproc(t)
	t.Setenv("REXEC_TEST_SSH_FAIL", "1")

	if code := run([]string{"clean"}); code != remote.ExitRemoteUnavailable {
		t.Errorf("exit status = %d, want %d (ExitRemoteUnavailable)", code, remote.ExitRemoteUnavailable)
	}
}

// Every removal is validated against the configured root before any command is
// built, so the path that reaches `rm -rf` must lie under it.
func TestCmdCleanRemovesOnlyUnderTheConfiguredRoot(t *testing.T) {
	p := newInproc(t)
	p.writeConfig(t, "[default]\nhost = \""+fakeHost+"\"\nremote_state_root = \"/srv/state\"\n")

	if code := run([]string{"clean"}); code != 0 {
		t.Fatalf("exit status = %d, want 0", code)
	}
	if !strings.Contains(p.sshCommands(t), "/srv/state/workspaces/") {
		t.Errorf("ssh log = %q, want the removal under the configured root", p.sshCommands(t))
	}
}

func TestCmdDoctorReportsReady(t *testing.T) {
	p := newInproc(t)
	p.hostConfig(t, "\n[provision]\nenabled = false\n")

	if code := run([]string{"doctor"}); code != 0 {
		t.Fatalf("exit status = %d, want 0", code)
	}
	stdout, _ := p.output()
	for _, want := range []string{
		"[ok] git available locally",
		"[ok] ssh host " + fakeHost + " reachable",
		"[ok] noninteractive ssh (BatchMode) works",
		"[ok] rsync available on " + fakeHost,
		"[ok] remote state root writable",
		"[ok] remote disk space for",
		"[ok] remote OS: Fedora Linux 42 (Test)",
		"[ok] remote logical CPUs:",
		"[ok] provisioning disabled",
		"\nready\n",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("doctor report = %q, want a line containing %q", stdout, want)
		}
	}
}

func TestCmdDoctorSkipsRemoteChecksWithoutAConnection(t *testing.T) {
	p := newInproc(t)
	t.Setenv("REXEC_TEST_SSH_FAIL", "1")

	if code := run([]string{"doctor"}); code != remote.ExitClientFailure {
		t.Errorf("exit status = %d, want %d (ExitClientFailure)", code, remote.ExitClientFailure)
	}
	stdout, _ := p.output()
	if !strings.Contains(stdout, "[skip] remaining remote checks") {
		t.Errorf("doctor report = %q, want the skip line naming the missing connection", stdout)
	}
	if !strings.Contains(stdout, "\nnot ready\n") {
		t.Errorf("doctor report = %q, want the not-ready verdict", stdout)
	}
}

func TestCmdDoctorReportsALocalWorkspaceFailure(t *testing.T) {
	p := newInproc(t)
	t.Chdir(t.TempDir())

	if code := run([]string{"doctor"}); code != remote.ExitClientFailure {
		t.Errorf("exit status = %d, want %d (ExitClientFailure)", code, remote.ExitClientFailure)
	}
	stdout, _ := p.output()
	if !strings.Contains(stdout, "[fail] local workspace") {
		t.Errorf("doctor report = %q, want the local workspace failure", stdout)
	}
}

func TestCmdDoctorReportsProvisioningDrift(t *testing.T) {
	p := newInproc(t)
	p.hostConfig(t, "\n[provision.fedora]\npackages = [\"make\", \"absent-package\"]\n")
	// rpm reports only the installed names, so the other declared package is
	// missing and `rexec setup` would change the host.
	t.Setenv("REXEC_TEST_RPM_OUT", "make\n")

	if code := run([]string{"doctor"}); code != remote.ExitClientFailure {
		t.Errorf("exit status = %d, want %d (ExitClientFailure)", code, remote.ExitClientFailure)
	}
	stdout, _ := p.output()
	for _, want := range []string{
		"[ok] declared requirements: 2 package(s), 0 tool(s)",
		"[fail] baseline system packages missing: absent-package",
		"[fail] `rexec setup` would change " + fakeHost,
		"\nnot ready\n",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("doctor report = %q, want a line containing %q", stdout, want)
		}
	}
}

func TestCmdDoctorReportsAConvergedProvisioningPlan(t *testing.T) {
	p := newInproc(t)
	p.hostConfig(t, "\n[provision.fedora]\npackages = [\"make\"]\n\n[provision.tools.git]\nprobe = \"true\"\n")
	t.Setenv("REXEC_TEST_RPM_OUT", "make\n")

	if code := run([]string{"doctor"}); code != 0 {
		t.Fatalf("exit status = %d, want 0", code)
	}
	stdout, _ := p.output()
	for _, want := range []string{
		"[ok] baseline system packages installed (1)",
		"[ok] shared toolchain commands present (1)",
		"[ok] `rexec setup` would make no changes",
		"\nready\n",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("doctor report = %q, want a line containing %q", stdout, want)
		}
	}
}

// An unsupported distribution is reported as one failed check rather than
// aborting the whole report, and it names what was detected.
func TestCmdDoctorReportsAnUnsupportedHost(t *testing.T) {
	p := newInproc(t)
	t.Setenv("REXEC_TEST_OS_ID", "arch")

	if code := run([]string{"doctor"}); code != remote.ExitClientFailure {
		t.Errorf("exit status = %d, want %d (ExitClientFailure)", code, remote.ExitClientFailure)
	}
	stdout, _ := p.output()
	if !strings.Contains(stdout, "[fail] provisioning provider") {
		t.Errorf("doctor report = %q, want the provider failure", stdout)
	}
	if !strings.Contains(stdout, `arch`) {
		t.Errorf("doctor report = %q, want the detected distribution named", stdout)
	}
}

// An /etc/os-release that carries no ID field is reported as a failed check
// rather than as an empty OS name. doctor reads and parses the file instead of
// sourcing it, so an unusable one surfaces here as a parse error.
func TestCmdDoctorReportsAnUnparseableOSRelease(t *testing.T) {
	p := newInproc(t)
	t.Setenv("REXEC_TEST_OS_RELEASE", "VERSION_ID=42\n")

	if code := run([]string{"doctor"}); code != remote.ExitClientFailure {
		t.Errorf("exit status = %d, want %d (ExitClientFailure)", code, remote.ExitClientFailure)
	}
	stdout, _ := p.output()
	if !strings.Contains(stdout, "[fail] remote OS:") {
		t.Errorf("doctor report = %q, want a failed remote OS check", stdout)
	}
	if !strings.Contains(stdout, "no ID field") {
		t.Errorf("doctor report = %q, want the parse failure named", stdout)
	}
}

// A Debian host must be dispatched to the Debian provider, and the declared
// requirement count must be the family's own list rather than the cross-family
// union.
func TestCmdDoctorUsesTheDetectedFamily(t *testing.T) {
	p := newInproc(t)
	t.Setenv("REXEC_TEST_OS_ID", "debian")
	t.Setenv("REXEC_TEST_DPKG_OUT", "build-essential installed\n")
	p.hostConfig(t, "\n[provision.fedora]\npackages = [\"gcc-c++\"]\n\n[provision.debian]\npackages = [\"build-essential\"]\n")

	if code := run([]string{"doctor"}); code != 0 {
		stdout, stderr := p.output()
		t.Fatalf("exit status = %d, want 0\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}
	stdout, _ := p.output()
	for _, want := range []string{
		"declared requirements: 1 package(s), 0 tool(s) for debian",
		"not applicable on this host family: gcc-c++",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("doctor report = %q, want a line containing %q", stdout, want)
		}
	}
}

func TestRemoteFreeSpace(t *testing.T) {
	for _, tc := range []struct {
		name    string
		dfOut   string
		want    string
		wantErr string
	}{
		{
			name:  "reports binary GiB",
			dfOut: "Filesystem 1024-blocks Used Available Capacity Mounted on\n/dev/sda1 100000000 40000000 2097152 40% /\n",
			want:  "2.0 GiB available",
		},
		{
			name:    "rejects a header-only report",
			dfOut:   "Filesystem 1024-blocks Used Available Capacity Mounted on\n",
			wantErr: "unexpected df output",
		},
		{
			name:    "rejects a truncated row",
			dfOut:   "Filesystem 1024-blocks\n/dev/sda1 100000000\n",
			wantErr: "unexpected df output",
		},
		{
			name:    "rejects a non-numeric available field",
			dfOut:   "Filesystem 1024-blocks Used Available Capacity\n/dev/sda1 1 2 plenty 40%\n",
			wantErr: "unexpected df available field",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			newInproc(t)
			t.Setenv("REXEC_TEST_DF_OUT", tc.dfOut)
			a := newTestApp(t)

			got, err := remoteFreeSpace(context.Background(), a, "/srv")
			switch {
			case tc.wantErr != "":
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want it to contain %q", err, tc.wantErr)
				}
			case err != nil:
				t.Fatalf("remoteFreeSpace: %v", err)
			case got != tc.want:
				t.Errorf("free space = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestRemoteFreeSpaceReportsProbeFailure(t *testing.T) {
	newInproc(t)
	a := newTestApp(t)
	t.Setenv("REXEC_TEST_SSH_FAIL", "1")

	if _, err := remoteFreeSpace(context.Background(), a, "/srv"); err == nil {
		t.Fatal("remoteFreeSpace succeeded with a failing transport")
	}
}

func TestChecklistRecordsOutcomes(t *testing.T) {
	var out strings.Builder
	c := &checklist{out: &out}

	c.ok("everything is %s", "fine")
	c.skip("nothing to do")
	if c.failed {
		t.Error("an ok/skip checklist reported failure")
	}
	c.report("labelled check", nil, " (detail)")
	c.report("broken check", errUnusable, "")
	if !c.failed {
		t.Error("a reported error did not mark the checklist failed")
	}

	want := "[ok] everything is fine\n[skip] nothing to do\n[ok] labelled check (detail)\n[fail] broken check: unusable\n"
	if out.String() != want {
		t.Errorf("checklist = %q, want %q", out.String(), want)
	}
}

// errUnusable is a fixed error for the checklist formatting assertion above.
var errUnusable = errStub("unusable")

type errStub string

func (e errStub) Error() string { return string(e) }

func TestCmdSetupCheckReportsConvergence(t *testing.T) {
	p := newInproc(t)
	p.hostConfig(t, "\n[provision.fedora]\npackages = [\"make\"]\n")
	t.Setenv("REXEC_TEST_RPM_OUT", "make\n")

	if code := run([]string{"setup", "--check"}); code != 0 {
		t.Fatalf("exit status = %d, want 0", code)
	}
	stdout, _ := p.output()
	for _, want := range []string{"host " + fakeHost + ":", "already installed: make", "converged"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("setup output = %q, want it to contain %q", stdout, want)
		}
	}
	if strings.Contains(p.sshCommands(t), "sudo") {
		t.Errorf("--check attempted a privileged command: %q", p.sshCommands(t))
	}
}

func TestCmdSetupCheckReportsDrift(t *testing.T) {
	for _, tc := range []struct {
		name    string
		extra   string
		wantOut string
	}{
		{
			name:    "missing package",
			extra:   "\n[provision.fedora]\npackages = [\"absent-package\"]\n",
			wantOut: "install packages: absent-package",
		},
		{
			name:    "missing tool with installed packages",
			extra:   "\n[provision.fedora]\npackages = [\"make\"]\n\n[provision.tools.absent-tool]\nprobe = \"false\"\n",
			wantOut: "missing tools: absent-tool",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newInproc(t)
			p.hostConfig(t, tc.extra)
			t.Setenv("REXEC_TEST_RPM_OUT", "make\n")

			if code := run([]string{"setup", "--check"}); code != exitSetupDrift {
				t.Errorf("exit status = %d, want %d (exitSetupDrift)", code, exitSetupDrift)
			}
			stdout, _ := p.output()
			for _, want := range []string{tc.wantOut, "drift: `rexec setup` would change this host"} {
				if !strings.Contains(stdout, want) {
					t.Errorf("setup output = %q, want it to contain %q", stdout, want)
				}
			}
			if strings.Contains(p.sshCommands(t), "sudo") {
				t.Errorf("--check attempted a privileged command: %q", p.sshCommands(t))
			}
		})
	}
}

func TestCmdSetupUpgradeListsTheDeclaredBaseline(t *testing.T) {
	p := newInproc(t)
	p.hostConfig(t, "\n[provision.fedora]\npackages = [\"make\"]\n")
	t.Setenv("REXEC_TEST_RPM_OUT", "make\n")

	if code := run([]string{"setup", "--upgrade"}); code != 0 {
		t.Fatalf("exit status = %d, want 0", code)
	}
	stdout, _ := p.output()
	if !strings.Contains(stdout, "upgrade packages: make") {
		t.Errorf("setup output = %q, want the upgrade plan", stdout)
	}
	if !strings.Contains(stdout, "[ok] package make: installed") {
		t.Errorf("setup output = %q, want the verification result", stdout)
	}
	if !strings.Contains(stdout, fakeHost+" is converged") {
		t.Errorf("setup output = %q, want the converged verdict", stdout)
	}
	if !strings.Contains(p.sshCommands(t), "dnf") {
		t.Errorf("ssh log = %q, want the upgrade to have been applied", p.sshCommands(t))
	}
}

// Convergence that leaves a declared requirement unmet is a configuration gap,
// not a failed operation, so it gets its own exit status.
func TestCmdSetupReportsUnsatisfiedRequirements(t *testing.T) {
	for _, tc := range []struct {
		name    string
		extra   string
		wantOut string
	}{
		{
			name:    "a tool with no install recipe",
			extra:   "\n[provision.tools.absent-tool]\nprobe = \"false\"\n",
			wantOut: "declared tools are still absent",
		},
		{
			name:    "a package the install did not provide",
			extra:   "\n[provision.fedora]\npackages = [\"absent-package\"]\n",
			wantOut: "[fail] package absent-package: not installed",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newInproc(t)
			p.hostConfig(t, tc.extra)

			if code := run([]string{"setup"}); code != exitSetupUnsatisfied {
				t.Errorf("exit status = %d, want %d (exitSetupUnsatisfied)", code, exitSetupUnsatisfied)
			}
			stdout, stderr := p.output()
			if !strings.Contains(stdout+stderr, tc.wantOut) {
				t.Errorf("setup output = %q / %q, want it to contain %q", stdout, stderr, tc.wantOut)
			}
		})
	}
}

func TestCmdSetupRefusesWhenProvisioningIsDisabled(t *testing.T) {
	p := newInproc(t)
	p.hostConfig(t, "\n[provision]\nenabled = false\n")

	if code := run([]string{"setup"}); code != remote.ExitClientFailure {
		t.Errorf("exit status = %d, want %d (ExitClientFailure)", code, remote.ExitClientFailure)
	}
	_, stderr := p.output()
	if !strings.Contains(stderr, "provisioning is disabled") {
		t.Errorf("stderr = %q, want the disabled-provisioning diagnostic", stderr)
	}
	if got := p.sshCommands(t); got != "" {
		t.Errorf("a disabled setup contacted the host: %q", got)
	}
}

func TestCmdSetupRequiresAReachableHost(t *testing.T) {
	newInproc(t)
	t.Setenv("REXEC_TEST_SSH_FAIL", "1")

	if code := run([]string{"setup"}); code != remote.ExitRemoteUnavailable {
		t.Errorf("exit status = %d, want %d (ExitRemoteUnavailable)", code, remote.ExitRemoteUnavailable)
	}
}

func TestCmdSetupRefusesAnUnsupportedHost(t *testing.T) {
	p := newInproc(t)
	t.Setenv("REXEC_TEST_OS_ID", "arch")

	if code := run([]string{"setup"}); code != remote.ExitClientFailure {
		t.Errorf("exit status = %d, want %d (ExitClientFailure)", code, remote.ExitClientFailure)
	}
	_, stderr := p.output()
	if !strings.Contains(stderr, "arch") {
		t.Errorf("stderr = %q, want the detected distribution named", stderr)
	}
}

// Setup on a Debian host plans with the Debian provider, and packages declared
// for another family are reported as skipped rather than silently dropped.
func TestCmdSetupUsesTheDetectedFamily(t *testing.T) {
	p := newInproc(t)
	t.Setenv("REXEC_TEST_OS_ID", "debian")
	t.Setenv("REXEC_TEST_DPKG_OUT", "build-essential installed\n")
	p.hostConfig(t, "\n[provision.fedora]\npackages = [\"gcc-c++\"]\n\n[provision.debian]\npackages = [\"build-essential\"]\n")

	if code := run([]string{"setup", "--check"}); code != 0 {
		stdout, stderr := p.output()
		t.Fatalf("exit status = %d, want 0 (converged)\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}
	stdout, _ := p.output()
	for _, want := range []string{"debian family", "not applicable on this host family: gcc-c++", "converged"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("setup report = %q, want a line containing %q", stdout, want)
		}
	}
}

func TestCmdSetupReportsAFailedApply(t *testing.T) {
	// A package is missing, so Apply issues the install that dnf then fails.
	p := newInproc(t)
	p.hostConfig(t, "\n[provision.fedora]\npackages = [\"absent-package\"]\n")
	t.Setenv("REXEC_TEST_DNF_EXIT", "1")

	if code := run([]string{"setup"}); code != remote.ExitClientFailure {
		t.Errorf("exit status = %d, want %d (ExitClientFailure)", code, remote.ExitClientFailure)
	}
}

func TestPrintPlanOmitsEmptySections(t *testing.T) {
	var out strings.Builder

	printPlan(&out, "worker", provision.Plan{
		OS:                provision.OSInfo{ID: "fedora", VersionID: "42", PrettyName: "Fedora Linux 42"},
		MissingPackages:   []string{"make", "gcc"},
		SatisfiedPackages: []string{"rsync"},
		Directories:       []string{"/srv/state"},
	})

	got := out.String()
	for _, want := range []string{
		"host worker: ",
		"  install packages: make, gcc\n",
		"  already installed: rsync\n",
		"  directories: /srv/state\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("plan = %q, want it to contain %q", got, want)
		}
	}
	for _, unwanted := range []string{"upgrade packages", "missing tools", "present tools"} {
		if strings.Contains(got, unwanted) {
			t.Errorf("plan = %q, want no %q section for an empty list", got, unwanted)
		}
	}
}

// doctor degrades rather than aborts: with only ssh available, every check that
// depends on a missing local or remote tool reports its own failure and the run
// still reaches a verdict.
func TestCmdDoctorReportsEachFailedCheck(t *testing.T) {
	p := newInproc(t)
	p.hostConfig(t, "\n[provision]\nenabled = false\n")
	restrictPATH(t)

	if code := run([]string{"doctor"}); code != remote.ExitClientFailure {
		t.Errorf("exit status = %d, want %d (ExitClientFailure)", code, remote.ExitClientFailure)
	}
	stdout, _ := p.output()
	for _, want := range []string{
		"[fail] rsync available locally",
		"[fail] rsync available on " + fakeHost + ": not found",
		"[fail] remote state and cache directories exist",
		"[fail] remote state root writable",
		"[fail] remote disk space for",
		"[fail] remote arch",
		"[fail] remote logical CPUs",
		"\nnot ready\n",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("doctor report = %q, want a line containing %q", stdout, want)
		}
	}
}

// A connection lost partway through leaves the earlier answers in the report and
// marks the rest as failures, rather than discarding what was already learned.
func TestCmdDoctorReportsALostConnection(t *testing.T) {
	p := newInproc(t)
	t.Setenv("REXEC_TEST_SSH_FAIL_MATCH", "command*")

	if code := run([]string{"doctor"}); code != remote.ExitClientFailure {
		t.Errorf("exit status = %d, want %d (ExitClientFailure)", code, remote.ExitClientFailure)
	}
	stdout, _ := p.output()
	if !strings.Contains(stdout, "[ok] ssh host "+fakeHost+" reachable") {
		t.Errorf("doctor report = %q, want the checks made before the loss", stdout)
	}
	if !strings.Contains(stdout, "[fail] rsync available on "+fakeHost+": ") {
		t.Errorf("doctor report = %q, want the transport failure reported per check", stdout)
	}
}

// A remote layout that cannot be resolved skips the checks that depend on it
// instead of reporting each of them as an independent failure.
func TestCmdDoctorSkipsChecksThatDependOnTheLayout(t *testing.T) {
	p := newInproc(t)
	t.Setenv("REXEC_TEST_BAD_HOME", "1")

	if code := run([]string{"doctor"}); code != remote.ExitClientFailure {
		t.Errorf("exit status = %d, want %d (ExitClientFailure)", code, remote.ExitClientFailure)
	}
	stdout, _ := p.output()
	if !strings.Contains(stdout, "[fail] resolve remote layout") {
		t.Errorf("doctor report = %q, want the layout failure", stdout)
	}
	if !strings.Contains(stdout, "[skip] remaining remote checks") {
		t.Errorf("doctor report = %q, want the dependent checks skipped", stdout)
	}
}

// An undeclarable requirement is rejected before any remote command is built,
// by both the report and the command that would act on it.
func TestInvalidProvisioningDeclarationIsRejected(t *testing.T) {
	for _, declaration := range []struct {
		name  string
		extra string
		want  string
	}{
		{name: "package", extra: "\n[provision.fedora]\npackages = [\"bad;name\"]\n", want: "bad;name"},
		{name: "probe", extra: "\n[provision.tools.uv]\nprobe = \"touch /tmp/pwned; uv --version\"\n", want: "probe"},
	} {
		for _, args := range [][]string{{"setup"}, {"doctor"}} {
			t.Run(declaration.name+"/"+args[0], func(t *testing.T) {
				p := newInproc(t)
				p.hostConfig(t, declaration.extra)

				if code := run(args); code != remote.ExitClientFailure {
					t.Errorf("exit status = %d, want %d (ExitClientFailure)", code, remote.ExitClientFailure)
				}
				stdout, stderr := p.output()
				if !strings.Contains(stdout+stderr, declaration.want) {
					t.Errorf("output = %q / %q, want the offending declaration named", stdout, stderr)
				}
				if got := p.sshCommands(t); got != "" {
					t.Errorf("an invalid declaration contacted the host: %q", got)
				}
			})
		}
	}
}

func TestManagementPreflightCancellationIsClientFailure(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  func(context.Context, *app) (int, error)
	}{
		{name: "sync", run: func(ctx context.Context, a *app) (int, error) {
			return syncWorkspace(ctx, a, invocation{}, nil)
		}},
		{name: "clean", run: func(ctx context.Context, a *app) (int, error) {
			return cleanWorkspace(ctx, a, invocation{}, nil)
		}},
		{name: "setup", run: func(ctx context.Context, a *app) (int, error) {
			return setupHost(ctx, a, invocation{}, nil)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newInproc(t)
			a := newTestApp(t)
			ctx, cancel := context.WithCancel(context.Background())
			cancel()

			code, err := tc.run(ctx, a)
			if code != remote.ExitClientFailure {
				t.Errorf("exit status = %d, want %d (ExitClientFailure)", code, remote.ExitClientFailure)
			}
			if err == nil || !strings.Contains(err.Error(), "interrupted during preflight") {
				t.Errorf("error = %v, want preflight interruption", err)
			}
			if got := p.sshCommands(t); got != "" {
				t.Errorf("cancelled management command contacted the host: %q", got)
			}
		})
	}
}

// The locking commands share one lock helper, so a lock path that cannot be
// resolved must fail the command rather than proceed unserialized.
func TestCmdSyncRequiresAResolvableLockPath(t *testing.T) {
	p := newInproc(t)
	t.Setenv("HOME", "")
	t.Setenv("XDG_CACHE_HOME", "")

	if code := run([]string{"sync"}); code != remote.ExitClientFailure {
		t.Errorf("exit status = %d, want %d (ExitClientFailure)", code, remote.ExitClientFailure)
	}
	if strings.Contains(p.rsyncCommands(t), "--delete") {
		t.Errorf("synchronization started without the workspace lock: %q", p.rsyncCommands(t))
	}
}

func TestCmdSyncReportsDirectoryCreationFailure(t *testing.T) {
	p := newInproc(t)
	t.Setenv("REXEC_TEST_SSH_FAIL_MATCH", "mkdir*")

	// The failure is a control operation before the command exists, so it is a
	// client failure and not the "completion is unknown" status (finding #8).
	if code := run([]string{"sync"}); code != remote.ExitClientFailure {
		t.Errorf("exit status = %d, want %d (ExitClientFailure)", code, remote.ExitClientFailure)
	}
	if strings.Contains(p.rsyncCommands(t), "--delete") {
		t.Errorf("synchronization started without a remote layout: %q", p.rsyncCommands(t))
	}
}

func TestCmdCleanReportsFailures(t *testing.T) {
	for _, tc := range []struct {
		name     string
		env      map[string]string
		wantCode int
	}{
		{
			name:     "unusable remote layout",
			env:      map[string]string{"REXEC_TEST_BAD_HOME": "1"},
			wantCode: remote.ExitClientFailure,
		},
		{
			name:     "connection lost during removal",
			env:      map[string]string{"REXEC_TEST_SSH_FAIL_MATCH": "*rexec-remove*"},
			wantCode: remote.ExitClientFailure,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			newInproc(t)
			for name, value := range tc.env {
				t.Setenv(name, value)
			}

			if code := run([]string{"clean", "--all"}); code != tc.wantCode {
				t.Errorf("exit status = %d, want %d", code, tc.wantCode)
			}
		})
	}
}

// An unattended `rexec setup` must not allocate a tty: with no terminal behind
// stdin there is nobody to answer a sudo prompt, and internal/provision's
// non-interactive path fails fast instead of blocking forever (spec §27.6).
// With a terminal, the tty is what gives sudo somewhere to prompt (spec §6.3.2).
func TestCmdSetupRequestsATTYOnlyForAnInteractiveStdin(t *testing.T) {
	for _, tc := range []struct {
		name     string
		terminal bool
		wantTTY  bool
		args     []string
	}{
		{name: "terminal", terminal: true, wantTTY: true, args: []string{"setup"}},
		{name: "pipe", args: []string{"setup"}},
		// --check never mutates, so it can never prompt: a terminal must not turn
		// a read-only report into an interactive session.
		{name: "check with terminal", terminal: true, args: []string{"setup", "--check"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newInproc(t)
			p.hostConfig(t, "\n[provision.fedora]\npackages = [\"make\"]\n")
			t.Setenv("REXEC_TEST_RPM_OUT", "make\n")
			if tc.terminal {
				terminalStdin(t)
			}

			if code := run(tc.args); code != 0 {
				t.Fatalf("exit status = %d, want 0", code)
			}

			argvs := p.sshArgvs(t)
			if argvs == "" {
				t.Fatal("no ssh invocation was recorded")
			}
			gotTTY := false
			for line := range strings.SplitSeq(strings.TrimSpace(argvs), "\n") {
				if strings.HasPrefix(line, "-t ") {
					gotTTY = true
				}
			}
			if gotTTY != tc.wantTTY {
				t.Errorf("ssh argv %q: tty requested = %v, want %v", argvs, gotTTY, tc.wantTTY)
			}
		})
	}
}

// Setup's interactivity decision is what internal/provision turns into `sudo -n`
// or a plain sudo, so the privileged command itself must follow stdin.
func TestCmdSetupSudoInteractivityFollowsStdin(t *testing.T) {
	for _, tc := range []struct {
		name     string
		terminal bool
		wantNoN  bool
	}{
		{name: "terminal keeps the prompt", terminal: true, wantNoN: true},
		{name: "pipe fails fast instead of prompting"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newInproc(t)
			p.hostConfig(t, "\n[provision.fedora]\npackages = [\"absent-package\"]\n")
			if tc.terminal {
				terminalStdin(t)
			}

			// The fake host reports the package still absent after the install,
			// which is the unsatisfied-requirement report; the privileged command
			// this test is about has been issued by then.
			if code := run([]string{"setup"}); code != exitSetupUnsatisfied {
				t.Fatalf("exit status = %d, want %d", code, exitSetupUnsatisfied)
			}

			var sudo string
			for line := range strings.SplitSeq(strings.TrimSpace(p.sshCommands(t)), "\n") {
				if strings.Contains(line, "sudo") {
					sudo = line
					break
				}
			}
			if sudo == "" {
				t.Fatalf("ssh log = %q, want a privileged command", p.sshCommands(t))
			}
			// internal/provision owns the -n guarantee; rexec owns the flag that
			// decides it.
			if interactive := !strings.Contains(sudo, "-n"); interactive != tc.wantNoN {
				t.Errorf("privileged command %q: interactive sudo = %v, want %v", sudo, interactive, tc.wantNoN)
			}
		})
	}
}

// Every management subcommand leaves diagnostics behind, which is exactly what
// spec §19.2's "why did that fail on that machine" case needs.
func TestManagementSubcommandsAreRecorded(t *testing.T) {
	for _, tc := range []struct {
		name     string
		args     []string
		wantMode string
	}{
		{name: "sync", args: []string{"sync"}, wantMode: runlog.ModeSync},
		{name: "clean", args: []string{"clean", "--all"}, wantMode: runlog.ModeClean},
		{name: "setup", args: []string{"setup", "--check"}, wantMode: runlog.ModeSetup},
		{name: "doctor", args: []string{"doctor"}, wantMode: runlog.ModeDoctor},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newInproc(t)

			if code := run(tc.args); code != 0 {
				t.Fatalf("exit status = %d, want 0", code)
			}

			records := readHistory(t, p)
			if len(records) != 1 {
				t.Fatalf("history holds %d records, want 1: %+v", len(records), records)
			}
			rec := records[0]
			if rec.Mode != tc.wantMode {
				t.Errorf("mode = %q, want %q", rec.Mode, tc.wantMode)
			}
			if rec.ExitCode != 0 || rec.FailureKind != "" {
				t.Errorf("record = %+v, want a clean outcome", rec)
			}
			if rec.WorkspaceID == "" || rec.Timestamp == "" || rec.Version == "" {
				t.Errorf("record is missing identity fields: %+v", rec)
			}
			if len(rec.Argv) < 2 || rec.Argv[0] != "rexec" || rec.Argv[1] != tc.args[0] {
				t.Errorf("argv = %q, want it to name the subcommand", rec.Argv)
			}

			data, err := os.ReadFile(filepath.Join(p.repo, runlog.DirName, runlog.DiagnosticsName)) // #nosec G304 -- test sandbox path.
			if err != nil {
				t.Fatalf("read diagnostics.log: %v", err)
			}
			if !strings.Contains(string(data), "level=DEBUG") {
				t.Errorf("diagnostics.log = %q, want debug diagnostics for the subcommand", data)
			}
		})
	}
}

// A failed management subcommand is recorded with the classification the caller
// saw, so the log distinguishes "the host was down" from "the command worked".
func TestManagementSubcommandRecordsFailureKind(t *testing.T) {
	p := newInproc(t)
	t.Setenv("REXEC_TEST_SSH_FAIL", "1")

	if code := run([]string{"sync"}); code == 0 {
		t.Fatal("sync against an unavailable host succeeded")
	}

	records := readHistory(t, p)
	if len(records) != 1 {
		t.Fatalf("history holds %d records, want 1", len(records))
	}
	if got := records[0].FailureKind; got != "remote-unavailable" {
		t.Errorf("failure_kind = %q, want %q", got, "remote-unavailable")
	}
}

// A management subcommand's record must not carry flag values: the log lives in
// a working tree and a forwarded value is the caller's business, not the log's.
func TestManageArgvCarriesNoFlagValues(t *testing.T) {
	t.Parallel()

	inv := invocation{
		sub:    "clean",
		action: "",
		opts:   options{cleanAll: true, noWait: true, env: []string{"TOKEN=secret"}},
	}
	got := manageArgv(inv)
	want := []string{"rexec", "clean", "--all", "--no-wait"}
	if !slices.Equal(got, want) {
		t.Errorf("manageArgv() = %q, want %q", got, want)
	}
}

// holdWorkspaceLock takes the legacy management workspace lock for the rest of
// the test, so the subcommand under test observes a busy workspace. flock is
// held per open file description, so a second acquisition from this same
// process is refused exactly as another process's would be.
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
