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

const refreshEvery = 2 * time.Second

// Messages.
type (
	tickMsg   struct{}
	loadedMsg struct {
		seq  int
		rows []Row
		ps   Processes
		err  error
	}
	stopDoneMsg struct {
		res     StopResult
		err     error
		targets []winproc.Info
		port    uint16
	}
)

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

// selKey identifies a row by process (PID and start time) and port, so the
// selection stays on the same process when rows move.
type selKey struct {
	pid     uint32
	started int64
	port    uint16
}

func keyOf(r Row) selKey {
	return selKey{r.PID, r.id.Started.UnixNano(), r.Port}
}

// confirmState is an open confirmation. It keeps the targets it was opened
// with: what the user saw is exactly what gets stopped.
type confirmState struct {
	ui.Confirm
	targets []winproc.Info
	port    uint16
	row     selKey
}

type model struct {
	src  Source
	stop func(winproc.ID) error
	port uint16 // 0 or the port given on the command line

	keys          ui.Keys
	th            ui.Theme
	askBackground bool
	width, height int

	all  []Row // every row from the last good load
	ps   Processes
	rows []Row // what is shown: all, filtered
	sel  int
	key  selKey

	showSystem bool
	filter     string
	filtering  bool
	help       bool

	seq     int // sequence number of the newest load
	loading bool
	loadErr error

	confirm    *confirmState
	stopping   bool
	status     string
	statusWarn bool

	stopPort  uint16      // the port of the stop that is running or ran last
	quitAsked bool        // Ctrl+C was pressed once during this stop
	record    *stopRecord // the result of the stop that is running; new for each stop
}

// newModel builds the screen. port is 0 for "all ports".
func newModel(src Source, stop func(winproc.ID) error, port uint16) model {
	m := model{
		src: src, stop: stop, port: port,
		keys: ui.DefaultKeys(), th: ui.NewTheme(true),
		width: 100, height: 30,
		seq: 1, loading: true, // Init starts the first load
		record: &stopRecord{},
	}
	if dark, ok := ui.ThemeOverride(os.Getenv("SHELLTOOLS_THEME")); ok {
		m.th = ui.NewTheme(dark)
	} else {
		m.askBackground = true
	}
	return m
}

func (m model) Init() tea.Cmd {
	cmds := []tea.Cmd{m.loadCmd(), tickCmd()}
	if m.askBackground {
		cmds = append(cmds, tea.RequestBackgroundColor)
	}
	return tea.Batch(cmds...)
}

func tickCmd() tea.Cmd {
	return tea.Tick(refreshEvery, func(time.Time) tea.Msg { return tickMsg{} })
}

// loadCmd reads the machine in the background, tagged with the current sequence number.
func (m model) loadCmd() tea.Cmd {
	seq, src := m.seq, m.src
	return func() tea.Msg {
		rows, ps, err := loadRows(src, windowsDir())
		if err != nil {
			return loadedMsg{seq: seq, err: err}
		}
		return loadedMsg{seq: seq, rows: rows, ps: ps}
	}
}

// startLoad begins a load unless one is already running.
func (m *model) startLoad() tea.Cmd {
	if m.loading {
		return nil
	}
	m.seq++
	m.loading = true
	return m.loadCmd()
}

func (m model) stopCmd(targets []winproc.Info, port uint16, before []winproc.ID) tea.Cmd {
	src, stop, record := m.src, m.stop, m.record
	return func() tea.Msg {
		res, err := Stop(context.Background(), src, stop, port, targets, before)
		done := stopDoneMsg{res: res, err: err, targets: targets, port: port}
		record.set(done)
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
		if !m.stopping {
			if c := m.startLoad(); c != nil {
				cmds = append(cmds, c)
			}
		}
		return m, tea.Batch(cmds...)
	case loadedMsg:
		return m.onLoaded(msg)
	case stopDoneMsg:
		return m.onStopped(msg)
	case tea.KeyPressMsg:
		return m.onKey(msg)
	}
	return m, nil
}

func (m model) onLoaded(msg loadedMsg) (tea.Model, tea.Cmd) {
	if msg.seq != m.seq {
		return m, nil // a result from before the newest load: drop it
	}
	m.loading = false
	if msg.err != nil {
		m.loadErr = msg.err // keep the last rows on screen
		return m, nil
	}
	m.loadErr = nil
	m.all, m.ps = msg.rows, msg.ps
	m.refilter()
	if m.confirm != nil && !m.hasRow(m.confirm.row) {
		m.confirm = nil
		m.setStatus("That process has already ended.", false)
	}
	return m, nil
}

