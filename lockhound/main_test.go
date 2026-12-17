package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/DanielTso/shell_tools/internal/cli"
	"github.com/DanielTso/shell_tools/internal/winproc"
)

// testApp builds an app over fakes. resolve answers with tgt, or with err.
func testApp(src Source, tgt Target, err error) (app, *bytes.Buffer, *bytes.Buffer) {
	var out, errb bytes.Buffer
	return app{
		src: src, stop: func(winproc.ID) error { return nil },
		in: strings.NewReader(""), out: &out, err: &errb,
		interactive: func() bool { return false },
		env:         env,
		resolve:     func(string) (Target, error) { return tgt, err },
	}, &out, &errb
}

func folderTarget() Target { return Target{Path: root, Folder: true} }

// report is the JSON that --json prints.
type report struct {
	Path                string `json:"path"`
	Holders             []Row  `json:"holders"`
	CheckedFiles        int    `json:"checkedFiles"`
	OnlineOnlyFiles     int    `json:"onlineOnlyFiles"`
	UnreadableFiles     int    `json:"unreadableFiles"`
	UnreadableProcesses int    `json:"unreadableProcesses"`
	StoppedAtLimit      bool   `json:"stoppedAtLimit"`
	CheckError          string `json:"checkError"`
	VerifiedFiles       int    `json:"verifiedFiles"`
}

func TestUsageErrors(t *testing.T) {
	for _, c := range []struct {
		name string
		args []string
		err  error
	}{
		{"no path", nil, nil},
		{"json without a path", []string{"--json"}, nil},
		{"two paths", []string{"a", "b"}, nil},
		{"empty path", []string{""}, nil},
		{"unknown flag", []string{"--nope", "a"}, nil},
		{"network path", []string{`\\server\share`}, fmt.Errorf("%w: x", errNetwork)},
		{"empty after tidying", []string{`"`}, errEmpty},
	} {
		t.Run(c.name, func(t *testing.T) {
			a, out, errb := testApp(newFake(scanProcs()), folderTarget(), c.err)
			if code := run(a, c.args); code != cli.Usage {
				t.Errorf("exit %d want 2", code)
			}
			if out.Len() != 0 || errb.Len() == 0 {
				t.Errorf("stdout %q stderr %q", out, errb)
			}
		})
	}
}

func TestVersionAndHelp(t *testing.T) {
	a, out, _ := testApp(newFake(scanProcs()), folderTarget(), nil)
	if code := run(a, []string{"--version"}); code != cli.OK || !strings.Contains(out.String(), "lockhound") {
		t.Errorf("version: %d %q", code, out)
	}
	for _, flag := range []string{"--help", "-h"} {
		a, out, _ = testApp(newFake(scanProcs()), folderTarget(), nil)
		if code := run(a, []string{flag}); code != cli.OK || !strings.Contains(out.String(), "--json") || !strings.Contains(out.String(), "PATH") {
			t.Errorf("%s: %d %q", flag, code, out)
		}
	}
}

func TestMissingPathExitsOne(t *testing.T) {
	a, out, errb := testApp(newFake(scanProcs()), folderTarget(), fmt.Errorf("%w: %s", errNotFound, `C:\nope`))
	if code := run(a, []string{"--json", `C:\nope`}); code != cli.Failure {
		t.Errorf("exit %d want 1", code)
	}
	if out.Len() != 0 || !strings.Contains(errb.String(), `C:\nope`) {
		t.Errorf("stdout %q stderr %q", out, errb)
	}
	// And with the real lookup, on a path that cannot exist.
	a, out, errb = testApp(newFake(scanProcs()), folderTarget(), nil)
	a.resolve = ResolveTarget
	if code := run(a, []string{"--json", tempRoot(t) + `\does\not\exist`}); code != cli.Failure || out.Len() != 0 {
		t.Errorf("exit %d stdout %q", code, out)
	}
}

