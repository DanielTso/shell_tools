package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/windows/registry"

	"github.com/DanielTso/shell_tools/internal/cli"
)

// fakeSource returns a fixed snapshot.
type fakeSource struct {
	snap  Snapshot
	err   error
	loads atomic.Int32
}

func (f *fakeSource) Load() (Snapshot, error) { f.loads.Add(1); return f.snap, f.err }

// countingStore wraps a Store and counts what happens to it.
type countingStore struct {
	Store
	reads, replaces atomic.Int32
}

func (c *countingStore) Read() (Value, error) { c.reads.Add(1); return c.Store.Read() }
func (c *countingStore) Replace(old, next Value) error {
	c.replaces.Add(1)
	return c.Store.Replace(old, next)
}

// hookReader calls hook the first time it is read, then gives its text.
type hookReader struct {
	text string
	hook func()
	r    io.Reader
}

func (h *hookReader) Read(p []byte) (int, error) {
	if h.r == nil {
		if h.hook != nil {
			h.hook()
		}
		h.r = strings.NewReader(h.text)
	}
	return h.r.Read(p)
}

func snapshotOf(t *testing.T, user, machine string) Snapshot {
	t.Helper()
	return Snapshot{
		User: mustText(t, registry.EXPAND_SZ, user), Machine: mustText(t, registry.EXPAND_SZ, machine),
		Env: testEnv(),
	}
}

// testApp builds an app over fakes. It never touches the real PATH.
func testApp(t *testing.T, src Source, store Store, stdin string, interactive bool) (app, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	var out, errb bytes.Buffer
	if store == nil {
		store = &countingStore{Store: tempStore(t)}
	}
	return app{
		src:         src,
		saver:       Saver{Store: store, Backups: testBackups(t)},
		checker:     NewChecker(newDisk(`C:\ok`), time.Second),
		in:          strings.NewReader(stdin),
		out:         &out,
		err:         &errb,
		interactive: func() bool { return interactive },
	}, &out, &errb
}

func TestJSON(t *testing.T) {
	src := &fakeSource{snap: snapshotOf(t, `%USERPROFILE%\go\bin;C:\ok;;C:\gone`, `C:\ok;C:\machine`)}
	a, out, errb := testApp(t, src, nil, "", false)
	if code := run(a, []string{"--json"}); code != cli.OK {
		t.Fatalf("exit %d: %s", code, errb)
	}
	var rows []map[string]any
	if err := json.Unmarshal(out.Bytes(), &rows); err != nil {
		t.Fatalf("not json: %v\n%s", err, out)
	}
	if len(rows) != 6 {
		t.Fatalf("%d rows:\n%s", len(rows), out)
	}
	for _, k := range []string{"scope", "line", "entry", "folder", "status", "note", "suggestion", "suggestionAt", "duplicateOf"} {
		for i, r := range rows {
			if _, ok := r[k]; !ok {
				t.Errorf("row %d: field %q missing", i, k)
			}
		}
	}
	scopes := []string{"machine", "machine", "user", "user", "user", "user"}
	for i, r := range rows {
		if r["scope"] != scopes[i] {
			t.Errorf("row %d scope %v: machine must come first", i, r["scope"])
		}
	}
	if rows[2]["entry"] != `%USERPROFILE%\go\bin` || rows[2]["status"] != "kept" || rows[2]["line"] != float64(1) {
		t.Errorf("var entry: %v", rows[2])
	}
	if rows[0]["status"] != "ok" || rows[1]["status"] != "missing" || rows[4]["status"] != "empty" || rows[3]["status"] != "duplicate" {
		t.Errorf("statuses: %v", rows)
	}
	if rows[3]["duplicateOf"] != "machine line 1" {
		t.Errorf("duplicateOf: %v", rows[3])
	}
}

