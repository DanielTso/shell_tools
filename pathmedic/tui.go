package main

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"unicode"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"golang.org/x/sys/windows/registry"

	"github.com/DanielTso/shell_tools/internal/ui"
)

// Messages.
type (
	loadedMsg struct {
		seq  int
		snap Snapshot
		err  error
	}
	checkedMsg struct {
		seq int
		key CheckKey
		res Check
	}
	saveDoneMsg struct {
		res  SaveResult
		err  error
		next Value // the value that was being saved
	}
)

// saveRecord keeps the result of the running save outside the model, which is
// copied on every message. If the program ends just as a save finishes, the
// result may never reach Update, and this is where it can still be found.
type saveRecord struct {
	mu  sync.Mutex
	msg *saveDoneMsg
}

func (r *saveRecord) set(m saveDoneMsg) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.msg = &m
	r.mu.Unlock()
}

func (r *saveRecord) get() *saveDoneMsg {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.msg
}

// undoEntry is the user list, and the selection, from before one edit.
type undoEntry struct {
	list List
	sel  int
}

// reviewState is the open review. It keeps the value and the text it was
// opened with: that is exactly what is saved.
type reviewState struct {
	old, next Value
	changes   int
	lines     []string // the preview, one entry per line, not yet wrapped
	wrapped   []string // the same at the current width
	room      int      // lines of it that fit on screen
	scroll    int
	seenEnd   bool // the last line has been on screen
}

// layout wraps the review for the window and keeps the scroll position valid.
// It notes when the last line has been on screen, which is what lets y work.
func (r *reviewState) layout(w, h int) {
	w, h = max(w, 10), max(h, 5) // the same limits as View
	r.wrapped = nil
	for _, l := range r.lines {
		r.wrapped = append(r.wrapped, wrap(l, w)...)
	}
	// Header, title, two blank lines and the prompt take 5; when it scrolls, one
	// more for "lines 1-14 of 22".
	r.room = max(h-5, 1)
	if len(r.wrapped) > r.room {
		r.room = max(h-6, 1)
	}
	r.scroll = max(0, min(r.scroll, len(r.wrapped)-r.room))
	if r.scroll+r.room >= len(r.wrapped) {
		r.seenEnd = true
	}
}

// askState is an open yes/no question about unsaved changes.
type askState struct {
	ui.Confirm
	kind string // "quit" or "reload"
}

const (
	tabUser    = 0
	tabMachine = 1
)

type model struct {
	src     Source
	saver   Saver
	checker *Checker

	keys          ui.Keys
	th            ui.Theme
	askBackground bool
	width, height int

	snap                  Snapshot // what was read at the last good load
	loaded                List     // the user list as read
	user                  List     // the user list on screen, with edits
	machine               List
	checks                map[CheckKey]Check
	pending               map[CheckKey]bool // checks that were started and have not answered
	userRows, machineRows []Row

	tab       int
	sel       [2]int // selected entry in each list
	filter    string
	filtering bool
	help      bool
	detail    bool
	scroll    int // first line shown in the details

	undo   []undoEntry  // edits that can be taken back, newest last
	review *reviewState // the open review, or nil
	ask    *askState    // the open question about unsaved changes, or nil

	saving    bool        // a save is running
	quitAsked bool        // Ctrl+C was pressed once during this save
	record    *saveRecord // the result of the save that is running; new for each save

	lastSave     string // what the last save said, printed when the screen closes
	lastSaveErr  error
	lastSaveWarn bool

	have bool // a load has worked

	// stale: the list on screen may not be what PATH holds. It is set after a save
	// that conflicted or could not be checked, and cleared when a load works.
	stale     bool
	afterOK   string // what to say when the next load works
	afterFail string // what to say when the next load fails

	seq        int // sequence number of the newest load
	loading    bool
	loadErr    error
	status     string
	statusWarn bool
}

// newModel builds the screen. The first load starts from Init.
func newModel(src Source, saver Saver, checker *Checker) model {
	m := model{
		src: src, saver: saver, checker: checker, record: &saveRecord{},
		keys: ui.DefaultKeys(), th: ui.NewTheme(true),
		width: 100, height: 30,
		seq: 1, loading: true,
		checks: map[CheckKey]Check{}, pending: map[CheckKey]bool{},
	}
	if dark, ok := ui.ThemeOverride(os.Getenv("SHELLTOOLS_THEME")); ok {
		m.th = ui.NewTheme(dark)
	} else {
		m.askBackground = true
	}
	return m
}

func (m model) Init() tea.Cmd {
	var cmds []tea.Cmd
	if !m.have { // a model that already holds data does not read it again
		cmds = append(cmds, m.loadCmd())
	}
	if m.askBackground {
		cmds = append(cmds, tea.RequestBackgroundColor)
	}
	return tea.Batch(cmds...)
}

