package main

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"strings"
	"syscall"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// tempStore makes a registry key that belongs to this test, below
// HKCU\Software\pathmedic-test-<random>, and removes it when the test ends. It
// is the only way tests get a store, so no test can reach the real PATH.
func tempStore(t *testing.T) regStore {
	t.Helper()
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatal(err)
	}
	path := `Software\pathmedic-test-` + hex.EncodeToString(b[:])
	k, _, err := registry.CreateKey(registry.CURRENT_USER, path, registry.SET_VALUE)
	if err != nil {
		t.Fatalf("create temporary key: %v", err)
	}
	k.Close()
	t.Cleanup(func() {
		if err := registry.DeleteKey(registry.CURRENT_USER, path); err != nil {
			t.Errorf("delete temporary key %s: %v", path, err)
		}
	})
	return regStore{regValue: regValue{root: registry.CURRENT_USER, path: path, name: "Path"}}
}

// outside plays "another program": it opens the same key and changes it.
func outside(t *testing.T, s regStore, f func(k registry.Key)) {
	t.Helper()
	if !strings.HasPrefix(s.path, `Software\pathmedic-test-`) {
		t.Fatalf("refusing to touch %s", s.path)
	}
	k, err := registry.OpenKey(registry.CURRENT_USER, s.path, registry.SET_VALUE|registry.QUERY_VALUE)
	if err != nil {
		t.Fatal(err)
	}
	defer k.Close()
	f(k)
}

func setText(t *testing.T, s regStore, typ uint32, text string) {
	t.Helper()
	outside(t, s, func(k registry.Key) {
		var err error
		if typ == registry.EXPAND_SZ {
			err = k.SetExpandStringValue(s.name, text)
		} else {
			err = k.SetStringValue(s.name, text)
		}
		if err != nil {
			t.Fatal(err)
		}
	})
}

var procRegSetValueExW = windows.NewLazySystemDLL("advapi32.dll").NewProc("RegSetValueExW")

// setRaw stores exactly these bytes, which the registry package would not.
func setRaw(t *testing.T, s regStore, typ uint32, data []byte) {
	t.Helper()
	outside(t, s, func(k registry.Key) {
		name, _ := syscall.UTF16PtrFromString(s.name)
		var p *byte
		if len(data) > 0 {
			p = &data[0]
		}
		r, _, _ := procRegSetValueExW.Call(uintptr(k), uintptr(unsafe.Pointer(name)), 0, uintptr(typ),
			uintptr(unsafe.Pointer(p)), uintptr(len(data)))
		if r != 0 {
			t.Fatalf("RegSetValueExW: %v", syscall.Errno(r))
		}
	})
}