func TestJSONEmptyLists(t *testing.T) {
	a, out, _ := testApp(t, &fakeSource{snap: snapshotOf(t, ``, ``)}, nil, "", false)
	if code := run(a, []string{"--json"}); code != cli.OK {
		t.Fatal(code)
	}
	if strings.TrimSpace(out.String()) != "[]" {
		t.Errorf("got %q", out)
	}
}

func TestJSONProblemValueAndLoadFailure(t *testing.T) {
	snap := snapshotOf(t, ``, `C:\ok`)
	snap.User = ParseValue(registry.BINARY, []byte{1})
	a, out, errb := testApp(t, &fakeSource{snap: snap}, nil, "", false)
	if code := run(a, []string{"--json"}); code != cli.OK {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(errb.String(), "not text") || !strings.HasPrefix(strings.TrimSpace(out.String()), "[") {
		t.Errorf("stderr %q stdout %q", errb, out)
	}
	a, _, errb = testApp(t, &fakeSource{err: errors.New("registry is gone")}, nil, "", false)
	if code := run(a, []string{"--json"}); code != cli.Failure || !strings.Contains(errb.String(), "registry is gone") {
		t.Errorf("exit %d stderr %q", code, errb)
	}
}

func TestJSONEscapeCodesAreNotCleanedInJSON(t *testing.T) {
	a, out, _ := testApp(t, &fakeSource{snap: snapshotOf(t, "C:\\a\x1b[31m", ``)}, nil, "", false)
	run(a, []string{"--json"})
	var rows []Row
	if err := json.Unmarshal(out.Bytes(), &rows); err != nil || len(rows) != 1 || rows[0].Entry != "C:\\a\x1b[31m" {
		t.Errorf("rows %+v err %v", rows, err)
	}
}

func TestBackupsCommand(t *testing.T) {
	a, out, _ := testApp(t, &fakeSource{}, nil, "", false)
	if code := run(a, []string{"backups"}); code != cli.OK || strings.TrimSpace(out.String()) != "No backups yet." {
		t.Errorf("exit %d out %q", code, out)
	}
	out.Reset()
	if code := run(a, []string{"backups", "--json"}); code != cli.OK || strings.TrimSpace(out.String()) != "[]" {
		t.Errorf("json: exit %d out %q", code, out)
	}
	id, err := a.saver.Backups.Create(mustText(t, registry.EXPAND_SZ, `C:\a;C:\b;C:\c`), "before saving edits\x1b[31m")
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(a.saver.Backups.Dir, "20200101-000000.json"), []byte("{"), 0o644)
	out.Reset()
	if code := run(a, []string{"backups"}); code != cli.OK {
		t.Fatal(code)
	}
	text := out.String()
	for _, want := range []string{id, "2026-12-17 14:32", "3", "14", "before saving edits", "20200101-000000", "damaged"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in:\n%s", want, text)
		}
	}
	if strings.Contains(text, "\x1b") {
		t.Errorf("escape code printed:\n%q", text)
	}
	if strings.Index(text, id) > strings.Index(text, "20200101-000000") {
		t.Errorf("not newest first:\n%s", text)
	}
	out.Reset()
	run(a, []string{"backups", "--json"})
	var list []map[string]any
	if err := json.Unmarshal(out.Bytes(), &list); err != nil || len(list) != 2 {
		t.Fatalf("json %v: %s", err, out)
	}
	if list[0]["id"] != id || list[0]["entries"] != float64(3) || list[0]["damaged"] != false || list[1]["damaged"] != true {
		t.Errorf("list %v", list)
	}
}

// restoreRig is an app over a temp key that already holds a saved edit.
type restoreRig struct {
	a        app
	out, err *bytes.Buffer
	s        regStore
	store    *countingStore
	src      *fakeSource
	id       string // the backup of the original value
	original []byte // the original raw bytes
	typ      uint32
	notified *atomic.Int32
}

