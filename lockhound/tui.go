package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/DanielTso/shell_tools/internal/ui"
	"github.com/DanielTso/shell_tools/internal/winproc"
)

// Timings. Variables so that tests can shorten them.
var (
	refreshEvery  = 2 * time.Second  // how often the list is checked again
	notLiveAfter  = 10 * time.Second // no finished recheck for this long: the list is not live
	slowScanAfter = 10 * time.Second // a scan this long gets a note about big folders
	stuckAfter    = 30 * time.Second // no batch finished for this long during a scan: it may be stuck
)

// Messages.
type (
	tickMsg struct{}
	scanMsg struct {
		seq int
		ev  Event
	}
	recheckMsg struct {
		seq int
		r   Recheck
		err error
	}
)

// scanRun is one scan, started when its first event is asked for. Its events
// come over a channel, one per command, and a send also waits on the context,
// so a scan nobody reads any more ends.
type scanRun struct {
	ctx    context.Context
	cancel context.CancelFunc
	src    Source
	t      Target
	env    Env
	ch     chan Event
	once   sync.Once
}

func newScanRun(parent context.Context, src Source, t Target, env Env) *scanRun {
	ctx, cancel := context.WithCancel(parent)
	return &scanRun{ctx: ctx, cancel: cancel, src: src, t: t, env: env, ch: make(chan Event)}
}

// next is a command that reads one event of the scan, starting it first if needed.
func (r *scanRun) next(seq int) tea.Cmd {
	return func() tea.Msg {
		r.once.Do(func() {
			go func() {
				defer close(r.ch)
				Scan(r.ctx, r.src, r.t, r.env, func(e Event) {
					select {
					case r.ch <- e:
					case <-r.ctx.Done():
					}
				})
			}()
		})
		select {
		case ev, ok := <-r.ch:
			if !ok {
				ev = Event{Done: true, Err: r.ctx.Err()}
			}
			return scanMsg{seq: seq, ev: ev}
		case <-r.ctx.Done():
			return scanMsg{seq: seq, ev: Event{Done: true, Err: r.ctx.Err()}}
		}
	}
}

// selKey names a row by process (PID and start time) and way of holding, so the
// selection stays on the same one when rows move.
type selKey struct {
	pid     uint32
	started int64
	how     How
}

func keyOfRow(r Row) selKey { return selKey{r.PID, r.id.Started.UnixNano(), r.How} }

// endKey names a process that was stopped or found to have ended.
type endKey struct {
	pid     uint32
	started int64
}

func endOf(id winproc.ID) endKey { return endKey{id.PID, id.Started.UnixNano()} }

// shown is a row that a dialog was opened for. It keeps the ID and name it was
// opened with: what the user saw is exactly what gets stopped.
type shown struct {
	row  selKey
	id   winproc.ID
	name string
}

type confirmState struct {
	ui.Confirm
	shown
}

type model struct {
	src  Source
	stop func(winproc.ID) error
	t    Target
	env  Env
	now  func() time.Time

	keys          ui.Keys
	th            ui.Theme
	askBackground bool
	width, height int

	base   context.Context
	cancel context.CancelFunc
	// Every recheck has its own context, and starting one cancels the one before.
	recheckCtx    context.Context
	recheckCancel context.CancelFunc
	run           *scanRun

	all     []Finding // everything known to hold the path
	rows    []Row
	sel     int
	key     selKey
	hadRows bool            // rows were shown at some time
	ended   map[endKey]bool // stopped, or found ended: later results naming them are ignored

	counts      Counts
	scanning    bool
	scanDone    bool
	scanErr     error
	scanSeq     int
	scanStarted time.Time
	lastBatch   time.Time // when a batch of the scan last finished

	recheckSeq int
	rechecking bool
	recheckErr error
	lastOK     time.Time // when a recheck last finished well
	skipped    int       // processes whose working folder could not be read
	targetGone bool

	details *shown
	confirm *confirmState
	help    bool

	stopping   bool
	stopName   string
	stopID     winproc.ID
	quitAsked  bool        // Ctrl+C was pressed once during this stop
	record     *stopRecord // the result of the stop that is running; new for each stop
	status     string
	statusWarn bool
}

