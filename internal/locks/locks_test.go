package locks

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/DanielTso/shell_tools/internal/winproc"
)

// TestMain lets the test binary act as a helper: it holds the files named after
// "--" open until a line saying "close" arrives on stdin. Tests only ever stop
// helpers that they started themselves.
func TestMain(m *testing.M) {
	if os.Getenv("LOCKS_TEST_HELPER") == "1" {
		helperMain()
		return
	}
	os.Exit(m.Run())
}

func helperMain() {
	var open []*os.File
	for i, a := range os.Args {
		if a == "--" {
			for _, p := range os.Args[i+1:] {
				f, err := os.OpenFile(p, os.O_RDWR, 0)
				if err != nil {
					fmt.Println("error", err)
					os.Exit(1)
				}
				open = append(open, f)
			}
			break
		}
	}
	fmt.Println("ready")
	go func() { time.Sleep(2 * time.Minute); os.Exit(0) }() // the test stops it long before this
	sc := bufio.NewScanner(os.Stdin)
	for sc.Scan() {
		if sc.Text() == "close" {
			for _, f := range open {
				f.Close()
			}
			open = nil
			fmt.Println("closed")
		}
	}
	os.Exit(0)
}

// holder is a running copy of the test binary that holds files open.
type holder struct {
	cmd   *exec.Cmd
	stdin interface{ Write([]byte) (int, error) }
	out   *bufio.Reader
	pid   uint32
	done  chan struct{}
}

func startHolder(t *testing.T, files ...string) *holder {
	t.Helper()
	cmd := exec.Command(os.Args[0], append([]string{"-test.run=^$", "--"}, files...)...)
	cmd.Env = append(os.Environ(), "LOCKS_TEST_HELPER=1")
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	h := &holder{cmd: cmd, stdin: in, out: bufio.NewReader(out), pid: uint32(cmd.Process.Pid), done: make(chan struct{})}
	t.Cleanup(func() {
		cmd.Process.Kill() // our own child; harmless if already gone
		<-h.done
	})
	go func() { cmd.Wait(); close(h.done) }()
	if line, _ := h.out.ReadString('\n'); strings.TrimSpace(line) != "ready" {
		t.Fatalf("helper did not start: %q", line)
	}
	return h
}

// release tells the helper to close its files, and waits until it has.
func (h *holder) release(t *testing.T) {
	t.Helper()
	if _, err := h.stdin.Write([]byte("close\n")); err != nil {
		t.Fatal(err)
	}
	if line, _ := h.out.ReadString('\n'); strings.TrimSpace(line) != "closed" {
		t.Fatalf("helper did not close: %q", line)
	}
}

