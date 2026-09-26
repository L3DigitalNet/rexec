package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/L3DigitalNet/rexec/internal/config"
	"github.com/L3DigitalNet/rexec/internal/lock"
	"github.com/L3DigitalNet/rexec/internal/runlog"
)

func TestReviewRecorderPersistsEffectiveArgvCount(t *testing.T) {
	root := t.TempDir()
	r := newRecorderIn(recorderEnv{repoRoot: root, logging: config.RootDefaults().Logging, level: slog.LevelWarn}, runlog.Record{Mode: runlog.ModeRemote})
	defer r.close()
	r.observeCommand([]string{"/usr/bin/go", "test", "-p", "24", "./..."})
	r.finish(0, nil)
	data, err := os.ReadFile(filepath.Join(root, runlog.DirName, runlog.HistoryName)) // #nosec G304 -- fixed history filename under this test's temporary root.
	if err != nil {
		t.Fatal(err)
	}
	var rec runlog.Record
	if err := json.Unmarshal(data, &rec); err != nil {
		t.Fatal(err)
	}
	if want := []string{"go", "<4 arguments redacted>"}; !slices.Equal(rec.Argv, want) {
		t.Fatalf("persisted effective argv = %q, want %q", rec.Argv, want)
	}
}

func TestReviewHolderDoesNotPersistCallerNumericMarker(t *testing.T) {
	path := filepath.Join(t.TempDir(), "workspace.lock")
	holder := lock.NewHolder("review", "run", "argv", runlog.SafeArgv([]string{"true", "<123456 arguments redacted>"}))
	held, err := lock.AcquireNotify(context.Background(), path, false, holder, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := held.Release(); err != nil {
			t.Error(err)
		}
	}()
	data, err := os.ReadFile(path + holderSidecarSuffix) // #nosec G304 -- fixed sidecar suffix on this test's temporary lock path.
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "123456") || !strings.Contains(string(data), "1 arguments redacted") {
		t.Fatalf("holder = %s, want derived argument count without caller marker", data)
	}
}

// These tests use the package's isolated repository/fake transport harness;
// they never contact a configured worker or retain genuine credential material.
func TestReviewRecorderDoesNotPersistOpaqueError(t *testing.T) {
	root := t.TempDir()
	r := newRecorderIn(recorderEnv{repoRoot: root, logging: config.RootDefaults().Logging, level: slog.LevelWarn}, runlog.Record{Mode: runlog.ModeRemote})
	defer r.close()
	r.finish(statusClientOrCancelled, errors.New("wrapped error containing REVIEW_ERROR_CANARY"))
	data, err := os.ReadFile(filepath.Join(root, runlog.DirName, runlog.HistoryName)) // #nosec G304 -- fixed history filename under this test's temporary root.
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
