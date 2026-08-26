package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/L3DigitalNet/remote-execution/internal/runlog"
)

func historyRecord(id string) runlog.Record {
	return runlog.Record{
		InvocationID: id,
		StartedAt:    time.Date(2026, 8, 26, 9, 30, 15, 0, time.Local).Format(time.RFC3339),
		Mode:         runlog.ModeRemote,
		ExitCode:     0,
		DurationMS:   1234,
		SyncMS:       120,
		LockWaitMS:   4,
		ExecMS:       900,
	}
}

func TestWriteHistoryTable(t *testing.T) {
	t.Parallel()

	rec := historyRecord("inv-1")
	rec.ExitCode = 21
	rec.FailureKind = "worker_unavailable"

	var out strings.Builder
	if err := writeHistory(&out, []runlog.Record{rec, historyRecord("inv-2")}, false); err != nil {
		t.Fatalf("writeHistory: %v", err)
	}
	lines := strings.Split(strings.TrimRight(out.String(), "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("got %d lines, want header plus two records:\n%s", len(lines), out.String())
	}
	for _, column := range historyColumns {
		if !strings.Contains(lines[0], column) {
			t.Errorf("header %q is missing column %q", lines[0], column)
		}
	}
	// The caller reads local wall-clock time; the record stores RFC 3339.
	if want := "2026-08-26 09:30:15"; !strings.HasPrefix(lines[1], want) {
		t.Errorf("first record %q does not start with %q", lines[1], want)
	}
	for _, cell := range []string{"inv-1", "21", "worker_unavailable", "1234", "120", "4", "900"} {
		if !strings.Contains(lines[1], cell) {
			t.Errorf("first record %q is missing %q", lines[1], cell)
		}
	}
	// An absent failure_kind must still occupy its column.
	if !strings.Contains(lines[2], " - ") {
		t.Errorf("second record %q does not render an empty failure_kind as a dash", lines[2])
	}
}

// Records arrive newest first from the reader, and the rendering must not
// reorder them: the whole point of `--last N` is that the top line is the most
// recent run.
func TestWriteHistoryPreservesOrder(t *testing.T) {
	t.Parallel()

	var out strings.Builder
	if err := writeHistory(&out, []runlog.Record{historyRecord("newest"), historyRecord("older")}, false); err != nil {
		t.Fatalf("writeHistory: %v", err)
	}
	if newest, older := strings.Index(out.String(), "newest"), strings.Index(out.String(), "older"); newest > older {
		t.Errorf("newest record is not first:\n%s", out.String())
	}
}

// --json must stay machine-readable: one record per line, decoding back to the
// same field set history.jsonl carries.
func TestWriteHistoryJSONLines(t *testing.T) {
	t.Parallel()

	var out strings.Builder
	if err := writeHistory(&out, []runlog.Record{historyRecord("inv-1"), historyRecord("inv-2")}, true); err != nil {
		t.Fatalf("writeHistory: %v", err)
	}
	lines := strings.Split(strings.TrimRight(out.String(), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("got %d JSON lines, want 2:\n%s", len(lines), out.String())
	}
	var decoded runlog.Record
	if err := json.Unmarshal([]byte(lines[0]), &decoded); err != nil {
		t.Fatalf("decode first line: %v", err)
	}
	if decoded.InvocationID != "inv-1" {
		t.Errorf("first line invocation_id = %q, want inv-1", decoded.InvocationID)
	}
	// The stored RFC 3339 stamp is what --json carries, unlike the table.
	if !strings.Contains(lines[0], `"started_at":"`+historyRecord("inv-1").StartedAt+`"`) {
		t.Errorf("first line does not carry the stored started_at: %s", lines[0])
	}
}

func TestWriteHistoryEmpty(t *testing.T) {
	t.Parallel()

	var text strings.Builder
	if err := writeHistory(&text, nil, false); err != nil {
		t.Fatalf("writeHistory: %v", err)
	}
	if got := strings.TrimSpace(text.String()); got != historyEmpty {
		t.Errorf("empty history printed %q, want %q", got, historyEmpty)
	}

	// In --json mode the same case emits nothing, because a prose line would
	// break a consumer parsing stdout as JSON lines.
	var jsonOut strings.Builder
	if err := writeHistory(&jsonOut, nil, true); err != nil {
		t.Fatalf("writeHistory --json: %v", err)
	}
	if jsonOut.String() != "" {
		t.Errorf("empty --json history printed %q, want nothing", jsonOut.String())
	}
}

// A record whose stamp cannot be parsed is still evidence: the row must survive
// with its raw value rather than being dropped or blanked.
func TestWriteHistoryUnparsableTimestamp(t *testing.T) {
	t.Parallel()

	rec := historyRecord("inv-1")
	rec.StartedAt = "not-a-timestamp"
	var out strings.Builder
	if err := writeHistory(&out, []runlog.Record{rec}, false); err != nil {
		t.Fatalf("writeHistory: %v", err)
	}
	if !strings.Contains(out.String(), "not-a-timestamp") {
		t.Errorf("unparsable started_at was not rendered verbatim:\n%s", out.String())
	}
}
