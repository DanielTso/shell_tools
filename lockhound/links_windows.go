package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"

	"github.com/DanielTso/shell_tools/internal/nolink"
)

// A symbolic link or junction in a path could lead to an online-only file, whose
// opening may download it, or to the network, which may hang. So a path is never
// opened to find out where it leads. It is walked part by part instead: each
// part is looked up in the listing of the folder before it, which is open, and
// opened relative to that folder without following. A link is read from its own
// handle for what it points to. A part that is online-only is looked up and not
// opened. Nothing is ever opened a second time by its name.

// maxLinkHops is how many links are followed in one path before giving up.
const maxLinkHops = 8

var errLinkLoop = errors.New("too many links in the path, or a loop of links")

// pathFS opens the start of a walk.
type pathFS interface {
	// root opens a drive (C:\) or a volume (\\?\Volume{...}\) the ordinary way.
	root(root string) (pathNode, error)
}

// pathNode is one part of a path that has been looked at.
type pathNode interface {
	// child looks name up in this folder's own listing. A link is described
	// from its own handle and not followed. An online-only child is described
	// and not opened. Anything else is opened relative to this folder.
	child(name string) (pathNode, error)
	// name is the part's own long name, as its folder lists it. For a root, the
	// root text.
	name() string
	info() (attrs, tag uint32)
	// link gives where a link points, as stored. Only for a link.
	link() (target string, relative bool, err error)
	// truePath asks Windows for the path of the open handle. ok is false for a
	// link, for an online-only part, and when Windows cannot say.
	truePath() (path string, ok bool)
	// close lets go of the handle. It may be called twice.
	close()
}

// linkResult is what resolveLinks found.
type linkResult struct {
	Path   string // the path with every link replaced, in long names up to an online-only part
	Attrs  uint32 // the attributes of its last part, read on the way: nothing has to ask again
	Online bool   // a part is online-only, so nothing below it was looked at
	Below  string // when Online: that part itself. Path is Below and what came after it
	True   string // the true path from the handle of the last part; "" when it was not asked or not given
}

// Folder says whether the last part is a folder. It is not known for a path below an online-only part.
func (r linkResult) Folder() bool {
	return (!r.Online || r.Path == r.Below) && r.Attrs&windows.FILE_ATTRIBUTE_DIRECTORY != 0
}

// errLinkTarget is a link that leads somewhere that is not a plain drive path or
// a volume: a device path, GLOBALROOT, or anything else not understood.
var errLinkTarget = errors.New("a link leads somewhere that cannot be checked safely")

// resolveLinks returns path with every link replaced by the place it leads to,
// part by part, so that nothing it leads to has been opened. It stops at the
// first part that is online-only (or comes from one), because nothing below
// that can be looked at. A network target is refused with errNetwork, a target
// that is not a drive path or a volume with errLinkTarget, and a loop or a very
// long chain with errLinkLoop.
func resolveLinks(fs pathFS, path string) (linkResult, error) {
	hops := 0
	return walkLinks(fs, path, &hops)
}

// followable says whether a link target is one that is understood: a path on a
// drive letter, or on a volume by its name.
func followable(target string) bool {
	if len(target) >= 3 && target[1] == ':' && target[2] == '\\' &&
		(target[0]|0x20 >= 'a' && target[0]|0x20 <= 'z') {
		return true
	}
	return strings.HasPrefix(target, `\\?\Volume{`)
}