func TestJSONShape(t *testing.T) {
	a, out, errb := testApp(newFake(scanProcs()), folderTarget(), nil)
	f := a.src.(*fakeSource)
	f.addFile(root + `\a.txt`)
	if code := run(a, []string{"--json", root}); code != cli.OK {
		t.Fatalf("exit %d stderr %q", code, errb)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(out.Bytes(), &raw); err != nil {
		t.Fatalf("not json: %v\n%s", err, out)
	}
	for _, k := range []string{"path", "holders", "checkedFiles", "onlineOnlyFiles", "unreadableFiles", "unreadableProcesses", "stoppedAtLimit", "checkError", "verifiedFiles"} {
		if _, ok := raw[k]; !ok {
			t.Errorf("field %q missing", k)
		}
	}
	if string(raw["holders"]) != "[]" {
		t.Errorf("empty holders is %s, want []", raw["holders"])
	}
	if errb.Len() != 0 {
		t.Errorf("stderr %q", errb)
	}
}

func TestJSONFindsHoldersAndWorkingFolders(t *testing.T) {
	ps := procs(proc(10, "node", `C:\p\sub`), proc(11, "OneDrive", `C:\work`))
	a, out, _ := testApp(newFake(ps), folderTarget(), nil)
	f := a.src.(*fakeSource)
	f.addFile(root + `\sub\held.txt`)
	f.holdFile(root+`\sub\held.txt`, holder(10, "node.exe", started), holder(11, "OneDrive.exe", started))
	if code := run(a, []string{"--json", root}); code != cli.OK {
		t.Fatalf("exit %d", code)
	}
	var r report
	if err := json.Unmarshal(out.Bytes(), &r); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, h := range r.Holders {
		got = append(got, fmt.Sprintf("%s/%d/%s/%s", h.Process, h.PID, h.How, h.Where))
		if h.Paths == nil || h.Services == nil {
			t.Errorf("a slice is null in %+v", h)
		}
	}
	want := []string{`node/10/working folder/sub`, `node/10/file open/sub\held.txt`, `OneDrive/11/file open/sub\held.txt`}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("got  %v\nwant %v", got, want)
	}
	if r.Path != root || r.CheckedFiles != 1 {
		t.Errorf("report %+v", r)
	}
}

func TestJSONFailedScanPrintsNothing(t *testing.T) {
	for _, c := range []struct {
		name  string
		setup func(*fakeSource)
	}{
		{"windows cannot answer", func(f *fakeSource) { f.addFile(root + `\a.txt`); f.unavailable = -1 }},
		{"folder cannot be read", func(f *fakeSource) {}}, // not in the fake
		{"processes cannot be read", func(f *fakeSource) {
			f.addFile(root + `\a.txt`)
			f.holdFile(root+`\a.txt`, holder(10, "node.exe", started))
			f.psErr = errors.New("snapshot failed")
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			a, out, errb := testApp(newFake(scanProcs()), folderTarget(), nil)
			c.setup(a.src.(*fakeSource))
			if code := run(a, []string{"--json", root}); code != cli.Failure {
				t.Errorf("exit %d want 1", code)
			}
			if out.Len() != 0 || errb.Len() == 0 {
				t.Errorf("stdout %q stderr %q", out, errb)
			}
		})
	}
}

func TestJSONFailedRecheckPrintsNothing(t *testing.T) {
	a, out, errb := testApp(newFake(scanProcs()), folderTarget(), nil)
	f := a.src.(*fakeSource)
	f.addFile(root + `\a.txt`)
	// The scan works, and then the process list cannot be read for the recheck.
	f.onHolders = func([]string) { f.mu.Lock(); f.psErr = errors.New("snapshot failed"); f.mu.Unlock() }
	if code := run(a, []string{"--json", root}); code != cli.Failure || out.Len() != 0 || errb.Len() == 0 {
		t.Fatalf("exit %d stdout %q stderr %q", code, out, errb)
	}
}

func TestJSONCounts(t *testing.T) {
	cloud := proc(20, "svc", "")
	cloud.NeedsAdmin = true
	ps := procs(proc(10, "node", `C:\work`), cloud, func() winproc.Info { i := proc(21, "svc2", ""); i.NeedsAdmin = true; return i }())
	a, out, _ := testApp(newFake(ps), folderTarget(), nil)
	f := a.src.(*fakeSource)
	for _, p := range fileNames(30) {
		f.addFile(p)
	}
	f.add(root, Entry{Name: "cloud1.txt", OnlineOnly: true})
	f.add(root, Entry{Name: "cloud2.txt", OnlineOnly: true})
	f.addFile(root + `\locked\x.txt`)
	f.dirErr[lc(root+`\locked`)] = errors.New("denied")
	f.denied[lc(fileNames(30)[5])] = true
	if code := run(a, []string{"--json", root}); code != cli.OK {
		t.Fatalf("exit %d", code)
	}
	var r report
	if err := json.Unmarshal(out.Bytes(), &r); err != nil {
		t.Fatal(err)
	}
	if r.VerifiedFiles != 29 {
		t.Errorf("verified %d: only the files that were answered count", r.VerifiedFiles)
	}
	if r.CheckedFiles != 30 || r.OnlineOnlyFiles != 2 || r.UnreadableFiles != 2 || r.UnreadableProcesses != 2 || r.StoppedAtLimit {
		t.Errorf("report %+v", r)
	}
}

