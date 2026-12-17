//go:build e2e

package e2e

import (
	"bytes"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// A deadline for anything that waits for the tool. Every wait in this package
// ends by it, with the last screen printed.
const waitLimit = 20 * time.Second

// session is one tool running in a Windows pseudo console (ConPTY). The test
// types into it and reads the screen, as a person at a terminal would.
type session struct {
	t    *testing.T
	name string

	pc   windows.Handle // the pseudo console
	proc windows.Handle
	in   *os.File // keys go here
	out  *os.File // what the tool wrote comes from here

	mu    sync.Mutex
	scr   *screen
	raw   bytes.Buffer // everything the tool wrote, for a failure message
	cols  int
	rows  int
	typed []string
	never []string // keys this test promised not to press

	readDone chan struct{}
	exited   chan struct{}
	exitCode uint32

	closeOnce sync.Once
}

// startTool runs exe with args in a pseudo console of cols x rows. env is
// added to the environment of the test, replacing what has the same name.
func startTool(t *testing.T, cols, rows int, exe string, args []string, dir string, env map[string]string) *session {
	t.Helper()
	s := &session{t: t, name: strings.TrimSuffix(strings.ToLower(exeBase(exe)), ".exe"), cols: cols, rows: rows,
		readDone: make(chan struct{}), exited: make(chan struct{})}
	s.scr = newScreen(cols, rows, func(b []byte) { s.write(b) })

	// ConPTY reads the keys from one pipe and writes the screen to another.
	var inR, inW, outR, outW windows.Handle
	if err := windows.CreatePipe(&inR, &inW, nil, 0); err != nil {
		t.Fatalf("pipe: %v", err)
	}
	if err := windows.CreatePipe(&outR, &outW, nil, 0); err != nil {
		t.Fatalf("pipe: %v", err)
	}
	size := windows.Coord{X: int16(cols), Y: int16(rows)}
	if err := windows.CreatePseudoConsole(size, inR, outW, 0, &s.pc); err != nil {
		t.Fatalf("CreatePseudoConsole: %v", err)
	}
	// ConPTY has its own copies of these two ends.
	windows.CloseHandle(inR)
	windows.CloseHandle(outW)
	s.in = os.NewFile(uintptr(inW), "conpty-in")
	s.out = os.NewFile(uintptr(outR), "conpty-out")

	al, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		t.Fatalf("attribute list: %v", err)
	}
	defer al.Delete()
	// The attribute's value is the handle itself, not a pointer to it.
	pcValue := *(*unsafe.Pointer)(unsafe.Pointer(&s.pc))
	if err := al.Update(windows.PROC_THREAD_ATTRIBUTE_PSEUDOCONSOLE, pcValue, unsafe.Sizeof(s.pc)); err != nil {
		t.Fatalf("attribute: %v", err)
	}
	si := windows.StartupInfoEx{ProcThreadAttributeList: al.List()}
	si.StartupInfo.Cb = uint32(unsafe.Sizeof(si))
	si.StartupInfo.Flags = windows.STARTF_USESTDHANDLES // all three handles stay empty, so the console supplies its own

	cmdline, err := windows.UTF16PtrFromString(windows.ComposeCommandLine(append([]string{exe}, args...)))
	if err != nil {
		t.Fatal(err)
	}
	var cwd *uint16
	if dir != "" {
		if cwd, err = windows.UTF16PtrFromString(dir); err != nil {
			t.Fatal(err)
		}
	}
	envBlock, err := environmentBlock(env)
	if err != nil {
		t.Fatal(err)
	}
	var pi windows.ProcessInformation
	err = windows.CreateProcess(nil, cmdline, nil, nil, false,
		windows.EXTENDED_STARTUPINFO_PRESENT|windows.CREATE_UNICODE_ENVIRONMENT,
		&envBlock[0], cwd, &si.StartupInfo, &pi)
	if err != nil {
		t.Fatalf("start %s: %v", exe, err)
	}
	windows.CloseHandle(pi.Thread)
	s.proc = pi.Process

	go s.readLoop()
	go func() {
		windows.WaitForSingleObject(s.proc, windows.INFINITE)
		windows.GetExitCodeProcess(s.proc, &s.exitCode)
		close(s.exited)
	}()
	t.Cleanup(s.cleanup)
	return s
}

