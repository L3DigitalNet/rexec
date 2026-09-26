package main

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/L3DigitalNet/rexec/internal/config"
	"github.com/L3DigitalNet/rexec/internal/runlog"
)

// These tests use the package's isolated repository/fake transport harness;
// they never contact a configured worker or retain genuine credential material.
func TestReviewRecorderDoesNotPersistOpaqueError(t *testing.T) {
	root := t.TempDir()
	r := newRecorderIn(recorderEnv{repoRoot: root, logging: config.RootDefaults().Logging, level: slog.LevelWarn}, runlog.Record{Mode: runlog.ModeRemote})
	defer r.close()
	r.finish(statusClientOrCancelled, errors.New("wrapped error containing REVIEW_ERROR_CANARY"))
	data, err := os.ReadFile(filepath.Join(root, runlog.DirName, runlog.HistoryName))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "REVIEW_ERROR_CANARY") {
		t.Fatalf("history retained opaque error: %s", data)
	}
}

func TestReviewInvalidConfigDoesNotPersistValues(t *testing.T) {
	p := newInproc(t)
	p.rootConfig(t, "\n[tools]\ngo = \"REVIEW_FILE_CANARY\"\n")
	if got := run([]string{"--", "true"}); got != statusClientOrCancelled {
		t.Fatalf("status = %d", got)
	}
	if got := readPersistedRecords(t, p); strings.Contains(got, "REVIEW_FILE_CANARY") {
		t.Fatalf("config value persisted: %s", got)
	} else if !strings.Contains(got, string(config.ReasonToolVersionFloating)) {
		t.Fatalf("config history = %s, want typed reason %q", got, config.ReasonToolVersionFloating)
	}
}
