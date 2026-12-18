package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	ntdll               = windows.NewLazySystemDLL("ntdll.dll")
	procNtResumeProcess = ntdll.NewProc("NtResumeProcess")
)

// jobWaitDelay is how long Wait lets output pipes drain after the program ends.
const jobWaitDelay = 2 * time.Second

// runJob runs exe with args and env, and waits. The program, and everything it
// starts, belongs to a job object that is ended when ctx ends and when runJob
// returns, so nothing is left behind. The program never runs outside the job:
// it is created suspended, put in the job, and only then resumed.
//
// limit is how many processes the job may hold at once, the program itself
// counted; 0 means no limit. With a limit, git cannot start a filter, a hook, a
// pager or a second git, whatever the repo's settings say: Windows refuses.
// When the limits cannot be set, nothing is started. dir is the working folder;
// "" means this program's.
//
// When ctx ended, the error is ctx's own, so errors.Is finds DeadlineExceeded
// or Canceled. A program that exits with an error gives an *exec.ExitError.
func runJob(ctx context.Context, limit int, dir, exe string, args, env []string) (stdout []byte, stderr string, err error) {
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	job, err := newJob(limit)
	if err != nil {
		return nil, "", err
	}
	defer windows.CloseHandle(job) // ends anything still in the job

	var out, errb bytes.Buffer
	cmd := exec.CommandContext(ctx, exe, args...)
	cmd.Env = env
	cmd.Dir = dir
	cmd.Stdout, cmd.Stderr = &out, &errb // Stdin stays nil: the null device
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_SUSPENDED | windows.CREATE_NO_WINDOW}
	cmd.WaitDelay = jobWaitDelay
	cmd.Cancel = func() error {
		windows.TerminateJobObject(job, 1)
		return cmd.Process.Kill() // also while it is still suspended and not yet in the job
	}
	starting.Add(1)
	if err := cmd.Start(); err != nil {
		starting.Add(-1)
		return nil, "", err
	}
	if afterStartHook != nil {
		afterStartHook()
	}
	err = enterJobAndResume(cmd, job)
	if err != nil {
		cmd.Process.Kill()
		cmd.Wait()
		starting.Add(-1) // ended: nothing is left suspended
		if cerr := ctx.Err(); cerr != nil {
			return nil, "", cerr
		}
		return nil, "", err
	}
	starting.Add(-1)      // in its job
	if ctx.Err() != nil { // ended while starting: end the whole job now
		windows.TerminateJobObject(job, 1)
	}
	err = cmd.Wait()
	if errors.Is(err, exec.ErrWaitDelay) {
		err = nil // the program succeeded; something it started held the pipes, and the job end below ends it
	}
	if err != nil {
		if cerr := ctx.Err(); cerr != nil {
			err = cerr
		}
	}
	return out.Bytes(), errb.String(), err
}

// setJobInfo sets a job's limits. It is a variable so that a test can make it fail.
var setJobInfo = func(job windows.Handle, info *windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION) error {
	_, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(info)), uint32(unsafe.Sizeof(*info)))
	return err
}

// newJob makes a job object whose processes all end when its last handle is
// closed. With limit above 0 it also holds at most limit active processes. The
// limits are set before any process is created, and when that fails there is no
// job, so the caller starts nothing.
func newJob(limit int) (windows.Handle, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0, fmt.Errorf("create job object: %w", err)
	}
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if limit > 0 {
		info.BasicLimitInformation.LimitFlags |= windows.JOB_OBJECT_LIMIT_ACTIVE_PROCESS
		info.BasicLimitInformation.ActiveProcessLimit = uint32(limit)
	}
	if err := setJobInfo(job, &info); err != nil {
		windows.CloseHandle(job)
		return 0, fmt.Errorf("set job object limit: %w", err)
	}
	return job, nil
}

