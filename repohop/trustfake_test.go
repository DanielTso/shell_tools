package main

import (
	"context"
	"io"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// fakeNode is one thing in a fakeFS.
type fakeNode struct {
	kind     entryKind
	content  string
	size     int64 // when not 0, the size to report and to test against limits
	mod      time.Time
	target   string
	relative bool
	dir      bool // for a link: it is a link to a folder
}

// fakeFS is a repoFS made of a map. Paths are absolute and compared without case.
// It records every path it is asked about, so that a test can say that nothing
// at or below a place was touched.
type fakeFS struct {
	mu      sync.Mutex
	nodes   map[string]*fakeNode
	names   map[string]string // lower-case path -> the path as given
	touched []string          // lower-case paths given to Look, Read, Walk, Hold, TruePath
	visited []string          // lower-case paths that Walk showed to its visit function
	reads   map[string]int
	held    map[string]int
	onRead  func(path string, n int) // called before the n-th Read of a path, from 1
	onHold  func(path string)        // called before each Hold
	trueOf  map[string]string
	walks   map[string]int
}

func newFakeFS() *fakeFS {
	return &fakeFS{nodes: map[string]*fakeNode{}, names: map[string]string{}, reads: map[string]int{},
		held: map[string]int{}, trueOf: map[string]string{}, walks: map[string]int{}}
}

func fkey(p string) string { return strings.ToLower(filepath.Clean(strings.ReplaceAll(p, "/", `\`))) }

func fparent(key string) string {
	d := filepath.Dir(key)
	if d == key {
		return ""
	}
	return d
}

func (f *fakeFS) put(path string, n *fakeNode) {
	k := fkey(path)
	for p := fparent(k); p != "" && len(p) > 3; p = fparent(p) {
		if _, ok := f.nodes[p]; !ok {
			f.nodes[p] = &fakeNode{kind: kindFolder}
			f.names[p] = p
		}
	}
	f.nodes[k] = n
	f.names[k] = filepath.Clean(path)
}

func (f *fakeFS) file(path, content string) { f.put(path, &fakeNode{kind: kindFile, content: content}) }
func (f *fakeFS) folder(path string)        { f.put(path, &fakeNode{kind: kindFolder}) }
func (f *fakeFS) link(path, target string, relative, dir bool) {
	f.put(path, &fakeNode{kind: kindLink, target: target, relative: relative, dir: dir})
}

// bigFile makes a file that reports a size without holding the bytes.
func (f *fakeFS) bigFile(path string, size int64) {
	f.put(path, &fakeNode{kind: kindFile, content: "x", size: size})
}

func (f *fakeFS) remove(path string) {
	k := fkey(path)
	for key := range f.nodes {
		if key == k || strings.HasPrefix(key, k+`\`) {
			delete(f.nodes, key)
		}
	}
}

// plainRepo makes an ordinary repo: a .git folder with HEAD, config, objects and refs.
func (f *fakeFS) plainRepo(repo string) {
	g := repo + `\.git`
	f.file(g+`\HEAD`, "ref: refs/heads/main\n")
	f.file(g+`\config`, "[core]\n\trepositoryformatversion = 0\n")
	f.folder(g + `\objects`)
	f.folder(g + `\refs`)
}

func (f *fakeFS) touch(path string) {
	f.touched = append(f.touched, fkey(path))
}

// touchedBelow reports whether path, or anything below it, was asked about.
func (f *fakeFS) touchedBelow(path string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	k := fkey(path)
	for _, t := range f.touched {
		if t == k || strings.HasPrefix(t, k+`\`) {
			return true
		}
	}
	return false
}

// visitedBelow reports whether Walk showed anything below path (not path itself).
func (f *fakeFS) visitedBelow(path string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	k := fkey(path) + `\`
	for _, t := range f.visited {
		if strings.HasPrefix(t, k) {
			return true
		}
	}
	return false
}

func (f *fakeFS) touchedAnything() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.touched) > 0
}

// step walks the parts before the last one of path. It reports a link on the
// way, or that something is missing there.
func (f *fakeFS) step(path string) (link string, missing bool) {
	k := fkey(path)
	var chain []string
	for p := fparent(k); p != "" && len(p) > 3; p = fparent(p) {
		chain = append([]string{p}, chain...)
	}
	for _, p := range chain {
		n := f.nodes[p]
		switch {
		case n == nil || n.kind == kindFile:
			return "", true
		case n.kind == kindLink:
			return f.names[p], false
		}
	}
	return "", false
}

func (f *fakeFS) Look(path string) (entryInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.touch(path)
	if link, missing := f.step(path); link != "" {
		return entryInfo{}, linkOnWayError{Path: link}
	} else if missing {
		return entryInfo{Kind: kindMissing}, nil
	}
	if k := fkey(path); len(k) <= 3 {
		return entryInfo{Kind: kindFolder}, nil
	}
	n := f.nodes[fkey(path)]
	if n == nil {
		return entryInfo{Kind: kindMissing}, nil
	}
	size := int64(len(n.content))
	if n.size != 0 {
		size = n.size
	}
	return entryInfo{Kind: n.kind, Dir: n.dir, Size: size, ModTime: n.mod, Target: n.target, Relative: n.relative}, nil
}

func (f *fakeFS) Read(path string, max int64) ([]byte, error) {
	f.mu.Lock()
	f.touch(path)
	k := fkey(path)
	f.reads[k]++
	n := f.reads[k]
	hook := f.onRead
	f.mu.Unlock()
	if hook != nil {
		hook(path, n)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if link, missing := f.step(path); link != "" {
		return nil, linkOnWayError{Path: link}
	} else if missing {
		return nil, errAbsent
	}
	node := f.nodes[k]
	switch {
	case node == nil:
		return nil, errAbsent
	case node.kind == kindLink:
		return nil, linkOnWayError{Path: f.names[k]}
	case node.kind != kindFile:
		return nil, errNotFile
	}
	size := int64(len(node.content))
	if node.size != 0 {
		size = node.size
	}
	if size > max {
		return nil, errTooLong
	}
	return []byte(node.content), nil
}

func (f *fakeFS) Walk(ctx context.Context, dir string, visit func(rel string, e dirEntry) bool) error {
	f.mu.Lock()
	f.touch(dir)
	f.walks[fkey(dir)]++
	if link, missing := f.step(dir); link != "" {
		f.mu.Unlock()
		return linkOnWayError{Path: link}
	} else if missing {
		f.mu.Unlock()
		return errAbsent
	}
	root := fkey(dir)
	if len(root) > 3 {
		n := f.nodes[root]
		if n == nil {
			f.mu.Unlock()
			return errAbsent
		}
		if n.kind == kindLink {
			f.mu.Unlock()
			return linkOnWayError{Path: f.names[root]}
		}
	}
	f.mu.Unlock()
	return f.walkDir(ctx, root, "", visit)
}

func (f *fakeFS) children(dirKey string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for k := range f.nodes {
		if fparent(k) == dirKey {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

func (f *fakeFS) walkDir(ctx context.Context, dirKey, rel string, visit func(string, dirEntry) bool) error {
	var enter []string
	for _, k := range f.children(dirKey) {
		if err := ctx.Err(); err != nil {
			return err
		}
		f.mu.Lock()
		n := f.nodes[k]
		name := filepath.Base(f.names[k])
		f.visited = append(f.visited, k)
		f.mu.Unlock()
		e := dirEntry{Name: name, Kind: n.kind, Dir: n.kind == kindFolder || n.kind == kindLink && n.dir}
		childRel := name
		if rel != "" {
			childRel = rel + `\` + name
		}
		if visit(childRel, e) && n.kind == kindFolder {
			enter = append(enter, k)
		}
	}
	for _, k := range enter {
		if err := f.walkDir(ctx, k, rel2(rel, filepath.Base(f.names[k])), visit); err != nil {
			return err
		}
	}
	return nil
}

func rel2(rel, name string) string {
	if rel == "" {
		return name
	}
	return rel + `\` + name
}

type fakeCloser struct {
	f *fakeFS
	k string
}

func (c fakeCloser) Close() error {
	c.f.mu.Lock()
	c.f.held[c.k]--
	c.f.mu.Unlock()
	return nil
}

func (f *fakeFS) Hold(path string) (io.Closer, error) {
	f.mu.Lock()
	hook := f.onHold
	f.mu.Unlock()
	if hook != nil {
		hook(path)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.touch(path)
	if link, missing := f.step(path); link != "" {
		return nil, linkOnWayError{Path: link}
	} else if missing {
		return nil, errAbsent
	}
	n := f.nodes[fkey(path)]
	switch {
	case n == nil:
		return nil, errAbsent
	case n.kind == kindLink:
		return nil, linkOnWayError{Path: path}
	case n.kind != kindFile:
		return nil, errNotFile
	}
	f.held[fkey(path)]++
	return fakeCloser{f, fkey(path)}, nil
}

func (f *fakeFS) TruePath(path string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.touch(path)
	if t, ok := f.trueOf[fkey(path)]; ok {
		return t, nil
	}
	return path, nil
}

func (f *fakeFS) holds() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.held {
		n += c
	}
	return n
}
