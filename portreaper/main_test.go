package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/DanielTso/shell_tools/internal/cli"
	"github.com/DanielTso/shell_tools/internal/winproc"
)

// testApp builds an app over fakes. interactive controls cli.Interactive.
func testApp(src Source, stdin string, interactive bool, stop func(winproc.ID) error) (app, *bytes.Buffer, *bytes.Buffer) {
	var out, errb bytes.Buffer
	if stop == nil {
		stop = func(winproc.ID) error { return nil }
	}
	return app{
		src: src, stop: stop, in: strings.NewReader(stdin), out: &out, err: &errb,
		interactive: func() bool { return interactive }, windowsDir: `C:\Windows`,
	}, &out, &errb
}

func twoListeners() *fakeSource {
	return &fakeSource{
		ls: []Listener{{3000, 10, "0.0.0.0"}, {3000, 10, "::"}, {445, 4, "::"}},
		ps: fakeProcs{info: map[uint32]winproc.Info{
			10: proc(10, "node", `C:\dev\a`),
			4:  {ID: winproc.ID{PID: 4}, Name: "System", Session: 0},
		}},
	}
}

func TestJSONOutput(t *testing.T) {
	a, out, _ := testApp(twoListeners(), "", false, nil)
	if code := run(a, []string{"--json"}); code != cli.OK {
		t.Fatalf("exit %d", code)
	}
	var rows []map[string]any
	if err := json.Unmarshal(out.Bytes(), &rows); err != nil {
		t.Fatalf("not json: %v\n%s", err, out)
	}
	if len(rows) != 2 { // system rows included in JSON
		t.Fatalf("got %d rows:\n%s", len(rows), out)
	}
	for _, k := range []string{"port", "pid", "process", "folder", "command", "addresses", "services", "system", "needsAdmin"} {
		if _, ok := rows[0][k]; !ok {
			t.Errorf("field %q missing", k)
		}
	}
	if rows[0]["port"] != float64(445) || rows[0]["system"] != true || rows[1]["port"] != float64(3000) || rows[1]["system"] != false {
		t.Errorf("rows: %v", rows)
	}
}

func TestJSONWithPortAndNoMatch(t *testing.T) {
	a, out, _ := testApp(twoListeners(), "", false, nil)
	if code := run(a, []string{"3000", "--json"}); code != cli.OK {
		t.Fatalf("exit %d", code)
	}
	var rows []Row
	if err := json.Unmarshal(out.Bytes(), &rows); err != nil || len(rows) != 1 || rows[0].Port != 3000 {
		t.Fatalf("rows %v err %v\n%s", rows, err, out)
	}
	a, out, _ = testApp(twoListeners(), "", false, nil)
	if code := run(a, []string{"--json", "300"}); code != cli.OK {
		t.Fatalf("exit %d", code)
	}
	if strings.TrimSpace(out.String()) != "[]" {
		t.Fatalf("300 matched 3000: %s", out)
	}
	a, out, _ = testApp(&fakeSource{ps: fakeProcs{}}, "", false, nil)
	run(a, []string{"--json"})
	if strings.TrimSpace(out.String()) != "[]" {
		t.Fatalf("empty is %q", out)
	}
}

func TestUsageErrors(t *testing.T) {
	for _, args := range [][]string{
		{"--json", "0"}, {"--json", "65536"}, {"abc"}, {"--json", "1", "2"}, {"--nope"}, {"--tree"}, {"--yes", "3000"},
	} {
		a, out, errb := testApp(twoListeners(), "", false, nil)
		if code := run(a, args); code != cli.Usage {
			t.Errorf("%v: exit %d want 2", args, code)
		}
		if out.Len() != 0 || errb.Len() == 0 {
			t.Errorf("%v: stdout %q stderr %q", args, out, errb)
		}
	}
}

func TestVersionAndHelp(t *testing.T) {
	a, out, _ := testApp(twoListeners(), "", false, nil)
	if code := run(a, []string{"--version"}); code != cli.OK || !strings.Contains(out.String(), "portreaper") {
		t.Errorf("version: %d %q", code, out)
	}
	for _, flag := range []string{"--help", "-h"} {
		a, out, _ = testApp(twoListeners(), "", false, nil)
		if code := run(a, []string{flag}); code != cli.OK || !strings.Contains(out.String(), "kill") {
			t.Errorf("%s: %d %q", flag, code, out)
		}
	}
}

func TestListenerErrorIsFailure(t *testing.T) {
	src := twoListeners()
	src.err = bytes.ErrTooLarge
	a, _, errb := testApp(src, "", false, nil)
	if code := run(a, []string{"--json"}); code != cli.Failure || errb.Len() == 0 {
		t.Errorf("exit %d stderr %q", code, errb)
	}
}

func TestJSONLeavesOutProcessStartedAfterListenersWereRead(t *testing.T) {
	setClock(t, started.Add(-time.Hour)) // everything in the fake started after this
	a, out, _ := testApp(twoListeners(), "", false, nil)
	if code := run(a, []string{"--json"}); code != cli.OK {
		t.Fatalf("exit %d", code)
	}
	var rows []Row
	if err := json.Unmarshal(out.Bytes(), &rows); err != nil {
		t.Fatal(err)
	}
	// Only PID 4 stays: its start time cannot be read, so it is not known to be new.
	if len(rows) != 1 || rows[0].PID != 4 {
		t.Fatalf("rows survived: %s", out)
	}
}
