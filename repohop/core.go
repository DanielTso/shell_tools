package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"time"
)

// Row is one repo and what is known about it. Both State and Err are nil while
// it is still being read.
type Row struct {
	Repo
	State *State
	Err   error
}

// Reading reports whether the repo has not been read yet.
func (r Row) Reading() bool { return r.State == nil && r.Err == nil }

// NotChecked reports whether the trust rules refused to read the repo, and says
// why. A git failure or a time limit is not a refusal.
func (r Row) NotChecked() (notCheckedError, bool) {
	var nc notCheckedError
	if r.Err != nil && errors.As(r.Err, &nc) {
		return nc, true
	}
	return notCheckedError{}, false
}

// NeedsAttention means work that could be forgotten, or a repo that could not
// be checked: an error, anything changed, new or in conflict, or commits that
// exist only on this computer. Being behind, having no remote, having no
// commits and still being read do not count.
func (r Row) NeedsAttention() bool {
	if r.Err != nil {
		return true
	}
	s := r.State
	return s != nil && (s.Changed > 0 || s.Untracked > 0 || s.Conflicts > 0 || s.Unpushed > 0)
}

// ChangesText is the CHANGES column. It ends in * when new files were not
// counted, so that a count that may be too low never reads as plain "clean".
func (r Row) ChangesText() string {
	switch {
	case r.Err != nil:
		return "-"
	case r.State == nil:
		return "..."
	}
	s := r.State
	star := ""
	if s.NewFilesNote != "" {
		star = "*"
	}
	n := s.Changed + s.Untracked // a new folder counts once; conflicts are in Changed
	if n == 0 {
		return "clean" + star
	}
	text := plural(n, "file")
	if s.Conflicts > 0 {
		text += ", " + plural(s.Conflicts, "conflict")
	}
	return text + star
}

func plural(n int, word string) string {
	if n == 1 {
		return fmt.Sprintf("1 %s", word)
	}
	return fmt.Sprintf("%d %ss", n, word)
}

// syncCode is the machine-readable form of SYNC, as in the JSON. The checks run
// in this order: error, no commits, detached, no remote, then the upstream.
// Still reading has no code and gives "".
func (r Row) syncCode() string {
	if r.Err != nil {
		return "unknown"
	}
	s := r.State
	switch {
	case s == nil:
		return ""
	case !s.HasCommits():
		return "noCommits"
	case s.Branch == "":
		return "detached"
	case !s.HasRemote:
		return "noRemote"
	case s.Upstream == "":
		return "noUpstream"
	case s.UpstreamGone:
		return "upstreamGone"
	case s.Ahead > 0 && s.Behind > 0:
		return "diverged"
	case s.Ahead > 0:
		return "ahead"
	case s.Behind > 0:
		return "behind"
	}
	return "upToDate"
}

// SyncText is the SYNC column.
func (r Row) SyncText() string {
	push := ""
	if r.State != nil && r.State.Unpushed > 0 {
		push = fmt.Sprintf("%d to push, ", r.State.Unpushed)
	}
	switch r.syncCode() {
	case "":
		return "..."
	case "unknown":
		if _, ok := r.NotChecked(); ok {
			return "not checked"
		}
		if errors.Is(r.Err, errTimeout) {
			return "timed out"
		}
		return "git error"
	case "noCommits":
		return "no commits"
	case "noRemote":
		return "no remote"
	case "detached":
		return push + "detached"
	case "noUpstream":
		return push + "no upstream"
	case "upstreamGone":
		return push + "upstream gone"
	case "diverged":
		return fmt.Sprintf("%d to push, %d to pull", r.State.Ahead, r.State.Behind)
	case "ahead":
		return fmt.Sprintf("%d to push", r.State.Ahead)
	case "behind":
		return fmt.Sprintf("%d to pull", r.State.Behind)
	}
	return "up to date"
}