// newModel builds the screen. The first scan and the first recheck start with Init.
func newModel(src Source, stop func(winproc.ID) error, t Target, env Env) model {
	base, cancel := context.WithCancel(withSessionLimit(context.Background(), maxSessions))
	m := model{
		src: src, stop: stop, t: t, env: env, now: time.Now,
		keys: ui.DefaultKeys(), th: ui.NewTheme(true), width: 100, height: 30,
		base: base, cancel: cancel,
		ended:   map[endKey]bool{},
		scanSeq: 1, scanning: true, recheckSeq: 1, rechecking: true, // Init starts both
		record: &stopRecord{},
	}
	m.lastOK, m.scanStarted, m.lastBatch = m.now(), m.now(), m.now()
	m.run = newScanRun(base, src, t, env)
	m.recheckCtx, m.recheckCancel = context.WithCancel(base) // for the first recheck, which Init starts
	if dark, ok := ui.ThemeOverride(os.Getenv("SHELLTOOLS_THEME")); ok {
		m.th = ui.NewTheme(dark)
	} else {
		m.askBackground = true
	}
	return m
}

func (m model) Init() tea.Cmd {
	cmds := []tea.Cmd{m.scanCmd(), m.recheckCmd(), tickCmd()}
	if m.askBackground {
		cmds = append(cmds, tea.RequestBackgroundColor)
	}
	return tea.Batch(cmds...)
}

func tickCmd() tea.Cmd {
	return tea.Tick(refreshEvery, func(time.Time) tea.Msg { return tickMsg{} })
}

// scanCmd reads the next event of the current scan.
func (m model) scanCmd() tea.Cmd { return m.run.next(m.scanSeq) }

// recheckCmd asks again about everything known, in the background, tagged with
// the current sequence number.
func (m model) recheckCmd() tea.Cmd {
	seq, ctx, src, t, env := m.recheckSeq, m.recheckCtx, m.src, m.t, m.env
	known := append([]Finding(nil), m.all...)
	return func() tea.Msg {
		r, err := DoRecheck(ctx, src, t, env, known)
		return recheckMsg{seq: seq, r: r, err: err}
	}
}

// startRecheck begins a recheck unless one is already running.
func (m *model) startRecheck() tea.Cmd {
	if m.rechecking {
		return nil
	}
	return m.forceRecheck()
}

// forceRecheck begins a recheck whatever else is running: the result of any
// earlier one will be dropped, because its sequence number is old.
func (m *model) forceRecheck() tea.Cmd {
	m.recheckCancel() // the one that was running is not wanted any more
	m.recheckCtx, m.recheckCancel = context.WithCancel(m.base)
	m.recheckSeq++
	m.rechecking = true
	return m.recheckCmd()
}

func (m model) stopCmd(id winproc.ID, name string) tea.Cmd {
	stop, record := m.stop, m.record
	return func() tea.Msg {
		done := stopDoneMsg{name: name, id: id, err: stop(id)}
		record.set(done) // before the message is returned: if the program ends now, it can still be found
		return done
	}
}

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
	case tea.BackgroundColorMsg:
		m.th = ui.NewTheme(msg.IsDark())
	case tickMsg:
		cmds := []tea.Cmd{tickCmd()}
		if c := m.startRecheck(); c != nil { // also while a scan runs
			cmds = append(cmds, c)
		}
		return m, tea.Batch(cmds...)
	case scanMsg:
		return m.onScan(msg)
	case recheckMsg:
		return m.onRecheck(msg)
	case stopDoneMsg:
		return m.onStopped(msg)
	case tea.KeyPressMsg:
		return m.onKey(msg)
	}
	return m, nil
}

