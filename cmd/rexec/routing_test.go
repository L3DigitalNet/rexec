package main

import (
	"strings"
	"testing"
)

// `rexec routing` is a pure report over the loaded [routing] table (see
// routing.go), so these cases exercise the three shapes that table can take
// rather than any worker interaction — none of them should ever contact the
// fake ssh script.

func TestRoutingPrintsBothSectionsWithReasons(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "\n"+
		"[[routing.remote]]\n"+
		"command = \"make go-check\"\n"+
		"reason = \"run the Go checks on the worker to free local CPU\"\n"+
		"\n"+
		"[[routing.local]]\n"+
		"command = \"git ...\"\n"+
		"reason = \"mutates authoritative Git state\"\n")

	if code := run([]string{"routing"}); code != 0 {
		t.Fatalf("exit status = %d, want 0", code)
	}
	stdout, _ := p.output()
	wantLines := []string{"remote", "make go-check", "run the Go checks on the worker to free local CPU", "local", "git ...", "mutates authoritative Git state"}
	for _, want := range wantLines {
		if !strings.Contains(stdout, want) {
			t.Errorf("routing output = %q, want it to contain %q", stdout, want)
		}
	}
	if strings.Index(stdout, "remote") > strings.Index(stdout, "local") {
		t.Errorf("routing output = %q, want the remote section before the local section", stdout)
	}
	if got := p.sshCommands(t); got != "" {
		t.Errorf("routing contacted the worker: %q", got)
	}
}

func TestRoutingPrintsOnlyTheDeclaredSection(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "\n"+
		"[[routing.local]]\n"+
		"command = \"git commit\"\n"+
		"reason = \"mutates authoritative Git state\"\n")

	if code := run([]string{"routing"}); code != 0 {
		t.Fatalf("exit status = %d, want 0", code)
	}
	stdout, _ := p.output()
	if strings.Contains(stdout, "remote") {
		t.Errorf("routing output = %q, want no remote section when none is declared", stdout)
	}
	if !strings.Contains(stdout, "local") || !strings.Contains(stdout, "git commit") {
		t.Errorf("routing output = %q, want the declared local rule", stdout)
	}
}

func TestRoutingReportsNoneDeclared(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "")

	if code := run([]string{"routing"}); code != 0 {
		t.Fatalf("exit status = %d, want 0", code)
	}
	stdout, _ := p.output()
	if strings.TrimSpace(stdout) != "no routing declared" {
		t.Errorf("routing output = %q, want exactly %q", stdout, "no routing declared")
	}
}
