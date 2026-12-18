package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/DanielTso/shell_tools/internal/cli"
	"github.com/DanielTso/shell_tools/internal/ui"
	"github.com/DanielTso/shell_tools/internal/winproc"
)

// How long Stop waits for the port to be free, and how often it looks.
// Variables so that tests can shorten them.
var (
	pollEvery = 200 * time.Millisecond
	pollFor   = 3 * time.Second
)

// StopResult says what Stop did and what the port looks like afterwards.
type StopResult struct {
	Stopped        []winproc.ID // processes this run ended, in order
	Freed          bool         // nothing is listening on the port any more
	TakenBy        *Row         // a new process listening on the port, if any
	TakenByParent  string       // its parent, such as "PID 12 (nodemon)"
	StillListening []Row        // holders from before the stop that were not stopped and still listen
}

// Targets lists what must be stopped for row: its children first (deepest
// first) when tree is set, then the row's process. It refuses system rows,
// processes winproc would refuse, and a row whose process is not the one that
// was listed. With tree, one refused child refuses the whole request.
func Targets(ps Processes, row Row, tree bool) ([]winproc.Info, error) {
	if row.System {
		why := "a Windows system process"
		if len(row.Services) > 0 {
			why = "hosting the Windows service " + ui.Clean(strings.Join(row.Services, ", "))
		}
		return nil, fmt.Errorf("port %d is held by %s, %s; it cannot be stopped",
			row.Port, who(row.Process, row.PID), why)
	}
	self, ok := ps.Lookup(row.PID)
	if !ok {
		return nil, fmt.Errorf("%w (PID %d)", winproc.ErrGone, row.PID)
	}
	if !row.id.Started.IsZero() && !self.Started.Equal(row.id.Started) {
		return nil, fmt.Errorf("%w (PID %d)", winproc.ErrChanged, row.PID)
	}
	if err := ps.CanTerminate(row.PID); err != nil {
		return nil, fmt.Errorf("cannot stop %s: %w", who(self.Name, row.PID), cleanErr{err})
	}
	var out []winproc.Info
	if tree {
		for _, c := range ps.Descendants(row.PID) {
			if err := ps.CanTerminate(c.PID); err != nil {
				return nil, fmt.Errorf("cannot stop the whole tree: child %s is refused: %w", who(c.Name, c.PID), cleanErr{err})
			}
			out = append(out, c)
		}
	}
	return append(out, self), nil
}

// Stop ends targets in order with stop. A target that is already gone is fine;
// any other error ends the run and is returned together with what was
// already stopped. Then it watches the port for up to pollFor.
//
// before is who held the port before the stop, by PID and start time. A holder
// that was not a target and still listens is reported in StillListening
// straight away and is not waited for. Anything else that listens, and is not
// a target, is a new process: it is TakenBy. A listener that cannot be
// identified in a poll is waited for like the others and never named; Freed is
// only set when nothing at all listens.
func Stop(ctx context.Context, src Source, stop func(winproc.ID) error, port uint16, targets []winproc.Info, before []winproc.ID) (StopResult, error) {
	var res StopResult
	for _, t := range targets {
		err := stop(t.ID)
		if errors.Is(err, winproc.ErrGone) {
			continue
		}
		if err != nil {
			return res, fmt.Errorf("stop %s: %w", who(t.Name, t.PID), cleanErr{err})
		}
		res.Stopped = append(res.Stopped, t.ID)
	}

	deadline := time.NewTimer(pollFor)
	defer deadline.Stop()
	tick := time.NewTicker(pollEvery)
	defer tick.Stop()
	for {
		seen, err := classify(src, port, targets, before)
		if err != nil {
			return res, err
		}
		res.StillListening = seen.other
		if len(seen.ours) == 0 && len(seen.fresh) == 0 && seen.unknown == 0 {
			res.Freed = len(seen.other) == 0
			return res, nil
		}
		select {
		case <-ctx.Done():
			return res, ctx.Err()
		case <-deadline.C:
			// Still held by a new process, by a target that did not let go, or
			// by a listener that could not be identified. The last is never
			// named: not knowing who it is, nothing is claimed about it.
			if len(seen.fresh) > 0 {
				res.TakenBy, res.TakenByParent = describeTaker(seen.ps, seen.fresh[0])
			}
			return res, nil
		case <-tick.C:
		}
	}
}