// fresh leaves out findings of processes that were stopped or have ended.
func (m model) fresh(fs []Finding) []Finding {
	if len(m.ended) == 0 {
		return fs
	}
	out := make([]Finding, 0, len(fs))
	for _, f := range fs {
		if !m.ended[endOf(f.Proc.ID)] {
			out = append(out, f)
		}
	}
	return out
}

func (m model) onScan(msg scanMsg) (tea.Model, tea.Cmd) {
	if msg.seq != m.scanSeq {
		return m, nil // a scan that was replaced: drop it, and read no more of it
	}
	ev := msg.ev
	m.lastBatch = m.now()
	m.counts = ev.Counts
	m.all = Add(m.all, m.fresh(ev.Found))
	var cmd tea.Cmd
	if ev.Done {
		m.scanning, m.scanDone = false, true
		m.scanErr = ev.Err
		if errors.Is(ev.Err, context.Canceled) {
			m.scanErr = nil
		}
	} else {
		cmd = m.run.next(msg.seq)
	}
	m.rebuild()
	return m, cmd
}

func (m model) onRecheck(msg recheckMsg) (tea.Model, tea.Cmd) {
	if msg.seq != m.recheckSeq {
		return m, nil // from before the newest recheck: drop it
	}
	m.rechecking = false
	m.recheckCancel() // done: release its context
	if msg.err != nil {
		if !errors.Is(msg.err, context.Canceled) {
			m.recheckErr = msg.err // the rows stay
		}
		return m, nil
	}
	m.recheckErr = nil
	m.lastOK = m.now()
	m.skipped, m.targetGone = msg.r.Skipped, msg.r.Gone
	r := msg.r
	r.Now = m.fresh(r.Now)
	m.all = Apply(m.all, r)
	m.rebuild()
	return m, nil
}

func (m model) onStopped(msg stopDoneMsg) (tea.Model, tea.Cmd) {
	m.stopping, m.quitAsked = false, false
	if msg.err == nil || errors.Is(msg.err, winproc.ErrGone) {
		m.ended[endOf(msg.id)] = true
		kept := m.all[:0:0]
		for _, f := range m.all {
			if endOf(f.Proc.ID) != endOf(msg.id) {
				kept = append(kept, f)
			}
		}
		m.all = kept
		m.rebuild()
	}
	m.setStatus(stopStatus(msg)) // after rebuild, which may have worded a closed dialog: the result matters more
	// Anything still running started before the stop: drop it and read again.
	return m, m.forceRecheck()
}

func (m *model) setStatus(s string, warn bool) { m.status, m.statusWarn = s, warn }

// rebuild makes the rows from what is known, keeps the selection on the same
// process or on the nearest row, and closes a dialog whose row is gone.
func (m *model) rebuild() {
	m.rows = BuildRows(m.all, m.t)
	if len(m.rows) > 0 {
		m.hadRows = true
	}
	idx := -1
	for i, r := range m.rows {
		if keyOfRow(r) == m.key {
			idx = i
			break
		}
	}
	if idx < 0 {
		idx = max(0, min(m.sel, len(m.rows)-1))
	}
	m.sel = idx
	if len(m.rows) > 0 {
		m.key = keyOfRow(m.rows[idx])
	}
	if c := m.confirm; c != nil && !m.hasRow(c.row) {
		m.confirm = nil
		m.setStatus(who(c.name, c.id.PID)+" no longer holds this path.", false)
	}
	if d := m.details; d != nil && !m.hasRow(d.row) {
		m.details = nil
		m.setStatus(who(d.name, d.id.PID)+" no longer holds this path.", false)
	}
}

func (m model) hasRow(k selKey) bool {
	for _, r := range m.rows {
		if keyOfRow(r) == k {
			return true
		}
	}
	return false
}

func (m *model) move(d int) {
	if len(m.rows) == 0 {
		return
	}
	m.sel = max(0, min(m.sel+d, len(m.rows)-1))
	m.key = keyOfRow(m.rows[m.sel])
}

