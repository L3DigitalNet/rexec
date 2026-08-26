// Reading side of the repository-local history, used by `rexec history`.
//
// The reader is deliberately weaker than the writer: it never creates the log
// directory, never takes .rotate.lock, and never opens anything for writing.
// Taking the rotation lock here would let a plain `rexec history` block on — or
// be blocked by — a running invocation's append, which would turn a read-only
// inspection command into a source of contention. The cost of skipping the lock
// is that a concurrent append may be observed as a torn final line, which is
// exactly the case decodeLines tolerates.

package runlog

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
)

// Entry pairs a decoded record with the exact bytes it was decoded from.
//
// Raw is the source line with its separator removed and nothing else changed:
// key order, spacing, number formatting, and any field this build does not
// define are all preserved. FR-024 requires `rexec history --json` to be
// byte-identical to the selected source lines, which re-marshalling Record
// cannot deliver — it would normalize the lexical form and silently drop the
// fields of a record written by another rexec version. Render Raw for machine
// output and Record for anything that reads fields.
type Entry struct {
	Record Record
	Raw    []byte
}

// ReadLast returns the n newest history entries from the log directory dir,
// newest first.
//
// The two generations are read as one logical stream: history.jsonl first and,
// only when it holds fewer than n records, history.jsonl.1 for the remainder.
// A missing directory or a missing generation is not an error — a repository
// that has never run rexec, or one whose log was deleted, simply has no
// history — so callers distinguish "no records" by the empty slice, never by an
// error. A non-positive n returns no records.
//
// Unparsable lines are skipped rather than failing the read, and their count is
// reported once at warn level: the last line of an actively appended JSONL file
// can be torn, and refusing to show a hundred good records because of one
// partial write would make the command useless exactly when a run is in
// flight. An unreadable file (permissions, a directory in place of the log) is
// still an error, because that is a real fault the caller must see.
func ReadLast(dir string, n int) ([]Entry, error) {
	entries, skipped, err := readLast(dir, n)
	if err != nil {
		return nil, err
	}
	if skipped > 0 {
		slog.Warn("skipped unparsable history lines", "count", skipped, "dir", dir)
	}
	return entries, nil
}

// readLast is ReadLast's testable body: it returns the skipped-line count
// instead of logging it, so a test can assert that tolerance rather than
// scraping stderr.
func readLast(dir string, n int) (entries []Entry, skipped int, err error) {
	if n <= 0 {
		return nil, 0, nil
	}

	root, err := os.OpenRoot(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, 0, nil
		}
		return nil, 0, fmt.Errorf("runlog: open %s: %w", dir, err)
	}
	defer func() { _ = root.Close() }()

	// Newest generation first: rotation renames the full history aside, so
	// history.jsonl always holds records strictly newer than history.jsonl.1.
	for _, name := range []string{HistoryName, RotatedHistoryName} {
		if len(entries) >= n {
			break
		}
		data, err := readWhole(root, filepath.Join(dir, name), name)
		if err != nil {
			return nil, 0, err
		}
		got, bad := decodeLines(data, n-len(entries))
		entries = append(entries, got...)
		skipped += bad
	}
	return entries, skipped, nil
}

// readWhole reads one generation in full, answering nil for a generation that
// does not exist.
//
// The file is bounded by [Logger.maxBytes] (5 MiB by default), so reading it
// whole is cheaper than the seek-and-scan machinery a true tail would need, and
// it gives the decoder a stable snapshot instead of a view that a concurrent
// append can extend mid-scan. openRegular is reused so the reader inherits the
// writer's refusal to follow a symlink or read a non-regular file planted in
// the log directory.
func readWhole(root *os.Root, path, name string) ([]byte, error) {
	f, err := openRegular(root, name, os.O_RDONLY, filePerm)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("runlog: open %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()

	data, err := io.ReadAll(f)
	if err != nil {
		return nil, fmt.Errorf("runlog: read %s: %w", path, err)
	}
	return data, nil
}

// decodeLines walks one generation backwards and returns at most limit entries,
// newest first, plus the number of lines it could not decode.
//
// Only the tail is decoded, so `--last N` costs N unmarshals however long the
// history is. Blank lines are ignored outright and never counted as skips: a
// trailing newline is the normal shape of the file, and a final line without
// one is the shape a torn append leaves behind — both are handled by splitting
// on the separator and trimming.
//
// The trimmed form is what json.Unmarshal sees, but Entry.Raw keeps the split
// element itself: dropping only the separator is what makes the --json stream
// byte-identical to the source lines. Raw aliases the caller's data, which is
// safe because readWhole hands over a private snapshot that nothing mutates
// afterwards.
func decodeLines(data []byte, limit int) (entries []Entry, skipped int) {
	lines := bytes.Split(data, []byte("\n"))
	for i := len(lines) - 1; i >= 0 && len(entries) < limit; i-- {
		line := bytes.TrimSpace(lines[i])
		if len(line) == 0 {
			continue
		}
		var rec Record
		if err := json.Unmarshal(line, &rec); err != nil {
			skipped++
			continue
		}
		entries = append(entries, Entry{Record: rec, Raw: lines[i]})
	}
	return entries, skipped
}
