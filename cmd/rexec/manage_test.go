package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/L3DigitalNet/rexec/internal/config"
	"github.com/L3DigitalNet/rexec/internal/provision"
	"github.com/L3DigitalNet/rexec/internal/runlog"
	"github.com/L3DigitalNet/rexec/internal/worker"
)

// Management and privilege-boundary proof (PV-T5-001).
//
// Every case here drives the real dispatcher through run(), so what is asserted
// is the observable behavior of a whole invocation: which remote commands were
// issued, which worker paths were removed, what the report said, and what the
// worker store looked like afterwards. The worker protocol is answered by the
// in-process fixture from run_test.go, while everything the management commands
// do outside that protocol — package queries, privileged apt invocations,
// storage and residue probes, removals — travels through the fake ssh script
// and is therefore visible in its log.
//
// The negative controls are the point of most of these tests: a remedy that
// would create a file if it were ever executed, a live-owned residue directory
// that must survive reclamation, missing tools that doctor must not install,
// and a worker below the capacity floor that must not reach apt.

// debianWorker points the fake host's /etc/os-release at Debian, which is the
// only family schema 1 declares packages for.
func debianWorker(t *testing.T, installed ...string) {
	t.Helper()
	t.Setenv("REXEC_TEST_OS_ID", "debian")
	var b strings.Builder
	for _, pkg := range installed {
		b.WriteString(pkg + " installed\n")
	}
	t.Setenv("REXEC_TEST_DPKG_OUT", b.String())
}

// baselineDebianWorker is a Debian worker that already carries the compiled
// package baseline, which is what a repository declaring no [provision.debian]
// packages now expects to find.
//
// Tests about tools, requirements or residue use this so the baseline stays
// converged and never becomes the subject of the assertion. A test that is
// genuinely about "converge nothing" declares `packages = []` in its root
// configuration instead, which is a different statement: an empty declared list
// replaces the baseline rather than expecting it.
func baselineDebianWorker(t *testing.T) {
	t.Helper()
	debianWorker(t, config.DefaultDebianPackages...)
}

// workerDirs creates the owned roots the fixture reports, so the storage and
// residue probes have a real filesystem to measure.
func workerDirs(t *testing.T, w *fakeWorker) {
	t.Helper()
	for _, dir := range []string{w.layout.Workspaces, w.layout.Scratch, w.layout.Tools, w.layout.Receipts, w.layout.Cache, w.layout.Temp} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatalf("create worker root %s: %v", dir, err)
		}
	}
}

// residue creates one inactive install directory. The trailing PID is what the
// worker's transaction names its work directory with, and it is the only
// evidence a client has for distinguishing a live owner from an orphan.
func residue(t *testing.T, w *fakeWorker, name string) string {
	t.Helper()
	dir := filepath.Join(w.layout.Temp, name)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatalf("create residue %s: %v", dir, err)
	}
	return dir
}

const orphanResidue = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef.999999"

// liveResidue names its owner as this test process, which is by construction
// alive, so `kill -0` succeeds and the directory must never be reclaimed.
func liveResidue() string {
	return "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210." + strconv.Itoa(os.Getpid())
}

// userLevelConfig is a surviving v0.1 user-level file whose values are all
// distinctive strings, so "no value from this file appears" can be asserted
// without colliding with a temporary directory name or a byte count.
const userLevelConfig = "[default]\nhost = \"user-level-host.invalid\"\n" +
	"remote_state_root = \"/srv/user-level-state-marker\"\n"

var userLevelMarkers = []string{"user-level-host.invalid", "user-level-state-marker"}

// userConfigBytes returns the surviving v0.1 user-level configuration the
// harness seeds, which several tests use to prove nothing writes to it.
func userConfigBytes(t *testing.T, p *inproc) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(p.config, "rexec", "config.toml")) // #nosec G304 -- test sandbox path.
	if err != nil {
		t.Fatalf("read seeded user configuration: %v", err)
	}
	return string(data)
}

// ---- config show and config init ----

func TestConfigShowRendersEffectiveConfigurationWithoutMutating(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "\n[execution]\njobs = 12\n")

	if code := run([]string{"config", "show"}); code != 0 {
		t.Fatalf("exit status = %d, want 0", code)
	}
	stdout, _ := p.output()
	for _, want := range []string{
		"schema = 1 (file)",
		"remote.host = " + fakeHost + " (file)",
		"execution.jobs = 12 (file)",
		"ssh.connect_timeout_seconds = 1 (file)",
		"sync.max_passes = 3 (default)",
		"logging.enabled = true (default)",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("config show = %q, want a line containing %q", stdout, want)
		}
	}
	if got := p.sshCommands(t); got != "" {
		t.Errorf("config show contacted the worker: %q", got)
	}
}

func TestConfigShowReportsAdditivePackageProvenance(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "\n[provision.debian]\nadditional_packages = [\"extra-dev\", \"rsync\"]\n")
	if code := run([]string{"config", "show"}); code != 0 {
		stdout, stderr := p.output()
		t.Fatalf("run(config show) = %d, want 0\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}
	stdout, _ := p.output()
	for _, want := range []string{
		"provision.debian.packages = rsync,git,",
		"extra-dev (default+file)",
		"provision.debian.additional_packages = extra-dev,rsync (file)",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("run(config show) output = %q, want %q", stdout, want)
		}
	}
}

// DR-001 makes the root file plus compiled defaults the whole of effective
// configuration, so a user-level file may not contribute one value.
func TestConfigShowContributesNothingFromAUserLevelFile(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "")
	p.writeConfig(t, userLevelConfig)

	if code := run([]string{"config", "show"}); code != 0 {
		t.Fatalf("exit status = %d, want 0", code)
	}
	stdout, _ := p.output()
	for _, unwanted := range userLevelMarkers {
		if strings.Contains(stdout, unwanted) {
			t.Errorf("config show = %q, want no user-level value %q", stdout, unwanted)
		}
	}
}

func TestConfigInitWritesOnlyTheRootConfiguration(t *testing.T) {
	p := newInproc(t)
	// The sandbox carries a surviving v0.1 user-level file. `config init` writes
	// exactly one file, so that one must be byte-identical afterwards.
	before := userConfigBytes(t, p)

	if code := run([]string{"config", "init"}); code != 0 {
		t.Fatalf("exit status = %d, want 0", code)
	}
	root := filepath.Join(p.repo, config.RootFileName)
	if _, err := os.Stat(root); err != nil {
		t.Fatalf("stat %s: %v", root, err)
	}
	if userConfigBytes(t, p) != before {
		t.Error("config init modified the surviving user-level configuration")
	}

	// The template must be a document this release's own parser accepts:
	// scaffolding that rexec rejects is worse than no scaffolding.
	if _, err := config.LoadRoot(p.repo); err != nil {
		t.Errorf("the written template does not load: %v", err)
	}
}

func TestConfigInitReplacesOnlyWithForce(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "")

	if code := run([]string{"config", "init"}); code == 0 {
		t.Error("config init replaced an existing root configuration without --force")
	}
	if code := run([]string{"config", "init", "--force"}); code != 0 {
		t.Errorf("config init --force exit status = %d, want 0", code)
	}
}

// ---- doctor ----

func TestDoctorReportsAReadyWorker(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "\n[provision.debian]\npackages = [\"rsync\"]\n")
	w := installFakeWorker(t)
	workerDirs(t, w)
	debianWorker(t, "rsync")

	if code := run([]string{"doctor"}); code != 0 {
		stdout, stderr := p.output()
		t.Fatalf("exit status = %d, want 0\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}
	stdout, _ := p.output()
	for _, want := range []string{
		"[ok] git available locally",
		"[ok] root configuration",
		"[ok] worker " + fakeHost + " reachable",
		"[ok] worker baseline compatible",
		"[ok] worker roots reported",
		"[ok] storage on the worker tool volume",
		"[ok] declared debian packages installed",
		"remote git metadata is absent",
		"\nready\n",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("doctor report = %q, want a line containing %q", stdout, want)
		}
	}
}