// listening says who is on a port, sorted by who they are to the stop.
type listening struct {
	ours  []Listener // a process that was a target
	other []Row      // held the port before the stop and was not a target
	fresh []Listener // anyone else: a new process

	// unknown counts listeners that cannot be identified in this poll: their
	// process is not in the snapshot, or started after the time stamp. They
	// still hold the port, so the port is not free, but nobody is named for them.
	unknown int

	ps Processes // the snapshot the listeners above were identified in
}

// classify reads the listeners on port and sorts them. The time is stamped
// before they are read, and a process that started after it cannot be told
// from one that reused the PID, so it counts as unknown for this poll, as does
// a listener whose process is missing from the snapshot.
func classify(src Source, port uint16, targets []winproc.Info, before []winproc.ID) (listening, error) {
	var out listening
	stamp := clock()
	holders, err := holdersOf(src, port)
	if err != nil || len(holders) == 0 {
		return out, err
	}
	ps, err := src.Processes()
	if err != nil {
		return out, fmt.Errorf("read processes: %w", err)
	}
	out.ps = ps
	var others []Listener
	for _, l := range holders {
		in, ok := ps.Lookup(l.PID)
		if !ok || !in.Started.IsZero() && in.Started.After(stamp) {
			out.unknown++ // gone, or not the process that was listening: look again
			continue
		}
		switch {
		case isTarget(targets, in.ID):
			out.ours = append(out.ours, l)
		case inIDs(before, in.ID):
			others = append(others, l)
		default:
			out.fresh = append(out.fresh, l)
		}
	}
	if len(others) > 0 {
		out.other = BuildRows(others, ps, "")
	}
	return out, nil
}

func sameID(a, b winproc.ID) bool { return a.PID == b.PID && a.Started.Equal(b.Started) }

func isTarget(infos []winproc.Info, id winproc.ID) bool {
	for _, t := range infos {
		if sameID(t.ID, id) {
			return true
		}
	}
	return false
}

func inIDs(ids []winproc.ID, id winproc.ID) bool {
	for _, x := range ids {
		if sameID(x, id) {
			return true
		}
	}
	return false
}

// holdersOf returns the listeners on port right now.
func holdersOf(src Source, port uint16) ([]Listener, error) {
	ls, err := src.Listeners()
	if err != nil {
		return nil, err
	}
	var out []Listener
	for _, l := range ls {
		if l.Port == port {
			out = append(out, l)
		}
	}
	return out, nil
}

// describeTaker names a new listener from ps, the snapshot in which it was
// identified. A second snapshot could have a different process under the same PID.
func describeTaker(ps Processes, l Listener) (*Row, string) {
	rows := BuildRows([]Listener{l}, ps, "")
	row := rows[0]
	parent := ""
	if in, ok := ps.Lookup(l.PID); ok {
		if p, ok := ps.Lookup(in.ParentPID); ok {
			parent = who(p.Name, p.PID)
		} else {
			parent = fmt.Sprintf("PID %d (no longer running)", in.ParentPID)
		}
	}
	return &row, parent
}

