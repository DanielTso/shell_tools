package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"golang.org/x/sys/windows/registry"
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
	case "tab":
		return tea.KeyPressMsg{Code: tea.KeyTab}
	case "backspace":
		return tea.KeyPressMsg{Code: tea.KeyBackspace}
	case "ctrl+c":
		return tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}
	}
	r := []rune(s)[0]
	return tea.KeyPressMsg{Code: r, Text: s}
}

func send(t *testing.T, m model, msg tea.Msg) (model, tea.Cmd) {
	t.Helper()
	nm, cmd := m.Update(msg)
	return nm.(model), cmd
}

// keys sends several key presses, one after another, dropping their commands.
func keys(t *testing.T, m model, ks ...string) model {
	t.Helper()
	for _, k := range ks {
		m, _ = send(t, m, press(k))
	}
	return m
}

// settle runs a command and feeds every message back into the model, going
// through batches. Messages for which hold returns true are kept back and
// returned instead.
func settle(t *testing.T, m model, cmd tea.Cmd, hold func(tea.Msg) bool) (model, []tea.Msg) {
	t.Helper()
	var held []tea.Msg
	queue := []tea.Cmd{cmd}
	for len(queue) > 0 {
		c := queue[0]
		queue = queue[1:]
		if c == nil {
			continue
		}
		msg := c()
		if b, ok := msg.(tea.BatchMsg); ok {
			queue = append(queue, b...)
			continue
		}
		if msg == nil {
			continue
		}
		if hold != nil && hold(msg) {
			held = append(held, msg)
			continue
		}
		var next tea.Cmd
		m, next = send(t, m, msg)
		queue = append(queue, next)
	}
	return m, held
}

// recStore is an in-memory PATH value that records every call.
type recStore struct {
	mu       sync.Mutex
	v        Value
	replaces []Value // every next that Replace was given
	reads    int
	err      error         // returned by Replace instead of writing
	block    chan struct{} // when set, Replace waits for it to be closed
	started  chan struct{} // closed when a Replace has begun
	once     sync.Once
}

func (s *recStore) Read() (Value, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads++
	return s.v, nil
}