func (m model) onKey(raw tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	k := ui.Normalize(raw) // Caps Lock and Num Lock must not change what a key means
	if !m.stopping {
		m.status = "" // a message lasts until the next key
	}
	if m.stopping && key.Matches(k, m.keys.Quit) {
		// Leaving now could hide whether the process was stopped, so the first
		// Ctrl+C only warns. A second one, whatever is open, quits anyway, so
		// that a hung Windows call cannot trap the user.
		if k.String() == "ctrl+c" {
			if m.quitAsked {
				m.cancel()
				return m, tea.Quit
			}
			m.quitAsked = true
		}
		// q does not count, so before any Ctrl+C it says twice.
		again := "twice"
		if m.quitAsked {
			again = "again"
		}
		m.setStatus("Finishing the stop first. Press Ctrl+C "+again+" to quit anyway.", true)
		return m, nil
	}
	if m.confirm != nil {
		return m.onConfirmKey(k)
	}
	switch {
	case key.Matches(k, m.keys.Quit):
		m.cancel() // an abandoned scan ends; a lookup that hangs cannot hold the program up
		return m, tea.Quit
	case key.Matches(k, m.keys.Up):
		m.move(-1)
	case key.Matches(k, m.keys.Down):
		m.move(1)
	case key.Matches(k, m.keys.Refresh):
		return m.rescan()
	case key.Matches(k, m.keys.Help):
		m.help = !m.help
	case key.Matches(k, m.keys.Enter):
		if m.details != nil {
			m.details = nil
		} else if len(m.rows) > 0 {
			r := m.rows[m.sel]
			m.details = &shown{row: keyOfRow(r), id: r.id, name: r.Process}
		}
	case k.String() == "x":
		return m.openConfirm()
	case k.String() == "esc":
		m.help, m.details = false, nil
	}
	return m, nil
}

// rescan starts a new scan, and a recheck with it. It only adds to the rows:
// rechecks already remove what is no longer held.
func (m model) rescan() (tea.Model, tea.Cmd) {
	if m.scanning {
		m.setStatus("Still scanning.", false)
		return m, nil
	}
	m.run.cancel()
	m.scanSeq++
	m.run = newScanRun(m.base, m.src, m.t, m.env)
	m.scanning, m.scanDone, m.scanErr = true, false, nil
	m.counts = Counts{}
	m.scanStarted, m.lastBatch = m.now(), m.now()
	cmds := []tea.Cmd{m.scanCmd()}
	if c := m.startRecheck(); c != nil {
		cmds = append(cmds, c)
	}
	return m, tea.Batch(cmds...)
}

func (m model) onConfirmKey(k tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch m.confirm.Key(k) {
	case ui.Yes:
		c := m.confirm
		m.confirm = nil
		m.stopping, m.quitAsked = true, false
		m.stopName, m.stopID = c.name, c.id
		m.record = &stopRecord{} // each stop has its own, so an older result cannot land in this one
		m.setStatus(nameAfter(fmt.Sprintf("Stopping PID %d: ", c.id.PID), c.name, max(m.width, 40)-1, "..."), false)
		return m, m.stopCmd(c.id, c.name)
	case ui.No:
		m.confirm = nil
	}
	return m, nil
}

// openConfirm asks before stopping the selected row's process, or says why it
// cannot be stopped.
func (m model) openConfirm() (tea.Model, tea.Cmd) {
	if m.stopping || len(m.rows) == 0 {
		return m, nil // stop keys do nothing while a stop is running
	}
	r := m.rows[m.sel]
	if text := refusalText(r); text != "" {
		m.setStatus(text, true)
		return m, nil
	}
	lines := []string{fmt.Sprintf("%s: %s", r.How, rowWhere(r))}
	if r.Folder != "" {
		lines = append(lines, "its working folder: "+r.Folder)
	}
	lines = append(lines, "This is a hard stop: the program gets no chance to save its work.")
	m.confirm = &confirmState{
		Confirm: ui.Confirm{Compose: func(width int) (string, []string) {
			return nameAfter(fmt.Sprintf("Stop PID %d: ", r.PID), r.Process, width, "?"), lines
		}},
		shown: shown{row: keyOfRow(r), id: r.id, name: r.Process},
	}
	return m, nil
}