// loadCmd reads the registry in the background, tagged with the current sequence number.
func (m model) loadCmd() tea.Cmd {
	seq, src := m.seq, m.src
	return func() tea.Msg {
		snap, err := src.Load()
		return loadedMsg{seq: seq, snap: snap, err: err}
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

// keyFor is the key under which the check of an entry is kept.
func (m model) keyFor(tab int, raw string) CheckKey {
	v := m.snap.User
	if tab == tabMachine {
		v = m.snap.Machine
	}
	return CheckKey{Raw: raw, Expand: v.Type == registry.EXPAND_SZ}
}

// ensureChecks starts a check for every entry that has none, each in its own
// command so that a slow folder holds up only its own row.
func (m *model) ensureChecks() tea.Cmd {
	var cmds []tea.Cmd
	for tab, l := range []List{m.user, m.machine} {
		for _, it := range l.Items {
			if strings.TrimSpace(it.Raw) == "" {
				continue
			}
			k := m.keyFor(tab, it.Raw)
			if _, done := m.checks[k]; done || m.pending[k] {
				continue
			}
			m.pending[k] = true
			seq, checker, env := m.seq, m.checker, m.snap.Env
			cmds = append(cmds, func() tea.Msg {
				return checkedMsg{seq: seq, key: k, res: checker.Check(env, k)}
			})
		}
	}
	return tea.Batch(cmds...)
}

// recompute builds the rows again from the lists and the checks so far.
func (m *model) recompute() {
	m.userRows, m.machineRows = Rows(m.user, m.snap, m.checks)
}

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		if msg.Width <= 0 || msg.Height <= 0 {
			return m, nil // size unknown: keep what is known
		}
		m.width, m.height = msg.Width, msg.Height
		if m.review != nil {
			rv := *m.review
			rv.layout(m.width, m.height)
			m.review = &rv
		}
	case tea.BackgroundColorMsg:
		m.th = ui.NewTheme(msg.IsDark())
	case loadedMsg:
		return m.onLoaded(msg)
	case saveDoneMsg:
		return m.onSaved(msg)
	case checkedMsg:
		if msg.seq != m.seq {
			return m, nil // from before the newest load: drop it
		}
		m.checks[msg.key] = msg.res
		delete(m.pending, msg.key)
		m.recompute()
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
		if m.afterFail != "" {
			m.setStatus(m.afterFail, true)
			m.afterFail = ""
		}
		return m, nil
	}
	m.loadErr = nil
	m.have = true
	m.stale = false
	if m.afterOK != "" {
		m.setStatus(m.afterOK, true)
		m.afterOK, m.afterFail = "", ""
	}
	m.snap = msg.snap
	m.undo = nil // reloading clears what could be taken back
	m.user = Split(msg.snap.User.Text)
	m.loaded = m.user
	m.machine = Split(msg.snap.Machine.Text)
	m.checks, m.pending = map[CheckKey]Check{}, map[CheckKey]bool{}
	m.recompute()
	m.clampSelection()
	return m, m.ensureChecks()
}

func (m *model) setStatus(s string, warn bool) { m.status, m.statusWarn = s, warn }

// rows are the rows of the list on show.
func (m model) rows() []Row {
	if m.tab == tabMachine {
		return m.machineRows
	}
	return m.userRows
}

// visible lists the entries that the filter lets through.
func (m model) visible() []int {
	var out []int
	f := strings.ToLower(strings.TrimSpace(m.filter))
	for i, r := range m.rows() {
		if f == "" || strings.Contains(strings.ToLower(ui.Clean(r.Entry)+" "+string(r.Status)+" "+ui.Clean(r.Note)), f) {
			out = append(out, i)
		}
	}
	return out
}

// clampSelection keeps the selection on a visible entry, or the nearest one.
func (m *model) clampSelection() {
	vis := m.visible()
	if len(vis) == 0 {
		m.sel[m.tab] = 0
		return
	}
	for _, i := range vis {
		if i >= m.sel[m.tab] {
			m.sel[m.tab] = i
			return
		}
	}
	m.sel[m.tab] = vis[len(vis)-1]
}

func (m *model) move(d int) {
	vis := m.visible()
	if len(vis) == 0 {
		return
	}
	pos := 0
	for p, i := range vis {
		if i <= m.sel[m.tab] {
			pos = p
		}
	}
	m.sel[m.tab] = vis[max(0, min(pos+d, len(vis)-1))]
}

// plural says "1 change" or "3 changes".
func plural(n int, one string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %ss", n, one)
}

// unsavedCount is how many changes the screen holds that are not written.
func (m model) unsavedCount() int { return len(Diff(m.loaded, m.user)) }

// selected is the entry the selection is on, when the filter lets it be seen.
func (m model) selected() (int, bool) {
	for _, i := range m.visible() {
		if i == m.sel[m.tab] {
			return i, true
		}
	}
	return 0, false
}

