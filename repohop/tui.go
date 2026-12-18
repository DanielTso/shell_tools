package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/DanielTso/shell_tools/internal/ui"
)

// fetchSlots is how many fetches run at once. They are one per git folder.
const fetchSlots = 4

// Messages.
type (
	findDoneMsg struct {
		seq   int
		repos []Repo
		errs  []error
	}
	stateMsg struct {
		path  string
		seq   int
		state State
		err   error
	}
	fetchDoneMsg struct {
		job fetchJob
		err error
	}
	openDoneMsg struct {
		label string
		err   error
	}
)

// fetchJob is one fetch: a git folder, and the repo it was asked for.
type fetchJob struct {
	key   string // the common folder, without case
	repo  Repo
	batch int // 0 for a single fetch, else the number of the F that asked
}

// batchInfo counts the results of one F.
type batchInfo struct {
	total, done, fetched, failed, noRemote int
	unread, reading                        int // repos that F skipped: could not be read, still being read
}

// fetchRecord keeps which fetches are running outside the model, which is
// copied on every message. If the program ends in a way that never reaches
// Update, such as Ctrl+Break, this is still right.
type fetchRecord struct {
	mu      sync.Mutex
	running map[string]string // key -> label
}

func (r *fetchRecord) start(key, label string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.running == nil {
		r.running = map[string]string{}
	}
	r.running[key] = label
}

func (r *fetchRecord) done(key string) {
	r.mu.Lock()
	delete(r.running, key)
	r.mu.Unlock()
}

// names returns the labels of the fetches running now, in order.
func (r *fetchRecord) names() []string {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, 0, len(r.running))
	for _, l := range r.running {
		out = append(out, l)
	}
	sort.Strings(out)
	return out
}

// waitIdle waits until no fetch is recorded as running, or d passes.
func (r *fetchRecord) waitIdle(d time.Duration) {
	deadline := time.Now().Add(d)
	for len(r.names()) > 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
}

type model struct {
	src        Source
	cfg        Config
	configPath string
	ctx        context.Context // ends when the screen closes
	now        func() time.Time

	keys          ui.Keys
	th            ui.Theme
	askBackground bool
	width, height int

	findSeq    int // number of the newest find
	finding    bool
	findErrs   []error
	readSeq    map[string]int // newest read number for each path
	seqCounter int

	all   []Row // every repo, sorted
	rows  []Row // what is shown: all, filtered
	sel   int
	moved bool   // the user has moved the selection
	key   string // path of the selected row

	filter    string
	filtering bool
	help      bool

	status     string
	statusWarn bool

	queue       []fetchJob
	inflight    map[string]fetchJob
	batches     map[int]*batchInfo
	batchSeq    int
	fetchFail   map[string]string // key -> what went wrong in the last fetch
	rec         *fetchRecord
	leaving     bool   // waiting for fetches to end before leaving
	leaveChoice string // what to choose when they have

	choice      string   // the folder chosen, "" when nothing was
	leftRunning []string // fetches that were still running when the screen closed
	leaveReport []string // fetches that failed while the screen waited to leave
}

// newModel builds the screen. filter is the text to start filtered by.
func newModel(src Source, cfg Config, configPath, filter string) model {
	m := model{
		src: src, cfg: cfg, configPath: configPath, ctx: context.Background(), now: time.Now,
		keys: ui.DefaultKeys(), th: ui.NewTheme(true), width: 100, height: 30,
		findSeq: 1, finding: true, // Init starts the first find
		readSeq: map[string]int{}, inflight: map[string]fetchJob{}, batches: map[int]*batchInfo{},
		fetchFail: map[string]string{}, rec: &fetchRecord{}, filter: filter,
	}
	if dark, ok := ui.ThemeOverride(os.Getenv("SHELLTOOLS_THEME")); ok {
		m.th = ui.NewTheme(dark)
	} else {
		m.askBackground = true
	}
	return m
}

func (m model) Init() tea.Cmd {
	cmds := []tea.Cmd{m.findCmd()}
	if m.askBackground {
		cmds = append(cmds, tea.RequestBackgroundColor)
	}
	return tea.Batch(cmds...)
}

// findCmd searches for repos in the background, tagged with the current number.
func (m model) findCmd() tea.Cmd {
	seq, src, ctx := m.findSeq, m.src, m.ctx
	return func() tea.Msg {
		repos, errs := src.Find(ctx)
		return findDoneMsg{seq: seq, repos: repos, errs: errs}
	}
}

