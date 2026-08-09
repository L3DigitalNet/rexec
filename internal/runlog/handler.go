package runlog

import (
	"context"
	"log/slog"
)

// MultiHandler fans one slog record out to several handlers.
//
// It exists because rexec sends diagnostics to two destinations at two levels:
// the terminal at whatever -v selected, and last-run.log always at debug. A
// single handler writing to an io.MultiWriter cannot do that — the level is a
// property of the handler, not the writer — so the split has to happen one
// level up, here.
type MultiHandler struct {
	handlers []slog.Handler
}

// NewMultiHandler returns a handler that forwards to each of handlers. Nil
// entries are dropped, so a caller can pass an optional destination without
// branching.
func NewMultiHandler(handlers ...slog.Handler) *MultiHandler {
	kept := make([]slog.Handler, 0, len(handlers))
	for _, h := range handlers {
		if h != nil {
			kept = append(kept, h)
		}
	}
	return &MultiHandler{handlers: kept}
}

// Enabled reports whether any destination wants records at this level. Answering
// for the union is what lets the file capture debug records while the terminal
// is at warn.
func (m *MultiHandler) Enabled(ctx context.Context, level slog.Level) bool {
	for _, h := range m.handlers {
		if h.Enabled(ctx, level) {
			return true
		}
	}
	return false
}

// Handle passes the record to every destination that wants it.
//
// A handler that fails is skipped rather than aborting the fan-out: losing the
// log file must not also cost the user their terminal diagnostics. The first
// error is returned for the caller's benefit once every handler has been tried.
func (m *MultiHandler) Handle(ctx context.Context, rec slog.Record) error {
	var firstErr error
	for _, h := range m.handlers {
		if !h.Enabled(ctx, rec.Level) {
			continue
		}
		// Each handler gets its own clone: Handle may retain or mutate the
		// record's internals, and slog forbids sharing one across handlers.
		if err := h.Handle(ctx, rec.Clone()); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// WithAttrs returns a handler whose destinations all carry attrs.
func (m *MultiHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	next := make([]slog.Handler, len(m.handlers))
	for i, h := range m.handlers {
		next[i] = h.WithAttrs(attrs)
	}
	return &MultiHandler{handlers: next}
}

// WithGroup returns a handler whose destinations are all inside the group.
func (m *MultiHandler) WithGroup(name string) slog.Handler {
	next := make([]slog.Handler, len(m.handlers))
	for i, h := range m.handlers {
		next[i] = h.WithGroup(name)
	}
	return &MultiHandler{handlers: next}
}
