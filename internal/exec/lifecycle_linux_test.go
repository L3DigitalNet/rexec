//go:build linux

// These private shell subprocesses use Linux /proc to distinguish unreaped
// leaders and dead descendants from processes that still consume resources.
package exec_test

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/L3DigitalNet/rexec/internal/exec"
)

func TestCancellationKillsTermIgnoringDescendant(t *testing.T) {
	for _, leaderIgnores := range []bool{false, true} {
		t.Run(strconv.FormatBool(leaderIgnores), func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			pidFile := filepath.Join(t.TempDir(), "pid")
			prefix := ""
			if leaderIgnores {
				prefix = "trap '' TERM; "
			}
			proc, err := exec.Start(ctx, exec.Cmd{Argv: []string{"sh", "-c", prefix + `sh -c 'trap "" TERM; echo $$ > "$1"; exec sleep 300' child "$1" & wait`, "leader", pidFile}, Stdout: io.Discard, Stderr: io.Discard})
			if err != nil {
				t.Fatal(err)
			}
			var pid int
			deadline := time.Now().Add(5 * time.Second)
			for pid == 0 && time.Now().Before(deadline) {
				data, readErr := os.ReadFile(pidFile) // #nosec G304 -- PID file in this test's private temporary directory.
				if readErr == nil {
					pid, err = strconv.Atoi(strings.TrimSpace(string(data)))
					if err != nil {
						t.Fatal(err)
					}
				}
				if pid == 0 {
					time.Sleep(time.Millisecond)
				}
			}
			if pid == 0 {
				t.Fatal("child did not publish PID")
			}
			t.Cleanup(func() {
				if err := syscall.Kill(pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
					t.Error(err)
				}
			})
			cancel()
			select {
			case result := <-proc.Exit():
				if !exec.IsCancel(result.Err) {
					t.Fatalf("result = %+v, want cancellation", result)
				}
			case <-time.After(6 * time.Second):
				t.Fatal("cancelled command did not finish")
			}
			// A killed orphan can remain a zombie until the worker's init reaps it.
			deadline = time.Now().Add(time.Second)
			for {
				data, readErr := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
				if os.IsNotExist(readErr) || errors.Is(readErr, syscall.ESRCH) {
					break
				}
				if readErr != nil {
					t.Fatal(readErr)
				}
				fields := strings.Fields(string(data)[strings.LastIndexByte(string(data), ')')+1:])
				if fields[0] == "Z" {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("descendant %d remains live in state %s", pid, fields[0])
				}
				time.Sleep(time.Millisecond)
			}
		})
	}
}

type heldOutput struct {
	once    sync.Once
	entered chan struct{}
	release chan struct{}
	data    strings.Builder
}

func (w *heldOutput) Write(p []byte) (int, error) {
	w.once.Do(func() { close(w.entered) })
	<-w.release
	return w.data.Write(p)
}

func TestSlowOutputPreservesStatus(t *testing.T) {
	for _, code := range []int{0, 7} {
		t.Run(strconv.Itoa(code), func(t *testing.T) {
			out := &heldOutput{entered: make(chan struct{}), release: make(chan struct{})}
			var once sync.Once
			release := func() { once.Do(func() { close(out.release) }) }
			t.Cleanup(release)
			proc, err := exec.Start(context.Background(), exec.Cmd{Argv: []string{"sh", "-c", "printf payload; exit " + strconv.Itoa(code)}, Stdout: out, Stderr: io.Discard})
			if err != nil {
				t.Fatal(err)
			}
			select {
			case <-out.entered:
			case <-time.After(5 * time.Second):
				t.Fatal("output did not reach sink")
			}
			// Hold the final write past the two-second cancellation grace.
			time.Sleep(2500 * time.Millisecond)
			release()
			select {
			case result := <-proc.Exit():
				if result.Code != code || result.Err != nil || out.data.String() != "payload" {
					t.Fatalf("result = %+v, output=%q; want code=%d, nil, payload", result, out.data.String(), code)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("command did not finish after sink release")
			}
		})
	}
}

func TestCancellationDuringOutputDrainPinsGroupLeader(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dir := t.TempDir()
	childFile, leaderFile := filepath.Join(dir, "child"), filepath.Join(dir, "leader")
	out := &heldOutput{entered: make(chan struct{}), release: make(chan struct{})}
	var once sync.Once
	release := func() { once.Do(func() { close(out.release) }) }
	t.Cleanup(release)
	proc, err := exec.Start(ctx, exec.Cmd{Argv: []string{"sh", "-c", `echo $$ > "$2"; sh -c 'trap "" TERM; echo $$ > "$1"; exec sleep 300' child "$1" & while [ ! -s "$1" ]; do sleep 0.01; done; printf payload`, "leader", childFile, leaderFile}, Stdout: out, Stderr: io.Discard})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-out.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("output did not reach sink")
	}
	readPID := func(path string) int {
		data, err := os.ReadFile(path) // #nosec G304 -- callers supply only this test's temporary PID files.
		if err != nil {
			t.Fatal(err)
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
		if err != nil {
			t.Fatal(err)
		}
		return pid
	}
	child, leader := readPID(childFile), readPID(leaderFile)
	t.Cleanup(func() {
		if err := syscall.Kill(child, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
			t.Error(err)
		}
	})
	state := func(pid int) string {
		data, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
		if os.IsNotExist(err) || errors.Is(err, syscall.ESRCH) {
			return "gone"
		}
		if err != nil {
			t.Fatal(err)
		}
		return strings.Fields(string(data)[strings.LastIndexByte(string(data), ')')+1:])[0]
	}
	deadline := time.Now().Add(5 * time.Second)
	for state(leader) != "Z" {
		if time.Now().After(deadline) {
			t.Fatal("leader did not remain unreaped during output drain")
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	time.Sleep(100 * time.Millisecond)
	if got := state(leader); got != "Z" {
		t.Fatalf("leader state during TERM grace = %s, want unreaped zombie", got)
	}
	// Let the caller's writer return while the group is still in TERM grace.
	release()
	select {
	case result := <-proc.Exit():
		if !exec.IsCancel(result.Err) {
			t.Fatalf("result = %+v, want cancellation", result)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("cancelled drain did not finish")
	}
	if got := state(leader); got != "gone" {
		t.Fatalf("leader after completion = %s, want reaped", got)
	}
	deadline = time.Now().Add(time.Second)
	for got := state(child); got != "gone" && got != "Z"; got = state(child) {
		if time.Now().After(deadline) {
			t.Fatalf("child after completion = %s, want dead", got)
		}
		time.Sleep(time.Millisecond)
	}
}
