package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"golang.org/x/sys/windows"

	"github.com/DanielTso/shell_tools/internal/nolink"
)

// winFS is repoFS on top of internal/nolink. Every method opens the base with
// nolink.OpenBase, walks to the path one part at a time without following a link,
// and closes what it opened before it returns.
//
// roots are the folders the user configured. They, and the drive, are the only
// places that are opened the ordinary way, because the user chose them. A repo
// is below a root, so its own folder is walked to like anything else: one that
// is swapped for a link after the search found it is seen, not followed.
type winFS struct {
	repo  string
	roots []string
}

func newWinFS(repo string, roots []string) *winFS { return &winFS{repo: repo, roots: roots} }

// baseFor says where a no-link walk to path starts, and which parts come after.
// The base is the longest configured root that holds path, else the drive. Paths
// are compared by whole parts, without case. A path that is not a drive path is
// an error: nothing is opened by it.
//
// repo is not used: the folder of the repo was made by whoever gave it to the
// user, so it is never the place a walk starts.
func baseFor(path, repo string, roots []string) (base string, parts []string, err error) {
	if len(path) < 3 || !isLetterByte(path[0]) || path[1] != ':' || path[2] != '\\' {
		return "", nil, fmt.Errorf("%s is not a drive path", cutText(path))
	}
	base = path[:3]
	for _, r := range roots {
		r = strings.TrimRight(r, `\`)
		if len(r) >= 2 && isLetterByte(r[0]) && r[1] == ':' && isInside(path, r) && len(r)+1 > len(base) {
			base = r
		}
	}
	rest := ""
	if len(path) > len(base) {
		rest = strings.TrimLeft(path[len(base):], `\`)
	}
	for _, p := range strings.Split(rest, `\`) {
		if p != "" {
			parts = append(parts, p)
		}
	}
	if len(base) == 2 {
		base += `\`
	}
	return base, parts, nil
}

// open walks to path with access. A path that is the base itself comes back as
// the base's own handle. The caller closes the handle.
func (w *winFS) open(path string, access nolink.Access) (*nolink.Handle, error) {
	base, parts, err := baseFor(path, w.repo, w.roots)
	if err != nil {
		return nil, err
	}
	b, err := nolink.OpenBase(base)
	if err != nil {
		return nil, err
	}
	if len(parts) == 0 {
		return b, nil
	}
	defer b.Close()
	return b.Open(access, parts...)
}

// onWay turns a link met on the way into the error the rules know. The path is
// the link's own.
func onWay(err error, path string) (linkOnWayError, bool) {
	var le *nolink.LinkError
	if errors.As(err, &le) {
		p := le.Path
		if p == "" {
			p = path
		}
		return linkOnWayError{Path: p}, true
	}
	return linkOnWayError{}, false
}

func (w *winFS) Look(path string) (entryInfo, error) {
	h, err := w.open(path, nolink.Look)
	if err != nil {
		var le *nolink.LinkError
		switch {
		case errors.Is(err, nolink.ErrNotFound):
			return entryInfo{Kind: kindMissing}, nil
		case errors.As(err, &le) && w.isLastPart(path, le):
			info := entryInfo{Kind: kindLink, Dir: le.Attributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0, Relative: le.Relative}
			if le.TargetErr == nil {
				info.Target = le.Target
			}
			return info, nil
		}
		if ow, ok := onWay(err, path); ok {
			return entryInfo{}, ow
		}
		return entryInfo{}, err
	}
	defer h.Close()
	info, err := h.Info()
	if err != nil {
		return entryInfo{}, err
	}
	kind := kindFile
	if info.Attributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0 {
		kind = kindFolder
	}
	return entryInfo{Kind: kind, Size: info.Size, ModTime: info.ModTime}, nil
}

// isLastPart reports whether the link a LinkError names is the last part of path.
func (w *winFS) isLastPart(path string, le *nolink.LinkError) bool {
	_, parts, err := baseFor(path, w.repo, w.roots)
	return err == nil && le.Index == len(parts)-1
}

func (w *winFS) Read(path string, max int64) ([]byte, error) {
	h, err := w.open(path, nolink.Read)
	if err != nil {
		if errors.Is(err, nolink.ErrNotFound) {
			return nil, errAbsent
		}
		if ow, ok := onWay(err, path); ok {
			return nil, ow
		}
		return nil, err
	}
	defer h.Close()
	info, err := h.Info()
	if err != nil {
		return nil, err
	}
	if info.Attributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0 {
		return nil, errNotFile
	}
	data, err := h.ReadAll(max)
	if errors.Is(err, nolink.ErrTooLong) {
		return nil, errTooLong
	}
	return data, err
}

func (w *winFS) Walk(ctx context.Context, dir string, visit func(rel string, e dirEntry) bool) error {
	h, err := w.open(dir, nolink.Read)
	if err != nil {
		if errors.Is(err, nolink.ErrNotFound) {
			return errAbsent
		}
		if ow, ok := onWay(err, dir); ok {
			return ow
		}
		return err
	}
	defer h.Close()
	err = h.Walk(ctx, func(rel string, e nolink.Entry) bool {
		kind := kindFile
		switch {
		case e.IsLink():
			kind = kindLink
		case e.IsDir():
			kind = kindFolder
		}
		return visit(rel, dirEntry{Name: e.Name, Kind: kind, Dir: e.IsDir()})
	})
	if err != nil {
		if ow, ok := onWay(err, dir); ok {
			return ow
		}
	}
	return err
}

func (w *winFS) Hold(path string) (io.Closer, error) {
	h, err := w.open(path, nolink.Hold)
	if err != nil {
		if errors.Is(err, nolink.ErrNotFound) {
			return nil, errAbsent
		}
		if ow, ok := onWay(err, path); ok {
			return nil, ow
		}
		return nil, err
	}
	info, err := h.Info()
	if err == nil && info.Attributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0 {
		err = errNotFile
	}
	if err != nil {
		h.Close()
		return nil, err
	}
	return h, nil
}

func (w *winFS) TruePath(path string) (string, error) {
	h, err := w.open(path, nolink.Look)
	if err != nil {
		if ow, ok := onWay(err, path); ok {
			return "", ow
		}
		return "", err
	}
	defer h.Close()
	return h.FinalPath()
}
