package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DanielTso/shell_tools/internal/winproc"
)

// TestMain lets the test binary act as a helper: it holds the files named after
// "--" open, until a line saying "close" arrives on stdin, and it stays in the
// working folder it was started in. Tests only ever stop helpers that they
// started themselves.
func TestMain(m *testing.M) {
	if os.Getenv("LOCKHOUND_TEST_HELPER") == "1" {
		helperMain()
		return
	}
	if os.Getenv("LOCKHOUND_TEST_MAIN") == "1" {
		runMainFromTest()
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

// liveHelper is a running copy of the test binary.
type liveHelper struct {
	cmd   *exec.Cmd
	stdin io.Writer
	out   *bufio.Reader
	pid   uint32
	done  chan struct{}
}

// noOneDrive makes a test refuse to touch anything under OneDrive.
func noOneDrive(t *testing.T, path string) {
	t.Helper()
	if strings.Contains(strings.ToLower(path), "onedrive") {
		t.Fatalf("refusing to run a test in %q: it is in OneDrive", path)
	}
}

// startHelper starts a helper whose working folder is dir, exactly as the text
// is given, and which holds files open. An empty dir gets a folder of its own.
func startHelper(t *testing.T, dir string, files ...string) *liveHelper {
	t.Helper()
	if dir == "" {
		dir = t.TempDir()
	}
	noOneDrive(t, dir)
	cmd := exec.Command(os.Args[0], append([]string{"-test.run=^$", "--"}, files...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "LOCKHOUND_TEST_HELPER=1")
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
	h := &liveHelper{cmd: cmd, stdin: in, out: bufio.NewReader(out), pid: uint32(cmd.Process.Pid), done: make(chan struct{})}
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
func (h *liveHelper) release(t *testing.T) {
	t.Helper()
	if _, err := h.stdin.Write([]byte("close\n")); err != nil {
		t.Fatal(err)
	}
	if line, _ := h.out.ReadString('\n'); strings.TrimSpace(line) != "closed" {
		t.Fatalf("helper did not close: %q", line)
	}
}

// running reports whether the helper has not ended.
func (h *liveHelper) running() bool {
	select {
	case <-h.done:
		return false
	default:
		return true
	}
}

// id reads the helper's identity through winproc.
func (h *liveHelper) id(t *testing.T) winproc.ID {
	t.Helper()
	s, err := winproc.Take()
	if err != nil {
		t.Fatal(err)
	}
	in, ok := s.Lookup(h.pid)
	if !ok || in.Started.IsZero() {
		t.Fatalf("helper %d not readable", h.pid)
	}
	return in.ID
}

// tempRoot makes a folder for one test, with its true path.
func tempRoot(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	noOneDrive(t, dir)
	return dir
}

func writeFile(t *testing.T, path string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// mkJunction makes a junction. It is removed before the folder around it, so
// that cleaning up never walks into what it points to.
func mkJunction(t *testing.T, link, target string) {
	t.Helper()
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
		t.Fatalf("cannot make a junction: %v: %s", err, out) // a junction needs no privilege, so this is a failure
	}
	t.Cleanup(func() { os.Remove(link) })
}

// liveEnv is the Env of the test program.
func liveEnv() Env { return Env{Self: uint32(os.Getpid()), WindowsDir: windowsDir()} }
