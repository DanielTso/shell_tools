// portreaper shows what is listening on a TCP port and stops it.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/DanielTso/shell_tools/internal/cli"
	"github.com/DanielTso/shell_tools/internal/winproc"
)

const usageText = `portreaper: see what is listening on a port, and stop it.

Usage:
  portreaper                          open the interactive list
  portreaper PORT                     open it, showing only that port
  portreaper --json [PORT]            print listeners as JSON
  portreaper kill PORT [--tree] [--yes]
                                      stop the process holding PORT

Flags:
  --json      print JSON instead of opening the interface (not with kill)
  --tree      with kill: stop the process and its children
  --yes       with kill: do not ask first (required without a terminal)
  --version   print the version
  --help      print this help

Stopping is a hard stop: the program gets no chance to save its work.
Exit codes: 0 done, 1 failed, 2 bad usage, 3 cancelled.
`

// app holds everything run needs, so tests can supply fakes.
type app struct {
	src         Source
	stop        func(winproc.ID) error
	in          io.Reader
	out, err    io.Writer
	interactive func() bool
	windowsDir  string
}

func main() {
	a := app{
		src: winSource{}, stop: winproc.Terminate,
		in: os.Stdin, out: os.Stdout, err: os.Stderr,
		interactive: cli.Interactive, windowsDir: windowsDir(),
	}
	os.Exit(run(a, os.Args[1:]))
}

func run(a app, args []string) int {
	fs := flag.NewFlagSet("portreaper", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	asJSON := fs.Bool("json", false, "")
	tree := fs.Bool("tree", false, "")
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
		fmt.Fprintf(a.out, "portreaper %s\n", cli.Version)
		return cli.OK
	}

	isKill := len(plain) > 0 && plain[0] == "kill"
	if isKill {
		plain = plain[1:]
	}
	if isKill && *asJSON {
		return usageErr(a, "--json does not work with kill, which prints text. Nothing was stopped.")
	}
	if (*tree || *yes) && !isKill {
		return usageErr(a, "--tree and --yes only work with the kill command")
	}
	if len(plain) > 1 {
		return usageErr(a, "expected at most one port, got "+fmt.Sprint(len(plain))+" arguments")
	}
	var port uint16
	if len(plain) == 1 {
		if port, err = ParsePort(plain[0]); err != nil {
			return usageErr(a, err.Error())
		}
	}

	switch {
	case isKill:
		if port == 0 {
			return usageErr(a, "kill needs a port: portreaper kill 3000")
		}
		return runKill(a, port, *tree, *yes)
	case *asJSON:
		return runJSON(a, port)
	}
	return runTUI(a, port)
}

func usageErr(a app, msg string) int {
	fmt.Fprintf(a.err, "portreaper: %s\nRun portreaper --help for usage.\n", msg)
	return cli.Usage
}

// load reads listeners and processes and builds the rows.
func load(a app) ([]Row, Processes, error) { return loadRows(a.src, a.windowsDir) }

func runJSON(a app, port uint16) int {
	rows, _, err := load(a)
	if err != nil {
		fmt.Fprintf(a.err, "portreaper: %v\n", err)
		return cli.Failure
	}
	if err := cli.WriteJSON(a.out, Filter(rows, true, port, "")); err != nil {
		fmt.Fprintf(a.err, "portreaper: write output: %v\n", err)
		return cli.Failure
	}
	return cli.OK
}
