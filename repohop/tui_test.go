package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

func press(s string) tea.KeyPressMsg {
	switch s {
	case "enter":
		return tea.KeyPressMsg{Code: tea.KeyEnter}
	case "esc":
		return tea.KeyPressMsg{Code: tea.KeyEscape}
	case "down":
		return tea.KeyPressMsg{Code: tea.KeyDown}
	case "up":
		return tea.KeyPressMsg{Code: tea.KeyUp}
	case "backspace":
		return tea.KeyPressMsg{Code: tea.KeyBackspace}
	}
	r := []rune(s)[0]
	return tea.KeyPressMsg{Code: r, Text: s}
}

var ctrlC = tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}

func send(t *testing.T, m model, msg tea.Msg) (model, tea.Cmd) {
	t.Helper()
	nm, cmd := m.Update(msg)
	return nm.(model), cmd
}

// quits says whether a command is tea.Quit.
func quits(c tea.Cmd) bool {
	if c == nil {
		return false
	}
	_, ok := c().(tea.QuitMsg)
	return ok
}

// runCmd runs a command and returns what it sent. A batch is run one command
// after the other. A command that has not answered within wait is left behind.
func runCmd(cmd tea.Cmd, wait time.Duration) []tea.Msg {
	if cmd == nil {
		return nil
	}
	ch := make(chan tea.Msg, 1)
	go func() { ch <- cmd() }()
	select {
	case msg := <-ch:
		if b, ok := msg.(tea.BatchMsg); ok {
			var out []tea.Msg
			for _, c := range b {
				out = append(out, runCmd(c, wait)...)
			}
			return out
		}
		return []tea.Msg{msg}
	case <-time.After(wait):
		return nil
	}
}

// settle runs cmd, sends what comes back to the model, runs what that gives,
// and so on, until nothing is left.
func settle(t *testing.T, m model, cmd tea.Cmd) model {
	t.Helper()
	for i := 0; cmd != nil && i < 100; i++ {
		var next []tea.Cmd
		for _, msg := range runCmd(cmd, 300*time.Millisecond) {
			var c tea.Cmd
			m, c = send(t, m, msg)
			if c != nil {
				next = append(next, c)
			}
		}
		cmd = tea.Batch(next...)
	}
	return m
}

var fixedNow = time.Date(2026, 12, 17, 12, 0, 0, 0, time.Local)

// threeRepos: alpha has changes, beta is clean, gamma is clean and older.
func threeRepos() *fakeSource {
	src := newFake(repoAt(`C:\dev\alpha`), repoAt(`C:\dev\beta`), repoAt(`C:\dev\gamma`))
	a := cleanState()
	a.Changed, a.LastCommit, a.CommonDir = 4, fixedNow.Add(-26*time.Hour), `C:\dev\alpha\.git`
	a.Ahead, a.Unpushed = 2, 2
	b := cleanState()
	b.LastCommit, b.CommonDir = fixedNow.Add(-3*time.Hour), `C:\dev\beta\.git`
	g := cleanState()
	g.LastCommit, g.CommonDir = fixedNow.Add(-24*24*time.Hour), `C:\dev\gamma\.git`
	src.states[`C:\dev\alpha`], src.states[`C:\dev\beta`], src.states[`C:\dev\gamma`] = a, b, g
	return src
}

func newScreen(t *testing.T, src Source, filter string) model {
	t.Helper()
	t.Setenv("SHELLTOOLS_THEME", "dark")
	m := newModel(src, DefaultConfig(), `C:\cfg\repohop\config.json`, filter)
	m.now = func() time.Time { return fixedNow }
	m, _ = send(t, m, tea.WindowSizeMsg{Width: 100, Height: 24})
	return m
}

// loaded is a screen after the find and every read.
func loaded(t *testing.T, src Source) model {
	t.Helper()
	m := newScreen(t, src, "")
	return settle(t, m, m.findCmd())
}

func rowLabels(m model) []string {
	var out []string
	for _, r := range m.rows {
		out = append(out, r.Label)
	}
	return out
}

func selectedLabel(m model) string {
	r, _ := m.selected()
	return r.Label
}

func TestTUIListsBeforeStates(t *testing.T) {
	src := threeRepos()
	m := newScreen(t, src, "")
	if v := m.View().Content; !strings.Contains(v, "Looking for repos...") {
		t.Errorf("before the find:\n%s", v)
	}
	msgs := runCmd(m.findCmd(), time.Second)
	if len(msgs) != 1 {
		t.Fatalf("find gave %v", msgs)
	}
	m, reads := send(t, m, msgs[0])
	v := m.View().Content
	for _, want := range []string{"alpha", "beta", "gamma", "3 repos", "reading 3...", "..."} {
		if !strings.Contains(v, want) {
			t.Errorf("view lacks %q:\n%s", want, v)
		}
	}
	if reads == nil {
		t.Fatal("no reads were started")
	}
	for p, n := range src.stateCalls {
		if n != 0 {
			t.Errorf("%s was read before the reads ran", p)
		}
	}
	m = settle(t, m, reads)
	v = m.View().Content
	if strings.Contains(v, "reading") || !strings.Contains(v, "1 needs attention") {
		t.Errorf("after the reads:\n%s", v)
	}
	// attention first, then the newest commit
	if got := rowLabels(m); strings.Join(got, ",") != "alpha,beta,gamma" {
		t.Errorf("order %v", got)
	}
	for _, want := range []string{"4 files", "2 to push", "yesterday", "clean", "up to date", "3 hours ago", "3 weeks ago", "main"} {
		if !strings.Contains(v, want) {
			t.Errorf("view lacks %q:\n%s", want, v)
		}
	}
	if !strings.Contains(v, ">alpha") || !strings.Contains(v, `C:\dev\alpha`) {
		t.Errorf("selected row or path:\n%s", v)
	}
}

func TestTUIHangingRepoDoesNotBlock(t *testing.T) {
	src := threeRepos()
	src.hang[`C:\dev\beta`] = true
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel() // ends the hanging read
	m := newScreen(t, src, "")
	m.ctx = ctx
	m = settle(t, m, m.findCmd())
	v := m.View().Content
	if !strings.Contains(v, "reading 1...") || !strings.Contains(v, "alpha") || !strings.Contains(v, "gamma") {
		t.Errorf("view:\n%s", v)
	}
	if got := rowLabels(m); strings.Join(got, ",") != "alpha,gamma,beta" { // still reading goes last
		t.Errorf("order %v", got)
	}
	// Enter works on a row that has been read, and on the one still reading
	m2, c := send(t, m, press("enter"))
	if !quits(c) || m2.choice != `C:\dev\alpha` {
		t.Errorf("enter: choice %q", m2.choice)
	}
	m, _ = send(t, m, press("down"))
	m, _ = send(t, m, press("down"))
	if selectedLabel(m) != "beta" {
		t.Fatalf("selected %q", selectedLabel(m))
	}
	if m, c = send(t, m, press("enter")); !quits(c) || m.choice != `C:\dev\beta` {
		t.Errorf("enter on the unread row: choice %q", m.choice)
	}
}

func TestTUIEnterChooses(t *testing.T) {
	m := loaded(t, threeRepos())
	m, _ = send(t, m, press("down"))
	m, c := send(t, m, press("enter"))
	if !quits(c) || m.choice != `C:\dev\beta` {
		t.Fatalf("choice %q", m.choice)
	}
	// nothing to choose in an empty list
	empty := loaded(t, newFake())
	if empty, c = send(t, empty, press("enter")); quits(c) || empty.choice != "" {
		t.Error("Enter chose from an empty list")
	}
}

