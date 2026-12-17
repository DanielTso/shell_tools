package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

// A symbolic link or junction in a path could lead to an online-only file, whose
// opening may download it, or to the network, which may hang. So a path is never
// opened to find out where it leads. It is read link by link instead: the name
// of each part is looked up, and a link is read for what it points to without
// following it. Only a path with no link left in it is opened afterwards.

// maxLinkHops is how many links are followed in one path before giving up.
const maxLinkHops = 8

var errLinkLoop = errors.New("too many links in the path, or a loop of links")

// pathFS is what resolveLinks needs from the file system.
type pathFS interface {
	// entry gives the attributes and the reparse tag of a name, without opening
	// what it may lead to. A link is described itself, and not followed.
	entry(path string) (attrs, tag uint32, err error)
	// readLink gives where a symbolic link or junction points, as stored, and
	// whether a symbolic link is relative.
	readLink(path string) (target string, relative bool, err error)
}

// linkResult is what resolveLinks found.
type linkResult struct {
	Path   string // the path with every link replaced
	Attrs  uint32 // the attributes of its last part, read on the way: nothing has to ask again
	Online bool   // a part is online-only, so nothing below it was looked at
	Below  string // when Online: that part itself. Path is Below and what came after it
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

func walkLinks(fs pathFS, path string, hops *int) (linkResult, error) {
	root, parts, ok := splitRoot(path)
	if !ok {
		return linkResult{}, fmt.Errorf("not an absolute path: %s", path)
	}
	cur, attrs := root, uint32(windows.FILE_ATTRIBUTE_DIRECTORY)
	for i, part := range parts {
		next := joinPath(cur, part)
		a, tag, err := fs.entry(next)
		if err != nil {
			return linkResult{}, err
		}
		if a&onlineOnlyAttrs != 0 {
			return linkResult{Path: joinPath(next, strings.Join(parts[i+1:], `\`)), Attrs: a, Online: true, Below: next}, nil
		}
		isLink := a&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 &&
			(tag == windows.IO_REPARSE_TAG_SYMLINK || tag == windows.IO_REPARSE_TAG_MOUNT_POINT)
		if !isLink {
			cur, attrs = next, a
			continue
		}
		if *hops++; *hops > maxLinkHops {
			return linkResult{}, fmt.Errorf("%w: %s", errLinkLoop, path)
		}
		raw, relative, err := fs.readLink(next)
		if err != nil {
			return linkResult{}, fmt.Errorf("read the link %s: %w", next, err)
		}
		target := linkTarget(raw, cur, relative)
		switch {
		case isNetworkPath(target):
			return linkResult{}, fmt.Errorf("%w: %s leads to %s", errNetwork, next, target)
		case !followable(target):
			return linkResult{}, fmt.Errorf("%w: %s leads to %s", errLinkTarget, next, target)
		}
		r, err := walkLinks(fs, target, hops)
		if err != nil {
			return linkResult{}, err
		}
		if r.Online {
			r.Path = joinPath(r.Path, strings.Join(parts[i+1:], `\`))
			return r, nil
		}
		cur, attrs = r.Path, r.Attrs
	}
	return linkResult{Path: cur, Attrs: attrs}, nil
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

// winLinks is the real file system.
type winLinks struct{}

var realLinks pathFS = winLinks{}

func (winLinks) entry(path string) (uint32, uint32, error) {
	p, err := windows.UTF16PtrFromString(extended(path))
	if err != nil {
		return 0, 0, err
	}
	var d windows.Win32finddata
	h, err := windows.FindFirstFile(p, &d)
	if err != nil {
		return 0, 0, err
	}
	windows.FindClose(h)
	return d.FileAttributes, d.Reserved0, nil
}

func (winLinks) readLink(path string) (string, bool, error) {
	p, err := windows.UTF16PtrFromString(extended(path))
	if err != nil {
		return "", false, err
	}
	// Opening with the reparse flag opens the link itself, not what it leads to,
	// and asking for attributes only gives no access to any content.
	h, err := windows.CreateFile(p, windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return "", false, err
	}
	defer windows.CloseHandle(h)
	buf := make([]byte, windows.MAXIMUM_REPARSE_DATA_BUFFER_SIZE)
	var n uint32
	if err := windows.DeviceIoControl(h, windows.FSCTL_GET_REPARSE_POINT, nil, 0, &buf[0], uint32(len(buf)), &n, nil); err != nil {
		return "", false, err
	}
	target, relative, ok := parseReparse(buf[:n])
	if !ok {
		return "", false, errors.New("not a symbolic link or junction")
	}
	return target, relative, nil
}
