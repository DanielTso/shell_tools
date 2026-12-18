package nolink

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"
	"unsafe"

	"golang.org/x/sys/windows"
)

// NT constants that x/sys does not name.
const (
	objCaseInsensitive        = 0x40
	fileOpen                  = 1
	fileOpenReparsePoint      = 0x00200000
	fileSynchronousIoNonalert = 0x20

	fileReadData       = 0x1
	fileReadAttributes = 0x80
	synchronize        = 0x100000

	statusNoMoreFiles = 0x80000006
	statusNoSuchFile  = 0xC000000F

	fileAttributeTagInfo                = 9  // FileAttributeTagInfo
	fileFullDirectoryInfo               = 14 // FileFullDirectoryInfo
	fileFullDirectoryRestartInfo        = 15 // FileFullDirectoryRestartInfo
	fileBothDirectoryInformation        = 3  // the same, with the short name
	bothRecordHeader                    = 94 // bytes before the long name in that record
	fileFullDirectoryInformation        = 2  // the same record, for NtQueryDirectoryFile
	dirRecordHeader                     = 68 // bytes before the name in that record
	listBufferWords                     = 16384
	entryBufferWords                    = 128
	reparseBufferSize                   = 16 * 1024
	maxNameUnits                        = 255
	maxReadChunk                        = 32 * 1024
	ioReparseTagMountPoint       uint32 = 0xA0000003
	ioReparseTagSymlink          uint32 = 0xA000000C
)

var (
	ntdll                    = windows.NewLazySystemDLL("ntdll.dll")
	procNtQueryDirectoryFile = ntdll.NewProc("NtQueryDirectoryFile")
)

var errClosed = errors.New("nolink: the handle is closed")

// Handle is an open file or folder. No link was followed to reach it, except in
// the path given to OpenBase. A Handle is not safe for use by two goroutines.
type Handle struct {
	h       windows.Handle
	path    string
	queried bool // the folder was asked a question: NtQueryDirectoryFile may now keep a filter on it
}

