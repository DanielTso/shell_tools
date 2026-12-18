package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// State is what git says about one repo.
type State struct {
	Branch       string // "" when detached
	Commit       string // first 7 characters; "" when there are no commits
	Upstream     string // "" when none is set
	UpstreamGone bool   // set, but the remote branch does not exist here
	HasRemote    bool
	Ahead        int       // only with a usable upstream
	Behind       int       // only with a usable upstream
	Unpushed     int       // commits that exist only here: Ahead, or commits on no remote
	Changed      int       // tracked files changed (conflicts included), renames count once
	Untracked    int       // a new folder counts once
	Conflicts    int       // files with a merge conflict, counted in Changed too
	LastCommit   time.Time // zero when there are no commits
	LastFetch    time.Time // zero when not known
	CommonDir    string    // shared by a repo and its worktrees
	NewFilesNote string    // "" when new files were counted; otherwise why they were not
}

// HasCommits reports whether the repo has at least one commit.
func (s State) HasCommits() bool { return s.Commit != "" }

// HasUpstream reports whether Ahead and Behind mean something.
func (s State) HasUpstream() bool { return s.Upstream != "" && !s.UpstreamGone && s.HasCommits() }

// Source is where the screen and the command line get their data, so that tests
// can supply fakes.
type Source interface {
	Find(ctx context.Context) ([]Repo, []error)
	State(ctx context.Context, path string) (State, error)
	Fetch(ctx context.Context, path string) error
	OpenCode(path string) error
}

var (
	errTimeout  = errors.New("timed out")
	errNoRemote = errors.New("no remote")
)

// repoSettingsError says a fetch was not run because the repo has settings of
// its own that are not known to be harmless for a fetch (see unsafeSettings).
type repoSettingsError struct{ Keys []string }

func (e repoSettingsError) Error() string {
	return "the repo has settings that a fetch cannot trust: " + strings.Join(e.Keys, ", ")
}

const (
	stateLimit   = 10 * time.Second // for all the git commands of one repo together
	fetchLimit   = 60 * time.Second
	stateSlots   = 8
	findGitLimit = 10 * time.Second
)

// gitSource runs the real git. Every git command goes through its git method,
// the only caller of runJob.
type gitSource struct {
	cfg        Config
	exe        string        // full path of a git that runs alone in a one-process job
	limit      time.Duration // State, all commands together
	fetchLimit time.Duration
	slots      chan struct{} // at most stateSlots States at once

	newFS     func(repo string) repoFS // newWinFS with cfg.Roots; tests wrap it
	onGit     func(args []string)      // tests only: called with a git command's arguments just before it starts
	afterHold func()                   // tests only: called once the settings files are held, before git fetch runs
}

// newGitSource finds a git that can run in a one-process job.
func newGitSource(cfg Config) (*gitSource, error) {
	ctx, cancel := context.WithTimeout(context.Background(), findGitLimit)
	defer cancel()
	exe, err := findGit(ctx, exec.LookPath)
	if err != nil {
		return nil, err
	}
	g := &gitSource{
		cfg: cfg, exe: exe, limit: stateLimit, fetchLimit: fetchLimit,
		slots: make(chan struct{}, stateSlots),
	}
	g.newFS = func(repo string) repoFS { return newWinFS(repo, g.cfg.Roots) }
	return g, nil
}

func (g *gitSource) Find(ctx context.Context) ([]Repo, []error) { return Find(ctx, g.cfg) }

// git runs one command in repo. A non-zero exit gives an error holding git's
// own message. force is passed as settings, and reading says the command only
// looks: it runs in a job that holds one process, so that nothing can start.
func (g *gitSource) git(ctx context.Context, repo string, force []setting, reading bool, args ...string) ([]byte, error) {
	full := append([]string{"--no-optional-locks", "-C", repo}, args...)
	limit := 0 // a fetch needs ssh and a login helper, so it cannot run in a one-process job
	if reading {
		limit = 1 // nothing can start: no filter, hook, pager, helper or second git
	}
	if g.onGit != nil {
		g.onGit(full)
	}
	out, stderr, err := runJob(ctx, limit, "", g.exe, full, gitEnv(os.Environ(), repo, force, reading))
	if err == nil {
		return out, nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		msg := gitMessage(stderr)
		if msg == "" {
			msg = fmt.Sprintf("git failed (exit %d)", ee.ExitCode())
		}
		return nil, errors.New(msg)
	}
	return nil, err
}