func newRestoreRig(t *testing.T, typ uint32, stdin string, interactive bool) *restoreRig {
	t.Helper()
	const original = `%USERPROFILE%\go\bin;C:\a;C:\gone;;C:\b;`
	s := tempStore(t)
	setText(t, s, typ, original)
	_, data, _ := stored(t, s, "Path")
	store := &countingStore{Store: s}
	src := &fakeSource{snap: snapshotOf(t, original, `C:\ok`)}
	a, out, errb := testApp(t, src, store, stdin, interactive)
	notified := &atomic.Int32{}
	a.saver.Notify = func() error { notified.Add(1); return nil }
	// An earlier save made the backup that is restored.
	old := mustRead(t, s)
	res, err := a.saver.Save(old, mustText(t, typ, `C:\a;C:\b`), "before saving edits")
	if err != nil {
		t.Fatal(err)
	}
	store.replaces.Store(0)
	store.reads.Store(0)
	notified.Store(0)
	return &restoreRig{a: a, out: out, err: errb, s: s, store: store, src: src, id: res.BackupID, original: data, typ: typ, notified: notified}
}

func TestRestorePutsBackTheExactValue(t *testing.T) {
	for _, typ := range []uint32{registry.EXPAND_SZ, registry.SZ} {
		for _, viaYes := range []bool{true, false} {
			r := newRestoreRig(t, typ, "y\n", !viaYes)
			args := []string{"restore", r.id}
			if viaYes {
				args = append(args, "--yes")
			}
			if code := run(r.a, args); code != cli.OK {
				t.Fatalf("type %d yes=%v: exit %d\n%s\n%s", typ, viaYes, code, r.out, r.err)
			}
			gt, gd, _ := stored(t, r.s, "Path")
			if gt != typ || !bytes.Equal(gd, r.original) {
				t.Errorf("type %d: restored %d %q, want %q", typ, gt, gd, r.original)
			}
			// A new backup holds the value that was replaced.
			list, _ := r.a.saver.Backups.List()
			if len(list) != 2 || list[0].Text != `C:\a;C:\b` || !strings.HasPrefix(list[0].Reason, "before restoring "+r.id) {
				t.Errorf("backups: %+v", list)
			}
			if r.notified.Load() != 1 || !strings.Contains(r.out.String(), "Saved.") {
				t.Errorf("notified %d, out:\n%s", r.notified.Load(), r.out)
			}
			if !viaYes && !strings.Contains(r.out.String(), "C:\\gone") {
				t.Errorf("no preview before the question:\n%s", r.out)
			}
		}
	}
}

func TestRestoreNeedsYesWithoutATerminal(t *testing.T) {
	r := newRestoreRig(t, registry.EXPAND_SZ, "y\n", false)
	if code := run(r.a, []string{"restore", r.id}); code != cli.Usage {
		t.Fatalf("exit %d", code)
	}
	if r.store.reads.Load() != 0 || r.store.replaces.Load() != 0 || r.src.loads.Load() != 0 {
		t.Errorf("reads %d replaces %d loads %d", r.store.reads.Load(), r.store.replaces.Load(), r.src.loads.Load())
	}
	if !strings.Contains(r.err.String(), "--yes") {
		t.Errorf("stderr %q", r.err)
	}
	if v := mustRead(t, r.s); v.Text != `C:\a;C:\b` {
		t.Errorf("the value changed: %q", v.Text)
	}
}

func TestRestoreNo(t *testing.T) {
	for _, answer := range []string{"n\n", "\n", "", "yes please\n"} {
		r := newRestoreRig(t, registry.EXPAND_SZ, answer, true)
		if code := run(r.a, []string{"restore", r.id}); code != cli.Cancelled {
			t.Errorf("answer %q: exit %d", answer, code)
		}
		if r.store.replaces.Load() != 0 || mustRead(t, r.s).Text != `C:\a;C:\b` {
			t.Errorf("answer %q: something was written", answer)
		}
		if list, _ := r.a.saver.Backups.List(); len(list) != 1 {
			t.Errorf("answer %q: %d backups", answer, len(list))
		}
	}
}