// editable says whether the user list may be changed now. When it may not, it
// says why on the status line.
func (m *model) editable() bool {
	switch {
	case m.tab == tabMachine:
		m.setStatus("The machine PATH is read-only here.", true)
	case m.snap.User.Problem != "":
		m.setStatus("The user PATH cannot be edited: "+m.snap.User.Problem, true)
	case m.stale:
		m.setStatus("The list on screen is out of date. Press r to reload.", true)
	case m.loading || !m.have:
		m.setStatus("Still reading PATH. Try again in a moment.", true)
	default:
		return true
	}
	return false
}

// apply makes next the list on screen, remembering the old one for undo. A
// list whose text would split differently when saved is refused: a stray quote
// could otherwise join entries.
func (m model) apply(next List, sel int) (tea.Model, tea.Cmd) {
	if !next.Consistent() {
		m.setStatus("That change would join entries because of a quote character. Nothing was changed.", true)
		return m, nil
	}
	m.undo = append(append([]undoEntry(nil), m.undo...), undoEntry{m.user, m.sel[tabUser]})
	m.user = next
	m.sel[tabUser] = max(0, min(sel, len(next.Items)-1))
	m.recompute()
	m.clampSelection()
	return m, m.ensureChecks()
}

func (m model) onKey(raw tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	k := ui.Normalize(raw) // Caps Lock and Num Lock must not change what a key means
	if !m.saving {
		m.status = "" // a message lasts until the next key
	}
	if m.saving {
		return m.onSavingKey(k)
	}
	switch {
	case m.ask != nil:
		return m.onAskKey(k)
	case m.review != nil:
		return m.onReviewKey(k)
	case m.detail:
		return m.onDetailKey(k)
	case m.filtering:
		return m.onFilterKey(k, raw)
	}
	text := k.Key().Text
	shiftOnly := k.Key().Mod&^tea.ModShift == 0
	switch {
	case key.Matches(k, m.keys.Quit):
		return m.tryQuit()
	case key.Matches(k, m.keys.Up):
		m.move(-1)
	case key.Matches(k, m.keys.Down):
		m.move(1)
	case key.Matches(k, m.keys.Filter):
		m.filtering = true
	case key.Matches(k, m.keys.Refresh):
		if n := m.unsavedCount(); n > 0 {
			return m.askQuestion("reload", "Reload and drop "+plural(n, "change")+"?"), nil
		}
		return m, m.startLoad()
	case key.Matches(k, m.keys.Help):
		m.help = !m.help
	case key.Matches(k, m.keys.Enter):
		if _, ok := m.selected(); ok {
			m.detail, m.scroll = true, 0
		}
	case k.String() == "tab":
		m.tab = 1 - m.tab
		m.clampSelection()
	case k.String() == "esc":
		m.help = false
		if m.filter != "" {
			m.filter = ""
			m.clampSelection()
		}
	case k.String() == "d":
		return m.onRemove()
	case k.String() == "f":
		return m.onSuggestion()
	case shiftOnly && text == "J":
		return m.onReorder(+1)
	case shiftOnly && text == "K":
		return m.onReorder(-1)
	case k.String() == "u":
		return m.onUndo()
	case k.String() == "s":
		return m.onSave()
	}
	return m, nil
}

// tryQuit quits, or asks first when there are unsaved changes. Every way of
// leaving goes through it.
func (m model) tryQuit() (tea.Model, tea.Cmd) {
	if n := m.unsavedCount(); n > 0 {
		return m.askQuestion("quit", "Quit without saving "+plural(n, "change")+"?"), nil
	}
	return m, tea.Quit
}

func (m model) askQuestion(kind, title string) model {
	m.ask = &askState{
		Confirm: ui.Confirm{Title: title, Lines: []string{"The changes are not written anywhere yet."}},
		kind:    kind,
	}
	return m
}

func (m model) onRemove() (tea.Model, tea.Cmd) {
	if !m.editable() {
		return m, nil
	}
	i, ok := m.selected()
	if !ok {
		return m, nil
	}
	return m.apply(m.user.Remove(i), i)
}

func (m model) onSuggestion() (tea.Model, tea.Cmd) {
	if !m.editable() {
		return m, nil
	}
	i, ok := m.selected()
	if !ok {
		return m, nil
	}
	r := m.userRows[i]
	switch {
	case r.Suggestion == "":
		m.setStatus("No suggestion for this entry.", true)
		return m, nil
	case r.SuggestionAt != "":
		at := []rune(r.SuggestionAt)
		at[0] = unicode.ToUpper(at[0])
		m.setStatus(string(at)+" already has this folder. Press d to remove this one.", true)
		return m, nil
	}
	return m.apply(m.user.Replace(i, r.Suggestion), i)
}