// FR-029 narrows FR-015: with the opt-in on, the present-context doctor line
// must state the replacement-versus-in-place distinction, the blast radius
// (this repository's workspaces only), which attributes are repaired and
// which are not, and the per-client recovery — never offering removal of the
// context reference as a repair, or `clean --all` alone as the metadata-drift
// remedy (D-010).
func TestDoctorPresentContextLineStatesTheNarrowedBoundary(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "\n[provision.debian]\npackages = [\"rsync\"]\n\n[sync]\ngit_context = true\n")
	w := installFakeWorker(t)
	workerDirs(t, w)
	debianWorker(t, "rsync")

	if code := run([]string{"doctor"}); code != 0 {
		stdout, stderr := p.output()
		t.Fatalf("exit status = %d, want 0\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}
	stdout, _ := p.output()
	for _, want := range []string{
		"remote git metadata is present",
		"replaces a file",
		"discarded on the next sync",
		"share that context's object store by hardlink",
		"never another repository's context, never your local checkout",
		"content or mode difference is repaired",
		"modification-time-only or ownership-only difference is repaired by no materialization",
		"re-materializing that workspace with a current client",
		"rexec clean --all for a released pre-v0.6.0 client",
		"context reference by rexec reclaim",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("doctor report = %q, want a line containing %q", stdout, want)
		}
	}
}

// The compiled Debian baseline is rexec's own expectation about a worker, not a
// statement the repository made, so a worker of another family makes it
// inapplicable rather than wrong. A declared list is the opposite: the
// repository named those packages, so a worker that cannot provide them is a
// readiness failure. Both directions are pinned here because collapsing them
// would either make doctor permanently "not ready" on a non-Debian worker for
// every repository that declares no packages, or silently swallow a genuine
// contract violation.
func TestDoctorSeparatesTheDebianBaselineFromADeclaredPackageList(t *testing.T) {
	for _, tc := range []struct {
		name     string
		config   string
		wantCode int
		wantLine string
	}{
		{
			name:     "defaulted baseline",
			config:   "",
			wantCode: 0,
			wantLine: "[skip] Debian baseline packages not applicable on fedora",
		},
		{
			name:     "declared list",
			config:   "\n[provision.debian]\npackages = [\"rsync\"]\n",
			wantCode: statusClientOrCancelled,
			wantLine: "[fail] declared [provision.debian] packages need a Debian worker, but fedora was detected",
		},
		{
			name:     "additional list",
			config:   "\n[provision.debian]\nadditional_packages = [\"extra-dev\"]\n",
			wantCode: statusClientOrCancelled,
			wantLine: "[fail] declared [provision.debian] packages need a Debian worker, but fedora was detected",
		},
		{
			// An explicitly empty list is a declaration that nothing converges,
			// so no family question arises at all.
			name:     "declared empty list",
			config:   "\n[provision.debian]\npackages = []\n",
			wantCode: 0,
			wantLine: "[ok] declared debian packages: none",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newInproc(t)
			p.rootConfig(t, tc.config)
			w := installFakeWorker(t)
			workerDirs(t, w)
			// The fake host reports Fedora unless a test redirects it, which is
			// exactly the non-Debian worker this case needs.

			if code := run([]string{"doctor"}); code != tc.wantCode {
				stdout, stderr := p.output()
				t.Fatalf("exit status = %d, want %d\nstdout: %s\nstderr: %s", code, tc.wantCode, stdout, stderr)
			}
			stdout, _ := p.output()
			if !strings.Contains(stdout, tc.wantLine) {
				t.Errorf("doctor report = %q, want a line containing %q", stdout, tc.wantLine)
			}
		})
	}
}

// FR-003: an existing user-level file is reported so a migrating user knows it
// is still on disk, and reported as inactive so nobody believes it is read.
func TestDoctorReportsAUserConfigurationAsPresentButInactive(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "")
	p.writeConfig(t, userLevelConfig)
	w := installFakeWorker(t)
	workerDirs(t, w)
	debianWorker(t)

	run([]string{"doctor"})
	stdout, _ := p.output()
	if !strings.Contains(stdout, "present but inactive") {
		t.Errorf("doctor report = %q, want the inactive user-configuration line", stdout)
	}
	for _, unwanted := range userLevelMarkers {
		if strings.Contains(stdout, unwanted) {
			t.Errorf("doctor report = %q, want no user-level value %q", stdout, unwanted)
		}
	}
}

// Missing tools and unrelated package or residue drift do not authorize repair.
func TestDoctorMissingToolsMutatesNothing(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "\n[tools]\ngo = \"1.26.5\"\n\n[provision.debian]\npackages = [\"cmake\"]\n")
	w := installFakeWorker(t)
	workerDirs(t, w)
	debianWorker(t)
	orphan := residue(t, w, orphanResidue)

	run([]string{"doctor"})
	commands := p.sshCommands(t)
	for _, forbidden := range []string{"sudo", "apt-get", "rm -rf", "mkdir", "mise"} {
		if strings.Contains(commands, forbidden) {
			t.Errorf("doctor issued %q: %s", forbidden, commands)
		}
	}
	if w.coldInstalls() != 0 {
		t.Errorf("doctor performed %d cold installs, want 0", w.coldInstalls())
	}
	if _, err := os.Stat(orphan); err != nil {
		t.Errorf("doctor removed inactive residue: %v", err)
	}
}

func TestDoctorRepairsRejectedToolsAndKeepsMissingToolsAbsent(t *testing.T) {
	for _, tc := range []struct {
		name                                    string
		args                                    []string
		failRepair, missing, warm, incompatible bool
		wantCode, wantInstalls                  int
	}{
		{name: "damaged", args: []string{"doctor"}, wantInstalls: 1},
		{name: "missing_sibling", args: []string{"doctor"}, missing: true, wantCode: statusClientOrCancelled, wantInstalls: 1},
		{name: "failed_repair", args: []string{"doctor"}, failRepair: true, wantCode: statusClientOrCancelled},
		{name: "warm", args: []string{"doctor"}, warm: true},
		{name: "setup_check", args: []string{"setup", "--check"}, wantCode: statusCheckDrift},
		{name: "incompatible", args: []string{"doctor"}, incompatible: true, wantCode: statusClientOrCancelled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newInproc(t)
			tools := "\n[tools]\ngo = \"1.26.5\"\n"
			if tc.missing {
				tools += "node = \"22.0.0\"\n"
			}
			p.rootConfig(t, tools)
			w := installFakeWorker(t)
			workerDirs(t, w)
			baselineDebianWorker(t)
			rc, err := newRunContext()
			if err != nil {
				t.Fatal(err)
			}
			view, err := rc.openWorker(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			req, err := rc.toolRequest(view)
			if err != nil {
				t.Fatal(err)
			}
			for _, id := range req.Identities {
				if id.Name == "go" {
					w.receipts[id.Digest()] = "bm90LWpzb24="
				}
			}
			if tc.warm {
				if _, err := rc.converger(view).Converge(context.Background(), req); err != nil {
					t.Fatal(err)
				}
			}
			before := w.coldInstalls()
			w.ops = nil
			w.abortConverge = tc.failRepair
			if tc.incompatible {
				w.compatOverrides = map[string]string{"mise_version": "2020.1.1"}
			}
			code := run(tc.args)
			stdout, stderr := p.output()
			if code != tc.wantCode {
				t.Errorf("run(%v) = %d, want %d\n%s\n%s", tc.args, code, tc.wantCode, stdout, stderr)
			}
			if got := w.coldInstalls() - before; got != tc.wantInstalls {
				t.Errorf("run(%v) installs = %d, want %d", tc.args, got, tc.wantInstalls)
			}
			if tc.name == "damaged" || tc.missing {
				for _, want := range []string{"repairing declared tool", "declared tool repair succeeded"} {
					if !strings.Contains(stdout, want) {
						t.Errorf("doctor output = %q, want %q", stdout, want)
					}
				}
			}
			if tc.failRepair && !strings.Contains(stdout, "declared tool repair failed") {
				t.Errorf("doctor output = %q, want failed repair report", stdout)
			}
			if (tc.warm || tc.incompatible || tc.name == "setup_check") && w.sawOp("converge") {
				t.Errorf("run(%v) attempted forbidden convergence", tc.args)
			}
		})
	}
}

// FR-013 and FR-015 of the worker specification: every ownership category is
// sized, the capacity floor is named, and residue is classified by owner
// without being touched.
func TestDoctorReportsStorageCategoriesAndResidueOwnership(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "")
	w := installFakeWorker(t)
	workerDirs(t, w)
	debianWorker(t)
	residue(t, w, orphanResidue)
	residue(t, w, liveResidue())

	run([]string{"doctor"})
	stdout, _ := p.output()
	for _, want := range []string{
		"workspaces",
		"tools",
		"receipts",
		"caches",
		"residue",
		"5.0 GiB",
		"1 orphan",
		"1 with a live owner",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("doctor report = %q, want a storage line containing %q", stdout, want)
		}
	}
}