// rowWhere is the WHERE column of a row: where it holds, and how many other
// places it holds the same way.
func rowWhere(r Row) string {
	if n := len(r.Paths) - 1; n > 0 {
		return fmt.Sprintf("%s  (+%d more)", r.Where, n)
	}
	return r.Where
}

// The PID comes before the column that holds the program's name. A name can be
// drawn narrower or wider than it is counted, and can look like a column of its
// own; behind the PID it cannot move it or take its place under the heading.
var tableCols = []ui.Column{
	{Title: "PID", Min: 5, DropBelow: 60},
	{Title: "PROCESS", Min: 7},
	{Title: "HOW", Min: 14, DropBelow: 50},
	{Title: "WHERE", Min: 12, Flex: true},
}

func (m model) tableRows() [][]string {
	out := make([][]string, len(m.rows))
	for i, r := range m.rows {
		out[i] = []string{fmt.Sprint(r.PID), r.Process, string(r.How), rowWhere(r)}
	}
	return out
}

func plural(n int, one, many string) string {
	if n == 1 {
		return fmt.Sprintf("1 %s", one)
	}
	return fmt.Sprintf("%s %s", commas(n), many)
}

// live says whether a recheck has finished lately.
func (m model) live() bool { return m.now().Sub(m.lastOK) <= notLiveAfter }

func (m model) headerRight() []string {
	state := "live"
	if !m.live() {
		state = "not live"
	}
	var progress string
	switch {
	case m.t.OnlineOnly:
		progress = "online-only, not checked"
	case m.scanDone && m.scanErr == nil && m.notChecked() != "":
		progress = "not checked"
	case m.scanDone && m.scanErr == nil && m.counts.Verified == m.counts.Total:
		progress = "checked " + plural(m.counts.Verified, "file", "files")
	case m.counts.Total > 0: // only the files that were answered count as checked
		progress = fmt.Sprintf("checked %s of %s files", commas(m.counts.Verified), commas(m.counts.Total))
	case m.scanning:
		progress = "listing files"
	}
	if progress == "" {
		return []string{state}
	}
	return []string{progress + "  " + state, state} // the full text, then the part that matters most
}

// notes are the limits that apply to this scan, each only when it applies.
func (m model) notes() []string {
	var out []string
	if n := m.skipped; n > 0 {
		out = append(out, fmt.Sprintf("%s could not be checked for their working folder (needs admin).", plural(n, "process", "processes")))
	}
	if n := m.counts.OnlineOnly; n > 0 && !m.t.OnlineOnly {
		out = append(out, fmt.Sprintf("%s not checked, because that could download them.", plural(n, "online-only file was", "online-only files were")))
	}
	if n := m.counts.Unreadable; n > 0 {
		out = append(out, fmt.Sprintf("%s could not be read.", plural(n, "file or folder", "files or folders")))
	}
	if m.counts.Capped {
		out = append(out, fmt.Sprintf("Stopped at %s files. The rest were not checked.", commas(maxFiles)))
	}
	if m.t.Folder {
		out = append(out, "A program holding only the folder itself, such as a file watcher, is not found.")
	}
	return out
}

// notChecked is the sentence for a finished scan in which nothing could be
// checked, or "".
func (m model) notChecked() string {
	if !m.scanDone || m.scanErr != nil || m.t.OnlineOnly {
		return ""
	}
	msg, _ := notChecked(m.t, m.counts)
	return msg
}

