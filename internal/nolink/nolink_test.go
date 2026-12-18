package nolink

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

// tempDir is a new folder under t.TempDir, with the long form of its name.
func tempDir(t *testing.T) string {
	t.Helper()
	d, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// ext puts \\?\ in front, so that a name is taken as written.
func ext(p string) string { return `\\?\` + p }

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// writeExact writes a file whose name Windows would normally change, such as "x.".
func writeExact(t *testing.T, path, content string) {
	t.Helper()
	p := ext(path)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(p) })
}

func mkdirExact(t *testing.T, path string) {
	t.Helper()
	p := ext(path)
	if err := os.Mkdir(p, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(p) })
}

// mkJunction makes a junction. A junction needs no privilege, so this never skips.
func mkJunction(t *testing.T, link, target string) {
	t.Helper()
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
		t.Fatalf("cannot make a junction: %v %s", err, out)
	}
	t.Cleanup(func() { os.Remove(link) }) // the junction itself, never what it points to
}

func mkSymlink(t *testing.T, link, target string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skip("this machine cannot create symbolic links")
	}
	t.Cleanup(func() { os.Remove(link) })
}

// holdAlone opens a file with no sharing, as a program that holds it alone does.
func holdAlone(t *testing.T, path string) {
	t.Helper()
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { windows.CloseHandle(h) })
}

func openBase(t *testing.T, dir string) *Handle {
	t.Helper()
	b, err := OpenBase(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { b.Close() })
	return b
}

func readVia(t *testing.T, b *Handle, parts ...string) string {
	t.Helper()
	h, err := b.Open(Read, parts...)
	if err != nil {
		t.Fatalf("Open(%q): %v", parts, err)
	}
	defer h.Close()
	got, err := h.ReadAll(1000)
	if err != nil {
		t.Fatal(err)
	}
	return string(got)
}

func TestOpenBaseNeedsAFolder(t *testing.T) {
	dir := tempDir(t)
	writeFile(t, filepath.Join(dir, "f.txt"), "x")
	if h, err := OpenBase(filepath.Join(dir, "f.txt")); err == nil {
		h.Close()
		t.Error("a file was opened as a base")
	}
	if h, err := OpenBase(filepath.Join(dir, "missing")); err == nil {
		h.Close()
		t.Error("a missing folder was opened as a base")
	}
	b, err := OpenBase(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if b.Path() != dir {
		t.Errorf("Path() = %q, want %q", b.Path(), dir)
	}
	if _, err := b.Open(Read); err == nil {
		t.Error("Open with no part succeeded")
	}
}

func TestOpenReadsAPlainFile(t *testing.T) {
	dir := tempDir(t)
	writeFile(t, filepath.Join(dir, "a", "b.txt"), "hello")
	b := openBase(t, dir)
	if got := readVia(t, b, "a", "b.txt"); got != "hello" {
		t.Errorf("got %q", got)
	}
	h, err := b.Open(Read, "a", "b.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	if want := filepath.Join(dir, "a", "b.txt"); h.Path() != want {
		t.Errorf("Path() = %q, want %q", h.Path(), want)
	}
}

func TestOpenStopsAtAJunction(t *testing.T) {
	dir := tempDir(t)
	writeFile(t, filepath.Join(dir, "real", "f.txt"), "secret")
	mkJunction(t, filepath.Join(dir, "jn"), filepath.Join(dir, "real"))
	b := openBase(t, dir)
	h, err := b.Open(Read, "jn", "f.txt")
	if h != nil {
		h.Close()
		t.Fatal("a handle came back through a junction")
	}
	var le *LinkError
	if !errors.As(err, &le) {
		t.Fatalf("want a *LinkError, got %v", err)
	}
	if le.Index != 0 || le.Tag != 0xA0000003 {
		t.Errorf("Index %d, Tag %#x", le.Index, le.Tag)
	}
	if want := filepath.Join(dir, "jn"); le.Path != want {
		t.Errorf("Path %q, want %q", le.Path, want)
	}
	// a junction as the last part is a link too
	if _, err := b.Open(Look, "jn"); !errors.As(err, &le) || le.Index != 0 {
		t.Errorf("last part: %v", err)
	}
	// and one further down
	mkJunction(t, filepath.Join(dir, "real", "jn2"), filepath.Join(dir, "real"))
	if _, err := b.Open(Read, "real", "jn2", "f.txt"); !errors.As(err, &le) || le.Index != 1 {
		t.Errorf("second part: %v", err)
	}
}

func TestLinkErrorCarriesTheTarget(t *testing.T) {
	dir := tempDir(t)
	writeFile(t, filepath.Join(dir, "real", "f.txt"), "secret")
	mkJunction(t, filepath.Join(dir, "jn"), filepath.Join(dir, "real"))
	b := openBase(t, dir)
	_, err := b.Open(Read, "jn", "f.txt")
	var le *LinkError
	if !errors.As(err, &le) {
		t.Fatalf("want a *LinkError, got %v", err)
	}
	if want := `\??\` + filepath.Join(dir, "real"); le.Target != want {
		t.Errorf("Target %q, want %q", le.Target, want)
	}
	if le.Relative {
		t.Error("a junction is never relative")
	}
	if le.Attributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		t.Errorf("Attributes %#x lack FILE_ATTRIBUTE_DIRECTORY", le.Attributes)
	}
	if le.TargetErr != nil {
		t.Errorf("TargetErr %v", le.TargetErr)
	}
}

func TestOpenStopsAtASymlink(t *testing.T) {
	dir := tempDir(t)
	writeFile(t, filepath.Join(dir, "real", "f.txt"), "secret")
	mkSymlink(t, filepath.Join(dir, "abs"), filepath.Join(dir, "real"))
	mkSymlink(t, filepath.Join(dir, "rel"), "real")
	b := openBase(t, dir)

	var le *LinkError
	if _, err := b.Open(Read, "abs", "f.txt"); !errors.As(err, &le) {
		t.Fatalf("absolute: want a *LinkError, got %v", err)
	}
	if le.Tag != 0xA000000C || le.Relative || le.Target != `\??\`+filepath.Join(dir, "real") ||
		le.Attributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		t.Errorf("absolute: %+v", le)
	}

	le = nil
	if _, err := b.Open(Read, "rel", "f.txt"); !errors.As(err, &le) {
		t.Fatalf("relative: want a *LinkError, got %v", err)
	}
	if le.Tag != 0xA000000C || !le.Relative || le.Target != "real" || le.Attributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		t.Errorf("relative: %+v", le)
	}
}

func TestOpenTakesNamesAsWritten(t *testing.T) {
	dir := tempDir(t)
	writeExact(t, filepath.Join(dir, "rep.txt"), "plain")
	writeExact(t, filepath.Join(dir, "rep.txt."), "dot")
	mkdirExact(t, filepath.Join(dir, "sub"))
	mkdirExact(t, filepath.Join(dir, "sub."))
	writeExact(t, filepath.Join(dir, "sub", "f.txt"), "plain")
	writeExact(t, filepath.Join(dir, "sub.", "f.txt"), "dot")
	b := openBase(t, dir)
	if got := readVia(t, b, "rep.txt."); got != "dot" {
		t.Errorf("rep.txt. gave %q", got)
	}
	if got := readVia(t, b, "rep.txt"); got != "plain" {
		t.Errorf("rep.txt gave %q", got)
	}
	if got := readVia(t, b, "sub.", "f.txt"); got != "dot" {
		t.Errorf("sub./f.txt gave %q", got)
	}
	if got := readVia(t, b, "sub", "f.txt"); got != "plain" {
		t.Errorf("sub/f.txt gave %q", got)
	}
}

func TestOpenOnlyNotFoundIsAbsent(t *testing.T) {
	dir := tempDir(t)
	writeFile(t, filepath.Join(dir, "d", "f.txt"), "x")
	writeFile(t, filepath.Join(dir, "plain.txt"), "x")
	writeFile(t, filepath.Join(dir, "held.txt"), "x")
	b := openBase(t, dir)
	for _, parts := range [][]string{
		{"missing"},
		{"d", "missing"},
		{"missing", "f.txt"},
		{"plain.txt", "f.txt"}, // a file where a folder should be
	} {
		if h, err := b.Open(Read, parts...); !errors.Is(err, ErrNotFound) {
			if h != nil {
				h.Close()
			}
			t.Errorf("Open(%q) = %v, want ErrNotFound", parts, err)
		}
	}
	holdAlone(t, filepath.Join(dir, "held.txt"))
	h, err := b.Open(Read, "held.txt")
	if err == nil {
		h.Close()
		t.Fatal("a file held with no sharing was opened for reading")
	}
	if errors.Is(err, ErrNotFound) {
		t.Errorf("a sharing violation was reported as not found: %v", err)
	}
	if !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
		t.Errorf("want the sharing violation inside the error, got %v", err)
	}
}

func TestOpenRefusesNamesThatAreNotOnePart(t *testing.T) {
	dir := tempDir(t)
	writeFile(t, filepath.Join(dir, "real", "f.txt"), "x")
	writeFile(t, filepath.Join(dir, "a", "b"), "x")
	b := openBase(t, dir)
	for _, name := range []string{"", ".", "..", `a\b`, "a/b", "f:s", "re*", "r?al", "a<b", "a>b", `a"b`, "a\x00b", `real\f.txt`, "r\xffal"} {
		h, err := b.Open(Read, name)
		if h != nil {
			h.Close()
		}
		if err != ErrBadName {
			t.Errorf("Open(%q) = %v, want ErrBadName", name, err)
		}
		if _, err := b.Entry(name); err != ErrBadName {
			t.Errorf("Entry(%q) = %v, want ErrBadName", name, err)
		}
	}
	// a bad part after a good one
	if _, err := b.Open(Read, "real", `x\y`); err != ErrBadName {
		t.Errorf("second part: %v", err)
	}
}