func TestTUIQuitChoosesNothing(t *testing.T) {
	for _, k := range []tea.KeyPressMsg{press("q"), ctrlC} {
		m := loaded(t, threeRepos())
		m, c := send(t, m, k)
		if !quits(c) || m.choice != "" {
			t.Errorf("%v: choice %q quit %v", k, m.choice, quits(c))
		}
	}
	// and run then exits 3, with the choice file empty
	f := newQuick(t, true, "")
	f.a.screen = func(m model) (model, error) {
		m = settle(t, m, m.findCmd())
		m, _ = send(t, m, press("q"))
		return m, nil
	}
	if code := run(f.a, []string{"--choice-file", f.file}); code != 3 || f.written(t) != "" {
		t.Errorf("exit %d, file %q", code, f.written(t))
	}
	f.a.screen = func(m model) (model, error) {
		m = settle(t, m, m.findCmd())
		m, _ = send(t, m, press("enter"))
		return m, nil
	}
	if code := run(f.a, []string{"--choice-file", f.file}); code != 0 || !strings.HasPrefix(f.written(t), `C:\dev\`) {
		t.Errorf("exit %d, file %q", code, f.written(t))
	}
}

func TestTUISelection(t *testing.T) {
	// Before the user moves, the top row stays selected, whatever the order does.
	src := threeRepos()
	m := newScreen(t, src, "")
	m, reads := send(t, m, runCmd(m.findCmd(), time.Second)[0])
	if selectedLabel(m) == "" {
		t.Fatal("nothing selected")
	}
	m = settle(t, m, reads)
	if selectedLabel(m) != "alpha" {
		t.Fatalf("top row is %q", selectedLabel(m))
	}
	// gamma gets uncommitted work and moves to the top: the selection stays on the top row
	g := src.states[`C:\dev\gamma`]
	g.Untracked, g.LastCommit = 1, fixedNow
	src.states[`C:\dev\gamma`] = g
	m = settle(t, m, tea.Batch(m.readCmd(`C:\dev\gamma`)))
	if got := rowLabels(m); got[0] != "gamma" || selectedLabel(m) != "gamma" {
		t.Errorf("order %v, selected %q", got, selectedLabel(m))
	}
	// after moving, the selection follows the repo
	m, _ = send(t, m, press("down")) // alpha
	if selectedLabel(m) != "alpha" {
		t.Fatalf("selected %q", selectedLabel(m))
	}
	b := src.states[`C:\dev\beta`]
	b.Changed, b.LastCommit = 1, fixedNow.Add(time.Hour)
	src.states[`C:\dev\beta`] = b
	m = settle(t, m, tea.Batch(m.readCmd(`C:\dev\beta`)))
	if got := rowLabels(m); got[0] != "beta" || selectedLabel(m) != "alpha" {
		t.Errorf("order %v, selected %q", got, selectedLabel(m))
	}
	// the repo disappears: the nearest row is selected
	src.repos = []Repo{repoAt(`C:\dev\beta`), repoAt(`C:\dev\gamma`)}
	m, _ = send(t, m, press("r"))
	m = settle(t, m, m.findCmd())
	if selectedLabel(m) == "" || len(m.rows) != 2 {
		t.Errorf("rows %v selected %q", rowLabels(m), selectedLabel(m))
	}
	// keys never move off the ends
	for i := 0; i < 5; i++ {
		m, _ = send(t, m, press("down"))
	}
	if m.sel != 1 {
		t.Errorf("sel %d", m.sel)
	}
	for i := 0; i < 5; i++ {
		m, _ = send(t, m, press("k"))
	}
	if m.sel != 0 {
		t.Errorf("sel %d", m.sel)
	}
}

func TestTUILateResultsIgnored(t *testing.T) {
	src := threeRepos()
	m := loaded(t, src)

	// an old find
	m, _ = send(t, m, press("r"))
	old := m.findSeq - 1
	m, _ = send(t, m, findDoneMsg{seq: old, repos: []Repo{repoAt(`C:\dev\stale`)}})
	if len(m.all) != 3 || !m.finding {
		t.Errorf("an old find was used: %v finding %v", rowLabels(m), m.finding)
	}
	m = settle(t, m, m.findCmd())
	if m.finding || len(m.all) != 3 {
		t.Errorf("the newest find: %v finding %v", rowLabels(m), m.finding)
	}

	// an old state
	path := `C:\dev\beta`
	first := m.readCmd(path)  // number n
	second := m.readCmd(path) // number n+1
	oldMsg := first().(stateMsg)
	oldMsg.state.Changed = 99
	newMsg := second().(stateMsg)
	m, _ = send(t, m, newMsg)
	m, _ = send(t, m, oldMsg)
	for _, r := range m.all {
		if r.Path == path && (r.State == nil || r.State.Changed == 99) {
			t.Errorf("an old read replaced a newer one: %+v", r.State)
		}
	}

	// a read from before a fetch, arriving after the read that the fetch started
	before := m.readCmd(path)() // the repo was read, then the fetch finished
	st := cleanState()
	st.Behind, st.CommonDir = 1, `C:\dev\beta\.git`
	src.mu.Lock()
	src.states[path] = st
	src.mu.Unlock()
	m, c := send(t, m, press("down")) // beta is the second row
	if selectedLabel(m) != "beta" {
		t.Fatalf("selected %q", selectedLabel(m))
	}
	m, c = send(t, m, press("f"))
	m = settle(t, m, c) // the fetch, then the read it asks for
	m, _ = send(t, m, before)
	for _, r := range m.all {
		if r.Path == path && (r.State == nil || r.State.Behind != 1) {
			t.Errorf("a read from before the fetch won: %+v", r.State)
		}
	}
}

// worktrees: main and two worktrees share a git folder; other is separate.
func worktreeSource() *fakeSource {
	src := newFake(repoAt(`C:\dev\main`), repoAt(`C:\dev\wt1`), repoAt(`C:\dev\wt2`), repoAt(`C:\dev\other`))
	for _, p := range []string{`C:\dev\main`, `C:\dev\wt1`, `C:\dev\wt2`} {
		s := cleanState()
		s.CommonDir = `C:\dev\main\.git`
		src.states[p] = s
	}
	o := cleanState()
	o.CommonDir = `C:\dev\other\.git`
	src.states[`C:\dev\other`] = o
	return src
}

func TestTUIFetchOncePerCommonDir(t *testing.T) {
	src := worktreeSource()
	m := loaded(t, src)
	for _, p := range []string{`C:\dev\main`, `C:\dev\wt1`, `C:\dev\wt2`, `C:\dev\other`} {
		src.stateCalls[p] = 0
	}
	m, c := send(t, m, press("F"))
	if len(m.inflight) != 2 {
		t.Fatalf("%d fetches started, want 2", len(m.inflight))
	}
	m = settle(t, m, c)
	if len(src.fetched) != 2 {
		t.Errorf("fetched %v", src.fetched)
	}
	// every row of both git folders was read again, once
	for p, n := range src.stateCalls {
		if n != 1 {
			t.Errorf("%s was read %d times after the fetch", p, n)
		}
	}
	if !strings.Contains(m.status, "Fetched 2.") {
		t.Errorf("status %q", m.status)
	}

	// f on a worktree while its git folder is being fetched is ignored
	src.fetchGate = make(chan struct{})
	for i := range m.all { // select a worktree row
		if m.all[i].Path == `C:\dev\wt2` {
			m.moved = true
			m.key = `C:\dev\wt2`
			m.refilter()
		}
	}
	if selectedLabel(m) != "wt2" {
		t.Fatalf("selected %q", selectedLabel(m))
	}
	m, c = send(t, m, press("f"))
	if len(m.inflight) != 1 || c == nil {
		t.Fatalf("inflight %d", len(m.inflight))
	}
	done := make(chan []tea.Msg, 1)
	go func() { done <- runCmd(c, 5*time.Second) }()
	m, c2 := send(t, m, press("f"))
	if c2 != nil || !strings.Contains(m.status, "Already fetching") || len(m.inflight) != 1 {
		t.Errorf("a second f: cmd %v status %q inflight %d", c2 != nil, m.status, len(m.inflight))
	}
	m, c3 := send(t, m, press("F"))
	if len(m.inflight) != 2 || c3 == nil { // wt2's folder is skipped; only the other one starts
		t.Errorf("F while one is running: inflight %d", len(m.inflight))
	}
	done3 := make(chan []tea.Msg, 1)
	go func() { done3 <- runCmd(c3, 5*time.Second) }()
	src.fetchGate <- struct{}{}
	src.fetchGate <- struct{}{}
	for _, msg := range <-done {
		m, _ = send(t, m, msg)
	}
	for _, msg := range <-done3 {
		m, _ = send(t, m, msg)
	}
	if len(m.inflight) != 0 {
		t.Errorf("inflight %d", len(m.inflight))
	}
}

func TestTUIFetchLimit(t *testing.T) {
	var repos []Repo
	for i := 0; i < 10; i++ {
		repos = append(repos, repoAt(fmt.Sprintf(`C:\dev\r%02d`, i)))
	}
	src := newFake(repos...)
	for i, r := range repos {
		s := cleanState()
		s.CommonDir = fmt.Sprintf(`C:\dev\r%02d\.git`, i)
		src.states[r.Path] = s
	}
	src.fetchGate = make(chan struct{}) // each fetch waits for the test to let it end
	m := loaded(t, src)
	m, c := send(t, m, press("F"))
	if len(m.inflight) != fetchSlots || len(m.queue) != 10-fetchSlots {
		t.Fatalf("inflight %d queue %d", len(m.inflight), len(m.queue))
	}

	results := make(chan tea.Msg, 100)
	var wg sync.WaitGroup
	var runAsync func(tea.Cmd)
	runAsync = func(c tea.Cmd) {
		if c == nil {
			return
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			msg := c()
			if b, ok := msg.(tea.BatchMsg); ok {
				for _, bc := range b {
					runAsync(bc)
				}
				return
			}
			results <- msg
		}()
	}
	runAsync(c)
	for i := 0; i < 500; i++ { // wait until all the slots are busy
		src.mu.Lock()
		busy := src.active
		src.mu.Unlock()
		if busy == fetchSlots {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	for done := 0; done < 10; {
		src.fetchGate <- struct{}{} // one fetch may end
		for ended := false; !ended; {
			select {
			case msg := <-results:
				var next tea.Cmd
				m, next = send(t, m, msg)
				if len(m.inflight) > fetchSlots {
					t.Fatalf("%d fetches in flight", len(m.inflight))
				}
				runAsync(next)
				if _, ok := msg.(fetchDoneMsg); ok {
					ended = true
					done++
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("no result after %d fetches", done)
			}
		}
	}
	wg.Wait()
	src.mu.Lock()
	defer src.mu.Unlock()
	if len(src.fetched) != 10 || src.maxActive != fetchSlots {
		t.Errorf("fetched %d, at most %d at once, want 10 and %d", len(src.fetched), src.maxActive, fetchSlots)
	}
}

func TestTUIFetchResults(t *testing.T) {
	// one repo at a time
	for _, c := range []struct {
		name string
		err  error
		want string
	}{
		{"ok", nil, "Fetched alpha."},
		{"fails", errors.New("could not resolve host"), "Could not fetch alpha: could not resolve host"},
		{"timed out", errTimeout, "Could not fetch alpha: timed out"},
		{"no remote", errNoRemote, "alpha has no remote."},
		{"own program", repoSettingsError{Keys: []string{"core.sshCommand"}}, "Not fetched: alpha has settings a fetch cannot trust (core.sshCommand). If you trust the repo, run git fetch there yourself."},
	} {
		src := threeRepos()
		src.fetchErrs[`C:\dev\alpha`] = c.err
		m := loaded(t, src)
		m, cmd := send(t, m, press("f"))
		m = settle(t, m, cmd)
		if m.status != c.want {
			t.Errorf("%s: status %q want %q", c.name, m.status, c.want)
		}
		if got := m.statusWarn; got != (c.err != nil && !errors.Is(c.err, errNoRemote)) {
			t.Errorf("%s: warn %v", c.name, got)
		}
		detail := m.detail(m.rows[0])
		if c.err != nil && !errors.Is(c.err, errNoRemote) && !strings.HasPrefix(detail, "fetch failed: ") {
			t.Errorf("%s: detail %q", c.name, detail)
		}
		if c.err == nil && detail != "fetched just now" && detail != "no fetch recorded" {
			t.Errorf("%s: detail %q", c.name, detail)
		}
	}

	// F: counts, leaving out zeros
	var repos []Repo
	for i := 0; i < 6; i++ {
		repos = append(repos, repoAt(fmt.Sprintf(`C:\dev\r%d`, i)))
	}
	build := func(errs map[int]error) *fakeSource {
		src := newFake(repos...)
		for i, r := range repos {
			s := cleanState()
			s.CommonDir = fmt.Sprintf(`C:\dev\r%d\.git`, i)
			src.states[r.Path] = s
			src.fetchErrs[r.Path] = errs[i]
		}
		return src
	}
	for _, c := range []struct {
		name string
		errs map[int]error
		want string
	}{
		{"all", nil, "Fetched 6."},
		{"mixed", map[int]error{1: errors.New("x"), 2: repoSettingsError{Keys: []string{"core.gitProxy"}}, 3: errNoRemote}, "Fetched 3. 2 failed. 1 has no remote."},
		{"two without remote", map[int]error{0: errNoRemote, 1: errNoRemote}, "Fetched 4. 2 have no remote."},
		{"none", map[int]error{0: errors.New("a"), 1: errors.New("a"), 2: errors.New("a"), 3: errors.New("a"), 4: errors.New("a"), 5: errors.New("a")}, "6 failed."},
	} {
		m := loaded(t, build(c.errs))
		m, cmd := send(t, m, press("F"))
		m = settle(t, m, cmd)
		if m.status != c.want {
			t.Errorf("%s: status %q want %q", c.name, m.status, c.want)
		}
	}

	// F before anything was read
	src := threeRepos()
	m := newScreen(t, src, "")
	m, _ = send(t, m, runCmd(m.findCmd(), time.Second)[0])
	if m, c := send(t, m, press("F")); c != nil || !strings.Contains(m.status, "Nothing to fetch") {
		t.Errorf("status %q", m.status)
	}
	if m, c := send(t, m, press("f")); c != nil || !strings.Contains(m.status, "still being read") {
		t.Errorf("status %q", m.status)
	}
}

func TestTUIFetchNotForBrokenRepo(t *testing.T) {
	src := threeRepos()
	src.errs[`C:\dev\alpha`] = errors.New("not a git repository")
	m := loaded(t, src)
	if selectedLabel(m) != "alpha" {
		t.Fatalf("selected %q", selectedLabel(m))
	}
	m, c := send(t, m, press("f"))
	if c != nil || !strings.Contains(m.status, "could not be read") || len(src.fetched) != 0 {
		t.Errorf("status %q", m.status)
	}
	if d := m.detail(m.rows[0]); !strings.Contains(d, "not a git repository") {
		t.Errorf("detail %q", d)
	}
}

// ---- leaving ----

func fetchingFixture(t *testing.T, n int) (model, *fakeSource, []tea.Cmd) {
	t.Helper()
	var repos []Repo
	for i := 0; i < n; i++ {
		repos = append(repos, repoAt(fmt.Sprintf(`C:\dev\r%02d`, i)))
	}
	src := newFake(repos...)
	for i, r := range repos {
		s := cleanState()
		s.CommonDir = fmt.Sprintf(`C:\dev\r%02d\.git`, i)
		src.states[r.Path] = s
	}
	src.fetchGate = make(chan struct{}, n)
	m := loaded(t, src)
	m, c := send(t, m, press("F"))
	var started []tea.Cmd
	switch msg := c().(type) { // splitting a batch does not run its commands
	case tea.BatchMsg:
		started = msg
	default:
		t.Fatalf("not a batch: %T", msg)
	}
	if len(m.inflight) == 0 {
		t.Fatal("no fetch started")
	}
	return m, src, started
}

func TestTUILeaveDuringFetch(t *testing.T) {
	// q: waits, empties the queue, leaves when the running fetches end
	m, src, started := fetchingFixture(t, 7)
	if len(m.queue) != 3 || len(m.inflight) != 4 {
		t.Fatalf("queue %d inflight %d", len(m.queue), len(m.inflight))
	}
	m, c := send(t, m, press("q"))
	if quits(c) || !m.leaving || len(m.queue) != 0 {
		t.Fatalf("q during a fetch: leaving %v queue %d", m.leaving, len(m.queue))
	}
	if v := m.View().Content; !strings.Contains(v, "Waiting for 4 fetches. Ctrl+C leaves now.") {
		t.Errorf("view:\n%s", v)
	}
	for _, k := range []tea.KeyPressMsg{press("j"), press("f"), press("F"), press("o"), press("r"), press("x")} {
		if m, c = send(t, m, k); quits(c) || c != nil {
			t.Errorf("%v did something while waiting", k)
		}
	}
	var msgs []tea.Msg
	for i := 0; i < len(started); i++ {
		src.fetchGate <- struct{}{}
		msgs = append(msgs, started[i]())
	}
	for i, msg := range msgs {
		m, c = send(t, m, msg)
		if i < len(msgs)-1 && quits(c) {
			t.Fatalf("left after %d of %d fetches ended", i+1, len(msgs))
		}
	}
	if !quits(c) || m.choice != "" {
		t.Errorf("after the last fetch: quit %v choice %q", quits(c), m.choice)
	}
	if len(src.fetched) != 4 {
		t.Errorf("the queue was not emptied: fetched %d", len(src.fetched))
	}

	// Enter: waits, then leaves with the choice
	m, src, started = fetchingFixture(t, 2)
	m, c = send(t, m, press("enter"))
	if quits(c) || !m.leaving || m.choice != "" {
		t.Fatalf("Enter during a fetch: leaving %v choice %q", m.leaving, m.choice)
	}
	want := m.leaveChoice
	if want == "" {
		t.Fatal("no choice kept")
	}
	for i := range started {
		src.fetchGate <- struct{}{}
		m, c = send(t, m, started[i]())
	}
	if !quits(c) || m.choice != want {
		t.Errorf("quit %v choice %q want %q", quits(c), m.choice, want)
	}

	// q after Enter: nothing is chosen
	m, src, started = fetchingFixture(t, 2)
	m, _ = send(t, m, press("enter"))
	m, _ = send(t, m, press("q"))
	for i := range started {
		src.fetchGate <- struct{}{}
		m, c = send(t, m, started[i]())
	}
	if !quits(c) || m.choice != "" {
		t.Errorf("q after Enter: quit %v choice %q", quits(c), m.choice)
	}

	// the first Ctrl+C waits, the second leaves at once with no choice
	m, _, _ = fetchingFixture(t, 2)
	m, c = send(t, m, ctrlC)
	if quits(c) || !m.leaving {
		t.Fatal("the first Ctrl+C left")
	}
	if m, c = send(t, m, ctrlC); !quits(c) || m.choice != "" {
		t.Errorf("the second Ctrl+C: quit %v", quits(c))
	}
	// even after Enter chose something
	m, _, _ = fetchingFixture(t, 2)
	m, _ = send(t, m, press("enter"))
	if m, c = send(t, m, ctrlC); !quits(c) || m.choice != "" {
		t.Errorf("Ctrl+C after Enter: quit %v choice %q", quits(c), m.choice)
	}
	// while typing a filter, the first Ctrl+C still waits
	m, _, _ = fetchingFixture(t, 2)
	m, _ = send(t, m, press("/"))
	if m, c = send(t, m, ctrlC); quits(c) || !m.leaving {
		t.Error("Ctrl+C while filtering did not wait")
	}

	// reading state never delays leaving
	m = newScreen(t, threeRepos(), "")
	m, _ = send(t, m, runCmd(m.findCmd(), time.Second)[0])
	if m, c = send(t, m, press("q")); !quits(c) {
		t.Error("q waited for reads")
	}
}

func TestRealProgramCtrlCTwiceDuringFetch(t *testing.T) {
	testRealProgramLeaving(t, "two Ctrl+C", func(p *tea.Program) {
		p.Send(ctrlC)
		p.Send(ctrlC)
	})
}

func TestRealProgramInterruptDuringFetch(t *testing.T) {
	// Ctrl+Break is not a key: Bubble Tea ends the program without Update.
	testRealProgramLeaving(t, "interrupt", func(p *tea.Program) { p.Send(tea.InterruptMsg{}) })
}

func testRealProgramLeaving(t *testing.T, name string, leave func(*tea.Program)) {
	t.Helper()
	t.Setenv("SHELLTOOLS_THEME", "dark")
	src := threeRepos()
	src.fetchGate = make(chan struct{})
	started := make(chan struct{})
	var once sync.Once
	src.onFetch = func() { once.Do(func() { close(started) }) }
	a, out, errb := testApp(t, src, true)
	choice := filepath.Join(t.TempDir(), "choice")
	if err := os.WriteFile(choice, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	pr, pw := io.Pipe()
	var p *tea.Program
	ready := make(chan struct{})
	a.screen = func(m model) (model, error) {
		ctx, cancel := context.WithCancel(context.Background())
		m.ctx = ctx
		p = tea.NewProgram(m, tea.WithInput(pr), tea.WithOutput(io.Discard), tea.WithoutSignalHandler())
		close(ready)
		return runProgram(p, m, cancel)
	}
	code := make(chan int, 1)
	go func() { code <- run(a, []string{"--choice-file", choice}) }()
	t.Cleanup(func() { pw.Close() })
	select {
	case <-ready:
	case <-time.After(5 * time.Second):
		t.Fatal("the screen did not open")
	}
	// F does nothing until the repos are read: press it until a fetch starts
	deadline := time.After(10 * time.Second)
	for waiting := true; waiting; {
		p.Send(press("F"))
		select {
		case <-started:
			waiting = false
		case <-time.After(30 * time.Millisecond):
		case <-deadline:
			t.Fatal("no fetch started")
		}
	}
	leave(p)
	select {
	case c := <-code:
		if c != 3 {
			t.Errorf("%s: exit %d, stderr %q", name, c, errb)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("%s: run did not return while the fetch was blocked", name)
	}
	e := errb.String()
	if strings.Count(e, "\n") != 1 || !strings.Contains(e, "you left while fetching") || !strings.Contains(e, "lock") {
		t.Errorf("%s: stderr %q", name, e)
	}
	if data, _ := os.ReadFile(choice); len(data) != 0 || out.Len() != 0 {
		t.Errorf("%s: choice %q stdout %q", name, data, out)
	}
}

func TestRealProgramLeavesByItselfWhenTheFetchEnds(t *testing.T) {
	t.Setenv("SHELLTOOLS_THEME", "dark")
	src := threeRepos()
	src.fetchErrs[`C:\dev\alpha`] = errors.New("could not resolve host")
	src.fetchErrs[`C:\dev\beta`] = errNoRemote
	src.fetchGate = make(chan struct{})
	started := make(chan struct{})
	var once sync.Once
	src.onFetch = func() { once.Do(func() { close(started) }) }
	a, out, errb := testApp(t, src, true)
	pr, pw := io.Pipe()
	t.Cleanup(func() { pw.Close() })
	var p *tea.Program
	ready := make(chan struct{})
	a.screen = func(m model) (model, error) {
		ctx, cancel := context.WithCancel(context.Background())
		m.ctx = ctx
		p = tea.NewProgram(m, tea.WithInput(pr), tea.WithOutput(io.Discard), tea.WithoutSignalHandler())
		close(ready)
		return runProgram(p, m, cancel)
	}
	code := make(chan int, 1)
	go func() { code <- run(a, nil) }()
	<-ready
	deadline := time.After(10 * time.Second)
	for waiting := true; waiting; {
		p.Send(press("F"))
		select {
		case <-started:
			waiting = false
		case <-time.After(30 * time.Millisecond):
		case <-deadline:
			t.Fatal("no fetch started")
		}
	}
	p.Send(press("q"))
	select {
	case <-code:
		t.Fatal("left while a fetch was running")
	case <-time.After(300 * time.Millisecond):
	}
	for i := 0; i < 3; i++ {
		src.fetchGate <- struct{}{} // all three git folders
	}
	select {
	case c := <-code:
		// a failed fetch is told on stderr, because the screen that would show it is gone
		if e := errb.String(); c != 3 || out.Len() != 0 || e != "repohop: Could not fetch alpha: could not resolve host\n" {
			t.Errorf("exit %d stderr %q stdout %q", c, errb, out)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("did not leave when the fetches ended")
	}
}

func TestRunPrintsWhatWasLeftRunning(t *testing.T) {
	f := newQuick(t, true, "")
	f.a.screen = func(m model) (model, error) {
		m.leftRunning = []string{"alpha", "beta"}
		return m, nil
	}
	code := run(f.a, []string{"--choice-file", f.file})
	if code != 3 || !strings.Contains(f.err.String(), "alpha, beta") || strings.Count(f.err.String(), "\n") != 1 {
		t.Errorf("exit %d stderr %q", code, f.err)
	}
}

func TestEndScreenNeverReadsTheStaleModel(t *testing.T) {
	// The final model may be older than the fetches: the record is what counts.
	m := newModel(newFake(), DefaultConfig(), "c", "")
	m.rec.start("k1", "alpha")
	fm, err := endScreen(m, m, tea.ErrProgramKilled)
	if err != nil || len(fm.leftRunning) != 1 || fm.leftRunning[0] != "alpha" {
		t.Errorf("err %v left %v", err, fm.leftRunning)
	}
	m.rec.done("k1")
	if fm, err = endScreen(m, nil, nil); err != nil || len(fm.leftRunning) != 0 {
		t.Errorf("err %v left %v", err, fm.leftRunning)
	}
	boom := errors.New("no terminal")
	if _, err = endScreen(m, m, boom); !errors.Is(err, boom) {
		t.Errorf("err %v", err)
	}
	if _, err = endScreen(m, m, fmt.Errorf("%w: %w", tea.ErrProgramKilled, tea.ErrInterrupted)); err != nil {
		t.Errorf("interrupt reported as %v", err)
	}
}

// ---- filter, display, other keys ----

func TestTUIFilterTypesKeys(t *testing.T) {
	src := newFake(repoAt(`C:\dev\qfo-lab`), repoAt(`C:\dev\other`))
	m := loaded(t, src)
	m, _ = send(t, m, press("/"))
	for _, k := range []string{"q", "f", "o", "F", "r", "?", "j"} {
		var c tea.Cmd
		m, c = send(t, m, press(k))
		if c != nil {
			t.Errorf("%q did something while filtering", k)
		}
	}
	if m.filter != "qfoFr?j" || len(src.fetched) != 0 || len(src.opened) != 0 || m.help {
		t.Errorf("filter %q fetched %v opened %v", m.filter, src.fetched, src.opened)
	}
	for i := 0; i < 4; i++ {
		m, _ = send(t, m, press("backspace"))
	}
	if m.filter != "qfo" || len(m.rows) != 1 {
		t.Fatalf("filter %q rows %v", m.filter, rowLabels(m))
	}
	// Enter keeps the filter; a second Enter goes there
	m, c := send(t, m, press("enter"))
	if quits(c) || m.filtering || m.filter != "qfo" {
		t.Fatalf("first Enter: filtering %v filter %q", m.filtering, m.filter)
	}
	m, c = send(t, m, press("enter"))
	if !quits(c) || m.choice != `C:\dev\qfo-lab` {
		t.Errorf("second Enter: choice %q", m.choice)
	}
	// Esc clears while typing, and after keeping
	m = loaded(t, src)
	m, _ = send(t, m, press("/"))
	m, _ = send(t, m, press("z"))
	if len(m.rows) != 0 {
		t.Fatal("z matched")
	}
	m, _ = send(t, m, press("esc"))
	if m.filter != "" || m.filtering || len(m.rows) != 2 {
		t.Errorf("esc: filter %q rows %d", m.filter, len(m.rows))
	}
	m, _ = send(t, m, press("/"))
	m, _ = send(t, m, press("o"))
	m, _ = send(t, m, press("enter"))
	m, _ = send(t, m, press("esc"))
	if m.filter != "" || len(m.rows) != 2 {
		t.Errorf("esc after keeping: filter %q", m.filter)
	}
	// the words are every one of them in the label
	m, _ = send(t, m, press("/"))
	for _, k := range []string{"o", "t", " ", "h"} {
		m, _ = send(t, m, tea.KeyPressMsg{Code: []rune(k)[0], Text: k})
	}
	if got := rowLabels(m); len(got) != 1 || got[0] != "other" {
		t.Errorf("rows %v for %q", got, m.filter)
	}
}

func TestTUIStartingFilter(t *testing.T) {
	m := newScreen(t, threeRepos(), "gam")
	m = settle(t, m, m.findCmd())
	if got := rowLabels(m); len(got) != 1 || got[0] != "gamma" {
		t.Errorf("rows %v", got)
	}
	if v := m.View().Content; !strings.Contains(v, "1 of 3 repos") {
		t.Errorf("header:\n%s", v)
	}
	m = newScreen(t, threeRepos(), "zzz")
	m = settle(t, m, m.findCmd())
	if v := m.View().Content; !strings.Contains(v, `No repo matches "zzz". Esc shows all.`) {
		t.Errorf("view:\n%s", v)
	}
	m, _ = send(t, m, press("esc"))
	if len(m.rows) != 3 {
		t.Errorf("Esc did not show all: %d", len(m.rows))
	}
}

func TestTUIMessagesAndHints(t *testing.T) {
	// the one-root hint
	m := loaded(t, threeRepos())
	if v := m.View().Content; !strings.Contains(v, `Only C:\dev is searched. Add folders to "roots" in C:\cfg\repohop\config.json`) {
		t.Errorf("hint missing:\n%s", v)
	}
	// not with two roots
	m.cfg.Roots = []string{`C:\dev`, `D:\x`}
	if v := m.View().Content; strings.Contains(v, "is searched") {
		t.Errorf("hint with two roots:\n%s", v)
	}
	// a folder error comes before the hint
	m.cfg.Roots = []string{`C:\dev`}
	m.findErrs = []error{rootMissingError{`C:\gone`}}
	v := m.View().Content
	if !strings.Contains(v, `C:\gone does not exist. Change "roots" in C:\cfg\repohop\config.json.`) || strings.Contains(v, "is searched") {
		t.Errorf("folder error:\n%s", v)
	}
	// no repos
	e := loaded(t, newFake())
	if v := e.View().Content; !strings.Contains(v, "No repos found.") || !strings.Contains(v, "0 repos") {
		t.Errorf("empty:\n%s", v)
	}
	// header counts and the singular
	one := loaded(t, newFake(repoAt(`C:\dev\solo`)))
	if v := one.View().Content; !strings.Contains(v, "1 repo  0 need attention") {
		t.Errorf("one repo:\n%s", v)
	}
	// help says the numbers are as of the last fetch
	h, _ := send(t, m, press("?"))
	if v := h.View().Content; !strings.Contains(v, "as of the last fetch") {
		t.Errorf("help:\n%s", v)
	}
	h, _ = send(t, h, press("esc"))
	if h.help {
		t.Error("Esc did not close help")
	}
	// the key hints
	if v := m.View().Content; !strings.Contains(v, "Enter go there") || !strings.Contains(v, "o open in VS Code") || !strings.Contains(v, "F fetch all") {
		t.Errorf("hints:\n%s", v)
	}
}

func TestTUIDetailLines(t *testing.T) {
	src := threeRepos()
	g := src.states[`C:\dev\alpha`]
	g.LastFetch = fixedNow.Add(-5 * time.Minute)
	src.states[`C:\dev\alpha`] = g
	m := loaded(t, src)
	if d := m.detail(m.rows[0]); d != "fetched 5 minutes ago" {
		t.Errorf("detail %q", d)
	}
	if d := m.detail(m.rows[1]); d != "no fetch recorded" {
		t.Errorf("detail %q", d)
	}
	src.errs[`C:\dev\beta`] = errTimeout
	m = loaded(t, src)
	for _, r := range m.rows {
		if r.Label == "beta" && m.detail(r) != "Could not read: timed out" {
			t.Errorf("detail %q", m.detail(r))
		}
	}
}

func TestTUIDetachedAndNoCommitsAndErrors(t *testing.T) {
	src := newFake(repoAt(`C:\dev\det`), repoAt(`C:\dev\empty`), repoAt(`C:\dev\bad`))
	d := cleanState()
	d.Branch, d.Upstream = "", ""
	d.Commit = "5159fa8"
	src.states[`C:\dev\det`] = d
	src.states[`C:\dev\empty`] = State{Branch: "main", CommonDir: `C:\dev\empty\.git`}
	src.errs[`C:\dev\bad`] = errors.New("fatal: not a git repository")
	m := loaded(t, src)
	v := m.View().Content
	for _, want := range []string{"at 5159fa8", "detached", "no commits", "git error", "1 needs attention"} {
		if !strings.Contains(v, want) {
			t.Errorf("view lacks %q:\n%s", want, v)
		}
	}
}

func TestTUIOpenCode(t *testing.T) {
	src := threeRepos()
	m := loaded(t, src)
	m, c := send(t, m, press("o"))
	m = settle(t, m, c)
	if len(src.opened) != 1 || src.opened[0] != `C:\dev\alpha` || m.status != "Opened alpha in VS Code." {
		t.Errorf("opened %v status %q", src.opened, m.status)
	}
	if m.choice != "" {
		t.Error("o closed the screen")
	}
	src.openErr = errNoCode
	m, c = send(t, m, press("o"))
	m = settle(t, m, c)
	if m.status != "VS Code was not found." || !m.statusWarn {
		t.Errorf("status %q", m.status)
	}
	src.openErr = errors.New("access denied")
	m, c = send(t, m, press("o"))
	m = settle(t, m, c)
	if m.status != "Could not open VS Code: access denied" {
		t.Errorf("status %q", m.status)
	}
	// nothing selected: nothing happens
	e := loaded(t, newFake())
	if _, c := send(t, e, press("o")); c != nil {
		t.Error("o with no rows did something")
	}
}

func TestTUIFitsWidth(t *testing.T) {
	src := newFake(repoAt(`C:\dev\evil`), repoAt(`C:\dev\`+strings.Repeat("long-name-", 12)), repoAt(`C:\dev\日本語日本語日本語日本語日本語日本語`))
	evil := cleanState()
	evil.Branch = "feat/\x1b[2Jpwned\x1b]0;EVILTITLE\x07-" + strings.Repeat("x", 80)
	evil.Changed, evil.Untracked, evil.Conflicts, evil.Ahead, evil.Behind, evil.Unpushed = 1000, 20, 3, 12, 14, 12
	src.states[`C:\dev\evil`] = evil
	src.errs[`C:\dev\`+strings.Repeat("long-name-", 12)] = errors.New("fatal: \x1b[31mred\x1b[0m \x1b]0;EVILTITLE\x07 " + strings.Repeat("very long message ", 20))
	m := loaded(t, src)
	m.cfg.Roots = []string{`C:\dev`}
	for _, size := range [][2]int{{40, 12}, {60, 12}, {120, 30}, {20, 8}} {
		m, _ = send(t, m, tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		m2, _ := send(t, m, press("?"))
		m3, _ := send(t, m, press("/"))
		for _, v := range []string{m.View().Content, m2.View().Content, m3.View().Content} {
			if strings.Contains(v, "\x07") || strings.Contains(v, "[2J") || strings.Contains(v, "EVILTITLE") {
				t.Errorf("%v: escape leaked: %q", size, v)
			}
			lines := strings.Split(v, "\n")
			if len(lines) > size[1] {
				t.Errorf("%v: %d lines", size, len(lines))
			}
			for _, l := range lines {
				if w := lipgloss.Width(l); w > size[0] {
					t.Errorf("%v: line of %d columns: %q", size, w, l)
				}
			}
		}
		// select the error row, too
		for i := 0; i < 3; i++ {
			m, _ = send(t, m, press("down"))
			if w := maxWidth(m.View().Content); w > size[0] {
				t.Errorf("%v: row %d: %d columns", size, i, w)
			}
		}
	}
}

func maxWidth(v string) int {
	w := 0
	for _, l := range strings.Split(v, "\n") {
		w = max(w, lipgloss.Width(l))
	}
	return w
}

func TestTUIColumnsDropInOrder(t *testing.T) {
	m := loaded(t, threeRepos())
	head := func(w int) string {
		m2, _ := send(t, m, tea.WindowSizeMsg{Width: w, Height: 20})
		return strings.Split(m2.View().Content, "\n")[1]
	}
	if h := head(120); !strings.Contains(h, "LAST COMMIT") || !strings.Contains(h, "BRANCH") {
		t.Errorf("120: %q", h)
	}
	if h := head(71); strings.Contains(h, "LAST COMMIT") || !strings.Contains(h, "BRANCH") {
		t.Errorf("71: %q", h)
	}
	if h := head(55); strings.Contains(h, "LAST COMMIT") || strings.Contains(h, "BRANCH") || !strings.Contains(h, "SYNC") || !strings.Contains(h, "REPO") {
		t.Errorf("55: %q", h)
	}
}

func TestTUIThemeOverrideSkipsBackgroundQuery(t *testing.T) {
	t.Setenv("SHELLTOOLS_THEME", "light")
	if m := newModel(newFake(), DefaultConfig(), "c", ""); m.askBackground {
		t.Error("asked the terminal although SHELLTOOLS_THEME is set")
	}
	t.Setenv("SHELLTOOLS_THEME", "")
	if m := newModel(newFake(), DefaultConfig(), "c", ""); !m.askBackground {
		t.Error("did not ask the terminal")
	}
}

func TestTUIRefreshKeepsOldStateUntilTheNewOneArrives(t *testing.T) {
	src := threeRepos()
	m := loaded(t, src)
	m, c := send(t, m, press("r"))
	if !m.finding {
		t.Fatal("not finding")
	}
	msgs := runCmd(c, time.Second)
	m, reads := send(t, m, msgs[0])
	v := m.View().Content
	if !strings.Contains(v, "4 files") || strings.Contains(v, "reading") {
		t.Errorf("rows lost their state at once:\n%s", v)
	}
	if reads == nil {
		t.Fatal("no reads after the refresh")
	}
	// a new repo shows as still reading; a gone one disappears
	src.repos = []Repo{repoAt(`C:\dev\alpha`), repoAt(`C:\dev\new`)}
	src.states[`C:\dev\new`] = cleanState()
	m, c = send(t, m, press("r"))
	m, _ = send(t, m, runCmd(c, time.Second)[0])
	v = m.View().Content
	if strings.Contains(v, "beta") || !strings.Contains(v, "new") || !strings.Contains(v, "reading 1...") {
		t.Errorf("after a change:\n%s", v)
	}
}

func TestFindCode(t *testing.T) {
	root := t.TempDir()
	install := filepath.Join(root, "Microsoft VS Code")
	writeFile(t, filepath.Join(install, "bin", "code.cmd"), "@echo off")
	writeFile(t, filepath.Join(install, "bin", "code"), "#!/bin/sh")
	writeFile(t, filepath.Join(install, "Code.exe"), "x")
	noEnv := func(string) string { return "" }
	lookup := func(p string) func(string) (string, error) {
		return func(string) (string, error) { return p, nil }
	}

	// bin\code.cmd gives Code.exe, and never code.cmd
	for _, found := range []string{"code.cmd", "code"} {
		got, err := findCode(lookup(filepath.Join(install, "bin", found)), noEnv)
		if err != nil || got != filepath.Join(install, "Code.exe") {
			t.Errorf("%s: got %q %v", found, got, err)
		}
	}
	// Code.exe itself on PATH
	if got, err := findCode(lookup(filepath.Join(install, "Code.exe")), noEnv); err != nil || got != filepath.Join(install, "Code.exe") {
		t.Errorf("Code.exe: %q %v", got, err)
	}

	// no VS Code at all
	nothing := func(string) (string, error) { return "", errors.New("not found") }
	if got, err := findCode(nothing, noEnv); err == nil || err.Error() != "VS Code was not found." || got != "" {
		t.Errorf("none: %q %v", got, err)
	}

	// a code.cmd without Code.exe is never returned
	lone := filepath.Join(root, "lone")
	writeFile(t, filepath.Join(lone, "bin", "code.cmd"), "@echo off")
	if got, err := findCode(lookup(filepath.Join(lone, "bin", "code.cmd")), noEnv); err == nil || strings.Contains(strings.ToLower(got), "code.cmd") {
		t.Errorf("lone code.cmd: %q %v", got, err)
	}

	// the usual folders
	local := filepath.Join(root, "local")
	writeFile(t, filepath.Join(local, "Programs", "Microsoft VS Code", "Code.exe"), "x")
	env := func(k string) string {
		if k == "LOCALAPPDATA" {
			return local
		}
		return ""
	}
	if got, err := findCode(nothing, env); err != nil || got != filepath.Join(local, "Programs", "Microsoft VS Code", "Code.exe") {
		t.Errorf("LOCALAPPDATA: %q %v", got, err)
	}
	pf := filepath.Join(root, "pf")
	writeFile(t, filepath.Join(pf, "Microsoft VS Code", "Code.exe"), "x")
	env = func(k string) string {
		if k == "ProgramFiles" {
			return pf
		}
		return ""
	}
	if got, err := findCode(lookup(filepath.Join(lone, "bin", "code.cmd")), env); err != nil || got != filepath.Join(pf, "Microsoft VS Code", "Code.exe") {
		t.Errorf("ProgramFiles: %q %v", got, err)
	}
}

func TestStartDetachedPath(t *testing.T) {
	out := filepath.Join(t.TempDir(), "record")
	t.Setenv("REPOHOP_TEST_MODE", "record")
	t.Setenv("REPOHOP_TEST_OUT", out)
	arg := `C:\dev\a&b %PATH% ^x`
	if err := startDetached(os.Args[0], arg); err != nil {
		t.Fatal(err)
	}
	waitFor(t, out)
	data, _ := os.ReadFile(out)
	if want := `["C:\\dev\\a\u0026b %PATH% ^x"]` + "\n"; string(data) != want {
		t.Errorf("recorded %q want %q", data, want)
	}
}

func TestStartDetachedDropsElectronRunAsNode(t *testing.T) {
	out := filepath.Join(t.TempDir(), "env")
	t.Setenv("REPOHOP_TEST_MODE", "recordenv")
	t.Setenv("REPOHOP_TEST_OUT", out)
	t.Setenv("ELECTRON_RUN_AS_NODE", "1")
	if err := startDetached(os.Args[0], `C:\dev\x`); err != nil {
		t.Fatal(err)
	}
	waitFor(t, out)
	if data, _ := os.ReadFile(out); string(data) != "false" {
		t.Errorf("ELECTRON_RUN_AS_NODE reached the program: %q", data)
	}
}

func waitFor(t *testing.T, path string) {
	t.Helper()
	for i := 0; i < 100; i++ {
		if st, err := os.Stat(path); err == nil && st.Size() > 0 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("%s did not appear", path)
}

func TestLeavingReportsFetchesThatFailed(t *testing.T) {
	m, src, started := fetchingFixture(t, 3)
	src.fetchErrs[`C:\dev\r00`] = errors.New("could not resolve host")
	src.fetchErrs[`C:\dev\r01`] = repoSettingsError{Keys: []string{"http.proxy"}}
	src.fetchErrs[`C:\dev\r02`] = errNoRemote // not a failure
	m, _ = send(t, m, press("q"))
	var c tea.Cmd
	for i := range started {
		src.fetchGate <- struct{}{}
		m, c = send(t, m, started[i]())
	}
	if !quits(c) {
		t.Fatal("did not leave")
	}
	want := []string{
		"Could not fetch r00: could not resolve host",
		"Not fetched: r01 has settings a fetch cannot trust (http.proxy). If you trust the repo, run git fetch there yourself.",
	}
	if !reflect.DeepEqual(m.leaveReport, want) {
		t.Errorf("report %q", m.leaveReport)
	}
	// without a fetch to wait for, there is nothing to report
	m = loaded(t, threeRepos())
	if m, _ = send(t, m, press("q")); len(m.leaveReport) != 0 {
		t.Errorf("report %q", m.leaveReport)
	}
}

func TestRunPrintsTheFetchesThatFailedWhileLeaving(t *testing.T) {
	f := newQuick(t, true, "")
	f.a.screen = func(m model) (model, error) {
		m.leaveReport = []string{"Could not fetch a: x", "Could not fetch b: y"}
		return m, nil
	}
	code := run(f.a, []string{"--choice-file", f.file})
	if code != 3 || f.err.String() != "repohop: Could not fetch a: x\nrepohop: Could not fetch b: y\n" {
		t.Errorf("exit %d stderr %q", code, f.err)
	}
}

func TestTUIFetchAllSaysWhatItSkipped(t *testing.T) {
	src := threeRepos()
	src.errs[`C:\dev\gamma`] = errors.New("not a git repository")
	src.hang[`C:\dev\beta`] = true
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m := newScreen(t, src, "")
	m.ctx = ctx
	m = settle(t, m, m.findCmd()) // alpha is read, gamma could not be read, beta is still being read
	m, c := send(t, m, press("F"))
	m = settle(t, m, c)
	want := "Fetched 1. 1 could not be read. 1 still being read."
	if m.status != want || !m.statusWarn {
		t.Errorf("status %q want %q", m.status, want)
	}

	// nothing to fetch, but something was skipped
	src2 := newFake(repoAt(`C:\dev\a`), repoAt(`C:\dev\b`))
	src2.errs[`C:\dev\a`] = errors.New("x")
	src2.errs[`C:\dev\b`] = errors.New("y")
	m = loaded(t, src2)
	m, c = send(t, m, press("F"))
	if c != nil || m.status != "Nothing to fetch: 2 could not be read." {
		t.Errorf("status %q", m.status)
	}
	// and only the failures, when everything could be read
	m = loaded(t, threeRepos())
	m, c = send(t, m, press("F"))
	m = settle(t, m, c)
	if m.status != "Fetched 3." {
		t.Errorf("status %q", m.status)
	}
}

func TestNotCheckedRow(t *testing.T) {
	src := threeRepos()
	const sentence = "the repo's own settings include one that repohop does not know to be harmless: diff.orderfile"
	src.errs[`C:\dev\beta`] = notCheckedError{reasonSettings, sentence}
	m := loaded(t, src)
	v := m.View().Content
	if !strings.Contains(v, "1 not checked") {
		t.Errorf("header lacks 1 not checked:\n%s", v)
	}
	if !strings.Contains(v, "not checked ") && !strings.Contains(v, "not checked\n") {
		t.Errorf("SYNC lacks not checked:\n%s", v)
	}
	if got := m.notChecked(); got != 1 {
		t.Errorf("notChecked %d", got)
	}
	// alpha needs attention too, and beta counts
	if !strings.Contains(v, "2 need attention") {
		t.Errorf("header lacks 2 need attention:\n%s", v)
	}
	var beta Row
	for _, r := range m.rows {
		if r.Label == "beta" {
			beta = r
		}
	}
	if d := m.detail(beta); d != "Not checked: "+sentence {
		t.Errorf("detail %q", d)
	}
	// moving to it still works
	for m.rows[m.sel].Label != "beta" {
		m, _ = send(t, m, press("down"))
	}
	m, c := send(t, m, press("enter"))
	if !quits(c) || m.choice != `C:\dev\beta` {
		t.Fatalf("choice %q", m.choice)
	}
}

func TestGitErrorRowIsNotNotCheckedInTheScreen(t *testing.T) {
	src := threeRepos()
	src.errs[`C:\dev\beta`] = errors.New("fatal: bad")
	m := loaded(t, src)
	v := m.View().Content
	if strings.Contains(v, "not checked") {
		t.Errorf("a git error shows as not checked:\n%s", v)
	}
	if !strings.Contains(v, "git error") {
		t.Errorf("view lacks git error:\n%s", v)
	}
	if m.notChecked() != 0 {
		t.Errorf("notChecked %d", m.notChecked())
	}
	for _, r := range m.rows {
		if r.Label == "beta" && m.detail(r) != "Could not read: fatal: bad" {
			t.Errorf("detail %q", m.detail(r))
		}
	}
}

func TestNewFilesNotCountedRow(t *testing.T) {
	src := threeRepos()
	a := src.states[`C:\dev\alpha`]
	a.NewFilesNote = "a link leads out of the repo"
	a.LastFetch = fixedNow.Add(-5 * time.Minute)
	src.states[`C:\dev\alpha`] = a
	b := src.states[`C:\dev\beta`]
	b.NewFilesNote = "a link leads out of the repo"
	src.states[`C:\dev\beta`] = b
	m := loaded(t, src)
	v := m.View().Content
	for _, want := range []string{"4 files*", "clean*"} {
		if !strings.Contains(v, want) {
			t.Errorf("view lacks %q:\n%s", want, v)
		}
	}
	// gamma has no note and shows plain clean
	for _, r := range m.rows {
		switch r.Label {
		case "gamma":
			if r.ChangesText() != "clean" || strings.HasPrefix(m.detail(r), "* ") {
				t.Errorf("gamma: %q %q", r.ChangesText(), m.detail(r))
			}
		case "beta":
			if r.NeedsAttention() {
				t.Error("a note alone must not need attention")
			}
			if d := m.detail(r); d != "* New files were not counted: a link leads out of the repo  no fetch recorded" {
				t.Errorf("beta detail %q", d)
			}
		case "alpha":
			if d := m.detail(r); d != "* New files were not counted: a link leads out of the repo  fetched 5 minutes ago" {
				t.Errorf("alpha detail %q", d)
			}
		}
	}
	if m.notChecked() != 0 {
		t.Errorf("notChecked %d", m.notChecked())
	}
}

func TestHelpExplainsTheStar(t *testing.T) {
	m := loaded(t, threeRepos())
	text := strings.Join(m.helpLines(100), "\n")
	if !strings.Contains(text, "* new files were not counted, see the line under the list") {
		t.Errorf("help lacks the star line:\n%s", text)
	}
}