// enterJobAndResume puts the suspended program in the job, then lets it run.
func enterJobAndResume(cmd *exec.Cmd, job windows.Handle) error {
	var inner error
	err := cmd.Process.WithHandle(func(h uintptr) {
		if e := windows.AssignProcessToJobObject(job, windows.Handle(h)); e != nil {
			inner = fmt.Errorf("put process in job object: %w", e)
			return
		}
		if r, _, _ := procNtResumeProcess.Call(h); int32(r) < 0 {
			inner = fmt.Errorf("resume process: status %#x", uint32(r))
		}
	})
	if err != nil {
		if errors.Is(err, os.ErrProcessDone) {
			return err
		}
		return fmt.Errorf("get process handle: %w", err)
	}
	return inner
}

// starting counts the runJob calls that have created a process but not yet put
// it in its job. Such a process is suspended and belongs to nothing, so if this
// program ended now, it would be left behind for good.
var starting atomic.Int64

// afterStartHook is for tests: it runs in runJob after the process is created
// and before it is put in its job.
var afterStartHook func()

// waitForStarts waits, for at most limit, until no process is between its
// creation and its job. It reports whether that is so. The program calls it
// before it ends.
func waitForStarts(limit time.Duration) bool {
	deadline := time.Now().Add(limit)
	for starting.Load() > 0 {
		if !time.Now().Before(deadline) {
			return false
		}
		time.Sleep(2 * time.Millisecond)
	}
	return true
}

// errNoSafeGit is shown when no git.exe runs alone in a one-process job.
func errNoSafeGit(tried ...string) error {
	return fmt.Errorf("this Git cannot be run safely: no git.exe runs on its own in a one-process job (tried %s). Install Git for Windows, then try again.",
		strings.Join(tried, " and "))
}

// findGit returns a git.exe that runs alone in a one-process job (rule 10), so
// that every reading command can run in one. The git on PATH is tried first. When
// it is a launcher that starts the real git (Git for Windows' cmd\git.exe), the
// real one is looked for where the launcher says its programs are:
// <exec-path>\..\..\bin\git.exe. When no git works so, there is none: a git is
// never run without the limit.
func findGit(ctx context.Context, lookPath func(string) (string, error)) (string, error) {
	// Only git.exe: a git.cmd or git.bat found first on PATH would be a script.
	p, err := lookPath("git.exe")
	if err != nil || !strings.EqualFold(filepath.Ext(p), ".exe") {
		return "", errors.New("git was not found on PATH. Install Git for Windows, then try again.")
	}
	dir, err := windows.GetSystemWindowsDirectory()
	if err != nil {
		return "", fmt.Errorf("cannot find the Windows folder: %w", err)
	}
	// Outside any repo, and with the same cleaned environment as every command.
	env := gitEnv(os.Environ(), dir, nil, true)
	run := func(exe string, limit int, args ...string) (string, bool) {
		out, _, err := runJob(ctx, limit, dir, exe, args, env)
		return string(out), err == nil
	}
	works := func(exe string) bool {
		out, ok := run(exe, 1, "version")
		return ok && strings.HasPrefix(out, "git version ")
	}
	if works(p) {
		return p, nil
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	candidate := ""
	if out, ok := run(p, 2, "--exec-path"); ok {
		execPath := strings.TrimRight(filepath.FromSlash(strings.TrimRight(out, "\r\n")), `\`)
		if onADrive(execPath) {
			candidate = filepath.Clean(filepath.Join(execPath, "..", "..", "bin", "git.exe"))
			if st, err := os.Stat(candidate); err == nil && st.Mode().IsRegular() && works(candidate) {
				return candidate, nil
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if candidate == "" {
		return "", errNoSafeGit(p)
	}
	return "", errNoSafeGit(p, candidate)
}

// onADrive reports whether a path starts with a drive letter, a colon and a
// backslash. A path that git prints in the style of MSYS2 or Cygwin
// (/usr/lib/git-core) would be taken on the current drive, which may be a
// stick that somebody else made; a network path is not a drive.
func onADrive(path string) bool {
	return len(path) >= 3 && isLetterByte(path[0]) && path[1] == ':' && path[2] == '\\'
}