func TestOpenReadsThroughTheCheckedHandle(t *testing.T) {
	dir := tempDir(t)
	writeFile(t, filepath.Join(dir, "a.txt"), "first")
	b := openBase(t, dir)
	h, err := b.Open(Read, "a.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	if err := os.Rename(filepath.Join(dir, "a.txt"), filepath.Join(dir, "old.txt")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "a.txt"), "second")
	got, err := h.ReadAll(100)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "first" {
		t.Errorf("got %q, want the content of the file that was checked", got)
	}
}

func TestLookWorksOnAFileSomeoneHoldsAlone(t *testing.T) {
	dir := tempDir(t)
	writeFile(t, filepath.Join(dir, "f.txt"), "12345")
	holdAlone(t, filepath.Join(dir, "f.txt"))
	b := openBase(t, dir)
	h, err := b.Open(Look, "f.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	info, err := h.Info()
	if err != nil {
		t.Fatal(err)
	}
	if info.Size != 5 {
		t.Errorf("Size %d", info.Size)
	}
	if info.ModTime.IsZero() || info.Attributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0 {
		t.Errorf("%+v", info)
	}
}

func TestEntryDoesNotOpenTheName(t *testing.T) {
	dir := tempDir(t)
	writeFile(t, filepath.Join(dir, "held.txt"), "x")
	writeFile(t, filepath.Join(dir, "real", "f.txt"), "x")
	mkJunction(t, filepath.Join(dir, "jn"), filepath.Join(dir, "real"))
	holdAlone(t, filepath.Join(dir, "held.txt"))
	b := openBase(t, dir)

	e, err := b.Entry("held.txt")
	if err != nil {
		t.Fatal(err)
	}
	if e.Name != "held.txt" || e.IsDir() || e.IsLink() {
		t.Errorf("%+v", e)
	}
	e, err = b.Entry("jn")
	if err != nil || !e.IsLink() || !e.IsDir() || e.Tag != 0xA0000003 {
		t.Errorf("jn: %+v, %v", e, err)
	}
	e, err = b.Entry("JN")
	if err != nil || !e.IsLink() || e.Name != "jn" {
		t.Errorf("JN: %+v, %v", e, err)
	}
	if e, err = b.Entry("real"); err != nil || !e.IsDir() || e.IsLink() || e.Tag != 0 {
		t.Errorf("real: %+v, %v", e, err)
	}
	if _, err := b.Entry("missing"); err != ErrNotFound {
		t.Errorf("missing: %v", err)
	}
	// a name that is a prefix of another is not found
	if _, err := b.Entry("rea"); err != ErrNotFound {
		t.Errorf("rea: %v", err)
	}
}

func TestReadAllRefusesALongFile(t *testing.T) {
	dir := tempDir(t)
	writeFile(t, filepath.Join(dir, "f.txt"), "12345678901")
	writeFile(t, filepath.Join(dir, "d", "x"), "x")
	b := openBase(t, dir)
	h, err := b.Open(Read, "f.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	if _, err := h.ReadAll(10); err != ErrTooLong {
		t.Errorf("max 10: %v", err)
	}
	got, err := h.ReadAll(11)
	if err != nil || string(got) != "12345678901" {
		t.Errorf("max 11: %q, %v", got, err)
	}
	d, err := b.Open(Read, "d")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.ReadAll(100); err == nil {
		t.Error("a folder was read as a file")
	}
}

func TestHoldBlocksWritersUntilClose(t *testing.T) {
	dir := tempDir(t)
	f := filepath.Join(dir, "f.txt")
	writeFile(t, f, "content")
	b := openBase(t, dir)
	h, err := b.Open(Hold, "f.txt")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(f); err != nil || string(got) != "content" {
		t.Errorf("reading while held: %q, %v", got, err)
	}
	if err := os.WriteFile(f, []byte("other"), 0o644); err == nil {
		t.Error("a write worked while the file was held")
	}
	if err := os.Rename(f, filepath.Join(dir, "g.txt")); err == nil {
		t.Error("a rename worked while the file was held")
	}
	if got, err := h.ReadAll(100); err != nil || string(got) != "content" {
		t.Errorf("ReadAll: %q, %v", got, err)
	}
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f, []byte("other"), 0o644); err != nil {
		t.Errorf("a write after Close: %v", err)
	}
}

func TestFinalPathGivesTheTrueName(t *testing.T) {
	dir := tempDir(t)
	if err := os.Mkdir(filepath.Join(dir, "MixedCase"), 0o755); err != nil {
		t.Fatal(err)
	}
	b := openBase(t, dir)
	h, err := b.Open(Read, "mixedcase")
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	p, err := h.FinalPath()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(p, `\MixedCase`) || strings.HasPrefix(p, `\\?\`) {
		t.Errorf("FinalPath %q", p)
	}
	if want := filepath.Join(dir, "MixedCase"); !strings.EqualFold(p, want) {
		t.Errorf("FinalPath %q, want %q", p, want)
	}
}

func TestCloseIsHarmlessTwice(t *testing.T) {
	dir := tempDir(t)
	b, err := OpenBase(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	if err := b.Close(); err != nil {
		t.Errorf("second Close: %v", err)
	}
}

func TestIsLink(t *testing.T) {
	const reparse, dir = 0x400, 0x10
	cases := []struct {
		attrs, tag uint32
		want       bool
	}{
		{reparse, 0xA0000003, true},       // junction
		{reparse | dir, 0xA000000C, true}, // symbolic link
		{reparse, 0x9000001A, false},      // a OneDrive placeholder
		{reparse, 0x8000001B, false},      // an app execution alias
		{0, 0xA0000003, false},            // no reparse attribute
		{dir, 0, false},
	}
	for _, c := range cases {
		if got := IsLink(c.attrs, c.tag); got != c.want {
			t.Errorf("IsLink(%#x, %#x) = %v", c.attrs, c.tag, got)
		}
	}
}

func TestParseReparse(t *testing.T) {
	enc := func(s string) []byte {
		var b []byte
		for _, u := range utf16.Encode([]rune(s)) {
			b = binary.LittleEndian.AppendUint16(b, u)
		}
		return b
	}
	buffer := func(tag uint32, sub, print string, flags uint32) []byte {
		subB, printB := enc(sub), enc(print)
		var buf []byte
		buf = binary.LittleEndian.AppendUint32(buf, tag)
		buf = binary.LittleEndian.AppendUint16(buf, 0) // data length, not used by the parser
		buf = binary.LittleEndian.AppendUint16(buf, 0)
		buf = binary.LittleEndian.AppendUint16(buf, 0)                   // substitute name offset
		buf = binary.LittleEndian.AppendUint16(buf, uint16(len(subB)))   // and length
		buf = binary.LittleEndian.AppendUint16(buf, uint16(len(subB)))   // print name offset
		buf = binary.LittleEndian.AppendUint16(buf, uint16(len(printB))) // and length
		if tag == ioReparseTagSymlink {
			buf = binary.LittleEndian.AppendUint32(buf, flags)
		}
		buf = append(buf, subB...)
		return append(buf, printB...)
	}
	for _, c := range []struct {
		name string
		buf  []byte
		want string
		rel  bool
		ok   bool
	}{
		{"junction", buffer(ioReparseTagMountPoint, `\??\C:\real`, `C:\real`, 0), `\??\C:\real`, false, true},
		{"absolute symlink", buffer(ioReparseTagSymlink, `\??\D:\x`, `D:\x`, 0), `\??\D:\x`, false, true},
		{"relative symlink", buffer(ioReparseTagSymlink, `..\x`, `..\x`, 1), `..\x`, true, true},
		{"network symlink", buffer(ioReparseTagSymlink, `\??\UNC\s\share`, `\\s\share`, 0), `\??\UNC\s\share`, false, true},
		{"another kind of reparse point", buffer(0x9000001A, "x", "x", 0), "", false, false},
		{"too short", []byte{3, 0, 0}, "", false, false},
		{"offsets past the end", append(buffer(ioReparseTagMountPoint, `\??\C:\a`, `C:\a`, 0)[:20], 1), "", false, false},
	} {
		got, rel, ok := parseReparse(c.buf)
		if got != c.want || rel != c.rel || ok != c.ok {
			t.Errorf("%s: got %q %v %v, want %q %v %v", c.name, got, rel, ok, c.want, c.rel, c.ok)
		}
	}
}

var procGetProcessHandleCount = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetProcessHandleCount")

func handleCount(t *testing.T) uint32 {
	t.Helper()
	var n uint32
	cur, _ := windows.GetCurrentProcess()
	if r, _, err := procGetProcessHandleCount.Call(uintptr(cur), uintptr(unsafe.Pointer(&n))); r == 0 {
		t.Fatal(err)
	}
	return n
}

func TestEveryPathClosesWhatItOpened(t *testing.T) {
	dir := tempDir(t)
	writeFile(t, filepath.Join(dir, "real", "f.txt"), "x")
	writeFile(t, filepath.Join(dir, "d", "e", "f.txt"), "x")
	mkJunction(t, filepath.Join(dir, "d", "jn"), filepath.Join(dir, "real"))
	b := openBase(t, dir)
	round := func() {
		for _, parts := range [][]string{
			{"d", "e", "f.txt"}, {"d", "jn", "f.txt"}, {"d", "missing", "f.txt"}, {"d", "e", "f.txt", "x"},
			{"d", `a\b`}, {"d", "jn"},
		} {
			if h, err := b.Open(Read, parts...); err == nil {
				h.Close()
			}
		}
		d, err := b.Open(Read, "d")
		if err != nil {
			t.Fatal(err)
		}
		d.Walk(context.Background(), func(string, Entry) bool { return true })
		d.List()
		d.Entry("e")
		d.Close()
	}
	for i := 0; i < 100; i++ { // lets the runtime start the threads it will want
		round()
	}
	before := handleCount(t)
	for i := 0; i < 300; i++ {
		round()
	}
	if after := handleCount(t); after > before+50 { // a leak grows at least once a round
		t.Errorf("handles grew from %d to %d", before, after)
	}
}

func TestMethodsOfAClosedHandleFail(t *testing.T) {
	dir := tempDir(t)
	writeFile(t, filepath.Join(dir, "f.txt"), "x")
	b, err := OpenBase(dir)
	if err != nil {
		t.Fatal(err)
	}
	b.Close()
	if _, err := b.Open(Read, "f.txt"); err == nil {
		t.Error("Open on a closed handle")
	}
	if _, err := b.Entry("f.txt"); err == nil {
		t.Error("Entry on a closed handle")
	}
	if _, err := b.List(); err == nil {
		t.Error("List on a closed handle")
	}
}

// mkTree makes a folder, a file, a junction and a name ending in a dot.
func mkTree(t *testing.T) (dir string) {
	dir = tempDir(t)
	writeFile(t, filepath.Join(dir, "file.txt"), "x")
	writeFile(t, filepath.Join(dir, "folder", "inner.txt"), "x")
	writeFile(t, filepath.Join(dir, "elsewhere", "secret.txt"), "x")
	mkJunction(t, filepath.Join(dir, "jn"), filepath.Join(dir, "elsewhere"))
	writeExact(t, filepath.Join(dir, "x."), "dot")
	return dir
}

func TestListGivesNamesAndTags(t *testing.T) {
	dir := tempDir(t)
	writeFile(t, filepath.Join(dir, "file.txt"), "x")
	writeFile(t, filepath.Join(dir, "folder", "inner.txt"), "x")
	writeFile(t, filepath.Join(dir, "elsewhere", "secret.txt"), "x")
	mkJunction(t, filepath.Join(dir, "jn"), filepath.Join(dir, "elsewhere"))
	writeExact(t, filepath.Join(dir, "x."), "dot")
	b := openBase(t, dir)
	list, err := b.List()
	if err != nil {
		t.Fatal(err)
	}
	type shape struct{ dir, link bool }
	want := map[string]shape{
		"file.txt":  {false, false},
		"folder":    {true, false},
		"elsewhere": {true, false},
		"jn":        {true, true},
		"x.":        {false, false},
	}
	if len(list) != len(want) {
		t.Errorf("got %d entries: %+v", len(list), list)
	}
	for _, e := range list {
		w, ok := want[e.Name]
		if !ok {
			t.Errorf("unexpected entry %q", e.Name)
			continue
		}
		if e.IsDir() != w.dir || e.IsLink() != w.link {
			t.Errorf("%q: IsDir %v, IsLink %v", e.Name, e.IsDir(), e.IsLink())
		}
		if w.link && e.Tag != 0xA0000003 {
			t.Errorf("%q: Tag %#x", e.Name, e.Tag)
		}
		if !w.link && e.Tag != 0 {
			t.Errorf("%q: Tag %#x, want 0", e.Name, e.Tag)
		}
		delete(want, e.Name)
	}
	for name := range want {
		t.Errorf("missing entry %q", name)
	}
}

func TestListManyEntries(t *testing.T) {
	dir := tempDir(t)
	for i := 0; i < 3000; i++ {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("file-with-a-longish-name-%05d.txt", i)), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	b := openBase(t, dir)
	list, err := b.List()
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]int{}
	for _, e := range list {
		seen[e.Name]++
	}
	if len(list) != 3000 || len(seen) != 3000 {
		t.Errorf("%d entries, %d different", len(list), len(seen))
	}
	// the listing can be asked for again
	if again, err := b.List(); err != nil || len(again) != 3000 {
		t.Errorf("second List: %d entries, %v", len(again), err)
	}
}

func TestWalkVisitsEverythingOnce(t *testing.T) {
	dir := tempDir(t)
	files := []string{`a.txt`, `d1\b.txt`, `d1\d2\c.txt`, `d1\d2\d3\d.txt`, `e\f.txt`}
	for _, f := range files {
		writeFile(t, filepath.Join(dir, f), "x")
	}
	want := map[string]bool{}
	for _, f := range append(files, "d1", `d1\d2`, `d1\d2\d3`, "e") {
		want[f] = true
	}
	b := openBase(t, dir)
	got := map[string]int{}
	err := b.Walk(context.Background(), func(rel string, e Entry) bool {
		got[rel]++
		return true
	})
	if err != nil {
		t.Fatal(err)
	}
	for p, n := range got {
		if !want[p] || n != 1 {
			t.Errorf("visited %q %d times", p, n)
		}
	}
	for p := range want {
		if got[p] == 0 {
			t.Errorf("never visited %q", p)
		}
	}
}

func TestWalkNeverEntersALink(t *testing.T) {
	dir := mkTree(t)
	base := filepath.Join(dir, "tree")
	if err := os.Mkdir(base, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(base, "own.txt"), "x")
	mkJunction(t, filepath.Join(base, "jn"), filepath.Join(dir, "elsewhere"))
	b := openBase(t, base)
	var seen []string
	var sawLink bool
	err := b.Walk(context.Background(), func(rel string, e Entry) bool {
		seen = append(seen, rel)
		if rel == "jn" {
			sawLink = e.IsLink()
		}
		return true // always asks to enter, links too
	})
	if err != nil {
		t.Fatal(err)
	}
	if !sawLink {
		t.Errorf("the junction was not visited as a link: %v", seen)
	}
	for _, p := range seen {
		if strings.HasSuffix(p, "secret.txt") {
			t.Errorf("walked into the junction: %q", p)
		}
	}
}

func TestWalkEntersOnlyWhenTold(t *testing.T) {
	dir := tempDir(t)
	writeFile(t, filepath.Join(dir, "skip", "inside.txt"), "x")
	writeFile(t, filepath.Join(dir, "go", "inside.txt"), "x")
	b := openBase(t, dir)
	var seen []string
	err := b.Walk(context.Background(), func(rel string, e Entry) bool {
		seen = append(seen, rel)
		return rel != "skip"
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range seen {
		if strings.HasPrefix(p, `skip\`) {
			t.Errorf("entered skip: %q", p)
		}
	}
	if len(seen) != 3 {
		t.Errorf("visited %v", seen)
	}
}

func TestWalkStopsWhenContextEnds(t *testing.T) {
	dir := tempDir(t)
	writeFile(t, filepath.Join(dir, "a", "b.txt"), "x")
	writeFile(t, filepath.Join(dir, "c.txt"), "x")
	b := openBase(t, dir)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	n := 0
	err := b.Walk(ctx, func(string, Entry) bool {
		n++
		cancel()
		return true
	})
	if err != context.Canceled {
		t.Errorf("got %v", err)
	}
	if n != 1 {
		t.Errorf("visit called %d times", n)
	}
}

func TestWalkNoticesAFolderThatBecameALink(t *testing.T) {
	dir := tempDir(t)
	writeFile(t, filepath.Join(dir, "a", "inside.txt"), "x")
	writeFile(t, filepath.Join(dir, "other", "secret.txt"), "x")
	b := openBase(t, dir)
	var seen []string
	err := b.Walk(context.Background(), func(rel string, e Entry) bool {
		seen = append(seen, rel)
		if rel == "a" { // after it was listed, before it is entered
			if err := os.Rename(filepath.Join(dir, "a"), filepath.Join(dir, "a-away")); err != nil {
				t.Fatal(err)
			}
			mkJunction(t, filepath.Join(dir, "a"), filepath.Join(dir, "other"))
		}
		return true
	})
	var le *LinkError
	if !errors.As(err, &le) || le.Index != 0 {
		t.Fatalf("want a *LinkError, got %v", err)
	}
	for _, p := range seen {
		if strings.HasSuffix(p, "secret.txt") {
			t.Errorf("walked into the swapped junction: %q", p)
		}
	}
}

func TestBaseText(t *testing.T) {
	const guid = "{12345678-1234-1234-1234-123456789abc}"
	ok := []struct{ in, full string }{
		{`C:\`, `\\?\C:\`},
		{`c:\dev\x`, `\\?\c:\dev\x`},
		{`C:/dev/x`, `\\?\C:\dev\x`},
		{`C:\dev\..\x`, `\\?\C:\x`},
		{`\\?\C:\dev`, `\\?\C:\dev`},
		{`\\?\Volume` + guid + `\`, `\\?\Volume` + guid + `\`},
		{`\\?\volume` + guid + `\sub`, `\\?\volume` + guid + `\sub`},
	}
	for _, c := range ok {
		full, _, err := baseText(c.in)
		if err != nil || full != c.full {
			t.Errorf("baseText(%q) = %q, %v; want %q", c.in, full, err, c.full)
		}
	}
	for _, in := range []string{
		`\\h\s`, `\\h\s\x`, `//h/s`, `//h/s/x`,
		`\\?\UNC\h\s`, `\\?\unc\h\s`, `\\?\Unc\h\s\x`,
		`\??\UNC\h\s`, `\??\C:\x`,
		`\\.\C:\x`, `\\.\UNC\h\s`,
		`\\?\Global\C:\x`, `\\?\Global\UNC\h\s`, `\\?\GLOBALROOT\??\C:\x`, `\\?\GLOBALROOT\Device\Mup\h\s`,
		`\\?\Volume\x`, `\\?\Volume{notaguid}\`, `\\?\Volume` + guid, `\\?\Volume` + guid + `x\`,
		`\\?\C:`, `\\?\C:x`, `\\?\`, `\\?\pipe\x`,
		`C:x`, `C:`, ``, `\x`, `rel\x`, `.`, `..\x`, `C:\a:b`, `C:\a\f::$DATA`, "C:\\a\x00b", `1:\x`,
	} {
		if full, _, err := baseText(in); err == nil {
			t.Errorf("baseText(%q) accepted it as %q", in, full)
		}
	}
}

func TestOpenBaseOpensDriveAndVolumeForms(t *testing.T) {
	dir := tempDir(t)
	writeFile(t, filepath.Join(dir, "f.txt"), "x")
	for _, p := range []string{dir, ext(dir), strings.ToLower(dir), strings.ReplaceAll(dir, `\`, "/")} {
		b, err := OpenBase(p)
		if err != nil {
			t.Errorf("OpenBase(%q): %v", p, err)
			continue
		}
		if got := readVia(t, b, "f.txt"); got != "x" {
			t.Errorf("OpenBase(%q): read %q", p, got)
		}
		b.Close()
	}
	// a volume by its name, taken from this machine's own drive letter
	root, _ := windows.UTF16PtrFromString(filepath.VolumeName(dir) + `\`)
	buf := make([]uint16, 128)
	if err := windows.GetVolumeNameForVolumeMountPoint(root, &buf[0], uint32(len(buf))); err != nil {
		t.Skip("no volume name for this drive:", err)
	}
	vol := windows.UTF16ToString(buf)
	b, err := OpenBase(vol)
	if err != nil {
		t.Fatalf("OpenBase(%q): %v", vol, err)
	}
	defer b.Close()
	parts := strings.Split(strings.TrimPrefix(dir, filepath.VolumeName(dir)+`\`), `\`)
	if got := readVia(t, b, append(parts, "f.txt")...); got != "x" {
		t.Errorf("by the volume name: %q", got)
	}
}

func TestNamesLongerThanWindowsAllowsAreBad(t *testing.T) {
	dir := tempDir(t)
	writeFile(t, filepath.Join(dir, "a"), "x")
	b := openBase(t, dir)
	for _, n := range []int{256, 300, 32768, 32769, 65536 + 1} {
		name := strings.Repeat("a", n)
		if _, err := b.Entry(name); err != ErrBadName {
			t.Errorf("Entry of %d units: %v", n, err)
		}
		if h, err := b.Open(Read, name); err != ErrBadName {
			if h != nil {
				h.Close()
			}
			t.Errorf("Open of %d units: %v", n, err)
		}
	}
	// 255 units is fine, and is only absent; so is a name of 128 characters outside the BMP (256 units is not)
	if _, err := b.Entry(strings.Repeat("a", 255)); err != ErrNotFound {
		t.Errorf("255 units: %v", err)
	}
	if _, err := b.Entry(strings.Repeat("\U0001F600", 127)); err != ErrNotFound {
		t.Errorf("254 units: %v", err)
	}
	if _, err := b.Entry(strings.Repeat("\U0001F600", 128)); err != ErrBadName {
		t.Errorf("256 units: %v", err)
	}
}

func fourFiles(t *testing.T) (string, *Handle) {
	dir := tempDir(t)
	for _, n := range []string{"a.txt", "b.txt", "c.txt"} {
		writeFile(t, filepath.Join(dir, n), "x")
	}
	writeFile(t, filepath.Join(dir, "dd", "inner.txt"), "x")
	return dir, openBase(t, dir)
}

func names(es []Entry) []string {
	var out []string
	for _, e := range es {
		out = append(out, e.Name)
	}
	sort.Strings(out)
	return out
}

func TestListIsCompleteAfterAnEntry(t *testing.T) {
	_, b := fourFiles(t)
	if _, err := b.Entry("b.txt"); err != nil {
		t.Fatal(err)
	}
	l, err := b.List()
	if err != nil {
		t.Fatal(err)
	}
	if got := names(l); strings.Join(got, ",") != "a.txt,b.txt,c.txt,dd" {
		t.Errorf("List after Entry gave %v", got)
	}
}

func TestEntryIsRightAfterAList(t *testing.T) {
	_, b := fourFiles(t)
	if _, err := b.List(); err != nil {
		t.Fatal(err)
	}
	if e, err := b.Entry("c.txt"); err != nil || e.Name != "c.txt" {
		t.Errorf("Entry(c.txt) = %+v, %v", e, err)
	}
	if _, err := b.Entry("missing"); err != ErrNotFound {
		t.Errorf("Entry(missing) = %v", err)
	}
}

func TestTwoEntriesInARow(t *testing.T) {
	_, b := fourFiles(t)
	for _, name := range []string{"b.txt", "a.txt", "dd", "c.txt", "b.txt"} {
		e, err := b.Entry(name)
		if err != nil || e.Name != name {
			t.Errorf("Entry(%q) = %+v, %v", name, e, err)
		}
	}
	if _, err := b.Entry("nope"); err != ErrNotFound {
		t.Errorf("nope: %v", err)
	}
	if e, err := b.Entry("a.txt"); err != nil || e.Name != "a.txt" {
		t.Errorf("after a miss: %+v, %v", e, err)
	}
}

func TestWalkIsCompleteAfterAnOpen(t *testing.T) {
	dir := tempDir(t)
	writeFile(t, filepath.Join(dir, ".git", "HEAD"), "x")
	writeFile(t, filepath.Join(dir, "src", "main.go"), "x")
	writeFile(t, filepath.Join(dir, "z.txt"), "x")
	b := openBase(t, dir)
	h, err := b.Open(Look, ".git") // checked first, as a repo reader would
	if err != nil {
		t.Fatal(err)
	}
	h.Close()
	var seen []string
	err = b.Walk(context.Background(), func(rel string, e Entry) bool { seen = append(seen, rel); return true })
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(seen)
	if got := strings.Join(seen, ","); got != `.git,.git\HEAD,src,src\main.go,z.txt` {
		t.Errorf("Walk after Open saw %v", seen)
	}
}

func TestWalkChecksTheContextWhileReadingAFolder(t *testing.T) {
	dir := tempDir(t)
	for i := 0; i < 3000; i++ {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("file-with-a-longish-name-%05d.txt", i)), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	b := openBase(t, dir)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	refills := 0
	afterListBuffer = func() {
		refills++
		cancel()
	}
	defer func() { afterListBuffer = nil }()
	visited := 0
	err := b.Walk(ctx, func(string, Entry) bool { visited++; return true })
	if err != context.Canceled {
		t.Errorf("got %v", err)
	}
	if refills != 1 || visited != 0 {
		t.Errorf("%d buffers were read and %d entries visited after the context ended", refills, visited)
	}
}

func u16(s string) []uint16 { return utf16.Encode([]rune(s)) }

func TestMatchName(t *testing.T) {
	long, short := u16("A-Long-Folder-Name"), u16("A-LONG~1")
	for _, c := range []struct {
		asked string
		want  error
	}{
		{"A-Long-Folder-Name", nil},
		{"a-long-folder-name", nil},
		{"A-LONG~1", nil},
		{"a-long~1", nil},
		{"A-LONG~2", ErrNameMismatch},
		{"A-Long-Folder-Nam", ErrNameMismatch},
		{"b", ErrNameMismatch},
	} {
		if got := matchName(long, short, u16(c.asked)); got != c.want {
			t.Errorf("matchName(%q) = %v, want %v", c.asked, got, c.want)
		}
	}
	if got := matchName(long, nil, u16("A-LONG~1")); got != ErrNameMismatch {
		t.Errorf("a short name the entry does not have: %v", got)
	}
	if got := matchName(nil, nil, u16("x")); got != ErrNameMismatch {
		t.Errorf("an empty answer: %v", got)
	}
}

// shortOf asks Windows for the 8.3 name of a path, and skips the test when there is none.
func shortOf(t *testing.T, path string) string {
	t.Helper()
	long, _ := windows.UTF16PtrFromString(path)
	buf := make([]uint16, 1024)
	n, err := windows.GetShortPathName(long, &buf[0], uint32(len(buf)))
	if err != nil || n == 0 {
		t.Skip("this volume gives no short names:", err)
	}
	short := filepath.Base(windows.UTF16ToString(buf[:n]))
	if strings.EqualFold(short, filepath.Base(path)) {
		t.Skip("short names are off on this volume")
	}
	return short
}

func TestShortNameResolvesToTheLongEntry(t *testing.T) {
	dir := tempDir(t)
	writeFile(t, filepath.Join(dir, "a-long-folder-name", "f.txt"), "x")
	writeFile(t, filepath.Join(dir, "a-long-file-name.txt"), "file")
	writeFile(t, filepath.Join(dir, "real-target-folder", "g.txt"), "x")
	mkJunction(t, filepath.Join(dir, "a-long-junction-name"), filepath.Join(dir, "real-target-folder"))
	shortDir := shortOf(t, filepath.Join(dir, "a-long-folder-name"))
	shortFile := shortOf(t, filepath.Join(dir, "a-long-file-name.txt"))
	shortJn := shortOf(t, filepath.Join(dir, "a-long-junction-name"))
	b := openBase(t, dir)

	e, err := b.Entry(shortDir)
	if err != nil || e.Name != "a-long-folder-name" || !e.IsDir() {
		t.Errorf("Entry(%q) = %+v, %v", shortDir, e, err)
	}
	h, err := b.Open(Read, shortDir, "f.txt")
	if err != nil {
		t.Fatalf("Open(%q): %v", shortDir, err)
	}
	if want := filepath.Join(dir, "a-long-folder-name", "f.txt"); h.Path() != want {
		t.Errorf("Path() = %q, want the long names %q", h.Path(), want)
	}
	if got, _ := h.ReadAll(10); string(got) != "x" {
		t.Errorf("read %q", got)
	}
	h.Close()
	if got := readVia(t, b, shortFile); got != "file" {
		t.Errorf("by the short name of a file: %q", got)
	}
	// a link found by its short name is described with its long name
	_, err = b.Open(Read, shortJn, "g.txt")
	var le *LinkError
	if !errors.As(err, &le) || le.Path != filepath.Join(dir, "a-long-junction-name") {
		t.Errorf("link by its short name: %v", err)
	}
	// the long name in another letter case is the same entry
	if e, err := b.Entry("A-LONG-FOLDER-NAME"); err != nil || e.Name != "a-long-folder-name" {
		t.Errorf("other case: %+v, %v", e, err)
	}
	// a short-looking name that belongs to nothing is only absent
	if _, err := b.Entry("ZZZZZZ~1"); err != ErrNotFound {
		t.Errorf("ZZZZZZ~1: %v", err)
	}
}

func TestEntryRetriesOnAFreshViewWhenTheFirstAnswerIsWrong(t *testing.T) {
	dir := tempDir(t)
	writeFile(t, filepath.Join(dir, "a.txt"), "x")
	writeFile(t, filepath.Join(dir, "b.txt"), "x")
	b := openBase(t, dir)
	calls := 0
	afterEntryQuery = func(answer []byte) {
		calls++
		if calls == 1 { // a handle that answers for the name it was asked before
			copy(answer[94:], []byte{'z', 0})
		}
	}
	defer func() { afterEntryQuery = nil }()
	e, err := b.Entry("a.txt")
	if err != nil || e.Name != "a.txt" {
		t.Errorf("Entry = %+v, %v", e, err)
	}
	if calls != 2 {
		t.Errorf("%d queries, want the wrong one and one retry", calls)
	}
}

func TestEntryGivesTheDistinctErrorWhenTheAnswerStaysWrong(t *testing.T) {
	dir := tempDir(t)
	writeFile(t, filepath.Join(dir, "a.txt"), "x")
	b := openBase(t, dir)
	afterEntryQuery = func(answer []byte) { copy(answer[94:], []byte{'z', 0}) }
	defer func() { afterEntryQuery = nil }()
	_, err := b.Entry("a.txt")
	if err != ErrNameMismatch || errors.Is(err, ErrNotFound) {
		t.Errorf("Entry = %v", err)
	}
	if h, err := b.Open(Read, "a.txt"); err != ErrNameMismatch {
		if h != nil {
			h.Close()
		}
		t.Errorf("Open = %v", err)
	}
}

func TestEntryAsksTheFolderOnceWhenTheAnswerIsRight(t *testing.T) {
	dir := tempDir(t)
	writeFile(t, filepath.Join(dir, "a.txt"), "x")
	b := openBase(t, dir)
	calls := 0
	afterEntryQuery = func([]byte) { calls++ }
	defer func() { afterEntryQuery = nil }()
	for i := 0; i < 3; i++ {
		if _, err := b.Entry("a.txt"); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 3 {
		t.Errorf("%d answers for 3 lookups", calls)
	}
}

func BenchmarkEntry(b *testing.B) {
	dir, _ := filepath.EvalSymlinks(b.TempDir())
	for i := 0; i < 200; i++ {
		os.WriteFile(filepath.Join(dir, fmt.Sprintf("file-%03d.txt", i)), nil, 0o644)
	}
	base, err := OpenBase(dir)
	if err != nil {
		b.Fatal(err)
	}
	defer base.Close()
	b.Run("present", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			if _, err := base.Entry("file-150.txt"); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("missing", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			if _, err := base.Entry("nothing-here.txt"); err != ErrNotFound {
				b.Fatal(err)
			}
		}
	})
}

func TestWalkCallsVisitBeforeTheFolderIsFullyRead(t *testing.T) {
	dir := tempDir(t)
	for i := 0; i < 3000; i++ {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("file-with-a-longish-name-%05d.txt", i)), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	b := openBase(t, dir)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	buffers := 0
	afterListBuffer = func() { buffers++ }
	defer func() { afterListBuffer = nil }()
	visited, buffersAtStop := 0, 0
	err := b.Walk(ctx, func(string, Entry) bool {
		visited++
		if visited == 100 {
			buffersAtStop = buffers
			cancel()
		}
		return true
	})
	if err != context.Canceled {
		t.Errorf("got %v", err)
	}
	if visited != 100 || buffersAtStop != 1 || buffers != 1 {
		t.Errorf("visited %d, buffers read when it stopped %d, in all %d; want 100, 1, 1", visited, buffersAtStop, buffers)
	}
}

func TestWalkVisitsAFoldersOwnEntriesBeforeItsSubfolders(t *testing.T) {
	dir := tempDir(t)
	writeFile(t, filepath.Join(dir, "a", "inner.txt"), "x")
	writeFile(t, filepath.Join(dir, "b", "inner.txt"), "x")
	writeFile(t, filepath.Join(dir, "c.txt"), "x")
	writeFile(t, filepath.Join(dir, "d.txt"), "x")
	b := openBase(t, dir)
	var seen []string
	if err := b.Walk(context.Background(), func(rel string, e Entry) bool { seen = append(seen, rel); return true }); err != nil {
		t.Fatal(err)
	}
	lastOwn, firstBelow := -1, len(seen)
	for i, p := range seen {
		if strings.Contains(p, `\`) {
			if i < firstBelow {
				firstBelow = i
			}
		} else {
			lastOwn = i
		}
	}
	if len(seen) != 6 || lastOwn > firstBelow {
		t.Errorf("order %v", seen)
	}
}

func TestWalkIsCompleteWhenVisitUsesTheSameHandle(t *testing.T) {
	dir := tempDir(t)
	for i := 0; i < 3000; i++ {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("file-with-a-longish-name-%05d.txt", i)), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	b := openBase(t, dir)
	visited := 0
	err := b.Walk(context.Background(), func(rel string, e Entry) bool {
		visited++
		if _, err := b.Entry(rel); err != nil {
			t.Errorf("Entry(%q): %v", rel, err)
		}
		if h, err := b.Open(Look, rel); err != nil {
			t.Errorf("Open(%q): %v", rel, err)
		} else {
			h.Close()
		}
		return true
	})
	if err != nil || visited != 3000 {
		t.Errorf("visited %d of 3000, err %v", visited, err)
	}
}

func TestAPanicInVisitClosesTheFolders(t *testing.T) {
	dir := tempDir(t)
	writeFile(t, filepath.Join(dir, "d1", "d2", "d3", "f.txt"), "x")
	b := openBase(t, dir)
	run := func() {
		defer func() { recover() }()
		b.Walk(context.Background(), func(rel string, e Entry) bool {
			if strings.HasSuffix(rel, "f.txt") {
				panic("visit failed")
			}
			return true
		})
	}
	for i := 0; i < 50; i++ {
		run()
	}
	before := handleCount(t)
	for i := 0; i < 100; i++ { // three folders leak every time if they are not closed
		run()
	}
	if after := handleCount(t); after > before+50 {
		t.Errorf("handles grew from %d to %d", before, after)
	}
}
