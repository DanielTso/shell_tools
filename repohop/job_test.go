package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// alive reports whether a process with this PID is running. exe, when given,
// must be the program's path: a reused PID of another program is not ours.
func alive(pid int) bool {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	var code uint32
	if windows.GetExitCodeProcess(h, &code) != nil {
		return false
	}
	return code == 259 // STILL_ACTIVE
}

func ownImage(pid int) bool {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	buf := make([]uint16, 1024)
	n := uint32(len(buf))
	if windows.QueryFullProcessImageName(h, 0, &buf[0], &n) != nil {
		return false
	}
	return strings.EqualFold(windows.UTF16ToString(buf[:n]), os.Args[0])
}

// helperEnv is the environment for a helper copy of the test binary.
func helperEnv(mode, out string) []string {
	return append(os.Environ(), "REPOHOP_TEST_MODE="+mode, "REPOHOP_TEST_OUT="+out)
}

func TestRunJobEndsChildProcesses(t *testing.T) {
	var p1, p2 int
	var elapsed time.Duration
	var err error
	for attempt, limit := range []time.Duration{time.Second, 5 * time.Second} {
		out := filepath.Join(tempDir(t), "pids")
		ctx, cancel := context.WithTimeout(context.Background(), limit)
		start := time.Now()
		_, _, err = runJob(ctx, os.Args[0], nil, helperEnv("hang", out))
		elapsed = time.Since(start)
		cancel()
		if _, serr := os.Stat(out); serr != nil {
			t.Logf("attempt %d: the helper had not started within %v; trying with more time", attempt, limit)
			continue
		}
		p1, p2 = readPIDs(t, out)
		t.Cleanup(func() { // only our own helpers, and only if the test failed to end them
			for _, pid := range []int{p1, p2} {
				if alive(pid) && ownImage(pid) {
					if p, err := os.FindProcess(pid); err == nil {
						p.Kill()
					}
				}
			}
		})
		if elapsed > limit+2*time.Second {
			t.Fatalf("returned after %v with a %v limit", elapsed, limit)
		}
		break
	}
	if p1 == 0 {
		t.Fatal("the helper never wrote its PIDs")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error %v", err)
	}
	time.Sleep(200 * time.Millisecond)
	for _, pid := range []int{p1, p2} {
		if alive(pid) {
			t.Errorf("process %d is still running", pid)
		}
	}
}

func TestRunJobCancelled(t *testing.T) {
	out := filepath.Join(tempDir(t), "rec")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _, err := runJob(ctx, os.Args[0], []string{"x"}, helperEnv("record", out))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error %v", err)
	}
	if _, serr := os.Stat(out); serr == nil {
		t.Fatal("the program ran although the context had already ended")
	}
}

func TestRunJobOutputAndExit(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal("git is not installed")
	}
	stdout, stderr, err := runJob(context.Background(), git, []string{"--version"}, os.Environ())
	if err != nil || !strings.HasPrefix(string(stdout), "git version") || stderr != "" {
		t.Fatalf("stdout %q stderr %q err %v", stdout, stderr, err)
	}
	missing := filepath.Join(tempDir(t), "nothing here")
	stdout, stderr, err = runJob(context.Background(), git, []string{"-C", missing, "status"}, os.Environ())
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() == 0 {
		t.Fatalf("error %v", err)
	}
	if !strings.Contains(stderr, "fatal") || len(stdout) != 0 {
		t.Fatalf("stdout %q stderr %q", stdout, stderr)
	}
	// Arguments arrive unchanged, whatever characters they hold.
	rec := filepath.Join(tempDir(t), "rec")
	arg := "a&b %PATH% ^x \"q\" it's"
	if _, _, err := runJob(context.Background(), os.Args[0], []string{arg, "two words"}, helperEnv("record", rec)); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(rec)
	if want := `["a\u0026b %PATH% ^x \"q\" it's","two words"]` + "\n"; string(data) != want {
		t.Fatalf("recorded %q want %q", data, want)
	}
}

func TestRunJobProgramNotFound(t *testing.T) {
	_, _, err := runJob(context.Background(), filepath.Join(tempDir(t), "nope.exe"), nil, os.Environ())
	if err == nil {
		t.Fatal("no error")
	}
}

func TestWaitForStartsWaitsForAProcessNotYetInItsJob(t *testing.T) {
	entered, release, returned := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	afterStartHook = func() {
		close(entered)
		<-release
	}
	t.Cleanup(func() { afterStartHook = nil })
	out := filepath.Join(tempDir(t), "rec")
	go func() {
		_, _, err := runJob(context.Background(), os.Args[0], []string{"x"}, helperEnv("record", out))
		returned <- err
	}()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the process did not start")
	}
	// the process exists, suspended, and is not in its job: leaving now would leave it behind
	if waitForStarts(150 * time.Millisecond) {
		t.Fatal("waitForStarts said nothing was starting")
	}
	if _, err := os.Stat(out); err == nil {
		t.Fatal("the process ran before it was in its job")
	}
	close(release)
	if !waitForStarts(10 * time.Second) {
		t.Fatal("waitForStarts did not return after the process entered its job")
	}
	select {
	case err := <-returned:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("runJob did not return")
	}
	if _, err := os.Stat(out); err != nil {
		t.Error("the process did not run once it was in its job")
	}
	if !waitForStarts(time.Millisecond) {
		t.Error("something is still starting")
	}
}

func TestWaitForStartsWhenAStartFails(t *testing.T) {
	runJob(context.Background(), filepath.Join(tempDir(t), "nope.exe"), nil, os.Environ())
	if !waitForStarts(time.Second) {
		t.Fatal("a failed start is still counted")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	runJob(ctx, os.Args[0], nil, os.Environ())
	if !waitForStarts(time.Second) {
		t.Fatal("a cancelled start is still counted")
	}
}