// tempFile makes a file in the test's own temp folder.
func tempFile(t *testing.T, name string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func pidsOf(hs []Holder) []uint32 {
	var out []uint32
	for _, h := range hs {
		out = append(out, h.PID)
	}
	return out
}

// ---- pure ----

func TestStructSizes(t *testing.T) {
	if n := unsafe.Sizeof(uniqueProcess{}); n != 12 {
		t.Errorf("uniqueProcess is %d bytes, want 12", n)
	}
	if n := unsafe.Sizeof(processInfo{}); n != 668 {
		t.Errorf("processInfo is %d bytes, want 668", n)
	}
}

func entry(pid uint32, ticks int64, app, svc string, typ uint32) processInfo {
	var in processInfo
	in.process.pid = pid
	ft := windows.Filetime{LowDateTime: uint32(ticks & 0xffffffff), HighDateTime: uint32(ticks >> 32)}
	in.process.start = ft
	copy(in.appName[:], windows.StringToUTF16(app))
	copy(in.svcName[:], windows.StringToUTF16(svc))
	in.appType = typ
	return in
}

func TestMergeJoinsServicesOfOneProcess(t *testing.T) {
	const t1 = 132_000_000_000_000_000 // FILETIME ticks: 100 ns units since 1601
	infos := []processInfo{
		entry(900, t1, "Windows Update", "wuauserv", rmService),
		entry(900, t1, "Background Intelligent Transfer", "BITS", rmService),
		entry(900, t1, "Windows Update", "wuauserv", rmService), // listed twice
		entry(12, t1, "node.exe", "", 0),
	}
	got := merge(infos)
	if len(got) != 2 || got[0].PID != 12 || got[1].PID != 900 {
		t.Fatalf("got %+v", got)
	}
	if want := []string{"BITS", "wuauserv"}; !reflect.DeepEqual(got[1].Services, want) {
		t.Errorf("services %v want %v", got[1].Services, want)
	}
	if got[0].Services == nil || len(got[0].Services) != 0 {
		t.Errorf("services of a plain program: %#v, want empty and not nil", got[0].Services)
	}
	if got[0].App != "node.exe" {
		t.Errorf("app %q", got[0].App)
	}
	if want := time.Unix(0, filetimeNs(t1)); !got[0].Started.Equal(want) {
		t.Errorf("started %v want %v", got[0].Started, want)
	}
	if merge(nil) == nil {
		t.Error("merge of nothing is nil")
	}
}

func TestMergeKeepsReusedPIDApart(t *testing.T) {
	a := int64(132_000_000_000_000_000)
	b := a + 10_000_000*60
	got := merge([]processInfo{entry(77, b, "second.exe", "", 0), entry(77, a, "first.exe", "", 0)})
	if len(got) != 2 {
		t.Fatalf("got %+v", got)
	}
	if got[0].App != "first.exe" || got[1].App != "second.exe" || !got[0].Started.Before(got[1].Started) {
		t.Errorf("not kept apart or not sorted: %+v", got)
	}
}

func TestMergePrefersAProgramNameOverAServiceName(t *testing.T) {
	a := int64(132_000_000_000_000_000)
	got := merge([]processInfo{entry(5, a, "Some Service", "svc", rmService), entry(5, a, "tool.exe", "", 0)})
	if len(got) != 1 || got[0].App != "tool.exe" || !reflect.DeepEqual(got[0].Services, []string{"svc"}) {
		t.Fatalf("got %+v", got)
	}
}

func TestErrorKinds(t *testing.T) {
	for _, c := range []struct {
		code        uint32
		unavailable bool
		denied      bool
	}{
		{0, false, false},
		{14, true, false},
		{121, true, false},
		{353, true, false},
		{5, false, true},
		{32, false, false},
		{234, false, false},
	} {
		err := rmError("RmGetList", c.code)
		if c.code == 0 {
			if err != nil {
				t.Errorf("code 0 gave %v", err)
			}
			continue
		}
		if err == nil {
			t.Fatalf("code %d gave no error", c.code)
		}
		if got := errors.Is(err, ErrUnavailable); got != c.unavailable {
			t.Errorf("code %d: unavailable=%v want %v (%v)", c.code, got, c.unavailable, err)
		}
		if got := errors.Is(err, windows.ERROR_ACCESS_DENIED); got != c.denied {
			t.Errorf("code %d: denied=%v want %v (%v)", c.code, got, c.denied, err)
		}
		if !errors.Is(err, windows.Errno(c.code)) {
			t.Errorf("code %d: original error lost (%v)", c.code, err)
		}
	}
}

func TestOnlyLookupCallsAreLoaded(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("no sources: %v", err)
	}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		lower := strings.ToLower(string(b))
		for _, banned := range []string{"rmshutdown", "rmrestart"} {
			if strings.Contains(lower, banned) {
				t.Errorf("%s mentions %s: only the lookup calls may be used", f, banned)
			}
		}
	}
	// And the four that are needed are there.
	b, _ := os.ReadFile("rm_windows.go")
	for _, want := range []string{"RmStartSession", "RmRegisterResources", "RmGetList", "RmEndSession"} {
		if !strings.Contains(string(b), `"`+want+`"`) {
			t.Errorf("%s is not loaded", want)
		}
	}
}

func TestNoFilesIsNoQuestion(t *testing.T) {
	got, err := Holders(nil)
	if got != nil || err != nil {
		t.Fatalf("got %v, %v", got, err)
	}
}

// ---- live: against files this test creates and helpers it starts ----

func TestLiveHolderHasRightPIDAndStart(t *testing.T) {
	f := tempFile(t, "held.txt")
	h := startHolder(t, f)
	got, err := Holders([]string{f})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].PID != h.pid {
		t.Fatalf("holders %v, want only %d", pidsOf(got), h.pid)
	}
	snap, err := winproc.Take()
	if err != nil {
		t.Fatal(err)
	}
	in, ok := snap.Lookup(h.pid)
	if !ok || in.Started.IsZero() {
		t.Fatal("helper not readable through winproc")
	}
	if !got[0].Started.Equal(in.Started) {
		t.Errorf("start %v, winproc says %v", got[0].Started, in.Started)
	}
	if got[0].App == "" || got[0].Services == nil {
		t.Errorf("holder %+v", got[0])
	}
}

