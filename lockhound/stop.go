package main

import (
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/DanielTso/shell_tools/internal/ui"
	"github.com/DanielTso/shell_tools/internal/winproc"
)

// Stopping a process always goes through winproc.Terminate, called once with
// the ID of the row that was confirmed: never an ID looked up again. One
// process only, no children.

// stopDoneMsg is the result of a stop.
type stopDoneMsg struct {
	name string
	id   winproc.ID
	err  error
}

// stopRecord keeps the newest stop result outside the model, which is copied
// on every message. If the program ends just as a stop finishes, the result
// may never reach Update, and this is where it can still be found.
type stopRecord struct {
	mu  sync.Mutex
	msg *stopDoneMsg
}

func (r *stopRecord) set(m stopDoneMsg) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.msg = &m
	r.mu.Unlock()
}

func (r *stopRecord) get() *stopDoneMsg {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.msg
}

const adminAdvice = "it needs administrator rights. Open an administrator terminal and start lockhound there."

func who(name string, pid uint32) string {
	return fmt.Sprintf("%s (PID %d)", ui.Clean(name), pid)
}

// refusalText says why a row may not be stopped, from what the scan decided. It
// is "" when the row may be stopped, and it looks nothing up.
func refusalText(r Row) string {
	err := r.refused
	if err == nil {
		return ""
	}
	w := who(r.Process, r.PID)
	switch {
	case errors.Is(err, winproc.ErrService):
		return fmt.Sprintf("%s hosts the Windows service %s. It cannot be stopped.", w, ui.Clean(strings.Join(r.Services, ", ")))
	case errors.Is(err, winproc.ErrProtected), errors.Is(err, errSystem):
		return fmt.Sprintf("%s is a Windows system process. It cannot be stopped.", w)
	case errors.Is(err, winproc.ErrOwnAncestor):
		return fmt.Sprintf("%s is this program or one of its parents. It cannot be stopped.", w)
	case errors.Is(err, winproc.ErrNeedsAdmin):
		return fmt.Sprintf("Cannot stop %s: %s", w, adminAdvice)
	case errors.Is(err, winproc.ErrGone):
		return fmt.Sprintf("%s has already ended.", w)
	}
	return fmt.Sprintf("Cannot stop %s: %s", w, ui.Clean(err.Error()))
}

// stopStatus words the result of a stop and says whether it is a warning. It
// says only what is known: never that the path is free.
func stopStatus(m stopDoneMsg) (text string, warn bool) {
	w := who(m.name, m.id.PID)
	switch {
	case m.err == nil:
		return fmt.Sprintf("Stopped %s.", w), false
	case errors.Is(m.err, winproc.ErrGone):
		return fmt.Sprintf("%s had already ended.", w), false
	case errors.Is(m.err, winproc.ErrChanged):
		return fmt.Sprintf("PID %d now belongs to another program. Nothing was stopped.", m.id.PID), true
	case errors.Is(m.err, winproc.ErrNeedsAdmin):
		return fmt.Sprintf("Cannot stop %s: %s", w, adminAdvice), true
	}
	return fmt.Sprintf("Could not stop %s: %s", w, ui.Clean(m.err.Error())), true
}
