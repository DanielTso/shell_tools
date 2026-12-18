package main

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"

	"golang.org/x/sys/windows"

	"github.com/DanielTso/shell_tools/internal/locks"
	"github.com/DanielTso/shell_tools/internal/nolink"
	"github.com/DanielTso/shell_tools/internal/winproc"
)

var (
	errNetwork  = errors.New("network paths are not supported")
	errNotFound = errors.New("path does not exist")
	errEmpty    = errors.New("the path is empty")
)

const onlineOnlyAttrs = windows.FILE_ATTRIBUTE_OFFLINE | windows.FILE_ATTRIBUTE_RECALL_ON_OPEN | windows.FILE_ATTRIBUTE_RECALL_ON_DATA_ACCESS

// driveType is a variable so that a test can pretend a drive is a network drive.
var driveType = func(root string) uint32 {
	p, err := windows.UTF16PtrFromString(root)
	if err != nil {
		return windows.DRIVE_UNKNOWN
	}
	return windows.GetDriveType(p)
}

// winSource reads the real machine.
type winSource struct {
	mu    sync.Mutex
	canon map[string]string // true paths of folders, by the text they were asked with
}

func newWinSource() *winSource { return &winSource{canon: map[string]string{}} }

// windowsDir returns the Windows folder, such as C:\Windows.
func windowsDir() string {
	d, err := windows.GetSystemWindowsDirectory()
	if err != nil {
		return `C:\Windows`
	}
	return d
}

