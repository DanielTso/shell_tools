// pathmedic shows every PATH entry with its health and edits the user PATH.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"github.com/DanielTso/shell_tools/internal/cli"
)

const usageText = `pathmedic: see which PATH entries are broken, and fix the user PATH.

Usage:
  pathmedic                          open the interactive list
  pathmedic --json                   print every entry and its status as JSON
  pathmedic backups [--json]         list the backups made before each save
  pathmedic restore ID [--yes]       put a backup back, after showing what changes

Flags:
  --json      print JSON instead of opening the interface (not with restore)
  --yes       with restore: do not ask first (required without a terminal)
  --version   print the version
  --help      print this help

Only the user PATH is changed. The machine PATH is shown but never written.
Every save makes a backup first. Terminals that are already open keep the old PATH.
Exit codes: 0 done, 1 failed, 2 bad usage, 3 cancelled.
`

// app holds everything run needs, so tests can supply fakes.
type app struct {
	src         Source
	saver       Saver
	checker     *Checker
	in          io.Reader
	out, err    io.Writer
	interactive func() bool
}

// main is the only place that names the real registry keys and the real backup
// folder, and the only place that gives a Saver the call that tells Windows.
func main() {
	local, err := windows.KnownFolderPath(windows.FOLDERID_LocalAppData, 0)
	if err != nil {
		fmt.Fprintf(os.Stderr, "pathmedic: cannot find the local app data folder for backups: %v\n", err)
		os.Exit(cli.Failure)
	}
	user := regStore{regValue: regValue{root: registry.CURRENT_USER, path: "Environment", name: "Path"}}
	machine := regValue{root: registry.LOCAL_MACHINE, path: `SYSTEM\CurrentControlSet\Control\Session Manager\Environment`, name: "Path"}
	a := app{
		src: winSource{user: user.regValue, machine: machine},
		saver: Saver{
			Store:   user,
			Backups: Backups{Dir: local + `\pathmedic\backups`},
			Notify:  func() error { return broadcastChange("Environment") },
		},
		checker: NewChecker(winDisk{}, 2*time.Second),
		in:      os.Stdin, out: os.Stdout, err: os.Stderr,
		interactive: cli.Interactive,
	}
	os.Exit(run(a, os.Args[1:]))
}

func run(a app, args []string) int {
	fs := flag.NewFlagSet("pathmedic", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	asJSON := fs.Bool("json", false, "")
	yes := fs.Bool("yes", false, "")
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
		fmt.Fprintf(a.out, "pathmedic %s\n", cli.Version)
		return cli.OK
	}
	cmd := ""
	if len(plain) > 0 {
		cmd, plain = plain[0], plain[1:]
	}
	if *yes && cmd != "restore" {
		return usageErr(a, "--yes only works with the restore command")
	}
	switch cmd {
	case "":
		if len(plain) > 0 {
			return usageErr(a, "unexpected argument "+fmt.Sprintf("%q", plain[0]))
		}
		if *asJSON {
			return runJSON(a)
		}
		return runTUI(a)
	case "backups":
		if len(plain) > 0 {
			return usageErr(a, "backups takes no arguments")
		}
		return runBackups(a, *asJSON)
	case "restore":
		if *asJSON {
			return usageErr(a, "--json does not work with restore, which prints text. Nothing was changed.")
		}
		if len(plain) != 1 {
			return usageErr(a, "restore needs one backup id: pathmedic restore 20261217-143205 (see pathmedic backups)")
		}
		return runRestore(a, plain[0], *yes)
	}
	return usageErr(a, fmt.Sprintf("unknown command %q", cmd))
}

func usageErr(a app, msg string) int {
	fmt.Fprintf(a.err, "pathmedic: %s\nRun pathmedic --help for usage.\n", msg)
	return cli.Usage
}
