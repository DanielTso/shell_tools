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

// extended puts \\?\ in front of an absolute path, so that long paths work.
func extended(p string) string {
	switch {
	case strings.HasPrefix(p, `\\?\`):
		return p
	case strings.HasPrefix(p, `\\`):
		return `\\?\UNC\` + p[2:]
	case len(p) >= 3 && p[1] == ':' && p[2] == '\\':
		return `\\?\` + p
	}
	return p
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

// ReadDir lists a folder with the attributes that come with each name, so that
// no file has to be opened. A name is a link only when its reparse tag says
// symlink or junction: other tags, such as those of cloud files, are ordinary
// files and folders.
func (s *winSource) ReadDir(dir string) ([]Entry, error) {
	pattern, err := windows.UTF16PtrFromString(strings.TrimRight(extended(dir), `\`) + `\*`)
	if err != nil {
		return nil, err
	}
	var d windows.Win32finddata
	h, err := windows.FindFirstFile(pattern, &d)
	if err != nil {
		if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) {
			return nil, nil
		}
		return nil, err
	}
	defer windows.FindClose(h)
	var out []Entry
	for {
		name := windows.UTF16ToString(d.FileName[:])
		if name != "." && name != ".." {
			a := d.FileAttributes
			out = append(out, Entry{
				Name:       name,
				Dir:        a&windows.FILE_ATTRIBUTE_DIRECTORY != 0,
				Link:       a&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 && (d.Reserved0 == windows.IO_REPARSE_TAG_SYMLINK || d.Reserved0 == windows.IO_REPARSE_TAG_MOUNT_POINT),
				OnlineOnly: a&onlineOnlyAttrs != 0,
			})
		}
		if err := windows.FindNextFile(h, &d); err != nil {
			if errors.Is(err, windows.ERROR_NO_MORE_FILES) {
				return out, nil
			}
			return out, err
		}
	}
}

// attributes reads the attributes of path without opening it.
func attributes(path string) (uint32, error) {
	p, err := windows.UTF16PtrFromString(extended(path))
	if err != nil {
		return 0, err
	}
	return windows.GetFileAttributes(p)
}

// OnlineOnly says whether path is not on this PC. An error means false: the
// question is asked just before a check, and a vanished file is not asked about.
func (s *winSource) OnlineOnly(file string) bool {
	a, err := attributes(file)
	return err == nil && a&onlineOnlyAttrs != 0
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
	abs, err := filepath.Abs(arg)
	if err != nil {
		return Target{}, err
	}
	abs = strings.TrimPrefix(abs, `\\?\`)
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
	return Target{Path: path, Folder: r.Folder(), Looked: path}, nil
}

var _ Source = (*winSource)(nil)
