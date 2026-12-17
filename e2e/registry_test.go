//go:build e2e

package e2e

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// pathValue is the user PATH exactly as the registry holds it: its type and
// its bytes, which compare equal only when nothing changed.
type pathValue struct {
	exists bool
	typ    uint32
	data   []byte
}

func (v pathValue) equal(o pathValue) bool {
	return v.exists == o.exists && v.typ == o.typ && bytes.Equal(v.data, o.data)
}

func (v pathValue) String() string {
	if !v.exists {
		return "(no Path value)"
	}
	return typeName(v.typ) + " " + v.text()
}

// text is the value as text, without its final NUL.
func (v pathValue) text() string {
	if len(v.data) < 2 {
		return ""
	}
	u := make([]uint16, len(v.data)/2)
	for i := range u {
		u[i] = uint16(v.data[2*i]) | uint16(v.data[2*i+1])<<8
	}
	for len(u) > 0 && u[len(u)-1] == 0 {
		u = u[:len(u)-1]
	}
	return string(utf16.Decode(u))
}

func typeName(t uint32) string {
	switch t {
	case registry.SZ:
		return "REG_SZ"
	case registry.EXPAND_SZ:
		return "REG_EXPAND_SZ"
	}
	return fmt.Sprintf("type %d", t)
}

// readUserPath reads HKCU\Environment\Path and nothing else in that key, which
// can hold secrets in its other values.
func readUserPath(t *testing.T) pathValue {
	t.Helper()
	k, err := registry.OpenKey(registry.CURRENT_USER, `Environment`, registry.QUERY_VALUE)
	if err != nil {
		t.Fatalf("open HKCU\\Environment: %v", err)
	}
	defer k.Close()
	n, typ, err := k.GetValue("Path", nil)
	if errors.Is(err, registry.ErrNotExist) {
		return pathValue{}
	}
	if err != nil {
		t.Fatalf("read the user Path: %v", err)
	}
	buf := make([]byte, n+2)
	n, typ, err = k.GetValue("Path", buf)
	if err != nil {
		t.Fatalf("read the user Path: %v", err)
	}
	return pathValue{exists: true, typ: typ, data: append([]byte(nil), buf[:n]...)}
}

// writeUserPath sets the value Path to v, byte for byte, and touches no other
// value. A v that does not exist removes the value.
func writeUserPath(v pathValue) error {
	k, err := registry.OpenKey(registry.CURRENT_USER, `Environment`, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	if !v.exists {
		err := k.DeleteValue("Path")
		if errors.Is(err, registry.ErrNotExist) {
			return nil
		}
		return err
	}
	name, _ := windows.UTF16PtrFromString("Path")
	var p *byte
	if len(v.data) > 0 {
		p = &v.data[0]
	}
	r, _, _ := procRegSetValueEx.Call(uintptr(k), uintptr(unsafe.Pointer(name)), 0, uintptr(v.typ), uintptr(unsafe.Pointer(p)), uintptr(len(v.data)))
	if r != 0 {
		return windows.Errno(r)
	}
	return nil
}

// stringValue makes an expandable-string value from text.
func stringValue(typ uint32, text string) pathValue {
	u := append(utf16.Encode([]rune(text)), 0)
	data := make([]byte, 0, 2*len(u))
	for _, c := range u {
		data = append(data, byte(c), byte(c>>8))
	}
	return pathValue{exists: true, typ: typ, data: data}
}

// pathmedicBackups is the folder pathmedic keeps its backups in. The tool asks
// Windows for the Local AppData folder and ignores the LOCALAPPDATA variable,
// so on a test machine it is the real one.
func pathmedicBackups(t *testing.T) string {
	t.Helper()
	local, err := windows.KnownFolderPath(windows.FOLDERID_LocalAppData, 0)
	if err != nil {
		t.Fatalf("the Local AppData folder: %v", err)
	}
	return filepath.Join(local, "pathmedic", "backups")
}

// listNames lists the file names in dir, sorted. A missing folder is empty.
func listNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatalf("list %s: %v", dir, err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	return names
}

// newNames are the names in after that are not in before.
func newNames(before, after []string) []string {
	had := map[string]bool{}
	for _, n := range before {
		had[n] = true
	}
	var out []string
	for _, n := range after {
		if !had[n] {
			out = append(out, n)
		}
	}
	return out
}

// x/sys does not export RegSetValueEx. This writes the bytes exactly as given.
var procRegSetValueEx = windows.NewLazySystemDLL("advapi32.dll").NewProc("RegSetValueExW")
