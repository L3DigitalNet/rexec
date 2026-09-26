package runlog

import (
	"bytes"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/L3DigitalNet/rexec/internal/parallel"
)

func TestReviewSafeArgvCanonicalSummaries(t *testing.T) {
	for _, argv := range [][]string{{"/usr/bin/make", "<2 arguments redacted>"}, {"/bin/sh", "-c", "<shell expression redacted>"}} {
		first := SafeArgv(argv)
		if got := SafeArgv(first); !slices.Equal(got, first) || strings.Contains(got[0], "/") {
			t.Errorf("SafeArgv(%q) repeated = %q, want canonical stable summary %q", argv, got, first)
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
	rec := Record{Mode: ModeRemote, Argv: []string{"true", "<REVIEW_ARGV_CANARY arguments redacted>"}}
	if err := l.Append(rec); err != nil {
		t.Fatal(err)
	}
	if got := historyLines(t, l)[0]; strings.Contains(got, "REVIEW_ARGV_CANARY") {
		t.Fatalf("history persisted caller argument: %s", got)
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
