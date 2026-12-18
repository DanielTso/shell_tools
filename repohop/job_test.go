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
		_, _, err = runJob(ctx, 0, "", os.Args[0], nil, helperEnv("hang", out))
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
	_, _, err := runJob(ctx, 0, "", os.Args[0], []string{"x"}, helperEnv("record", out))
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
	stdout, stderr, err := runJob(context.Background(), 0, "", git, []string{"--version"}, os.Environ())
	if err != nil || !strings.HasPrefix(string(stdout), "git version") || stderr != "" {
		t.Fatalf("stdout %q stderr %q err %v", stdout, stderr, err)
	}
	missing := filepath.Join(tempDir(t), "nothing here")
	stdout, stderr, err = runJob(context.Background(), 0, "", git, []string{"-C", missing, "status"}, os.Environ())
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
	if _, _, err := runJob(context.Background(), 0, "", os.Args[0], []string{arg, "two words"}, helperEnv("record", rec)); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(rec)
	if want := `["a\u0026b %PATH% ^x \"q\" it's","two words"]` + "\n"; string(data) != want {
		t.Fatalf("recorded %q want %q", data, want)
	}
}

func TestRunJobProgramNotFound(t *testing.T) {
	_, _, err := runJob(context.Background(), 0, "", filepath.Join(tempDir(t), "nope.exe"), nil, os.Environ())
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
		_, _, err := runJob(context.Background(), 0, "", os.Args[0], []string{"x"}, helperEnv("record", out))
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
	runJob(context.Background(), 0, "", filepath.Join(tempDir(t), "nope.exe"), nil, os.Environ())
	if !waitForStarts(time.Second) {
		t.Fatal("a failed start is still counted")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	runJob(ctx, 0, "", os.Args[0], nil, os.Environ())
	if !waitForStarts(time.Second) {
		t.Fatal("a cancelled start is still counted")
	}
}

// ---- the one-process limit, and finding the real git ----

func TestJobLimitStopsASecondProcess(t *testing.T) {
	// Under a limit of 1 the helper cannot start its copy of itself. Either it
	// fails before it writes its PIDs, or the copy it started is not alive.
	out := filepath.Join(tempDir(t), "pids-limited")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	_, _, err := runJob(ctx, 1, "", os.Args[0], nil, helperEnv("hang", out))
	if errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("the helper kept running under a limit of one process")
	}
	if _, serr := os.Stat(out); serr == nil {
		_, child := readPIDs(t, out)
		if alive(child) {
			t.Errorf("the second process %d is alive under a limit of one", child)
		}
	}
	// Control: with no limit the copy starts, so the test can fail.
	for attempt, limit := range []time.Duration{3 * time.Second, 15 * time.Second} {
		free := filepath.Join(tempDir(t), "pids-free")
		ctx, cancel := context.WithTimeout(context.Background(), limit)
		runJob(ctx, 0, "", os.Args[0], nil, helperEnv("hang", free))
		cancel()
		if _, serr := os.Stat(free); serr != nil {
			t.Logf("attempt %d: no PIDs within %v", attempt, limit)
			continue
		}
		return
	}
	t.Fatal("control: even with no limit the helper never started its copy, so the test proves nothing")
}

func TestJobLimitOfTwoAllowsTheLauncherPattern(t *testing.T) {
	// a limit of 2 lets one program start one more, which is how --exec-path is asked of a launcher
	free := filepath.Join(tempDir(t), "pids")
	for _, limit := range []time.Duration{3 * time.Second, 15 * time.Second} {
		ctx, cancel := context.WithTimeout(context.Background(), limit)
		runJob(ctx, 2, "", os.Args[0], nil, helperEnv("hang", free))
		cancel()
		if _, serr := os.Stat(free); serr == nil {
			return
		}
	}
	t.Fatal("two processes could not run under a limit of two")
}

func TestNoGitWithoutTheLimit(t *testing.T) {
	old := setJobInfo
	boom := errors.New("cannot set the job limits")
	setJobInfo = func(windows.Handle, *windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION) error { return boom }
	t.Cleanup(func() { setJobInfo = old })
	out := filepath.Join(tempDir(t), "rec")
	_, _, err := runJob(context.Background(), 1, "", os.Args[0], []string{"x"}, helperEnv("record", out))
	if !errors.Is(err, boom) {
		t.Fatalf("error %v", err)
	}
	if _, serr := os.Stat(out); serr == nil {
		t.Fatal("the program ran although the job could not be limited")
	}
	if !waitForStarts(time.Second) {
		t.Error("a start that never happened is still counted")
	}
}

func TestRunJobUsesTheFolderGiven(t *testing.T) {
	dir := tempDir(t)
	out := filepath.Join(tempDir(t), "cwd")
	t.Setenv("REPOHOP_TEST_MODE", "cwd")
	t.Setenv("REPOHOP_TEST_OUT", out)
	if _, _, err := runJob(context.Background(), 0, dir, os.Args[0], nil, os.Environ()); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(out)
	if !strings.EqualFold(string(data), dir) {
		t.Errorf("ran in %q, want %q", data, dir)
	}
}

