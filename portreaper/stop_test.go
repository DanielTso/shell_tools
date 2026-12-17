package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/DanielTso/shell_tools/internal/cli"
	"github.com/DanielTso/shell_tools/internal/winproc"
)

func init() { pollEvery, pollFor = 5*time.Millisecond, 60*time.Millisecond }

// recorder is a stop function that records what it was asked to stop.
type recorder struct {
	stopped []uint32
	errFor  map[uint32]error
	after   func(pid uint32) // runs after a successful stop
}

func (r *recorder) stop(id winproc.ID) error {
	if err := r.errFor[id.PID]; err != nil {
		return err
	}
	r.stopped = append(r.stopped, id.PID)
	if r.after != nil {
		r.after(id.PID)
	}
	return nil
}

// treeProcs: 10 (node, port 3000) has children 11 (deeper 12) and 13.
func treeProcs() fakeProcs {
	return fakeProcs{
		info: map[uint32]winproc.Info{
			10: proc(10, "node", `C:\dev\a`), 11: proc(11, "cmd", `C:\dev\a`),
			12: proc(12, "esbuild", `C:\dev\a`), 13: proc(13, "tsc", `C:\dev\a`),
			99: proc(99, "node", `C:\dev\a`),
		},
		children: map[uint32][]winproc.Info{10: {
			proc(12, "esbuild", `C:\dev\a`), proc(11, "cmd", `C:\dev\a`), proc(13, "tsc", `C:\dev\a`)}},
		refuse: map[uint32]error{},
	}
}

func rowFor(t *testing.T, ps Processes, ls []Listener, port uint16) Row {
	t.Helper()
	rows := BuildRows(ls, ps, `C:\Windows`)
	for _, r := range rows {
		if r.Port == port {
			return r
		}
	}
	t.Fatal("no row")
	return Row{}
}

func pids(in []winproc.Info) []uint32 {
	var out []uint32
	for _, i := range in {
		out = append(out, i.PID)
	}
	return out
}

func TestTargetsOrder(t *testing.T) {
	ps := treeProcs()
	row := rowFor(t, ps, []Listener{{3000, 10, "::"}}, 3000)
	got, err := Targets(ps, row, false)
	if err != nil || fmt.Sprint(pids(got)) != "[10]" {
		t.Fatalf("no tree: %v %v", pids(got), err)
	}
	got, err = Targets(ps, row, true)
	if err != nil || fmt.Sprint(pids(got)) != "[12 11 13 10]" {
		t.Fatalf("tree: %v %v", pids(got), err)
	}
}

func TestTargetsRefuseSystemRow(t *testing.T) {
	ps := treeProcs()
	row := rowFor(t, ps, []Listener{{3000, 10, "::"}}, 3000)
	row.System = true
	if _, err := Targets(ps, row, false); err == nil {
		t.Fatal("system row accepted")
	}
}

func TestTargetsRefuseWholeTreeNamingChild(t *testing.T) {
	ps := treeProcs()
	ps.refuse[11] = fmt.Errorf("%w: Dnscache", winproc.ErrService)
	row := rowFor(t, ps, []Listener{{3000, 10, "::"}}, 3000)
	got, err := Targets(ps, row, true)
	if err == nil || got != nil {
		t.Fatalf("tree with a service child accepted: %v %v", pids(got), err)
	}
	if !errors.Is(err, winproc.ErrService) || !strings.Contains(err.Error(), "cmd") || !strings.Contains(err.Error(), "11") {
		t.Errorf("error does not name the child: %v", err)
	}
	// Without --tree the parent alone is fine.
	if _, err := Targets(ps, row, false); err != nil {
		t.Errorf("parent alone refused: %v", err)
	}
}

func TestTargetsRefuseWhenRowProcessRefused(t *testing.T) {
	ps := treeProcs()
	ps.refuse[10] = winproc.ErrNeedsAdmin
	row := rowFor(t, ps, []Listener{{3000, 10, "::"}}, 3000)
	if _, err := Targets(ps, row, false); !errors.Is(err, winproc.ErrNeedsAdmin) {
		t.Fatalf("got %v", err)
	}
}

func TestTargetsRefuseChangedProcess(t *testing.T) {
	ps := treeProcs()
	row := rowFor(t, ps, []Listener{{3000, 10, "::"}}, 3000)
	changed := ps.info[10]
	changed.Started = changed.Started.Add(time.Hour)
	ps.info[10] = changed
	if _, err := Targets(ps, row, false); !errors.Is(err, winproc.ErrChanged) {
		t.Fatalf("got %v", err)
	}
}

