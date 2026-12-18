package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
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
	exe        string        // full path of git
	limit      time.Duration // State, all commands together
	fetchLimit time.Duration
	slots      chan struct{} // at most stateSlots States at once
}

// newGitSource finds git on PATH.
func newGitSource(cfg Config) (*gitSource, error) {
	ctx, cancel := context.WithTimeout(context.Background(), findGitLimit)
	defer cancel()
	exe, err := findGit(ctx, exec.LookPath)
	if err != nil {
		return nil, err
	}
	return &gitSource{
		cfg: cfg, exe: exe, limit: stateLimit, fetchLimit: fetchLimit,
		slots: make(chan struct{}, stateSlots),
	}, nil
}

func (g *gitSource) Find(ctx context.Context) ([]Repo, []error) { return Find(ctx, g.cfg) }

// git runs one command in repo. A non-zero exit gives an error holding git's
// own message. force is passed as settings, and reading says the command only
// looks.
func (g *gitSource) git(ctx context.Context, repo string, force []setting, reading bool, args ...string) ([]byte, error) {
	full := append([]string{"--no-optional-locks", "-C", repo}, args...)
	limit := 0 // a fetch needs ssh and a login helper, so it cannot run in a one-process job
	if reading {
		limit = 1 // nothing can start: no filter, hook, pager, helper or second git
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

// settings reads the repo's configuration. Reading it runs nothing. A repo that
// points to a network path is not read at all: its files are checked in Go
// first, then the settings are read without includes and checked, and only then
// with includes, which can read more files, and checked again.
func (g *gitSource) settings(ctx context.Context, repo string) ([]setting, error) {
	if err := checkRepoFiles(repo); err != nil {
		return nil, err
	}
	read := func(args ...string) ([]setting, error) {
		out, err := g.git(ctx, repo, nil, true, append([]string{"config", "--list", "--show-scope", "-z"}, args...)...)
		if err != nil {
			return nil, err
		}
		all := parseSettings(out)
		return all, checkSettingPaths(all)
	}
	if _, err := read("--no-includes"); err != nil {
		return nil, err
	}
	return read()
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

func (g *gitSource) readState(ctx context.Context, path string) (State, error) {
	all, err := g.settings(ctx, path)
	if err != nil {
		return State{}, err
	}
	force := overrides(all)
	if err := g.checkSubmodules(ctx, path); err != nil {
		return State{}, err
	}
	out, err := g.git(ctx, path, force, true, "status", "--porcelain=v2", "--branch", "--ahead-behind",
		"--untracked-files=normal", "--ignore-submodules=dirty")
	if err != nil {
		return State{}, err
	}
	st, err := parseStatus(out)
	if err != nil {
		return State{}, err
	}
	st.HasRemote = hasRemote(all)

	out, err = g.git(ctx, path, force, true, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return State{}, err
	}
	st.CommonDir = filepath.Clean(filepath.FromSlash(strings.TrimSpace(string(out))))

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
	st.LastFetch = lastFetch(st.CommonDir)
	return st, nil
}

// hasRemote reports whether any remote has a url.
func hasRemote(all []setting) bool {
	for _, s := range all {
		if section, sub, variable, ok := splitKey(s.Key); ok && strings.EqualFold(section, "remote") &&
			sub != "" && strings.EqualFold(variable, "url") {
			return true
		}
	}
	return false
}

// lastFetch is the newest date of a non-empty FETCH_HEAD in the common folder
// and in each worktrees\* folder inside it. A failed fetch leaves an empty
// FETCH_HEAD behind, which says nothing about the last good fetch. It reads
// only file dates.
func lastFetch(common string) time.Time {
	var newest time.Time
	consider := func(dir string) {
		if st, err := os.Stat(filepath.Join(dir, "FETCH_HEAD")); err == nil && st.Mode().IsRegular() &&
			st.Size() > 0 && st.ModTime().After(newest) {
			newest = st.ModTime()
		}
	}
	consider(common)
	if entries, err := os.ReadDir(filepath.Join(common, "worktrees")); err == nil {
		for _, e := range entries {
			if e.IsDir() {
				consider(filepath.Join(common, "worktrees", e.Name()))
			}
		}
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
	all, err := g.settings(ctx, path)
	if err != nil {
		return err
	}
	if !hasRemote(all) {
		return errNoRemote
	}
	if keys := unsafeSettings(all); len(keys) > 0 {
		return repoSettingsError{Keys: keys}
	}
	if files, err := legacyRemoteFiles(path); err != nil {
		return err
	} else if len(files) > 0 {
		return repoSettingsError{Keys: files}
	}
	name, err := g.pickRemote(ctx, path, all)
	if err != nil {
		return err
	}
	// "--" so that the name can never be read as an option
	_, err = g.git(ctx, path, overrides(all), false, "fetch", "--quiet", "--no-auto-maintenance", "--no-recurse-submodules", "--", name)
	return err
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
		if section, sub, variable, ok := splitKey(s.Key); ok && strings.EqualFold(section, "remote") && sub != "" &&
			strings.EqualFold(variable, "url") && !isRemote[sub] {
			isRemote[sub] = true
			remotes = append(remotes, sub)
		}
	}
	branch := ""
	if out, err := g.git(ctx, repo, nil, true, "symbolic-ref", "--quiet", "HEAD"); err == nil {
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

// legacyRemoteFiles lists the files in the remotes and branches folders of the
// git folder and the common folder. They are an old way to name a remote that
// git still reads, and the settings check never sees them.
func legacyRemoteFiles(repo string) ([]string, error) {
	gitDir, common, err := locateGit(repo)
	if err != nil || gitDir == "" {
		return nil, err
	}
	var files []string
	for _, dir := range uniquePaths(gitDir, common) {
		for _, folder := range []string{"remotes", "branches"} {
			root := filepath.Join(dir, folder)
			filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
				if err != nil || d.IsDir() {
					return nil
				}
				rel, _ := filepath.Rel(dir, p)
				files = append(files, filepath.ToSlash(rel)+" (an old way to name a remote)")
				return nil
			})
		}
	}
	return files, nil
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