// walkLinks steps through path one open folder at a time. At each part the link
// test comes first: a link that also carries the offline mark is a link. Only a
// part that is not a link is tested for being online-only. At a link, what is
// left of the path is walked below the link's target.
func walkLinks(fs pathFS, path string, hops *int) (linkResult, error) {
	rootText, parts, ok := splitRoot(path)
	if !ok {
		return linkResult{}, fmt.Errorf("not an absolute path: %s", path)
	}
	if len(rootText) == 3 && rootText[1] == ':' {
		rootText = strings.ToUpper(rootText[:1]) + rootText[1:] // Windows writes a drive letter in upper case
	}
	cur, err := fs.root(rootText)
	if err != nil {
		return linkResult{}, err
	}
	defer func() { cur.close() }() // cur changes as the walk goes down
	curPath := rootText
	for i, part := range parts {
		next, err := cur.child(part)
		if err != nil {
			return linkResult{}, err
		}
		cur.close()
		cur = next
		a, tag := cur.info()
		nextPath := joinPath(curPath, cur.name())
		rest := strings.Join(parts[i+1:], `\`)
		switch {
		case nolink.IsLink(a, tag):
			if *hops++; *hops > maxLinkHops {
				return linkResult{}, fmt.Errorf("%w: %s", errLinkLoop, path)
			}
			raw, relative, err := cur.link()
			if err != nil {
				return linkResult{}, fmt.Errorf("read the link %s: %w", nextPath, err)
			}
			target := linkTarget(raw, curPath, relative)
			switch {
			case isNetworkPath(target):
				return linkResult{}, fmt.Errorf("%w: %s leads to %s", errNetwork, nextPath, target)
			case !followable(target):
				return linkResult{}, fmt.Errorf("%w: %s leads to %s", errLinkTarget, nextPath, target)
			}
			cur.close()
			return walkLinks(fs, joinPath(target, rest), hops)
		case a&onlineOnlyAttrs != 0:
			return linkResult{Path: joinPath(nextPath, rest), Attrs: a, Online: true, Below: nextPath}, nil
		}
		curPath = nextPath
	}
	attrs, _ := cur.info()
	r := linkResult{Path: curPath, Attrs: attrs}
	if p, ok := cur.truePath(); ok {
		r.True = p
	}
	return r, nil
}

// splitRoot cuts an absolute path into its root (C:\ or \\?\Volume{...}\) and
// the names below it.
func splitRoot(p string) (root string, parts []string, ok bool) {
	p = strings.ReplaceAll(p, "/", `\`)
	names := func(s string) []string {
		var out []string
		for _, n := range strings.Split(s, `\`) {
			if n != "" {
				out = append(out, n)
			}
		}
		return out
	}
	if rest, found := strings.CutPrefix(p, `\\?\`); found {
		if len(rest) >= 2 && rest[1] == ':' {
			p = rest
		} else {
			all := names(rest)
			if len(all) == 0 {
				return "", nil, false
			}
			return `\\?\` + all[0] + `\`, all[1:], true
		}
	}
	if len(p) >= 2 && p[1] == ':' {
		return p[:2] + `\`, names(p[2:]), true
	}
	return "", nil, false
}

// joinPath puts name below dir. An empty name gives dir itself, without a trailing backslash unless it is a root.
func joinPath(dir, name string) string {
	switch {
	case name == "":
		return dir
	case strings.HasSuffix(dir, `\`):
		return dir + name
	}
	return dir + `\` + name
}

// linkTarget turns the target stored in a link into a normal path. base is the
// folder that holds the link, which a relative symbolic link starts from.
func linkTarget(raw, base string, relative bool) string {
	switch {
	case strings.HasPrefix(raw, `\??\UNC\`):
		return `\\` + raw[len(`\??\UNC\`):]
	case strings.HasPrefix(raw, `\\?\UNC\`):
		return `\\` + raw[len(`\\?\UNC\`):]
	case strings.HasPrefix(raw, `\??\`):
		raw = raw[len(`\??\`):]
		if len(raw) < 2 || raw[1] != ':' {
			return `\\?\` + raw // a volume by its name
		}
	case strings.HasPrefix(raw, `\\?\`):
		if rest := raw[len(`\\?\`):]; len(rest) >= 2 && rest[1] == ':' {
			raw = rest
		}
	}
	if !relative || (len(raw) >= 2 && raw[1] == ':') || strings.HasPrefix(raw, `\\`) {
		return raw
	}
	if strings.HasPrefix(raw, `\`) { // rooted on the drive of the link
		if len(base) >= 2 && base[1] == ':' {
			return base[:2] + raw
		}
		return raw
	}
	return filepath.Join(base, raw)
}

// parseReparse reads the target out of the data of a symbolic link or junction.
// Other kinds of reparse point, and data that does not fit, give ok false.
func parseReparse(buf []byte) (target string, relative, ok bool) {
	if len(buf) < 16 {
		return "", false, false
	}
	hdr := 16 // a junction: the names follow the four offsets
	switch binary.LittleEndian.Uint32(buf) {
	case windows.IO_REPARSE_TAG_MOUNT_POINT:
	case windows.IO_REPARSE_TAG_SYMLINK:
		hdr = 20 // a symbolic link has flags after the offsets
		if len(buf) < hdr {
			return "", false, false
		}
		relative = binary.LittleEndian.Uint32(buf[16:])&1 != 0 // SYMLINK_FLAG_RELATIVE
	default:
		return "", false, false
	}
	off := int(binary.LittleEndian.Uint16(buf[8:]))
	n := int(binary.LittleEndian.Uint16(buf[10:]))
	start := hdr + off
	if n%2 != 0 || start+n > len(buf) {
		return "", false, false
	}
	u := make([]uint16, n/2)
	for i := range u {
		u[i] = binary.LittleEndian.Uint16(buf[start+2*i:])
	}
	return windows.UTF16ToString(u), relative, true
}

// onHandleOpen is called with the path of every part winLinks is about to open
// for real, other than a link, which is only read from a handle to itself. A
// test sets it to see that nothing online-only is opened.
var onHandleOpen = func(path string) {}

// winLinks is the real file system, through nolink.
type winLinks struct{}

var realLinks pathFS = winLinks{}

func (winLinks) root(root string) (pathNode, error) {
	onHandleOpen(root)
	h, err := nolink.OpenBase(root)
	if err != nil {
		return nil, linkErr(err)
	}
	info, err := h.Info()
	if err != nil {
		h.Close()
		return nil, err
	}
	return &winNode{h: h, nm: root, path: root, attrs: info.Attributes, tag: info.Tag}, nil
}

// linkErr words nolink's errors the way ResolveTarget knows them. ErrNameMismatch
// is not among them: a folder that answered for another name could not be read,
// and that is not "it does not exist".
func linkErr(err error) error {
	switch {
	case errors.Is(err, nolink.ErrNotFound):
		return windows.ERROR_FILE_NOT_FOUND
	case errors.Is(err, nolink.ErrBadName):
		return windows.ERROR_INVALID_NAME
	}
	return err
}

// winNode is a part of a path. It owns a handle, except for an online-only part
// and for a link, which are described and not opened.
type winNode struct {
	h      *nolink.Handle
	nm     string // the long name
	path   string // as walked, for onHandleOpen
	attrs  uint32
	tag    uint32
	linked *nolink.LinkError
}

func (n *winNode) name() string { return n.nm }

func (n *winNode) info() (uint32, uint32) { return n.attrs, n.tag }

func (n *winNode) child(name string) (pathNode, error) {
	if n.h == nil {
		return nil, fmt.Errorf("%s has no open handle to look inside", n.path)
	}
	e, err := n.h.Entry(name)
	if err != nil {
		return nil, linkErr(err)
	}
	path := joinPath(n.path, e.Name)
	if !e.IsLink() && e.Attributes&onlineOnlyAttrs != 0 {
		return &winNode{nm: e.Name, path: path, attrs: e.Attributes, tag: e.Tag}, nil
	}
	access := nolink.Look // attributes only: a file that somebody holds alone can still be looked at
	if e.IsDir() && !e.IsLink() {
		access = nolink.Read
	}
	if !e.IsLink() {
		onHandleOpen(path) // a link is only read, from a handle to itself
	}
	h, err := n.h.Open(access, e.Name)
	var le *nolink.LinkError
	if errors.As(err, &le) {
		return &winNode{nm: e.Name, path: path, attrs: le.Attributes, tag: le.Tag, linked: le}, nil
	}
	if err != nil {
		return nil, linkErr(err)
	}
	info, err := h.Info()
	if err != nil {
		h.Close()
		return nil, err
	}
	return &winNode{h: h, nm: e.Name, path: path, attrs: info.Attributes, tag: info.Tag}, nil
}

func (n *winNode) link() (string, bool, error) {
	if n.linked == nil {
		return "", false, errors.New("not a symbolic link or junction")
	}
	if n.linked.TargetErr != nil {
		return "", false, n.linked.TargetErr
	}
	return n.linked.Target, n.linked.Relative, nil
}

func (n *winNode) truePath() (string, bool) {
	if n.h == nil {
		return "", false
	}
	p, err := n.h.FinalPath()
	return p, err == nil && p != ""
}

// notFolderError says why n cannot be listed as a folder, or is nil when it can:
// it is a link, it is online-only, or it is not a folder.
func (n *winNode) notFolderError() error {
	switch {
	case nolink.IsLink(n.attrs, n.tag):
		return errBecameLink
	case n.attrs&onlineOnlyAttrs != 0:
		return errBecameOnlineOnly
	case n.attrs&windows.FILE_ATTRIBUTE_DIRECTORY == 0:
		return fmt.Errorf("%s is not a folder", n.path)
	}
	return nil
}

func (n *winNode) close() {
	if n.h != nil {
		n.h.Close()
		n.h = nil
	}
}
