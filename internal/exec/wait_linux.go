// Linux subprocess ownership requires waitid with WNOWAIT: observing exit
// without reaping pins the process-group identity until escalation is done.
package exec

import (
	"context"
	"errors"
	"io"
	"os"
	osexec "os/exec"
	"reflect"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

func prepareCommand(cmd *osexec.Cmd) ([]outputStream, error) {
	// os/exec reaps before joining its copiers. Owning the output pipes lets
	// us retain the unreaped leader during slow draining and cancellation.
	cmd.Cancel = nil
	cmd.WaitDelay = 0
	stdout, stderr := cmd.Stdout, cmd.Stderr
	shared := stdout != nil && reflect.TypeOf(stdout).Comparable() && stdout == stderr
	var streams []outputStream
	if _, direct := stdout.(*os.File); !direct {
		cmd.Stdout = nil
		reader, err := cmd.StdoutPipe()
		if err != nil {
			return nil, err
		}
		streams = append(streams, outputStream{reader: reader, writer: stdout})
		if shared {
			cmd.Stderr = cmd.Stdout
			return streams, nil
		}
	}
	if _, direct := stderr.(*os.File); !direct {
		cmd.Stderr = nil
		reader, err := cmd.StderrPipe()
		if err != nil {
			for _, stream := range streams {
				err = errors.Join(err, stream.reader.Close())
			}
			if len(streams) != 0 {
				err = errors.Join(err, cmd.Stdout.(*os.File).Close())
			}
			return nil, err
		}
		streams = append(streams, outputStream{reader: reader, writer: stderr})
	}
	return streams, nil
}

func waitCommand(ctx context.Context, cmd *osexec.Cmd, cancellationSent *atomic.Bool, streams []outputStream) error {
	// WNOWAIT observes exit without releasing the leader's PID/PGID. Only
	// this owner calls cmd.Wait, after the final possible group signal.
	exited := make(chan error, 1)
	go func() {
		var info unix.Siginfo
		var err error
		for {
			err = unix.Waitid(unix.P_PID, cmd.Process.Pid, &info, unix.WEXITED|unix.WNOWAIT, nil)
			if !errors.Is(err, syscall.EINTR) {
				break
			}
		}
		exited <- err
	}()
	drained := make(chan error, len(streams))
	for _, stream := range streams {
		go func() {
			_, err := io.Copy(stream.writer, stream.reader)
			closeErr := stream.reader.Close()
			if !errors.Is(closeErr, os.ErrClosed) {
				err = errors.Join(err, closeErr)
			}
			drained <- err
		}()
	}
	remaining := len(streams)
	var observationErr, copyErr error
	for exited != nil || remaining > 0 {
		select {
		case observationErr = <-exited:
			exited = nil
			if observationErr != nil {
				// A failed observation cannot prove that the numeric group is
				// still ours. Reap through os/exec without a group signal.
				killErr := cmd.Process.Kill()
				if errors.Is(killErr, os.ErrProcessDone) {
					killErr = nil
				}
				closeErr := closeStreams(streams)
				discardDrains(drained, remaining)
				cmd.WaitDelay = terminateGrace
				return errors.Join(observationErr, killErr, closeErr, cmd.Wait())
			}
		case err := <-drained:
			remaining--
			copyErr = errors.Join(copyErr, err)
		case <-ctx.Done():
			// Completed status and already-drained output win over a late
			// cancellation, even if select chose the context first.
			if exited != nil {
				select {
				case observationErr = <-exited:
					exited = nil
				default:
				}
			}
		drainReady:
			for remaining > 0 {
				select {
				case err := <-drained:
					remaining--
					copyErr = errors.Join(copyErr, err)
				default:
					break drainReady
				}
			}
			if exited == nil && observationErr == nil && remaining == 0 {
				return errors.Join(cmd.Wait(), copyErr)
			}
			if observationErr != nil {
				killErr := cmd.Process.Kill()
				if errors.Is(killErr, os.ErrProcessDone) {
					killErr = nil
				}
				closeErr := closeStreams(streams)
				discardDrains(drained, remaining)
				cmd.WaitDelay = terminateGrace
				return errors.Join(observationErr, killErr, closeErr, cmd.Wait())
			}
			if err := terminate(cmd); err != nil && !errors.Is(err, syscall.ESRCH) && !errors.Is(err, os.ErrProcessDone) {
				killErr := cmd.Process.Kill()
				closeErr := closeStreams(streams)
				if exited != nil {
					observationErr = <-exited
				}
				discardDrains(drained, remaining)
				cmd.WaitDelay = terminateGrace
				return errors.Join(err, killErr, closeErr, observationErr, cmd.Wait())
			}
			cancellationSent.Store(true)
			// Even if TERM exits the leader, an ignoring descendant may
			// remain. Keep the zombie leader pinned for the full grace.
			timer := time.NewTimer(terminateGrace)
			<-timer.C
			killErr := killCommand(cmd)
			if errors.Is(killErr, syscall.ESRCH) || errors.Is(killErr, os.ErrProcessDone) {
				killErr = nil
			}
			// Closing our readers releases inherited output descriptors;
			// an arbitrary caller writer must still return from Write.
			killErr = errors.Join(killErr, closeStreams(streams))
			if exited != nil {
				observationErr = <-exited
			}
			discardDrains(drained, remaining)
			cmd.WaitDelay = terminateGrace
			return errors.Join(killErr, observationErr, cmd.Wait())
		}
	}
	return errors.Join(cmd.Wait(), copyErr)
}

func closeStreams(streams []outputStream) error {
	var closeErr error
	for _, stream := range streams {
		// The copy goroutine and os/exec also close these private pipe
		// readers. Closing again is harmless; no caller descriptor is owned.
		if err := stream.reader.Close(); !errors.Is(err, os.ErrClosed) {
			closeErr = errors.Join(closeErr, err)
		}
	}
	return closeErr
}

// discardDrains waits for the remaining copy goroutines on a forced-stop
// path. Their errors are dropped deliberately: closeStreams has just closed
// the readers under them, so a copy failure there is the expected consequence
// of the kill, not an independent fault to report alongside it.
func discardDrains(drained <-chan error, remaining int) {
	for ; remaining > 0; remaining-- {
		err := <-drained
		_ = err
	}
}

// setParentDeathSignal arms SIGTERM as the child's parent-death signal. It
// lives in this Linux-only file because SysProcAttr.Pdeathsig does not exist
// on Darwin, where process_unix.go also compiles. The signal follows the
// forking thread's exit, which StartDetached's locked thread accounts for.
func setParentDeathSignal(attr *syscall.SysProcAttr) {
	attr.Pdeathsig = syscall.SIGTERM
}

func killCommand(cmd *osexec.Cmd) error {
	if leadsProcessGroup(cmd) {
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	return cmd.Process.Kill()
}