// emptyMessage says why the list is empty.
func (m model) emptyMessage() string {
	switch {
	case m.t.OnlineOnly && m.t.Folder:
		return "This folder is online-only, so it was not checked."
	case m.t.OnlineOnly:
		return "This file is online-only, so it was not checked."
	case m.targetGone:
		return "This path no longer exists."
	case m.scanning:
		return "Nothing found so far. Still scanning."
	case m.scanErr != nil:
		return "The scan did not finish, so nothing is known yet: " + failText(m.scanErr)
	case m.notChecked() != "":
		return m.notChecked()
	case m.counts.Unreadable > 0 && m.hadRows:
		return "Nothing found in the files that could be checked any more. Press r to scan again."
	case m.counts.Unreadable > 0: // something could not be read, so the answer is for the rest only
		return "Nothing found in the files that could be checked."
	case m.hadRows:
		return "Nothing found holding this path any more. Press r to scan again."
	}
	return "Nothing found holding this path."
}

func (m model) View() tea.View {
	w, h := max(m.width, 10), max(m.height, 5)
	line := func(st lipgloss.Style, s string) string {
		return st.Render(lipgloss.NewStyle().MaxWidth(w).Render(ui.Clean(s)))
	}
	var out []string

	left := " lockhound  " + m.t.Path
	right := ""
	for _, cand := range m.headerRight() { // the fullest right side that leaves room for the path
		if w-lipgloss.Width(left)-lipgloss.Width(cand)-1 >= 2 {
			right = cand
			break
		}
	}
	gap := 0
	if right != "" {
		gap = w - lipgloss.Width(left) - lipgloss.Width(right) - 1
	}
	out = append(out, line(m.th.Title, left+strings.Repeat(" ", gap)+right))

	switch {
	case m.confirm != nil:
		out = append(out, strings.Split(m.confirm.View(w, m.th), "\n")...)
		return m.finish(out, h)
	case m.help:
		out = append(out, m.helpLines(w)...)
		return m.finish(out, h)
	case m.details != nil:
		out = append(out, m.detailLines(w, h)...)
		return m.finish(out, h)
	}

	body := h - 3
	if len(m.rows) == 0 {
		out = append(out, "")
		for _, s := range wrapText(" "+m.emptyMessage(), w) {
			out = append(out, line(m.th.Dim, s))
		}
		for _, n := range m.notes() {
			out = append(out, "")
			for _, s := range wrapText(" "+n, w) {
				out = append(out, line(m.th.Dim, s))
			}
		}
		for len(out) < body+1 {
			out = append(out, "")
		}
	} else {
		out = append(out, strings.Split(ui.Table(w, body, tableCols, m.tableRows(), m.sel, m.th), "\n")...)
	}

	for len(out) < h-2 {
		out = append(out, "")
	}
	out = out[:min(len(out), h-2)]
	switch {
	case m.status != "":
		st := m.th.Dim
		if m.statusWarn {
			st = m.th.Warn
		}
		out = append(out, line(st, " "+m.status))
	case m.scanErr != nil:
		out = append(out, line(m.th.Warn, " The scan stopped: "+failText(m.scanErr)))
	case m.recheckErr != nil:
		out = append(out, line(m.th.Warn, " Could not refresh: "+failText(m.recheckErr)))
	case m.notChecked() != "" && len(m.rows) > 0:
		out = append(out, line(m.th.Warn, " "+m.notChecked()))
	case m.scanning && m.now().Sub(m.lastBatch) > stuckAfter:
		out = append(out, line(m.th.Warn, " No answer from Windows for 30 seconds. The scan may be stuck."))
	case m.scanning && m.now().Sub(m.scanStarted) > slowScanAfter:
		out = append(out, line(m.th.Dim, " The first scan of a big folder can take several minutes."))
	default:
		out = append(out, "")
	}
	out = append(out, line(m.th.Dim, " Enter details   x stop process   r refresh   ? help   q quit"))
	return m.finish(out, h)
}