func TestRestoreSameValueDoesNothing(t *testing.T) {
	r := newRestoreRig(t, registry.EXPAND_SZ, "y\n", true)
	if code := run(r.a, []string{"restore", r.id, "--yes"}); code != cli.OK {
		t.Fatal(code)
	}
	r.out.Reset()
	r.store.replaces.Store(0)
	r.notified.Store(0)
	if code := run(r.a, []string{"restore", r.id, "--yes"}); code != cli.OK {
		t.Fatal(code)
	}
	if !strings.Contains(r.out.String(), "PATH already matches this backup.") {
		t.Errorf("out %q", r.out)
	}
	if r.store.replaces.Load() != 0 || r.notified.Load() != 0 {
		t.Error("something was written")
	}
	if list, _ := r.a.saver.Backups.List(); len(list) != 2 {
		t.Errorf("%d backups", len(list))
	}
}

func TestRestoreConflict(t *testing.T) {
	r := newRestoreRig(t, registry.EXPAND_SZ, "", true)
	r.a.in = &hookReader{text: "y\n", hook: func() { setText(t, r.s, registry.EXPAND_SZ, `C:\written\while\asking`) }}
	code := run(r.a, []string{"restore", r.id})
	if code != cli.Failure {
		t.Fatalf("exit %d\n%s\n%s", code, r.out, r.err)
	}
	if !strings.Contains(r.err.String(), "PATH was changed by another program. Nothing was saved.") {
		t.Errorf("stderr %q", r.err)
	}
	if v := mustRead(t, r.s); v.Text != `C:\written\while\asking` {
		t.Errorf("the other program's value was lost: %q", v.Text)
	}
	if r.notified.Load() != 0 {
		t.Error("notified")
	}
}

