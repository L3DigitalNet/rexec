package runlog

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/L3DigitalNet/rexec/internal/parallel"
)

func TestReviewRecordArgvSummaryProvenance(t *testing.T) {
	for _, argv := range [][]string{{"/usr/bin/make", "test", "-j", "8"}, {"/bin/sh", "-c", "opaque source"}} {
		l, err := New(t.TempDir(), 0)
		if err != nil {
			t.Fatal(err)
		}
		rec := Record{Mode: ModeRemote}
		rec.SetArgv(argv)
		want := slices.Clone(rec.Argv)
		for range 2 {
			if err := l.Append(rec); err != nil {
				t.Fatal(err)
			}
		}
		for _, line := range historyLines(t, l) {
			var got Record
			if err := json.Unmarshal([]byte(line), &got); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got.Argv, want) {
				t.Errorf("Append(SetArgv(%q)) = %q, want %q", argv, got.Argv, want)
			}
		}
		rec.Argv[1] = "<123456 arguments redacted>"
		if err := l.Append(rec); err != nil {
			t.Fatal(err)
		}
		if got := historyLines(t, l)[2]; strings.Contains(got, "123456") {
			t.Errorf("Append(mutated summary) = %s, want caller marker removed", got)
		}
	}
}

// Canary strings are synthetic. The persistent logger is the contract boundary,
// so these probes assert serialized bytes rather than a helper's return shape.
func TestReviewSafeArgvDoesNotTrustCallerRedactionMarker(t *testing.T) {
	l, err := New(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	rec := Record{Mode: ModeRemote, Argv: []string{"true", "<123456 arguments redacted>"}}
	if err := l.Append(rec); err != nil {
		t.Fatal(err)
	}
	if got := historyLines(t, l)[0]; strings.Contains(got, "123456") {
		t.Fatalf("history persisted caller argument: %s", got)
	}
}

func TestReviewDiagnosticsDoesNotTrustCallerNumericMarker(t *testing.T) {
	var sink bytes.Buffer
	logger := slog.New(NewRedactingHandler(slog.NewTextHandler(&sink, nil)))
	logger.Info("command", "argv", []string{"true", "<123456 arguments redacted>"})
	if got := sink.String(); strings.Contains(got, "123456") || !strings.Contains(got, "<1 arguments redacted>") {
		t.Fatalf("diagnostics = %s, want derived argument count without caller marker", got)
	}
}

func TestReviewParallelDecisionDoesNotPersistArgument(t *testing.T) {
	var sink bytes.Buffer
	logger := slog.New(NewRedactingHandler(slog.NewTextHandler(&sink, &slog.HandlerOptions{Level: slog.LevelDebug})))
	decision := parallel.Transform([]string{"make", "-jREVIEW_DECISION_CANARY"}, 8, parallel.Options{AutoParallel: true})
	logger.Info("parallelism", "decision", decision.Reason, "injected", decision.Injected)
	if got := sink.String(); strings.Contains(got, "REVIEW_DECISION_CANARY") {
		t.Fatalf("diagnostics persisted caller argument: %s", got)
	}
}