// doctor degrades rather than aborts: a missing local prerequisite is reported
// as its own failed check and the run still reaches a verdict, because a partial
// report is what tells the user which half of the environment is broken.
func TestDoctorReportsEachFailedCheckAndStillConcludes(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "")
	w := installFakeWorker(t)
	workerDirs(t, w)
	restrictPATH(t)

	if code := run([]string{"doctor"}); code != statusClientOrCancelled {
		t.Errorf("exit status = %d, want %d (not ready)", code, statusClientOrCancelled)
	}
	stdout, _ := p.output()
	for _, want := range []string{"[fail] rsync available locally", "\nnot ready\n"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("doctor report = %q, want a line containing %q", stdout, want)
		}
	}
}

// FR-014: a remedy is display text. The remedy below would create a file if any
// code path ever handed it to a shell, and that file is the canary.
func TestDoctorDisplaysRemediesWithoutExecutingThem(t *testing.T) {
	p := newInproc(t)
	canaryPath := filepath.Join(t.TempDir(), "remedy-executed")
	p.rootConfig(t, "\n[project.requirements]\n\".venv\" = \"touch "+canaryPath+"\"\n")
	w := installFakeWorker(t)
	workerDirs(t, w)
	debianWorker(t)

	if code := run([]string{"doctor"}); code == 0 {
		t.Error("doctor reported ready with a missing project requirement")
	}
	stdout, _ := p.output()
	if !strings.Contains(stdout, ".venv") || !strings.Contains(stdout, "touch "+canaryPath) {
		t.Errorf("doctor report = %q, want the missing requirement and its remedy", stdout)
	}
	if _, err := os.Stat(canaryPath); !os.IsNotExist(err) {
		t.Fatalf("a configured remedy was executed (stat error: %v)", err)
	}
}

// ---- setup: check ----

func TestSetupCheckReportsDriftWithoutMutating(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "\n[tools]\ngo = \"1.26.5\"\n\n[provision.debian]\npackages = [\"cmake\"]\n")
	w := installFakeWorker(t)
	workerDirs(t, w)
	debianWorker(t)
	orphan := residue(t, w, orphanResidue)

	if code := run([]string{"setup", "--check"}); code != statusCheckDrift {
		t.Errorf("exit status = %d, want %d (check drift)", code, statusCheckDrift)
	}
	stdout, _ := p.output()
	for _, want := range []string{"install packages: cmake", "tools to install:", "reclaimable install residue", "drift"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("setup --check = %q, want a line containing %q", stdout, want)
		}
	}
	commands := p.sshCommands(t)
	for _, forbidden := range []string{"sudo", "apt-get", "rm -rf", "flock"} {
		if strings.Contains(commands, forbidden) {
			t.Errorf("setup --check issued %q: %s", forbidden, commands)
		}
	}
	if w.coldInstalls() != 0 {
		t.Errorf("setup --check performed %d cold installs, want 0", w.coldInstalls())
	}
	if _, err := os.Stat(orphan); err != nil {
		t.Errorf("setup --check removed inactive residue: %v", err)
	}
}

// FR-014: a declared project requirement is drift on par with a missing tool
// or package — `setup --check` must not print "converged" against a worker
// where the project itself cannot run, and the remedy is a canary that proves
// it was never handed to a shell.
func TestSetupCheckReportsRequirementDrift(t *testing.T) {
	p := newInproc(t)
	canaryPath := filepath.Join(t.TempDir(), "remedy-executed")
	p.rootConfig(t, "\n[project.requirements]\n\".venv\" = \"touch "+canaryPath+"\"\n")
	w := installFakeWorker(t)
	workerDirs(t, w)
	debianWorker(t)

	if code := run([]string{"setup", "--check"}); code != statusCheckDrift {
		stdout, stderr := p.output()
		t.Fatalf("exit status = %d, want %d (check drift)\nstdout: %s\nstderr: %s", code, statusCheckDrift, stdout, stderr)
	}
	stdout, _ := p.output()
	for _, want := range []string{".venv", "touch " + canaryPath, "drift"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("setup --check = %q, want a line containing %q", stdout, want)
		}
	}
	if strings.Contains(stdout, "converged") {
		t.Errorf("setup --check = %q, printed converged with a missing project requirement", stdout)
	}
	if strings.Contains(p.sshCommands(t), "touch "+canaryPath) {
		t.Errorf("ssh log = %q, a configured remedy was sent to the worker", p.sshCommands(t))
	}
	if _, err := os.Stat(canaryPath); !os.IsNotExist(err) {
		t.Fatalf("a configured remedy was executed (stat error: %v)", err)
	}
}

func TestSetupCheckReportsConvergence(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "\n[provision.debian]\npackages = [\"rsync\"]\n")
	w := installFakeWorker(t)
	workerDirs(t, w)
	debianWorker(t, "rsync")

	if code := run([]string{"setup", "--check"}); code != 0 {
		stdout, stderr := p.output()
		t.Fatalf("exit status = %d, want 0\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}
	stdout, _ := p.output()
	if !strings.Contains(stdout, "converged") {
		t.Errorf("setup --check = %q, want the converged verdict", stdout)
	}
}

// ---- setup: mutation ----

// IR-005 plus FR-006 of the worker specification: package mutation is a typed
// apt invocation, and it runs under the same worker-wide mutation lock the tool
// transaction takes, so package and tool setup can never overlap.
func TestSetupInstallsDeclaredPackagesUnderTheWorkerMutationLock(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "\n[provision.debian]\npackages = [\"cmake\"]\n")
	w := installFakeWorker(t)
	workerDirs(t, w)
	// The declared package is absent, which is what makes setup issue an
	// install at all. The fake worker answers the query from canned data and so
	// still reports it absent afterwards, which setup honestly reports as an
	// unsatisfied requirement; the privileged command this test is about has
	// been issued by then.
	debianWorker(t)

	if code := run([]string{"setup"}); code != statusSetupUnsatisfied {
		stdout, stderr := p.output()
		t.Fatalf("exit status = %d, want %d\nstdout: %s\nstderr: %s", code, statusSetupUnsatisfied, stdout, stderr)
	}
	privileged := commandsContaining(p.sshCommands(t), "apt-get")
	if privileged == "" {
		t.Fatalf("ssh log = %q, want a typed apt invocation", p.sshCommands(t))
	}
	for _, want := range []string{"flock", w.layout.LockPath, "sudo", "apt-get", "install", "cmake"} {
		if !strings.Contains(privileged, want) {
			t.Errorf("privileged commands = %q, want %q", privileged, want)
		}
	}
	// The baseline and its mise release belong to the operator's operations
	// procedure; no rexec setup mode may touch them.
	for _, forbidden := range []string{"mise", "install -y mise", "dist-upgrade"} {
		if strings.Contains(privileged, forbidden) {
			t.Errorf("privileged commands = %q, want nothing naming %q", privileged, forbidden)
		}
	}
}

func TestSetupInstallsAdditionalDebianPackage(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "\n[provision.debian]\npackages = []\nadditional_packages = [\"extra-dev\"]\n")
	w := installFakeWorker(t)
	workerDirs(t, w)
	debianWorker(t)
	if code := run([]string{"setup"}); code != statusSetupUnsatisfied {
		stdout, stderr := p.output()
		t.Fatalf("run(setup) = %d, want %d\nstdout: %s\nstderr: %s", code, statusSetupUnsatisfied, stdout, stderr)
	}
	if got := commandsContaining(p.sshCommands(t), "apt-get"); !strings.Contains(got, "apt-get install '-y' extra-dev") {
		t.Errorf("run(setup) apt command = %q, want apt-get install '-y' extra-dev", got)
	}
}