func exeBase(p string) string {
	if i := strings.LastIndexAny(p, `\/`); i >= 0 {
		return p[i+1:]
	}
	return p
}

// environmentBlock is the environment of the test with changes: a UTF-16 block
// of NAME=value strings that ends with an empty one. Only a name in set with an
// empty value is removed.
func environmentBlock(set map[string]string) ([]uint16, error) {
	var kept []string
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if _, replaced := lookupFold(set, name); replaced && name != "" {
			continue
		}
		kept = append(kept, kv)
	}
	for k, v := range set {
		if v != "" {
			kept = append(kept, k+"="+v)
		}
	}
	var block []uint16
	for _, kv := range kept {
		u, err := windows.UTF16FromString(kv)
		if err != nil {
			return nil, err
		}
		block = append(block, u...) // includes its NUL
	}
	return append(block, 0), nil
}

func lookupFold(m map[string]string, name string) (string, bool) {
	for k, v := range m {
		if strings.EqualFold(k, name) {
			return v, true
		}
	}
	return "", false
}

// readLoop feeds the screen with everything the tool writes.
func (s *session) readLoop() {
	defer close(s.readDone)
	buf := make([]byte, 16*1024)
	for {
		n, err := s.out.Read(buf)
		if n > 0 {
			s.mu.Lock()
			s.scr.Feed(buf[:n])
			if s.raw.Len() < 4<<20 {
				s.raw.Write(buf[:n])
			}
			s.mu.Unlock()
		}
		if err != nil {
			return
		}
	}
}

// write sends bytes to the tool as if typed.
func (s *session) write(b []byte) {
	s.in.Write(b) // after the tool ended this fails, which does not matter
}

// Keys, as a terminal sends them.
const (
	keyEnter = "\r"
	keyEsc   = "\x1b"
	keyUp    = "\x1b[A"
	keyDown  = "\x1b[B"
	keyEnd   = "\x1b[F"
	keyCtrlC = "\x03"
)

// press types keys one at a time. A short pause after each lets the tool act
// before the next one, and keeps a lone Esc from being read as the start of a
// longer sequence.
func (s *session) press(keys ...string) {
	s.t.Helper()
	for _, k := range keys {
		for _, n := range s.never {
			if k == n {
				s.t.Fatalf("%s: this test must never press %q", s.name, k)
			}
		}
		s.mu.Lock()
		s.typed = append(s.typed, fmt.Sprintf("%q", k))
		s.mu.Unlock()
		s.write([]byte(k))
		time.Sleep(120 * time.Millisecond)
	}
}

// Screen is the visible text now.
func (s *session) Screen() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.scr.Text()
}

// fail stops the test and shows what the screen held.
func (s *session) fail(format string, args ...any) {
	s.t.Helper()
	s.mu.Lock()
	dump := s.scr.Dump()
	typed := strings.Join(s.typed, " ")
	queries := strings.Join(s.scr.Queries, "; ")
	tail := s.raw.Bytes()
	if len(tail) > 1500 {
		tail = tail[len(tail)-1500:]
	}
	s.mu.Unlock()
	s.t.Fatalf("%s: %s\nkeys typed so far: %s\nterminal questions seen: %s\nlast screen:\n%s\nlast raw output: %q",
		s.name, fmt.Sprintf(format, args...), typed, queries, dump, tail)
}

// waitFor waits until the screen holds every text in want.
func (s *session) waitFor(what string, want ...string) {
	s.t.Helper()
	s.waitUntil(what, func(text string) bool {
		for _, w := range want {
			if !strings.Contains(text, w) {
				return false
			}
		}
		return true
	})
}

// waitGone waits until the screen no longer holds text.
func (s *session) waitGone(what, text string) {
	s.t.Helper()
	s.waitUntil(what, func(screen string) bool { return !strings.Contains(screen, text) })
}