func TestJSONFileThatCannotBeCheckedExitsOneAndSaysWhy(t *testing.T) {
	file := root + `\locked.txt`
	for _, c := range []struct {
		name string
		tgt  Target
		prep func(f *fakeSource)
		want string
	}{
		{"file", Target{Path: file}, func(f *fakeSource) { f.denied[lc(file)] = true }, "This file could not be checked"},
		{"folder", folderTarget(), func(f *fakeSource) { f.addFile(file); f.denied[lc(file)] = true }, "No file in this folder could be checked"},
	} {
		t.Run(c.name, func(t *testing.T) {
			a, out, errb := testApp(newFake(scanProcs()), c.tgt, nil)
			c.prep(a.src.(*fakeSource))
			if code := run(a, []string{"--json", "x"}); code != cli.Failure {
				t.Errorf("exit %d want 1", code)
			}
			var r report
			if err := json.Unmarshal(out.Bytes(), &r); err != nil {
				t.Fatalf("the object was not printed: %v\n%s", err, out)
			}
			if !strings.Contains(r.CheckError, "Access is denied") || r.UnreadableFiles != 1 || r.Holders == nil || len(r.Holders) != 0 {
				t.Errorf("report %+v", r)
			}
			if !strings.Contains(errb.String(), c.want) || !strings.Contains(errb.String(), "Access is denied") {
				t.Errorf("stderr %q", errb)
			}
		})
	}
}

