package locks

import (
	"errors"
	"fmt"
	"runtime"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Exactly these four calls are loaded. Nothing else from the Restart Manager
// is, so this package cannot ask a program to shut down or restart.
var (
	rstrtmgr       = windows.NewLazySystemDLL("rstrtmgr.dll")
	procStart      = rstrtmgr.NewProc("RmStartSession")
	procRegister   = rstrtmgr.NewProc("RmRegisterResources")
	procGetList    = rstrtmgr.NewProc("RmGetList")
	procEndSession = rstrtmgr.NewProc("RmEndSession")
)

const (
	maxPathUnits  = 260 // a path this long or longer fails the whole lookup
	maxListTries  = 8   // growing the answer buffer
	sessionKeyLen = 33  // CCH_RM_SESSION_KEY + 1
)

// Holders returns the processes that hold any of files, sorted by PID. Every
// lookup is its own Restart Manager session, which is always ended: asking
// again in an old session would still list a process that has ended.
//
// The answer is for the group. If one path is a folder, is denied or does not
// fit, the whole call fails and returns no holders. Holders opens the files to
// ask, so never pass it an online-only file.
func Holders(files []string) ([]Holder, error) {
	if len(files) == 0 {
		return nil, nil
	}
	ptrs := make([]*uint16, len(files))
	for i, f := range files {
		short, err := fit(f)
		if err != nil {
			return nil, err
		}
		if ptrs[i], err = windows.UTF16PtrFromString(short); err != nil {
			return nil, fmt.Errorf("path %q cannot be used: %w", f, err)
		}
	}

	var session uint32
	var key [sessionKeyLen]uint16
	r, _, _ := procStart.Call(uintptr(unsafe.Pointer(&session)), 0, uintptr(unsafe.Pointer(&key[0])))
	if r != 0 {
		return nil, fmt.Errorf("%w: RmStartSession: %w", ErrUnavailable, windows.Errno(r))
	}
	defer procEndSession.Call(uintptr(session))

	r, _, _ = procRegister.Call(uintptr(session), uintptr(len(ptrs)), uintptr(unsafe.Pointer(&ptrs[0])), 0, 0, 0, 0)
	runtime.KeepAlive(ptrs)
	if err := rmError("RmRegisterResources", uint32(r)); err != nil {
		return nil, err
	}

	var buf []processInfo
	for try := 0; try < maxListTries; try++ {
		have := uint32(len(buf))
		var need, reasons uint32
		var first uintptr
		if len(buf) > 0 {
			first = uintptr(unsafe.Pointer(&buf[0]))
		}
		r, _, _ = procGetList.Call(uintptr(session), uintptr(unsafe.Pointer(&need)),
			uintptr(unsafe.Pointer(&have)), first, uintptr(unsafe.Pointer(&reasons)))
		switch r {
		case 0:
			if int(have) > len(buf) {
				have = uint32(len(buf))
			}
			return merge(buf[:have]), nil
		case uintptr(windows.ERROR_MORE_DATA):
			// The list can grow between two calls, so ask for room to spare.
			buf = make([]processInfo, need+8)
		default:
			return nil, rmError("RmGetList", uint32(r))
		}
	}
	return nil, fmt.Errorf("RmGetList: %w", windows.ERROR_MORE_DATA)
}

// fit returns path in a form Restart Manager accepts. A path of 260 or more
// characters is swapped for its short (8.3) name; if that is still too long, or
// there is none, the answer is ErrPathTooLong.
func fit(path string) (string, error) {
	units, err := windows.UTF16FromString(path)
	if err != nil {
		return "", fmt.Errorf("path %q cannot be used: %w", path, err)
	}
	if len(units)-1 < maxPathUnits {
		return path, nil
	}
	short, err := shortName(path)
	if err != nil || utf16Len(short) >= maxPathUnits {
		return "", fmt.Errorf("%w: %s", ErrPathTooLong, path)
	}
	return short, nil
}

// shortName asks for the 8.3 form of path. The question is asked with \\?\ in
// front, which lets Windows answer for a long path, and the prefix is removed again.
func shortName(path string) (string, error) {
	asked := path
	if !strings.HasPrefix(asked, `\\?\`) {
		asked = `\\?\` + asked
	}
	in, err := windows.UTF16PtrFromString(asked)
	if err != nil {
		return "", err
	}
	buf := make([]uint16, 1024)
	for try := 0; try < 3; try++ {
		n, err := windows.GetShortPathName(in, &buf[0], uint32(len(buf)))
		if err != nil {
			return "", err
		}
		if int(n) < len(buf) {
			return strings.TrimPrefix(windows.UTF16ToString(buf[:n]), `\\?\`), nil
		}
		buf = make([]uint16, n+1)
	}
	return "", errors.New("short name kept growing")
}

func utf16Len(s string) int {
	u, err := windows.UTF16FromString(s)
	if err != nil {
		return len(s)
	}
	return len(u) - 1
}