// readCmd reads one repo. Its number replaces any older read of that path, so
// that an older result is dropped when it arrives.
func (m *model) readCmd(path string) tea.Cmd {
	m.seqCounter++
	seq, src, ctx := m.seqCounter, m.src, m.ctx
	m.readSeq[path] = seq
	return func() tea.Msg {
		st, err := src.State(ctx, path)
		return stateMsg{path: path, seq: seq, state: st, err: err}
	}
}

func (m *model) readAllCmds() []tea.Cmd {
	cmds := make([]tea.Cmd, 0, len(m.all))
	for _, r := range m.all {
		cmds = append(cmds, m.readCmd(r.Path))
	}
	return cmds
}

func (m model) fetchCmd(job fetchJob) tea.Cmd {
	src, ctx, rec := m.src, m.ctx, m.rec
	return func() tea.Msg {
		rec.start(job.key, job.repo.Label)
		err := src.Fetch(ctx, job.repo.Path)
		rec.done(job.key)
		return fetchDoneMsg{job: job, err: err}
	}
}

func (m model) openCmd(r Repo) tea.Cmd {
	src := m.src
	return func() tea.Msg { return openDoneMsg{label: r.Label, err: src.OpenCode(r.Path)} }
}

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
	case tea.BackgroundColorMsg:
		m.th = ui.NewTheme(msg.IsDark())
	case findDoneMsg:
		return m.onFound(msg)
	case stateMsg:
		return m.onState(msg)
	case fetchDoneMsg:
		return m.onFetched(msg)
	case openDoneMsg:
		if msg.err != nil {
			text := msg.err.Error()
			if !strings.HasSuffix(text, "was not found.") {
				text = "Could not open VS Code: " + text
			}
			m.setStatus(text, true)
		} else {
			m.setStatus("Opened "+msg.label+" in VS Code.", false)
		}
	case tea.KeyPressMsg:
		return m.onKey(msg)
	}
	return m, nil
}

func (m *model) setStatus(s string, warn bool) { m.status, m.statusWarn = s, warn }

// onFound takes the repos of a find. Rows that were known keep their state
// until the new read of them arrives.
func (m model) onFound(msg findDoneMsg) (tea.Model, tea.Cmd) {
	if msg.seq != m.findSeq {
		return m, nil // a find from before the newest: drop it
	}
	m.finding = false
	m.findErrs = msg.errs
	old := map[string]Row{}
	for _, r := range m.all {
		old[strings.ToLower(r.Path)] = r
	}
	rows := make([]Row, 0, len(msg.repos))
	known := map[string]bool{}
	for _, repo := range msg.repos {
		k := strings.ToLower(repo.Path)
		if known[k] {
			continue
		}
		known[k] = true
		r := Row{Repo: repo}
		if o, ok := old[k]; ok {
			r.State, r.Err = o.State, o.Err
		}
		rows = append(rows, r)
	}
	for path := range m.readSeq { // reads of repos that are gone are dropped
		if !known[strings.ToLower(path)] {
			delete(m.readSeq, path)
		}
	}
	m.all = rows
	SortRows(m.all)
	m.refilter()
	if m.leaving {
		return m, nil
	}
	return m, tea.Batch(m.readAllCmds()...)
}

// onState takes the result of one read, unless a newer read of that path exists.
func (m model) onState(msg stateMsg) (tea.Model, tea.Cmd) {
	if m.readSeq[msg.path] != msg.seq {
		return m, nil
	}
	for i := range m.all {
		if m.all[i].Path != msg.path {
			continue
		}
		if msg.err != nil {
			err := msg.err
			if errors.Is(err, context.DeadlineExceeded) {
				err = errTimeout
			}
			m.all[i].State, m.all[i].Err = nil, err
		} else {
			st := msg.state
			m.all[i].State, m.all[i].Err = &st, nil
		}
		break
	}
	SortRows(m.all)
	m.refilter()
	return m, nil
}

// refilter recomputes the visible rows. Until the user moves, the top row stays
// selected; after that the selection follows its path, or goes to the nearest
// row when that one is gone.
func (m *model) refilter() {
	words := strings.Fields(strings.ToLower(m.filter))
	m.rows = m.rows[:0:0]
	for _, r := range m.all {
		if labelHas(r.Label, words) {
			m.rows = append(m.rows, r)
		}
	}
	idx := 0
	if m.moved {
		idx = -1
		for i, r := range m.rows {
			if r.Path == m.key {
				idx = i
				break
			}
		}
		if idx < 0 {
			idx = max(0, min(m.sel, len(m.rows)-1))
		}
	}
	m.sel = idx
	if len(m.rows) > 0 {
		m.key = m.rows[idx].Path
	}
}