func (m model) onStopped(msg stopDoneMsg) (tea.Model, tea.Cmd) {
	m.stopping, m.quitAsked = false, false
	m.setStatus(stopStatus(msg))
	// Anything still loading started before the stop: drop it and read again.
	m.seq++
	m.loading = true
	return m, m.loadCmd()
}

func (m *model) setStatus(s string, warn bool) { m.status, m.statusWarn = s, warn }

func (m model) hasRow(k selKey) bool {
	for _, r := range m.all {
		if keyOf(r) == k {
			return true
		}
	}
	return false
}

// refilter recomputes the visible rows and keeps the selection on the same
// process, or on the nearest index when that row is gone.
func (m *model) refilter() {
	m.rows = Filter(m.all, m.showSystem, m.port, m.filter)
	idx := -1
	for i, r := range m.rows {
		if keyOf(r) == m.key {
			idx = i
			break
		}
	}
	if idx < 0 {
		idx = max(0, min(m.sel, len(m.rows)-1))
	}
	m.sel = idx
	if len(m.rows) > 0 {
		m.key = keyOf(m.rows[idx])
	}
}

func (m *model) move(d int) {
	if len(m.rows) == 0 {
		return
	}
	m.sel = max(0, min(m.sel+d, len(m.rows)-1))
	m.key = keyOf(m.rows[m.sel])
}