// settings reads the repo's configuration with one git command. Go does not
// parse config files, so Go and git cannot disagree on what a line means. The
// files were checked for includes before git started (rule 6), and reading runs
// nothing.
func (g *gitSource) settings(ctx context.Context, repo string) ([]setting, error) {
	out, err := g.git(ctx, repo, overrides(nil), true, "config", "--list", "--show-scope", "-z")
	if err != nil {
		return nil, err
	}
	return parseSettings(out), nil
}

// failure turns an error from a command into what to show: the time limit
// becomes errTimeout, unless the caller itself gave up.
func failure(parent context.Context, err error) error {
	if perr := parent.Err(); perr != nil {
		return perr
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return errTimeout
	}
	return err
}

// State reads one repo. The whole read has g.limit, starting when the repo gets
// one of the slots.
func (g *gitSource) State(parent context.Context, path string) (State, error) {
	select {
	case g.slots <- struct{}{}:
		defer func() { <-g.slots }()
	case <-parent.Done():
		return State{}, parent.Err()
	}
	ctx, cancel := context.WithTimeout(parent, g.limit)
	defer cancel()
	st, err := g.readState(ctx, path)
	if err != nil {
		return State{}, failure(parent, err)
	}
	return st, nil
}

// notOnListError is the refusal for settings that are not on the read list. It
// names the first five.
func notOnListError(keys []string) notCheckedError {
	shown := keys
	if len(shown) > 5 {
		shown = shown[:5]
	}
	text := strings.Join(shown, ", ")
	if len(keys) > 5 {
		text += fmt.Sprintf(" and %d more", len(keys)-5)
	}
	return refuse(reasonSettings, "the repo's own settings include one that repohop does not know to be harmless: %s", cutText(text))
}

// readState reads one repo the version 2 way. Everything that can send git
// somewhere else is checked in Go before git starts, any refusal ends it, and
// the files that were read are read again at the end.
func (g *gitSource) readState(ctx context.Context, path string) (State, error) {
	fs := g.newFS(path)
	p, err := checkBeforeGit(ctx, fs, path)
	if err != nil {
		return State{}, err
	}
	all, err := g.settings(ctx, path)
	if err != nil {
		return State{}, err
	}
	if keys := notOnReadList(all); len(keys) > 0 {
		return State{}, notOnListError(keys)
	}
	force := overrides(all)
	if err := p.stampIndex(fs); err != nil {
		return State{}, err
	}
	out, err := g.git(ctx, path, force, true, "ls-files", "--stage", "-z")
	if err != nil {
		return State{}, err
	}
	entries, err := parseIndex(out)
	if err != nil {
		return State{}, err
	}
	if err := checkIndexNames(entries); err != nil {
		return State{}, err
	}
	if err := checkSubmoduleFolders(ctx, fs, p, entries); err != nil {
		return State{}, err
	}
	note, err := checkWorkFolder(ctx, fs, p)
	if err != nil {
		return State{}, err
	}
	if p.walkIncomplete || note != "" {
		// the walk did not finish, or a link leads out: git will not look for new files, but it
		// still follows a .git file in a folder or through a link on the way to a tracked path
		if err := checkTrackedPaths(ctx, fs, p, entries); err != nil {
			return State{}, err
		}
	}
	untracked := "--untracked-files=normal"
	if note != "" {
		untracked = "--untracked-files=no" // git then walks nothing
	}
	out, err = g.git(ctx, path, force, true, "status", "--porcelain=v2", "--branch", "--ahead-behind",
		untracked, "--ignore-submodules=dirty")
	if err != nil {
		return State{}, err
	}
	st, err := parseStatus(out)
	if err != nil {
		return State{}, err
	}
	st.NewFilesNote = note
	st.HasRemote = hasRemote(all)

	out, err = g.git(ctx, path, force, true, "rev-parse", "--path-format=absolute", "--absolute-git-dir", "--git-common-dir")
	if err != nil {
		return State{}, err
	}
	trueGit, err := fs.TruePath(p.GitDir)
	if err != nil {
		return State{}, refuseFor(err, p.GitDir)
	}
	trueCommon, err := fs.TruePath(p.Common)
	if err != nil {
		return State{}, refuseFor(err, p.Common)
	}
	if !agree(out, p, trueGit, trueCommon) {
		return State{}, refuse(reasonGitFolder, "git and repohop disagree on where the git folder is")
	}
	st.CommonDir = p.Common

	if st.HasCommits() {
		out, err = g.git(ctx, path, force, true, "rev-list", "-1", "--no-commit-header", "--format=%ct", "HEAD")
		if err != nil {
			return State{}, err
		}
		secs, perr := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64)
		if perr != nil {
			return State{}, fmt.Errorf("git gave an unreadable commit date: %q", strings.TrimSpace(string(out)))
		}
		st.LastCommit = time.Unix(secs, 0)
	}
	switch {
	case st.HasUpstream():
		st.Unpushed = st.Ahead
	case st.HasCommits() && st.HasRemote:
		out, err = g.git(ctx, path, force, true, "rev-list", "--count", "HEAD", "--not", "--remotes")
		if err != nil {
			return State{}, err
		}
		n, perr := strconv.Atoi(strings.TrimSpace(string(out)))
		if perr != nil {
			return State{}, fmt.Errorf("git gave an unreadable count: %q", strings.TrimSpace(string(out)))
		}
		st.Unpushed = n
	}
	st.LastFetch = lastFetch(fs, p)
	changed, err := p.changed(fs)
	if err != nil {
		return State{}, err
	}
	if changed {
		return State{}, refuse(reasonChanged, "the repo changed while it was being read; press r to read it again")
	}
	return st, nil
}

