package winproc

import (
	"errors"
	"fmt"
	"os"
	"time"

	"golang.org/x/sys/windows"
)

const stopWait = 3 * time.Second

// Terminate ends the process named by id, after checking it is still the same
// process and is allowed to be stopped. It is a hard stop: the process gets no
// chance to save anything. Every tool that stops a process calls this.
func Terminate(id ID) error {
	return terminate(id, Take, uint32(os.Getpid()))
}

func terminate(id ID, take func() (*Snapshot, error), self uint32) error {
	// 1. Without a start time the process cannot be told apart from a later one.
	if id.Started.IsZero() {
		return fmt.Errorf("%w (PID %d: start time unknown)", ErrNeedsAdmin, id.PID)
	}

	// 2. A fresh snapshot, and the same rules the UI showed.
	snap, err := take()
	if err != nil {
		return fmt.Errorf("take process snapshot: %w", err)
	}
	if err := snap.check(id.PID, self); err != nil {
		return err
	}

	// 3. One handle for the check and the stop, so the PID cannot be reused in between.
	h, err := windows.OpenProcess(windows.PROCESS_TERMINATE|windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, id.PID)
	if err != nil {
		switch {
		case errors.Is(err, windows.ERROR_INVALID_PARAMETER): // no such PID
			return ErrGone
		case errors.Is(err, windows.ERROR_ACCESS_DENIED):
			return fmt.Errorf("%w (PID %d)", ErrNeedsAdmin, id.PID)
		}
		return fmt.Errorf("open PID %d: %w", id.PID, err)
	}
	defer windows.CloseHandle(h)

	// 4. Read the start time through that handle and compare.
	if got := startTime(h); got.IsZero() || !got.Equal(id.Started) {
		return fmt.Errorf("%w (PID %d)", ErrChanged, id.PID)
	}
	if exited(h) {
		return ErrGone
	}

	// 5. Stop it through the same handle, then wait for it to be gone.
	if err := windows.TerminateProcess(h, 1); err != nil {
		if exited(h) { // stopping an ended process reports access denied
			return ErrGone
		}
		if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
			return fmt.Errorf("%w (PID %d)", ErrNeedsAdmin, id.PID)
		}
		return fmt.Errorf("terminate PID %d: %w", id.PID, err)
	}
	ev, err := windows.WaitForSingleObject(h, uint32(stopWait/time.Millisecond))
	if err != nil {
		return fmt.Errorf("wait for PID %d: %w", id.PID, err)
	}
	if ev != windows.WAIT_OBJECT_0 {
		return fmt.Errorf("PID %d did not end within %v", id.PID, stopWait)
	}
	return nil
}

// exited reports whether the process behind h has already ended.
func exited(h windows.Handle) bool {
	ev, err := windows.WaitForSingleObject(h, 0)
	return err == nil && ev == windows.WAIT_OBJECT_0
}