func (m model) onKey(raw tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	k := ui.Normalize(raw) // Caps Lock and Num Lock must not change what a key means
	if !m.stopping {
		m.status = "" // a message lasts until the next key
	}
	if m.stopping && (key.Matches(k, m.keys.Quit) && (!m.filtering || k.String() == "ctrl+c")) {
		// Leaving now could leave a tree half stopped with no report, so the
		// first Ctrl+C only warns. A second one, whatever else is open, quits
		// anyway, so that a hung Windows call cannot trap the user.
		if k.String() == "ctrl+c" {
			if m.quitAsked {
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
	if m.filtering {
		return m.onFilterKey(k, raw)
	}
	switch {
	case key.Matches(k, m.keys.Quit):
		return m, tea.Quit
	case key.Matches(k, m.keys.Up):
		m.move(-1)
	case key.Matches(k, m.keys.Down):
		m.move(1)
	case key.Matches(k, m.keys.Filter):
		m.filtering = true
	case key.Matches(k, m.keys.Refresh):
		return m, m.startLoad()
	case key.Matches(k, m.keys.Help):
		m.help = !m.help
	case key.Matches(k, m.keys.Enter):
		return m.openConfirm(false)
	case k.String() == "t":
		return m.openConfirm(true)
	case k.String() == "a":
		m.showSystem = !m.showSystem
		m.refilter()
	case k.String() == "esc":
		m.help = false
		if m.filter != "" {
			m.filter = ""
			m.refilter()
		}
	}
	return m, nil
}

func (m model) onFilterKey(k, raw tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch k.String() {
	case "ctrl+c":
		return m, tea.Quit
	case "enter":
		m.filtering = false
	case "esc":
		m.filtering, m.filter = false, ""
		m.refilter()
	case "backspace":
		if r := []rune(m.filter); len(r) > 0 {
			m.filter = string(r[:len(r)-1])
			m.refilter()
		}
	case "up":
		m.move(-1)
	case "down":
		m.move(1)
	default:
		if t := raw.Key().Text; t != "" && k.Key().Mod&^tea.ModShift == 0 {
			m.filter += t
			m.refilter()
		}
	}
	return m, nil
}

func (m model) onConfirmKey(k tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch m.confirm.Key(k) {
	case ui.Yes:
		if m.stopping {
			return m, nil
		}
		c := m.confirm
		m.confirm = nil
		m.stopping, m.quitAsked, m.stopPort = true, false, c.port
		m.record = &stopRecord{} // each stop has its own, so an older result cannot land in this one
		last := c.targets[len(c.targets)-1]
		m.setStatus(fmt.Sprintf("Stopping %s (PID %d)...", last.Name, last.PID), false)
		return m, m.stopCmd(c.targets, c.port, holderIDs(m.all, c.port))
	case ui.No:
		m.confirm = nil
	}
	return m, nil
}

// openConfirm shows what would be stopped for the selected row, or says why
// it cannot be stopped.
func (m model) openConfirm(tree bool) (tea.Model, tea.Cmd) {
	if m.stopping {
		return m, nil // stop keys do nothing while a stop is running
	}
	if len(m.rows) == 0 || m.ps == nil {
		return m, nil
	}
	row := m.rows[m.sel]
	targets, err := Targets(m.ps, row, tree)
	if err != nil {
		m.setStatus(describeErrTUI(err), true)
		return m, nil
	}
	main := targets[len(targets)-1]
	title := fmt.Sprintf("Stop %s (PID %d) holding port %d?", main.Name, main.PID, row.Port)
	if tree {
		title = fmt.Sprintf("Stop %s (PID %d) and %d child process(es)?", main.Name, main.PID, len(targets)-1)
	}
	room := max(1, m.height-6) // lines left for targets
	var lines []string
	for i, t := range targets {
		if i == room && len(targets) > room+1 {
			lines = append(lines, fmt.Sprintf("... and %d more", len(targets)-i))
			break
		}
		role := ""
		if t.PID != main.PID {
			role = "  (child)"
		}
		folder := t.Folder
		if t.NeedsAdmin {
			folder = "(needs admin)"
		}
		lines = append(lines, fmt.Sprintf("%s  PID %d%s  %s", t.Name, t.PID, role, folder))
	}
	lines = append(lines, "This is a hard stop: the program gets no chance to save its work.")
	m.confirm = &confirmState{
		Confirm: ui.Confirm{Title: title, Lines: lines},
		targets: targets, port: row.Port, row: keyOf(row),
	}
	return m, nil
}

var tableCols = []ui.Column{
	{Title: "PORT", Min: 5},
	{Title: "PROCESS", Min: 7},
	{Title: "PID", Min: 5, DropBelow: 70},
	{Title: "FOLDER", Min: 12, Flex: true, DropBelow: 40},
	{Title: "COMMAND", Min: 12, Flex: true, DropBelow: 90},
}

func (m model) tableRows() [][]string {
	out := make([][]string, len(m.rows))
	for i, r := range m.rows {
		folder, cmd := r.Folder, r.Command
		switch {
		case folder == "" && r.NeedsAdmin:
			folder = "(needs admin)"
		case folder == "":
			folder = "-"
		}
		switch {
		case cmd == "" && len(r.Services) > 0:
			cmd = "service: " + strings.Join(r.Services, ", ")
		case cmd == "" && r.NeedsAdmin:
			cmd = "(needs admin)"
		case cmd == "":
			cmd = "-"
		}
		out[i] = []string{fmt.Sprint(r.Port), r.Process, fmt.Sprint(r.PID), folder, cmd}
	}
	return out
}

func (m model) hiddenSystem() int {
	if m.showSystem || m.port != 0 {
		return 0
	}
	n := 0
	for _, r := range m.all {
		if r.System {
			n++
		}
	}
	return n
}

func (m model) View() tea.View {
	w, h := max(m.width, 10), max(m.height, 5)
	line := func(st lipgloss.Style, s string) string {
		return st.Render(lipgloss.NewStyle().MaxWidth(w).Render(ui.Clean(s)))
	}
	var out []string

	// Header: name on the left, count on the right.
	left := " portreaper"
	if m.port != 0 {
		left += fmt.Sprintf("  port %d", m.port)
	}
	right := fmt.Sprintf("%d listener", len(m.rows))
	if len(m.rows) != 1 {
		right += "s"
	}
	if n := m.hiddenSystem(); n > 0 {
		right += fmt.Sprintf("  (%d system hidden)", n)
	}
	gapW := w - lipgloss.Width(left) - lipgloss.Width(right) - 1
	if gapW < 2 {
		right, gapW = "", 0
	}
	out = append(out, line(m.th.Title, left+strings.Repeat(" ", gapW)+right))

	switch {
	case m.confirm != nil:
		out = append(out, strings.Split(m.confirm.View(w, m.th), "\n")...)
		return m.finish(out, h)
	case m.help:
		out = append(out, m.helpLines(w)...)
		return m.finish(out, h)
	}

	// Body: the table, or a sentence when there is nothing to show.
	body := h - 3
	if len(m.rows) == 0 {
		msg := "Nothing is listening."
		if m.port != 0 {
			msg = fmt.Sprintf("Port %d is free.", m.port)
		} else if n := m.hiddenSystem(); n > 0 {
			msg += fmt.Sprintf(" (%d system hidden. Press a to show.)", n)
		}
		if m.filter != "" {
			msg = "Nothing matches the filter."
		}
		out = append(out, "", line(m.th.Dim, " "+msg))
		for len(out) < body+1 {
			out = append(out, "")
		}
	} else {
		out = append(out, strings.Split(ui.Table(w, body, tableCols, m.tableRows(), m.sel, m.th), "\n")...)
	}

	// Status line, then the key hints.
	for len(out) < h-2 {
		out = append(out, "")
	}
	switch {
	case m.filtering:
		out = append(out, line(m.th.Title, " /"+m.filter+"_"))
	case m.status != "":
		st := m.th.Dim
		if m.statusWarn {
			st = m.th.Warn
		}
		out = append(out, line(st, " "+m.status))
	case m.loadErr != nil:
		out = append(out, line(m.th.Warn, " Could not refresh: "+m.loadErr.Error()))
	case m.filter != "":
		out = append(out, line(m.th.Dim, " filter: "+m.filter+"  (Esc clears)"))
	default:
		out = append(out, "")
	}
	hints := " Enter stop   t stop with children   a show all   / filter   r refresh   ? help   q quit"
	if m.showSystem {
		hints = strings.Replace(hints, "a show all", "a hide system", 1)
	}
	if m.filtering {
		hints = " Enter keep filter   Esc clear   Backspace delete"
	}
	out = append(out, line(m.th.Dim, hints))
	return m.finish(out, h)
}

// finish makes sure the view is never taller than the window.
func (m model) finish(lines []string, h int) tea.View {
	if len(lines) > h {
		lines = lines[:h]
	}
	v := tea.NewView(strings.Join(lines, "\n"))
	v.AltScreen = true
	return v
}

func (m model) helpLines(w int) []string {
	text := []string{
		"",
		" Up/Down, j/k   move",
		" Enter          stop the process holding the port (asks first)",
		" t              stop it and its child processes (asks first)",
		" a              show or hide Windows system processes",
		" /              filter by port, process, folder or command",
		" r              refresh now (also every 2 seconds)",
		" Esc            clear the filter or close help",
		" q, Ctrl+C      quit",
		"",
		" Stopping is a hard stop: the program gets no chance to save its work.",
	}
	for i, s := range text {
		text[i] = m.th.Dim.Render(lipgloss.NewStyle().MaxWidth(w).Render(s))
	}
	return text
}

// runTUI opens the interactive list.
func runTUI(a app, port uint16) int {
	if !a.interactive() {
		fmt.Fprintln(a.err, "portreaper: the interactive list needs a terminal. Use --json in scripts.")
		return 2
	}
	final, err := tea.NewProgram(newModel(a.src, a.stop, port)).Run()
	return finishTUI(a, final, err)
}

// finishTUI runs after the terminal is restored and gives the exit code.
//
// Whatever ended the program (q, Ctrl+C twice, Ctrl+Break, an error), a stop
// that Update had not yet seen finish is not reported as done. If its result
// is known anyway, that result is printed and decides the code; otherwise it
// says the stop had not finished. Bubble Tea returns the final model with
// every kind of ending, including errors. It does not wait for a running
// command, so a hung stop cannot hold the program up: the process exits when
// run returns.
func finishTUI(a app, final tea.Model, err error) int {
	code := 0
	if err != nil && !errors.Is(err, tea.ErrProgramKilled) {
		fmt.Fprintf(a.err, "portreaper: %v\n", err)
		code = 1
	}
	m, ok := final.(model)
	if !ok || !m.stopping {
		return code
	}
	if done := m.record.get(); done != nil {
		text, _ := stopStatus(*done)
		fmt.Fprintf(a.err, "portreaper: %s\n", ui.Clean(text))
		if done.err != nil || !done.res.Freed {
			code = 1
		}
		return code
	}
	fmt.Fprintf(a.err, "portreaper: you quit, but the stop of port %d had not finished, so it may not have worked. Check with: portreaper %d\n", m.stopPort, m.stopPort)
	return 1
}

// stopStatus words the result of a stop, and says whether it is a warning.
func stopStatus(msg stopDoneMsg) (string, bool) {
	port := msg.port
	// Only what was really stopped is named: a target that had already ended is not.
	head := "The process had already ended."
	if names := stoppedNames(msg.targets, msg.res.Stopped); names != "" {
		head = "Stopped " + names + "."
	}
	still := ""
	if n := len(msg.res.StillListening); n > 0 {
		still = stillListening(msg.res.StillListening, port)
		still = strings.ToUpper(still[:1]) + still[1:]
	}
	switch {
	case msg.err != nil:
		s := describeErrTUI(msg.err)
		if len(msg.res.Stopped) > 0 {
			s = strings.TrimSuffix(head, ".") + ", then it failed: " + s
		}
		return s, true
	case msg.res.Freed:
		return fmt.Sprintf("%s Port %d is free.", head, port), false
	case msg.res.TakenBy != nil:
		s := fmt.Sprintf("%s But port %d was taken again by %s (PID %d)",
			head, port, msg.res.TakenBy.Process, msg.res.TakenBy.PID)
		if msg.res.TakenByParent != "" {
			s += ", started by " + msg.res.TakenByParent
		}
		s += "."
		if still != "" {
			s += " " + strings.Replace(still, "is still in use by", "is also held by", 1)
		}
		return s, true
	case still != "":
		return head + " " + still, true
	default:
		return fmt.Sprintf("%s But port %d is still in use.", head, port), true
	}
}