func (s *recStore) Replace(old, next Value) error {
	if s.started != nil {
		s.once.Do(func() { close(s.started) })
	}
	if s.block != nil {
		<-s.block
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.replaces = append(s.replaces, next)
	if s.err != nil {
		return s.err
	}
	if !s.v.Same(old) {
		return ErrChanged
	}
	s.v = next
	return nil
}

func (s *recStore) set(v Value) { s.mu.Lock(); s.v = v; s.mu.Unlock() }

type tuiRig struct {
	src    *liveSource
	store  *recStore
	disk   *fakeDisk
	notify int
	saver  Saver
}

const (
	ffmpegOld = `C:\Users\dn\AppData\Local\Packages\ffmpeg-8.1.2-full_build\bin`
	ffmpegNew = `C:\Users\dn\AppData\Local\Packages\ffmpeg-9.1-full_build\bin`
)

// userText is the user PATH of the fixture: line 1 ok, 2 missing with no
// suggestion, 3 blank, 4 missing with a suggestion that is line 6, 5 kept, 6 ok.
var userText = strings.Join([]string{`C:\ok1`, `C:\JetBrains\PyCharm 2025.2.4\bin`, ``, ffmpegOld, `%USERPROFILE%\go\bin`, ffmpegNew}, ";")

func newTUIRig(t *testing.T, userText string) *tuiRig {
	t.Helper()
	t.Setenv("SHELLTOOLS_THEME", "dark")
	snap := snapshotOf(t, userText, `C:\Windows;C:\Windows\System32;C:\Tools\bin`)
	disk := newDisk(`C:\ok1`, `C:\Tools\bin`, `C:\Windows\System32`, `C:\JetBrains`, `C:\Users\dn`, ffmpegNew)
	store := &recStore{v: snap.User}
	r := &tuiRig{src: &liveSource{store: store, base: snap}, store: store, disk: disk}
	r.saver = Saver{Store: store, Backups: testBackups(t), Notify: func() error { r.notify++; return nil }}
	return r
}

func (r *tuiRig) model(t *testing.T) model {
	t.Helper()
	m := newModel(r.src, r.saver, NewChecker(r.disk, time.Second))
	m, _ = send(t, m, tea.WindowSizeMsg{Width: 100, Height: 24})
	m, _ = settle(t, m, m.loadCmd(), nil)
	return m
}

func tuiFixture(t *testing.T) (model, *tuiRig) {
	t.Helper()
	r := newTUIRig(t, userText)
	return r.model(t), r
}

func TestTUIShowsStatusesAndCounts(t *testing.T) {
	m, _ := tuiFixture(t)
	v := m.View().Content
	for _, want := range []string{"pathmedic", "user 6 (3 issues)", "machine 3 (ok)", "STATUS", "ENTRY",
		"missing", "empty", "(blank entry)", "kept", "ok", `C:\JetBrains\PyCharm 2025.2.4\bin`, "made by the first go install"} {
		if !strings.Contains(v, want) {
			t.Errorf("view lacks %q:\n%s", want, v)
		}
	}
	if !strings.Contains(v, ">1 ") {
		t.Errorf("selected row not marked:\n%s", v)
	}
	if !strings.Contains(v, "Tab machine") || !strings.Contains(v, "q quit") {
		t.Errorf("no key hints:\n%s", v)
	}
}

func TestTUIWidths(t *testing.T) {
	m, _ := tuiFixture(t)
	for _, size := range [][2]int{{40, 12}, {60, 14}, {80, 20}, {120, 30}, {20, 8}} {
		m, _ = send(t, m, tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		views := map[string]model{"list": m, "details": keys(t, m, "enter"), "help": keys(t, m, "?"),
			"machine": keys(t, m, "tab"), "filter": keys(t, m, "/", "m")}
		for name, mm := range views {
			lines := strings.Split(mm.View().Content, "\n")
			if len(lines) > size[1] {
				t.Errorf("%v %s: %d lines", size, name, len(lines))
			}
			for _, l := range lines {
				if w := lipgloss.Width(l); w > size[0] {
					t.Errorf("%v %s: line is %d wide: %q", size, name, w, l)
				}
			}
		}
	}
}

func TestTUIColumnsDropBeforeTextIsCut(t *testing.T) {
	m, _ := tuiFixture(t)
	header := func(w int) string {
		m2, _ := send(t, m, tea.WindowSizeMsg{Width: w, Height: 20})
		return strings.Split(m2.View().Content, "\n")[1]
	}
	if h := header(80); !strings.Contains(h, "#") || !strings.Contains(h, "STATUS") {
		t.Errorf("80: %q", h)
	}
	if h := header(40); strings.Contains(h, "#") || !strings.Contains(h, "STATUS") || !strings.Contains(h, "ENTRY") {
		t.Errorf("40: %q", h)
	}
}

func TestTUIRowsAppearBeforeChecksFinish(t *testing.T) {
	r := newTUIRig(t, userText)
	m := newModel(r.src, r.saver, NewChecker(r.disk, time.Second))
	m, _ = send(t, m, tea.WindowSizeMsg{Width: 100, Height: 24})
	m, cmd := send(t, m, mustMsg(t, m.loadCmd()))
	if cmd == nil {
		t.Fatal("no checks were started")
	}
	v := m.View().Content
	if strings.Count(v, "checking") < 6 || !strings.Contains(v, `C:\JetBrains\PyCharm 2025.2.4\bin`) || !strings.Contains(v, "user 6 (checking)") {
		t.Errorf("rows are not shown while checking:\n%s", v)
	}
	// Everything finishes except the PyCharm entry.
	m, held := settle(t, m, cmd, func(msg tea.Msg) bool {
		c, ok := msg.(checkedMsg)
		return ok && c.key.Raw == `C:\JetBrains\PyCharm 2025.2.4\bin`
	})
	if len(held) != 1 {
		t.Fatalf("held %d", len(held))
	}
	v = m.View().Content
	if !strings.Contains(v, "checking") || strings.Count(v, "checking") != 2 || !strings.Contains(v, "missing") {
		t.Errorf("one entry should still be checking:\n%s", v)
	}
	m, _ = send(t, m, held[0])
	if strings.Contains(m.View().Content, "checking") { // neither in a row nor in the header
		t.Errorf("still checking after the last result:\n%s", m.View().Content)
	}
}

func mustMsg(t *testing.T, c tea.Cmd) tea.Msg {
	t.Helper()
	if c == nil {
		t.Fatal("nil command")
	}
	return c()
}

func TestTUILateCheckIsIgnored(t *testing.T) {
	m, _ := tuiFixture(t)
	before := m.View().Content
	late := checkedMsg{seq: m.seq - 1, key: CheckKey{`C:\ok1`, true}, res: Check{Status: StatusMissing}}
	m, _ = send(t, m, late)
	if m.View().Content != before {
		t.Errorf("an old result changed the screen:\n%s", m.View().Content)
	}
	// A late load is dropped too.
	other := snapshotOf(t, `C:\other`, ``)
	m, _ = send(t, m, loadedMsg{seq: m.seq - 1, snap: other})
	if m.View().Content != before {
		t.Error("an old load changed the screen")
	}
}

func TestTUIMoveSkipsDetailLines(t *testing.T) {
	m, _ := tuiFixture(t)
	m = keys(t, m, "down", "down", "down") // line 4: the ffmpeg entry, which has a second line
	if m.sel[0] != 3 {
		t.Fatalf("selected %d", m.sel[0])
	}
	if v := m.View().Content; !strings.Contains(v, "already on user line 6") {
		t.Fatalf("no detail line:\n%s", v)
	}
	m = keys(t, m, "down")
	if m.sel[0] != 4 {
		t.Errorf("down from the entry with a second line went to %d", m.sel[0])
	}
	m = keys(t, m, "k")
	if m.sel[0] != 3 {
		t.Errorf("up went to %d", m.sel[0])
	}
	m = keys(t, m, "k", "k", "k", "k", "k")
	if m.sel[0] != 0 {
		t.Errorf("up past the top went to %d", m.sel[0])
	}
}

func TestTUIShortenKeepsTheEnd(t *testing.T) {
	long := `C:\Users\alice\AppData\Local\Microsoft\WinGet\Packages\Gyan.FFmpeg_Microsoft.Winget.Source_8wekyb3d8bbwe\ffmpeg-8.1.2-full_build\bin`
	for _, w := range []int{100, 70, 50, 40, 30, 20, 10, 5, 1} {
		got := shortenMiddle(long, w)
		if lipgloss.Width(got) > w {
			t.Errorf("width %d: %q is %d wide", w, got, lipgloss.Width(got))
		}
		if w >= len(`…\ffmpeg-8.1.2-full_build\bin`) && !strings.HasSuffix(got, `\ffmpeg-8.1.2-full_build\bin`) {
			t.Errorf("width %d lost the end: %q", w, got)
		}
		if w >= 10 && !strings.HasSuffix(got, "bin") {
			t.Errorf("width %d lost the end: %q", w, got)
		}
	}
	if got := shortenMiddle(`C:\short`, 40); got != `C:\short` {
		t.Errorf("short text changed: %q", got)
	}
	if got := shortenMiddle(long, 60); !strings.HasPrefix(got, `C:\`) || !strings.Contains(got, "…") {
		t.Errorf("no head or no ellipsis: %q", got)
	}
	// In the list, at a narrow width, the end of a long entry is on screen.
	r := newTUIRig(t, long)
	m := r.model(t)
	m, _ = send(t, m, tea.WindowSizeMsg{Width: 60, Height: 12})
	if v := m.View().Content; !strings.Contains(v, `ffmpeg-8.1.2-full_build\bin`) || !strings.Contains(v, "…") {
		t.Errorf("end is not shown:\n%s", v)
	}
}

func TestTUIDetailsShowFullText(t *testing.T) {
	long := `C:\` + strings.Repeat(`Some Long Folder Name\`, 9) + `bin`
	r := newTUIRig(t, long+`;C:\ok1`)
	m := r.model(t)
	m, _ = send(t, m, tea.WindowSizeMsg{Width: 40, Height: 40})
	m = keys(t, m, "enter")
	if !m.detail {
		t.Fatal("Enter did not open details")
	}
	v := m.View().Content
	flat := strings.NewReplacer("\n", "", " ", "").Replace(v)
	if !strings.Contains(flat, strings.ReplaceAll(long, " ", "")) {
		t.Errorf("the entry is cut:\n%s", v)
	}
	for _, want := range []string{"missing", "Entry", "Folder", "Status"} {
		if !strings.Contains(v, want) {
			t.Errorf("details lack %q:\n%s", want, v)
		}
	}
	for _, closer := range []string{"enter", "esc", "q"} {
		m2 := keys(t, m, closer)
		if m2.detail {
			t.Errorf("%s did not close details", closer)
		}
	}
}

func TestTUIDetailsOfAnEntryWithASuggestion(t *testing.T) {
	m, _ := tuiFixture(t)
	m = keys(t, m, "down", "down", "down", "enter")
	v := m.View().Content
	for _, want := range []string{ffmpegOld[:20], "Suggestion", "ffmpeg-9.1-full_build", "user line 6"} {
		if !strings.Contains(strings.ReplaceAll(v, "\n", ""), want) {
			t.Errorf("details lack %q:\n%s", want, v)
		}
	}
}

func TestTUISuggestionSaysItIsAlreadyListed(t *testing.T) {
	m, _ := tuiFixture(t)
	v := m.View().Content
	if !strings.Contains(v, "suggestion: ffmpeg-9.1-full_build, already on user line 6") {
		t.Errorf("view:\n%s", v)
	}
	// Without the other copy, the suggestion is shown without that remark.
	r := newTUIRig(t, strings.Join([]string{ffmpegOld}, ";"))
	m = r.model(t)
	if v := m.View().Content; !strings.Contains(v, "suggestion: ffmpeg-9.1-full_build") || strings.Contains(v, "already on") {
		t.Errorf("view:\n%s", v)
	}
}

func TestTUIFilter(t *testing.T) {
	m, _ := tuiFixture(t)
	m = keys(t, m, "/", "m", "i", "s", "s", "i", "n", "g")
	v := m.View().Content
	if strings.Count(v, "missing") < 2 || strings.Contains(v, "(blank entry)") || strings.Contains(v, `C:\ok1`) {
		t.Errorf("filter by status:\n%s", v)
	}
	m = keys(t, m, "enter")
	if m.filtering || m.filter != "missing" {
		t.Errorf("Enter should keep the filter: %v %q", m.filtering, m.filter)
	}
	m = keys(t, m, "esc")
	if m.filter != "" || !strings.Contains(m.View().Content, "(blank entry)") {
		t.Error("Esc did not clear the filter")
	}
	// By entry, ignoring case, and by note.
	m = keys(t, m, "/", "p", "y", "c", "h", "A", "R", "M")
	if v := m.View().Content; !strings.Contains(v, "PyCharm") || strings.Contains(v, "ffmpeg") {
		t.Errorf("filter by entry:\n%s", v)
	}
	m = keys(t, m, "esc", "/", "g", "o", " ", "i", "n", "s", "t", "a", "l", "l")
	if v := m.View().Content; !strings.Contains(v, `go\bin`) || strings.Contains(v, "PyCharm") {
		t.Errorf("filter by note:\n%s", v)
	}
	// q types q while filtering, and nothing matches.
	m = keys(t, m, "esc", "/", "q")
	if m.filter != "q" {
		t.Errorf("q was not typed: %q", m.filter)
	}
	if v := m.View().Content; !strings.Contains(v, "Nothing matches") {
		t.Errorf("no empty message:\n%s", v)
	}
}

func TestTUIMachineListIsReadOnly(t *testing.T) {
	m, _ := tuiFixture(t)
	m = keys(t, m, "down", "down")
	if m.sel[0] != 2 {
		t.Fatal("setup")
	}
	m = keys(t, m, "tab")
	v := m.View().Content
	for _, want := range []string{"machine", "read-only", `C:\Windows\System32`, "user 6 (3 issues)", "machine 3 (ok)"} {
		if !strings.Contains(v, want) {
			t.Errorf("machine view lacks %q:\n%s", want, v)
		}
	}
	if strings.Contains(v, "PyCharm") {
		t.Errorf("user entries on the machine tab:\n%s", v)
	}
	m = keys(t, m, "down")
	if m.sel[1] != 1 || m.sel[0] != 2 {
		t.Errorf("each list keeps its own selection: %v", m.sel)
	}
	m = keys(t, m, "tab")
	if m.tab != 0 || m.sel[0] != 2 || !strings.Contains(m.View().Content, "PyCharm") {
		t.Errorf("back on the user list: tab %d sel %v", m.tab, m.sel)
	}
}

func TestTUIEscapeCodesInAnEntry(t *testing.T) {
	evil := "C:\\a\x1b]0;pwned\x07\x1b[2J\x1b[31mred\u202ebidi"
	r := newTUIRig(t, evil+";C:\\ok1")
	m := r.model(t)
	for _, mm := range []model{m, keys(t, m, "enter"), keys(t, m, "?"), keys(t, m, "tab")} {
		v := mm.View().Content
		for _, bad := range []string{"\x1b]", "\x07", "[2J", "\u202e"} {
			if strings.Contains(v, bad) {
				t.Errorf("%q leaked:\n%q", bad, v)
			}
		}
	}
	// Entries with a control character are still told apart in JSON, not here.
	if !strings.Contains(m.View().Content, "red") {
		t.Errorf("the text around the codes is gone")
	}
}

func TestTUIFailedLoadKeepsRowsAndShowsError(t *testing.T) {
	m, r := tuiFixture(t)
	r.src.err = errTest("the registry is busy")
	m, cmd := send(t, m, press("r"))
	if cmd == nil || !m.loading {
		t.Fatal("r did not start a load")
	}
	m, _ = settle(t, m, cmd, nil)
	v := m.View().Content
	if !strings.Contains(v, "the registry is busy") || !strings.Contains(v, "PyCharm") {
		t.Errorf("view:\n%s", v)
	}
}

type errTest string

func (e errTest) Error() string { return string(e) }

func TestTUIReloadDoesNotStartTwoLoads(t *testing.T) {
	m, _ := tuiFixture(t)
	m, c1 := send(t, m, press("r"))
	seq := m.seq
	_, c2 := send(t, m, press("r"))
	if c1 == nil || c2 != nil || m.seq != seq {
		t.Errorf("first %v second %v", c1 != nil, c2 != nil)
	}
}

func TestTUIValueWithAProblemIsShownAndExplained(t *testing.T) {
	r := newTUIRig(t, userText)
	r.store.set(ParseValue(registry.BINARY, []byte{1, 2, 3}))
	m := r.model(t)
	v := m.View().Content
	if !strings.Contains(v, "not text") || !strings.Contains(keys(t, m, "tab").View().Content, "C:\\Windows") {
		t.Errorf("view:\n%s", v)
	}
	if !strings.Contains(m.View().Content, "user") {
		t.Error("no user count")
	}
}

func TestTUIQuitsWithQAndCtrlC(t *testing.T) {
	m, _ := tuiFixture(t)
	for _, k := range []string{"q", "ctrl+c"} {
		_, cmd := send(t, m, press(k))
		if cmd == nil {
			t.Errorf("%s did not quit", k)
			continue
		}
		if _, ok := cmd().(tea.QuitMsg); !ok {
			t.Errorf("%s did not quit", k)
		}
	}
}

func TestTUIHelpListsKeys(t *testing.T) {
	m, _ := tuiFixture(t)
	v := keys(t, m, "?").View().Content
	for _, want := range []string{"Tab", "Enter", "filter", "reload", "quit"} {
		if !strings.Contains(v, want) {
			t.Errorf("help lacks %q:\n%s", want, v)
		}
	}
}

// liveSource reads the user value from the recording store, so that a reload
// after a save sees what was saved. The machine value and environment are fixed.
type liveSource struct {
	store *recStore
	base  Snapshot
	err   error
	loads int
}

func (l *liveSource) Load() (Snapshot, error) {
	l.loads++
	if l.err != nil {
		return Snapshot{}, l.err
	}
	snap := l.base
	snap.User, _ = l.store.Read()
	return snap, nil
}

// ---- task 9: editing and saving ----

// editText has an entry with a suggestion that is not listed (line 1), one
// that is missing with none (line 3), a blank one, and a kept one.
var editText = strings.Join([]string{ffmpegOld, `C:\ok1`, `C:\JetBrains\PyCharm 2025.2.4\bin`, ``, `%USERPROFILE%\go\bin`}, ";")

func ctrlC() tea.KeyPressMsg { return press("ctrl+c") }

func quits(c tea.Cmd) bool {
	if c == nil {
		return false
	}
	_, ok := c().(tea.QuitMsg)
	return ok
}

func unsaved(m model) int { return len(Diff(m.loaded, m.user)) }

func TestTUIEditsWriteNothing(t *testing.T) {
	r := newTUIRig(t, editText)
	m := r.model(t)
	dir := r.saver.Backups.Dir
	before := r.store.reads
	for _, k := range []string{"f", "down", "J", "K", "d", "u", "u", "u", "K", "J"} {
		var cmd tea.Cmd
		m, cmd = send(t, m, press(k))
		m, _ = settle(t, m, cmd, nil)
	}
	if len(r.store.replaces) != 0 || r.store.reads != before || r.notify != 0 {
		t.Errorf("the store was used: %d replaces, %d reads", len(r.store.replaces), r.store.reads-before)
	}
	if _, err := os.Stat(dir); err == nil {
		t.Error("a backup folder was made")
	}
}

func TestTUIEditKeys(t *testing.T) {
	r := newTUIRig(t, editText)
	m := r.model(t)
	// f: use the suggestion, which is not listed yet.
	m, cmd := send(t, m, press("f"))
	if want := ffmpegNew + `;C:\ok1;C:\JetBrains\PyCharm 2025.2.4\bin;;%USERPROFILE%\go\bin`; m.user.Text() != want {
		t.Fatalf("after f: %q", m.user.Text())
	}
	if !strings.Contains(m.View().Content, "1 unsaved") {
		t.Errorf("no unsaved count:\n%s", m.View().Content)
	}
	// The new entry is checked, and shows as checking until it is.
	if v := m.View().Content; !strings.Contains(v, "checking") {
		t.Errorf("new entry is not shown as checking:\n%s", v)
	}
	m, _ = settle(t, m, cmd, nil)
	if strings.Contains(m.View().Content, "checking") {
		t.Errorf("still checking:\n%s", m.View().Content)
	}
	// J moves the entry down and the selection follows; K moves it back.
	m = keys(t, m, "J")
	if m.user.Items[1].Raw != ffmpegNew || m.sel[0] != 1 || m.user.Items[0].Raw != `C:\ok1` {
		t.Errorf("after J: sel %d %q", m.sel[0], m.user.Text())
	}
	if rows := m.userRows; rows[1].Line != 2 || rows[1].Entry != ffmpegNew {
		t.Errorf("lines are not renumbered: %+v", rows[1])
	}
	m = keys(t, m, "K")
	if m.user.Items[0].Raw != ffmpegNew || m.sel[0] != 0 {
		t.Errorf("after K: sel %d %q", m.sel[0], m.user.Text())
	}
	m = keys(t, m, "K") // at the top: nothing changes
	if m.sel[0] != 0 || m.user.Items[0].Raw != ffmpegNew {
		t.Errorf("K at the top: %d", m.sel[0])
	}
	// d removes the selected entry, and the selection stays on the same line.
	m = keys(t, m, "down", "down", "d")
	if want := ffmpegNew + `;C:\ok1;;%USERPROFILE%\go\bin`; m.user.Text() != want || m.sel[0] != 2 {
		t.Errorf("after d: sel %d %q", m.sel[0], m.user.Text())
	}
	if got := unsaved(m); got != 2 {
		t.Errorf("unsaved %d", got)
	}
}

func TestTUISuggestionAlreadyListedIsNotApplied(t *testing.T) {
	m, _ := tuiFixture(t)
	m = keys(t, m, "down", "down", "down") // line 4: its suggestion is line 6
	want := m.user.Text()
	m = keys(t, m, "f")
	if m.user.Text() != want || len(m.undo) != 0 {
		t.Error("the suggestion was applied")
	}
	if !strings.Contains(m.View().Content, "User line 6 already has this folder. Press d to remove this one.") {
		t.Errorf("view:\n%s", m.View().Content)
	}
	m = keys(t, m, "up", "up") // line 2: no suggestion
	m = keys(t, m, "f")
	if m.user.Text() != want || !strings.Contains(m.View().Content, "No suggestion for this entry.") {
		t.Errorf("view:\n%s", m.View().Content)
	}
}

func TestTUIUndoStepsBack(t *testing.T) {
	r := newTUIRig(t, editText)
	m := r.model(t)
	type state struct {
		text string
		sel  int
	}
	snapshot := func() state { return state{m.user.Text(), m.sel[0]} }
	states := []state{snapshot()}
	for _, step := range [][]string{{"f"}, {"down", "down", "d"}, {"J"}, {"K"}} {
		m = keys(t, m, step...)
		states = append(states, snapshot())
	}
	if len(m.undo) != 4 {
		t.Fatalf("%d undo steps", len(m.undo))
	}
	// Selection moves between edits are not undone, only the edits are: each u
	// returns to the text and the selection from before that edit.
	wantSel := []int{0, 2, 2, 3}
	for i := 3; i >= 0; i-- {
		m = keys(t, m, "u")
		if m.user.Text() != states[i].text || m.sel[0] != wantSel[i] {
			t.Errorf("after undo %d: sel %d %q, want sel %d %q", 4-i, m.sel[0], m.user.Text(), wantSel[i], states[i].text)
		}
	}
	if m.user.Text() != editText || unsaved(m) != 0 {
		t.Errorf("not back to the start: %q", m.user.Text())
	}
	m = keys(t, m, "u") // nothing left
	if !strings.Contains(m.View().Content, "Nothing to undo.") {
		t.Errorf("view:\n%s", m.View().Content)
	}
}

func TestTUIMoveAwayAndBackIsNotAChange(t *testing.T) {
	m, _ := tuiFixture(t)
	m = keys(t, m, "J", "K")
	if unsaved(m) != 0 || strings.Contains(m.View().Content, "unsaved") {
		t.Errorf("moving away and back counted as a change:\n%s", m.View().Content)
	}
	if m = keys(t, m, "s"); m.review != nil || !strings.Contains(m.View().Content, "Nothing to save.") {
		t.Errorf("review opened without changes:\n%s", m.View().Content)
	}
}

func TestTUIReorderRefusedWhileFiltered(t *testing.T) {
	m, _ := tuiFixture(t)
	m = keys(t, m, "/", "o", "k", "enter")
	want := m.user.Text()
	m = keys(t, m, "J")
	if m.user.Text() != want || !strings.Contains(m.View().Content, "Clear the filter first.") {
		t.Errorf("view:\n%s", m.View().Content)
	}
	m = keys(t, m, "K")
	if m.user.Text() != want {
		t.Error("K reordered under a filter")
	}
}

func TestTUIMachineListIsRefusedEdits(t *testing.T) {
	m, _ := tuiFixture(t)
	m = keys(t, m, "tab")
	want := m.user.Text()
	for _, k := range []string{"d", "f", "J", "K", "s", "u"} {
		m = keys(t, m, k)
		if !strings.Contains(m.View().Content, "The machine PATH is read-only here.") {
			t.Errorf("%s: view:\n%s", k, m.View().Content)
		}
		if m.user.Text() != want || m.review != nil || len(m.undo) != 0 {
			t.Errorf("%s changed something", k)
		}
	}
}

func TestTUIProblemValueCannotBeEdited(t *testing.T) {
	r := newTUIRig(t, editText)
	r.store.set(ParseValue(registry.BINARY, []byte{1, 2, 3}))
	m := r.model(t)
	for _, k := range []string{"d", "f", "J", "K", "s", "u"} {
		m = keys(t, m, k)
		if v := m.View().Content; !strings.Contains(v, "cannot be edited") || !strings.Contains(v, "not text") {
			t.Errorf("%s: view:\n%s", k, v)
		}
		if m.review != nil || len(m.undo) != 0 {
			t.Errorf("%s changed something", k)
		}
	}
	// A value with text after a NUL, which a save would lose.
	r = newTUIRig(t, editText)
	r.store.set(ParseValue(registry.EXPAND_SZ, append(u16s(`C:\a`, 1), u16s(`C:\b`, 1)...)))
	m = keys(t, r.model(t), "d")
	if !strings.Contains(m.View().Content, "after a NUL") {
		t.Errorf("view:\n%s", m.View().Content)
	}
}

func TestTUIEditsDuringALoadAreRefused(t *testing.T) {
	m, _ := tuiFixture(t)
	m, _ = send(t, m, press("r"))
	if !m.loading {
		t.Fatal("not loading")
	}
	m = keys(t, m, "d")
	if len(m.undo) != 0 || !strings.Contains(m.View().Content, "Still reading") {
		t.Errorf("view:\n%s", m.View().Content)
	}
}

// openReview makes d edits and opens the review, at the given size.
func openReview(t *testing.T, r *tuiRig, w, h int, edits ...string) model {
	t.Helper()
	m := r.model(t)
	m, _ = send(t, m, tea.WindowSizeMsg{Width: w, Height: h})
	m = keys(t, m, edits...)
	m = keys(t, m, "s")
	if m.review == nil {
		t.Fatalf("the review did not open:\n%s", m.View().Content)
	}
	return m
}

func TestTUISaveNeedsY(t *testing.T) {
	r := newTUIRig(t, editText)
	m := openReview(t, r, 100, 24, "d", "d")
	v := m.View().Content
	for _, want := range []string{"Save 2 changes to the user PATH?", "- line 1", ffmpegOld, "- line 2", `C:\ok1`,
		"A backup is made first. Terminals already open keep the old PATH.", "y = yes"} {
		if !strings.Contains(v, want) {
			t.Errorf("review lacks %q:\n%s", want, v)
		}
	}
	// Enter is not a yes.
	m, cmd := send(t, m, press("enter"))
	if m.review != nil || cmd != nil || m.saving || len(r.store.replaces) != 0 {
		t.Fatal("Enter saved or kept the review open")
	}
	if !strings.Contains(m.View().Content, "Nothing was saved.") || unsaved(m) != 2 {
		t.Errorf("edits or message lost:\n%s", m.View().Content)
	}
	// s, then y, saves exactly the text in the review.
	m = keys(t, m, "s")
	shown := m.review.next.Text
	m, cmd = send(t, m, press("y"))
	if !m.saving || cmd == nil {
		t.Fatal("y did not start the save")
	}
	m, _ = settle(t, m, cmd, nil)
	if len(r.store.replaces) != 1 || r.store.replaces[0].Text != shown || shown != m.loaded.Text() {
		t.Errorf("saved %v, review showed %q, loaded %q", r.store.replaces, shown, m.loaded.Text())
	}
	if r.store.replaces[0].Type != registry.EXPAND_SZ {
		t.Errorf("type %d", r.store.replaces[0].Type)
	}
	if v := m.View().Content; !strings.Contains(v, "Saved. Open a new terminal to use it. To undo: pathmedic restore ") || strings.Contains(v, "unsaved") {
		t.Errorf("after the save:\n%s", v)
	}
	if r.notify != 1 || m.saving {
		t.Errorf("notify %d saving %v", r.notify, m.saving)
	}
	if list, _ := r.saver.Backups.List(); len(list) != 1 || list[0].Text != editText {
		t.Errorf("backups %+v", list)
	}
	if m.lastSave == "" || len(m.undo) != 0 {
		t.Errorf("last save %q, undo %d", m.lastSave, len(m.undo))
	}
}

func TestTUIReviewMustBeScrolledToTheEnd(t *testing.T) {
	var parts []string
	for i := 1; i <= 40; i++ {
		parts = append(parts, `C:\gone\p`+strings.Repeat("x", i%5)+string(rune('a'+i%26)))
	}
	r := newTUIRig(t, strings.Join(parts, ";"))
	edits := strings.Split(strings.Repeat("d,", 30), ",")[:30]
	m := openReview(t, r, 80, 14, edits...)
	v := m.View().Content
	if !strings.Contains(v, "lines 1-") || !strings.Contains(v, " of ") {
		t.Fatalf("no scroll indicator:\n%s", v)
	}
	if lines := strings.Split(v, "\n"); len(lines) > 14 {
		t.Errorf("%d lines", len(lines))
	}
	m, cmd := send(t, m, press("y"))
	if cmd != nil || m.saving || m.review == nil || !strings.Contains(m.View().Content, "Scroll to the end first.") {
		t.Fatalf("y worked before the end was seen:\n%s", m.View().Content)
	}
	for i := 0; i < 100 && !strings.Contains(m.View().Content, "A backup is made first"); i++ {
		m = keys(t, m, "down")
	}
	if !strings.Contains(m.View().Content, "A backup is made first") {
		t.Fatalf("could not reach the end:\n%s", m.View().Content)
	}
	m = keys(t, m, "up", "up", "up") // scrolling back does not undo having seen it
	m, cmd = send(t, m, press("y"))
	if cmd == nil || !m.saving {
		t.Fatalf("y did not save after the end was seen:\n%s", m.View().Content)
	}
	m, _ = settle(t, m, cmd, nil)
	if len(r.store.replaces) != 1 {
		t.Errorf("%d writes", len(r.store.replaces))
	}
}

func TestTUIReviewWrapsLongEntries(t *testing.T) {
	long := `C:\` + strings.Repeat(`Some Long Folder Name\`, 12) + `bin`
	r := newTUIRig(t, long+`;C:\ok1`)
	m := openReview(t, r, 40, 40, "d")
	v := m.View().Content
	if flat := strings.NewReplacer("\n", "", " ", "").Replace(v); !strings.Contains(flat, strings.ReplaceAll(long, " ", "")) {
		t.Errorf("the entry is cut in the review:\n%s", v)
	}
	for _, l := range strings.Split(v, "\n") {
		if w := lipgloss.Width(l); w > 40 {
			t.Errorf("line is %d wide: %q", w, l)
		}
	}
	if strings.Contains(v, "Scroll") || strings.Contains(v, "lines 1-") {
		t.Errorf("a review that fits should not scroll:\n%s", v)
	}
	m, cmd := send(t, m, press("y"))
	if cmd == nil {
		t.Error("y did nothing though the whole review is on screen")
	}
}

func TestTUIConflictReloadsAndDropsEdits(t *testing.T) {
	r := newTUIRig(t, editText)
	m := openReview(t, r, 100, 24, "d", "d")
	other := mustText(t, registry.EXPAND_SZ, `C:\written\by\another\program`)
	r.store.set(other) // while the question is open
	m, cmd := send(t, m, press("y"))
	m, _ = settle(t, m, cmd, nil)
	v := plain(m.View().Content)
	if !strings.Contains(v, "PATH was changed by another program. Nothing was saved.") || !strings.Contains(v, "2 unsaved changes were dropped.") {
		t.Errorf("message:\n%s", v)
	}
	if r.store.v.Text != other.Text {
		t.Errorf("the other program's value was overwritten: %q", r.store.v.Text)
	}
	if m.user.Text() != other.Text || unsaved(m) != 0 || len(m.undo) != 0 {
		t.Errorf("not reloaded: %q", m.user.Text())
	}
	if r.notify != 0 {
		t.Error("notified after a conflict")
	}
}

func TestTUIBackupFailureKeepsEdits(t *testing.T) {
	r := newTUIRig(t, editText)
	file := filepath.Join(t.TempDir(), "afile")
	os.WriteFile(file, []byte("x"), 0o644)
	r.saver.Backups = Backups{Dir: file}
	m := openReview(t, r, 100, 24, "d")
	m, cmd := send(t, m, press("y"))
	m, _ = settle(t, m, cmd, nil)
	v := plain(m.View().Content)
	if !strings.Contains(v, "Could not make a backup, so nothing was saved:") || unsaved(m) != 1 || len(m.undo) != 1 {
		t.Errorf("view:\n%s", v)
	}
	if len(r.store.replaces) != 0 || m.saving {
		t.Error("the store was written, or the save did not end")
	}
}

func TestTUIWriteErrorKeepsEdits(t *testing.T) {
	r := newTUIRig(t, editText)
	r.store.err = fmt.Errorf("%w: %v", ErrNotWritten, errors.New("Access is denied."))
	m := openReview(t, r, 100, 24, "d")
	m, cmd := send(t, m, press("y"))
	m, _ = settle(t, m, cmd, nil)
	if v := plain(m.View().Content); !strings.Contains(v, "Windows refused the change: Access is denied. Nothing was saved.") || unsaved(m) != 1 {
		t.Errorf("view:\n%s", v)
	}
}

func TestTUIReadBackFailureShowsRestore(t *testing.T) {
	r := newTUIRig(t, editText)
	r.store.err = ErrReadBack
	m := openReview(t, r, 100, 24, "d")
	m, cmd := send(t, m, press("y"))
	if !m.saving {
		t.Fatal("not saving")
	}
	m, cmd = send(t, m, mustMsg(t, cmd))
	if !m.loading || cmd == nil {
		t.Error("the screen did not reload after a read-back failure")
	}
	m, _ = settle(t, m, cmd, nil)
	list, _ := r.saver.Backups.List()
	if len(list) != 1 {
		t.Fatalf("backups %v", list)
	}
	if v := plain(m.View().Content); !strings.Contains(v, "PATH does not match what was written. Put the earlier one back with: pathmedic restore "+list[0].ID) {
		t.Errorf("view:\n%s", v)
	}
	if unsaved(m) != 0 {
		t.Error("edits kept after a reload")
	}
}

func TestTUINotifyFailureSaysSaved(t *testing.T) {
	r := newTUIRig(t, editText)
	r.saver.Notify = func() error { return errors.New("no answer") }
	m := openReview(t, r, 100, 24, "d")
	m, cmd := send(t, m, press("y"))
	m, _ = settle(t, m, cmd, nil)
	v := plain(m.View().Content)
	if !strings.Contains(v, "Saved, but Windows did not confirm the update. If a new terminal has the old PATH, sign out and in.") {
		t.Errorf("view:\n%s", v)
	}
	if unsaved(m) != 0 || len(r.store.replaces) != 1 || !strings.HasPrefix(m.lastSave, "Saved") {
		t.Errorf("the write was not treated as done: %d unsaved, last save %q", unsaved(m), m.lastSave)
	}
}

func TestTUIQuitAsksOnlyWithUnsavedChanges(t *testing.T) {
	m, _ := tuiFixture(t)
	for _, k := range []string{"q", "ctrl+c"} {
		if _, c := send(t, m, press(k)); !quits(c) {
			t.Errorf("%s without changes did not quit", k)
		}
	}
	m = keys(t, m, "d", "d", "d")
	for _, k := range []string{"q", "ctrl+c"} {
		m2, c := send(t, m, press(k))
		if quits(c) || m2.ask == nil || !strings.Contains(m2.View().Content, "Quit without saving 3 changes?") {
			t.Fatalf("%s with changes:\n%s", k, m2.View().Content)
		}
		// Enter, n and Esc are No.
		for _, no := range []string{"enter", "n", "esc"} {
			m3, c := send(t, m2, press(no))
			if quits(c) || m3.ask != nil || unsaved(m3) != 3 {
				t.Errorf("%s then %s quit or lost the edits", k, no)
			}
		}
		if _, c := send(t, m2, press("y")); !quits(c) {
			t.Errorf("%s then y did not quit", k)
		}
	}
	m1 := keys(t, m, "u", "u")
	if _, c := send(t, m1, press("q")); quits(c) || !strings.Contains(keys(t, m1, "q").View().Content, "Quit without saving 1 change?") {
		t.Error("one change should read 1 change")
	}
	m0 := keys(t, m1, "u")
	if _, c := send(t, m0, press("q")); !quits(c) {
		t.Error("q after undoing everything should not ask")
	}
}

func TestTUIReloadAsksWithUnsavedChanges(t *testing.T) {
	m, r := tuiFixture(t)
	if _, c := send(t, m, press("r")); c == nil {
		t.Error("r without changes did not reload")
	}
	m = keys(t, m, "d", "d", "d")
	loads := r.src.loads
	m2, c := send(t, m, press("r"))
	if c != nil || m2.ask == nil || !strings.Contains(m2.View().Content, "Reload and drop 3 changes?") {
		t.Fatalf("view:\n%s", m2.View().Content)
	}
	m3, c := send(t, m2, press("n"))
	if c != nil || m3.ask != nil || unsaved(m3) != 3 || r.src.loads != loads {
		t.Error("No reloaded or lost edits")
	}
	m4, c := send(t, m2, press("y"))
	if c == nil || !m4.loading {
		t.Fatal("y did not reload")
	}
	m4, _ = settle(t, m4, c, nil)
	if unsaved(m4) != 0 || len(m4.undo) != 0 || m4.user.Text() != userText {
		t.Errorf("edits not dropped: %q", m4.user.Text())
	}
}

// blockedSave opens a review, presses y, and starts the save in the background
// where it waits for release.
func blockedSave(t *testing.T) (m model, r *tuiRig, release func(), done <-chan tea.Msg) {
	t.Helper()
	r = newTUIRig(t, editText)
	r.store.block, r.store.started = make(chan struct{}), make(chan struct{})
	m = openReview(t, r, 100, 24, "d")
	m, cmd := send(t, m, press("y"))
	if !m.saving || cmd == nil {
		t.Fatal("the save did not start")
	}
	ch := make(chan tea.Msg, 1)
	go func() { ch <- cmd() }()
	select {
	case <-r.store.started:
	case <-time.After(5 * time.Second):
		t.Fatal("Replace was not reached")
	}
	var once sync.Once
	release = func() { once.Do(func() { close(r.store.block) }) }
	t.Cleanup(release)
	return m, r, release, ch
}

func TestTUIQuitWaitsForSave(t *testing.T) {
	m, r, release, done := blockedSave(t)
	for _, k := range []string{"d", "f", "s", "y", "r", "u", "J", "enter", "tab", "/"} {
		var c tea.Cmd
		m, c = send(t, m, press(k))
		if c != nil || m.review != nil || m.filtering || m.ask != nil || len(m.undo) != 1 {
			t.Errorf("%s did something during a save", k)
		}
	}
	m, c := send(t, m, press("q"))
	if quits(c) || !strings.Contains(m.View().Content, "Finishing the save first. Press Ctrl+C twice to quit anyway.") {
		t.Fatalf("q during a save:\n%s", m.View().Content)
	}
	m, c = send(t, m, ctrlC())
	if quits(c) || !strings.Contains(m.View().Content, "Press Ctrl+C again to quit anyway.") {
		t.Fatalf("first Ctrl+C:\n%s", m.View().Content)
	}
	// The save finishes: keys work again, and Ctrl+C count starts over.
	release()
	msg := <-done
	m, cmd := send(t, m, msg)
	if m.saving || r.store.v.Text == "" {
		t.Fatal("the save did not end")
	}
	m, _ = settle(t, m, cmd, nil)
	if _, c := send(t, m, press("q")); !quits(c) {
		t.Error("q did not quit after the save, with nothing unsaved")
	}
}

// startBlockedProgram runs a real tea.Program with a save that blocks.
func startBlockedProgram(t *testing.T) (*tea.Program, <-chan runResult, *tuiRig) {
	t.Helper()
	r := newTUIRig(t, editText)
	r.store.block, r.store.started = make(chan struct{}), make(chan struct{})
	m := r.model(t)
	pr, pw := io.Pipe()
	p := tea.NewProgram(m, tea.WithInput(pr), tea.WithOutput(io.Discard), tea.WithoutSignalHandler())
	ch := make(chan runResult, 1)
	returned := make(chan struct{})
	go func() {
		fm, err := p.Run()
		ch <- runResult{fm, err}
		close(returned)
	}()
	t.Cleanup(func() {
		close(r.store.block) // release the blocked save
		pw.Close()
		select {
		case <-returned:
		case <-time.After(5 * time.Second):
			t.Error("the program did not return")
		}
	})
	p.Send(press("d"))
	p.Send(press("s"))
	p.Send(press("y"))
	select {
	case <-r.store.started:
	case <-time.After(5 * time.Second):
		t.Fatal("the save did not start")
	}
	return p, ch, r
}

type runResult struct {
	m   tea.Model
	err error
}

func waitRun(t *testing.T, ch <-chan runResult) runResult {
	t.Helper()
	select {
	case r := <-ch:
		return r
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return while the save was blocked")
	}
	return runResult{}
}

const unfinished = "The save had not finished, so PATH may or may not have changed. Check it with pathmedic, and see pathmedic backups to undo."

func TestTUISecondCtrlCQuitsAHungSave(t *testing.T) {
	p, ch, _ := startBlockedProgram(t)
	p.Send(ctrlC())
	p.Send(ctrlC())
	res := waitRun(t, ch)
	var out, errb strings.Builder
	if code := finishTUI(app{out: &out, err: &errb}, res.m, res.err); code != 1 {
		t.Errorf("exit %d", code)
	}
	if e := errb.String(); strings.Count(e, "\n") != 1 || !strings.Contains(e, unfinished) {
		t.Errorf("stderr %q", e)
	}
	if out.Len() != 0 {
		t.Errorf("stdout %q", out.String())
	}
}

func TestTUIInterruptDuringASaveIsReported(t *testing.T) {
	// Ctrl+Break is not a key: Bubble Tea ends the program without Update.
	p, ch, _ := startBlockedProgram(t)
	p.Send(tea.InterruptMsg{})
	res := waitRun(t, ch)
	var out, errb strings.Builder
	if code := finishTUI(app{out: &out, err: &errb}, res.m, res.err); code != 1 {
		t.Errorf("exit %d (Run returned %v)", code, res.err)
	}
	if e := errb.String(); strings.Count(e, "\n") != 1 || !strings.Contains(e, unfinished) {
		t.Errorf("stderr %q", e)
	}
}

func TestFinishTUI(t *testing.T) {
	// No save, nothing said.
	var out, errb strings.Builder
	a := app{out: &out, err: &errb}
	for _, err := range []error{nil, tea.ErrProgramKilled, fmt.Errorf("%w: %w", tea.ErrProgramKilled, tea.ErrInterrupted)} {
		if code := finishTUI(a, model{}, err); code != 0 || out.Len()+errb.Len() != 0 {
			t.Errorf("err %v: exit %d out %q err %q", err, code, out.String(), errb.String())
		}
	}
	if code := finishTUI(a, nil, nil); code != 0 {
		t.Errorf("no model: %d", code)
	}
	if code := finishTUI(a, model{}, errors.New("no terminal")); code != 1 || !strings.Contains(errb.String(), "no terminal") {
		t.Errorf("real error: %d %q", code, errb.String())
	}
	// A save that finished earlier: its message is printed so the undo command is not lost.
	out.Reset()
	errb.Reset()
	m := model{lastSave: "Saved. Open a new terminal to use it. To undo: pathmedic restore 20261217-143205"}
	if code := finishTUI(a, m, nil); code != 0 || !strings.Contains(out.String(), "pathmedic restore 20261217-143205") || errb.Len() != 0 {
		t.Errorf("after a save: %d out %q err %q", code, out.String(), errb.String())
	}
	// A save that failed, last: its message goes to stderr and the code is 1.
	out.Reset()
	m = model{lastSave: "PATH was changed by another program. Nothing was saved.", lastSaveErr: ErrChanged}
	if code := finishTUI(a, m, nil); code != 1 || !strings.Contains(errb.String(), "changed by another program") || out.Len() != 0 {
		t.Errorf("after a failed save: %d out %q err %q", code, out.String(), errb.String())
	}
	// Saved, but Windows was not told: said on stderr, still exit 0.
	out.Reset()
	errb.Reset()
	m = model{lastSave: "Saved, but Windows did not confirm the update.", lastSaveWarn: true}
	if code := finishTUI(a, m, nil); code != 0 || !strings.Contains(errb.String(), "did not confirm") || out.Len() != 0 {
		t.Errorf("notify failure: %d out %q err %q", code, out.String(), errb.String())
	}
	// A save still running whose result is known anyway.
	out.Reset()
	errb.Reset()
	rec := &saveRecord{}
	rec.set(saveDoneMsg{res: SaveResult{BackupID: "20261217-143205"}})
	m = model{saving: true, record: rec}
	if code := finishTUI(a, m, nil); code != 0 || !strings.Contains(out.String(), "Saved.") || strings.Contains(errb.String(), "had not finished") {
		t.Errorf("known result: %d out %q err %q", code, out.String(), errb.String())
	}
	out.Reset()
	errb.Reset()
	rec = &saveRecord{}
	rec.set(saveDoneMsg{err: ErrChanged})
	if code := finishTUI(a, model{saving: true, record: rec}, nil); code != 1 || !strings.Contains(errb.String(), "changed by another program") {
		t.Errorf("known failure: %d err %q", code, errb.String())
	}
	// An error from Run, and a save running.
	out.Reset()
	errb.Reset()
	if code := finishTUI(a, model{saving: true, record: &saveRecord{}}, errors.New("write failed")); code != 1 ||
		!strings.Contains(errb.String(), "write failed") || !strings.Contains(errb.String(), unfinished) {
		t.Errorf("error and save: %d %q", code, errb.String())
	}
}

func TestTUICapsLockDoesNotReorder(t *testing.T) {
	m, _ := tuiFixture(t)
	want := m.user.Text()
	capsJ := tea.KeyPressMsg{Code: 'j', Text: "J", Mod: tea.ModCapsLock}
	capsK := tea.KeyPressMsg{Code: 'k', Text: "K", Mod: tea.ModCapsLock}
	m, _ = send(t, m, capsJ)
	if m.sel[0] != 1 || m.user.Text() != want {
		t.Errorf("j with Caps Lock: sel %d, list changed %v", m.sel[0], m.user.Text() != want)
	}
	m, _ = send(t, m, capsK)
	if m.sel[0] != 0 || m.user.Text() != want {
		t.Errorf("k with Caps Lock: sel %d", m.sel[0])
	}
	// d, f, s and u work with Caps Lock too.
	m, _ = send(t, m, tea.KeyPressMsg{Code: 'd', Text: "D", Mod: tea.ModCapsLock})
	if unsaved(m) != 1 {
		t.Error("d with Caps Lock did not remove")
	}
	// A real Shift+J does reorder.
	m, _ = send(t, m, tea.KeyPressMsg{Code: 'j', ShiftedCode: 'J', Text: "J", Mod: tea.ModShift})
	if m.sel[0] != 1 {
		t.Errorf("Shift+J did not move the entry: sel %d", m.sel[0])
	}
}

func TestTUIHintsShowTheEditKeys(t *testing.T) {
	m, _ := tuiFixture(t)
	v := m.View().Content
	for _, want := range []string{"d remove", "f use suggestion", "J/K reorder", "s save", "u undo", "Tab machine"} {
		if !strings.Contains(v, want) {
			t.Errorf("hints lack %q:\n%s", want, v)
		}
	}
	m, _ = send(t, m, tea.WindowSizeMsg{Width: 130, Height: 24})
	if !strings.Contains(m.View().Content, "q quit") {
		t.Error("q quit is not shown at 130 columns")
	}
}

var ansi = regexp.MustCompile(`\x1b\[[0-9;]*m`)

// plain is a view as one line of text: no colours, and line breaks as spaces,
// so that a message wrapped over several lines can be looked for whole.
func plain(v string) string { return strings.Join(strings.Fields(ansi.ReplaceAllString(v, "")), " ") }

// ---- review findings ----

func TestTUISavedStateSurvivesAFailedReload(t *testing.T) {
	r := newTUIRig(t, editText)
	m := openReview(t, r, 100, 24, "d")
	m, cmd := send(t, m, press("y"))
	r.src.err = errors.New("registry busy")
	m, _ = settle(t, m, cmd, nil)
	if len(r.store.replaces) != 1 {
		t.Fatal("the save did not happen")
	}
	// The screen shows what was saved, not the old PATH with an unsaved edit.
	if unsaved(m) != 0 || len(m.undo) != 0 || m.user.Text() != r.store.v.Text || m.loaded.Text() != r.store.v.Text {
		t.Errorf("unsaved %d undo %d user %q store %q", unsaved(m), len(m.undo), m.user.Text(), r.store.v.Text)
	}
	if v := plain(m.View().Content); strings.Contains(v, "unsaved") || !strings.Contains(v, "Saved.") {
		t.Errorf("view:\n%s", v)
	}
	if _, c := send(t, m, press("q")); !quits(c) {
		t.Error("q asked about changes that were saved")
	}
	if v := plain(keys(t, m, "u").View().Content); !strings.Contains(v, "Nothing to undo.") {
		t.Errorf("u after a save:\n%s", v)
	}
	if v := plain(keys(t, m, "s").View().Content); !strings.Contains(v, "Nothing to save.") {
		t.Errorf("s after a save:\n%s", v)
	}
	// Editing goes on from the saved state, and a second save compares with it.
	m = keys(t, m, "d", "s")
	if m.review == nil || m.review.old.Text != r.store.v.Text {
		t.Fatalf("the next review does not start from the saved value")
	}
}

func TestTUIConflictThenFailedReloadSaysTheListIsOutOfDate(t *testing.T) {
	r := newTUIRig(t, editText)
	m := openReview(t, r, 100, 24, "d", "d")
	r.store.set(mustText(t, registry.EXPAND_SZ, `C:\written\by\another\program`))
	r.src.err = errors.New("registry busy")
	m, cmd := send(t, m, press("y"))
	m, _ = settle(t, m, cmd, nil)
	v := plain(m.View().Content)
	if !strings.Contains(v, "PATH was changed by another program. Nothing was saved.") ||
		!strings.Contains(v, "The list on screen is out of date. Press r to reload.") || strings.Contains(v, "dropped") {
		t.Errorf("view:\n%s", v)
	}
	// Nothing can be saved or edited from a list that is out of date.
	for _, k := range []string{"d", "f", "J", "s", "u"} {
		mm := keys(t, m, k)
		if mm.review != nil || mm.user.Text() != m.user.Text() || !strings.Contains(plain(mm.View().Content), "out of date") {
			t.Errorf("%s was not refused:\n%s", k, plain(mm.View().Content))
		}
	}
	// r reloads (after asking about the 2 edits), and only then are they dropped.
	r.src.err = nil
	m = keys(t, m, "r")
	if m.ask == nil || !strings.Contains(plain(m.View().Content), "Reload and drop 2 changes?") {
		t.Fatalf("no question:\n%s", plain(m.View().Content))
	}
	m, cmd = send(t, m, press("y"))
	m, _ = settle(t, m, cmd, nil)
	if unsaved(m) != 0 || m.user.Text() != `C:\written\by\another\program` || m.stale {
		t.Errorf("not reloaded: %q stale %v", m.user.Text(), m.stale)
	}
	if v := plain(m.View().Content); !strings.Contains(v, "2 unsaved changes were dropped.") || strings.Contains(v, "out of date") {
		t.Errorf("view:\n%s", v)
	}
}

func TestTUIReadBackFailureThenFailedReload(t *testing.T) {
	for _, e := range []error{ErrReadBack, ErrReadFailed} {
		r := newTUIRig(t, editText)
		r.store.err = e
		m := openReview(t, r, 100, 24, "d")
		r.src.err = errors.New("registry busy")
		m, cmd := send(t, m, press("y"))
		m, _ = settle(t, m, cmd, nil)
		list, _ := r.saver.Backups.List()
		if len(list) != 1 {
			t.Fatalf("backups %v", list)
		}
		v := plain(m.View().Content)
		if !strings.Contains(v, "pathmedic restore "+list[0].ID) || !strings.Contains(v, "The list on screen is out of date. Press r to reload.") {
			t.Errorf("%v: view:\n%s", e, v)
		}
		// PATH may have been written, so the edit is not shown as unsaved.
		if unsaved(m) != 0 || len(m.undo) != 0 {
			t.Errorf("%v: unsaved %d undo %d", e, unsaved(m), len(m.undo))
		}
		if _, c := send(t, m, press("q")); !quits(c) {
			t.Errorf("%v: q asked about changes that may have been saved", e)
		}
		if mm := keys(t, m, "s"); mm.review != nil || !strings.Contains(plain(mm.View().Content), "out of date") {
			t.Errorf("%v: s was not refused", e)
		}
		if r.notify != 1 {
			t.Errorf("%v: Windows was told %d times", e, r.notify)
		}
	}
}

func TestTUICtrlCInDetailsAndFilterAsksAboutEdits(t *testing.T) {
	m, _ := tuiFixture(t)
	m = keys(t, m, "d", "d")
	for name, pre := range map[string][]string{"details": {"enter"}, "filter": {"/"}} {
		mm := keys(t, m, pre...)
		m2, c := send(t, mm, press("ctrl+c"))
		if quits(c) || m2.ask == nil || !strings.Contains(plain(m2.View().Content), "Quit without saving 2 changes?") {
			t.Fatalf("%s: Ctrl+C quit or did not ask:\n%s", name, plain(m2.View().Content))
		}
		// No goes back to where it was.
		m3, c := send(t, m2, press("n"))
		if quits(c) || m3.ask != nil || unsaved(m3) != 2 || m3.detail != mm.detail || m3.filtering != mm.filtering {
			t.Errorf("%s: No did not go back", name)
		}
		if _, c := send(t, m2, press("y")); !quits(c) {
			t.Errorf("%s: y did not quit", name)
		}
	}
	// Without edits it quits at once, as before.
	m = keys(t, m, "u", "u")
	for _, pre := range [][]string{{"enter"}, {"/"}} {
		if _, c := send(t, keys(t, m, pre...), press("ctrl+c")); !quits(c) {
			t.Errorf("%v: Ctrl+C with nothing unsaved did not quit", pre)
		}
	}
}

func TestTUIRefusesAnEditThatWouldJoinEntries(t *testing.T) {
	r := newTUIRig(t, `"x;y"z;q"`)
	m := r.model(t)
	if len(m.user.Items) != 3 {
		t.Fatalf("setup: %d entries", len(m.user.Items))
	}
	want := m.user.Text()
	m = keys(t, m, "down", "d") // line 2: removing it would leave "x;q", one quoted entry
	if m.user.Text() != want || len(m.undo) != 0 || unsaved(m) != 0 {
		t.Errorf("the edit was applied: %q", m.user.Text())
	}
	if v := plain(m.View().Content); !strings.Contains(v, "That change would join entries because of a quote character. Nothing was changed.") {
		t.Errorf("view:\n%s", v)
	}
	// Removing an end entry is harmless and works.
	m = keys(t, m, "down", "d")
	if m.user.Text() != `"x;y"z` || unsaved(m) != 1 {
		t.Errorf("harmless removal: %q", m.user.Text())
	}
}
