//go:build linux

package exec

import (
	"context"
	"os"
	osexec "os/exec"
	"strings"
	"testing"
	"time"
)

const foregroundTTYHelper = "REXEC_EXEC_FOREGROUND_TTY_HELPER"

func TestRunPreservesForegroundTerminalInput(t *testing.T) {
	if os.Getenv(foregroundTTYHelper) == "1" {
		if !foregroundTerminal(os.Stdin) {
			t.Fatal("script helper stdin is not detected as the foreground terminal")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		code, err := Run(ctx, Cmd{
			Argv:   []string{"sh", "-c", `read value && test "$value" = "interactive input"`},
			Stdin:  os.Stdin,
			Stdout: os.Stdout,
			Stderr: os.Stderr,
		})
		if code != 0 || err != nil {
			t.Fatalf("Run() with foreground tty = (%d, %v), want (0, nil)", code, err)
		}
		return
	}

	script, err := osexec.LookPath("script")
	if err != nil {
		t.Skip("util-linux script is unavailable")
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatalf("locating test executable: %v", err)
	}
	command := shellSingleQuote(executable) + " -test.run=^TestRunPreservesForegroundTerminalInput$"
	cmd := osexec.Command(script, "-q", "-e", "-c", command, "/dev/null") // #nosec G204 -- LookPath resolved the fixed test utility.
	cmd.Env = append(os.Environ(), foregroundTTYHelper+"=1")
	cmd.Stdin = strings.NewReader("interactive input\n")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("foreground tty helper: %v\n%s", err, output)
	}
}

func TestForegroundTerminalRejectsRedirectedCharacterDevice(t *testing.T) {
	t.Parallel()

	devNull, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatalf("opening %s: %v", os.DevNull, err)
	}
	t.Cleanup(func() {
		if err := devNull.Close(); err != nil {
			t.Errorf("closing %s: %v", os.DevNull, err)
		}
	})
	if foregroundTerminal(devNull) {
		t.Fatal("foregroundTerminal(/dev/null) = true, want false")
	}
}

func shellSingleQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}