func (m model) onReorder(d int) (tea.Model, tea.Cmd) {
	if !m.editable() {
		return m, nil
	}
	if m.filter != "" {
		m.setStatus("Clear the filter first.", true) // the neighbours are hidden
		return m, nil
	}
	i, ok := m.selected()
	if !ok {
		return m, nil
	}
	if j := i + d; j < 0 || j >= len(m.user.Items) {
		m.setStatus(map[int]string{-1: "Already at the top.", 1: "Already at the bottom."}[d], false)
		return m, nil
	}
	return m.apply(m.user.Move(i, d), i+d)
}

func (m model) onUndo() (tea.Model, tea.Cmd) {
	if !m.editable() {
		return m, nil
	}
	if len(m.undo) == 0 {
		m.setStatus("Nothing to undo.", false)
		return m, nil
	}
	last := m.undo[len(m.undo)-1]
	m.undo = append([]undoEntry(nil), m.undo[:len(m.undo)-1]...)
	m.user = last.list
	m.sel[tabUser] = last.sel
	m.recompute()
	m.clampSelection()
	return m, m.ensureChecks()
}

// onSave opens the review of everything that would be written.
func (m model) onSave() (tea.Model, tea.Cmd) {
	if !m.editable() {
		return m, nil
	}
	if m.user.Text() == m.loaded.Text() {
		m.setStatus("Nothing to save.", false)
		return m, nil
	}
	old := m.snap.User
	next, err := TextValue(old.Type, m.user.Text())
	if err != nil {
		m.setStatus("The new PATH cannot be saved: "+err.Error(), true)
		return m, nil
	}
	changes := Diff(m.loaded, m.user)
	lines := previewLines(old, next, changes)
	lines = append(lines, "", "A backup is made first. Terminals already open keep the old PATH.")
	rv := &reviewState{old: old, next: next, changes: len(changes), lines: lines}
	rv.layout(m.width, m.height)
	m.review = rv
	return m, nil
}

func (m model) onReviewKey(k tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	rv := *m.review // a copy, so that an older model is not changed
	scroll := func(d int) (tea.Model, tea.Cmd) {
		rv.scroll += d
		rv.layout(m.width, m.height)
		m.review = &rv
		return m, nil
	}
	switch k.String() {
	case "up", "k":
		return scroll(-1)
	case "down", "j":
		return scroll(1)
	case "pgup":
		return scroll(-max(rv.room-1, 1))
	case "pgdown":
		return scroll(max(rv.room-1, 1))
	case "home":
		return scroll(-len(rv.wrapped))
	case "end":
		return scroll(len(rv.wrapped))
	}
	switch (ui.Confirm{}).Key(k) {
	case ui.Yes:
		if !rv.seenEnd {
			m.setStatus("Scroll to the end first.", true)
			return m, nil
		}
		m.review = nil
		m.saving, m.quitAsked = true, false
		m.record = &saveRecord{} // each save has its own, so an older result cannot land in this one
		m.setStatus("Saving...", false)
		return m, m.saveCmd(rv.old, rv.next)
	case ui.No:
		m.review = nil
		m.setStatus("Nothing was saved.", false)
	}
	return m, nil
}

// saveCmd saves in the background. Saver.Save is the only way PATH is written.
func (m model) saveCmd(old, next Value) tea.Cmd {
	saver, record := m.saver, m.record
	return func() tea.Msg {
		res, err := saver.Save(old, next, "before saving edits")
		done := saveDoneMsg{res: res, err: err, next: next}
		record.set(done)
		return done
	}
}

// onSavingKey handles keys while a save runs: nothing, except the quit keys.
func (m model) onSavingKey(k tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if !key.Matches(k, m.keys.Quit) || (m.filtering && k.String() != "ctrl+c") {
		return m, nil
	}
	// Leaving now could leave PATH half written with no report, so the first
	// Ctrl+C only warns. A second one quits anyway, so that a hung Windows call
	// cannot trap the user.
	if k.String() == "ctrl+c" {
		if m.quitAsked {
			return m, tea.Quit
		}
		m.quitAsked = true
	}
	again := "twice" // q does not count, so before any Ctrl+C it says twice
	if m.quitAsked {
		again = "again"
	}
	m.setStatus("Finishing the save first. Press Ctrl+C "+again+" to quit anyway.", true)
	return m, nil
}

func (m model) onAskKey(k tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch m.ask.Key(k) {
	case ui.Yes:
		kind := m.ask.kind
		m.ask = nil
		if kind == "quit" {
			return m, tea.Quit
		}
		return m.reload() // the edits go when the new PATH arrives
	case ui.No:
		m.ask = nil
	}
	return m, nil
}

// reload reads again, even if a load is running: it drops that load's answer.
func (m model) reload() (tea.Model, tea.Cmd) {
	m.seq++
	m.loading = true
	return m, m.loadCmd()
}