// isNetworkPath says whether p is on the network, from its text and the type of
// its drive, without touching the path itself.
func isNetworkPath(p string) bool {
	if rest, ok := strings.CutPrefix(p, `\\?\`); ok {
		if len(rest) >= 4 && strings.EqualFold(rest[:4], `UNC\`) {
			return true
		}
		p = rest
	} else if strings.HasPrefix(p, `\\`) || strings.HasPrefix(p, "//") {
		return true // \\server\share, and device paths such as \\.\
	}
	if len(p) >= 2 && p[1] == ':' {
		return driveType(p[:2]+`\`) == windows.DRIVE_REMOTE
	}
	return false
}

// winFolder is a folder opened by handles. It owns one handle.
type winFolder struct{ n *winNode }

// OpenFolder opens path for listing. It is walked from its drive, each part
// relative to the one before and none followed. A link on the way is
// errBecameLink, and a part that is online-only is errBecameOnlineOnly: it is
// looked up and not opened. Only the folder itself stays open.
func (s *winSource) OpenFolder(path string) (Folder, error) {
	n, err := openFolderNode(path)
	if err != nil {
		return nil, err
	}
	return &winFolder{n: n}, nil
}

// openFolderNode walks path from its drive and returns the node of its last
// part, which has a handle. See OpenFolder.
func openFolderNode(path string) (*winNode, error) {
	rootText, parts, ok := splitRoot(path)
	if !ok {
		return nil, fmt.Errorf("not an absolute path: %s", path)
	}
	cur, err := winLinks{}.root(rootText)
	if err != nil {
		return nil, err
	}
	n := cur.(*winNode)
	for _, part := range parts {
		c, err := n.child(part)
		n.close()
		if err != nil {
			return nil, err
		}
		n = c.(*winNode)
		if err := n.notFolderError(); err != nil {
			n.close()
			return nil, err
		}
	}
	return n, nil
}

// Entries lists the folder through its own handle. A name is a link only when
// its reparse tag says it points elsewhere: other tags, such as those of cloud
// files, are ordinary files and folders.
func (d *winFolder) Entries() ([]Entry, error) {
	list, err := d.n.h.List()
	if err != nil {
		return nil, err
	}
	out := make([]Entry, 0, len(list))
	for _, e := range list {
		out = append(out, Entry{
			Name:       e.Name,
			Dir:        e.IsDir(),
			Link:       e.IsLink(),
			OnlineOnly: e.Attributes&onlineOnlyAttrs != 0,
		})
	}
	return out, nil
}

func (d *winFolder) Child(name string) (Folder, error) {
	c, err := d.n.child(name)
	if err != nil {
		return nil, err
	}
	n := c.(*winNode)
	if err := n.notFolderError(); err != nil {
		n.close()
		return nil, err
	}
	return &winFolder{n: n}, nil
}

func (d *winFolder) Close() { d.n.close() }

// States looks at files, which are all below root, without opening any of them.
// Each folder is opened once for the call, from root, and let go of before it
// returns. A file is looked up in the listing of its folder through that
// folder's handle, so an online-only file is never opened, and a folder that
// has become a link is found out and not entered.
func (s *winSource) States(root string, files []string) []FileState {
	out := make([]FileState, len(files))
	top, err := openFolderNode(root)
	if err != nil {
		st := fileUnreadable
		switch {
		case errors.Is(err, errBecameLink):
			st = fileLink
		case errors.Is(err, errBecameOnlineOnly):
			st = fileOnlineOnly
		}
		for i := range out {
			out[i] = st
		}
		return out
	}
	// folders holds every folder opened for this call, by its path below root. A
	// folder that could not be opened holds its state instead.
	type folder struct {
		n  *winNode
		st FileState
	}
	folders := map[string]*folder{"": {n: top}}
	defer func() {
		for _, f := range folders {
			if f.n != nil {
				f.n.close()
			}
		}
	}()
	var open func(parts []string) *folder
	open = func(parts []string) *folder {
		key := strings.ToLower(strings.Join(parts, `\`))
		if f, ok := folders[key]; ok {
			return f
		}
		f := &folder{}
		folders[key] = f
		parent := open(parts[:len(parts)-1])
		if parent.n == nil {
			f.st = parent.st
			return f
		}
		c, err := parent.n.child(parts[len(parts)-1])
		if err != nil {
			f.st = fileUnreadable
			if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) {
				f.st = fileGone
			}
			return f
		}
		n := c.(*winNode)
		switch nf := n.notFolderError(); {
		case errors.Is(nf, errBecameLink):
			f.st = fileLink
		case errors.Is(nf, errBecameOnlineOnly):
			f.st = fileOnlineOnly
		case nf != nil:
			f.st = fileUnreadable
		}
		if f.st != filePlain {
			n.close()
			return f
		}
		f.n = n
		return f
	}
	for i, file := range files {
		rel, ok := Inside(root, file)
		if !ok || rel == "." {
			out[i] = fileUnreadable
			continue
		}
		parts := strings.Split(rel, `\`)
		f := open(parts[:len(parts)-1])
		if f.n == nil {
			out[i] = f.st
			continue
		}
		e, err := f.n.h.Entry(parts[len(parts)-1])
		switch {
		case errors.Is(err, nolink.ErrNotFound):
			out[i] = fileGone
		case err != nil: // including a folder that answered for another name
			out[i] = fileUnreadable
		case e.IsLink():
			out[i] = fileLink
		case e.Attributes&onlineOnlyAttrs != 0:
			out[i] = fileOnlineOnly
		}
	}
	return out
}

func (s *winSource) Holders(files []string) ([]locks.Holder, error) { return locks.Holders(files) }

func (s *winSource) Processes() (Processes, error) {
	snap, err := winproc.Take()
	if err != nil {
		return nil, err
	}
	return snap, nil
}

// Exists says whether path exists, by looking it up in the listing of its folder
// through open handles. Only "not found" means no. A link or an online-only part
// on the way, a name that cannot be checked, or any other error means yes: a path
// that cannot be read is not claimed to be gone, and nothing is opened that
// could be a link or a file that is not on this PC.
func (s *winSource) Exists(path string) bool {
	rootText, parts, ok := splitRoot(path)
	if !ok {
		return true
	}
	cur, err := winLinks{}.root(rootText)
	if err != nil {
		// A drive that is not there is gone. Anything else about the drive is not known.
		return !(errors.Is(err, windows.ERROR_PATH_NOT_FOUND) || errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_INVALID_DRIVE))
	}
	defer func() { cur.close() }()
	for i, part := range parts {
		n := cur.(*winNode)
		if i == len(parts)-1 {
			_, err := n.h.Entry(part) // looked up, not opened
			return !errors.Is(err, nolink.ErrNotFound)
		}
		next, err := n.child(part)
		if err != nil {
			return !errors.Is(err, windows.ERROR_FILE_NOT_FOUND)
		}
		cur.close()
		cur = next
		if a, tag := cur.info(); nolink.IsLink(a, tag) || a&onlineOnlyAttrs != 0 {
			return true // it cannot be looked below, and it is not claimed to be gone
		}
	}
	return true
}

// Canonical returns the true path of a folder, or "" when it cannot be told. Windows keeps a process's working
// folder as it was typed: in any letter case, as a short name or through a
// junction. Network, online-only and unreadable folders come back as they were
// given, and network ones are not opened. The answers are kept by text.
func (s *winSource) Canonical(folder string) string {
	s.mu.Lock()
	v, ok := s.canon[folder]
	s.mu.Unlock()
	if ok {
		return v
	}
	v = trueFolder(folder)
	s.mu.Lock()
	s.canon[folder] = v
	s.mu.Unlock()
	return v
}

// networkFolder stands for a folder that is on the network. It is not a local
// path, so it is never inside a local target.
const networkFolder = `\\network\link-target`

func trueFolder(folder string) string { return canonicalFolder(realLinks, folder) }

// canonicalFolder tells where a working folder really is. Links are read, never
// followed by opening, so that a folder that leads to the network or to an
// online-only folder is not touched. It returns:
//   - the true path, in the ordinary case;
//   - the resolved path, without opening it, when a part is online-only;
//   - networkFolder, when a link leads to the network;
//   - "" when it cannot be told (a link to a device, a loop, a missing part, a
//     folder that cannot be read). The text it was given is never a substitute,
//     because it may lead anywhere.
func canonicalFolder(fs pathFS, folder string) string {
	if folder == "" {
		return ""
	}
	if isNetworkPath(folder) {
		return folder
	}
	r, err := resolveLinks(fs, folder)
	switch {
	case errors.Is(err, errNetwork):
		return networkFolder
	case err != nil:
		return ""
	case r.Online:
		return r.Path
	}
	final := r.True
	switch {
	case final == "":
		return r.Path // Windows could not say; no link is left in it, only the letter case may differ
	case isNetworkPath(final):
		return networkFolder
	}
	return final
}

// absolute makes arg an absolute path. A path that is already absolute on a
// drive, with or without \\?\ in front, is only cleaned: filepath.Abs asks
// Windows for the full name, and Windows drops a dot or a space at the end of a
// name, so report.txt. would become report.txt, another file. Only a relative
// path gets the working folder put in front, and then a name that ends in a dot
// or a space is taken by Windows as the name without it.
func absolute(arg string) (string, error) {
	p := strings.TrimPrefix(arg, `\\?\`)
	if isDrivePath(p) {
		return filepath.Clean(p), nil
	}
	abs, err := filepath.Abs(arg)
	if err != nil {
		return "", err
	}
	return strings.TrimPrefix(abs, `\\?\`), nil
}

// isDrivePath says whether p is X:\ or X:/ followed by anything.
func isDrivePath(p string) bool {
	return len(p) >= 3 && p[1] == ':' && (p[2] == '\\' || p[2] == '/') && (p[0]|0x20 >= 'a' && p[0]|0x20 <= 'z')
}

// ResolveTarget turns what was typed into a Target with a true absolute path.
// Network paths are refused before anything touches them. A file that is
// online-only is never opened.
func ResolveTarget(arg string) (Target, error) {
	arg = strings.TrimSuffix(arg, `"`) // a quoted path that ends in \ leaves a quote behind
	if strings.TrimSpace(arg) == "" {
		return Target{}, errEmpty
	}
	if isNetworkPath(arg) {
		return Target{}, fmt.Errorf("%w: %s", errNetwork, arg)
	}
	abs, err := absolute(arg)
	if err != nil {
		return Target{}, err
	}
	if isNetworkPath(abs) {
		return Target{}, fmt.Errorf("%w: %s", errNetwork, abs)
	}

	// Every link in the path is read, not followed, before anything is opened.
	r, err := resolveLinks(realLinks, abs)
	switch {
	case errors.Is(err, errNetwork), errors.Is(err, errLinkLoop), errors.Is(err, errLinkTarget):
		return Target{}, fmt.Errorf("%s: %w", abs, err)
	case errors.Is(err, windows.ERROR_FILE_NOT_FOUND), errors.Is(err, windows.ERROR_PATH_NOT_FOUND), errors.Is(err, windows.ERROR_INVALID_NAME):
		return Target{}, fmt.Errorf("%w: %s", errNotFound, abs)
	case err != nil:
		return Target{}, fmt.Errorf("cannot read %s: %w", abs, err)
	}
	if r.Online {
		// Nothing below an online-only part is looked at: the part itself is named in
		// full, as its folder lists it, and what came after it is kept as given.
		return Target{Path: r.Path, Folder: r.Folder(), OnlineOnly: true, Looked: r.Below}, nil
	}
	path := r.Path
	if r.True != "" { // the true path of the handle: letter case and short names made true
		if isNetworkPath(r.True) {
			return Target{}, fmt.Errorf("%w: %s", errNetwork, r.True)
		}
		path = r.True
	}
	t := Target{Path: path, Folder: r.Folder(), Looked: path}
	if !strings.EqualFold(path, r.Path) {
		// Windows gave the path through a mount point, which is a link. The walk
		// that was checked is r.Path, and it is what is looked at from here on.
		t.Walk, t.Looked = r.Path, r.Path
	}
	return t, nil
}

var _ Source = (*winSource)(nil)