func TestLiveMissingFileDoesNotHideAHolder(t *testing.T) {
	f := tempFile(t, "held.txt")
	missing := filepath.Join(filepath.Dir(f), "never-existed.txt")
	h := startHolder(t, f)
	got, err := Holders([]string{missing, f})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].PID != h.pid {
		t.Fatalf("holders %v, want %d", pidsOf(got), h.pid)
	}
}

func TestLiveFolderIsAccessDenied(t *testing.T) {
	dir := t.TempDir()
	_, err := Holders([]string{dir})
	if !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		t.Fatalf("a folder gave %v, want access denied", err)
	}
	if errors.Is(err, ErrUnavailable) {
		t.Error("a folder must not look like an unavailable Windows")
	}
}

func TestLiveFileNobodyHoldsHasNoHolder(t *testing.T) {
	got, err := Holders([]string{tempFile(t, "free.txt")})
	if err != nil || len(got) != 0 {
		t.Fatalf("got %v, %v", got, err)
	}
}

func TestLiveLongPath(t *testing.T) {
	dir := t.TempDir()
	for len(dir) < 280 {
		dir = filepath.Join(dir, strings.Repeat("d", 40)) // long names, so each has a short one
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Skipf("cannot create a long path: %v", err)
	}
	f := filepath.Join(dir, "held-file-with-a-long-name.txt")
	if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
		t.Skipf("cannot create a file on a long path: %v", err)
	}
	if utf16Len(f) < maxPathUnits {
		t.Fatalf("test path is only %d long", utf16Len(f))
	}
	if _, err := fit(f); err != nil {
		t.Skipf("this volume has no short names: %v", err)
	}
	h := startHolder(t, f)
	got, err := Holders([]string{f})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].PID != h.pid {
		t.Fatalf("holders %v, want %d", pidsOf(got), h.pid)
	}
}

