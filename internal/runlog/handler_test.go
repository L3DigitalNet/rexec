package runlog

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
)

// failingHandler records that it was called and always fails, which is how the
// fan-out's error policy is observed.
type failingHandler struct{ called bool }

func (h *failingHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *failingHandler) Handle(context.Context, slog.Record) error {
	h.called = true
	return errors.New("boom")
}

func (h *failingHandler) WithAttrs([]slog.Attr) slog.Handler { return h }

func (h *failingHandler) WithGroup(string) slog.Handler { return h }

// The whole point of the fan-out: one destination filters at the level the user
// selected while the other keeps everything.
func TestMultiHandlerAppliesEachDestinationsLevel(t *testing.T) {
	t.Parallel()

	var terminal, file strings.Builder
	logger := slog.New(NewMultiHandler(
		slog.NewTextHandler(&terminal, &slog.HandlerOptions{Level: slog.LevelWarn}),
		slog.NewTextHandler(&file, &slog.HandlerOptions{Level: slog.LevelDebug}),
	))

	logger.Debug("quiet detail")
	logger.Warn("loud problem")

	if strings.Contains(terminal.String(), "quiet detail") {
		t.Errorf("terminal = %q, want debug records filtered out", terminal.String())
	}
	if !strings.Contains(terminal.String(), "loud problem") {
		t.Errorf("terminal = %q, want the warning", terminal.String())
	}
	if !strings.Contains(file.String(), "quiet detail") || !strings.Contains(file.String(), "loud problem") {
		t.Errorf("file = %q, want every record", file.String())
	}
}

func TestMultiHandlerEnabledIsTheUnion(t *testing.T) {
	t.Parallel()

	var sink strings.Builder
	h := NewMultiHandler(
		slog.NewTextHandler(&sink, &slog.HandlerOptions{Level: slog.LevelError}),
		slog.NewTextHandler(&sink, &slog.HandlerOptions{Level: slog.LevelDebug}),
	)
	if !h.Enabled(context.Background(), slog.LevelDebug) {
		t.Error("Enabled(debug) = false, want true because one destination wants it")
	}

	quiet := NewMultiHandler(slog.NewTextHandler(&sink, &slog.HandlerOptions{Level: slog.LevelError}))
	if quiet.Enabled(context.Background(), slog.LevelInfo) {
		t.Error("Enabled(info) = true, want false when no destination wants it")
	}
}

func TestMultiHandlerDropsNilDestinations(t *testing.T) {
	t.Parallel()

	var sink strings.Builder
	logger := slog.New(NewMultiHandler(nil, slog.NewTextHandler(&sink, nil), nil))
	logger.Info("present")

	if !strings.Contains(sink.String(), "present") {
		t.Errorf("sink = %q, want the record", sink.String())
	}
}

// Losing one destination must not cost the others their records.
func TestMultiHandlerKeepsGoingAfterFailure(t *testing.T) {
	t.Parallel()

	var sink strings.Builder
	bad := &failingHandler{}
	h := NewMultiHandler(bad, slog.NewTextHandler(&sink, &slog.HandlerOptions{Level: slog.LevelDebug}))

	err := h.Handle(context.Background(), slog.Record{Level: slog.LevelInfo, Message: "survives"})
	if err == nil {
		t.Error("Handle returned nil, want the first destination's error reported")
	}
	if !bad.called {
		t.Error("the failing destination was never called")
	}
	if !strings.Contains(sink.String(), "survives") {
		t.Errorf("sink = %q, want the record delivered despite the failure", sink.String())
	}
}

func TestMultiHandlerPropagatesAttrsAndGroups(t *testing.T) {
	t.Parallel()

	var first, second strings.Builder
	h := NewMultiHandler(
		slog.NewTextHandler(&first, &slog.HandlerOptions{Level: slog.LevelDebug}),
		slog.NewTextHandler(&second, &slog.HandlerOptions{Level: slog.LevelDebug}),
	)
	logger := slog.New(h).With("shared", "yes").WithGroup("g")
	logger.Info("m", "inner", 1)

	for name, sink := range map[string]*strings.Builder{"first": &first, "second": &second} {
		got := sink.String()
		if !strings.Contains(got, "shared=yes") {
			t.Errorf("%s = %q, want the shared attribute", name, got)
		}
		if !strings.Contains(got, "g.inner=1") {
			t.Errorf("%s = %q, want the grouped attribute", name, got)
		}
	}
}

func TestRedactingHandlerRemovesPersistentCommandValues(t *testing.T) {
	t.Parallel()

	const secret = "credential-value-should-not-persist" // #nosec G101 -- synthetic marker verifies handler redaction.
	var sink strings.Builder
	h := NewRedactingHandler(slog.NewTextHandler(&sink, &slog.HandlerOptions{Level: slog.LevelDebug}))
	logger := slog.New(h).With(slog.Group("bound", "argv", []string{"tool", secret}))
	logger.Debug("run",
		"argv", []string{"/usr/bin/tool", "--token", secret},
		"error", errors.New("exec tool --token "+secret+": failed"))

	got := sink.String()
	if strings.Contains(got, secret) {
		t.Errorf("persistent diagnostic contains secret: %q", got)
	}
	for _, want := range []string{"tool", "arguments redacted", redactedError} {
		if !strings.Contains(got, want) {
			t.Errorf("persistent diagnostic = %q, want %q", got, want)
		}
	}
}

func TestRedactingHandlerMakesShellSourceOpaque(t *testing.T) {
	t.Parallel()

	const source = "TOKEN=secret deploy --password=hunter2"
	var sink strings.Builder
	logger := slog.New(NewRedactingHandler(slog.NewTextHandler(&sink, nil)))
	logger.Info("shell", "argv", []string{"sh", "-c", source})

	got := sink.String()
	if strings.Contains(got, source) || strings.Contains(got, "hunter2") {
		t.Errorf("persistent diagnostic contains shell source: %q", got)
	}
	if !strings.Contains(got, "shell expression redacted") {
		t.Errorf("persistent diagnostic = %q, want opaque shell marker", got)
	}
}