// agree is rule 18: what git says its git folder and common folder are must be
// the two folders Go found, compared without case, either as Go spelled them or
// as Windows knows them (a repo under a root that is a junction is the second).
func agree(out []byte, p *gitPlace, trueGitDir, trueCommon string) bool {
	lines := strings.Split(strings.TrimRight(string(out), "\r\n"), "\n")
	if len(lines) != 2 {
		return false
	}
	same := func(line string, want ...string) bool {
		line = filepath.Clean(strings.ReplaceAll(strings.TrimRight(line, "\r"), "/", `\`))
		for _, w := range want {
			if w != "" && strings.EqualFold(line, filepath.Clean(w)) {
				return true
			}
		}
		return false
	}
	return same(lines[0], p.GitDir, trueGitDir) && same(lines[1], p.Common, trueCommon)
}

// hasRemote reports whether any remote has a url.
func hasRemote(all []setting) bool {
	for _, s := range all {
		if section, sub, variable, ok := splitKey(s.Key); ok && strings.EqualFold(section, "remote") &&
			sub != "" && plainName(sub) && strings.EqualFold(variable, "url") {
			return true
		}
	}
	return false
}

// lastFetch is the newest date of a non-empty FETCH_HEAD in the common folder
// and in each worktrees\* folder inside it. A failed fetch leaves an empty
// FETCH_HEAD behind, which says nothing about the last good fetch. It looks at
// the files through no-link opens and reads only their dates; a link, or
// anything that cannot be looked at, gives no date.
func lastFetch(fs repoFS, p *gitPlace) time.Time {
	var newest time.Time
	consider := func(dir string) {
		info, err := fs.Look(dir + `\FETCH_HEAD`)
		if err == nil && info.Kind == kindFile && info.Size > 0 && info.ModTime.After(newest) {
			newest = info.ModTime
		}
	}
	consider(p.Common)
	var dirs []string
	fs.Walk(context.Background(), p.Common+`\worktrees`, func(rel string, e dirEntry) bool {
		if e.Kind == kindFolder && !strings.Contains(rel, `\`) {
			dirs = append(dirs, p.Common+`\worktrees\`+rel)
		}
		return false
	})
	for _, dir := range dirs {
		consider(dir)
	}
	return newest
}

// Fetch updates the remote-tracking branches of one repo. It reads the repo's
// settings first, and fetches nothing when they name a program a fetch would
// run, because the folder may not be trusted.
func (g *gitSource) Fetch(parent context.Context, path string) error {
	ctx, cancel := context.WithTimeout(parent, g.fetchLimit)
	defer cancel()
	err := g.fetch(ctx, path)
	if err != nil {
		return failure(parent, err)
	}
	return nil
}

func (g *gitSource) fetch(ctx context.Context, path string) error {
	fs := g.newFS(path)
	p, err := checkBeforeGit(ctx, fs, path)
	if err != nil {
		return err
	}
	// Rule 21: from here until the fetch has ended, the files that were read cannot
	// be written, replaced or renamed. What is read after the hold is what git will
	// read, and anything that changed before it is noticed now.
	hold, err := holdSettings(fs, p)
	if err != nil {
		return err
	}
	defer hold.Close()
	if changed, err := p.changed(fs); err != nil {
		return err
	} else if changed {
		return refuse(reasonChanged, "the repo changed while it was being read; press r to read it again")
	}
	all, err := g.settings(ctx, path)
	if err != nil {
		return err
	}
	if keys := notOnReadList(all); len(keys) > 0 {
		return notOnListError(keys)
	}
	out, err := g.git(ctx, path, overrides(all), true, "ls-files", "--stage", "-z")
	if err != nil {
		return err
	}
	entries, err := parseIndex(out)
	if err != nil {
		return err
	}
	if err := checkIndexNames(entries); err != nil {
		return err
	}
	if !hasRemote(all) {
		return errNoRemote
	}
	if worktreeConfigOn(all) && p.files[p.GitDir+`\config.worktree`] == absent {
		// git would read a config.worktree that appears later, and there is no file to hold
		return repoSettingsError{Keys: []string{"extensions.worktreeconfig (there is no config.worktree file to hold)"}}
	}
	if keys := unsafeSettings(all); len(keys) > 0 {
		return repoSettingsError{Keys: keys}
	}
	if len(p.Legacy) > 0 {
		return repoSettingsError{Keys: p.Legacy}
	}
	name, err := g.pickRemote(ctx, path, all)
	if err != nil {
		return err
	}
	if g.afterHold != nil {
		g.afterHold()
	}
	// "--" so that the name can never be read as an option
	_, err = g.git(ctx, path, overrides(all), false, "fetch", "--quiet", "--no-auto-maintenance", "--no-recurse-submodules", "--", name)
	return err
}

// worktreeConfigOn reports whether the repo's own settings turn
// extensions.worktreeConfig on (true, yes, on, 1, or no value).
func worktreeConfigOn(all []setting) bool {
	on := false
	for _, s := range all {
		if s.isRepo() && strings.EqualFold(s.Key, "extensions.worktreeconfig") {
			switch strings.ToLower(strings.TrimSpace(s.Value)) {
			case "true", "yes", "on", "1", "":
				on = true
			default:
				on = false // the last one wins, as in git
			}
		}
	}
	return on
}

// multiCloser closes every file it holds.
type multiCloser []io.Closer

func (m multiCloser) Close() error {
	var first error
	for _, c := range m {
		if err := c.Close(); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// holdSettings opens and holds every file of p.files that is there (rule 21), so
// that nobody can write, replace or rename it until the closer is closed. A file
// that has gone since it was read means the repo changed.
func holdSettings(fs repoFS, p *gitPlace) (io.Closer, error) {
	paths := make([]string, 0, len(p.files))
	for path, sum := range p.files {
		if sum != absent {
			paths = append(paths, path)
		}
	}
	sort.Strings(paths)
	var held multiCloser
	for _, path := range paths {
		h, err := fs.Hold(path)
		if err != nil {
			held.Close()
			if errors.Is(err, errAbsent) {
				return nil, refuse(reasonChanged, "the repo changed while it was being read; press r to read it again")
			}
			return nil, refuseFor(err, path)
		}
		held = append(held, h)
	}
	return held, nil
}

var errNoClearRemote = errors.New("there is no clear remote to fetch from: the branch has none, there is more than one remote, and none is called origin")

// pickRemote works out which remote a fetch uses, so that git does not choose:
// the remote of the current branch, else the only remote, else origin when it is
// configured. A remote is only a name with a url in the settings. Without a
// clear answer nothing is fetched.
func (g *gitSource) pickRemote(ctx context.Context, repo string, all []setting) (string, error) {
	var remotes []string
	isRemote := map[string]bool{}
	for _, s := range all {
		if section, sub, variable, ok := splitKey(s.Key); ok && strings.EqualFold(section, "remote") && plainName(sub) &&
			strings.EqualFold(variable, "url") && !isRemote[sub] {
			isRemote[sub] = true
			remotes = append(remotes, sub)
		}
	}
	branch := ""
	if out, err := g.git(ctx, repo, overrides(all), true, "symbolic-ref", "--quiet", "HEAD"); err == nil {
		branch = strings.TrimPrefix(strings.TrimSpace(string(out)), "refs/heads/")
	} else if ctx.Err() != nil {
		return "", err
	} // otherwise HEAD is not on a branch
	if branch != "" {
		chosen := ""
		for _, s := range all { // the last one wins, as in git
			if section, sub, variable, ok := splitKey(s.Key); ok && strings.EqualFold(section, "branch") && sub == branch && strings.EqualFold(variable, "remote") {
				chosen = s.Value
			}
		}
		if isRemote[chosen] {
			return chosen, nil
		}
	}
	switch {
	case len(remotes) == 1:
		return remotes[0], nil
	case isRemote["origin"]:
		return "origin", nil
	}
	return "", errNoClearRemote
}

// parseStatus reads `git status --porcelain=v2 --branch`. File names are never
// read, so quoting does not matter.
func parseStatus(out []byte) (State, error) {
	var st State
	sawOID := false
	hasAB := false
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimRight(line, "\r")
		switch {
		case strings.HasPrefix(line, "# branch.oid "):
			sawOID = true
			if oid := strings.TrimPrefix(line, "# branch.oid "); oid != "(initial)" {
				st.Commit = oid[:min(7, len(oid))]
			}
		case strings.HasPrefix(line, "# branch.head "):
			if head := strings.TrimPrefix(line, "# branch.head "); head != "(detached)" {
				st.Branch = head
			}
		case strings.HasPrefix(line, "# branch.upstream "):
			st.Upstream = strings.TrimPrefix(line, "# branch.upstream ")
		case strings.HasPrefix(line, "# branch.ab "):
			var a, b int
			if _, err := fmt.Sscanf(strings.TrimPrefix(line, "# branch.ab "), "+%d -%d", &a, &b); err != nil {
				return State{}, fmt.Errorf("git gave an unreadable status line: %q", line)
			}
			st.Ahead, st.Behind, hasAB = a, b, true
		case strings.HasPrefix(line, "1 "), strings.HasPrefix(line, "2 "):
			st.Changed++
		case strings.HasPrefix(line, "u "):
			st.Changed++
			st.Conflicts++
		case strings.HasPrefix(line, "? "):
			st.Untracked++
		}
	}
	if !sawOID {
		return State{}, errors.New("git status gave no branch information")
	}
	if st.Upstream != "" && !hasAB && st.Commit != "" {
		st.UpstreamGone = true
	}
	return st, nil
}

// gitMessage picks the line of git's stderr to show: the first that is not
// blank and not a warning, hint or `From` line, without its `fatal: ` or
// `error: ` start. A warning may be followed by an indented list, such as the
// keys that git-lfs ignored in a repo's .lfsconfig: the list is skipped with it.
// It returns "" when nothing is left.
func gitMessage(stderr string) string {
	inWarning := false
	for _, raw := range strings.Split(stderr, "\n") {
		line := strings.TrimSpace(raw)
		lower := strings.ToLower(line)
		switch {
		case strings.HasPrefix(lower, "warning:"):
			inWarning = true
			continue
		case line == "":
			continue
		case inWarning && (raw[0] == ' ' || raw[0] == '\t'):
			continue // an item of the warning's list
		}
		inWarning = false
		if strings.HasPrefix(lower, "hint:") || strings.HasPrefix(line, "From ") {
			continue
		}
		line = strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(line, "fatal:"), "error:"))
		if line != "" {
			return line
		}
	}
	return ""
}