func TestStopFreesPort(t *testing.T) {
	ps := treeProcs()
	src := &fakeSource{ls: []Listener{{3000, 10, "::"}}, ps: ps}
	rec := &recorder{after: func(uint32) { src.ls = nil }}
	targets := []winproc.Info{ps.info[12], ps.info[10]}
	res, err := Stop(context.Background(), src, rec.stop, 3000, targets, nil)
	if err != nil || !res.Freed || res.TakenBy != nil {
		t.Fatalf("res %+v err %v", res, err)
	}
	if fmt.Sprint(rec.stopped) != "[12 10]" || len(res.Stopped) != 2 {
		t.Fatalf("stopped %v / %v", rec.stopped, res.Stopped)
	}
}

func TestStopAlreadyGoneIsFineOtherErrorEndsRun(t *testing.T) {
	ps := treeProcs()
	src := &fakeSource{ls: nil, ps: ps}
	rec := &recorder{errFor: map[uint32]error{12: winproc.ErrGone}}
	res, err := Stop(context.Background(), src, rec.stop, 3000, []winproc.Info{ps.info[12], ps.info[11], ps.info[10]}, nil)
	if err != nil || fmt.Sprint(rec.stopped) != "[11 10]" || !res.Freed {
		t.Fatalf("gone: %v %+v %v", rec.stopped, res, err)
	}

	rec = &recorder{errFor: map[uint32]error{11: winproc.ErrNeedsAdmin}}
	res, err = Stop(context.Background(), src, rec.stop, 3000, []winproc.Info{ps.info[12], ps.info[11], ps.info[10]}, nil)
	if !errors.Is(err, winproc.ErrNeedsAdmin) {
		t.Fatalf("got %v", err)
	}
	if fmt.Sprint(rec.stopped) != "[12]" || len(res.Stopped) != 1 || res.Stopped[0].PID != 12 || res.Freed {
		t.Fatalf("run did not end at the failure: %v %+v", rec.stopped, res)
	}
}