// SortRows puts the repos that need attention first, then the rest, then those
// still being read. Inside each group the newest commit comes first, then the
// label without case.
func SortRows(rows []Row) {
	group := func(r Row) int {
		switch {
		case r.NeedsAttention():
			return 0
		case r.Reading():
			return 2
		}
		return 1
	}
	commit := func(r Row) time.Time {
		if r.State != nil {
			return r.State.LastCommit
		}
		return time.Time{}
	}
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if ga, gb := group(a), group(b); ga != gb {
			return ga < gb
		}
		if ca, cb := commit(a), commit(b); !ca.Equal(cb) {
			return ca.After(cb)
		}
		if la, lb := strings.ToLower(a.Label), strings.ToLower(b.Label); la != lb {
			return la < lb
		}
		return strings.ToLower(a.Path) < strings.ToLower(b.Path)
	})
}

// Match returns the repos whose label holds every word of text, ignoring case.
// No words match everything. The path is not searched, because "dev" would
// match everything under C:\dev.
func Match(repos []Repo, text string) []Repo {
	words := strings.Fields(strings.ToLower(text))
	out := []Repo{}
	for _, r := range repos {
		if labelHas(r.Label, words) {
			out = append(out, r)
		}
	}
	return out
}

// Pick chooses the one repo that text names. No words never picks. A repo whose
// name or label equals the text wins even when others contain it, so `rh web`
// works beside `web-old`; two such repos are not told apart. Otherwise exactly
// one match wins.
func Pick(repos []Repo, text string) (Repo, bool) {
	text = strings.TrimSpace(text)
	if len(strings.Fields(text)) == 0 {
		return Repo{}, false
	}
	var exact []Repo
	for _, r := range repos {
		if strings.EqualFold(r.Name, text) || strings.EqualFold(r.Label, text) {
			exact = append(exact, r)
		}
	}
	if len(exact) == 1 {
		return exact[0], true
	}
	if len(exact) > 1 {
		return Repo{}, false
	}
	if m := Match(repos, text); len(m) == 1 {
		return m[0], true
	}
	return Repo{}, false
}

// Ago says how long before now t was, in words. Days are calendar days in local
// time. A zero t gives "".
func Ago(t, now time.Time) string {
	if t.IsZero() {
		return ""
	}
	t = t.In(now.Location())
	d := now.Sub(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return unit(int(d/time.Minute), "minute")
	}
	days := calendarDays(t, now)
	switch {
	case days == 0:
		return unit(int(d/time.Hour), "hour")
	case days == 1:
		return "yesterday"
	case days < 14:
		return unit(days, "day")
	case days < 60:
		return unit(days/7, "week")
	case days < 365:
		return unit(min(days/30, 11), "month")
	}
	return unit(days/365, "year")
}

func unit(n int, word string) string {
	if n == 1 {
		return "1 " + word + " ago"
	}
	return fmt.Sprintf("%d %ss ago", n, word)
}

// calendarDays counts the midnights between t and now in now's time zone.
func calendarDays(t, now time.Time) int {
	a := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
	b := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	return int(math.Round(b.Sub(a).Hours() / 24))
}

// readAll reads every repo at once and returns the rows in the order of repos.
// The source limits how many run together and how long each may take. A repo
// whose read ended because ctx's time ran out shows as timed out.
func readAll(ctx context.Context, src Source, repos []Repo) []Row {
	rows := make([]Row, len(repos))
	var wg sync.WaitGroup
	for i, r := range repos {
		rows[i] = Row{Repo: r}
		wg.Add(1)
		go func() {
			defer wg.Done()
			st, err := src.State(ctx, r.Path)
			if err != nil {
				if errors.Is(err, context.DeadlineExceeded) {
					err = errTimeout
				}
				rows[i].Err = err
				return
			}
			rows[i].State = &st
		}()
	}
	wg.Wait()
	return rows
}

// labelHas reports whether label holds every word, which must be lower case.
func labelHas(label string, words []string) bool {
	label = strings.ToLower(label)
	for _, w := range words {
		if !strings.Contains(label, w) {
			return false
		}
	}
	return true
}