func (s *session) waitUntil(what string, ok func(screen string) bool) {
	s.t.Helper()
	deadline := time.Now().Add(waitLimit)
	for {
		if ok(s.Screen()) {
			return
		}
		select {
		case <-s.exited:
			// The final output may still be on its way.
			time.Sleep(200 * time.Millisecond)
			if ok(s.Screen()) {
				return
			}
			s.fail("the tool ended (exit code %d) while waiting for: %s", int32(s.exitCode), what)
		default:
		}
		if time.Now().After(deadline) {
			s.fail("waited %s for: %s", waitLimit, what)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// settle waits until the screen has not changed for a moment.
func (s *session) settle() {
	s.t.Helper()
	last, since := s.Screen(), time.Now()
	deadline := time.Now().Add(waitLimit)
	for time.Since(since) < 400*time.Millisecond {
		if time.Now().After(deadline) {
			s.fail("the screen never stopped changing")
		}
		time.Sleep(25 * time.Millisecond)
		if now := s.Screen(); now != last {
			last, since = now, time.Now()
		}
	}
}

// running reports whether the tool has not ended.
func (s *session) running() bool {
	select {
	case <-s.exited:
		return false
	default:
		return true
	}
}

// resize changes the size of the console, as dragging the window would.
func (s *session) resize(cols, rows int) {
	s.t.Helper()
	s.mu.Lock()
	s.cols, s.rows = cols, rows
	s.scr.resize(cols, rows)
	s.mu.Unlock()
	if err := windows.ResizePseudoConsole(s.pc, windows.Coord{X: int16(cols), Y: int16(rows)}); err != nil {
		s.t.Fatalf("ResizePseudoConsole: %v", err)
	}
}

// waitExit waits for the tool to end and returns its exit code. It then
// closes the console, so that what the tool wrote last is on the screen.
func (s *session) waitExit() int {
	s.t.Helper()
	select {
	case <-s.exited:
	case <-time.After(waitLimit):
		s.fail("the tool did not end within %s", waitLimit)
	}
	s.closeConsole()
	select {
	case <-s.readDone:
	case <-time.After(5 * time.Second):
		s.fail("the console output did not end")
	}
	return int(int32(s.exitCode))
}

// closeConsole closes the pseudo console. It can wait for the output to be
// read, which readLoop does, so it runs on its own.
func (s *session) closeConsole() {
	s.closeOnce.Do(func() {
		done := make(chan struct{})
		go func() {
			windows.ClosePseudoConsole(s.pc)
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
		}
	})
}

// cleanup ends what the test started: only the tool it ran itself.
func (s *session) cleanup() {
	if s.running() {
		windows.TerminateProcess(s.proc, 1)
		select {
		case <-s.exited:
		case <-time.After(5 * time.Second):
		}
	}
	s.closeConsole()
	select {
	case <-s.readDone:
		s.out.Close()
	case <-time.After(5 * time.Second):
	}
	s.in.Close()
	windows.CloseHandle(s.proc)
}

// leftClean checks that the tool put the terminal back: nothing it switched on
// is still on, and no crash text came out.
func (s *session) leftClean() {
	s.t.Helper()
	s.mu.Lock()
	on := s.scr.leftOn()
	ever := s.scr.altEver
	raw := s.raw.String()
	s.mu.Unlock()
	if !ever {
		s.fail("the tool never opened the alternate screen, so it is not the screen that was meant to be tested")
	}
	if len(on) > 0 {
		s.fail("the console was left with: %s", strings.Join(on, ", "))
	}
	for _, bad := range []string{"panic:", "goroutine ", "fatal error:"} {
		if strings.Contains(raw, bad) {
			s.fail("the tool printed %q, which looks like a crash", bad)
		}
	}
}

// neverPress makes the test fail, before anything is typed, if it ever presses
// one of these keys. Tests that only look use it for the keys that confirm.
func (s *session) neverPress(keys ...string) { s.never = append(s.never, keys...) }