// runKill implements `portreaper kill PORT [--tree] [--yes]`.
func runKill(a app, port uint16, tree, yes bool) int {
	if !yes && !a.interactive() {
		fmt.Fprintln(a.err, "portreaper: kill needs --yes when there is no terminal to ask in. Nothing was stopped.")
		return cli.Usage
	}
	rows, ps, err := load(a)
	if err != nil {
		fmt.Fprintf(a.err, "portreaper: %v\n", err)
		return cli.Failure
	}
	held := Filter(rows, true, port, "")
	switch {
	case len(held) == 0:
		fmt.Fprintf(a.err, "portreaper: Nothing is listening on port %d.\n", port)
		return cli.Failure
	case len(held) > 1:
		fmt.Fprintf(a.err, "portreaper: more than one process is listening on port %d. Nothing was stopped:\n", port)
		for _, r := range held {
			fmt.Fprintf(a.err, "  PID %d  %s  %s  %s\n", r.PID, ui.Fit(r.Process, 32), strings.Join(r.Addresses, ","), ui.Clean(r.Folder))
		}
		fmt.Fprintf(a.err, "Pick one in the interactive list: portreaper %d\n", port)
		return cli.Failure
	}
	targets, err := Targets(ps, held[0], tree)
	if err != nil {
		fmt.Fprintf(a.err, "portreaper: %v\nNothing was stopped.\n", err)
		return cli.Failure
	}

	if !yes {
		fmt.Fprintf(a.out, "Port %d is held by:\n", port)
		for _, t := range targets {
			folder := ui.Clean(t.Folder)
			if t.NeedsAdmin {
				folder = "(needs admin)"
			}
			fmt.Fprintf(a.out, "  PID %d  %s  %s\n", t.PID, ui.Fit(t.Name, 32), folder)
		}
		fmt.Fprintln(a.out, "This is a hard stop: the program gets no chance to save its work.")
		if !cli.Confirm(a.in, a.out, fmt.Sprintf("Stop %d process(es)? [y/N] ", len(targets))) {
			fmt.Fprintln(a.out, "Cancelled. Nothing was stopped.")
			return cli.Cancelled
		}
	}

	res, err := Stop(context.Background(), a.src, a.stop, port, targets, holderIDs(rows, port))
	for _, id := range res.Stopped {
		fmt.Fprintf(a.out, "Stopped %s\n", describe(targets, id))
	}
	if len(res.Stopped) == 0 && err == nil {
		fmt.Fprintln(a.out, "Nothing needed stopping: the process had already ended.")
	}
	switch {
	case err != nil:
		fmt.Fprintf(a.err, "portreaper: %v\n", describeErr(err))
		return cli.Failure
	case res.Freed:
		fmt.Fprintf(a.out, "Port %d is free.\n", port)
		return cli.OK
	case res.TakenBy != nil:
		fmt.Fprintf(a.err, "portreaper: port %d was taken again by %s", port, who(res.TakenBy.Process, res.TakenBy.PID))
		if res.TakenByParent != "" {
			fmt.Fprintf(a.err, ", started by %s", ui.Clean(res.TakenByParent))
		}
		fmt.Fprintln(a.err, ".\nA watcher such as nodemon may be restarting it. Stop the parent, or use --tree on the parent's port.")
		if len(res.StillListening) > 0 {
			fmt.Fprintf(a.err, "portreaper: %s\n", stillListening(res.StillListening, port))
		}
		return cli.Failure
	case len(res.StillListening) > 0:
		fmt.Fprintf(a.err, "portreaper: %s\n", stillListening(res.StillListening, port))
		return cli.Failure
	}
	fmt.Fprintf(a.err, "portreaper: port %d is still in use.\n", port)
	return cli.Failure
}

func describe(targets []winproc.Info, id winproc.ID) string {
	for _, t := range targets {
		if t.ID == id {
			return who(t.Name, t.PID)
		}
	}
	return fmt.Sprintf("PID %d", id.PID)
}

// describeErr adds advice to the errors that have an obvious next step.
func describeErr(err error) string {
	if errors.Is(err, winproc.ErrNeedsAdmin) {
		return err.Error() + ". Open an administrator terminal and run the command again."
	}
	return err.Error()
}