// onSaved shows what the save said and, when PATH is now different from what the
// screen shows, reads it again.
func (m model) onSaved(msg saveDoneMsg) (tea.Model, tea.Cmd) {
	m.saving, m.quitAsked = false, false
	text, warn := saveMessage(msg.res, msg.err)
	m.lastSave, m.lastSaveErr, m.lastSaveWarn = text, msg.err, warn
	const outOfDate = " The list on screen is out of date. Press r to reload."
	switch {
	case msg.err == nil:
		// PATH is now what was saved. That becomes the loaded state before the
		// reload starts, so that if the reload fails the screen still tells the
		// truth: nothing unsaved, and nothing to undo.
		m.snap.User = msg.next
		m.loaded = Split(msg.next.Text)
		m.user = m.loaded
		m.undo = nil
		m.recompute()
		m.clampSelection()
		m.setStatus(text, warn)
		return m.reload()
	case errors.Is(msg.err, ErrChanged):
		// The edits stay on screen until the reload has worked: only then are
		// they gone, and only then is that said.
		dropped := m.unsavedCount()
		note := text
		if dropped > 0 {
			noun, verb := "changes", "were"
			if dropped == 1 {
				noun, verb = "change", "was"
			}
			note += fmt.Sprintf(" %d unsaved %s %s dropped.", dropped, noun, verb)
		}
		m.stale, m.afterOK, m.afterFail = true, note, text+outOfDate
		m.setStatus(text, true)
		return m.reload()
	case errors.Is(msg.err, ErrReadBack), errors.Is(msg.err, ErrReadFailed):
		// PATH may be anything now, and the edits may or may not have been
		// written: they are not shown as unsaved, and the screen is marked out of
		// date until a load works.
		m.user, m.undo = m.loaded, nil
		m.recompute()
		m.clampSelection()
		m.stale, m.afterOK, m.afterFail = true, text, text+outOfDate
		m.setStatus(text, true)
		return m.reload()
	}
	m.setStatus(text, true) // nothing was written: the edits stay
	return m, nil
}

func (m model) onDetailKey(k tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch {
	case k.String() == "ctrl+c":
		return m.tryQuit()
	case key.Matches(k, m.keys.Enter), k.String() == "esc", k.String() == "q":
		m.detail = false
	case key.Matches(k, m.keys.Up):
		m.scroll = max(0, m.scroll-1)
	case key.Matches(k, m.keys.Down):
		m.scroll++
	}
	return m, nil
}

func (m model) onFilterKey(k, raw tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch k.String() {
	case "ctrl+c":
		return m.tryQuit()
	case "enter":
		m.filtering = false
	case "esc":
		m.filtering, m.filter = false, ""
		m.clampSelection()
	case "backspace":
		if r := []rune(m.filter); len(r) > 0 {
			m.filter = string(r[:len(r)-1])
			m.clampSelection()
		}
	case "up":
		m.move(-1)
	case "down":
		m.move(1)
	default:
		if t := raw.Key().Text; t != "" && k.Key().Mod&^tea.ModShift == 0 {
			m.filter += t
			m.clampSelection()
		}
	}
	return m, nil
}

// ---- drawing ----

var tableCols = []ui.Column{
	{Title: "#", Min: 3, DropBelow: 50},
	{Title: "STATUS", Min: 11},
	{Title: "ENTRY", Min: 10, Flex: true},
}

const statusWidth = 11 // the widest status, "unavailable"

// entryWidth is the width left for the ENTRY column.
func (m model) entryWidth() int {
	w := max(m.width, 10)
	avail := w - 1 - statusWidth - 2
	if w >= tableCols[0].DropBelow {
		avail -= max(3, len(strconv.Itoa(len(m.rows())))) + 2
	}
	return max(avail, 4)
}

// shortenMiddle cuts the middle of a long path, so that the end, where
// versions are, stays: the last two folder names when they fit.
func shortenMiddle(s string, w int) string {
	if w <= 0 {
		return ""
	}
	if lipgloss.Width(s) <= w {
		return s
	}
	if w == 1 {
		return "…"
	}
	rs := []rune(s)
	// The last two folder names, with the separator before them.
	tail := s
	if cut := strings.LastIndexByte(s, '\\'); cut > 0 {
		if prev := strings.LastIndexByte(s[:cut], '\\'); prev >= 0 {
			tail = s[prev:]
		} else {
			tail = s[cut:]
		}
	}
	const minHead = 4
	if tw := lipgloss.Width(tail); tail != s && tw+1+minHead <= w {
		head, hw := []rune{}, 0
		for _, r := range rs {
			if hw+lipgloss.Width(string(r)) > w-1-tw {
				break
			}
			head, hw = append(head, r), hw+lipgloss.Width(string(r))
		}
		return string(head) + "…" + tail
	}
	// No room for a head: keep as much of the end as fits.
	var end []rune
	ew := 1
	for i := len(rs) - 1; i >= 0; i-- {
		rw := lipgloss.Width(string(rs[i]))
		if ew+rw > w {
			break
		}
		end, ew = append(end, rs[i]), ew+rw
	}
	for i, j := 0, len(end)-1; i < j; i, j = i+1, j-1 {
		end[i], end[j] = end[j], end[i]
	}
	return "…" + string(end)
}