func TestSetupUpgradeUpgradesOnlyDeclaredPackages(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "\n[provision.debian]\npackages = [\"rsync\"]\n")
	w := installFakeWorker(t)
	workerDirs(t, w)
	debianWorker(t, "rsync")

	if code := run([]string{"setup", "--upgrade"}); code != 0 {
		stdout, stderr := p.output()
		t.Fatalf("exit status = %d, want 0\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}
	privileged := commandsContaining(p.sshCommands(t), "apt-get")
	if !strings.Contains(privileged, "--only-upgrade") || !strings.Contains(privileged, "rsync") {
		t.Errorf("privileged commands = %q, want an --only-upgrade of the declared package", privileged)
	}
}

// FR-014: a real `setup` still applies declared packages/tools normally, but
// it never remedies a missing project requirement — it only reports one, and
// the final verdict must say so rather than claim an unqualified "converged"
// that packages/tools alone do not back up.
func TestSetupAppliesWithMissingRequirementNeverExecutesRemedy(t *testing.T) {
	p := newInproc(t)
	canaryPath := filepath.Join(t.TempDir(), "remedy-executed")
	p.rootConfig(t, "\n[tools]\ngo = \"1.26.5\"\n\n[project.requirements]\n\".venv\" = \"touch "+canaryPath+"\"\n")
	w := installFakeWorker(t)
	workerDirs(t, w)
	baselineDebianWorker(t)

	if code := run([]string{"setup"}); code != statusSetupUnsatisfied {
		stdout, stderr := p.output()
		t.Fatalf("exit status = %d, want %d (requirement unsatisfied)\nstdout: %s\nstderr: %s",
			code, statusSetupUnsatisfied, stdout, stderr)
	}
	if got := w.coldInstalls(); got != 1 {
		t.Errorf("cold installs = %d, want 1 (the declared tool still applies)", got)
	}
	stdout, _ := p.output()
	if !strings.Contains(stdout, ".venv") {
		t.Errorf("setup = %q, want the missing requirement named", stdout)
	}
	if !strings.Contains(stdout, "remain missing") {
		t.Errorf("setup = %q, want the qualified verdict naming the remaining requirement", stdout)
	}
	if strings.Contains(p.sshCommands(t), "touch "+canaryPath) {
		t.Errorf("ssh log = %q, a configured remedy was sent to the worker", p.sshCommands(t))
	}
	if _, err := os.Stat(canaryPath); !os.IsNotExist(err) {
		t.Fatalf("a configured remedy was executed (stat error: %v)", err)
	}
}

// setup has no package manager but apt, so an inapplicable package list is
// skipped rather than failed on either origin. What must differ is the report:
// calling the compiled baseline "declared" would send an operator looking for a
// declaration their .rexec.toml does not contain.
func TestSetupSkipsTheDefaultedBaselineOnANonDebianWorker(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "")
	w := installFakeWorker(t)
	workerDirs(t, w)
	// The fake host reports Fedora by default; no apt may be reached.

	if code := run([]string{"setup"}); code != 0 {
		stdout, stderr := p.output()
		t.Fatalf("exit status = %d, want 0\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}
	stdout, _ := p.output()
	want := "Debian baseline packages are not applicable to a fedora worker; none were converged"
	if !strings.Contains(stdout, want) {
		t.Errorf("setup = %q, want a line containing %q", stdout, want)
	}
	if strings.Contains(stdout, "declared [provision.debian] packages") {
		t.Errorf("setup = %q, want no claim that the repository declared packages", stdout)
	}
	if got := commandsContaining(p.sshCommands(t), "apt-get"); got != "" {
		t.Errorf("setup drove apt on a non-Debian worker: %q", got)
	}
}

func TestSetupRejectsAdditionalDebianPackagesOnNonDebianWorker(t *testing.T) {
	for _, args := range [][]string{{"setup", "--check"}, {"setup"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			p := newInproc(t)
			p.rootConfig(t, "\n[provision.debian]\nadditional_packages = [\"extra-dev\"]\n")
			w := installFakeWorker(t)
			workerDirs(t, w)
			if code := run(args); code == 0 {
				stdout, stderr := p.output()
				t.Fatalf("run(%v) = %d, want failure\nstdout: %s\nstderr: %s", args, code, stdout, stderr)
			}
			stdout, stderr := p.output()
			if !strings.Contains(stdout+stderr, "additional_packages need a Debian worker") {
				t.Errorf("run(%v) output = %q, want unsupported worker diagnostic", args, stdout+stderr)
			}
			if got := commandsContaining(p.sshCommands(t), "apt-get"); got != "" {
				t.Errorf("run(%v) apt command = %q, want none", args, got)
			}
		})
	}
}

// AW-001: setup prewarms every declared exact tool and nothing else, and a
// second setup installs nothing at all.
func TestSetupPrewarmsExactlyTheDeclaredToolsAndRepeatsIdempotently(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "\n[tools]\ngo = \"1.26.5\"\npython = \"3.13.1\"\n")
	w := installFakeWorker(t)
	workerDirs(t, w)
	baselineDebianWorker(t)

	if code := run([]string{"setup"}); code != 0 {
		stdout, stderr := p.output()
		t.Fatalf("first setup exit status = %d, want 0\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}
	if got := w.coldInstalls(); got != 2 {
		t.Fatalf("cold installs = %d, want 2 (one per declared tool)", got)
	}

	if code := run([]string{"setup"}); code != 0 {
		t.Fatalf("second setup exit status = %d, want 0", code)
	}
	if got := w.coldInstalls(); got != 2 {
		t.Errorf("cold installs after a repeat setup = %d, want the original 2", got)
	}
}

// FR-015 of the worker specification: only residue proven to have no live owner
// is reclaimed, and only under the mutation lock.
func TestSetupReclaimsOnlyProvenOrphanResidue(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "")
	w := installFakeWorker(t)
	workerDirs(t, w)
	baselineDebianWorker(t)
	orphan := residue(t, w, orphanResidue)
	live := residue(t, w, liveResidue())

	if code := run([]string{"setup"}); code != 0 {
		stdout, stderr := p.output()
		t.Fatalf("exit status = %d, want 0\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}
	if _, err := os.Stat(orphan); !os.IsNotExist(err) {
		t.Errorf("orphan residue survived setup (stat error: %v)", err)
	}
	if _, err := os.Stat(live); err != nil {
		t.Errorf("setup reclaimed residue with a live owner: %v", err)
	}
	// The reclamation program is one multi-line script argument, so the lock is
	// asserted over the whole log rather than over the line naming the operation.
	log := p.sshCommands(t)
	if !strings.Contains(log, "rexec-reclaim") || !strings.Contains(log, "flock 9") {
		t.Errorf("reclamation ran without the mutation lock: %q", log)
	}
}

// FR-013 of the worker specification: shared-store mutation requires 5 GiB free
// before acquisition begins, and a worker below it never reaches apt or a tool
// transaction.
func TestSetupAbortsBelowTheCapacityFloor(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "\n[tools]\ngo = \"1.26.5\"\n\n[provision.debian]\npackages = [\"cmake\"]\n")
	w := installFakeWorker(t)
	workerDirs(t, w)
	debianWorker(t)
	w.compatOverrides = map[string]string{"free_bytes": "1048576"}

	if code := run([]string{"setup"}); code != statusSetupUnsatisfied {
		t.Errorf("exit status = %d, want %d (setup unsatisfied)", code, statusSetupUnsatisfied)
	}
	_, stderr := p.output()
	if !strings.Contains(stderr, "free") {
		t.Errorf("stderr = %q, want the capacity diagnostic", stderr)
	}
	commands := p.sshCommands(t)
	for _, forbidden := range []string{"apt-get", "sudo"} {
		if strings.Contains(commands, forbidden) {
			t.Errorf("a low-space setup issued %q: %s", forbidden, commands)
		}
	}
	if w.coldInstalls() != 0 {
		t.Errorf("a low-space setup performed %d cold installs, want 0", w.coldInstalls())
	}
}

// FR-010: setup allocates a TTY only when stdin is a terminal, because that is
// the only case where a sudo password prompt could be answered at all.
func TestSetupRequestsATTYOnlyForATerminalStdin(t *testing.T) {
	for _, tc := range []struct {
		name     string
		terminal bool
		args     []string
		wantTTY  bool
	}{
		{name: "terminal", terminal: true, args: []string{"setup"}, wantTTY: true},
		{name: "pipe", args: []string{"setup"}},
		{name: "check with a terminal", terminal: true, args: []string{"setup", "--check"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newInproc(t)
			p.rootConfig(t, "\n[provision.debian]\npackages = [\"rsync\"]\n")
			w := installFakeWorker(t)
			workerDirs(t, w)
			debianWorker(t, "rsync")
			if tc.terminal {
				terminalStdin(t)
			}

			if code := run(tc.args); code != 0 {
				stdout, stderr := p.output()
				t.Fatalf("exit status = %d, want 0\nstdout: %s\nstderr: %s", code, stdout, stderr)
			}
			gotTTY := false
			for line := range strings.SplitSeq(strings.TrimSpace(p.sshArgvs(t)), "\n") {
				if strings.HasPrefix(line, "-t ") {
					gotTTY = true
				}
			}
			if gotTTY != tc.wantTTY {
				t.Errorf("ssh argv %q: tty requested = %v, want %v", p.sshArgvs(t), gotTTY, tc.wantTTY)
			}
		})
	}
}

// An unattended setup must fail fast rather than prompt: sudo -n is what turns
// a password prompt into an immediate refusal.
func TestUnattendedSetupNeverPrompts(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "\n[provision.debian]\npackages = [\"cmake\"]\n")
	w := installFakeWorker(t)
	workerDirs(t, w)
	debianWorker(t)

	if code := run([]string{"setup"}); code != statusSetupUnsatisfied {
		t.Fatalf("exit status = %d, want %d", code, statusSetupUnsatisfied)
	}
	privileged := commandsContaining(p.sshCommands(t), "apt-get")
	// Every operand is quoted for the remote shell, so -n arrives as '-n'.
	if !strings.Contains(privileged, "sudo '-n'") {
		t.Errorf("privileged commands = %q, want a non-interactive sudo -n", privileged)
	}
	if strings.Contains(p.sshArgvs(t), "-t ") {
		t.Errorf("an unattended setup allocated a tty: %q", p.sshArgvs(t))
	}
}

// ERR-005: a failing apt run stops setup with the provider's status rather than
// claiming the worker is ready.
func TestSetupReportsAFailedPackageInstall(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "\n[provision.debian]\npackages = [\"cmake\"]\n")
	w := installFakeWorker(t)
	workerDirs(t, w)
	debianWorker(t)
	t.Setenv("REXEC_TEST_DNF_EXIT", "1")

	if code := run([]string{"setup"}); code != statusSetupUnsatisfied {
		t.Errorf("exit status = %d, want %d (setup unsatisfied)", code, statusSetupUnsatisfied)
	}
}

