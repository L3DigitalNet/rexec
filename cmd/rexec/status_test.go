package main

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/L3DigitalNet/remote-execution/internal/lock"
)

// statusFields parses `rexec status` output into its one-field-per-line form.
// The parse is deliberately strict about the field names, because those names
// are the scripting contract docs/usage.md publishes.
func statusFields(t *testing.T, out string) map[string]string {
	t.Helper()
	fields := map[string]string{}
	for line := range strings.SplitSeq(strings.TrimSpace(out), "\n") {
		name, value, ok := strings.Cut(line, " ")
		if !ok {
			t.Fatalf("status line %q has no value", line)
		}
		fields[name] = value
	}
	return fields
}

func TestStatusReportsAFreeWorkspace(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "")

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
	// The mirror path belongs to `rexec path`, which pays the round trip for
	// it; status reports local state only (FR-022).
	if _, ok := fields["mirror"]; ok {
		t.Errorf("status output = %q, want no mirror field", stdout)
	}
}

// FR-022/IR-006 as an executable contract: status is a local reporting surface,
// so it must issue no remote command at all — not even a degraded or
// best-effort one. Asserting on the ssh log rather than on the absence of a
// printed field is what makes the property hold for any future field added.
func TestStatusContactsNoWorker(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "")

	if code := run([]string{"status"}); code != 0 {
		_, stderr := p.output()
		t.Fatalf("exit status = %d, want 0 (stderr: %s)", code, stderr)
	}
	if got := p.sshCommands(t); got != "" {
		t.Errorf("ssh log = %q, want status to have contacted no worker", got)
	}
}

// Recommendation 12 of the 2026-08-26 review: the point of the command is to
// answer "who holds this workspace" while it is genuinely held, without
// queueing behind the holder it is reporting on.
func TestStatusNamesTheLiveHolder(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "")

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

// A stale sidecar left by a crashed invocation must not be cleaned up by a
// reporting command: status reads local state and mutates nothing (IR-006).
func TestStatusLeavesAStaleHolderRecordInPlace(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "")

	rc, err := newRunContext()
	if err != nil {
		t.Fatalf("newRunContext: %v", err)
	}
	lockFile, err := rc.lockPath()
	if err != nil {
		t.Fatalf("lockPath: %v", err)
	}
	// Take and release the lock so the lock file exists, then plant the record
	// a killed holder would have left beside it.
	held, err := lock.AcquireNotify(context.Background(), lockFile, false, lock.NewHolder("inv-crashed", "run", "argv", nil), nil)
	if err != nil {
		t.Fatalf("acquire workspace lock: %v", err)
	}
	if err := held.Release(); err != nil {
		t.Fatalf("release workspace lock: %v", err)
	}
	sidecar := lockFile + ".holder"
	stale := []byte(`{"invocation_id":"inv-crashed","pid":1,"started_at":"2026-08-26T00:00:00Z","subcommand":"run"}` + "\n")
	if err := os.WriteFile(sidecar, stale, 0o600); err != nil {
		t.Fatalf("plant stale sidecar: %v", err)
	}

	if code := run([]string{"status"}); code != 0 {
		_, stderr := p.output()
		t.Fatalf("exit status = %d, want 0 (stderr: %s)", code, stderr)
	}
	stdout, _ := p.output()
	if !strings.Contains(stdout, "holder free") {
		t.Errorf("status output = %q, want a free lock despite the stale record", stdout)
	}
	after, err := os.ReadFile(sidecar) // #nosec G304 -- the path is the test's own t.TempDir() lock file.
	if err != nil {
		t.Fatalf("status removed the stale sidecar: %v", err)
	}
	if string(after) != string(stale) {
		t.Errorf("sidecar after status = %q, want it unchanged", after)
	}
}