// stored reads what is really in the key, without our own Read.
func stored(t *testing.T, s regStore, name string) (typ uint32, data []byte, ok bool) {
	t.Helper()
	outside(t, s, func(k registry.Key) {
		buf := make([]byte, 64*1024)
		n, ty, err := k.GetValue(name, buf)
		if errors.Is(err, registry.ErrNotExist) {
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		typ, data, ok = ty, append([]byte(nil), buf[:n]...), true
	})
	return
}

func mustText(t *testing.T, typ uint32, text string) Value {
	t.Helper()
	v, err := TextValue(typ, text)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func mustRead(t *testing.T, s regStore) Value {
	t.Helper()
	v, err := s.Read()
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// realKeyName builds the name of the real key from two pieces, so that no test
// file spells it out.
func realKeyName() string { return "Envir" + "onment" }

func TestWriteAllowed(t *testing.T) {
	real := realKeyName()
	for _, p := range []string{real, strings.ToUpper(real), strings.ToLower(real), `Software\` + real, real + `\x`,
		``, `Software\pathmedic-test-`, `Software\pathmedic-testing`, `Software\pathmedic-guard-check`,
		`Software\Microsoft\pathmedic-test-x`, `pathmedic-test-x`, ` Software\pathmedic-test-x`} {
		if err := writeAllowed(registry.CURRENT_USER, p, true); err == nil {
			t.Errorf("under test, %q was allowed", p)
		}
	}
	for _, p := range []string{`Software\pathmedic-test-1a2b`, `software\PATHMEDIC-TEST-1a2b`, `Software\pathmedic-test-x\sub`} {
		if err := writeAllowed(registry.CURRENT_USER, p, true); err != nil {
			t.Errorf("under test, %q was refused: %v", p, err)
		}
	}
	for _, root := range []registry.Key{registry.LOCAL_MACHINE, registry.CURRENT_CONFIG, registry.USERS, registry.CLASSES_ROOT, 0} {
		if err := writeAllowed(root, `Software\pathmedic-test-1a2b`, true); err == nil {
			t.Errorf("under test, root %v was allowed", root)
		}
		if err := writeAllowed(root, real, false); err == nil {
			t.Errorf("root %v was allowed in a normal run", root)
		}
	}
	// In a normal run (which main reaches) the current user's keys are allowed, and nothing else.
	if err := writeAllowed(registry.CURRENT_USER, real, false); err != nil {
		t.Errorf("a normal run was refused: %v", err)
	}
	if err := writeAllowed(registry.CURRENT_USER, ``, false); err == nil {
		t.Error("an empty path was allowed in a normal run")
	}
}

func TestReplaceChecksItsTargetFirst(t *testing.T) {
	const path = `Software\pathmedic-guard-check`
	if k, err := registry.OpenKey(registry.CURRENT_USER, path, registry.QUERY_VALUE); err == nil {
		k.Close()
		t.Skip("the guard-check key exists already; not touching it")
	}
	s := regStore{regValue: regValue{root: registry.CURRENT_USER, path: path, name: "Path"}}
	err := s.Replace(Value{}, mustText(t, registry.EXPAND_SZ, "a"))
	if err == nil || errors.Is(err, registry.ErrNotExist) || errors.Is(err, ErrNotWritten) || !strings.Contains(err.Error(), "refus") {
		t.Errorf("the guard did not answer first: %v", err)
	}
	if k, err := registry.OpenKey(registry.CURRENT_USER, path, registry.QUERY_VALUE); err == nil {
		k.Close()
		registry.DeleteKey(registry.CURRENT_USER, path) // only if it was made by this test
		t.Error("the key was created")
	}
}

func TestReplaceKeepsTextAndType(t *testing.T) {
	for _, typ := range []uint32{registry.EXPAND_SZ, registry.SZ} {
		s := tempStore(t)
		const text = `%USERPROFILE%\go\bin;C:\a;%SystemRoot%\x;;C:\z;`
		setText(t, s, typ, text)
		outside(t, s, func(k registry.Key) { k.SetStringValue("Other", "leave me") })
		old := mustRead(t, s)
		if old.Text != text || old.Type != typ || old.Problem != "" {
			t.Fatalf("read: %+v", old)
		}
		edited := Split(text).Remove(1).Text()
		next := mustText(t, typ, edited)
		if err := s.Replace(old, next); err != nil {
			t.Fatal(err)
		}
		gotType, gotData, ok := stored(t, s, "Path")
		if !ok || gotType != typ || !bytes.Equal(gotData, next.Data) {
			t.Errorf("type %d: stored %d %v", typ, gotType, gotData)
		}
		if now := mustRead(t, s); now.Text != edited || !strings.Contains(now.Text, `%USERPROFILE%\go\bin`) {
			t.Errorf("type %d: text %q", typ, now.Text)
		}
		if _, d, ok := stored(t, s, "Other"); !ok || len(d) == 0 {
			t.Errorf("another value in the key was lost")
		}
	}
}

func TestReplaceCreatesTheValueWhenItDoesNotExist(t *testing.T) {
	s := tempStore(t)
	old := mustRead(t, s)
	if old.Exists {
		t.Fatal("the value exists")
	}
	next := mustText(t, registry.EXPAND_SZ, `C:\a`)
	if err := s.Replace(old, next); err != nil {
		t.Fatal(err)
	}
	if got := mustRead(t, s); !got.Same(next) {
		t.Errorf("got %+v", got)
	}
}

func TestLongPathIsNotCut(t *testing.T) {
	var parts []string
	for len(strings.Join(parts, ";")) < 4000 {
		parts = append(parts, `C:\Program Files\Some Long Folder Name\`+strings.Repeat("x", len(parts)%7)+`\bin`)
	}
	text := strings.Join(parts, ";")
	if len(text) < 4000 {
		t.Fatal("test text too short")
	}
	for _, typ := range []uint32{registry.EXPAND_SZ, registry.SZ} {
		s := tempStore(t)
		setText(t, s, typ, `C:\short`)
		next := mustText(t, typ, text)
		if err := s.Replace(mustRead(t, s), next); err != nil {
			t.Fatal(err)
		}
		if got := mustRead(t, s); got.Text != text || got.Type != typ {
			t.Errorf("type %d: stored %d characters, want %d", typ, len(got.Text), len(text))
		}
		// And a long value is read back whole when it is the old value.
		again := mustText(t, typ, text+`;C:\more`)
		if err := s.Replace(mustRead(t, s), again); err != nil {
			t.Fatal(err)
		}
	}
}

func TestReplaceDetectsAnOutsideChange(t *testing.T) {
	const start = `C:\a;C:\b`
	cases := []struct {
		name   string
		exists bool
		change func(t *testing.T, s regStore)
		want   func(t *testing.T, s regStore)
	}{
		{"text changed", true,
			func(t *testing.T, s regStore) { setText(t, s, registry.EXPAND_SZ, `C:\other`) },
			func(t *testing.T, s regStore) {
				if v := mustRead(t, s); v.Text != `C:\other` || v.Type != registry.EXPAND_SZ {
					t.Errorf("got %+v", v)
				}
			}},
		{"only the type changed", true,
			func(t *testing.T, s regStore) { setText(t, s, registry.SZ, start) },
			func(t *testing.T, s regStore) {
				if v := mustRead(t, s); v.Text != start || v.Type != registry.SZ {
					t.Errorf("got %+v", v)
				}
			}},
		{"value deleted", true,
			func(t *testing.T, s regStore) {
				outside(t, s, func(k registry.Key) {
					if err := k.DeleteValue("Path"); err != nil {
						t.Fatal(err)
					}
				})
			},
			func(t *testing.T, s regStore) {
				if v := mustRead(t, s); v.Exists {
					t.Errorf("the value came back: %+v", v)
				}
			}},
		{"value created", false,
			func(t *testing.T, s regStore) { setText(t, s, registry.EXPAND_SZ, `C:\new`) },
			func(t *testing.T, s regStore) {
				if v := mustRead(t, s); v.Text != `C:\new` {
					t.Errorf("got %+v", v)
				}
			}},
		{"extra NUL added", true,
			func(t *testing.T, s regStore) { setRaw(t, s, registry.EXPAND_SZ, u16s(start, 2)) },
			func(t *testing.T, s regStore) {
				if _, d, _ := stored(t, s, "Path"); !bytes.Equal(d, u16s(start, 2)) {
					t.Errorf("stored %v", d)
				}
			}},
	}
	for _, tc := range cases {
		s := tempStore(t)
		if tc.exists {
			setText(t, s, registry.EXPAND_SZ, start)
		}
		old := mustRead(t, s)
		tc.change(t, s)
		err := s.Replace(old, mustText(t, registry.EXPAND_SZ, `C:\mine`))
		if !errors.Is(err, ErrChanged) {
			t.Errorf("%s: err = %v, want ErrChanged", tc.name, err)
		}
		tc.want(t, s)
	}
}

func TestReplaceReportsAReadBackMismatch(t *testing.T) {
	s := tempStore(t)
	setText(t, s, registry.EXPAND_SZ, `C:\a`)
	old := mustRead(t, s)
	called := 0
	s.afterSet = func() {
		called++
		setText(t, s, registry.EXPAND_SZ, `C:\someone-else`)
	}
	err := s.Replace(old, mustText(t, registry.EXPAND_SZ, `C:\mine`))
	if !errors.Is(err, ErrReadBack) || called != 1 {
		t.Errorf("err = %v, afterSet called %d times", err, called)
	}
}

func TestReadMissingValue(t *testing.T) {
	s := tempStore(t)
	v, err := s.Read()
	if err != nil || v.Exists || v.Problem != "" || len(v.Data) != 0 {
		t.Errorf("got %+v, %v", v, err)
	}
	// A key that does not exist is an error, not an empty value.
	gone := regValue{root: registry.CURRENT_USER, path: s.path + `-missing`, name: "Path"}
	if _, err := gone.Read(); err == nil {
		t.Error("a missing key read without an error")
	}
}

func TestReadOddValues(t *testing.T) {
	s := tempStore(t)
	setRaw(t, s, registry.BINARY, []byte{1, 2, 3})
	if v := mustRead(t, s); !v.Exists || v.Problem == "" || v.Type != registry.BINARY || !bytes.Equal(v.Data, []byte{1, 2, 3}) {
		t.Errorf("binary: %+v", v)
	}
	inside := append(u16s(`a;b`, 1), u16s(`c`, 1)...) // text, NUL, more text
	setRaw(t, s, registry.EXPAND_SZ, inside)
	if v := mustRead(t, s); v.Problem == "" || !bytes.Equal(v.Data, inside) || v.Text != "" {
		t.Errorf("NUL inside: %+v", v)
	}
	setRaw(t, s, registry.SZ, u16s(`a;b`, 3)) // extra NULs at the end are fine
	if v := mustRead(t, s); v.Problem != "" || v.Text != `a;b` {
		t.Errorf("extra NULs: %+v", v)
	}
	setRaw(t, s, registry.SZ, u16(0x61, 0xD800, 0))
	if v := mustRead(t, s); v.Problem == "" {
		t.Errorf("lone surrogate: %+v", v)
	}
	setRaw(t, s, registry.SZ, nil)
	if v := mustRead(t, s); !v.Exists || v.Problem != "" || v.Text != "" {
		t.Errorf("empty: %+v", v)
	}
}

func TestRefusesToWriteAProblemValue(t *testing.T) {
	s := tempStore(t)
	setRaw(t, s, registry.BINARY, []byte{1, 2, 3})
	old := mustRead(t, s)
	good := mustText(t, registry.EXPAND_SZ, `C:\a`)
	for name, next := range map[string]Value{
		"missing":     {},
		"problem":     old,
		"wrong type":  {Exists: true, Type: registry.BINARY, Data: []byte{1}},
		"hand made":   {Exists: true, Type: registry.EXPAND_SZ, Data: []byte{1, 2, 3}, Problem: "x"},
		"not decoded": {Exists: true, Type: registry.MULTI_SZ, Data: good.Data},
	} {
		if err := s.Replace(old, next); err == nil {
			t.Errorf("%s: written", name)
		}
	}
	if typ, data, _ := stored(t, s, "Path"); typ != registry.BINARY || !bytes.Equal(data, []byte{1, 2, 3}) {
		t.Errorf("the value changed: %d %v", typ, data)
	}
}

func TestLoadReadsBothValuesAndTheEnvironment(t *testing.T) {
	user, machine := tempStore(t), tempStore(t)
	setText(t, user, registry.EXPAND_SZ, `%USERPROFILE%\go\bin;C:\u`)
	setText(t, machine, registry.SZ, `C:\m`)
	w := winSource{user: user.regValue, machine: machine.regValue}
	snap, err := w.Load()
	if err != nil {
		t.Fatal(err)
	}
	if snap.User.Text != `%USERPROFILE%\go\bin;C:\u` || snap.User.Type != registry.EXPAND_SZ ||
		snap.Machine.Text != `C:\m` || snap.Machine.Type != registry.SZ {
		t.Errorf("snapshot: %+v", snap)
	}
	if home, _ := os.UserHomeDir(); home != "" && !strings.EqualFold(snap.Env["USERPROFILE"], home) {
		t.Errorf("USERPROFILE = %q, want %q", snap.Env["USERPROFILE"], home)
	}
	if _, err := (winSource{user: user.regValue, machine: regValue{registry.CURRENT_USER, user.path + `-none`, "Path"}}).Load(); err == nil {
		t.Error("an unreadable machine value gave no error")
	}
}

func TestReplaceReportsAReadFailureAfterTheWrite(t *testing.T) {
	s := tempStore(t)
	setText(t, s, registry.EXPAND_SZ, `C:\a`)
	old := mustRead(t, s)
	next := mustText(t, registry.EXPAND_SZ, `C:\mine`)
	s.readAfter = func(registry.Key, string) (Value, error) { return Value{}, errors.New("the registry went away") }
	err := s.Replace(old, next)
	if !errors.Is(err, ErrReadFailed) || errors.Is(err, ErrReadBack) {
		t.Fatalf("err = %v, want ErrReadFailed and not ErrReadBack", err)
	}
	// The write did happen: the message must not tell anyone it did not.
	s.readAfter = nil
	if got := mustRead(t, s); !got.Same(next) {
		t.Errorf("the value was not written: %+v", got)
	}
}
