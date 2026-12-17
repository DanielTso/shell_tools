// lockhound shows which process is holding a file or folder.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/DanielTso/shell_tools/internal/cli"
	"github.com/DanielTso/shell_tools/internal/locks"
	"github.com/DanielTso/shell_tools/internal/ui"
	"github.com/DanielTso/shell_tools/internal/winproc"
)

const usageText = `lockhound: see which process is holding a file or folder.

Usage:
  lockhound PATH             open the interactive list for a file or folder
  lockhound --json PATH      print the holders as JSON

Flags:
  --json      print JSON instead of opening the interface
  --version   print the version
  --help      print this help

It finds processes with a file open, and processes whose working folder is
inside the folder. It never asks Windows to close anything: stopping a process
is only possible from the interactive list, after a confirmation, and it is a
hard stop.
Exit codes: 0 done, 1 failed, 2 bad usage.
`

// app holds everything run needs, so tests can supply fakes.
type app struct {
	src         Source
	stop        func(winproc.ID) error
	in          io.Reader
	out, err    io.Writer
	interactive func() bool
	env         Env
	resolve     func(string) (Target, error)
	leave       func() // moves this program out of any folder, once the path is resolved
}

func realApp() app {
	return app{
		src: newWinSource(), stop: winproc.Terminate,
		in: os.Stdin, out: os.Stdout, err: os.Stderr,
		interactive: cli.Interactive,
		env:         Env{Self: uint32(os.Getpid()), WindowsDir: windowsDir()},
		resolve:     ResolveTarget,
		leave:       leaveFolder,
	}
}

// leaveFolder moves this program's working folder to the Windows folder. A
// program started inside the folder it is asked about would hold that folder
// itself, and stop it from being deleted. If this fails, carry on.
func leaveFolder() { os.Chdir(windowsDir()) }

func main() { os.Exit(run(realApp(), os.Args[1:])) }

func run(a app, args []string) int {
	fs := flag.NewFlagSet("lockhound", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	asJSON := fs.Bool("json", false, "")
	version := fs.Bool("version", false, "")
	plain, err := cli.ParseFlags(fs, args)
	if errors.Is(err, flag.ErrHelp) {
		fmt.Fprint(a.out, usageText)
		return cli.OK
	}
	if err != nil {
		return usageErr(a, err.Error())
	}
	if *version {
		fmt.Fprintf(a.out, "lockhound %s\n", cli.Version)
		return cli.OK
	}
	switch {
	case len(plain) == 0:
		return usageErr(a, "give the file or folder to check: lockhound C:\\path")
	case len(plain) > 1:
		return usageErr(a, fmt.Sprintf("expected one path, got %d arguments. Put a path with spaces in quotes.", len(plain)))
	case strings.TrimSpace(plain[0]) == "":
		return usageErr(a, "the path is empty")
	}

	t, err := a.resolve(plain[0])
	switch {
	case errors.Is(err, errNetwork), errors.Is(err, errEmpty):
		return usageErr(a, ui.Clean(err.Error())+". lockhound only checks local files and folders.")
	case err != nil:
		fmt.Fprintf(a.err, "lockhound: %s\n", ui.Clean(err.Error()))
		return cli.Failure
	}
	if a.leave != nil {
		a.leave()
	}
	if *asJSON {
		return runJSON(a, t)
	}
	return runTUI(a, t)
}

func usageErr(a app, msg string) int {
	fmt.Fprintf(a.err, "lockhound: %s\nRun lockhound --help for usage.\n", msg)
	return cli.Usage
}

// result is what --json prints.
type result struct {
	Path                string `json:"path"`
	Holders             []Row  `json:"holders"`
	CheckedFiles        int    `json:"checkedFiles"`
	OnlineOnlyFiles     int    `json:"onlineOnlyFiles"`
	UnreadableFiles     int    `json:"unreadableFiles"`
	UnreadableProcesses int    `json:"unreadableProcesses"`
	StoppedAtLimit      bool   `json:"stoppedAtLimit"`
	CheckError          string `json:"checkError"`    // why nothing could be checked; empty when something was
	VerifiedFiles       int    `json:"verifiedFiles"` // files that were asked about and answered
}

// bigFolder is the number of files above which the user is told to expect a wait.
const bigFolder = 5000

func runJSON(a app, t Target) int {
	ctx := withSessionLimit(context.Background(), maxSessions)
	var found []Finding
	var last Event
	warned := false
	Scan(ctx, a.src, t, a.env, func(e Event) {
		found = Add(found, e.Found)
		if !warned && e.Total > bigFolder {
			warned = true
			fmt.Fprintf(a.err, "lockhound: checking %s files. The first scan of a big folder can take several minutes.\n", commas(e.Total))
		}
		last = e
	})
	if !last.Done {
		fmt.Fprintln(a.err, "lockhound: the scan did not finish.")
		return cli.Failure
	}
	if last.Err != nil {
		fmt.Fprintf(a.err, "lockhound: %s\n", failText(last.Err))
		return cli.Failure
	}
	rc, err := DoRecheck(ctx, a.src, t, a.env, found)
	if err != nil {
		fmt.Fprintf(a.err, "lockhound: %s\n", failText(err))
		return cli.Failure
	}
	if rc.Gone {
		fmt.Fprintf(a.err, "lockhound: %s no longer exists.\n", ui.Clean(t.Path))
		return cli.Failure
	}
	found = Apply(found, rc)
	msg, reason := notChecked(t, last.Counts)
	res := result{
		Path: t.Path, Holders: BuildRows(found, t),
		CheckedFiles: last.Checked, OnlineOnlyFiles: last.OnlineOnly, UnreadableFiles: last.Unreadable,
		UnreadableProcesses: rc.Skipped, StoppedAtLimit: last.Capped, CheckError: reason, VerifiedFiles: last.Verified,
	}
	if err := cli.WriteJSON(a.out, res); err != nil {
		fmt.Fprintf(a.err, "lockhound: write output: %v\n", err)
		return cli.Failure
	}
	if msg != "" { // the object is printed, but "no holders" would not be true knowledge
		fmt.Fprintf(a.err, "lockhound: %s\n", msg)
		return cli.Failure
	}
	return cli.OK
}

// failText says what failed and what to do about it.
func failText(err error) string {
	if errors.Is(err, locks.ErrUnavailable) {
		return "Windows could not answer the lock lookup (" + ui.Clean(err.Error()) + "). Try again in a moment."
	}
	return ui.Clean(err.Error())
}

// commas writes n with a comma between thousands: 44,975.
func commas(n int) string {
	s := strconv.Itoa(n)
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	if neg {
		s = "-" + s
	}
	return s
}
