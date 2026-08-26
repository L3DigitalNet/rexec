package runlog

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// writeGeneration lays down one history generation with records whose
// invocation ids are the given ids in file order (oldest first), which is the
// order Append produces.
func writeGeneration(t *testing.T, dir, name string, ids ...string) {
	t.Helper()
	var body []byte
	for _, id := range ids {
		rec := sample()
		rec.InvocationID = id
		line, err := json.Marshal(rec)
		if err != nil {
			t.Fatalf("marshal record %s: %v", id, err)
		}
		body = append(body, line...)
		body = append(body, '\n')
	}
	if err := os.WriteFile(filepath.Join(dir, name), body, 0o600); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
}

func ids(entries []Entry) []string {
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.Record.InvocationID)
	}
	return out
}

func logDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), DirName)
	if err := os.Mkdir(dir, dirPerm); err != nil {
		t.Fatalf("create log directory: %v", err)
	}
	return dir
}

func TestReadLastNewestFirst(t *testing.T) {
	t.Parallel()

	dir := logDir(t)
	writeGeneration(t, dir, HistoryName, "a", "b", "c")

	records, err := ReadLast(dir, 2)
	if err != nil {
		t.Fatalf("ReadLast: %v", err)
	}
	if want := []string{"c", "b"}; !slices.Equal(ids(records), want) {
		t.Errorf("ReadLast ids = %v, want %v", ids(records), want)
	}
}

// A request larger than the current generation must continue into the rotated
// one: rotation is invisible to the caller, who asked for the last N records of
// the repository, not of a file.
func TestReadLastSpansRotatedGeneration(t *testing.T) {
	t.Parallel()

	dir := logDir(t)
	writeGeneration(t, dir, RotatedHistoryName, "old1", "old2")
	writeGeneration(t, dir, HistoryName, "new1", "new2")

	records, err := ReadLast(dir, 3)
	if err != nil {
		t.Fatalf("ReadLast: %v", err)
	}
	if want := []string{"new2", "new1", "old2"}; !slices.Equal(ids(records), want) {
		t.Errorf("ReadLast ids = %v, want %v", ids(records), want)
	}
}

// The reader takes no lock, so a concurrent append is observable as a partial
// final line. That must cost the caller only the torn record.
func TestReadLastToleratesTornFinalLine(t *testing.T) {
	t.Parallel()

	dir := logDir(t)
	writeGeneration(t, dir, HistoryName, "a", "b")
	f, err := os.OpenFile(filepath.Join(dir, HistoryName), os.O_APPEND|os.O_WRONLY, 0o600) // #nosec G304 -- dir is the test's own logDir(t) fixture.
	if err != nil {
		t.Fatalf("open history for append: %v", err)
	}
	if _, err := f.WriteString(`{"invocation_id":"tor`); err != nil {
		t.Fatalf("append torn line: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close history: %v", err)
	}

	records, skipped, err := readLast(dir, 5)
	if err != nil {
		t.Fatalf("readLast: %v", err)
	}
	if skipped != 1 {
		t.Errorf("skipped = %d, want 1", skipped)
	}
	if want := []string{"b", "a"}; !slices.Equal(ids(records), want) {
		t.Errorf("readLast ids = %v, want %v", ids(records), want)
	}
}

// A repository that has never run rexec, or one whose log was removed, has no
// history rather than a fault: `rexec history` must print its empty answer and
// exit 0 there.
func TestReadLastMissingFilesAreEmpty(t *testing.T) {
	t.Parallel()

	t.Run("missing directory", func(t *testing.T) {
		t.Parallel()
		records, err := ReadLast(filepath.Join(t.TempDir(), DirName), 5)
		if err != nil || len(records) != 0 {
			t.Fatalf("ReadLast = %v, %v; want empty, nil", records, err)
		}
	})

	t.Run("empty directory", func(t *testing.T) {
		t.Parallel()
		records, err := ReadLast(logDir(t), 5)
		if err != nil || len(records) != 0 {
			t.Fatalf("ReadLast = %v, %v; want empty, nil", records, err)
		}
	})
}

// The reader must never create or modify anything: a `rexec history` run inside
// a repository with logging turned off may not leave a log behind.
func TestReadLastWritesNothing(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	dir := filepath.Join(root, DirName)
	if _, err := ReadLast(dir, 5); err != nil {
		t.Fatalf("ReadLast: %v", err)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatalf("read root: %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("ReadLast created %d entries, want none", len(entries))
	}
}

// A log directory replaced by something unreadable is a real fault, not an
// empty history, and must reach the caller as an error.
func TestReadLastUnreadableFileErrors(t *testing.T) {
	t.Parallel()

	dir := logDir(t)
	if err := os.Mkdir(filepath.Join(dir, HistoryName), dirPerm); err != nil {
		t.Fatalf("plant directory in place of history: %v", err)
	}
	if _, err := ReadLast(dir, 5); err == nil {
		t.Error("ReadLast on a non-regular history returned no error")
	}
}

func TestReadLastNonPositiveCount(t *testing.T) {
	t.Parallel()

	dir := logDir(t)
	writeGeneration(t, dir, HistoryName, "a")
	records, err := ReadLast(dir, 0)
	if err != nil || len(records) != 0 {
		t.Fatalf("ReadLast(0) = %v, %v; want empty, nil", records, err)
	}
}

// The record shape is the log's contract with its readers, so a decoded record
// must carry the same values the writer persisted.
func TestReadLastPreservesFields(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	l, err := New(root, 0)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	want := sample()
	if err := l.Append(want); err != nil {
		t.Fatalf("Append: %v", err)
	}

	records, err := ReadLast(l.Dir(), 1)
	if err != nil {
		t.Fatalf("ReadLast: %v", err)
	}
	if len(records) != 1 {
		t.Fatalf("ReadLast returned %d records, want 1", len(records))
	}
	got, err := json.Marshal(records[0].Record)
	if err != nil {
		t.Fatalf("re-marshal: %v", err)
	}
	wantJSON, err := json.Marshal(want)
	if err != nil {
		t.Fatalf("marshal expected: %v", err)
	}
	if string(got) != string(wantJSON) {
		t.Errorf("round trip\n got %s\nwant %s", got, wantJSON)
	}
}

// FR-024 makes the raw line, not the decoded record, the contract of
// `rexec history --json`. This fixture is deliberately hostile to a
// re-marshalling reader: the keys are out of struct order, the separators carry
// extra spaces, and "operator" is a field this build does not define, so any
// decode-then-encode path would visibly rewrite it.
func TestReadLastRetainsRawLine(t *testing.T) {
	t.Parallel()

	dir := logDir(t)
	line := `{ "invocation_id" : "odd" ,  "exit_code": 0, "mode":"remote", "operator":"future-rexec", "started_at":"2026-08-26T09:30:15-04:00" }`
	if err := os.WriteFile(filepath.Join(dir, HistoryName), []byte(line+"\n"), 0o600); err != nil {
		t.Fatalf("write history: %v", err)
	}

	entries, err := ReadLast(dir, 1)
	if err != nil {
		t.Fatalf("ReadLast: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("ReadLast returned %d entries, want 1", len(entries))
	}
	if got := string(entries[0].Raw); got != line {
		t.Errorf("Raw =\n %s\nwant\n %s", got, line)
	}
	if entries[0].Record.InvocationID != "odd" {
		t.Errorf("Record.InvocationID = %q, want odd", entries[0].Record.InvocationID)
	}
}