// finish makes sure the view is never taller than the window.
func (m model) finish(lines []string, h int) tea.View {
	if len(lines) > h {
		lines = lines[:h]
	}
	cut := lipgloss.NewStyle().MaxWidth(max(m.width, 10))
	for i, l := range lines {
		lines[i] = cut.Render(l)
	}
	v := tea.NewView(strings.Join(lines, "\n"))
	v.AltScreen = true
	return v
}

// wrapText breaks s at spaces into lines no wider than w. A word that is wider
// than that is cut. The text is cleaned first.
func wrapText(s string, w int) []string {
	s = ui.Clean(s)
	w = max(w, 1)
	var out []string
	cur := ""
	flush := func() {
		if strings.TrimSpace(cur) != "" {
			out = append(out, strings.TrimRight(cur, " "))
		}
		cur = ""
	}
	lead := ""
	if strings.HasPrefix(s, " ") {
		lead = " "
	}
	for _, word := range strings.Fields(s) {
		for ww := lipgloss.Width(word); word != "" && ww > w; { // each piece is measured once; never loop on nothing
			flush()
			head, rest, hw := ui.Split(word, w)
			out = append(out, head)
			word, ww = rest, ww-hw
		}
		switch {
		case cur == "":
			cur = lead + word
			if len(out) > 0 {
				cur = strings.TrimPrefix(cur, lead) // continuation lines are not indented
			}
		case lipgloss.Width(cur)+1+lipgloss.Width(word) <= w:
			cur += " " + word
		default:
			flush()
			cur = word
		}
	}
	flush()
	return out
}

// hardWrap cuts s into lines of at most w display cells, wherever that falls.
// It is for paths and command lines, which have no spaces to break at. The
// text is cleaned first, and an empty text gives one empty line.
func hardWrap(s string, w int) []string {
	s = ui.Clean(s)
	w = max(w, 1)
	var out []string
	for s != "" {
		var head string
		head, s, _ = ui.Split(s, w)
		out = append(out, head)
	}
	if out == nil {
		out = []string{""}
	}
	return out
}

func (m model) helpLines(w int) []string {
	text := []string{
		"",
		" Up/Down, j/k   move",
		" Enter          details of the selected row; Enter or Esc closes them",
		" x              stop the selected process (asks first)",
		" r              scan again (it also rechecks every 2 seconds)",
		" Esc            close help or details",
		" q, Ctrl+C      quit",
		"",
		" Stopping is a hard stop: the program gets no chance to save its work.",
	}
	if notes := m.notes(); len(notes) > 0 {
		text = append(text, "")
		for _, n := range notes {
			text = append(text, " "+n)
		}
	}
	var out []string
	for _, s := range text {
		for _, l := range wrapText(s, w) {
			out = append(out, m.th.Dim.Render(l))
		}
		if strings.TrimSpace(s) == "" {
			out = append(out, "")
		}
	}
	return out
}

