// repohop shows the state of every repo and moves the terminal to one.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/DanielTso/shell_tools/internal/cli"
	"github.com/DanielTso/shell_tools/internal/ui"
)

const usageText = `repohop: see every repo and its state, and jump to one.

Usage:
  rh                          open the list, then move this shell to the repo you choose
  rh WORDS                    move straight there if one repo matches, else open the list filtered
  repohop --json              print all repos and their state as JSON
  repohop init pwsh [--name NAME]
                              print the PowerShell function that provides rh

Setup, once, in your PowerShell profile ($PROFILE):
  Invoke-Expression (& repohop init pwsh | Out-String)

Flags:
  --json      print JSON instead of opening the list
  --name      with init: call the function NAME instead of rh
  --version   print the version
  --help      print this help

Repos are searched under the folders in %APPDATA%\repohop\config.json. repohop
never changes your files; it only fetches, when you press f or F.
Exit codes: 0 done, 1 failed, 2 bad usage, 3 nothing chosen.
`

// app holds everything run needs, so tests can supply fakes.
type app struct {
	out, err    io.Writer
	interactive func() bool
	configPath  string
	newSource   func(Config) (Source, error)
	screen      func(model) (model, error) // opens the list; tests replace it
}

func main() {
	a := app{
		out: os.Stdout, err: os.Stderr,
		interactive: cli.Interactive,
		configPath:  defaultConfigPath(),
		newSource: func(cfg Config) (Source, error) {
			g, err := newGitSource(cfg)
			if err != nil {
				return nil, err
			}
			return g, nil
		},
		screen: runScreen,
	}
	code := run(a, os.Args[1:])
	waitForStarts(2 * time.Second) // never leave a git behind that is not in its job yet
	os.Exit(code)
}

// defaultConfigPath is %APPDATA%\repohop\config.json. It is "" when APPDATA is not
// set to a full path, because a relative path would put the config file in
// whatever folder the program happens to run in.
func defaultConfigPath() string {
	dir := os.Getenv("APPDATA")
	if !filepath.IsAbs(dir) {
		return ""
	}
	return filepath.Join(dir, "repohop", "config.json")
}