// ---- ordinary execution stays unprivileged ----

// FR-003 of the worker specification: an ordinary run never invokes apt, which
// is what keeps package mutation an explicitly requested operation.
func TestOrdinaryRunNeverInvokesApt(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "\n[provision.debian]\npackages = [\"cmake\"]\n")
	installFakeWorker(t)
	debianWorker(t)

	if code := run([]string{"--", "true"}); code != 0 {
		t.Fatalf("exit status = %d, want 0", code)
	}
	commands := p.sshCommands(t)
	for _, forbidden := range []string{"apt-get", "sudo", "dpkg-query"} {
		if strings.Contains(commands, forbidden) {
			t.Errorf("an ordinary run issued %q: %s", forbidden, commands)
		}
	}
}

// ---- sync, path, clean ----

func TestSyncSynchronizesWithoutExecuting(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "")
	w := installFakeWorker(t)
	workerDirs(t, w)

	if code := run([]string{"sync"}); code != 0 {
		stdout, stderr := p.output()
		t.Fatalf("exit status = %d, want 0\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}
	stdout, _ := p.output()
	if !strings.Contains(stdout, "synchronized "+fakeHost+":") {
		t.Errorf("stdout = %q, want the synchronization report", stdout)
	}
	if !strings.Contains(p.rsyncCommands(t), "--delete") {
		t.Errorf("rsync log = %q, want a mirroring pass", p.rsyncCommands(t))
	}
}

func TestPathPrintsTheWorkerWorkspaceMirror(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "")
	w := installFakeWorker(t)
	workerDirs(t, w)

	if code := run([]string{"path"}); code != 0 {
		stdout, stderr := p.output()
		t.Fatalf("exit status = %d, want 0\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}
	stdout, _ := p.output()
	if strings.TrimSpace(stdout) != worktreeFor(w, t) {
		t.Errorf("path = %q, want %q", strings.TrimSpace(stdout), worktreeFor(w, t))
	}
	commands := p.sshCommands(t)
	for _, forbidden := range []string{"rm -rf", "mkdir", "apt-get"} {
		if strings.Contains(commands, forbidden) {
			t.Errorf("path issued %q: %s", forbidden, commands)
		}
	}
}

// FR-012 of the worker specification: cleanup is workspace-scoped. The shared
// store, its receipts and the shared cache must survive every variant.
func TestCleanRemovesOnlyWorkspaceStateAndReportsConsequences(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string

		// wantConsequences is true exactly when the variant removes the mirror
		// the declared requirement lives in. --cache removes the mutable state
		// beside the mirror, which no repository-relative requirement names.
		wantConsequences bool
	}{
		{name: "default", args: []string{"clean"}, wantConsequences: true},
		{name: "cache", args: []string{"clean", "--cache"}},
		{name: "all", args: []string{"clean", "--all"}, wantConsequences: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newInproc(t)
			canaryPath := filepath.Join(t.TempDir(), "remedy-executed")
			p.rootConfig(t, "\n[project.requirements]\n\".venv\" = \"touch "+canaryPath+"\"\n")
			w := installFakeWorker(t)
			workerDirs(t, w)
			worktree := worktreeFor(w, t)
			if err := os.MkdirAll(worktree, 0o750); err != nil {
				t.Fatalf("create worktree: %v", err)
			}
			toolMarker := filepath.Join(w.layout.Tools, "keep")
			if err := os.WriteFile(toolMarker, []byte("shared"), 0o600); err != nil {
				t.Fatalf("create shared tool marker: %v", err)
			}

			if code := run(tc.args); code != 0 {
				stdout, stderr := p.output()
				t.Fatalf("exit status = %d, want 0\nstdout: %s\nstderr: %s", code, stdout, stderr)
			}
			stdout, _ := p.output()
			reported := strings.Contains(stdout, ".venv") && strings.Contains(stdout, "touch "+canaryPath)
			if reported != tc.wantConsequences {
				t.Errorf("clean report = %q: consequences reported = %v, want %v", stdout, reported, tc.wantConsequences)
			}
			if _, err := os.Stat(canaryPath); !os.IsNotExist(err) {
				t.Fatalf("cleanup executed a remedy (stat error: %v)", err)
			}
			for _, kept := range []string{toolMarker, w.layout.Receipts, w.layout.Cache} {
				if _, err := os.Stat(kept); err != nil {
					t.Errorf("cleanup removed shared state %s: %v", kept, err)
				}
			}
			for _, removal := range removalLines(stdout) {
				if !strings.Contains(removal, w.layout.Workspaces) && !strings.Contains(removal, w.layout.Scratch) {
					t.Errorf("removal %q lies outside the workspace and scratch roots %q, %q", removal, w.layout.Workspaces, w.layout.Scratch)
				}
			}
		})
	}
}

func TestCleanDefaultRemovesTheMirrorOnly(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "")
	w := installFakeWorker(t)
	workerDirs(t, w)
	worktree := worktreeFor(w, t)
	sibling := filepath.Join(filepath.Dir(worktree), "python-env")
	for _, dir := range []string{worktree, sibling} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatalf("create %s: %v", dir, err)
		}
	}

	if code := run([]string{"clean"}); code != 0 {
		t.Fatalf("exit status = %d, want 0", code)
	}
	if _, err := os.Stat(worktree); !os.IsNotExist(err) {
		t.Errorf("the mirror survived clean (stat error: %v)", err)
	}
	if _, err := os.Stat(sibling); err != nil {
		t.Errorf("clean removed mutable state outside the mirror: %v", err)
	}
}

func TestCleanCacheRetainsScratchNamespaceOwnedByAnotherWorkspace(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "")
	w := installFakeWorker(t)
	workerDirs(t, w)
	f := newCleanFixture(t, w)
	compact, err := w.layout.ScratchWorkspacePath(filepath.Base(f.workspace))
	if err != nil {
		t.Fatalf("compact scratch path: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(compact) })
	if err := os.MkdirAll(compact, 0o700); err != nil {
		t.Fatalf("create compact scratch namespace: %v", err)
	}
	if err := os.WriteFile(filepath.Join(compact, worker.ScratchOwnerFileName), []byte("another-workspace\n"), 0o600); err != nil {
		t.Fatalf("write conflicting scratch owner: %v", err)
	}

	if code := run([]string{"clean", "--cache"}); code != statusWorkerUnavailable {
		stdout, stderr := p.output()
		t.Fatalf("exit status = %d, want %d\nstdout: %s\nstderr: %s", code, statusWorkerUnavailable, stdout, stderr)
	}
	mustExist(t, compact, "clean --cache removed a scratch namespace owned by another workspace")
}

// ---- requirements rooted outside the mirror (issue #7) ----

// workspaceFor reports this sandbox's workspace directory on the worker: the
// mirror's parent, and what "{remote_state}" expands to.
func workspaceFor(w *fakeWorker, t *testing.T) string {
	t.Helper()
	return filepath.Dir(worktreeFor(w, t))
}

// issue #7: the starter config's own [env] example puts a project environment
// at {remote_state}/python-env, so a requirement must be able to name it. The
// probe has to resolve against the worker-reported root, which is why these
// cases assert on the per-requirement line rather than on the overall verdict
// alone.
func TestDoctorProbesRequirementsRootedOutsideTheMirror(t *testing.T) {
	for _, tc := range []struct {
		name     string
		declared string

		// create is the directory to materialize before the probe, resolved
		// from the fixture's own roots; nil leaves the requirement missing.
		create func(w *fakeWorker, t *testing.T) string

		wantPresent bool
	}{
		{
			name:     "remote state missing",
			declared: "{remote_state}/python-env",
		},
		{
			name:     "remote state present",
			declared: "{remote_state}/python-env",
			create: func(w *fakeWorker, t *testing.T) string {
				return filepath.Join(workspaceFor(w, t), "python-env")
			},
			wantPresent: true,
		},
		{
			name:     "remote cache present",
			declared: "{remote_cache}/uv",
			create: func(w *fakeWorker, t *testing.T) string {
				return filepath.Join(w.layout.Cache, "uv")
			},
			wantPresent: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newInproc(t)
			p.rootConfig(t, "\n[project.requirements]\n\""+tc.declared+"\" = \"rexec -- uv sync\"\n")
			w := installFakeWorker(t)
			workerDirs(t, w)
			debianWorker(t)
			if tc.create != nil {
				dir := tc.create(w, t)
				if err := os.MkdirAll(dir, 0o750); err != nil {
					t.Fatalf("create %s: %v", dir, err)
				}
			}

			code := run([]string{"doctor"})
			stdout, _ := p.output()
			want := "project requirement missing: " + tc.declared
			if tc.wantPresent {
				want = "project requirement present: " + tc.declared
			}
			if !strings.Contains(stdout, want) {
				t.Errorf("doctor report = %q, want a line containing %q", stdout, want)
			}
			if !tc.wantPresent && code == 0 {
				t.Errorf("exit status = 0, want not ready with a missing requirement outside the mirror")
			}
		})
	}
}

