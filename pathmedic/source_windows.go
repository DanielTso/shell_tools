package main

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// winDisk is the real file system.
type winDisk struct{}

func (winDisk) Dir(path string) error {
	fi, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return ErrNotFolder
	}
	return nil
}

func (winDisk) Names(path string) ([]string, error) {
	entries, err := os.ReadDir(path)
	if err != nil {
		return nil, err
	}
	names := make([]string, len(entries))
	for i, e := range entries {
		names[i] = e.Name()
	}
	return names, nil
}

// Connected reports whether a drive exists. Call it only for a drive letter: on
// an unreachable network drive it can take 20 seconds, so a Checker runs it
// under a timeout.
func (winDisk) Connected(root string) bool {
	p, err := windows.UTF16PtrFromString(root)
	if err != nil {
		return false
	}
	t := windows.GetDriveType(p)
	return t != windows.DRIVE_UNKNOWN && t != windows.DRIVE_NO_ROOT_DIR
}

// ---- the registry ----

var (
	// ErrChanged: the value is not what was read before the edit.
	ErrChanged = errors.New("PATH was changed by another program")
	// ErrNotWritten: the write did not happen. The message says why.
	ErrNotWritten = errors.New("the change was not written")
	// ErrReadBack: the value read after writing is not what was written.
	ErrReadBack = errors.New("PATH does not match what was written")
	// ErrReadFailed: the write worked, but reading the value back to check it failed,
	// so what is stored now is not known. It is not a mismatch: nothing says the
	// write was wrong.
	ErrReadFailed = errors.New("PATH was written but could not be read back to check it")
)

// regValue is one registry value that can be read. It has no write method, so a
// regValue can never change anything. Neither it nor regStore has a default:
// the root and the path must always be given, and only main names the real keys.
type regValue struct {
	root       registry.Key
	path, name string
}

// Read returns the value exactly as stored. A missing value is Exists false and
// no error; a missing key is an error.
func (r regValue) Read() (Value, error) {
	k, err := registry.OpenKey(r.root, r.path, registry.QUERY_VALUE)
	if err != nil {
		return Value{}, fmt.Errorf("open registry key %s: %w", r.path, err)
	}
	defer k.Close()
	return readValue(k, r.name)
}

// readValue reads raw bytes with GetValue. GetStringValue would cut the text at
// a NUL, and a save would then lose the rest.
func readValue(k registry.Key, name string) (Value, error) {
	buf := make([]byte, 4096)
	for try := 0; try < 16; try++ {
		n, typ, err := k.GetValue(name, buf)
		switch {
		case err == nil:
			return ParseValue(typ, buf[:n]), nil
		case errors.Is(err, registry.ErrNotExist):
			return Value{}, nil
		case errors.Is(err, registry.ErrShortBuffer):
			buf = make([]byte, n+n/4+256) // it can grow again before we read, so loop
		default:
			return Value{}, fmt.Errorf("read registry value %s: %w", name, err)
		}
	}
	return Value{}, fmt.Errorf("read registry value %s: it kept growing", name)
}

// regStore is a regValue that can also be replaced.
type regStore struct {
	regValue
	afterSet  func()                                    // tests only; nil otherwise
	readAfter func(registry.Key, string) (Value, error) // tests only: replaces the read in step 6
}

// writeAllowed is the guard in front of every write. In a test binary it
// allows only HKCU\Software\pathmedic-test-<something>, so a test can never
// reach the real PATH, whatever it is given. In a normal run it allows only
// keys under HKCU, so the machine PATH can never be written. The real key is
// not named here: only main.go names it.
func writeAllowed(root registry.Key, path string, underTest bool) error {
	if root != registry.CURRENT_USER {
		return errors.New("refusing to write: only keys under the current user may be written")
	}
	if path == "" {
		return errors.New("refusing to write: no registry path given")
	}
	if underTest {
		const prefix = `software\pathmedic-test-`
		if l := strings.ToLower(path); !strings.HasPrefix(l, prefix) || len(l) == len(prefix) {
			return fmt.Errorf("refusing to write %s in a test: only %s... may be written", path, `Software\pathmedic-test-`)
		}
	}
	return nil
}