func run(a app, args []string) int {
	fs := flag.NewFlagSet("repohop", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	asJSON := fs.Bool("json", false, "")
	version := fs.Bool("version", false, "")
	choiceFile := fs.String("choice-file", "", "") // for the rh function only; not in --help
	name := fs.String("name", "", "")
	plain, err := cli.ParseFlags(fs, args)
	// The choice file is checked before anything else, so that a mistake cannot
	// overwrite a real file.
	if *choiceFile != "" {
		if cerr := checkChoiceFile(*choiceFile); cerr != nil {
			return usageErr(a, cerr.Error())
		}
	}
	if errors.Is(err, flag.ErrHelp) {
		fmt.Fprint(a.out, usageText)
		return cli.OK
	}
	if err != nil {
		return usageErr(a, err.Error())
	}
	if *version {
		fmt.Fprintf(a.out, "repohop %s\n", cli.Version)
		return cli.OK
	}
	isInit := *choiceFile == "" && len(plain) > 0 && plain[0] == "init"
	if *name != "" && !isInit {
		return usageErr(a, "--name only works with: repohop init pwsh")
	}
	if isInit {
		if *asJSON {
			return usageErr(a, "--json does not work with init, which prints PowerShell")
		}
		return runInit(a, plain[1:], *name)
	}
	if *asJSON {
		if len(plain) > 0 {
			return usageErr(a, "--json prints every repo, so it does not take a name")
		}
		return runJSON(a)
	}
	return runList(a, *choiceFile, strings.Join(plain, " "))
}

func usageErr(a app, msg string) int {
	fmt.Fprintf(a.err, "repohop: %s\nRun repohop --help for usage.\n", msg)
	return cli.Usage
}

// runInit prints the PowerShell function. It reads no config and prints nothing
// to stdout when the name is refused.
func runInit(a app, rest []string, name string) int {
	if len(rest) != 1 || rest[0] != "pwsh" {
		return usageErr(a, "init needs a shell, and only pwsh is supported: repohop init pwsh")
	}
	if name == "" {
		name = "rh"
	}
	text, err := pwshFunction(name)
	if err != nil {
		return usageErr(a, err.Error())
	}
	fmt.Fprint(a.out, text)
	if a.interactive() {
		line := "Invoke-Expression (& repohop init pwsh | Out-String)"
		if name != "rh" {
			line = "Invoke-Expression (& repohop init pwsh --name " + name + " | Out-String)"
		}
		fmt.Fprintf(a.err, "repohop: this is the function. To set it up, add this line to your PowerShell profile ($PROFILE):\n  %s\n", line)
	}
	return cli.OK
}

// maxNamed is how many matching repos a message names.
const maxNamed = 5

// runList is `rh` and `rh WORDS`: pick a repo, from the words when they name
// one, otherwise on the screen. The choice goes to the choice file, or to stdout
// when there is none.
func runList(a app, choiceFile, words string) int {
	interactive := a.interactive()
	if words == "" && !interactive {
		fmt.Fprintln(a.err, "repohop: the list needs a terminal. Use --json in scripts, or name a repo: rh WORDS")
		return cli.Usage
	}
	src, cfg, ok := openSource(a)
	if !ok {
		return cli.Failure
	}
	if words != "" {
		// Picking one does not run git, so it is quick.
		ctx, cancel := signalContext()
		repos, errs := src.Find(ctx)
		cancel()
		for _, err := range errs {
			fmt.Fprintf(a.err, "repohop: %s\n", describeFindError(err, a.configPath))
		}
		if repo, ok := Pick(repos, words); ok {
			return deliver(a, choiceFile, repo.Path)
		}
		if !interactive {
			return noPick(a, repos, words)
		}
	}
	m, err := a.screen(newModel(src, cfg, a.configPath, words))
	if len(m.leftRunning) > 0 {
		fmt.Fprintf(a.err, "repohop: you left while fetching %s. Git was stopped in the middle, so a .git folder may hold a leftover .lock file. If git says another process is running, delete the lock file it names.\n", ui.Clean(strings.Join(m.leftRunning, ", ")))
	}
	for _, line := range m.leaveReport {
		fmt.Fprintf(a.err, "repohop: %s\n", ui.Clean(line))
	}
	if err != nil {
		fmt.Fprintf(a.err, "repohop: %v\n", err)
		return cli.Failure
	}
	if m.choice == "" {
		return cli.Cancelled
	}
	return deliver(a, choiceFile, m.choice)
}

// noPick says why words named no single repo, when there is no terminal to ask.
func noPick(a app, repos []Repo, words string) int {
	found := Match(repos, words)
	if len(found) == 0 {
		fmt.Fprintf(a.err, "repohop: no repo matches %q.\n", words)
		return cli.Failure
	}
	var names []string
	for i, r := range found {
		if i == maxNamed {
			names = append(names, fmt.Sprintf("and %d more", len(found)-maxNamed))
			break
		}
		names = append(names, r.Label)
	}
	fmt.Fprintf(a.err, "repohop: %d repos match %q: %s. Add more words to pick one.\n", len(found), words, strings.Join(names, ", "))
	return cli.Usage
}

// deliver hands the chosen folder to rh through the choice file. Without one,
// it prints the folder and says how to make rh.
func deliver(a app, choiceFile, folder string) int {
	if choiceFile != "" {
		if err := writeChoice(choiceFile, folder); err != nil {
			fmt.Fprintf(a.err, "repohop: %v\n", err)
			return cli.Failure
		}
		return cli.OK
	}
	fmt.Fprintln(a.out, folder)
	fmt.Fprintln(a.err, "repohop: a program cannot change its shell's folder. To make rh do it, add this line to your PowerShell profile ($PROFILE):\n  Invoke-Expression (& repohop init pwsh | Out-String)")
	return cli.OK
}

// openSource reads the config and makes the data source. It reports a problem on
// stderr and returns false.
func openSource(a app) (Source, Config, bool) {
	if a.configPath == "" {
		fmt.Fprintln(a.err, "repohop: the APPDATA environment variable is not set to a full path, so the config file cannot be found. Set APPDATA and try again.")
		return nil, Config{}, false
	}
	cfg, err := LoadConfig(a.configPath)
	if err != nil {
		fmt.Fprintf(a.err, "repohop: %v\n", err)
		return nil, Config{}, false
	}
	src, err := a.newSource(cfg)
	if err != nil {
		fmt.Fprintf(a.err, "repohop: %v\n", err)
		return nil, Config{}, false
	}
	return src, cfg, true
}

// describeFindError words a problem from the search, adding where to fix it.
func describeFindError(err error, configPath string) string {
	var missing rootMissingError
	if errors.As(err, &missing) {
		return fmt.Sprintf("%s Change \"roots\" in %s.", missing.Error(), configPath)
	}
	return err.Error()
}

// jsonRow is one repo in the output of --json. The field order is the screen's.
type jsonRow struct {
	Name           string  `json:"name"`
	Path           string  `json:"path"`
	Branch         string  `json:"branch"`
	Detached       bool    `json:"detached"`
	Upstream       string  `json:"upstream"`
	Sync           string  `json:"sync"`
	Ahead          *int    `json:"ahead"`
	Behind         *int    `json:"behind"`
	Unpushed       *int    `json:"unpushed"`
	Changed        *int    `json:"changed"`
	Untracked      *int    `json:"untracked"`
	Conflicts      *int    `json:"conflicts"`
	LastCommit     *string `json:"lastCommit"`
	LastFetch      *string `json:"lastFetch"`
	NeedsAttention bool    `json:"needsAttention"`
	Error          string  `json:"error"`
	// NotChecked is true when the trust rules refused to read the repo; Reason
	// is then one of link, path, gitFolder, include, settings, indexName,
	// tooBig or changed. NewFilesCounted is false when new files were not
	// counted, and Note says why.
	NotChecked      bool   `json:"notChecked"`
	Reason          string `json:"reason"`
	NewFilesCounted bool   `json:"newFilesCounted"`
	Note            string `json:"note"`
}

func toJSONRow(r Row) jsonRow {
	j := jsonRow{Name: r.Name, Path: r.Path, Sync: r.syncCode(), NeedsAttention: r.NeedsAttention()}
	if r.Err != nil {
		j.Error = r.Err.Error()
		if nc, ok := r.NotChecked(); ok {
			j.NotChecked, j.Reason = true, string(nc.Reason)
		}
		return j
	}
	s := r.State
	if s == nil {
		return j
	}
	num := func(n int) *int { return &n }
	stamp := func(t time.Time) *string {
		if t.IsZero() {
			return nil
		}
		text := t.Format(time.RFC3339)
		return &text
	}
	j.Branch, j.Detached, j.Upstream = s.Branch, s.HasCommits() && s.Branch == "", s.Upstream
	if s.HasUpstream() {
		j.Ahead, j.Behind = num(s.Ahead), num(s.Behind)
	}
	if s.HasRemote {
		j.Unpushed = num(s.Unpushed)
	}
	j.Changed, j.Conflicts = num(s.Changed), num(s.Conflicts)
	j.NewFilesCounted, j.Note = s.NewFilesNote == "", s.NewFilesNote
	if j.NewFilesCounted {
		j.Untracked = num(s.Untracked)
	}
	j.LastCommit, j.LastFetch = stamp(s.LastCommit), stamp(s.LastFetch)
	return j
}

// runJSON prints every repo and its state. It exits 0 even when a repo has an
// error of its own, and 1 only when no root could be read at all.
func runJSON(a app) int {
	src, cfg, ok := openSource(a)
	if !ok {
		return cli.Failure
	}
	ctx, cancel := signalContext()
	defer cancel()
	repos, errs := src.Find(ctx)
	rootErrors := 0
	for _, err := range errs {
		fmt.Fprintf(a.err, "repohop: %s\n", describeFindError(err, a.configPath))
		if isRootError(err) {
			rootErrors++
		}
	}
	if rootErrors >= len(cfg.Roots) {
		return cli.Failure
	}
	rows := readAll(ctx, src, repos)
	if ctx.Err() != nil {
		fmt.Fprintln(a.err, "repohop: cancelled.")
		return cli.Cancelled
	}
	SortRows(rows)
	out := make([]jsonRow, len(rows))
	for i, r := range rows {
		out[i] = toJSONRow(r)
	}
	if err := cli.WriteJSON(a.out, out); err != nil {
		fmt.Fprintf(a.err, "repohop: write output: %v\n", err)
		return cli.Failure
	}
	return cli.OK
}
