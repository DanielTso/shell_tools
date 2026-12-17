package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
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
// When ctx ended, the error is ctx's own, so errors.Is finds DeadlineExceeded
// or Canceled. A program that exits with an error gives an *exec.ExitError.
func runJob(ctx context.Context, exe string, args, env []string) (stdout []byte, stderr string, err error) {
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	job, err := newKillOnCloseJob()
	if err != nil {
		return nil, "", err
	}
	defer windows.CloseHandle(job) // ends anything still in the job

	var out, errb bytes.Buffer
	cmd := exec.CommandContext(ctx, exe, args...)
	cmd.Env = env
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

// newKillOnCloseJob makes a job object whose processes all end when its last
// handle is closed.
func newKillOnCloseJob() (windows.Handle, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0, fmt.Errorf("create job object: %w", err)
	}
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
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