// holderIDs returns who held port in rows: the PID and start time of each row
// on that port. Give it to Stop, so that it can tell a process that was
// already there from one that arrived later.
func holderIDs(rows []Row, port uint16) []winproc.ID {
	var out []winproc.ID
	for _, r := range rows {
		if r.Port == port {
			out = append(out, winproc.ID{PID: r.PID, Started: r.id.Started})
		}
	}
	return out
}

// stillListening says that processes already on the port before the stop still
// are. They were not stopped, so this is not "taken again".
func stillListening(rows []Row, port uint16) string {
	var names []string
	for _, r := range rows {
		names = append(names, who(r.Process, r.PID))
	}
	return fmt.Sprintf("port %d is still in use by %s, which was already listening.", port, strings.Join(names, ", "))
}

// stoppedNames lists the stopped processes by name, from the targets they came
// from. A process that had already ended is not in stopped, so it is not named.
func stoppedNames(targets []winproc.Info, stopped []winproc.ID) string {
	var names []string
	for _, id := range stopped {
		names = append(names, describe(targets, id))
	}
	if len(names) > 3 {
		return fmt.Sprintf("%s and %d more", strings.Join(names[:3], ", "), len(names)-3)
	}
	return strings.Join(names, ", ")
}

// describeErrTUI is describeErr for the interface, where there is no command
// to run again.
func describeErrTUI(err error) string {
	if errors.Is(err, winproc.ErrNeedsAdmin) {
		return err.Error() + ". Open an administrator terminal and start portreaper there."
	}
	return err.Error()
}

// confirmText writes the question for stopping targets (the last one is the
// process on the port, the others are its children), for a screen width cells
// wide. Process names and folders come from other programs, so each is cleaned
// alone and cut, and always comes after the words the tool wrote itself: the
// PID, the port and the "(child)" marker. Terminals count wide text in
// different ways, so a name must never sit in front of them.
func confirmText(targets []winproc.Info, port uint16, tree bool, room, width int) (string, []string) {
	main := targets[len(targets)-1]
	lead := fmt.Sprintf("Stop PID %d on port %d: ", main.PID, port)
	if tree {
		lead = fmt.Sprintf("Stop PID %d and %d child process(es): ", main.PID, len(targets)-1)
	}
	title := lead + ui.Fit(main.Name, max(1, width-len(lead)-len("?"))) + "?"

	var lines []string
	for i, t := range targets {
		if i == room && len(targets) > room+1 {
			lines = append(lines, fmt.Sprintf("... and %d more", len(targets)-i))
			break
		}
		role := ""
		if t.PID != main.PID {
			role = " (child)"
		}
		folder := ui.Clean(t.Folder)
		if t.NeedsAdmin {
			folder = "(needs admin)"
		}
		head := fmt.Sprintf("PID %d%s  ", t.PID, role)
		name := ui.Fit(t.Name, max(1, min(width/2, width-len(head)-2)))
		lines = append(lines, head+name+"  "+folder)
	}
	lines = append(lines, "This is a hard stop: the program gets no chance to save its work.")
	return title, lines
}

// who names a process in a message: the PID first, then its name, which came
// from another program, so it is cleaned and cut.
func who(name string, pid uint32) string {
	return fmt.Sprintf("PID %d (%s)", pid, ui.Fit(name, 32))
}

// cleanErr is err with its text cleaned. Messages from winproc hold the name of
// the program, which came from another program. It still matches what it wraps.
type cleanErr struct{ err error }

func (e cleanErr) Error() string { return ui.Clean(e.err.Error()) }
func (e cleanErr) Unwrap() error { return e.err }

// stoppingText is the status while a stop runs. The name is cut to fit a screen
// width cells wide, with the space the status line puts in front, and comes
// after the PID.
func stoppingText(t winproc.Info, width int) string {
	lead := fmt.Sprintf("Stopping PID %d: ", t.PID)
	return lead + ui.Fit(t.Name, max(1, width-1-len(lead)-len("..."))) + "..."
}
