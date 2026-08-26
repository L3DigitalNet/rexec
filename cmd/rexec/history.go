// `rexec history`: print the newest records of the repository-local execution
// log (review rec 8).
//
// The command is strictly local and read-only. It contacts no worker, takes no
// workspace lock, and writes nothing — a developer or agent must be able to ask
// "what did rexec just do here" while a long run holds the lock, and while the
// worker is unreachable.

package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/L3DigitalNet/remote-execution/internal/runlog"
	"github.com/L3DigitalNet/remote-execution/internal/workspace"
)

// historyTimeFormat renders started_at in the caller's own time zone. The
// record persists RFC 3339 so machines can parse it; a human scanning the last
// twenty runs wants local wall-clock time, and --json still carries the exact
// stored string.
const historyTimeFormat = "2006-01-02 15:04:05"

// historyEmpty is printed when the repository has no records at all, so that
// "nothing ran here" is never confused with "the command printed nothing
// because it failed".
const historyEmpty = "no history recorded"

// cmdHistory prints the selected records, newest first.
//
// Only the repository root is resolved, deliberately not a full [runContext]:
// the log directory name is fixed by internal/runlog and no configuration value
// selects it, so loading .rexec.toml would add nothing but a failure mode —
// history would become unreadable exactly in the repository whose broken
// configuration you are trying to diagnose from its records.
func cmdHistory(_ context.Context, inv targetInvocation) (int, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return statusClientOrCancelled, fmt.Errorf("determine working directory: %w", err)
	}
	ws, err := workspace.Discover(cwd)
	if err != nil {
		return statusClientOrCancelled, err
	}

	entries, err := runlog.ReadLast(filepath.Join(ws.Root, runlog.DirName), inv.opts.historyLast)
	if err != nil {
		return statusClientOrCancelled, err
	}
	if err := writeHistory(os.Stdout, entries, inv.opts.historyJSON); err != nil {
		return statusClientOrCancelled, err
	}
	return 0, nil
}

// writeHistory renders entries that are already ordered newest first.
//
// In --json mode an empty history prints nothing at all rather than the
// human-facing sentence: the mode's contract is that stdout is a stream of JSON
// lines, and a prose line there would break the jq pipeline the flag exists to
// feed.
func writeHistory(w io.Writer, entries []runlog.Entry, asJSON bool) error {
	if asJSON {
		return writeHistoryJSON(w, entries)
	}
	if len(entries) == 0 {
		_, err := fmt.Fprintln(w, historyEmpty)
		return err
	}
	return writeHistoryTable(w, entries)
}

// writeHistoryJSON copies each selected source line through unchanged, as
// FR-024 requires --json output to be byte-identical to the lines it selected.
//
// Re-marshalling runlog.Record instead would look equivalent and is the obvious
// simplification to reach for, but it silently rewrites the payload: key order
// and lexical number form become this build's, and any field written by another
// rexec version disappears, which is precisely the evidence a reader running
// `rexec history --json` after a version change needs to see.
func writeHistoryJSON(w io.Writer, entries []runlog.Entry) error {
	for _, entry := range entries {
		if _, err := w.Write(entry.Raw); err != nil {
			return fmt.Errorf("write history record %s: %w", entry.Record.InvocationID, err)
		}
		if _, err := io.WriteString(w, "\n"); err != nil {
			return fmt.Errorf("write history record %s: %w", entry.Record.InvocationID, err)
		}
	}
	return nil
}

// historyColumns are the header cells, spelled exactly like the JSON keys they
// come from so a reader can move between the table and --json without a
// translation table.
var historyColumns = []string{
	"started_at", "invocation_id", "mode", "exit_code", "failure_kind",
	"duration_ms", "sync_ms", "lock_wait_ms", "exec_ms",
}

func writeHistoryTable(w io.Writer, entries []runlog.Entry) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	if _, err := fmt.Fprintln(tw, strings.Join(historyColumns, "\t")); err != nil {
		return fmt.Errorf("write history: %w", err)
	}
	for _, entry := range entries {
		rec := entry.Record
		if _, err := fmt.Fprintln(tw, strings.Join([]string{
			historyStartedAt(rec.StartedAt),
			orDash(rec.InvocationID),
			orDash(rec.Mode),
			fmt.Sprint(rec.ExitCode),
			orDash(rec.FailureKind),
			fmt.Sprint(rec.DurationMS),
			fmt.Sprint(rec.SyncMS),
			fmt.Sprint(rec.LockWaitMS),
			fmt.Sprint(rec.ExecMS),
		}, "\t")); err != nil {
			return fmt.Errorf("write history: %w", err)
		}
	}
	if err := tw.Flush(); err != nil {
		return fmt.Errorf("write history: %w", err)
	}
	return nil
}

// historyStartedAt converts the persisted RFC 3339 stamp to local wall-clock
// time. An unparsable value is shown verbatim rather than dropped: a record
// written by a future or damaged writer is still evidence, and hiding its
// timestamp would make the row harder to correlate with diagnostics.log.
func historyStartedAt(stamp string) string {
	t, err := time.Parse(time.RFC3339, stamp)
	if err != nil {
		return orDash(stamp)
	}
	return t.Local().Format(historyTimeFormat)
}

// orDash keeps every column non-empty, so a blank cell can never make two
// columns look like one.
func orDash(value string) string {
	if value == "" {
		return "-"
	}
	return value
}