func TestLiveLongPathWithoutShortNameIsReported(t *testing.T) {
	long := `C:\` + strings.Repeat(`x\`, 200) + "file.txt" // does not exist, so it has no short name
	if _, err := Holders([]string{long}); !errors.Is(err, ErrPathTooLong) {
		t.Fatalf("got %v, want ErrPathTooLong", err)
	}
}

func TestLiveReleasedFileHasNoHolder(t *testing.T) {
	f := tempFile(t, "held.txt")
	h := startHolder(t, f)
	got, err := Holders([]string{f})
	if err != nil || len(got) != 1 {
		t.Fatalf("before release: %v, %v", got, err)
	}
	h.release(t)
	// A new session answers for the present: the helper is still running, but no longer holds the file.
	got, err = Holders([]string{f})
	if err != nil || len(got) != 0 {
		t.Fatalf("after release: %v, %v", pidsOf(got), err)
	}
}

// filetimeNs converts FILETIME ticks to nanoseconds since 1970, as winproc does.
func filetimeNs(ticks int64) int64 {
	ft := windows.Filetime{LowDateTime: uint32(ticks & 0xffffffff), HighDateTime: uint32(ticks >> 32)}
	return ft.Nanoseconds()
}

// Restart Manager allows 64 sessions for a process. A session that is not ended
// is kept until the process ends, so many calls in a row fail on the 65th.
func TestLiveEveryCallEndsItsSession(t *testing.T) {
	f := tempFile(t, "free.txt")
	for i := 0; i < 80; i++ {
		if _, err := Holders([]string{f}); err != nil {
			t.Fatalf("call %d: %v (sessions are not being ended)", i+1, err)
		}
	}
}

// ---- exact names (version 2, rule 1) ----

func TestFitAlwaysAddsThePrefix(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{`C:\a\b.txt`, `\\?\C:\a\b.txt`},
		{`c:\a\b.txt.`, `\\?\c:\a\b.txt.`},
		{`\\?\C:\a`, `\\?\C:\a`},
		{`\\?\Volume{1234}\a`, `\\?\Volume{1234}\a`},
		{`rel\x`, `rel\x`},
		{`\\server\share\x`, `\\server\share\x`},
	} {
		got, err := fit(c.in)
		if err != nil || got != c.want {
			t.Errorf("fit(%q) = %q, %v; want %q", c.in, got, err, c.want)
		}
	}
	// A drive path of 256 units is 260 with the prefix, which is too long: it comes
	// back as its short name, or is refused. It is never handed on without the
	// prefix. This one does not exist, so it has no short name.
	long := `C:\` + strings.Repeat("a", 251) + `\x`
	if n := utf16Len(long); n != 256 {
		t.Fatalf("setup: %d units", n)
	}
	if got, err := fit(long); !errors.Is(err, ErrPathTooLong) {
		t.Errorf("a long path that has no short name gave %q, %v", got, err)
	}
	// One that has a short name comes back as it, with the prefix.
	dir := t.TempDir()
	for len(`\\?\`+dir) < 262 {
		dir = filepath.Join(dir, strings.Repeat("d", 40))
	}
	if err := os.MkdirAll(`\\?\`+dir, 0o700); err != nil {
		t.Skipf("cannot create a long path: %v", err)
	}
	if got, err := fit(dir); err != nil {
		t.Skipf("this volume has no short names: %v", err)
	} else if !strings.HasPrefix(got, `\\?\`) || utf16Len(got) >= maxPathUnits || strings.EqualFold(got, `\\?\`+dir) {
		t.Errorf("a long path came back as %q", got)
	}
}

// writeExact makes a file with a \\?\ path, which Windows takes as written.
func writeExact(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(`\\?\`+path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(`\\?\` + path) })
}

func mkdirExact(t *testing.T, path string) {
	t.Helper()
	if err := os.Mkdir(`\\?\`+path, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(`\\?\` + path) })
}

// A name that ends in a dot is a different file from the one without the dot.
// Asked the ordinary way, Windows answers for the other one.
func TestLiveHolderOfANameEndingInADot(t *testing.T) {
	dir := t.TempDir()
	plain, dotted := filepath.Join(dir, "rep.txt"), filepath.Join(dir, "rep.txt.")
	writeExact(t, plain)
	writeExact(t, dotted)

	for _, c := range []struct{ held, other string }{{dotted, plain}, {plain, dotted}} {
		h := startHolder(t, `\\?\`+c.held)
		got, err := Holders([]string{c.held})
		if err != nil || len(got) != 1 || got[0].PID != h.pid {
			t.Errorf("holders of %q: %v, %v; want only %d", c.held, pidsOf(got), err, h.pid)
		}
		got, err = Holders([]string{c.other})
		if err != nil || len(got) != 0 {
			t.Errorf("holders of %q: %v, %v; want nobody", c.other, pidsOf(got), err)
		}
		h.release(t)
	}
}

func TestLiveHolderInAFolderEndingInADot(t *testing.T) {
	dir := t.TempDir()
	mkdirExact(t, filepath.Join(dir, "sub"))
	mkdirExact(t, filepath.Join(dir, "sub."))
	plain, dotted := filepath.Join(dir, "sub", "g.txt"), filepath.Join(dir, "sub.", "g.txt")
	writeExact(t, plain)
	writeExact(t, dotted)

	for _, c := range []struct{ held, other string }{{dotted, plain}, {plain, dotted}} {
		h := startHolder(t, `\\?\`+c.held)
		got, err := Holders([]string{c.held})
		if err != nil || len(got) != 1 || got[0].PID != h.pid {
			t.Errorf("holders of %q: %v, %v; want only %d", c.held, pidsOf(got), err, h.pid)
		}
		got, err = Holders([]string{c.other})
		if err != nil || len(got) != 0 {
			t.Errorf("holders of %q: %v, %v; want nobody", c.other, pidsOf(got), err)
		}
		h.release(t)
	}
}

// The limit is on the whole text handed to Restart Manager, \\?\ included.
func TestLiveLongestPathThatWorks(t *testing.T) {
	base := t.TempDir()
	pathOf := func(units int) string { // a file whose \\?\ path has exactly this many units
		prefix := `\\?\` + base + `\`
		const tail = `\f.txt`
		pad := units - utf16Len(prefix) - len(tail)
		if pad < 1 || pad > 255 {
			t.Fatalf("cannot pad a path to %d units (pad %d)", units, pad)
		}
		return prefix + strings.Repeat("p", pad) + tail
	}
	for _, units := range []int{maxPathUnits - 1, maxPathUnits} {
		file := pathOf(units)
		dir := filepath.Dir(file)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Remove(dir) })
		if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Remove(file) })
		if n := utf16Len(file); n != units {
			t.Fatalf("setup: %d units, want %d", n, units)
		}
		_, err := ask([]string{file})
		if (units < maxPathUnits) != (err == nil) {
			t.Errorf("a path of %d units (the limit is %d): %v", units, maxPathUnits, err)
		}
	}
}
