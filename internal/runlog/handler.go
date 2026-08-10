package runlog

import (
	"context"
	"log/slog"
)

const redactedError = "<error details redacted>"

// RedactingHandler removes caller-controlled command values before diagnostics
// reach diagnostics.log. Terminal diagnostics use their original handler; only the
// persistent destination is wrapped, so interactive troubleshooting retains
// full detail without turning a repository-local file into a credential sink.
type RedactingHandler struct {
	next slog.Handler
}

// NewRedactingHandler wraps the persistent log destination.
func NewRedactingHandler(next slog.Handler) *RedactingHandler {
	return &RedactingHandler{next: next}
}

func (h *RedactingHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

func (h *RedactingHandler) Handle(ctx context.Context, rec slog.Record) error {
	safe := slog.NewRecord(rec.Time, rec.Level, rec.Message, rec.PC)
	rec.Attrs(func(attr slog.Attr) bool {
		safe.AddAttrs(redactAttr(attr))
		return true
	})
	return h.next.Handle(ctx, safe)
}

func (h *RedactingHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	safe := make([]slog.Attr, len(attrs))
	for i, attr := range attrs {
		safe[i] = redactAttr(attr)
	}
	return &RedactingHandler{next: h.next.WithAttrs(safe)}
}

func (h *RedactingHandler) WithGroup(name string) slog.Handler {
	return &RedactingHandler{next: h.next.WithGroup(name)}
}

func redactAttr(attr slog.Attr) slog.Attr {
	attr.Value = attr.Value.Resolve()
	switch attr.Key {
	case "argv":
		if argv, ok := attr.Value.Any().([]string); ok {
			return slog.Any(attr.Key, SafeArgv(argv))
		}
		return slog.String(attr.Key, "<command redacted>")
	case "error":
		// Execution-layer errors commonly embed the complete local or remote
		// argv. Treat the error as opaque in the persisted log rather than
		// depending on every producer to remember a redaction contract.
		return slog.String(attr.Key, redactedError)
	}
	if attr.Value.Kind() == slog.KindGroup {
		group := attr.Value.Group()
		for i := range group {
			group[i] = redactAttr(group[i])
		}
		return slog.Attr{Key: attr.Key, Value: slog.GroupValue(group...)}
	}
	return attr
}

// MultiHandler fans one slog record out to several handlers.
//
// It exists because rexec sends diagnostics to two destinations at two levels:
// the terminal at whatever -v selected, and diagnostics.log always at debug. A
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
