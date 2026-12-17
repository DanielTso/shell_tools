package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Repo is a folder that has a .git entry.
type Repo struct {
	Name  string // folder name
	Label string // Name, or "name (parent folder)" when two repos share a name
	Path  string // full path
}

// rootMissingError says a configured root is not there. The caller adds where
// to change it.
type rootMissingError struct{ Path string }

func (e rootMissingError) Error() string { return e.Path + " does not exist." }

// rootProblem says a configured root itself could not be searched.
type rootProblem struct{ Path, Text string }

func (e rootProblem) Error() string { return e.Text }

// isRootError reports whether err is about a whole root, not a folder inside one.
func isRootError(err error) bool {
	var missing rootMissingError
	var problem rootProblem
	return errors.As(err, &missing) || errors.As(err, &problem)
}

// Find searches every root of cfg and returns the repos sorted by path,
// ignoring case. A folder that cannot be read is one error, and the search
// goes on. When ctx ends, what was found so far is returned with ctx's error.
func Find(ctx context.Context, cfg Config) ([]Repo, []error) {
	w := walker{ctx: ctx, cfg: cfg, seen: map[string]bool{}}
	for _, root := range cfg.Roots {
		if ctx.Err() != nil {
			break
		}
		// A root that is a link is followed, because the user named it.
		st, err := os.Stat(root)
		switch {
		case os.IsNotExist(err):
			w.errs = append(w.errs, rootMissingError{root})
			continue
		case err != nil:
			w.errs = append(w.errs, rootProblem{root, fmt.Sprintf("cannot read %s: %v", root, err)})
			continue
		case !st.IsDir():
			w.errs = append(w.errs, rootProblem{root, root + " is not a folder."})
			continue
		}
		w.walk(root, 0)
	}
	if err := ctx.Err(); err != nil {
		w.errs = append(w.errs, err)
	}
	sort.Slice(w.repos, func(i, j int) bool {
		return strings.ToLower(w.repos[i].Path) < strings.ToLower(w.repos[j].Path)
	})
	labelRepos(w.repos)
	return w.repos, w.errs
}

type walker struct {
	ctx   context.Context
	cfg   Config
	seen  map[string]bool // lower-case paths already listed
	repos []Repo
	errs  []error
}

func (w *walker) walk(dir string, depth int) {
	if w.ctx.Err() != nil {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		text := fmt.Sprintf("cannot read %s: %v", dir, err)
		if depth == 0 {
			w.errs = append(w.errs, rootProblem{dir, text})
		} else {
			w.errs = append(w.errs, errors.New(text))
		}
		return
	}
	hasGit := false
	for _, e := range entries {
		if strings.EqualFold(e.Name(), ".git") {
			hasGit = true
		}
	}
	if !hasGit && isBare(entries) {
		return // a bare repo has no work folder: do not list it or enter it
	}
	if hasGit {
		key := strings.ToLower(dir)
		if !w.seen[key] {
			w.seen[key] = true
			w.repos = append(w.repos, Repo{Name: folderName(dir), Path: dir})
		}
	}
	if depth >= w.cfg.MaxDepth {
		return
	}
	for _, e := range entries {
		if strings.EqualFold(e.Name(), ".git") || w.excluded(e.Name()) {
			continue
		}
		child := filepath.Join(dir, e.Name())
		if !w.isFolder(e, child) {
			continue
		}
		w.walk(child, depth+1)
	}
}

func (w *walker) excluded(name string) bool {
	for _, x := range w.cfg.Exclude {
		if strings.EqualFold(x, name) {
			return true
		}
	}
	return false
}

// isFolder reports whether to enter an entry. Links are not entered. Only a
// symlink or junction points elsewhere; other reparse points, such as OneDrive
// folders, are entered.
func (w *walker) isFolder(e fs.DirEntry, path string) bool {
	if e.Type()&(fs.ModeIrregular|fs.ModeSymlink) != 0 {
		tag, err := reparseTag(path)
		if err != nil || pointsElsewhere(tag) {
			return false
		}
	}
	return e.IsDir()
}

// isBare reports whether the entries look like the inside of a bare repo: a
// HEAD file and objects and refs folders.
func isBare(entries []fs.DirEntry) bool {
	var head, objects, refs bool
	for _, e := range entries {
		switch strings.ToLower(e.Name()) {
		case "head":
			head = !e.IsDir()
		case "objects":
			objects = e.IsDir()
		case "refs":
			refs = e.IsDir()
		}
	}
	return head && objects && refs
}

// folderName is the last part of a path. A drive root has no name, so it is
// shown as it is.
func folderName(path string) string {
	base := filepath.Base(path)
	if base == string(filepath.Separator) || base == "." || strings.HasSuffix(base, ":") {
		return path
	}
	return base
}

// labelRepos fills in Label: the name, and when two repos share a name, the
// name followed by as many parent folders as it takes to tell them apart.
func labelRepos(repos []Repo) {
	groups := map[string][]int{}
	for i := range repos {
		repos[i].Label = repos[i].Name
		k := strings.ToLower(repos[i].Name)
		groups[k] = append(groups[k], i)
	}
	for _, idx := range groups {
		if len(idx) < 2 {
			continue
		}
		for parents := 1; ; parents++ {
			seen := map[string]bool{}
			dup := false
			labels := make([]string, len(idx))
			for n, i := range idx {
				labels[n] = repos[i].Name + " (" + parentNames(repos[i].Path, parents) + ")"
				if k := strings.ToLower(labels[n]); seen[k] {
					dup = true
				} else {
					seen[k] = true
				}
			}
			if !dup || parents >= 64 {
				for n, i := range idx {
					repos[i].Label = labels[n]
				}
				break
			}
		}
	}
}

// parentNames returns up to n parent folder names of path, nearest first,
// joined with a backslash.
func parentNames(path string, n int) string {
	var names []string
	dir := filepath.Dir(path)
	for len(names) < n {
		name := folderName(dir)
		names = append(names, name)
		up := filepath.Dir(dir)
		if up == dir {
			break
		}
		dir = up
	}
	return strings.Join(names, `\`)
}