func (m *model) move(d int) {
	if len(m.rows) == 0 {
		return
	}
	m.moved = true
	m.sel = max(0, min(m.sel+d, len(m.rows)-1))
	m.key = m.rows[m.sel].Path
}

func (m model) selected() (Row, bool) {
	if m.sel < 0 || m.sel >= len(m.rows) {
		return Row{}, false
	}
	return m.rows[m.sel], true
}

func (m model) onKey(raw tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	k := ui.Normalize(raw) // Caps Lock and Num Lock must not change what a key means
	if m.leaving {
		return m.onLeavingKey(k)
	}
	m.status = "" // a message lasts until the next key
	if m.filtering {
		return m.onFilterKey(k, raw)
	}
	switch {
	case key.Matches(k, m.keys.Quit):
		return m.leave("")
	case key.Matches(k, m.keys.Up):
		m.move(-1)
	case key.Matches(k, m.keys.Down):
		m.move(1)
	case key.Matches(k, m.keys.Filter):
		m.filtering = true
	case key.Matches(k, m.keys.Refresh):
		m.findSeq++
		m.finding = true
		return m, m.findCmd()
	case key.Matches(k, m.keys.Help):
		m.help = !m.help
	case key.Matches(k, m.keys.Enter):
		if r, ok := m.selected(); ok {
			return m.leave(r.Path)
		}
	case k.String() == "f":
		return m.fetchSelected()
	case k.String() == "F":
		return m.fetchAll()
	case k.String() == "o":
		if r, ok := m.selected(); ok {
			return m, m.openCmd(r.Repo)
		}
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
		return m.leave("")
	case "enter":
		m.filtering = false // keep the filter; a second Enter goes there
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

// leave ends the screen with choice ("" for none). Ending git in the middle of
// a fetch can leave a lock file in the repo, so when fetches are running the
// queue is emptied and the screen waits for them.
func (m model) leave(choice string) (tea.Model, tea.Cmd) {
	if len(m.inflight) == 0 {
		m.choice = choice
		return m, tea.Quit
	}
	m.queue = nil
	m.leaving, m.leaveChoice = true, choice
	return m, nil
}

// onLeavingKey handles keys while waiting for fetches. Ctrl+C leaves at once
// with no choice, so that a stuck fetch cannot trap the user.
func (m model) onLeavingKey(k tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch {
	case k.String() == "ctrl+c":
		m.choice = ""
		return m, tea.Quit
	case key.Matches(k, m.keys.Quit):
		m.leaveChoice = "" // q means no choice, whatever was pressed before
	case key.Matches(k, m.keys.Enter):
		if r, ok := m.selected(); ok {
			m.leaveChoice = r.Path
		}
	}
	return m, nil
}

func (m *model) fetching(k string) bool {
	if _, ok := m.inflight[k]; ok {
		return true
	}
	for _, j := range m.queue {
		if j.key == k {
			return true
		}
	}
	return false
}

// startFetches starts queued fetches while there is room.
func (m *model) startFetches() []tea.Cmd {
	var cmds []tea.Cmd
	for len(m.queue) > 0 && len(m.inflight) < fetchSlots {
		job := m.queue[0]
		m.queue = m.queue[1:]
		m.inflight[job.key] = job
		cmds = append(cmds, m.fetchCmd(job))
	}
	return cmds
}

func commonKey(r Row) string { return strings.ToLower(r.State.CommonDir) }

func (m model) fetchSelected() (tea.Model, tea.Cmd) {
	r, ok := m.selected()
	if !ok {
		return m, nil
	}
	switch {
	case r.State == nil && r.Err == nil:
		m.setStatus(r.Label+" is still being read.", false)
		return m, nil
	case r.State == nil:
		m.setStatus(r.Label+" could not be read, so it is not fetched.", true)
		return m, nil
	case m.fetching(commonKey(r)):
		m.setStatus("Already fetching "+r.Label+".", false)
		return m, nil
	}
	m.queue = append(m.queue, fetchJob{key: commonKey(r), repo: r.Repo})
	m.setStatus("Fetching "+r.Label+"...", false)
	return m, tea.Batch(m.startFetches()...)
}

// fetchAll fetches every repo that has been read, once for each git folder.
func (m model) fetchAll() (tea.Model, tea.Cmd) {
	var jobs []fetchJob
	seen := map[string]bool{}
	var unread, reading int
	for _, r := range m.all {
		if r.Err != nil {
			unread++
		} else if r.State == nil {
			reading++
		}
		if r.State == nil || r.State.CommonDir == "" {
			continue
		}
		k := commonKey(r)
		if seen[k] || m.fetching(k) {
			continue
		}
		seen[k] = true
		jobs = append(jobs, fetchJob{key: k, repo: r.Repo})
	}
	if len(jobs) == 0 {
		text := "Nothing to fetch yet."
		if unread > 0 {
			text = "Nothing to fetch: " + skipText(unread, reading)
		} else if len(m.queue)+len(m.inflight) > 0 {
			text = "Already fetching."
		}
		m.setStatus(text, unread > 0)
		return m, nil
	}
	m.batchSeq++
	m.batches[m.batchSeq] = &batchInfo{total: len(jobs), unread: unread, reading: reading}
	for _, j := range jobs {
		j.batch = m.batchSeq
		m.queue = append(m.queue, j)
	}
	m.setStatus(fmt.Sprintf("Fetching %d...", len(jobs)), false)
	return m, tea.Batch(m.startFetches()...)
}

// onFetched takes the result of a fetch, starts the next queued one, and reads
// every row of that git folder again.
func (m model) onFetched(msg fetchDoneMsg) (tea.Model, tea.Cmd) {
	job := msg.job
	delete(m.inflight, job.key)
	var own repoSettingsError
	switch {
	case msg.err == nil:
		delete(m.fetchFail, job.key)
	case errors.Is(msg.err, errNoRemote):
	case errors.As(msg.err, &own):
		m.fetchFail[job.key] = msg.err.Error()
	default:
		m.fetchFail[job.key] = ui.Clean(msg.err.Error())
	}
	var cmds []tea.Cmd
	if !m.leaving {
		cmds = append(cmds, m.startFetches()...)
		if msg.err == nil || !(errors.Is(msg.err, errNoRemote) || errors.As(msg.err, &own)) {
			for _, r := range m.all {
				if r.State != nil && commonKey(r) == job.key {
					cmds = append(cmds, m.readCmd(r.Path))
				}
			}
		}
		if job.batch == 0 {
			text, warn := fetchText(job.repo.Label, msg.err)
			m.setStatus(text, warn)
		} else if b := m.batches[job.batch]; b != nil {
			b.done++
			switch {
			case msg.err == nil:
				b.fetched++
			case errors.Is(msg.err, errNoRemote):
				b.noRemote++
			default:
				b.failed++
			}
			if b.done == b.total {
				delete(m.batches, job.batch)
				m.setStatus(batchText(*b))
			}
		}
	}
	if m.leaving && msg.err != nil && !errors.Is(msg.err, errNoRemote) {
		// the screen is about to close, so say it on stderr
		text, _ := fetchText(job.repo.Label, msg.err)
		m.leaveReport = append(m.leaveReport, text)
	}
	if m.leaving && len(m.inflight) == 0 {
		m.choice = m.leaveChoice
		return m, tea.Quit
	}
	return m, tea.Batch(cmds...)
}

// fetchText words the result of one fetch, and says whether it is a warning.
func fetchText(label string, err error) (string, bool) {
	var own repoSettingsError
	switch {
	case err == nil:
		return "Fetched " + label + ".", false
	case errors.Is(err, errNoRemote):
		return label + " has no remote.", false
	case errors.As(err, &own):
		return fmt.Sprintf("Not fetched: %s has settings a fetch cannot trust (%s). If you trust the repo, run git fetch there yourself.",
			label, strings.Join(own.Keys, ", ")), true
	}
	return "Could not fetch " + label + ": " + err.Error(), true
}

// batchText words the result of F, leaving out what is zero.
func batchText(b batchInfo) (string, bool) {
	var parts []string
	if b.fetched > 0 {
		parts = append(parts, fmt.Sprintf("Fetched %d.", b.fetched))
	}
	if b.failed > 0 {
		parts = append(parts, fmt.Sprintf("%d failed.", b.failed))
	}
	switch {
	case b.noRemote == 1:
		parts = append(parts, "1 has no remote.")
	case b.noRemote > 1:
		parts = append(parts, fmt.Sprintf("%d have no remote.", b.noRemote))
	}
	if b.unread > 0 || b.reading > 0 {
		parts = append(parts, skipText(b.unread, b.reading))
	}
	return strings.Join(parts, " "), b.failed > 0 || b.unread > 0
}

// skipText says how many repos F left out.
func skipText(unread, reading int) string {
	var parts []string
	if unread > 0 {
		parts = append(parts, fmt.Sprintf("%d could not be read.", unread))
	}
	if reading > 0 {
		parts = append(parts, fmt.Sprintf("%d still being read.", reading))
	}
	return strings.Join(parts, " ")
}

var tableCols = []ui.Column{
	{Title: "REPO", Min: 8, Flex: true},
	{Title: "BRANCH", Min: 8, Flex: true, DropBelow: 56},
	{Title: "CHANGES", Min: 7},
	{Title: "SYNC", Min: 8},
	{Title: "LAST COMMIT", Min: 11, DropBelow: 72},
}

func (m model) tableRows() [][]string {
	now := m.now()
	out := make([][]string, len(m.rows))
	for i, r := range m.rows {
		branch, last := "...", "..."
		switch {
		case r.Err != nil:
			branch, last = "-", "-"
		case r.State != nil:
			branch, last = r.State.Branch, Ago(r.State.LastCommit, now)
			if r.State.HasCommits() && branch == "" {
				branch = "at " + r.State.Commit
			}
			if branch == "" {
				branch = "-"
			}
			if last == "" {
				last = "-"
			}
		}
		out[i] = []string{r.Label, branch, r.ChangesText(), r.SyncText(), last}
	}
	return out
}

func (m model) attention() int {
	n := 0
	for _, r := range m.all {
		if r.NeedsAttention() {
			n++
		}
	}
	return n
}

// notChecked counts the repos that the trust rules refused.
func (m model) notChecked() int {
	n := 0
	for _, r := range m.all {
		if _, ok := r.NotChecked(); ok {
			n++
		}
	}
	return n
}

func (m model) reading() int {
	n := 0
	for _, r := range m.all {
		if r.Reading() {
			n++
		}
	}
	return n
}

func (m model) headerRight() string {
	if m.finding && len(m.all) == 0 {
		return "looking..."
	}
	total := fmt.Sprintf("%d repos", len(m.all))
	if len(m.all) == 1 {
		total = "1 repo"
	}
	if len(m.rows) != len(m.all) {
		total = fmt.Sprintf("%d of %s", len(m.rows), total)
	}
	need := fmt.Sprintf("%d need attention", m.attention())
	if m.attention() == 1 {
		need = "1 needs attention"
	}
	right := total + "  " + need
	if n := m.notChecked(); n > 0 {
		right += fmt.Sprintf("  %d not checked", n)
	}
	if n := m.reading(); n > 0 {
		right += fmt.Sprintf("  reading %d...", n)
	}
	if m.finding {
		right += "  looking..."
	}
	return right
}

// detail is the second line under the table: what went wrong, or the last fetch.
func (m model) detail(r Row) string {
	if nc, ok := r.NotChecked(); ok {
		return "Not checked: " + nc.Text
	}
	switch {
	case r.Err != nil:
		return "Could not read: " + r.Err.Error()
	case r.State == nil:
		return "Reading..."
	}
	if msg, ok := m.fetchFail[commonKey(r)]; ok {
		return "fetch failed: " + msg
	}
	fetch := "no fetch recorded"
	if !r.State.LastFetch.IsZero() {
		fetch = "fetched " + Ago(r.State.LastFetch, m.now())
	}
	if note := r.State.NewFilesNote; note != "" {
		return "* New files were not counted: " + note + "  " + fetch
	}
	return fetch
}

func (m model) fetchWaitText() string {
	n := len(m.inflight)
	word := "fetches"
	if n == 1 {
		word = "fetch"
	}
	return fmt.Sprintf("Waiting for %d %s. Ctrl+C leaves now.", n, word)
}

// statusLine picks the one line shown above the key hints.
func (m model) statusLine() (string, lipgloss.Style) {
	switch {
	case m.leaving:
		return m.fetchWaitText(), m.th.Warn
	case m.filtering:
		return "/" + m.filter + "_", m.th.Title
	case m.status != "":
		if m.statusWarn {
			return m.status, m.th.Warn
		}
		return m.status, m.th.Dim
	case len(m.inflight)+len(m.queue) > 0:
		return fmt.Sprintf("Fetching %d...", len(m.inflight)+len(m.queue)), m.th.Dim
	case len(m.findErrs) > 0:
		return describeFindError(m.findErrs[0], m.configPath), m.th.Warn
	case m.filter != "":
		return "filter: " + m.filter + "  (Esc clears)", m.th.Dim
	case len(m.cfg.Roots) == 1:
		return fmt.Sprintf("Only %s is searched. Add folders to \"roots\" in %s", m.cfg.Roots[0], m.configPath), m.th.Dim
	}
	return "", m.th.Dim
}

func (m model) View() tea.View {
	w, h := max(m.width, 10), max(m.height, 8)
	line := func(st lipgloss.Style, s string) string {
		return st.Render(lipgloss.NewStyle().MaxWidth(w).Render(ui.Clean(s)))
	}
	left, right := " repohop", m.headerRight()
	gapW := w - lipgloss.Width(left) - lipgloss.Width(right) - 1
	if gapW < 2 {
		right, gapW = "", 0
	}
	out := []string{line(m.th.Title, left+strings.Repeat(" ", gapW)+right)}
	if m.help {
		out = append(out, m.helpLines(w)...)
		return m.finish(out, h)
	}

	body := h - 5 // the table, with its header, then two detail lines, status and hints
	switch {
	case m.finding && len(m.all) == 0:
		out = append(out, "", line(m.th.Dim, " Looking for repos..."))
	case len(m.rows) == 0 && m.filter != "":
		out = append(out, "", line(m.th.Dim, fmt.Sprintf(" No repo matches %q. Esc shows all.", m.filter)))
	case len(m.rows) == 0:
		out = append(out, "", line(m.th.Dim, " No repos found."))
	default:
		out = append(out, strings.Split(ui.Table(w, body, tableCols, m.tableRows(), m.sel, m.th), "\n")...)
	}
	for len(out) < h-4 {
		out = append(out, "")
	}
	if r, ok := m.selected(); ok {
		out = append(out, line(m.th.Dim, " "+r.Path), line(m.th.Dim, " "+m.detail(r)))
	} else {
		out = append(out, "", "")
	}
	text, st := m.statusLine()
	if text != "" {
		text = " " + text
	}
	out = append(out, line(st, text))
	hints := " Enter go there   o open in VS Code   f fetch   F fetch all   / filter   ? help   q quit"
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
		" Enter          go to the selected repo and close",
		" o              open the selected repo in VS Code",
		" f              fetch the selected repo (its worktrees share one fetch)",
		" F              fetch every repo that has been read",
		" /              filter by name; Enter keeps it, Esc clears it",
		" r              look for repos again",
		" Esc            clear the filter or close help",
		" q, Ctrl+C      quit; the folder stays as it was",
		"",
		" * new files were not counted, see the line under the list",
		" The numbers are as of the last fetch. repohop never changes your files;",
		" it only fetches, when you press f or F.",
		" While fetches run, leaving waits for them. Ctrl+C a second time leaves now.",
	}
	for i, s := range text {
		text[i] = m.th.Dim.Render(lipgloss.NewStyle().MaxWidth(w).Render(s))
	}
	return text
}

// runScreen opens the screen and returns the model as it was left.
func runScreen(m model) (model, error) { return runScreenWith(m) }

// runScreenWith is runScreen with options for the program, so that tests can
// give it input and output of their own.
func runScreenWith(m model, opts ...tea.ProgramOption) (model, error) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m.ctx = ctx
	return runProgram(tea.NewProgram(m, opts...), m, cancel)
}

// runProgram runs p, then ends what is still running: cancel ends the git
// commands, and it waits a moment for them to unwind.
func runProgram(p *tea.Program, start model, cancel context.CancelFunc) (model, error) {
	final, err := p.Run()
	left, err := endScreen(start, final, err)
	cancel()
	start.rec.waitIdle(3 * time.Second)
	return left, err
}

// endScreen runs after the terminal is restored. Whatever ended the program
// (a key, Ctrl+Break, an error), the fetches still running are read from the
// record that the fetches themselves keep, not from the final model, which may
// not have seen the latest message.
func endScreen(start model, final tea.Model, err error) (model, error) {
	m, ok := final.(model)
	if !ok {
		m = start
	}
	m.leftRunning = start.rec.names()
	if errors.Is(err, tea.ErrProgramKilled) {
		err = nil // Ctrl+Break and the like: nothing was chosen
	}
	return m, err
}