// Replace writes next if the stored value is still old. See the order below.
func (s regStore) Replace(old, next Value) error {
	// 1. The guard comes first, before anything touches the registry.
	if err := writeAllowed(s.root, s.path, testing.Testing()); err != nil {
		return err
	}
	// 2. Only well-formed text is written, and only if it exists.
	switch {
	case !next.Exists:
		return errors.New("refusing to write: there is no value to write")
	case next.Problem != "":
		return fmt.Errorf("refusing to write: %s", next.Problem)
	case next.Type != registry.SZ && next.Type != registry.EXPAND_SZ:
		return fmt.Errorf("refusing to write: type %s is not text", typeName(next.Type))
	}
	// 3. One handle for the whole job. A key is never created.
	k, err := registry.OpenKey(s.root, s.path, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrNotWritten, err)
	}
	defer k.Close()

	// Everything is prepared above. From here to the write, nothing else happens:
	// Windows cannot compare and write in one step, so another program that
	// writes between the read and the write is overwritten, and its change is not
	// in our backup. Keeping this short (about 0.1 ms) keeps that gap small.
	// 4. Compare.
	cur, err := readValue(k, s.name)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrNotWritten, err)
	}
	if !cur.Same(old) {
		return ErrChanged
	}
	// 5. Write with the call that matches the type.
	if next.Type == registry.EXPAND_SZ {
		err = k.SetExpandStringValue(s.name, next.Text)
	} else {
		err = k.SetStringValue(s.name, next.Text)
	}
	if err != nil {
		return fmt.Errorf("%w: %v", ErrNotWritten, err)
	}
	if s.afterSet != nil {
		s.afterSet()
	}
	// 6. Read back. A failed read is not a mismatch: PATH was written, and the
	// caller must not be told that it was not.
	read := readValue
	if s.readAfter != nil {
		read = s.readAfter
	}
	back, err := read(k, s.name)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrReadFailed, err)
	}
	if !back.Same(next) {
		return ErrReadBack
	}
	return nil
}

// winSource reads the real machine. It holds only regValues, so it cannot write.
type winSource struct{ user, machine regValue }

// Load reads both PATH values and the environment used to expand them. The
// environment comes from the registry through the user's token, not from this
// program's own, older copy.
func (w winSource) Load() (Snapshot, error) {
	user, err := w.user.Read()
	if err != nil {
		return Snapshot{}, fmt.Errorf("read the user PATH: %w", err)
	}
	machine, err := w.machine.Read()
	if err != nil {
		return Snapshot{}, fmt.Errorf("read the machine PATH: %w", err)
	}
	env := Env{}
	vars, err := windows.GetCurrentProcessToken().Environ(false)
	if err != nil { // fall back to this program's own environment
		vars = os.Environ()
	}
	for _, kv := range vars {
		if i := strings.IndexByte(kv[min(1, len(kv)):], '='); i >= 0 { // names such as "=C:" start with =
			env[strings.ToUpper(kv[:i+1])] = kv[i+2:]
		}
	}
	return Snapshot{User: user, Machine: machine, Env: env}, nil
}

// ---- telling Windows ----

var (
	user32                 = windows.NewLazySystemDLL("user32.dll")
	procSendMessageTimeout = user32.NewProc("SendMessageTimeoutW")
)

const (
	wmSettingChange = 0x001A
	smtoAbortIfHung = 0x0002
	hwndBroadcast   = windows.HWND(0xFFFF)
)

// broadcastChange tells every top-level window that the area (such as the
// environment) changed, so that programs started later get the new PATH. A
// broadcast waits up to one second for each window, so it runs in a goroutine
// and is given up on after five seconds, which counts as a failure. Only
// main passes it to a Saver.
func broadcastChange(area string) error {
	done := make(chan error, 1)
	go func() { done <- sendSettingChange(hwndBroadcast, area, time.Second) }()
	select {
	case err := <-done:
		return err
	case <-time.After(5 * time.Second):
		return errors.New("Windows did not answer within 5 seconds")
	}
}

// sendSettingChange sends WM_SETTINGCHANGE with the area text to one window, or
// to all of them for hwndBroadcast, waiting at most timeout for each. A return of 0 is a
// failure: a timeout, a hung window or a window that does not exist. For a
// broadcast a nonzero return does not prove that every window answered.
func sendSettingChange(hwnd windows.HWND, area string, timeout time.Duration) error {
	text, err := windows.UTF16PtrFromString(area)
	if err != nil {
		return err
	}
	var result uintptr
	r, _, callErr := procSendMessageTimeout.Call(uintptr(hwnd), wmSettingChange, 0, uintptr(unsafe.Pointer(text)),
		smtoAbortIfHung, uintptr(timeout.Milliseconds()), uintptr(unsafe.Pointer(&result)))
	runtime.KeepAlive(text)
	if r == 0 {
		if errno, ok := callErr.(syscall.Errno); ok && errno != 0 {
			return fmt.Errorf("Windows could not be told about the change: %w", errno)
		}
		return errors.New("Windows could not be told about the change: no answer in time")
	}
	return nil
}