// OpenBase opens a folder the ordinary way. Links in path are followed, also in
// the path itself: the caller trusts it, so give it only a drive, a volume, or
// a path the user typed. path is a drive path (C:\dev, C:\) or a volume root
// (\\?\Volume{...}\), also with \\?\ in front of the drive. A drive path gets
// \\?\ in front, so names are taken as written. Nothing else is taken: a
// network path, \\?\UNC\, \\?\Global\, \\?\GLOBALROOT\, a device path and a
// relative path are refused. It is opened like Read.
func OpenBase(path string) (*Handle, error) {
	p, shown, err := baseText(path)
	if err != nil {
		return nil, err
	}
	w, err := windows.UTF16PtrFromString(p)
	if err != nil {
		return nil, fmt.Errorf("nolink: %q: %w", path, err)
	}
	hnd, err := windows.CreateFile(w, fileReadData|fileReadAttributes|synchronize,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	h := &Handle{h: hnd, path: shown}
	attrs, _, err := h.attrTag()
	if err == nil && attrs&fileAttributeDirectory == 0 {
		err = errors.New("not a folder")
	}
	if err != nil {
		h.Close()
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return h, nil
}

// baseText is the text rule of OpenBase, apart from the disk. full is what to
// open, shown is the path for messages. Only X:\..., \\?\X:\... and
// \\?\Volume{GUID}\... pass.
func baseText(path string) (full, shown string, err error) {
	bad := fmt.Errorf("nolink: %q is not a drive path or a volume", path)
	p := strings.ReplaceAll(path, "/", `\`)
	if strings.ContainsAny(p, "\x00") {
		return "", "", bad
	}
	switch {
	case strings.HasPrefix(p, `\\?\`):
		rest := p[len(`\\?\`):]
		if !driveRest(rest) && !volumeRest(rest) {
			return "", "", bad
		}
		return p, p, nil
	case driveRest(p):
		c := filepath.Clean(p)
		return `\\?\` + c, c, nil
	}
	return "", "", bad
}

// driveRest: a letter, ":\", and then no other colon.
func driveRest(s string) bool {
	return len(s) >= 3 && isLetter(s[0]) && s[1] == ':' && s[2] == '\\' && !strings.Contains(s[3:], ":")
}

// volumeRest: Volume{GUID}\ and then no colon.
func volumeRest(s string) bool {
	const head, guid = "Volume{", "00000000-0000-0000-0000-000000000000"
	if len(s) < len(head)+len(guid)+2 || !strings.EqualFold(s[:len(head)], head) {
		return false
	}
	g := s[len(head) : len(head)+len(guid)]
	for i := 0; i < len(g); i++ {
		switch c := g[i]; {
		case i == 8 || i == 13 || i == 18 || i == 23:
			if c != '-' {
				return false
			}
		case !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'):
			return false
		}
	}
	return s[len(head)+len(guid):len(head)+len(guid)+2] == `}\` && !strings.Contains(s[len(head)+len(guid)+2:], ":")
}

// afterListBuffer is for tests: listEach calls it after each buffer it has read.
var afterListBuffer func()

// afterEntryQuery is for tests: Entry calls it with the answer buffer after
// each query, and may change the answer.
var afterEntryQuery func(answer []byte)

// matchName says whether an answer, with the entry's long and short names, is
// for the name asked: the long name or the short 8.3 name, in any letter case.
// Anything else is ErrNameMismatch, also when Windows cannot compare.
func matchName(long, short, asked []uint16) error {
	if len(asked) == 0 || len(long) == 0 {
		return ErrNameMismatch
	}
	if len(long) == len(asked) {
		same := true
		for i := range long {
			if long[i] != asked[i] {
				same = false
				break
			}
		}
		if same {
			return nil // the common case, with no call to Windows
		}
	}
	eq, ok := sameName(long, asked)
	if !ok {
		return ErrNameMismatch
	}
	if eq {
		return nil
	}
	if len(short) > 0 {
		if eq, ok := sameName(short, asked); ok && eq {
			return nil
		}
	}
	return ErrNameMismatch
}

func isLetter(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }

// validName reports whether name is one plain part: not empty, not "." or "..",
// valid UTF-8, at most 255 UTF-16 units, and none of \ / : * ? < > " or a NUL.
func validName(name string) bool {
	if name == "" || name == "." || name == ".." || !utf8.ValidString(name) {
		return false
	}
	units := 0 // a name is at most 255 UTF-16 units, which also keeps its length inside a uint16
	for _, r := range name {
		units++
		if r >= 0x10000 {
			units++
		}
	}
	if units > maxNameUnits {
		return false
	}
	return !strings.ContainsAny(name, "\\/:*?<>\"\x00")
}

func joinPath(dir, name string) string {
	if strings.HasSuffix(dir, `\`) {
		return dir + name
	}
	return dir + `\` + name
}

// ntError turns the status of an NT call into an error that errors.Is can match
// against the Windows error numbers.
func ntError(path string, err error) error {
	s, ok := err.(windows.NTStatus)
	if !ok {
		return fmt.Errorf("%s: %w", path, err)
	}
	if errno := s.Errno(); errno != windows.ERROR_MR_MID_NOT_FOUND {
		return fmt.Errorf("%s: %w", path, errno)
	}
	return fmt.Errorf("%s: NTSTATUS %#x", path, uint32(s))
}

func (h *Handle) live() error {
	if h == nil || h.h == 0 {
		return errClosed
	}
	return nil
}

// Open walks parts below h. See the package comment: a part that is a link gives
// a *LinkError and nothing behind it is touched. Every handle of a part before
// the last is closed before Open returns. The last part is opened for access.
func (h *Handle) Open(access Access, parts ...string) (*Handle, error) {
	if err := h.live(); err != nil {
		return nil, err
	}
	if len(parts) == 0 {
		return nil, errors.New("nolink: no part to open")
	}
	cur := h
	for i, name := range parts {
		next, err := cur.step(name, i, i == len(parts)-1, access)
		if cur != h {
			cur.Close()
		}
		if err != nil {
			return nil, err
		}
		cur = next
	}
	return cur, nil
}

// step looks name up in cur's listing and opens it, for part number index.
func (h *Handle) step(name string, index int, last bool, access Access) (*Handle, error) {
	if !validName(name) {
		return nil, ErrBadName
	}
	e, n16, err := h.lookup(name)
	if err != nil {
		return nil, err
	}
	// what is opened is the entry's own long name, exactly what was looked at
	childPath := joinPath(h.path, e.Name)
	if e.IsLink() {
		return nil, h.linkErrorOf(n16, childPath, index, e)
	}
	if !last && !e.IsDir() {
		return nil, ErrNotFound
	}
	if !last {
		access = Read
	}
	return h.openOne(n16, childPath, childPath, index, access)
}

func utf16Name(name string) []uint16 {
	u, _ := windows.UTF16FromString(name) // a valid name has no NUL
	return u[:len(u)-1]
}

// rawOpen opens one name relative to h, without following a link.
func (h *Handle) rawOpen(n16 []uint16, access Access) (windows.Handle, error) {
	if len(n16) == 0 || len(n16) > 0x7fff {
		return 0, ErrBadName
	}
	us := windows.NTUnicodeString{
		Length:        uint16(len(n16) * 2),
		MaximumLength: uint16(len(n16) * 2),
		Buffer:        &n16[0],
	}
	oa := windows.OBJECT_ATTRIBUTES{RootDirectory: h.h, ObjectName: &us, Attributes: objCaseInsensitive}
	oa.Length = uint32(unsafe.Sizeof(oa))
	rights := uint32(fileReadAttributes | synchronize)
	share := uint32(windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE)
	if access != Look {
		rights |= fileReadData
	}
	if access == Hold {
		share = windows.FILE_SHARE_READ
	}
	var out windows.Handle
	var iosb windows.IO_STATUS_BLOCK
	err := windows.NtCreateFile(&out, rights, &oa, &iosb, nil, 0, share, fileOpen,
		fileOpenReparsePoint|fileSynchronousIoNonalert, 0, 0)
	if err != nil {
		return 0, err
	}
	return out, nil
}

// openOne opens one name relative to h and asks the new handle what it is. A
// link is a *LinkError, and the handle is closed.
func (h *Handle) openOne(n16 []uint16, path, errPath string, index int, access Access) (*Handle, error) {
	hnd, err := h.rawOpen(n16, access)
	if err != nil {
		if err == ErrBadName {
			return nil, err
		}
		return nil, ntError(errPath, err)
	}
	nh := &Handle{h: hnd, path: path}
	attrs, tag, err := nh.attrTag()
	if err != nil {
		nh.Close()
		return nil, fmt.Errorf("%s: %w", errPath, err)
	}
	if IsLink(attrs, tag) {
		le := nh.linkError(path, index, attrs, tag)
		nh.Close()
		return nil, le
	}
	return nh, nil
}

// linkErrorOf describes a link found in a listing, from a handle to the link
// itself that is opened for attributes only.
func (h *Handle) linkErrorOf(n16 []uint16, path string, index int, e Entry) *LinkError {
	hnd, err := h.rawOpen(n16, Look)
	if err != nil {
		return &LinkError{Path: path, Index: index, Tag: e.Tag, Attributes: e.Attributes, TargetErr: ntError(path, err)}
	}
	lh := &Handle{h: hnd, path: path}
	defer lh.Close()
	attrs, tag := e.Attributes, e.Tag
	if a, t, err := lh.attrTag(); err == nil {
		attrs, tag = a, t
	}
	return lh.linkError(path, index, attrs, tag)
}

// linkError reads where the link behind h points. h is the link itself.
func (h *Handle) linkError(path string, index int, attrs, tag uint32) *LinkError {
	le := &LinkError{Path: path, Index: index, Tag: tag, Attributes: attrs}
	le.Target, le.Relative, le.TargetErr = h.readTarget()
	return le
}

// readTarget reads a symbolic link or junction from the open link itself.
func (h *Handle) readTarget() (target string, relative bool, err error) {
	buf := make([]byte, reparseBufferSize)
	var n uint32
	if err := windows.DeviceIoControl(h.h, windows.FSCTL_GET_REPARSE_POINT, nil, 0, &buf[0], uint32(len(buf)), &n, nil); err != nil {
		return "", false, err
	}
	target, relative, ok := parseReparse(buf[:n])
	if !ok {
		return "", false, errors.New("not a symbolic link or junction")
	}
	return target, relative, nil
}

// parseReparse reads the target out of the data of a symbolic link or junction.
// Other kinds of reparse point, and data that does not fit, give ok false.
func parseReparse(buf []byte) (target string, relative, ok bool) {
	if len(buf) < 16 {
		return "", false, false
	}
	hdr := 16 // a junction: the names follow the four offsets
	switch binary.LittleEndian.Uint32(buf) {
	case ioReparseTagMountPoint:
	case ioReparseTagSymlink:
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

// attrTag asks the handle for its attributes and, for a reparse point, its tag.
func (h *Handle) attrTag() (attrs, tag uint32, err error) {
	var bi windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h.h, &bi); err != nil {
		return 0, 0, err
	}
	if bi.FileAttributes&fileAttributeReparsePoint == 0 {
		return bi.FileAttributes, 0, nil
	}
	var ti [1]uint64 // FILE_ATTRIBUTE_TAG_INFO: attributes, then the tag
	if err := windows.GetFileInformationByHandleEx(h.h, fileAttributeTagInfo, (*byte)(unsafe.Pointer(&ti[0])), 8); err != nil {
		return 0, 0, err
	}
	return uint32(ti[0]), uint32(ti[0] >> 32), nil
}

// view opens h's own folder again, with nothing asked of it yet. NtQueryDirectoryFile
// keeps the name it was last given as a filter on the handle, so every question
// and every listing goes through a view of its own and the view is closed after.
func (h *Handle) view() (windows.Handle, error) {
	var none uint16
	us := windows.NTUnicodeString{Buffer: &none} // an empty name is the folder itself
	oa := windows.OBJECT_ATTRIBUTES{RootDirectory: h.h, ObjectName: &us, Attributes: objCaseInsensitive}
	oa.Length = uint32(unsafe.Sizeof(oa))
	var out windows.Handle
	var iosb windows.IO_STATUS_BLOCK
	err := windows.NtCreateFile(&out, fileReadData|fileReadAttributes|synchronize, &oa, &iosb, nil, 0,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, fileOpen,
		fileOpenReparsePoint|fileSynchronousIoNonalert, 0, 0)
	if err != nil {
		return 0, ntError(h.path, err)
	}
	return out, nil
}

var procCompareStringOrdinal = windows.NewLazySystemDLL("kernel32.dll").NewProc("CompareStringOrdinal")

// sameName compares two names the way Windows does, letter case aside. ok is
// false when Windows could not compare.
func sameName(a, b []uint16) (equal, ok bool) {
	if len(a) != len(b) {
		return false, true // upper-casing keeps a name's length
	}
	if len(a) == 0 {
		return false, false
	}
	r, _, _ := procCompareStringOrdinal.Call(uintptr(unsafe.Pointer(&a[0])), uintptr(len(a)),
		uintptr(unsafe.Pointer(&b[0])), uintptr(len(b)), 1)
	return r == 2, r != 0 // CSTR_EQUAL; 0 is a failure
}

// Entry looks name up in h's own listing, without opening the name. The name
// asked for may be the entry's long name in any letter case, or its short 8.3
// name; the Entry always carries the long name. The folder is asked directly,
// and when its answer is not for that name (a handle that keeps an earlier
// filter does this) it is asked once more on a fresh view of the folder. An
// answer that is still for another name is ErrNameMismatch, which is not
// ErrNotFound: the name may exist. h must be a folder opened with Read or Hold.
func (h *Handle) Entry(name string) (Entry, error) {
	e, _, err := h.lookup(name)
	return e, err
}

// lookup is Entry, and also gives the name as Windows has it.
func (h *Handle) lookup(name string) (Entry, []uint16, error) {
	if err := h.live(); err != nil {
		return Entry{}, nil, err
	}
	if !validName(name) {
		return Entry{}, nil, ErrBadName
	}
	asked := utf16Name(name)
	path := joinPath(h.path, name)
	e, long, err := h.ask(h.h, asked, path)
	h.queried = true
	if err != ErrNotFound && err != ErrNameMismatch {
		return e, long, err // an answer, or a failure that asking again would not change
	}
	v, verr := h.view()
	if verr != nil {
		return Entry{}, nil, verr
	}
	defer windows.CloseHandle(v)
	return h.ask(v, asked, path)
}

// ask puts one question to a handle of the folder and checks the answer is for the name.
func (h *Handle) ask(hnd windows.Handle, asked []uint16, path string) (Entry, []uint16, error) {
	us := windows.NTUnicodeString{
		Length:        uint16(len(asked) * 2),
		MaximumLength: uint16(len(asked) * 2),
		Buffer:        &asked[0],
	}
	buf := make([]uint64, entryBufferWords) // 8-byte aligned, and on the heap
	var iosb windows.IO_STATUS_BLOCK
	r, _, _ := procNtQueryDirectoryFile.Call(uintptr(hnd), 0, 0, 0,
		uintptr(unsafe.Pointer(&iosb)), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)*8),
		fileBothDirectoryInformation, 1, uintptr(unsafe.Pointer(&us)), 1)
	switch uint32(r) {
	case 0:
	case statusNoMoreFiles, statusNoSuchFile:
		return Entry{}, nil, ErrNotFound
	default:
		return Entry{}, nil, ntError(path, windows.NTStatus(r))
	}
	b := asBytes(buf)
	if afterEntryQuery != nil {
		afterEntryQuery(b)
	}
	e, long, short, err := parseBoth(b)
	if err != nil {
		return Entry{}, nil, fmt.Errorf("%s: %w", path, err)
	}
	if err := matchName(long, short, asked); err != nil {
		return Entry{}, nil, err
	}
	return e, long, nil
}

// parseBoth reads one FILE_BOTH_DIR_INFORMATION record: the class-2 fields, then
// the length of the short name in bytes (a byte, at 68), the short name (at 70,
// 12 units) and the long name (at 94).
func parseBoth(b []byte) (e Entry, long, short []uint16, err error) {
	if len(b) < bothRecordHeader {
		return e, nil, nil, errors.New("a short directory record")
	}
	le := binary.LittleEndian
	attrs := le.Uint32(b[56:])
	n := int(le.Uint32(b[60:]))
	ea := le.Uint32(b[64:])
	sn := int(b[68])
	if n%2 != 0 || bothRecordHeader+n > len(b) || sn%2 != 0 || sn > 24 {
		return e, nil, nil, errors.New("a directory record that does not fit")
	}
	short = make([]uint16, sn/2)
	for i := range short {
		short[i] = le.Uint16(b[70+2*i:])
	}
	long = make([]uint16, n/2)
	for i := range long {
		long[i] = le.Uint16(b[bothRecordHeader+2*i:])
	}
	e = Entry{Name: windows.UTF16ToString(long), Attributes: attrs}
	if attrs&fileAttributeReparsePoint != 0 {
		e.Tag = ea
	}
	return e, long, short, nil
}

func asBytes(b []uint64) []byte {
	return unsafe.Slice((*byte)(unsafe.Pointer(&b[0])), len(b)*8)
}

// parseRecord reads one FILE_FULL_DIR_INFORMATION record. next is the offset of
// the following record, 0 for the last.
func parseRecord(b []byte) (e Entry, name16 []uint16, next int, err error) {
	if len(b) < dirRecordHeader {
		return e, nil, 0, errors.New("a short directory record")
	}
	le := binary.LittleEndian
	next = int(le.Uint32(b))
	attrs := le.Uint32(b[56:])
	n := int(le.Uint32(b[60:]))
	ea := le.Uint32(b[64:])
	if n%2 != 0 || dirRecordHeader+n > len(b) {
		return e, nil, 0, errors.New("a directory record that does not fit")
	}
	name16 = make([]uint16, n/2)
	for i := range name16 {
		name16[i] = le.Uint16(b[dirRecordHeader+2*i:])
	}
	e = Entry{Name: windows.UTF16ToString(name16), Attributes: attrs}
	if attrs&fileAttributeReparsePoint != 0 {
		e.Tag = ea
	}
	return e, name16, next, nil
}

type rawEntry struct {
	Entry
	name16 []uint16 // the name as Windows has it, which a string may not hold exactly
}

// listEach reads h's listing one buffer at a time and gives each entry, without
// . and .., to fn, which may stop it by returning an error. h must not have been
// asked anything else, or it may keep a filter. buf is an 8-byte aligned
// buffer. ctx is checked after each buffer is read, before its entries are used.
func (h *Handle) listEach(ctx context.Context, buf []uint64, fn func(rawEntry) error) error {
	b := asBytes(buf)
	class := uint32(fileFullDirectoryRestartInfo)
	for {
		err := windows.GetFileInformationByHandleEx(h.h, class, &b[0], uint32(len(b)))
		class = fileFullDirectoryInfo
		if err == windows.ERROR_NO_MORE_FILES {
			return nil
		}
		if err != nil {
			return err
		}
		if afterListBuffer != nil {
			afterListBuffer()
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		for off := 0; ; {
			e, n16, next, err := parseRecord(b[off:])
			if err != nil {
				return err
			}
			if e.Name != "." && e.Name != ".." {
				if err := fn(rawEntry{e, n16}); err != nil {
					return err
				}
			}
			if next == 0 {
				break
			}
			if next < dirRecordHeader || off+next >= len(b) {
				return errors.New("a directory record that does not fit")
			}
			off += next
		}
	}
}

// listHandle gives a handle to list through. A handle that was never asked
// anything is used as it is. Otherwise the folder is opened again, so that no
// earlier name is a filter on it. done releases it.
func (h *Handle) listHandle() (lh *Handle, done func(), err error) {
	if !h.queried {
		h.queried = true
		return h, func() {}, nil
	}
	v, err := h.view()
	if err != nil {
		return nil, nil, err
	}
	return &Handle{h: v, path: h.path, queried: true}, func() { windows.CloseHandle(v) }, nil
}

// List gives every entry of the folder, without . and .., in the order Windows
// gives them. h must be a folder opened with Read.
func (h *Handle) List() ([]Entry, error) {
	if err := h.live(); err != nil {
		return nil, err
	}
	lh, done, err := h.listHandle()
	if err != nil {
		return nil, err
	}
	defer done()
	var out []Entry
	err = lh.listEach(context.Background(), make([]uint64, listBufferWords), func(r rawEntry) error {
		out = append(out, r.Entry)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("%s: %w", h.path, err)
	}
	return out, nil
}

// Walk lists h and everything below it. visit gets every entry with its path
// relative to h, using \. A plain folder is entered only when visit returns
// true. A link is never entered. Each folder is opened once, relative to its
// parent's handle, and closed after its subtree.
//
// visit is called as each buffer of a listing is read, so a folder's own
// entries all come before anything in its subfolders, which are entered after
// the folder's listing ends. A caller that is over its budget cancels ctx from
// inside visit, and Walk stops at once, with at most one buffer of that folder
// read. Walk stops with the first error: ctx's error, a *LinkError when a folder
// turned into a link after it was listed, or the Windows error wrapped with the
// relative path.
func (h *Handle) Walk(ctx context.Context, visit func(rel string, e Entry) bool) error {
	if err := h.live(); err != nil {
		return err
	}
	// visit may ask h itself (Entry, Open), which would disturb a listing read through h,
	// so the root has a view of its own. The folders below are fresh handles already.
	v, err := h.view()
	if err != nil {
		return err
	}
	root := &Handle{h: v, path: h.path}
	defer root.Close()
	h.queried = true
	return root.walk(ctx, "", make([]uint64, listBufferWords), visit)
}

type subfolder struct {
	name16 []uint16
	name   string
	rel    string
}

// walk lists h, which nothing has asked yet, then enters the folders visit chose.
func (h *Handle) walk(ctx context.Context, rel string, buf []uint64, visit func(string, Entry) bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	var enter []subfolder // kept while the buffer is read again, which is why they hold copies
	err := h.listEach(ctx, buf, func(e rawEntry) error {
		p := e.Name
		if rel != "" {
			p = rel + `\` + e.Name
		}
		ok := visit(p, e.Entry)
		if err := ctx.Err(); err != nil {
			return err
		}
		if ok && !e.IsLink() && e.IsDir() {
			enter = append(enter, subfolder{e.name16, e.Name, p})
		}
		return nil
	})
	if err != nil {
		if ctx.Err() != nil && errors.Is(err, ctx.Err()) {
			return ctx.Err()
		}
		if rel == "" {
			return fmt.Errorf(".: %w", err)
		}
		return fmt.Errorf("%s: %w", rel, err)
	}
	for _, d := range enter {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := h.walkChild(ctx, d, buf, visit); err != nil {
			return err
		}
	}
	return nil
}

// walkChild opens one folder and walks it. The deferred Close keeps the handle
// from leaking if visit panics.
func (h *Handle) walkChild(ctx context.Context, d subfolder, buf []uint64, visit func(string, Entry) bool) error {
	child, err := h.openOne(d.name16, joinPath(h.path, d.name), d.rel, 0, Read)
	if err != nil {
		return err
	}
	defer child.Close()
	return child.walk(ctx, d.rel, buf, visit)
}

// ReadAll gives the whole content of a file opened with Read or Hold. A file
// longer than max gives ErrTooLong. A folder is an error.
func (h *Handle) ReadAll(max int64) ([]byte, error) {
	if err := h.live(); err != nil {
		return nil, err
	}
	info, err := h.Info()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", h.path, err)
	}
	if info.Attributes&fileAttributeDirectory != 0 {
		return nil, fmt.Errorf("%s: is a folder, not a file", h.path)
	}
	if max < 0 {
		max = 0
	}
	if info.Size > max {
		return nil, ErrTooLong
	}
	windows.SetFilePointer(h.h, 0, nil, windows.FILE_BEGIN) // a second ReadAll starts again
	out := make([]byte, 0, info.Size+1)
	chunk := make([]byte, maxReadChunk)
	for {
		var n uint32
		err := windows.ReadFile(h.h, chunk, &n, nil)
		if err != nil && err != windows.ERROR_HANDLE_EOF {
			return nil, fmt.Errorf("%s: %w", h.path, err)
		}
		if n == 0 {
			return out, nil
		}
		if int64(len(out))+int64(n) > max {
			return nil, ErrTooLong
		}
		out = append(out, chunk[:n]...)
	}
}

// Info says what the handle opened. It works for every access.
func (h *Handle) Info() (Info, error) {
	if err := h.live(); err != nil {
		return Info{}, err
	}
	var bi windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h.h, &bi); err != nil {
		return Info{}, fmt.Errorf("%s: %w", h.path, err)
	}
	_, tag, err := h.attrTag()
	if err != nil {
		return Info{}, fmt.Errorf("%s: %w", h.path, err)
	}
	return Info{
		Attributes: bi.FileAttributes,
		Tag:        tag,
		Size:       int64(bi.FileSizeHigh)<<32 | int64(bi.FileSizeLow),
		ModTime:    time.Unix(0, bi.LastWriteTime.Nanoseconds()),
	}, nil
}

// FinalPath gives the true path Windows has for the handle: long names, true
// letter case, without \\?\ (\\?\UNC\ becomes \\).
func (h *Handle) FinalPath() (string, error) {
	if err := h.live(); err != nil {
		return "", err
	}
	buf := make([]uint16, 512)
	for {
		n, err := windows.GetFinalPathNameByHandle(h.h, &buf[0], uint32(len(buf)), 0)
		if err != nil {
			return "", fmt.Errorf("%s: %w", h.path, err)
		}
		if int(n) < len(buf) {
			p := windows.UTF16ToString(buf[:n])
			switch {
			case strings.HasPrefix(p, `\\?\UNC\`):
				return `\\` + p[len(`\\?\UNC\`):], nil
			case strings.HasPrefix(p, `\\?\`):
				return p[len(`\\?\`):], nil
			}
			return p, nil
		}
		buf = make([]uint16, n+1)
	}
}

// Path is the text path as walked, for messages only.
func (h *Handle) Path() string { return h.path }

// Close closes the handle. A second Close does nothing.
func (h *Handle) Close() error {
	if h == nil || h.h == 0 {
		return nil
	}
	err := windows.CloseHandle(h.h)
	h.h = 0
	return err
}