// shownEntry is an entry as shown: cleaned, and a blank entry named as one.
func shownEntry(r Row) string {
	if strings.TrimSpace(r.Entry) == "" {
		return "(blank entry)"
	}
	return ui.Clean(r.Entry)
}

// changedParts is what differs between an entry and its suggestion: the
// folder names that were changed, which is what the eye is looking for.
func changedParts(entry, suggestion string) string {
	a, _ := splitPath(strings.Trim(strings.TrimSpace(entry), `" `))
	b, _ := splitPath(strings.Trim(strings.TrimSpace(suggestion), `" `))
	if len(a) != len(b) {
		return suggestion
	}
	var diff []string
	for i := range a {
		if a[i] != b[i] {
			diff = append(diff, b[i])
		}
	}
	if len(diff) == 0 {
		return suggestion
	}
	return strings.Join(diff, `\`)
}

// second is the text of the second line of an entry, "" when it has none.
func second(r Row) string {
	switch {
	case r.Suggestion != "":
		s := "suggestion: " + changedParts(r.Entry, r.Suggestion)
		if r.SuggestionAt != "" {
			s += ", already on " + r.SuggestionAt
		}
		return s
	case r.Note != "":
		return r.Note
	}
	return ""
}

// tableRows builds the lines of the table. An entry that has more to say takes
// a second line, with empty # and STATUS. It returns the line of the selected
// entry.
func (m model) tableRows() (lines [][]string, selLine int) {
	ew := m.entryWidth()
	rows := m.rows()
	for _, i := range m.visible() {
		r := rows[i]
		if i == m.sel[m.tab] {
			selLine = len(lines)
		}
		lines = append(lines, []string{strconv.Itoa(r.Line), string(r.Status), shortenMiddle(shownEntry(r), ew)})
		if s := second(r); s != "" {
			lines = append(lines, []string{"", "", shortenMiddle(ui.Clean(s), ew)})
		}
	}
	return lines, selLine
}

// counts is "19 (7 issues)", "18 (ok)" or "18 (checking)".
func counts(rows []Row, problem string) string {
	if problem != "" {
		return "(cannot be edited)"
	}
	issues, checking := 0, false
	for _, r := range rows {
		if r.Status.Issue() {
			issues++
		}
		if r.Status == StatusChecking {
			checking = true
		}
	}
	switch {
	case checking:
		return fmt.Sprintf("%d (checking)", len(rows))
	case issues == 1:
		return fmt.Sprintf("%d (1 issue)", len(rows))
	case issues > 1:
		return fmt.Sprintf("%d (%d issues)", len(rows), issues)
	}
	return fmt.Sprintf("%d (ok)", len(rows))
}

func (m model) View() tea.View {
	w, h := max(m.width, 10), max(m.height, 5)
	line := func(st lipgloss.Style, s string) string {
		return st.Render(lipgloss.NewStyle().MaxWidth(w).Render(ui.Clean(s)))
	}
	var out []string

	// Header: name and list on the left, both counts on the right.
	left := " pathmedic"
	if m.tab == tabMachine {
		left += "  machine PATH (read-only)"
	} else {
		left += "  user PATH"
	}
	if n := m.unsavedCount(); n > 0 {
		left += fmt.Sprintf("  %d unsaved", n)
	}
	if m.stale {
		left += "  out of date: press r"
	}
	right := "user " + counts(m.userRows, m.snap.User.Problem) + "   machine " + counts(m.machineRows, m.snap.Machine.Problem)
	gapW := w - lipgloss.Width(left) - lipgloss.Width(right) - 1
	if gapW < 2 {
		right, gapW = "", 0
	}
	out = append(out, line(m.th.Title, left+strings.Repeat(" ", gapW)+right))

	switch {
	case m.ask != nil:
		out = append(out, strings.Split(m.ask.View(w, m.th), "\n")...)
		return m.finish(out, h)
	case m.review != nil:
		out = append(out, m.reviewLines(w)...)
		return m.finish(out, h)
	case m.detail:
		out = append(out, m.detailLines(w, h-2)...)
		return m.finish(out, h)
	case m.help:
		out = append(out, m.helpLines(w)...)
		return m.finish(out, h)
	}

	// The status takes as many lines as it needs, up to a few, so that a
	// message such as "pathmedic restore <id>" is never cut.
	statusStyle, statusText := m.statusLine()
	statusLines := []string{""}
	if statusText != "" {
		statusLines = nil
		for _, l := range wrap(statusText, w-1) {
			statusLines = append(statusLines, line(statusStyle, " "+l))
		}
		if maxLines := min(4, max(1, h/4)); len(statusLines) > maxLines {
			statusLines = statusLines[:maxLines]
		}
	}

	body := h - 2 - len(statusLines)
	vis := m.visible()
	if len(vis) == 0 {
		msg := "No entries."
		switch {
		case m.filter != "":
			msg = "Nothing matches the filter."
		case m.loading && !m.have:
			msg = "Reading PATH..."
		}
		out = append(out, "", line(m.th.Dim, " "+msg))
		for len(out) < body+1 {
			out = append(out, "")
		}
	} else {
		rows, sel := m.tableRows()
		out = append(out, strings.Split(ui.Table(w, body, tableCols, rows, sel, m.th), "\n")...)
	}

	for len(out) < h-1-len(statusLines) {
		out = append(out, "")
	}
	out = append(out, statusLines...)
	hints := " Enter details  d remove  f use suggestion  J/K reorder  s save  u undo  Tab machine  ? help  q quit"
	if m.tab == tabMachine {
		hints = " Enter details  / filter  r reload  Tab user  ? help  q quit"
	}
	if m.filtering {
		hints = " Enter keep filter   Esc clear   Backspace delete"
	}
	out = append(out, line(m.th.Dim, hints))
	return m.finish(out, h)
}

// statusLine picks what the status area shows, and in which style.
func (m model) statusLine() (lipgloss.Style, string) {
	problem := m.snap.User.Problem
	if m.tab == tabMachine {
		problem = m.snap.Machine.Problem
	}
	switch {
	case m.filtering:
		return m.th.Title, "/" + m.filter + "_"
	case m.status != "" && m.statusWarn:
		return m.th.Warn, m.status
	case m.status != "":
		return m.th.Dim, m.status
	case problem != "":
		return m.th.Warn, "Shown read-only: " + problem
	case m.loadErr != nil:
		return m.th.Warn, "Could not read PATH: " + m.loadErr.Error()
	case m.filter != "":
		return m.th.Dim, "filter: " + m.filter + "  (Esc clears)"
	}
	return m.th.Dim, ""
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

// wrap breaks text into lines of at most w cells without losing a character. It
// prefers to break after a space or a backslash.
func wrap(s string, w int) []string {
	w = max(w, 1)
	var lines []string
	cur, cw, lastBreak := []rune{}, 0, -1
	for _, r := range ui.Clean(s) {
		rw := max(lipgloss.Width(string(r)), 0)
		if cw+rw > w && len(cur) > 0 {
			cut := len(cur)
			if lastBreak > len(cur)/2 {
				cut = lastBreak
			}
			lines = append(lines, string(cur[:cut]))
			cur = append([]rune(nil), cur[cut:]...)
			cw = lipgloss.Width(string(cur))
			lastBreak = -1
		}
		cur, cw = append(cur, r), cw+rw
		if r == ' ' || r == '\\' {
			lastBreak = len(cur)
		}
	}
	return append(lines, string(cur))
}

// field draws "Label:  text" with the text wrapped under itself.
func field(label, text string, w int) []string {
	const indent = 14
	if w-indent < 12 { // too narrow for two columns: label above, text below
		out := []string{" " + label + ":"}
		for _, l := range wrap(text, w-2) {
			out = append(out, "  "+l)
		}
		return out
	}
	var out []string
	for i, l := range wrap(text, w-indent-1) {
		prefix := strings.Repeat(" ", indent)
		if i == 0 {
			prefix = fmt.Sprintf(" %-*s", indent-1, label+":")
		}
		out = append(out, prefix+l)
	}
	return out
}

// detailLines shows everything about the selected entry, wrapped and never cut.
func (m model) detailLines(w, room int) []string {
	rows := m.rows()
	if m.sel[m.tab] >= len(rows) {
		return nil
	}
	r := rows[m.sel[m.tab]]
	var all []string
	all = append(all, "", m.th.Dim.Render(fmt.Sprintf(" %s line %d", r.Scope, r.Line)), "")
	all = append(all, field("Entry", shownEntry(r), w)...)
	if r.Folder != "" {
		all = append(all, field("Folder", r.Folder, w)...)
	}
	all = append(all, field("Status", string(r.Status), w)...)
	if r.Note != "" {
		all = append(all, field("Note", r.Note, w)...)
	}
	if r.Suggestion != "" {
		all = append(all, field("Suggestion", r.Suggestion, w)...)
	}
	if r.SuggestionAt != "" {
		all = append(all, field("Already listed", "the suggested folder is already on "+r.SuggestionAt+", so this entry can be removed", w)...)
	}
	if r.DuplicateOf != "" {
		all = append(all, field("Duplicate of", r.DuplicateOf, w)...)
	}
	room = max(room, 1)
	start := min(m.scroll, max(len(all)-room, 0))
	end := min(start+room, len(all))
	out := append([]string(nil), all[start:end]...)
	for len(out) < room-1 && len(all) <= room {
		out = append(out, "")
	}
	out = append(out, m.th.Dim.Render(lipgloss.NewStyle().MaxWidth(w).Render(" Enter, Esc or q closes"+scrollNote(start, end, len(all)))))
	return out
}

func scrollNote(start, end, total int) string {
	if start == 0 && end == total {
		return ""
	}
	return fmt.Sprintf("   Up/Down scroll (lines %d-%d of %d)", start+1, end, total)
}

func (m model) helpLines(w int) []string {
	text := []string{
		"",
		" Up/Down, j/k   move",
		" Enter          details of the entry, in full",
		" d              remove the entry (user list)",
		" f              use the suggestion in its place",
		" J, K           move the entry down or up",
		" u              take back the last edit",
		" s              review and save (a backup is made first)",
		" Tab            switch between the user and the machine PATH",
		" /              filter by entry, status or note",
		" r              reload from the registry and check again",
		" Esc            clear the filter or close help",
		" q, Ctrl+C      quit",
		"",
		" Nothing is written until you save. The machine PATH is read-only.",
	}
	for i, s := range text {
		text[i] = m.th.Dim.Render(lipgloss.NewStyle().MaxWidth(w).Render(s))
	}
	return text
}

// runTUI opens the interactive list.
func runTUI(a app) int {
	if !a.interactive() {
		return usageErr(a, "the interactive screen needs a terminal. Use pathmedic --json to print the entries")
	}
	final, err := tea.NewProgram(newModel(a.src, a.saver, a.checker)).Run()
	return finishTUI(a, final, err)
}

// reviewLines draws the review: what will change, scrolled to the window.
func (m model) reviewLines(w int) []string {
	rv := m.review
	end := min(rv.scroll+rv.room, len(rv.wrapped))
	lines := append([]string(nil), rv.wrapped[rv.scroll:end]...)
	if len(rv.wrapped) > rv.room {
		note := fmt.Sprintf("lines %d-%d of %d   Up/Down scroll", rv.scroll+1, end, len(rv.wrapped))
		if m.status != "" {
			note = m.status + "   " + note // for example "Scroll to the end first."
		}
		lines = append(lines, note)
	}
	c := ui.Confirm{Title: "Save " + plural(rv.changes, "change") + " to the user PATH?", Lines: lines}
	return strings.Split(c.View(w, m.th), "\n")
}

// finishTUI runs after the terminal is restored and gives the exit code.
//
// What it says depends on whether a save was still running in the final model,
// whatever ended the program (q, Ctrl+C twice, Ctrl+Break, an error). Ctrl+Break
// reaches Bubble Tea as InterruptMsg, never reaches Update, and makes Run return
// ErrProgramKilled with the final model. If the result of the running save is
// known anyway, it is printed and decides the code; otherwise it says the save
// had not finished. Bubble Tea does not wait for a running command, so a hung
// save cannot hold the program up: the process exits when run returns. When a
// save finished earlier, its message is printed, because the undo command in it
// would otherwise disappear with the screen.
func finishTUI(a app, final tea.Model, err error) int {
	code := 0
	if err != nil && !errors.Is(err, tea.ErrProgramKilled) {
		fmt.Fprintf(a.err, "pathmedic: %v\n", err)
		code = 1
	}
	m, ok := final.(model)
	if !ok {
		return code
	}
	if m.saving {
		if done := m.record.get(); done != nil {
			text, warn := saveMessage(done.res, done.err)
			return printSaveMessage(a, text, warn, done.err, code)
		}
		fmt.Fprintln(a.err, "pathmedic: The save had not finished, so PATH may or may not have changed. Check it with pathmedic, and see pathmedic backups to undo.")
		return 1
	}
	if m.lastSave != "" {
		return printSaveMessage(a, m.lastSave, m.lastSaveWarn, m.lastSaveErr, code)
	}
	return code
}

// printSaveMessage says the result of a save: on stdout when PATH was saved
// and Windows was told, on stderr otherwise. A failed save makes the code 1.
func printSaveMessage(a app, text string, warn bool, err error, code int) int {
	text = ui.Clean(text)
	switch {
	case err != nil:
		fmt.Fprintf(a.err, "pathmedic: %s\n", text)
		return 1
	case warn:
		fmt.Fprintf(a.err, "pathmedic: %s\n", text)
	default:
		fmt.Fprintln(a.out, text)
	}
	return code
}