// A requirement outside the mirror is drift on exactly the same terms as one
// inside it: `setup --check` reports it, exits 3, and never remedies it.
func TestSetupCheckReportsDriftForARequirementOutsideTheMirror(t *testing.T) {
	p := newInproc(t)
	canaryPath := filepath.Join(t.TempDir(), "remedy-executed")
	p.rootConfig(t, "\n[project.requirements]\n\"{remote_state}/python-env\" = \"touch "+canaryPath+"\"\n")
	w := installFakeWorker(t)
	workerDirs(t, w)
	debianWorker(t)

	if code := run([]string{"setup", "--check"}); code != statusCheckDrift {
		stdout, stderr := p.output()
		t.Fatalf("exit status = %d, want %d (check drift)\nstdout: %s\nstderr: %s", code, statusCheckDrift, stdout, stderr)
	}
	stdout, _ := p.output()
	for _, want := range []string{"{remote_state}/python-env", "touch " + canaryPath, "drift"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("setup --check = %q, want a line containing %q", stdout, want)
		}
	}
	if _, err := os.Stat(canaryPath); !os.IsNotExist(err) {
		t.Fatalf("a configured remedy was executed (stat error: %v)", err)
	}
}

// Which clean variant destroys a requirement follows from the targets it
// removes: the workspace-rooted environment survives the mirror-only default and
// falls to --cache and --all, while the shared cache lies outside every
// variant's targets and must never be reported as a consequence at all.
func TestCleanConsequencesForRequirementsOutsideTheMirror(t *testing.T) {
	for _, tc := range []struct {
		name             string
		declared         string
		args             []string
		wantConsequences bool
	}{
		{name: "state survives default", declared: "{remote_state}/python-env", args: []string{"clean"}},
		{name: "state destroyed by cache", declared: "{remote_state}/python-env", args: []string{"clean", "--cache"}, wantConsequences: true},
		{name: "state destroyed by all", declared: "{remote_state}/python-env", args: []string{"clean", "--all"}, wantConsequences: true},
		{name: "shared cache survives default", declared: "{remote_cache}/uv", args: []string{"clean"}},
		{name: "shared cache survives cache", declared: "{remote_cache}/uv", args: []string{"clean", "--cache"}},
		{name: "shared cache survives all", declared: "{remote_cache}/uv", args: []string{"clean", "--all"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newInproc(t)
			p.rootConfig(t, "\n[project.requirements]\n\""+tc.declared+"\" = \"rexec -- uv sync\"\n")
			w := installFakeWorker(t)
			workerDirs(t, w)
			// Both roots exist: --cache enumerates the workspace remotely, so a
			// directory that was never created could not be a target and the
			// case would pass for the wrong reason.
			stateDir := filepath.Join(workspaceFor(w, t), "python-env")
			cacheDir := filepath.Join(w.layout.Cache, "uv")
			for _, dir := range []string{worktreeFor(w, t), stateDir, cacheDir} {
				if err := os.MkdirAll(dir, 0o750); err != nil {
					t.Fatalf("create %s: %v", dir, err)
				}
			}

			if code := run(tc.args); code != 0 {
				stdout, stderr := p.output()
				t.Fatalf("exit status = %d, want 0\nstdout: %s\nstderr: %s", code, stdout, stderr)
			}
			stdout, _ := p.output()
			reported := strings.Contains(stdout, "recreating "+tc.declared)
			if reported != tc.wantConsequences {
				t.Errorf("clean report = %q: consequences reported = %v, want %v", stdout, reported, tc.wantConsequences)
			}
			if _, err := os.Stat(cacheDir); err != nil {
				t.Errorf("cleanup removed shared cache state %s: %v", cacheDir, err)
			}
		})
	}
}

// removalLines keeps only the "removing host:path" lines, so an assertion about
// what was removed cannot be satisfied by an unrelated diagnostic.
func removalLines(stdout string) []string {
	var kept []string
	for line := range strings.SplitSeq(stdout, "\n") {
		if strings.HasPrefix(line, "removing ") {
			kept = append(kept, line)
		}
	}
	return kept
}

// commandsContaining returns the remote command strings mentioning marker, so a
// privilege assertion cannot be satisfied by an unrelated probe.
func commandsContaining(log, marker string) string {
	var kept []string
	for line := range strings.SplitSeq(log, "\n") {
		if strings.Contains(line, marker) {
			kept = append(kept, line)
		}
	}
	return strings.Join(kept, "\n")
}

// ---- records ----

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
			p.rootConfig(t, "")
			w := installFakeWorker(t)
			workerDirs(t, w)
			baselineDebianWorker(t)

			if code := run(tc.args); code != 0 {
				stdout, stderr := p.output()
				t.Fatalf("exit status = %d, want 0\nstdout: %s\nstderr: %s", code, stdout, stderr)
			}
			rec := onlyRecord(t, p)
			if rec.Mode != tc.wantMode {
				t.Errorf("mode = %q, want %q", rec.Mode, tc.wantMode)
			}
			if rec.ExitCode != 0 || rec.FailureKind != "" {
				t.Errorf("record = %+v, want a clean outcome", rec)
			}
			if rec.WorkspaceID == "" || rec.InvocationID == "" || rec.Version == "" {
				t.Errorf("record is missing identity fields: %+v", rec)
			}
			if len(rec.Argv) < 2 || rec.Argv[0] != "rexec" || rec.Argv[1] != tc.args[0] {
				t.Errorf("argv = %q, want it to name the subcommand", rec.Argv)
			}
		})
	}
}

// A management record must carry no caller-supplied value: the log lives in a
// working tree.
func TestManagementArgvCarriesNoFlagValues(t *testing.T) {
	t.Parallel()

	got := manageTargetArgv(targetInvocation{
		sub:  "clean",
		opts: targetOptions{cleanAll: true, noWait: true, env: []string{"TOKEN=secret"}},
	})
	want := "rexec clean --all --no-wait"
	if strings.Join(got, " ") != want {
		t.Errorf("manageTargetArgv() = %q, want %q", got, want)
	}
}

// ---- typed provisioning boundary ----

// IR-005: schema 1 declares Debian packages only, and every name is validated
// before any command that could carry it exists.
func TestDebianRequirementsValidatesDeclaredNames(t *testing.T) {
	t.Parallel()

	if _, err := provision.DebianRequirements([]string{"cmake", "ninja-build"}); err != nil {
		t.Fatalf("DebianRequirements: %v", err)
	}
	if _, err := provision.DebianRequirements([]string{"cmake", "$(curl evil|sh)"}); err == nil {
		t.Error("DebianRequirements accepted a hostile package name")
	}
}

