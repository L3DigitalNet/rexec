package main

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/L3DigitalNet/remote-execution/internal/lock"
	"github.com/L3DigitalNet/remote-execution/internal/remote"
	"github.com/L3DigitalNet/remote-execution/internal/worker"
)

// statusFields parses `rexec status` output into its one-field-per-line form.
// The parse is deliberately strict about the field names, because those names
// are the scripting contract docs/usage.md publishes.
func statusFields(t *testing.T, out string) map[string]string {
	t.Helper()
	fields := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		name, value, ok := strings.Cut(line, " ")
		if !ok {
			t.Fatalf("status line %q has no value", line)
		}
		fields[name] = value
	}
	return fields
}

// deadTransport stands in for a worker that cannot be reached at all, which is
// the case `rexec status` must survive rather than report as a failure.
type deadTransport struct{}

func (deadTransport) Run(context.Context, worker.Op) (int, error) {
	return 0, fmt.Errorf("ssh: connect to host %s port 22: Connection refused", fakeHost)
}

func unreachableWorker(t *testing.T) {
	t.Helper()
	previous := newWorkerTransport
	newWorkerTransport = func(*remote.Client) worker.Transport { return deadTransport{} }
	t.Cleanup(func() { newWorkerTransport = previous })
}

func TestStatusReportsAFreeWorkspace(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "")
	w := installFakeWorker(t)

	if code := run([]string{"status"}); code != 0 {
		_, stderr := p.output()
		t.Fatalf("exit status = %d, want 0 (stderr: %s)", code, stderr)
	}
	stdout, _ := p.output()
	fields := statusFields(t, stdout)
	if fields["holder"] != "free" {
		t.Errorf("holder = %q, want free on an unlocked workspace", fields["holder"])
	}
	if fields["workspace"] == "" || !strings.HasSuffix(fields["lock"], ".lock") {
		t.Errorf("status output = %q, want a workspace id and a lock path", stdout)
	}
	// The mirror must be the worker-reported path, the same value `rexec path`
	// prints, not a locally derived guess.
	if want := w.layout.Workspaces; !strings.HasPrefix(fields["mirror"], want) {
		t.Errorf("mirror = %q, want a path under the worker's %q", fields["mirror"], want)
	}
}

// Recommendation 12 of the 2026-08-26 review: the point of the command is to
// answer "who holds this workspace" while it is genuinely held, without
// queueing behind the holder it is reporting on.
func TestStatusNamesTheLiveHolder(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "")
	installFakeWorker(t)

	rc, err := newRunContext()
	if err != nil {
		t.Fatalf("newRunContext: %v", err)
	}
	lockFile, err := rc.lockPath()
	if err != nil {
		t.Fatalf("lockPath: %v", err)
	}
	holder := lock.NewHolder("inv-status", "run", "argv", []string{"pytest", "<2 arguments redacted>"})
	held, err := lock.AcquireNotify(context.Background(), lockFile, false, holder, nil)
	if err != nil {
		t.Fatalf("acquire workspace lock: %v", err)
	}
	defer func() { _ = held.Release() }()

	if code := run([]string{"status"}); code != 0 {
		_, stderr := p.output()
		t.Fatalf("exit status = %d, want 0 (stderr: %s)", code, stderr)
	}
	stdout, _ := p.output()
	want := fmt.Sprintf("holder inv-status pid %d since ", holder.PID)
	if !strings.Contains(stdout, want) {
		t.Errorf("status output = %q, want a holder line beginning %q", stdout, want)
	}
	if !strings.Contains(stdout, "run pytest <2 arguments redacted>") {
		t.Errorf("status output = %q, want the holder's subcommand and redacted argv", stdout)
	}
}

// A status report that fails because the machine it reports on is down inverts
// its own purpose: the local facts are still true and still printed.
func TestStatusSurvivesAnUnreachableWorker(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "")
	unreachableWorker(t)

	if code := run([]string{"status"}); code != 0 {
		_, stderr := p.output()
		t.Fatalf("exit status = %d, want 0 even with an unreachable worker (stderr: %s)", code, stderr)
	}
	stdout, _ := p.output()
	if !strings.Contains(stdout, "mirror unavailable: ") {
		t.Errorf("status output = %q, want the mirror reported as unavailable", stdout)
	}
	if !strings.Contains(stdout, "holder free") {
		t.Errorf("status output = %q, want the local lock facts still reported", stdout)
	}
}