// gitLauncher is the cmd\git.exe of a standard Git for Windows install, which is
// a launcher that cannot run alone in a one-process job. It skips the test when
// this machine's git is laid out differently.
func gitLauncher(t *testing.T) string {
	t.Helper()
	exe, err := exec.LookPath("git.exe")
	if err != nil {
		t.Skip("git.exe is not on PATH")
	}
	out, err := exec.Command(exe, "--exec-path").Output()
	if err != nil {
		t.Skip("git --exec-path failed")
	}
	execPath := filepath.FromSlash(strings.TrimSpace(string(out)))
	launcher := filepath.Join(execPath, "..", "..", "..", "cmd", "git.exe")
	if st, err := os.Stat(launcher); err != nil || !st.Mode().IsRegular() {
		t.Skipf("there is no launcher at %s on this machine", launcher)
	}
	return filepath.Clean(launcher)
}

func TestRealGitIsFound(t *testing.T) {
	launcher := gitLauncher(t)
	found, err := findGit(context.Background(), func(string) (string, error) { return launcher, nil })
	if err != nil {
		t.Fatal(err)
	}
	if strings.EqualFold(found, launcher) {
		t.Fatalf("the launcher %s was kept, but it cannot run alone in a one-process job", launcher)
	}
	out, _, err := runJob(context.Background(), 1, "", found, []string{"version"}, os.Environ())
	if err != nil || !strings.HasPrefix(string(out), "git version ") {
		t.Errorf("%s: %q %v", found, out, err)
	}
}

func TestFindGitKeepsAGitThatWorksAlone(t *testing.T) {
	launcher := gitLauncher(t)
	alone, err := findGit(context.Background(), func(string) (string, error) { return launcher, nil })
	if err != nil {
		t.Fatal(err)
	}
	again, err := findGit(context.Background(), func(string) (string, error) { return alone, nil })
	if err != nil || !strings.EqualFold(again, alone) {
		t.Errorf("got %q %v, want %q", again, err, alone)
	}
}

func TestFindGitSaysWhenNothingWorks(t *testing.T) {
	dir := tempDir(t)
	exe := filepath.Join(dir, "git.exe")
	copyFile(t, os.Args[0], exe)
	t.Setenv("REPOHOP_TEST_MODE", "exit3")
	_, err := findGit(context.Background(), func(string) (string, error) { return exe, nil })
	if err == nil || !strings.Contains(err.Error(), "cannot be run safely") {
		t.Fatalf("error %v", err)
	}
	// not found at all, and not an .exe
	if _, err := findGit(context.Background(), func(string) (string, error) { return "", errors.New("no") }); err == nil ||
		!strings.Contains(err.Error(), "not found on PATH") {
		t.Errorf("not on PATH: %v", err)
	}
	if _, err := findGit(context.Background(), func(string) (string, error) { return filepath.Join(dir, "git.cmd"), nil }); err == nil ||
		!strings.Contains(err.Error(), "not found on PATH") {
		t.Errorf("a script: %v", err)
	}
}

func TestFindGitSkipsACandidateThatIsNotOnADrive(t *testing.T) {
	dir := tempDir(t)
	exe := filepath.Join(dir, "git.exe")
	copyFile(t, os.Args[0], exe)
	t.Setenv("REPOHOP_TEST_MODE", "execpath")
	for _, execPath := range []string{"/usr/lib/git-core", `\usr\lib\git-core`, `//h/s/libexec/git-core`, `lib/git-core`} {
		t.Setenv("REPOHOP_TEST_EXECPATH", execPath)
		_, err := findGit(context.Background(), func(string) (string, error) { return exe, nil })
		if err == nil || !strings.Contains(err.Error(), "cannot be run safely") {
			t.Fatalf("%s: error %v", execPath, err)
		}
		if strings.Contains(strings.ToLower(err.Error()), `bin\git.exe`) {
			t.Errorf("%s: a candidate that is not on a drive was tried: %v", execPath, err)
		}
	}
	// a candidate on a drive is tried, and named when it is not there
	t.Setenv("REPOHOP_TEST_EXECPATH", filepath.Join(dir, "libexec", "git-core"))
	_, err := findGit(context.Background(), func(string) (string, error) { return exe, nil })
	if err == nil || !strings.Contains(err.Error(), filepath.Join(dir, "bin", "git.exe")) {
		t.Errorf("a missing candidate on a drive: %v", err)
	}
	// no exec-path at all
	t.Setenv("REPOHOP_TEST_EXECPATH", "")
	_, err = findGit(context.Background(), func(string) (string, error) { return exe, nil })
	if err == nil || !strings.Contains(err.Error(), "cannot be run safely") || strings.Contains(err.Error(), " and ") {
		t.Errorf("no exec-path: %v", err)
	}
}
