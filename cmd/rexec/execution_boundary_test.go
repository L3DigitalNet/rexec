package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/L3DigitalNet/rexec/internal/worker"
)

// These cases use the existing isolated fake transports. They must not contact
// the configured worker or assume that launching ssh sent the wrapper go-ahead.
func TestTransportLostBeforeGoAheadIsNeverStarted(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "")
	installFakeWorker(t)
	name, started := canary(t, p)
	t.Setenv("REXEC_TEST_SSH_FAIL_MATCH", "cd *")
	code := run([]string{"--pull", "dist", "--", name})
	if started() {
		t.Fatal("requested command started despite transport rejecting its wrapper")
	}
	rec := onlyRecord(t, p)
	_, stderr := p.output()
	if strings.Contains(stderr, "completion is unknown") {
		t.Errorf("pre-start failure diagnostic claims unknown completion: %s", stderr)
	}
	if code != statusWorkerUnavailable || rec.Outcome != string(reasonWorkerUnavailable) || rec.RemoteExecution != "not-started" {
		t.Errorf("pre-go-ahead loss = status %d outcome %q execution %q; want %d / %q / not-started", code, rec.Outcome, rec.RemoteExecution, statusWorkerUnavailable, reasonWorkerUnavailable)
	}
	for line := range strings.SplitSeq(strings.TrimSpace(readLog(t, p.rsyncLog)), "\n") {
		if line != "" && !strings.Contains(line, "--delete") {
			t.Errorf("retrieval attempted after failed wrapper: %q", line)
		}
	}
}

func TestCancellationBeforeSSHStartIsPreCommandCancelled(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "")
	rc, err := newRunContext()
	if err != nil {
		t.Fatal(err)
	}
	workspace := filepath.Join(t.TempDir(), "workspace")
	f := stageWrapperFixture(t, workspace)
	paths := runPaths{workspace: workspace, worktree: filepath.Join(workspace, worktreeDirName), workDir: filepath.Join(workspace, worktreeDirName), scratch: filepath.Join(workspace, scratchDirName), scratchLeaf: "review"}
	if err := os.MkdirAll(paths.worktree, 0o700); err != nil {
		t.Fatal(err)
	}
	inv := targetInvocation{argv: []string{"true"}}
	rec := rc.newRecorder(inv, inv.argv)
	defer rec.close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	code, runErr := rc.execute(ctx, inv, inv.argv, worker.Activation{}, paths, nil, &spanHolder{triple: f.triple}, rec)
	rec.finish(code, runErr)
	got := onlyRecord(t, p)
	if code != statusClientOrCancelled || got.Outcome != string(reasonPreCommandCancelled) || got.RemoteExecution != "not-started" {
		t.Errorf("cancelled before ssh Start = status %d outcome %q execution %q; want %d / %q / not-started", code, got.Outcome, got.RemoteExecution, statusClientOrCancelled, reasonPreCommandCancelled)
	}
}