func TestStopReportsPortTakenAgainWithParent(t *testing.T) {
	ps := treeProcs()
	nm := proc(5, "nodemon", `C:\dev\a`)
	newNode := proc(99, "node", `C:\dev\a`)
	newNode.ParentPID = 5
	ps.info[5], ps.info[99] = nm, newNode
	src := &fakeSource{ls: []Listener{{3000, 10, "::"}}, ps: ps}
	rec := &recorder{after: func(uint32) { src.ls = []Listener{{3000, 99, "::"}} }}
	res, err := Stop(context.Background(), src, rec.stop, 3000, []winproc.Info{ps.info[10]}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Freed || res.TakenBy == nil || res.TakenBy.PID != 99 {
		t.Fatalf("res %+v", res)
	}
	if !strings.Contains(res.TakenByParent, "nodemon") || !strings.Contains(res.TakenByParent, "5") {
		t.Errorf("parent %q", res.TakenByParent)
	}
}

func TestStopCancelledContext(t *testing.T) {
	ps := treeProcs()
	src := &fakeSource{ls: []Listener{{3000, 10, "::"}}, ps: ps}
	ctx, cancel := context.WithCancel(context.Background())
	rec := &recorder{after: func(uint32) { cancel() }}
	_, err := Stop(ctx, src, rec.stop, 3000, []winproc.Info{ps.info[10]}, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
}

// ---- the kill command ----

func killApp(src *fakeSource, stdin string, interactive bool, rec *recorder) (app, *strings.Builder, *strings.Builder) {
	a, _, _ := testApp(src, stdin, interactive, rec.stop)
	var out, errb strings.Builder
	a.out, a.err = &out, &errb
	return a, &out, &errb
}

func TestKillNotInteractiveWithoutYesStopsNothing(t *testing.T) {
	src := &fakeSource{ls: []Listener{{3000, 10, "::"}}, ps: treeProcs()}
	rec := &recorder{}
	a, _, errb := killApp(src, "y\n", false, rec)
	if code := run(a, []string{"kill", "3000"}); code != cli.Usage {
		t.Fatalf("exit %d", code)
	}
	if len(rec.stopped) != 0 || !strings.Contains(errb.String(), "--yes") {
		t.Errorf("stopped %v stderr %q", rec.stopped, errb)
	}
}

func TestKillFlagsAfterPort(t *testing.T) {
	src := &fakeSource{ls: []Listener{{3000, 10, "::"}}, ps: treeProcs()}
	rec := &recorder{after: func(uint32) { src.ls = nil }}
	a, out, errb := killApp(src, "", false, rec)
	if code := run(a, []string{"kill", "3000", "--tree", "--yes"}); code != cli.OK {
		t.Fatalf("exit %d: %s %s", code, out, errb)
	}
	if fmt.Sprint(rec.stopped) != "[12 11 13 10]" {
		t.Errorf("stopped %v", rec.stopped)
	}
	if !strings.Contains(out.String(), "free") {
		t.Errorf("no result: %q", out)
	}
}

func TestKillServiceChildStopsNothing(t *testing.T) {
	ps := treeProcs()
	ps.refuse[13] = winproc.ErrService
	src := &fakeSource{ls: []Listener{{3000, 10, "::"}}, ps: ps}
	rec := &recorder{}
	a, _, errb := killApp(src, "", false, rec)
	if code := run(a, []string{"kill", "3000", "--tree", "--yes"}); code != cli.Failure {
		t.Fatalf("exit %d", code)
	}
	if len(rec.stopped) != 0 || !strings.Contains(errb.String(), "tsc") {
		t.Errorf("stopped %v stderr %q", rec.stopped, errb)
	}
}

func TestKillNothingListening(t *testing.T) {
	src := &fakeSource{ps: treeProcs()}
	rec := &recorder{}
	a, _, errb := killApp(src, "", false, rec)
	if code := run(a, []string{"kill", "3000", "--yes"}); code != cli.Failure || !strings.Contains(errb.String(), "Nothing is listening") {
		t.Fatalf("exit %d %q", code, errb)
	}
}

func TestKillTwoHoldersStopsNothing(t *testing.T) {
	src := &fakeSource{ls: []Listener{{3000, 10, "127.0.0.1"}, {3000, 99, "::1"}}, ps: treeProcs()}
	rec := &recorder{}
	a, _, errb := killApp(src, "", true, rec)
	if code := run(a, []string{"kill", "3000", "--yes"}); code != cli.Failure {
		t.Fatalf("exit %d", code)
	}
	e := errb.String()
	if len(rec.stopped) != 0 || !strings.Contains(e, "10") || !strings.Contains(e, "99") || !strings.Contains(e, "portreaper 3000") {
		t.Errorf("stopped %v stderr %q", rec.stopped, e)
	}
}

func TestKillSystemRowRefused(t *testing.T) {
	ps := treeProcs()
	svc := proc(10, "svchost", "")
	svc.Services = []string{"Dnscache"}
	ps.info[10] = svc
	src := &fakeSource{ls: []Listener{{3000, 10, "::"}}, ps: ps}
	rec := &recorder{}
	a, _, errb := killApp(src, "", true, rec)
	if code := run(a, []string{"kill", "3000", "--yes"}); code != cli.Failure || len(rec.stopped) != 0 {
		t.Fatalf("exit %d stopped %v %q", code, rec.stopped, errb)
	}
}

func TestKillConfirmation(t *testing.T) {
	mk := func() *fakeSource {
		return &fakeSource{ls: []Listener{{3000, 10, "::"}}, ps: func() fakeProcs {
			ps := treeProcs()
			bad := proc(10, "node", "C:\\dev\\a\x1b[2J\x1b]0;pwned\x07")
			ps.info[10] = bad
			return ps
		}()}
	}
	for _, in := range []string{"\n", "n\n", "yes please\n", ""} {
		src := mk()
		rec := &recorder{}
		a, out, _ := killApp(src, in, true, rec)
		if code := run(a, []string{"kill", "3000"}); code != cli.Cancelled || len(rec.stopped) != 0 {
			t.Errorf("input %q: exit %d stopped %v", in, code, rec.stopped)
		}
		o := out.String()
		if !strings.Contains(o, "node") || !strings.Contains(o, "10") || !strings.Contains(o, "hard stop") {
			t.Errorf("prompt lacks name, PID or warning:\n%s", o)
		}
		if strings.Contains(o, "\x1b") {
			t.Errorf("escape code reached the screen: %q", o)
		}
	}
	src := mk()
	rec := &recorder{after: func(uint32) { src.ls = nil }}
	a, _, _ := killApp(src, "y\n", true, rec)
	if code := run(a, []string{"kill", "3000"}); code != cli.OK || fmt.Sprint(rec.stopped) != "[10]" {
		t.Errorf("y: exit %d stopped %v", code, rec.stopped)
	}
}

func TestKillPortRetakenExitsOneAndNamesParent(t *testing.T) {
	ps := treeProcs()
	ps.info[5] = proc(5, "nodemon", `C:\dev\a`)
	n := proc(99, "node", `C:\dev\a`)
	n.ParentPID = 5
	ps.info[99] = n
	src := &fakeSource{ls: []Listener{{3000, 10, "::"}}, ps: ps}
	rec := &recorder{after: func(uint32) { src.ls = []Listener{{3000, 99, "::"}} }}
	a, _, errb := killApp(src, "", false, rec)
	if code := run(a, []string{"kill", "3000", "--yes"}); code != cli.Failure {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(errb.String(), "nodemon") || !strings.Contains(errb.String(), "99") {
		t.Errorf("stderr %q", errb)
	}
}

func TestKillStopFailureExitsOne(t *testing.T) {
	src := &fakeSource{ls: []Listener{{3000, 10, "::"}}, ps: treeProcs()}
	rec := &recorder{errFor: map[uint32]error{10: winproc.ErrNeedsAdmin}}
	a, _, errb := killApp(src, "", false, rec)
	if code := run(a, []string{"kill", "3000", "--yes"}); code != cli.Failure || !strings.Contains(errb.String(), "administrator") {
		t.Fatalf("exit %d %q", code, errb)
	}
}

func TestKillBadPort(t *testing.T) {
	a, _, _ := killApp(&fakeSource{ps: treeProcs()}, "", false, &recorder{})
	if code := run(a, []string{"kill", "70000", "--yes"}); code != cli.Usage {
		t.Errorf("exit %d", code)
	}
	if code := run(a, []string{"kill", "--yes"}); code != cli.Usage {
		t.Errorf("no port: exit %d", code)
	}
}

// ---- live ----

func TestLiveKillFreesPort(t *testing.T) {
	h := startListener(t)
	var out, errb strings.Builder
	a := app{
		src: winSource{}, stop: winproc.Terminate, in: strings.NewReader(""), out: &out, err: &errb,
		interactive: func() bool { return false }, windowsDir: windowsDir(),
	}
	code := run(a, []string{"kill", fmt.Sprint(h.port), "--yes"})
	if code != cli.OK {
		t.Fatalf("exit %d\nstdout: %s\nstderr: %s", code, out.String(), errb.String())
	}
	select {
	case <-h.done:
	case <-time.After(3 * time.Second):
		t.Fatal("helper still running")
	}
	ls, _ := winSource{}.Listeners()
	for _, l := range ls {
		if l.Port == h.port {
			t.Fatalf("port %d still listening: %+v", h.port, l)
		}
	}
	if !strings.Contains(out.String(), "free") {
		t.Errorf("no result line: %q", out.String())
	}
}

func TestKillIgnoresProcessStartedAfterListenersWereRead(t *testing.T) {
	setClock(t, started.Add(-time.Hour))
	src := &fakeSource{ls: []Listener{{3000, 10, "::"}}, ps: treeProcs()}
	rec := &recorder{}
	a, _, errb := killApp(src, "", false, rec)
	if code := run(a, []string{"kill", "3000", "--yes"}); code != cli.Failure || len(rec.stopped) != 0 {
		t.Fatalf("exit %d stopped %v %q", code, rec.stopped, errb)
	}
	if !strings.Contains(errb.String(), "Nothing is listening") {
		t.Errorf("stderr %q", errb)
	}
}

func TestKillWithJSONIsUsageErrorAndStopsNothing(t *testing.T) {
	for _, args := range [][]string{
		{"--json", "kill", "3000", "--yes"},
		{"kill", "3000", "--yes", "--json"},
		{"kill", "--json", "3000", "--tree", "--yes"},
	} {
		src := &fakeSource{ls: []Listener{{3000, 10, "::"}}, ps: treeProcs()}
		rec := &recorder{}
		a, out, errb := killApp(src, "y\n", true, rec)
		if code := run(a, args); code != cli.Usage {
			t.Errorf("%v: exit %d", args, code)
		}
		if len(rec.stopped) != 0 || out.Len() != 0 || !strings.Contains(errb.String(), "--json") {
			t.Errorf("%v: stopped %v stdout %q stderr %q", args, rec.stopped, out, errb)
		}
	}
}

// ---- holders from before the stop ----

// longWait gives a test a poll window far longer than it should ever use, so
// that a result which waited for it is caught by the clock.
func longWait(t *testing.T) {
	t.Helper()
	oe, of := pollEvery, pollFor
	pollEvery, pollFor = 5*time.Millisecond, 3*time.Second
	t.Cleanup(func() { pollEvery, pollFor = oe, of })
}

// twoHolders: PID 10 on 127.0.0.1:3000 and PID 12 on ::1:3000.
func twoHolders() (*fakeSource, []winproc.ID) {
	ps := treeProcs()
	src := &fakeSource{ls: []Listener{{3000, 10, "127.0.0.1"}, {3000, 12, "::1"}}, ps: ps}
	return src, []winproc.ID{ps.info[10].ID, ps.info[12].ID}
}

func TestStopOtherHolderIsStillListeningNotTakenAgain(t *testing.T) {
	longWait(t)
	src, before := twoHolders()
	rec := &recorder{after: func(uint32) { src.ls = []Listener{{3000, 12, "::1"}} }}
	start := time.Now()
	res, err := Stop(context.Background(), src, rec.stop, 3000, []winproc.Info{src.ps.(fakeProcs).info[10]}, before)
	if err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > time.Second {
		t.Errorf("waited %v for a holder that was never stopped", time.Since(start))
	}
	if res.TakenBy != nil || res.Freed {
		t.Errorf("res %+v", res)
	}
	if len(res.StillListening) != 1 || res.StillListening[0].PID != 12 || res.StillListening[0].Process != "esbuild" {
		t.Errorf("still listening: %+v", res.StillListening)
	}
}

func TestStopNewProcessAlongsideOtherHolder(t *testing.T) {
	src, before := twoHolders()
	ps := src.ps.(fakeProcs)
	ps.info[99] = proc(99, "node", `C:\dev\a`)
	rec := &recorder{after: func(uint32) { src.ls = []Listener{{3000, 12, "::1"}, {3000, 99, "::"}} }}
	res, err := Stop(context.Background(), src, rec.stop, 3000, []winproc.Info{ps.info[10]}, before)
	if err != nil {
		t.Fatal(err)
	}
	if res.TakenBy == nil || res.TakenBy.PID != 99 {
		t.Errorf("TakenBy %+v", res.TakenBy)
	}
	if len(res.StillListening) != 1 || res.StillListening[0].PID != 12 {
		t.Errorf("still listening: %+v", res.StillListening)
	}
}

func TestStopReusedPIDIsNotTheOldHolder(t *testing.T) {
	src, before := twoHolders()
	ps := src.ps.(fakeProcs)
	// PID 12 was a holder; now a different process (other start time) has it.
	other := proc(12, "python", `C:\dev\b`)
	other.Started = other.Started.Add(time.Hour)
	ps.info[12] = other
	rec := &recorder{after: func(uint32) { src.ls = []Listener{{3000, 12, "::1"}} }}
	res, err := Stop(context.Background(), src, rec.stop, 3000, []winproc.Info{ps.info[10]}, before)
	if err != nil {
		t.Fatal(err)
	}
	if res.TakenBy == nil || res.TakenBy.PID != 12 || len(res.StillListening) != 0 {
		t.Errorf("res %+v", res)
	}
}

func TestStopStoppedTargetStillListeningIsWaitedFor(t *testing.T) {
	src, before := twoHolders()
	rec := &recorder{} // the stopped process keeps its socket for now
	res, err := Stop(context.Background(), src, rec.stop, 3000, []winproc.Info{src.ps.(fakeProcs).info[10]}, before)
	if err != nil {
		t.Fatal(err)
	}
	if res.Freed || res.TakenBy != nil {
		t.Errorf("res %+v", res)
	}
	if len(res.StillListening) != 1 || res.StillListening[0].PID != 12 {
		t.Errorf("still listening: %+v", res.StillListening)
	}
}

func TestStopIgnoresListenerThatStartedAfterThePollBegan(t *testing.T) {
	// A process whose start time is after the stamp taken before the listeners
	// were read may have reused a PID: it is left out for this poll.
	src, before := twoHolders()
	rec := &recorder{after: func(uint32) { src.ls = []Listener{{3000, 99, "::"}} }}
	ps := src.ps.(fakeProcs)
	ps.info[99] = proc(99, "node", `C:\dev\a`)
	setClock(t, started.Add(-time.Hour))
	res, err := Stop(context.Background(), src, rec.stop, 3000, []winproc.Info{ps.info[10]}, before)
	if err != nil || res.TakenBy != nil || res.Freed {
		t.Fatalf("res %+v err %v", res, err)
	}
}

func TestKillPartialTreeNamesWhatWasStoppedThenTheError(t *testing.T) {
	src := &fakeSource{ls: []Listener{{3000, 10, "::"}}, ps: treeProcs()}
	rec := &recorder{errFor: map[uint32]error{10: winproc.ErrNeedsAdmin}}
	a, out, errb := killApp(src, "", false, rec)
	if code := run(a, []string{"kill", "3000", "--tree", "--yes"}); code != cli.Failure {
		t.Fatalf("exit %d", code)
	}
	if o := out.String(); !strings.Contains(o, "Stopped esbuild (PID 12)") || !strings.Contains(o, "Stopped tsc (PID 13)") || strings.Contains(o, "Stopped node") {
		t.Errorf("stdout %q", o)
	}
	if !strings.Contains(errb.String(), "administrator") {
		t.Errorf("stderr %q", errb)
	}
}

func TestKillDoesNotClaimToHaveStoppedWhatHadAlreadyEnded(t *testing.T) {
	src := &fakeSource{ls: []Listener{{3000, 10, "::"}}, ps: treeProcs()}
	rec := &recorder{}
	a, out, _ := killApp(src, "", false, rec)
	a.stop = func(winproc.ID) error { src.ls = nil; return winproc.ErrGone } // it ended by itself
	if code := run(a, []string{"kill", "3000", "--yes"}); code != cli.OK {
		t.Fatalf("exit %d", code)
	}
	if o := out.String(); strings.Contains(o, "Stopped") || !strings.Contains(o, "already ended") {
		t.Errorf("stdout %q", o)
	}
}

// scriptedSource returns a different listener table on each poll: step n of
// steps for the nth read, then the last one for ever.
type scriptedSource struct {
	steps [][]Listener
	ps    Processes
	reads int
}

func (s *scriptedSource) Listeners() ([]Listener, error) {
	i := min(s.reads, len(s.steps)-1)
	s.reads++
	return s.steps[i], nil
}
func (s *scriptedSource) Processes() (Processes, error) { return s.ps, nil }

func TestStopUnknownListenerThatLeavesLaterMeansFreed(t *testing.T) {
	// PID 99 started after the stamp on the first polls, so it is unknown, and
	// then it goes away. The port is not free until it has.
	ps := treeProcs()
	src := &scriptedSource{
		steps: [][]Listener{{{3000, 99, "::"}}, {{3000, 99, "::"}}, {{3000, 99, "::"}}, nil},
		ps:    ps,
	}
	setClock(t, started.Add(-time.Hour))
	res, err := Stop(context.Background(), src, (&recorder{}).stop, 3000, []winproc.Info{ps.info[10]}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Freed || res.TakenBy != nil {
		t.Errorf("res %+v", res)
	}
	if src.reads < 4 {
		t.Errorf("stopped looking after %d reads while a listener was there", src.reads)
	}
}

func TestStopListenerMissingFromSnapshotIsNotFree(t *testing.T) {
	// PID 77 listens, but the process snapshot does not have it.
	ps := treeProcs()
	src := &fakeSource{ls: []Listener{{3000, 77, "::"}}, ps: ps}
	res, err := Stop(context.Background(), src, (&recorder{}).stop, 3000, []winproc.Info{ps.info[10]}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Freed || res.TakenBy != nil || len(res.StillListening) != 0 {
		t.Errorf("res %+v", res)
	}
}

func TestStopListenerMissingFromSnapshotThatLeavesMeansFreed(t *testing.T) {
	ps := treeProcs()
	src := &scriptedSource{steps: [][]Listener{{{3000, 77, "::"}}, {{3000, 77, "::"}}, nil}, ps: ps}
	res, err := Stop(context.Background(), src, (&recorder{}).stop, 3000, []winproc.Info{ps.info[10]}, nil)
	if err != nil || !res.Freed || res.TakenBy != nil {
		t.Fatalf("res %+v err %v", res, err)
	}
}

func TestStopUnknownListenerThatBecomesKnownIsTakenBy(t *testing.T) {
	// The first poll cannot tell who PID 99 is; a later one can.
	ps := treeProcs()
	src := &fakeSource{ls: []Listener{{3000, 99, "::"}}, ps: ps}
	calls := 0
	old := clock
	clock = func() time.Time {
		calls++
		if calls == 1 {
			return started.Add(-time.Hour)
		}
		return started.Add(time.Hour)
	}
	t.Cleanup(func() { clock = old })
	res, err := Stop(context.Background(), src, (&recorder{}).stop, 3000, []winproc.Info{ps.info[10]}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Freed || res.TakenBy == nil || res.TakenBy.PID != 99 {
		t.Errorf("res %+v", res)
	}
}

func TestStopUnknownListenerIsNeverNamedAlongsideAnotherHolder(t *testing.T) {
	// 12 was a holder and still listens; 99 is unknown. Not free, and 99 is not named.
	src, before := twoHolders()
	ps := src.ps.(fakeProcs)
	ps.info[99] = proc(99, "node", `C:\dev\a`)
	setClock(t, started.Add(-time.Hour))
	rec := &recorder{after: func(uint32) { src.ls = []Listener{{3000, 12, "::1"}, {3000, 99, "::"}} }}
	res, err := Stop(context.Background(), src, rec.stop, 3000, []winproc.Info{ps.info[10]}, before)
	if err != nil {
		t.Fatal(err)
	}
	if res.Freed || res.TakenBy != nil {
		t.Errorf("res %+v", res)
	}
	if len(res.StillListening) != 0 && res.StillListening[0].PID == 99 {
		t.Errorf("unknown holder named: %+v", res.StillListening)
	}
}

func TestKillUnknownListenerSaysStillInUse(t *testing.T) {
	ps := treeProcs()
	src := &fakeSource{ls: []Listener{{3000, 10, "::"}}, ps: ps}
	rec := &recorder{after: func(uint32) { src.ls = []Listener{{3000, 77, "::"}} }} // not in the snapshot
	a, out, errb := killApp(src, "", false, rec)
	if code := run(a, []string{"kill", "3000", "--yes"}); code != cli.Failure {
		t.Fatalf("exit %d", code)
	}
	e := errb.String()
	if !strings.Contains(e, "port 3000 is still in use.") || strings.Contains(e, "taken again") || strings.Contains(e, "77") {
		t.Errorf("stderr %q", e)
	}
	if strings.Contains(out.String(), "free") {
		t.Errorf("stdout claims free: %q", out)
	}
}

// pairedSource hands out the process snapshot that goes with each listener
// read: reads of Listeners and Processes are expected to alternate one to one.
// A Processes call without a new Listeners read gets a snapshot in which PID 99
// is a different process, as if the PID had been reused in between.
type pairedSource struct {
	ls     []Listener
	good   Processes
	reused Processes
	reads  int
	snaps  int
}

func (s *pairedSource) Listeners() ([]Listener, error) { s.reads++; return s.ls, nil }
func (s *pairedSource) Processes() (Processes, error) {
	s.snaps++
	if s.snaps > s.reads {
		return s.reused, nil
	}
	return s.good, nil
}

func TestStopNamesTheTakerFromTheSnapshotThatIdentifiedIt(t *testing.T) {
	good := treeProcs()
	nm := proc(5, "nodemon", `C:\dev\a`)
	n := proc(99, "node", `C:\dev\a`)
	n.ParentPID = 5
	good.info[5], good.info[99] = nm, n
	reused := treeProcs()
	py := proc(99, "python", `C:\dev\b`)
	py.ParentPID = 1234
	reused.info[99] = py
	src := &pairedSource{ls: []Listener{{3000, 99, "::"}}, good: good, reused: reused}
	res, err := Stop(context.Background(), src, (&recorder{}).stop, 3000, []winproc.Info{good.info[10]}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.TakenBy == nil || res.TakenBy.Process != "node" || !strings.Contains(res.TakenByParent, "nodemon") {
		t.Errorf("res %+v parent %q", res.TakenBy, res.TakenByParent)
	}
	if src.snaps != src.reads {
		t.Errorf("%d snapshots for %d listener reads", src.snaps, src.reads)
	}
}
