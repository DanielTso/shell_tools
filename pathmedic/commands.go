package main

import (
	"errors"
	"fmt"
	"strings"
	"text/tabwriter"
	"unicode/utf16"

	"github.com/DanielTso/shell_tools/internal/cli"
	"github.com/DanielTso/shell_tools/internal/ui"
)

// Source supplies the registry values and the environment. Tests use fakes.
type Source interface {
	Load() (Snapshot, error)
}

// runJSON prints every entry, machine first as Windows searches them, then user.
func runJSON(a app) int {
	snap, err := a.src.Load()
	if err != nil {
		fmt.Fprintf(a.err, "pathmedic: %v\n", err)
		return cli.Failure
	}
	for scope, v := range map[string]Value{"user": snap.User, "machine": snap.Machine} {
		if v.Problem != "" {
			fmt.Fprintf(a.err, "pathmedic: the %s PATH cannot be edited and is not listed: %s\n", scope, ui.Clean(v.Problem))
		}
	}
	checks := a.checker.CheckAll(snap)
	userRows, machineRows := Rows(Split(snap.User.Text), snap, checks)
	rows := append(machineRows, userRows...)
	if err := cli.WriteJSON(a.out, rows); err != nil {
		fmt.Fprintf(a.err, "pathmedic: write output: %v\n", err)
		return cli.Failure
	}
	return cli.OK
}

// runBackups lists the backups, newest first.
func runBackups(a app, asJSON bool) int {
	list, err := a.saver.Backups.List()
	if err != nil {
		fmt.Fprintf(a.err, "pathmedic: %v\n", err)
		return cli.Failure
	}
	if asJSON {
		if err := cli.WriteJSON(a.out, list); err != nil {
			fmt.Fprintf(a.err, "pathmedic: write output: %v\n", err)
			return cli.Failure
		}
		return cli.OK
	}
	if len(list) == 0 {
		fmt.Fprintln(a.out, "No backups yet.")
		return cli.OK
	}
	w := tabwriter.NewWriter(a.out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "ID\tDATE\tENTRIES\tCHARACTERS\tREASON\t")
	for _, b := range list {
		if b.Damaged {
			fmt.Fprintf(w, "%s\t-\t-\t-\t(damaged: cannot be restored)\t\n", ui.Clean(b.ID))
			continue
		}
		fmt.Fprintf(w, "%s\t%s\t%d\t%d\t%s\t\n", ui.Clean(b.ID), b.Created.Local().Format("2006-01-02 15:04"),
			b.Entries, b.Length, ui.Clean(b.Reason))
	}
	w.Flush()
	return cli.OK
}

// runRestore puts a backup back. Without --yes it shows what changes and asks.
func runRestore(a app, id string, yes bool) int {
	if !yes && !a.interactive() {
		fmt.Fprintln(a.err, "pathmedic: restore needs --yes when there is no terminal to ask in. Nothing was changed.")
		return cli.Usage
	}
	bk, err := a.saver.Backups.Get(id)
	if err != nil {
		fmt.Fprintf(a.err, "pathmedic: %s\nSee pathmedic backups for the backups that can be restored.\n", ui.Clean(err.Error()))
		return cli.Failure
	}
	want, err := bk.Value()
	if err != nil {
		fmt.Fprintf(a.err, "pathmedic: backup %s is damaged: %s\nSee pathmedic backups for the others.\n", ui.Clean(id), ui.Clean(err.Error()))
		return cli.Failure
	}
	// The value read here is the one Save compares against, so a change made while
	// the question is open is caught.
	cur, err := a.saver.Store.Read()
	if err != nil {
		fmt.Fprintf(a.err, "pathmedic: read the user PATH: %v\n", err)
		return cli.Failure
	}
	if cur.Problem != "" {
		fmt.Fprintf(a.err, "pathmedic: the user PATH cannot be restored over: %s. Nothing was changed.\n", ui.Clean(cur.Problem))
		return cli.Failure
	}
	if cur.Exists && cur.Type == want.Type && cur.Text == want.Text {
		fmt.Fprintln(a.out, "PATH already matches this backup.")
		return cli.OK
	}

	before, after := Split(cur.Text), Split(want.Text)
	changes := Diff(before, Match(before, after))
	fmt.Fprintf(a.out, "Backup %s (%s, %s)\nRestoring it changes the user PATH like this:\n",
		ui.Clean(id), bk.Created.Local().Format("2006-01-02 15:04"), ui.Clean(bk.Reason))
	for _, l := range previewLines(cur, want, changes) {
		fmt.Fprintln(a.out, "  "+l)
	}
	if !yes && !cli.Confirm(a.in, a.out, "Restore this backup? A backup of the current PATH is made first. [y/N] ") {
		fmt.Fprintln(a.out, "Cancelled. Nothing was changed.")
		return cli.Cancelled
	}

	res, err := a.saver.Save(cur, want, "before restoring "+id)
	msg, _ := saveMessage(res, err)
	switch {
	case errors.Is(err, ErrNoChange):
		fmt.Fprintln(a.out, "PATH already matches this backup.")
		return cli.OK
	case err != nil:
		fmt.Fprintf(a.err, "pathmedic: %s\n", ui.Clean(msg))
		return cli.Failure
	case res.NotifyErr != nil:
		fmt.Fprintf(a.err, "pathmedic: %s\n", ui.Clean(msg))
		return cli.OK
	}
	fmt.Fprintln(a.out, ui.Clean(msg))
	return cli.OK
}

// previewLines describes what a change does, with full text. Old line numbers
// are used for what goes and new ones for what comes. Entry text is cleaned of
// escape codes. It is shared by restore and the review screen.
func previewLines(before, after Value, changes []Change) []string {
	var out []string
	line := func(n int) string { return fmt.Sprintf("%-7s", fmt.Sprintf("line %d", n)) }
	for _, c := range changes {
		switch c.Kind {
		case Removed:
			out = append(out, fmt.Sprintf("- %s  %s", line(c.From), shown(c.Old)))
		case Replaced:
			out = append(out, fmt.Sprintf("~ %s  %s", line(c.From), shown(c.Old)), "     now   "+shown(c.New))
		case Moved:
			out = append(out, fmt.Sprintf("> %s  moves to line %d: %s", line(c.From), c.To, shown(c.New)))
		case Added:
			out = append(out, fmt.Sprintf("+ %s  %s", line(c.To), shown(c.New)))
		case Tail:
			what := "removed"
			if c.New == ";" {
				what = "added"
			}
			out = append(out, fmt.Sprintf("~ %-7s  the ; at the end is %s", "end", what))
		}
	}
	chars := func(v Value) string {
		if !v.Exists {
			return "(no value)"
		}
		return thousands(len(utf16.Encode([]rune(v.Text))))
	}
	typ := ""
	switch {
	case !before.Exists:
		typ = typeName(after.Type) + " (new)"
	case before.Type == after.Type:
		typ = typeName(after.Type) + " (unchanged)"
	default:
		typ = typeName(before.Type) + " -> " + typeName(after.Type)
	}
	return append(out, fmt.Sprintf("%s -> %s characters, type %s", chars(before), chars(after), typ))
}

// shown is entry text as printed: cleaned, and a blank entry named as one.
func shown(s string) string {
	if strings.TrimSpace(s) == "" {
		return "(blank entry)"
	}
	return ui.Clean(s)
}

func thousands(n int) string {
	s := fmt.Sprint(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}