// detailLines shows everything known about the selected row.
func (m model) detailLines(w, h int) []string {
	if m.sel < 0 || m.sel >= len(m.rows) {
		return nil
	}
	r := m.rows[m.sel]
	val := func(s string) string {
		switch {
		case s != "":
			return s
		case r.NeedsAdmin:
			return "(needs admin)"
		}
		return "-"
	}
	started := "(needs admin)"
	if !r.id.Started.IsZero() {
		started = r.id.Started.Local().Format("2006-01-02 15:04:05")
	}
	services := "-"
	if len(r.Services) > 0 {
		services = strings.Join(r.Services, ", ")
	}
	dim := func(s string) string { return m.th.Dim.Render(s) }
	var out []string
	out = append(out, m.th.Header.Render(fmt.Sprintf(" PID %d  %s", r.PID, ui.Clean(r.Process))), "")
	kv := func(label, value string) {
		if w < 40 { // too narrow for two columns: the label gets its own line
			out = append(out, dim(" "+label+":"))
			for _, l := range hardWrap(value, w-1) {
				out = append(out, dim(" "+l))
			}
			return
		}
		for i, l := range hardWrap(value, w-16) {
			prefix := strings.Repeat(" ", 16)
			if i == 0 {
				prefix = fmt.Sprintf(" %-15s", label)
			}
			out = append(out, dim(prefix+l))
		}
	}
	kv("Started", started)
	kv("Program", val(r.exe))
	kv("Command line", val(r.Command))
	kv("Working folder", val(r.Folder))
	kv("Services", services)
	kv("How", string(r.How))
	if text := refusalText(r); text != "" {
		out = append(out, "")
		for _, l := range wrapText(" "+text, w) {
			out = append(out, m.th.Warn.Render(l))
		}
	}
	out = append(out, "", dim(" Holds:"))
	// Every held path that fits, then how many are left.
	room := max(h-len(out)-3, 1)
	for i, p := range r.Paths {
		if i == room && len(r.Paths) > room+1 {
			out = append(out, dim(fmt.Sprintf(" ... and %d more", len(r.Paths)-i)))
			break
		}
		for _, l := range hardWrap(p, w-3) {
			out = append(out, dim("   "+l))
		}
	}
	for len(out) < h-2 {
		out = append(out, "")
	}
	out = out[:min(len(out), h-2)]
	return append(out, dim(" Enter or Esc close   x stop process   q quit"))
}

// runTUI opens the interactive list.
func runTUI(a app, t Target) int {
	if !a.interactive() {
		fmt.Fprintln(a.err, "lockhound: the interactive list needs a terminal. Use --json in scripts.")
		return 2
	}
	final, err := tea.NewProgram(newModel(a.src, a.stop, t, a.env)).Run()
	return finishTUI(a, final, err)
}

// psQuoteDoubler doubles every character that PowerShell reads as a single
// quote: the ASCII one and the four typographic ones. Doubling only ' would let
// a folder name that holds U+2019 end the string and add commands.
var psQuoteDoubler = strings.NewReplacer(
	"'", "''", "\u2018", "\u2018\u2018", "\u2019", "\u2019\u2019",
	"\u201a", "\u201a\u201a", "\u201b", "\u201b\u201b",
)

// psQuote writes path so that it can be pasted into PowerShell: in single
// quotes, which expand nothing, with each quote character doubled. The text is
// cleaned first, so that no control character comes with it.
func psQuote(path string) string {
	return "'" + psQuoteDoubler.Replace(ui.Clean(path)) + "'"
}

// finishTUI runs after the terminal is restored and gives the exit code.
//
// Whatever ended the program (q, Ctrl+C twice, Ctrl+Break, an error), a stop that
// Update had not yet seen finish is not reported as done. If its result is known
// anyway, that result is printed and decides the code; otherwise it says the stop
// had not finished. The decision is made from the final model, never from a flag
// set by a key, because Ctrl+Break ends the program without reaching Update.
func finishTUI(a app, final tea.Model, err error) int {
	code := 0
	if err != nil && !errors.Is(err, tea.ErrProgramKilled) {
		fmt.Fprintf(a.err, "lockhound: %v\n", err)
		code = 1
	}
	m, ok := final.(model)
	if !ok {
		return code
	}
	if m.cancel != nil {
		m.cancel() // end any scan that is still running
	}
	if !m.stopping {
		return code
	}
	if done := m.record.get(); done != nil {
		text, _ := stopStatus(*done)
		fmt.Fprintf(a.err, "lockhound: %s\n", ui.Clean(text))
		if done.err != nil && !errors.Is(done.err, winproc.ErrGone) {
			code = 1
		}
		return code
	}
	fmt.Fprintf(a.err, "lockhound: you quit, but the stop of %s had not finished, so it may not have worked. Check with: lockhound %s\n",
		who(m.stopName, m.stopID.PID), psQuote(m.t.Path))
	return 1
}