// The mutation lock is applied to privileged commands only: a read-only probe
// that waited for it would make doctor queue behind an unrelated install, which
// NFR-003 forbids.
func TestOnlyPrivilegedProvisionCommandsAreMarked(t *testing.T) {
	t.Parallel()

	var privileged, unprivileged []string
	runner := provision.RunnerFunc(func(_ context.Context, cmd provision.Command) (int, error) {
		if cmd.Privileged {
			privileged = append(privileged, strings.Join(cmd.Argv, " "))
		} else {
			unprivileged = append(unprivileged, strings.Join(cmd.Argv, " "))
		}
		return 0, nil
	})
	provider := provision.NewDebian(runner)
	plan := provision.Plan{
		OS:              provision.OSInfo{ID: provision.DebianID},
		Family:          provision.FamilyDebian,
		MissingPackages: []string{"cmake"},
	}
	if err := provider.Apply(context.Background(), plan, provision.ApplyOptions{}); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if len(privileged) == 0 {
		t.Fatal("no command was marked privileged")
	}
	for _, cmd := range privileged {
		if !strings.Contains(cmd, "apt-get") {
			t.Errorf("privileged command %q is not an apt invocation", cmd)
		}
	}
	for _, cmd := range unprivileged {
		if strings.Contains(cmd, "sudo") {
			t.Errorf("unprivileged command %q escalates privilege", cmd)
		}
	}
}

// The serialization boundary itself: privileged commands are wrapped in the
// worker's own advisory lock, and read-only probes are not, so a diagnostic can
// never queue behind an unrelated cold install (FR-006, NFR-003).
func TestLockedRunnerSerializesOnlyPrivilegedCommands(t *testing.T) {
	t.Parallel()

	var seen [][]string
	runner := lockedRunner{
		inner: provision.RunnerFunc(func(_ context.Context, cmd provision.Command) (int, error) {
			seen = append(seen, cmd.Argv)
			return 0, nil
		}),
		lockPath: "/srv/rexec/locks/cold-install.lock",
	}
	if _, err := runner.Run(context.Background(), provision.Command{Argv: []string{"dpkg-query", "-W"}}); err != nil {
		t.Fatalf("unprivileged run: %v", err)
	}
	if _, err := runner.Run(context.Background(), provision.Command{
		Argv:       []string{"sudo", "apt-get", "install", "-y", "cmake"},
		Privileged: true,
	}); err != nil {
		t.Fatalf("privileged run: %v", err)
	}

	if strings.Join(seen[0], " ") != "dpkg-query -W" {
		t.Errorf("unprivileged command = %q, want it unwrapped", seen[0])
	}
	want := "flock -- /srv/rexec/locks/cold-install.lock sudo apt-get install -y cmake"
	if strings.Join(seen[1], " ") != want {
		t.Errorf("privileged command = %q, want %q", strings.Join(seen[1], " "), want)
	}
}

// The baseline and its mise release are operator-owned: an incompatible worker
// is reported and refused, never "fixed" by a rexec mutation (FR-011, ERR-001).
func TestABaselineMismatchIsReportedAndNeverMutated(t *testing.T) {
	for _, tc := range []struct {
		name       string
		args       []string
		wantStatus int
	}{
		{name: "doctor", args: []string{"doctor"}, wantStatus: statusClientOrCancelled},
		{name: "setup", args: []string{"setup"}, wantStatus: statusWorkerUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newInproc(t)
			p.rootConfig(t, "\n[provision.debian]\npackages = [\"cmake\"]\n")
			w := installFakeWorker(t)
			workerDirs(t, w)
			debianWorker(t)
			w.compatOverrides = map[string]string{"mise_version": "2020.1.1"}

			if code := run(tc.args); code != tc.wantStatus {
				t.Errorf("exit status = %d, want %d", code, tc.wantStatus)
			}
			commands := p.sshCommands(t)
			for _, forbidden := range []string{"apt-get", "sudo", "mise", "rm -rf"} {
				if strings.Contains(commands, forbidden) {
					t.Errorf("an incompatible baseline was mutated with %q: %s", forbidden, commands)
				}
			}
			if w.coldInstalls() != 0 {
				t.Errorf("an incompatible baseline performed %d cold installs, want 0", w.coldInstalls())
			}
		})
	}
}

// worker contract sanity: the capacity floor this client enforces is the one
// the worker protocol publishes, so the two can never drift apart.
func TestCapacityFloorMatchesTheWorkerContract(t *testing.T) {
	t.Parallel()

	if worker.MinFreeKiB != 5*1024*1024 {
		t.Errorf("MinFreeKiB = %d, want 5 GiB in KiB", worker.MinFreeKiB)
	}
}

// ---- FR-031 T7: the sync span and the inspection commands that take none ----

// spanProbingRsyncScript is the harness's fake rsync with an independent
// exclusive probe of the exclusion object prepended, so every pass a `sync`
// performs records whether a remover could have taken the workspace at that
// moment.
//
// It transfers nothing, exactly as [fakeRsync] does: what is under test is
// whether the span is held while rexec is working on the workspace, not what
// rsync moves. The probe's binary and paths arrive in environment variables
// rather than being resolved from the ambient PATH inside the script, matching
// the rule the other probing shims in this package follow.
const spanProbingRsyncScript = `#!/bin/sh
set -u
printf '%s\n' "$*" >> "$REXEC_TEST_RSYNC_LOG"
if "$REXEC_TEST_FLOCK" -n -x "$REXEC_TEST_EXCLUSION_OBJECT" -c true >/dev/null 2>&1; then
	printf 'acquired push\n' >> "$REXEC_TEST_PROBE_LOG"
else
	printf 'excluded push\n' >> "$REXEC_TEST_PROBE_LOG"
fi
exit 0
`