func TestJSONCheckErrorIsEmptyWhenAllIsWell(t *testing.T) {
	a, out, _ := testApp(newFake(scanProcs()), folderTarget(), nil)
	a.src.(*fakeSource).addFile(root + `\a.txt`)
	if code := run(a, []string{"--json", "x"}); code != cli.OK {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(out.String(), `"checkError": ""`) {
		t.Errorf("output %s", out)
	}
}

func TestJSONOutputIsPlainASCII(t *testing.T) {
	ps := procs(proc(10, "node", "C:\\p\\日本語"))
	a, out, _ := testApp(newFake(ps), folderTarget(), nil)
	f := a.src.(*fakeSource)
	f.addFile(root + `\日本語\é.txt`)
	f.holdFile(root+`\日本語\é.txt`, holder(10, "node.exe", started))
	if code := run(a, []string{"--json", root}); code != cli.OK {
		t.Fatalf("exit %d", code)
	}
	for _, b := range out.Bytes() {
		if b >= 0x80 {
			t.Fatalf("non-ASCII byte in the output:\n%s", out)
		}
	}
	var r report
	if err := json.Unmarshal(out.Bytes(), &r); err != nil || len(r.Holders) != 2 || r.Holders[1].Where != `日本語\é.txt` {
		t.Fatalf("err %v holders %+v", err, r.Holders)
	}
}

func TestJSONBigFolderWarnsOnce(t *testing.T) {
	for _, c := range []struct {
		files int
		warn  bool
	}{{5000, false}, {5001, true}} {
		a, out, errb := testApp(newFake(scanProcs()), folderTarget(), nil)
		f := a.src.(*fakeSource)
		for i := 0; i < c.files; i++ {
			f.add(root, Entry{Name: fmt.Sprintf("f%05d.txt", i)})
		}
		if code := run(a, []string{"--json", root}); code != cli.OK {
			t.Fatalf("exit %d", code)
		}
		want := fmt.Sprintf("lockhound: checking %s files. The first scan of a big folder can take several minutes.\n", commas(c.files))
		if c.warn && errb.String() != want {
			t.Errorf("%d files: stderr %q want %q", c.files, errb, want)
		}
		if !c.warn && errb.Len() != 0 {
			t.Errorf("%d files: stderr %q", c.files, errb)
		}
		if out.Len() == 0 {
			t.Error("no output")
		}
	}
}

func TestCommas(t *testing.T) {
	for in, want := range map[int]string{0: "0", 7: "7", 999: "999", 1000: "1,000", 44975: "44,975", 1234567: "1,234,567", -1500: "-1,500"} {
		if got := commas(in); got != want {
			t.Errorf("commas(%d) = %q want %q", in, got, want)
		}
	}
}

func TestOnlineOnlyTargetIsReportedNotChecked(t *testing.T) {
	a, out, _ := testApp(newFake(scanProcs()), Target{Path: root + `\cloud.txt`, OnlineOnly: true}, nil)
	if code := run(a, []string{"--json", "x"}); code != cli.OK {
		t.Fatalf("exit %d", code)
	}
	var r report
	if err := json.Unmarshal(out.Bytes(), &r); err != nil || r.OnlineOnlyFiles != 1 || len(r.Holders) != 0 {
		t.Fatalf("report %+v err %v", r, err)
	}
	if a.src.(*fakeSource).callCount() != 0 {
		t.Error("asked about an online-only file")
	}
}

func TestMovesAwayFromTheFolderOnceItIsResolved(t *testing.T) {
	a, _, _ := testApp(newFake(scanProcs()), folderTarget(), nil)
	var order []string
	a.resolve = func(string) (Target, error) { order = append(order, "resolve"); return folderTarget(), nil }
	a.leave = func() { order = append(order, "leave") }
	a.src.(*fakeSource).addFile(root + `\a.txt`)
	if code := run(a, []string{"--json", root}); code != cli.OK {
		t.Fatalf("exit %d", code)
	}
	if strings.Join(order, ",") != "resolve,leave" {
		t.Errorf("order %v", order)
	}
	// A path that cannot be resolved leaves the folder alone: nothing is scanned.
	a, _, _ = testApp(newFake(scanProcs()), folderTarget(), errNotFound)
	called := false
	a.leave = func() { called = true }
	if code := run(a, []string{"--json", root}); code != cli.Failure || called {
		t.Errorf("exit %d, left the folder: %v", code, called)
	}
}

// ---- the real program, in its own process ----

// TestMain's helper mode (see helper_test.go) runs the real program: it is how
// a test starts "lockhound" in a folder of its own.
func runMainFromTest() {
	a := realApp()
	if os.Getenv("LOCKHOUND_TEST_NOLEAVE") == "1" {
		a.leave = nil // a control: without the move, the folder stays held
	}
	args := os.Args[1:]
	for i, x := range os.Args {
		if x == "--" { // what follows is the command line of the program
			args = os.Args[i+1:]
			break
		}
	}
	code := run(a, args)
	cwd, _ := os.Getwd()
	fmt.Printf("done %d %s\n", code, cwd)
	bufio.NewScanner(os.Stdin).Scan() // wait to be told to end, or for stdin to close
	os.Exit(code)
}

// startProgram starts the test binary as lockhound with args, inside dir. It
// returns the JSON it printed and the working folder it reports.
func startProgram(t *testing.T, dir string, env2 string, args ...string) (jsonOut []byte, cwd string, stop func()) {
	t.Helper()
	cmd := exec.Command(os.Args[0], append([]string{"-test.run=^$", "--"}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "LOCKHOUND_TEST_MAIN=1")
	if env2 != "" {
		cmd.Env = append(cmd.Env, env2)
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	outp, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { cmd.Wait(); close(done) }()
	stop = func() {
		in.Close()
		cmd.Process.Kill() // our own child
		<-done
	}
	t.Cleanup(stop)
	sc := bufio.NewScanner(outp)
	var buf bytes.Buffer
	for sc.Scan() {
		line := sc.Text()
		if rest, ok := strings.CutPrefix(line, "done "); ok {
			_, cwd, _ = strings.Cut(rest, " ")
			return buf.Bytes(), cwd, stop
		}
		buf.WriteString(line + "\n")
	}
	t.Fatalf("the program ended without finishing: %q", buf.String())
	return
}

func TestLiveProgramDoesNotHoldItsFolder(t *testing.T) {
	empty := tempRoot(t)

	for _, c := range []struct {
		name, env string
		holds     bool
	}{
		{"as built", "", false},
		{"control: without the move", "LOCKHOUND_TEST_NOLEAVE=1", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := empty
			if c.holds {
				dir = tempRoot(t)
			}
			out, cwd, stop := startProgram(t, dir, c.env, "--json", dir)
			var r report
			if err := json.Unmarshal(out, &r); err != nil {
				t.Fatalf("not json: %v\n%s", err, out)
			}
			if len(r.Holders) != 0 {
				t.Errorf("holders %+v: the program listed itself", r.Holders)
			}
			err := os.Remove(dir) // fails while a program is working inside the folder
			if c.holds {
				if err == nil {
					t.Fatal("control: the folder could be removed, so this test proves nothing")
				}
				t.Logf("control: the folder is held, as expected: %v", err)
			} else {
				if err != nil {
					t.Errorf("the folder cannot be removed while lockhound runs: %v (it works in %q)", err, cwd)
				}
				if !strings.EqualFold(cwd, windowsDir()) {
					t.Errorf("working folder %q, want %q", cwd, windowsDir())
				}
			}
			stop()
		})
	}
}
