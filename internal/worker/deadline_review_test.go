package worker

import (
	"bytes"
	"encoding/base64"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// These deadline probes use the Linux worker fixture's POSIX shell and sleep
// to block an external helper without downloading tools or contacting a worker.
func TestReviewTransactionTimeoutIncludesForegroundHelpers(t *testing.T) {
	for _, helper := range []string{"grep", "awk", "tr", "base64", "receipt-output-tr"} {
		t.Run(helper, func(t *testing.T) {
			w := newFakeWorker(t)
			c := w.converger()
			req := newRequest(t, w, coreTool("node", "22.11.0"))
			id := req.Identities[0]
			var previous []byte
			var err error
			if helper == "base64" {
				if _, err := c.Converge(t.Context(), req); err != nil {
					t.Fatal(err)
				}
				previous, err = os.ReadFile(w.receiptPath(id))
				if err != nil {
					t.Fatal(err)
				}
			}
			// Keep the warm-up above on the fixture's normal deadline. Only the
			// transaction under test should use the short watchdog.
			c.Params.DeadlineSeconds = 1
			// A ten-second helper distinguishes prompt cancellation from deferred
			// TERM classification after a foreground pipeline eventually finishes.
			script := "#!/bin/sh\nsleep 10 &\nchild=$!\nprintf '%s\\n' \"$child\" >\"${0%/*}/../helper.pid\"\nwait \"$child\"\n"
			command := helper
			if helper == "receipt-output-tr" {
				// The watchdog also covers a full cold install before this final
				// helper starts. Give it room to reach publication on a busy runner
				// while retaining the six-second bound on the entire transaction.
				c.Params.DeadlineSeconds = 3
				command = "tr"
				// Pass the install-path encoding, then block receipt encoding after
				// publication. A timeout must withdraw that newly published receipt.
				script = `#!/bin/sh
input="${0%/*}/../tr.input"
/usr/bin/cat >"$input"
IFS= read -r prefix <"$input"
case "$prefix" in
  eyJ*)
    sleep 10 &
    child=$!
    printf '%s\n' "$child" >"${0%/*}/../helper.pid"
    wait "$child"
    ;;
esac
exec /usr/bin/tr "$@" <"$input"
`
			}
			if err := os.WriteFile(filepath.Join(w.binDir, command), []byte(script), 0o755); err != nil { //nolint:gosec // private executable fixture
				t.Fatal(err)
			}
			started := time.Now()
			if helper != "base64" {
				_, err = c.Converge(t.Context(), req)
				if got := ReasonOf(err); got != ReasonTimeout {
					t.Fatalf("blocked %s helper: reason=%q err=%v, want %q", helper, got, err, ReasonTimeout)
				}
			} else {
				argv, argvErr := ConvergeArgv(w.layout, id, c.Params, true, base64.StdEncoding.EncodeToString(previous))
				if argvErr != nil {
					t.Fatal(argvErr)
				}
				cfg, cfgErr := MiseConfig(id)
				if cfgErr != nil {
					t.Fatal(cfgErr)
				}
				var output bytes.Buffer
				// Invoke the replacement directly so the stub blocks the acquired-lock
				// snapshot check, rather than the preceding unlocked warm lookup.
				code, runErr := w.transport().Run(t.Context(), Op{Name: "converge", Argv: argv,
					Stdin: strings.NewReader(base64.StdEncoding.EncodeToString(cfg) + "\nABORT\n"), Stdout: &output})
				if runErr != nil || code != statusTimeout {
					t.Fatalf("blocked snapshot helper: code=%d err=%v output=%q, want code %d", code, runErr, output.String(), statusTimeout)
				}
			}
			if elapsed := time.Since(started); elapsed > 6*time.Second {
				t.Fatalf("blocked %s helper took %s, want at most 6s", helper, elapsed)
			}
			if helper != "base64" {
				if _, err := os.Stat(w.receiptPath(id)); !os.IsNotExist(err) {
					t.Fatalf("receipt exists after helper timeout: %v", err)
				}
			} else {
				after, err := os.ReadFile(w.receiptPath(id))
				if err != nil || !bytes.Equal(previous, after) {
					t.Fatalf("snapshot timeout altered existing receipt: err=%v", err)
				}
			}
			pidBytes, err := os.ReadFile(filepath.Join(w.root, "helper.pid"))
			if err != nil {
				t.Fatal(err)
			}
			pid, err := strconv.Atoi(strings.TrimSpace(string(pidBytes)))
			if err != nil {
				t.Fatal(err)
			}
			waitFor(t, 5*time.Second, func() bool { return syscall.Kill(pid, 0) != nil })
			assertColdLockReleased(t, w, 0)
		})
	}
}

func TestReviewCapturePreservesCommandSubstitutionWhitespace(t *testing.T) {
	w := newFakeWorker(t)
	start := strings.Index(convergeScript, "read_capture() {")
	end := strings.Index(convergeScript, "capture_phase() {")
	if start < 0 || end <= start {
		t.Fatal("production capture helper is missing")
	}
	script := "set -u\n" + convergeScript[start:end] + `read_capture "$1"; printf '%s' "$captured"`
	for _, raw := range []string{"", "  spaces\t", "unterminated", "two\nlines\n", "embedded\n\nblank\n\n", "carriage\r\n\n", "\n\n"} {
		t.Run(strconv.Quote(raw), func(t *testing.T) {
			file := filepath.Join(w.root, "capture-input")
			if err := os.WriteFile(file, []byte(raw), 0o600); err != nil {
				t.Fatal(err)
			}
			var output bytes.Buffer
			code, err := w.transport().Run(t.Context(), Op{Name: "capture-fixture",
				Argv: []string{"sh", "-c", script, "rexec-capture", file}, Stdout: &output})
			want := strings.TrimRight(raw, "\n")
			if err != nil || code != 0 || output.String() != want {
				t.Fatalf("capture(%q): code=%d err=%v output=%q, want code 0 and %q", raw, code, err, output.String(), want)
			}
		})
	}
}