func TestRestoreNotifyFailureExitsZero(t *testing.T) {
	r := newRestoreRig(t, registry.EXPAND_SZ, "", true)
	r.a.saver.Notify = func() error { return errors.New("no answer") }
	if code := run(r.a, []string{"restore", r.id, "--yes"}); code != cli.OK {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(r.err.String(), "Saved, but Windows did not confirm the update") {
		t.Errorf("stderr %q", r.err)
	}
	if _, d, _ := stored(t, r.s, "Path"); !bytes.Equal(d, r.original) {
		t.Error("not restored")
	}
}

func TestRestoreUnknownDamagedAndBadIDs(t *testing.T) {
	r := newRestoreRig(t, registry.EXPAND_SZ, "y\n", true)
	os.WriteFile(filepath.Join(r.a.saver.Backups.Dir, "20200101-000000.json"), []byte("{"), 0o644)
	for _, id := range []string{"20991231-235959", "20200101-000000", `..\x`, "nonsense"} {
		r.err.Reset()
		if code := run(r.a, []string{"restore", id, "--yes"}); code != cli.Failure {
			t.Errorf("%q: exit %d", id, code)
		}
		if !strings.Contains(r.err.String(), "pathmedic backups") {
			t.Errorf("%q: stderr %q", id, r.err)
		}
	}
	if r.store.replaces.Load() != 0 {
		t.Error("something was written")
	}
}

func TestRestoreRefusesAValueWithAProblem(t *testing.T) {
	r := newRestoreRig(t, registry.EXPAND_SZ, "", true)
	setRaw(t, r.s, registry.BINARY, []byte{1, 2, 3})
	if code := run(r.a, []string{"restore", r.id, "--yes"}); code != cli.Failure {
		t.Fatalf("exit %d", code)
	}
	if typ, d, _ := stored(t, r.s, "Path"); typ != registry.BINARY || !bytes.Equal(d, []byte{1, 2, 3}) {
		t.Error("the value was changed")
	}
	if !strings.Contains(r.err.String(), "not text") {
		t.Errorf("stderr %q", r.err)
	}
}

func TestRestoreCreatesAMissingValue(t *testing.T) {
	r := newRestoreRig(t, registry.EXPAND_SZ, "", true)
	outside(t, r.s, func(k registry.Key) { k.DeleteValue("Path") })
	if code := run(r.a, []string{"restore", r.id, "--yes"}); code != cli.OK {
		t.Fatalf("exit %d\n%s", code, r.err)
	}
	if _, d, ok := stored(t, r.s, "Path"); !ok || !bytes.Equal(d, r.original) {
		t.Error("the value was not created")
	}
	if list, _ := r.a.saver.Backups.List(); len(list) != 1 {
		t.Errorf("a backup of nothing was made: %d", len(list))
	}
}

func TestPreviewShowsEveryChange(t *testing.T) {
	const gone = "C:\\Users\\dn\\gone\x1b[31m"
	before := Split(`C:\a;;C:\ffmpeg-8.1.2\bin;C:\d;C:\e;C:\f;`)
	after := before.Remove(1).Replace(1, `C:\ffmpeg-9.1\bin`).Move(4, -1).Move(3, -1) // f moves up
	after.Items = append(after.Items, Item{Raw: `C:\added`})
	after.tail = ""
	bv := mustText(t, registry.EXPAND_SZ, before.Text())
	av := mustText(t, registry.EXPAND_SZ, after.Text())
	lines := previewLines(bv, av, Diff(before, after))
	want := []string{
		`- line 2   (blank entry)`,
		`~ line 3   C:\ffmpeg-8.1.2\bin`,
		`     now   C:\ffmpeg-9.1\bin`,
		`> line 6   moves to line 3: C:\f`,
		`+ line 6   C:\added`,
		`~ end      the ; at the end is removed`,
	}
	for _, l := range want {
		found := false
		for _, got := range lines {
			if got == l {
				found = true
			}
		}
		if !found {
			t.Errorf("missing line %q in:\n%s", l, strings.Join(lines, "\n"))
		}
	}
	last := lines[len(lines)-1]
	if !strings.Contains(last, "characters, type REG_EXPAND_SZ (unchanged)") || !strings.Contains(last, "->") {
		t.Errorf("last line %q", last)
	}
	// Escape codes and long numbers.
	l2 := Split(`C:\a;` + gone)
	lines = previewLines(bv, bv, Diff(Split(`C:\a;x`), l2))
	for _, l := range lines {
		if strings.ContainsRune(l, 0x1b) {
			t.Errorf("escape code in %q", l)
		}
	}
	// Type change, and a value that did not exist.
	sv := mustText(t, registry.SZ, `C:\a`)
	lines = previewLines(mustText(t, registry.EXPAND_SZ, `C:\a`), sv, nil)
	if got := lines[len(lines)-1]; !strings.Contains(got, "type REG_EXPAND_SZ -> REG_SZ") {
		t.Errorf("type change line %q", got)
	}
	lines = previewLines(Value{}, sv, Diff(List{}, Split(`C:\a`)))
	if got := lines[len(lines)-1]; !strings.Contains(got, "no value") || !strings.Contains(got, "REG_SZ") {
		t.Errorf("new value line %q", got)
	}
	// Thousands separators.
	long := mustText(t, registry.EXPAND_SZ, strings.Repeat("x", 1118))
	lines = previewLines(long, mustText(t, registry.EXPAND_SZ, strings.Repeat("x", 980)), nil)
	if got := lines[len(lines)-1]; got != "1,118 -> 980 characters, type REG_EXPAND_SZ (unchanged)" {
		t.Errorf("summary %q", got)
	}
}

func TestUsageErrors(t *testing.T) {
	for _, args := range [][]string{
		{"restore"}, {"--yes"}, {"backups", "--yes"}, {"restore", "x", "--json"}, {"backups", "extra"},
		{"restore", "a", "b"}, {"frobnicate"}, {"--nonsense"}, {"--json", "extra"},
	} {
		a, _, errb := testApp(t, &fakeSource{}, nil, "", true)
		if code := run(a, args); code != cli.Usage {
			t.Errorf("%v: exit %d", args, code)
		}
		if !strings.Contains(errb.String(), "--help") {
			t.Errorf("%v: stderr %q", args, errb)
		}
	}
}

func TestVersionAndHelp(t *testing.T) {
	a, out, _ := testApp(t, &fakeSource{}, nil, "", true)
	if code := run(a, []string{"--version"}); code != cli.OK || !strings.HasPrefix(out.String(), "pathmedic ") {
		t.Errorf("version: %d %q", code, out)
	}
	out.Reset()
	if code := run(a, []string{"--help"}); code != cli.OK || !strings.Contains(out.String(), "pathmedic restore") || !strings.Contains(out.String(), "Exit codes") {
		t.Errorf("help: %d %q", code, out)
	}
}

func TestNoTerminalNoScreen(t *testing.T) {
	a, _, errb := testApp(t, &fakeSource{}, nil, "", false)
	if code := run(a, nil); code != cli.Usage || !strings.Contains(errb.String(), "--json") {
		t.Errorf("exit %d stderr %q", code, errb)
	}
}

// TestOnlyMainNamesTheRealKey keeps the real key out of every file but main.go,
// and the calls that reach it out of every test.
func TestOnlyMainNamesTheRealKey(t *testing.T) {
	realName := "envir" + "onment" // built in two pieces, so this file does not find itself
	files, _ := filepath.Glob("*.go")
	if len(files) < 8 {
		t.Fatalf("only %d files found", len(files))
	}
	fset := token.NewFileSet()
	for _, name := range files {
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		isTest := strings.HasSuffix(name, "_test.go")
		for _, decl := range f.Decls {
			fn := "" // the function the code is in; "" outside any
			if d, ok := decl.(*ast.FuncDecl); ok {
				fn = d.Name.Name
			}
			ast.Inspect(decl, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.BasicLit:
					if x.Kind != token.STRING {
						return true
					}
					s, _ := strconv.Unquote(x.Value)
					if l := strings.ToLower(s); (l == realName || strings.HasSuffix(l, `\`+realName)) && name != "main.go" {
						t.Errorf("%s names the real key: %s", name, x.Value)
					}
				case *ast.Ident:
					if !isTest {
						return true
					}
					switch x.Name {
					case "broadcastChange", "FOLDERID_LocalAppData":
						t.Errorf("%s uses %s in %q", name, x.Name, fn)
					case "LOCAL_MACHINE":
						if fn != "TestWriteAllowed" {
							t.Errorf("%s uses LOCAL_MACHINE in %q", name, fn)
						}
					}
				}
				return true
			})
		}
	}
	// main.go must really name it, or this test checks nothing.
	src, _ := os.ReadFile("main.go")
	if !regexp.MustCompile(`(?i)"` + realName + `"`).Match(src) {
		t.Error("main.go does not name the real key; update this test")
	}
}

// failingStore refuses to write and says the write could not be read back.
type failingStore struct {
	Store
	err error
}

func (f failingStore) Replace(old, next Value) error { return f.err }

func TestRestoreReadBackFailureExitsOneAndTellsWindows(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{ErrReadFailed, "PATH was written but could not be read back to check it. Check it with pathmedic."},
		{ErrReadBack, "PATH does not match what was written."},
	} {
		r := newRestoreRig(t, registry.EXPAND_SZ, "", true)
		r.a.saver.Store = failingStore{Store: r.store, err: tc.err}
		if code := run(r.a, []string{"restore", r.id, "--yes"}); code != cli.Failure {
			t.Errorf("%v: exit %d", tc.err, code)
		}
		if e := r.err.String(); !strings.Contains(e, tc.want) || !strings.Contains(e, "pathmedic restore ") {
			t.Errorf("%v: stderr %q", tc.err, e)
		}
		if r.notified.Load() != 1 {
			t.Errorf("%v: Windows was told %d times, want once", tc.err, r.notified.Load())
		}
	}
}