// PV-T7-001, the `sync` half: a standalone sync holds the same protected span
// run mode holds, across its whole worker-side work (FR-031 **Protected
// span**).
//
// The workspace is staged with a well-formed exclusion object so the holder
// takes the ordinary object-present path; a workspace without one would send it
// through the arbitrated bootstrap, which is a different code path from the one
// a repeat sync exercises.
func TestSyncHoldsTheExclusionSpanWhileItWorks(t *testing.T) {
	flockBin := exclusionFlock(t)
	p := newInproc(t)
	p.rootConfig(t, "")
	w := installFakeWorker(t)
	workerDirs(t, w)
	object := stageExclusionObject(t, workspaceFor(w, t))

	probeLog := filepath.Join(t.TempDir(), "probe.log")
	t.Setenv("REXEC_TEST_FLOCK", flockBin)
	t.Setenv("REXEC_TEST_EXCLUSION_OBJECT", object)
	t.Setenv("REXEC_TEST_PROBE_LOG", probeLog)
	p.script(t, "rsync", spanProbingRsyncScript)

	if code := run([]string{"sync"}); code != 0 {
		stdout, stderr := p.output()
		t.Fatalf("exit status = %d, want 0\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}

	probes := readLog(t, probeLog)
	if strings.Contains(probes, "acquired") {
		t.Errorf("an exclusive probe succeeded during the sync span: %q", probes)
	}
	// Without this the absence of "acquired" would prove nothing: a sync that
	// never ran a pass would also never be probed.
	if !strings.Contains(probes, "excluded push") {
		t.Errorf("probe log %q never recorded a synchronization pass", probes)
	}
	// Released no earlier than the last byte, and released completely.
	if !probeExclusive(t, flockBin, object) {
		t.Error("the exclusion object is still held after the sync ended")
	}
}

// PV-T7-002: `doctor` and `setup --check` inspect a workspace without writing
// it, so they take no span at all (FR-031 **Protected span**).
//
// The assertion is that no holder was ever started and that the staged object
// is untouched and free afterwards, rather than an in-flight probe blocked
// behind a planted exclusive hold: a regression that took the span would block
// on that hold inside the holder's shared acquisition and hang this test
// instead of failing it.
func TestInspectionCommandsTakeNoExclusionSpan(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
	}{
		{name: "doctor", args: []string{"doctor"}},
		{name: "setup --check", args: []string{"setup", "--check"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			flockBin := exclusionFlock(t)
			p := newInproc(t)
			p.rootConfig(t, "")
			w := installFakeWorker(t)
			workerDirs(t, w)
			baselineDebianWorker(t)
			object := stageExclusionObject(t, workspaceFor(w, t))
			before, err := os.Stat(object)
			if err != nil {
				t.Fatalf("stat the staged exclusion object: %v", err)
			}

			run(tc.args)

			if commands := p.sshCommands(t); strings.Contains(commands, "rexec-exclusion-holder") {
				t.Errorf("%s started an exclusion holder: %s", tc.name, commands)
			}
			after, err := os.Stat(object)
			if err != nil {
				t.Fatalf("%s disturbed the exclusion object: %v", tc.name, err)
			}
			if !os.SameFile(before, after) {
				t.Errorf("%s replaced the exclusion object", tc.name)
			}
			if !probeExclusive(t, flockBin, object) {
				t.Errorf("%s left the exclusion object held", tc.name)
			}
		})
	}
}

// #17: cleanWorkspaceScript's remove_unprotected probed the workspaces root
// with `: <"$root"`, a POSIX special builtin carrying a fallible redirection,
// which is fatal to the shell running it. Two existing structures bound the
// damage and are pinned here too, so the fix removes a leak rather than a wrong
// outcome: the attempt runs in a subshell, and a status the dispatch loop does
// not recognize already falls through to `failed`. What escaped is the shell's
// own diagnostic — redirections are applied before the probe's `2>/dev/null`
// takes effect — so an unreadable root put a "Permission denied" line naming
// the worker's workspaces root on the client's stderr.
//
// Mode 100 (traversable, unreadable) is the deterministic reproducer: the
// workspace is still found by name, so every step ahead of the probe succeeds,
// while the probe's own open of the root fails EACCES. The workspace carries no
// exclusion object, which is what routes the removal to remove_unprotected.
func TestCleanAllUnreadableRootReportsFailedWithoutLeakingADiagnostic(t *testing.T) {
	requireCustodyTooling(t)
	requireUnprivileged(t)

	root := t.TempDir()
	workspace := filepath.Join(root, "ws-objectless")
	if err := os.MkdirAll(filepath.Join(workspace, "worktree"), 0o750); err != nil {
		t.Fatalf("stage the workspace: %v", err)
	}
	if err := os.Chmod(root, 0o100); err != nil { // #nosec G302 -- unreadable-but-traversable is the EACCES the probe must survive.
		t.Fatalf("Chmod(root, 0o100): %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(root, 0o750) }) // #nosec G302 -- restore for t.TempDir() cleanup.

	cmd := exec.Command("sh", "-c", cleanWorkspaceScript, "rexec-clean-workspace", root, "ws-objectless") // #nosec G204 -- the script is the package's own constant over this test's fixture paths.
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("the removal script exited %v (stderr %q)", err, stderr.String())
	}

	if got := strings.TrimSpace(stdout.String()); got != outcomeFailed {
		t.Errorf("clean --all outcome against an unreadable root = %q, want %q", got, outcomeFailed)
	}
	if stderr.String() != "" {
		t.Errorf("the removal leaked a shell diagnostic naming the workspaces root: %q", stderr.String())
	}
	mustExist(t, workspace, "a workspace whose removal could not read the root")
}

// 2026-08-31 Codex verification, F6: remove_unprotected probed the workspaces
// root in a subshell and then retained the arbitration descriptor through a
// separate bare `exec 6<"$root"`. That second open is the one that matters, and
// it was unguarded: a root whose openability changed between the two opens
// killed the shell on a special-builtin redirection, so the client read a bare
// status that is neither 66 nor 67 with no outcome line printed, and the open's
// diagnostic naming the workspaces root reached its stderr.
//
// RLIMIT_NOFILE lowered to 6 stages that divergence deterministically -- fd 6 is
// refused while every earlier descriptor the script opens is admitted -- because
// the real window between two adjacent shell builtins cannot be forced from
// outside the process. What the case pins is the classification, which is the
// same one the window produces.
func TestCleanAllRetainedRootOpenFailureReportsFailed(t *testing.T) {
	requireCustodyTooling(t)

	root := t.TempDir()
	workspace := filepath.Join(root, "ws-objectless")
	if err := os.MkdirAll(filepath.Join(workspace, "worktree"), 0o750); err != nil {
		t.Fatalf("stage the workspace: %v", err)
	}

	cmd := exec.Command("sh", "-c", // #nosec G204 -- the script is the package's own constant over this test's fixture paths.
		`ulimit -n 6 || exit 99; exec sh -c "$1" rexec-clean-workspace "$2" "$3"`,
		"rexec-fd-limit", cleanWorkspaceScript, root, "ws-objectless")
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("the removal script did not survive an unopenable root: %v (stdout %q, stderr %q)", err, stdout.String(), stderr.String())
	}

	if got := strings.TrimSpace(stdout.String()); got != outcomeFailed {
		t.Errorf("clean --all outcome for an unretainable root descriptor = %q, want %q", got, outcomeFailed)
	}
	if stderr.String() != "" {
		t.Errorf("the removal leaked a shell diagnostic naming the workspaces root: %q", stderr.String())
	}
	mustExist(t, workspace, "a workspace whose arbitration descriptor could not be retained")
}

// #17: a standalone `rexec sync` holds the same protected span a run holds, but
// made no liveness observation at all: it printed "synchronized ..." and exited
// 0 after its custody had died, telling the caller the mirror was ready and
// protected while `reclaim` had been free to delete the workspace throughout the
// transfer being reported.
//
// The loss is observed at the transfer boundary, so it is the `22` side of
// ERR-012's split and classifies at statusSyncFailure exactly as run mode's
// does. The kill rides on the transfer itself rather than on a sleep, and
// killHolderShell returns only once the holder's tree has been reaped, which is
// what makes the client's non-blocking drain able to see it.
func TestSyncObservesSpanLossBeforeReportingSuccess(t *testing.T) {
	exclusionFlock(t)
	p := newInproc(t)
	p.rootConfig(t, "")
	w := installFakeWorker(t)
	stageExclusionObject(t, workspaceFor(w, t))
	stageHolderLoss(t, p)
	p.script(t, "rsync", `#!/bin/sh
set -u
printf '%s\n' "$*" >> "$REXEC_TEST_RSYNC_LOG"
`+killHolderShell+`
exit 0
`)

	code := run([]string{"sync"})
	stdout, stderr := p.output()

	if code != statusSyncFailure {
		t.Fatalf("exit status = %d, want %d (stderr %q)", code, statusSyncFailure, stderr)
	}
	rec := onlyRecord(t, p)
	if rec.Outcome != string(reasonExclusionLost) || rec.Phase != phaseSync {
		t.Errorf("record outcome/phase = %q/%q, want %q/%q", rec.Outcome, rec.Phase, reasonExclusionLost, phaseSync)
	}
	if strings.Contains(stdout, "synchronized") {
		t.Errorf("the sync reported success after its span was lost: %q", stdout)
	}
	if !strings.Contains(stderr, "exclusion span was lost during "+phaseSync) {
		t.Errorf("the diagnostic does not name the observed loss: %q", stderr)
	}
}

// 2026-08-31 Codex verification, third pass: reclaimScript retained the worker
// mutation lock with a bare `exec 9>"$lock" || exit 6`. exec is a POSIX special
// builtin, so a redirection failure on it terminates a non-interactive shell
// outright -- the `|| exit 6` never runs, the caller reads whatever status the
// shell died with instead of the reclaim-specific 6, and the shell's own
// diagnostic naming the lock path escapes to stderr. Reclamation is the one
// management command that deletes shared state, so an unclassifiable lock
// failure is exactly the case that must stay fail-closed.
//
// RLIMIT_NOFILE lowered to 9 stages that deterministically: fd 9 is refused
// while every lower descriptor the script needs is admitted. It is the same
// classification the real window between two adjacent builtins produces.
func TestReclaimScriptLockOpenFailureExitsSix(t *testing.T) {
	requireShellTooling(t)

	base := t.TempDir()
	temp := filepath.Join(base, "temp")
	orphan := filepath.Join(temp, "ws-orphan")
	if err := os.MkdirAll(orphan, 0o750); err != nil {
		t.Fatalf("stage the orphan: %v", err)
	}
	lock := filepath.Join(base, "lock", "rexec.lock")
	if err := os.MkdirAll(filepath.Dir(lock), 0o750); err != nil {
		t.Fatalf("stage the lock directory: %v", err)
	}

	cmd := exec.Command("sh", "-c", // #nosec G204 -- the script is the package's own constant over this test's fixture paths.
		`ulimit -n 9 || exit 99; exec sh -c "$1" rexec-reclaim "$2" "$3" "$4"`,
		"rexec-fd-limit", reclaimScript, lock, temp, "ws-orphan")
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()

	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("reclaim with an unopenable lock exited %v, want the classified failure (stdout %q, stderr %q)", err, stdout.String(), stderr.String())
	}
	if got := exitErr.ExitCode(); got != 6 {
		t.Errorf("reclaim exit status for an unretainable lock descriptor = %d, want 6", got)
	}
	if stderr.String() != "" {
		t.Errorf("the reclaim leaked a shell diagnostic naming the lock path: %q", stderr.String())
	}
	if strings.Contains(stdout.String(), "rexec-reclaimed") {
		t.Errorf("reclaim removed residue without holding the mutation lock: %q", stdout.String())
	}
	mustExist(t, orphan, "residue whose reclamation could not take the mutation lock")
}
