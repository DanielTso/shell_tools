package winproc

import (
	"errors"
	"fmt"
	"os"
	"strings"
)

// Reasons a process is refused. Test with errors.Is.
var (
	ErrProtected   = errors.New("protected Windows process")
	ErrService     = errors.New("hosts a Windows service")
	ErrOwnAncestor = errors.New("is this program or one of its parents")
	ErrGone        = errors.New("process has already ended")
	ErrChanged     = errors.New("process is not the one that was listed (its PID was reused)")
	ErrNeedsAdmin  = errors.New("cannot be read or stopped without an administrator terminal")
)

// critical are Windows processes that must never be stopped, in any letter case.
var critical = []string{"csrss", "wininit", "winlogon", "services", "lsass", "smss"}

// CanTerminate reports why pid must not be stopped, or nil when it may be.
// It is for showing in the UI; Terminate applies the same rules again.
func (s *Snapshot) CanTerminate(pid uint32) error {
	return s.check(pid, uint32(os.Getpid()))
}

// check applies the rules to the snapshot's view of pid. self is the PID of
// this program, so that it and its parents are protected.
func (s *Snapshot) check(pid, self uint32) error {
	in, ok := s.info(pid)
	if !ok {
		return ErrGone
	}
	who := fmt.Sprintf("%s, PID %d", in.Name, pid)
	if pid == 0 || pid == 4 {
		return fmt.Errorf("%w (%s)", ErrProtected, who)
	}
	for _, c := range critical {
		if strings.EqualFold(baseName(in.Name), c) {
			return fmt.Errorf("%w (%s)", ErrProtected, who)
		}
	}
	if len(in.Services) > 0 {
		return fmt.Errorf("%w: %s (%s)", ErrService, strings.Join(in.Services, ", "), who)
	}
	if s.ancestors(self)[pid] {
		return fmt.Errorf("%w (%s)", ErrOwnAncestor, who)
	}
	if in.Started.IsZero() {
		return fmt.Errorf("%w (%s)", ErrNeedsAdmin, who)
	}
	return nil
}

// ancestors returns self and every parent above it. It does not check start
// times: protecting a stranger that reused a parent's PID is the safe mistake.
func (s *Snapshot) ancestors(self uint32) map[uint32]bool {
	out := map[uint32]bool{self: true}
	for pid := self; ; {
		e, ok := s.entries[pid]
		if !ok || out[e.ParentPID] {
			return out
		}
		out[e.ParentPID] = true
		pid = e.ParentPID
	}
}
