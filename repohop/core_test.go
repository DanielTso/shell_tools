package main

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"
)

func row(st *State, err error) Row {
	return Row{Repo: Repo{Name: "x", Label: "x", Path: `C:\x`}, State: st, Err: err}
}

func withState(f func(*State)) *State {
	s := cleanState()
	f(&s)
	return &s
}

func TestSyncAndAttention(t *testing.T) {
	cases := []struct {
		name      string
		row       Row
		sync      string
		code      string
		attention bool
	}{
		{"up to date", row(withState(func(s *State) {}), nil), "up to date", "upToDate", false},
		{"ahead", row(withState(func(s *State) { s.Ahead, s.Unpushed = 2, 2 }), nil), "2 to push", "ahead", true},
		{"behind", row(withState(func(s *State) { s.Behind = 3 }), nil), "3 to pull", "behind", false},
		{"diverged", row(withState(func(s *State) { s.Ahead, s.Unpushed, s.Behind = 2, 2, 3 }), nil), "2 to push, 3 to pull", "diverged", true},
		{"no upstream", row(withState(func(s *State) { s.Upstream = "" }), nil), "no upstream", "noUpstream", false},
		{"no upstream with commits", row(withState(func(s *State) { s.Upstream, s.Unpushed = "", 2 }), nil), "2 to push, no upstream", "noUpstream", true},
		{"upstream gone", row(withState(func(s *State) { s.UpstreamGone = true }), nil), "upstream gone", "upstreamGone", false},
		{"upstream gone with commits", row(withState(func(s *State) { s.UpstreamGone, s.Unpushed = true, 2 }), nil), "2 to push, upstream gone", "upstreamGone", true},
		{"detached", row(withState(func(s *State) { s.Branch, s.Upstream = "", "" }), nil), "detached", "detached", false},
		{"detached with commits", row(withState(func(s *State) { s.Branch, s.Upstream, s.Unpushed = "", "", 2 }), nil), "2 to push, detached", "detached", true},
		{"detached and no remote", row(withState(func(s *State) { s.Branch, s.Upstream, s.HasRemote = "", "", false }), nil), "detached", "detached", false},
		{"no remote", row(withState(func(s *State) { s.HasRemote, s.Upstream = false, "" }), nil), "no remote", "noRemote", false},
		{"no commits", row(withState(func(s *State) { s.Commit, s.Upstream, s.HasRemote = "", "", false }), nil), "no commits", "noCommits", false},
		{"no commits beats detached", row(withState(func(s *State) { s.Commit, s.Branch = "", "" }), nil), "no commits", "noCommits", false},
		{"timed out", row(nil, errTimeout), "timed out", "unknown", true},
		{"timed out, wrapped", row(nil, fmt.Errorf("x: %w", errTimeout)), "timed out", "unknown", true},
		{"git error", row(nil, errors.New("fatal")), "git error", "unknown", true},
		{"still reading", row(nil, nil), "...", "", false},
		{"changed file", row(withState(func(s *State) { s.Changed = 1 }), nil), "up to date", "upToDate", true},
		{"new file", row(withState(func(s *State) { s.Untracked = 1 }), nil), "up to date", "upToDate", true},
		{"conflict", row(withState(func(s *State) { s.Changed, s.Conflicts = 1, 1 }), nil), "up to date", "upToDate", true},
		{"error beats state", Row{State: &State{Commit: "abc1234"}, Err: errors.New("x")}, "git error", "unknown", true},
	}
	for _, c := range cases {
		if got := c.row.SyncText(); got != c.sync {
			t.Errorf("%s: sync %q want %q", c.name, got, c.sync)
		}
		if got := c.row.syncCode(); got != c.code {
			t.Errorf("%s: code %q want %q", c.name, got, c.code)
		}
		if got := c.row.NeedsAttention(); got != c.attention {
			t.Errorf("%s: attention %v want %v", c.name, got, c.attention)
		}
	}
}

func TestChangesText(t *testing.T) {
	cases := []struct {
		row  Row
		want string
	}{
		{row(withState(func(s *State) {}), nil), "clean"},
		{row(withState(func(s *State) { s.Changed = 1 }), nil), "1 file"},
		{row(withState(func(s *State) { s.Untracked = 1 }), nil), "1 file"},
		{row(withState(func(s *State) { s.Changed, s.Untracked = 3, 1 }), nil), "4 files"},
		{row(withState(func(s *State) { s.Changed, s.Untracked, s.Conflicts = 3, 1, 1 }), nil), "4 files, 1 conflict"},
		{row(withState(func(s *State) { s.Changed, s.Conflicts = 2, 2 }), nil), "2 files, 2 conflicts"},
		{row(nil, errors.New("x")), "-"},
		{row(nil, nil), "..."},
	}
	for _, c := range cases {
		if got := c.row.ChangesText(); got != c.want {
			t.Errorf("got %q want %q", got, c.want)
		}
	}
}

func TestSortRows(t *testing.T) {
	now := time.Now()
	mk := func(label string, age time.Duration, f func(*State)) Row {
		s := cleanState()
		s.LastCommit = now.Add(-age)
		f(&s)
		return Row{Repo: Repo{Name: label, Label: label, Path: `C:\` + label}, State: &s}
	}
	dirty := func(s *State) { s.Changed = 1 }
	none := func(s *State) {}
	rows := []Row{
		mk("clean-new", time.Hour, none),
		{Repo: Repo{Name: "reading-b", Label: "reading-b", Path: `C:\rb`}},
		mk("dirty-old", 100*time.Hour, dirty),
		mk("Clean-old", 50*time.Hour, none),
		mk("dirty-new", 2*time.Hour, dirty),
		{Repo: Repo{Name: "broken", Label: "broken", Path: `C:\broken`}, Err: errors.New("x")},
		{Repo: Repo{Name: "Reading-a", Label: "Reading-a", Path: `C:\ra`}},
		{Repo: Repo{Name: "refused", Label: "refused", Path: `C:\refused`}, Err: notCheckedError{reasonLink, "x"}},
		mk("tie-b", 3*time.Hour, none),
		mk("Tie-a", 3*time.Hour, none),
	}
	rows[9].State.LastCommit = rows[8].State.LastCommit
	SortRows(rows)
	var got []string
	for _, r := range rows {
		got = append(got, r.Label)
	}
	want := []string{"dirty-new", "dirty-old", "broken", "refused", "clean-new", "Tie-a", "tie-b", "Clean-old", "Reading-a", "reading-b"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %v\nwant %v", got, want)
	}
}

func labels(repos []Repo) []string {
	out := []string{}
	for _, r := range repos {
		out = append(out, r.Label)
	}
	return out
}

func repoLabeled(name, label string) Repo {
	return Repo{Name: name, Label: label, Path: `C:\dev\` + label}
}

func TestMatch(t *testing.T) {
	repos := []Repo{
		repoLabeled("bakery_ai_shop", "bakery_ai_shop"), repoLabeled("web", "web"), repoLabeled("web-old", "web-old"),
		repoLabeled("app", "app (x)"), repoLabeled("dev", "dev"),
	}
	cases := []struct {
		text string
		want []string
	}{
		{"", labels(repos)},
		{"   ", labels(repos)},
		{"BAKE", []string{"bakery_ai_shop"}},
		{"ai bake", []string{"bakery_ai_shop"}},
		{"shop ai", []string{"bakery_ai_shop"}},
		{"web", []string{"web", "web-old"}},
		{"nothing", []string{}},
		{"app x", []string{"app (x)"}},
		{`c:\dev`, []string{}}, // the path is not searched
		{"dev", []string{"dev"}},
	}
	for _, c := range cases {
		if got := labels(Match(repos, c.text)); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%q: got %v want %v", c.text, got, c.want)
		}
	}
}

func TestPick(t *testing.T) {
	repos := []Repo{
		repoLabeled("bakery_ai_shop", "bakery_ai_shop"), repoLabeled("budget-planner", "budget-planner"),
		repoLabeled("web", "web"), repoLabeled("web-old", "web-old"),
		repoLabeled("app", "app (x)"), repoLabeled("app", "app (y)"),
		repoLabeled("a", "a"),
	}
	cases := []struct {
		text string
		want string // "" for no pick
	}{
		{"bake", "bakery_ai_shop"},           // one match
		{"budget planner", "budget-planner"}, // every word is in the label
		{"planner budg", "budget-planner"},
		{"web", "web"}, // exact beside a longer name
		{"WEB", "web"},
		{"old", "web-old"},
		{"app", ""},            // two with the same name
		{"app (x)", "app (x)"}, // told apart by label
		{"app y", "app (y)"},
		{"a", "a"},  // exact wins over the many that contain "a"
		{"e", ""},   // several
		{"zzz", ""}, // none
		{"", ""},    // no words never picks
		{"   ", ""},
	}
	for _, c := range cases {
		got, ok := Pick(repos, c.text)
		if c.want == "" && ok || c.want != "" && (!ok || got.Label != c.want) {
			t.Errorf("%q: got %q %v want %q", c.text, got.Label, ok, c.want)
		}
	}
	// A single repo and no words still does not pick.
	if _, ok := Pick(repos[:1], ""); ok {
		t.Error("no words picked")
	}
}

func TestAgo(t *testing.T) {
	loc := time.Local
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, loc)
	daysAgo := func(n int) time.Time { return now.AddDate(0, 0, -n) }
	cases := []struct {
		name string
		t    time.Time
		now  time.Time
		want string
	}{
		{"future", now.Add(5 * time.Minute), now, "just now"},
		{"now", now, now, "just now"},
		{"59 seconds", now.Add(-59 * time.Second), now, "just now"},
		{"1 minute", now.Add(-60 * time.Second), now, "1 minute ago"},
		{"5 minutes", now.Add(-5 * time.Minute), now, "5 minutes ago"},
		{"59 minutes", now.Add(-59*time.Minute - 59*time.Second), now, "59 minutes ago"},
		{"1 hour", now.Add(-time.Hour), now, "1 hour ago"},
		{"3 hours", now.Add(-3 * time.Hour), now, "3 hours ago"},
		{"midnight, same day", time.Date(2026, 12, 17, 0, 0, 0, 0, loc), now, "12 hours ago"},
		{"just before midnight", time.Date(2026, 12, 16, 23, 59, 0, 0, loc), now, "yesterday"},
		{"23:59 to 00:01", time.Date(2026, 12, 16, 23, 59, 0, 0, loc), time.Date(2026, 12, 17, 0, 1, 0, 0, loc), "2 minutes ago"},
		{"23:00 to 00:01", time.Date(2026, 12, 16, 23, 0, 0, 0, loc), time.Date(2026, 12, 17, 0, 1, 0, 0, loc), "yesterday"},
		{"yesterday", daysAgo(1), now, "yesterday"},
		{"2 days", daysAgo(2), now, "2 days ago"},
		{"9 days", daysAgo(9), now, "9 days ago"},
		{"13 days", daysAgo(13), now, "13 days ago"},
		{"14 days", daysAgo(14), now, "2 weeks ago"},
		{"21 days", daysAgo(21), now, "3 weeks ago"},
		{"59 days", daysAgo(59), now, "8 weeks ago"},
		{"60 days", daysAgo(60), now, "2 months ago"},
		{"364 days", daysAgo(364), now, "11 months ago"},
		{"365 days", daysAgo(365), now, "1 year ago"},
		{"2 years", daysAgo(731), now, "2 years ago"},
		{"zero", time.Time{}, now, ""},
		{"other zone", now.UTC().Add(-5 * time.Minute), now, "5 minutes ago"},
	}
	for _, c := range cases {
		if got := Ago(c.t, c.now); got != c.want {
			t.Errorf("%s: got %q want %q", c.name, got, c.want)
		}
	}
}

func TestReadAllHangingRepo(t *testing.T) {
	var repos []Repo
	for i := 0; i < 12; i++ {
		repos = append(repos, repoAt(fmt.Sprintf(`C:\fake\r%02d`, i)))
	}
	src := newFake(repos...)
	src.hang[repos[5].Path] = true
	src.errs[repos[7].Path] = errors.New("broken")
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	rows := readAll(ctx, src, repos)
	if time.Since(start) > 5*time.Second {
		t.Fatalf("took %v", time.Since(start))
	}
	if len(rows) != len(repos) {
		t.Fatalf("%d rows", len(rows))
	}
	for i, r := range rows {
		if r.Path != repos[i].Path {
			t.Errorf("row %d is %s", i, r.Path)
		}
		switch i {
		case 5:
			if !errors.Is(r.Err, errTimeout) || r.State != nil || r.SyncText() != "timed out" {
				t.Errorf("hanging repo: %+v", r)
			}
		case 7:
			if r.Err == nil || r.Err.Error() != "broken" {
				t.Errorf("broken repo: %+v", r)
			}
		default:
			if r.Err != nil || r.State == nil {
				t.Errorf("row %d not read: %+v", i, r)
			}
		}
	}
}

func refused(r reason, text string) error { return notCheckedError{r, text} }

func TestNotCheckedRowText(t *testing.T) {
	r := row(nil, refused(reasonSettings, "the repo's own settings include one that repohop does not know to be harmless: diff.orderfile"))
	if got := r.SyncText(); got != "not checked" {
		t.Errorf("sync %q", got)
	}
	if got := r.ChangesText(); got != "-" {
		t.Errorf("changes %q", got)
	}
	if !r.NeedsAttention() {
		t.Error("a refused row must need attention")
	}
	nc, ok := r.NotChecked()
	if !ok || nc.Reason != reasonSettings {
		t.Errorf("NotChecked gave %v, %v", nc, ok)
	}
	wrapped := row(nil, fmt.Errorf("x: %w", refused(reasonLink, "a link")))
	if _, ok := wrapped.NotChecked(); !ok {
		t.Error("a wrapped refusal is still a refusal")
	}
	if got := wrapped.SyncText(); got != "not checked" {
		t.Errorf("wrapped sync %q", got)
	}
	if _, ok := row(nil, errors.New("fatal")).NotChecked(); ok {
		t.Error("a git error is not a refusal")
	}
	if _, ok := row(withState(func(*State) {}), nil).NotChecked(); ok {
		t.Error("a read row is not a refusal")
	}
	if got := row(nil, errTimeout).SyncText(); got != "timed out" {
		t.Errorf("timeout sync %q", got)
	}
}

func TestGitErrorRowIsNotNotChecked(t *testing.T) {
	r := row(nil, errors.New("fatal: bad"))
	if got := r.SyncText(); got != "git error" {
		t.Errorf("sync %q", got)
	}
	if _, ok := r.NotChecked(); ok {
		t.Error("NotChecked is true for a git error")
	}
}

func TestNewFilesNotCountedText(t *testing.T) {
	note := func(s *State) { s.NewFilesNote = "a link leads out of the repo" }
	cases := []struct {
		row       Row
		want      string
		attention bool
	}{
		{row(withState(note), nil), "clean*", false},
		{row(withState(func(s *State) { note(s); s.Changed = 4 }), nil), "4 files*", true},
		{row(withState(func(s *State) { note(s); s.Changed, s.Conflicts = 2, 1 }), nil), "2 files, 1 conflict*", true},
		{row(withState(func(s *State) {}), nil), "clean", false},
	}
	for _, c := range cases {
		if got := c.row.ChangesText(); got != c.want {
			t.Errorf("got %q want %q", got, c.want)
		}
		if got := c.row.NeedsAttention(); got != c.attention {
			t.Errorf("%q: attention %v want %v", c.want, got, c.attention)
		}
	}
}

func TestSortRowsPutsNotCheckedWithAttention(t *testing.T) {
	now := time.Now()
	s := cleanState()
	s.LastCommit = now
	rows := []Row{
		{Repo: Repo{Name: "fine", Label: "fine", Path: `C:\fine`}, State: &s},
		{Repo: Repo{Name: "zed", Label: "zed", Path: `C:\zed`}, Err: refused(reasonPath, "x")},
	}
	SortRows(rows)
	if rows[0].Label != "zed" {
		t.Errorf("a refused row sorts first: %v, %v", rows[0].Label, rows[1].Label)
	}
}
