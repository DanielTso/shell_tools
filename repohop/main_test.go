package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DanielTso/shell_tools/internal/cli"
)

func jsonFixture() *fakeSource {
	commit := time.Date(2026, 12, 1, 10, 30, 0, 0, time.UTC)
	fetch := time.Date(2026, 12, 16, 8, 0, 0, 0, time.UTC)
	src := newFake(repoAt(`C:\dev\alpha`), repoAt(`C:\dev\beta`), repoAt(`C:\dev\gamma`), repoAt(`C:\dev\delta`), repoAt(`C:\dev\日本 é`))
	src.states[`C:\dev\alpha`] = State{
		Branch: "main", Commit: "abc1234", Upstream: "origin/main", HasRemote: true, Ahead: 2, Behind: 1, Unpushed: 2,
		Changed: 3, Untracked: 1, Conflicts: 1, LastCommit: commit, LastFetch: fetch,
	}
	src.states[`C:\dev\beta`] = State{Branch: "main", Commit: "abc1234", LastCommit: commit.Add(-time.Hour)}                   // no remote
	src.errs[`C:\dev\gamma`] = errors.New("not a git repository (or any of the parent directories): .git")                     // broken
	src.states[`C:\dev\delta`] = State{Branch: "main"}                                                                         // no commits
	src.states[`C:\dev\日本 é`] = State{Commit: "abc1234", HasRemote: true, Unpushed: 1, LastCommit: commit.Add(-2 * time.Hour)} // detached
	return src
}

func TestJSONOutput(t *testing.T) {
	a, out, errb := testApp(t, jsonFixture(), false)
	if code := run(a, []string{"--json"}); code != cli.OK {
		t.Fatalf("exit %d, stderr %q", code, errb)
	}
	raw := out.Bytes()
	for _, b := range raw {
		if b >= 0x80 {
			t.Fatalf("output is not ASCII:\n%s", raw)
		}
	}
	var rows []map[string]any
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatalf("not json: %v\n%s", err, raw)
	}
	if len(rows) != 5 {
		t.Fatalf("%d rows:\n%s", len(rows), raw)
	}
	// field order is the screen's
	order := []string{"name", "path", "branch", "detached", "upstream", "sync", "ahead", "behind", "unpushed",
		"changed", "untracked", "conflicts", "lastCommit", "lastFetch", "needsAttention", "error",
		"notChecked", "reason", "newFilesCounted", "note"}
	first := string(raw[:bytes.Index(raw[1:], []byte("}"))+1])
	last := -1
	for _, k := range order {
		i := strings.Index(first, `"`+k+`":`)
		if i < 0 || i < last {
			t.Fatalf("field %q is missing or out of order in:\n%s", k, first)
		}
		last = i
	}
	by := map[string]map[string]any{}
	for _, r := range rows {
		by[r["name"].(string)] = r
	}
	a1 := by["alpha"]
	for k, want := range map[string]any{
		"branch": "main", "detached": false, "upstream": "origin/main", "sync": "diverged",
		"ahead": 2.0, "behind": 1.0, "unpushed": 2.0, "changed": 3.0, "untracked": 1.0, "conflicts": 1.0,
		"lastCommit": "2026-12-01T10:30:00Z", "lastFetch": "2026-12-16T08:00:00Z", "needsAttention": true, "error": "",
		"path": `C:\dev\alpha`, "notChecked": false, "reason": "", "newFilesCounted": true, "note": "",
	} {
		if a1[k] != want {
			t.Errorf("alpha.%s = %v (%T) want %v", k, a1[k], a1[k], want)
		}
	}
	b := by["beta"] // no remote: unpushed is null; no upstream: ahead and behind are null
	for _, k := range []string{"ahead", "behind", "unpushed", "lastFetch"} {
		if v, ok := b[k]; !ok || v != nil {
			t.Errorf("beta.%s = %v, want null", k, v)
		}
	}
	if b["sync"] != "noRemote" || b["needsAttention"] != false || b["changed"] != 0.0 {
		t.Errorf("beta: %v", b)
	}
	g := by["gamma"] // an error: everything null, the message in error
	for _, k := range []string{"ahead", "behind", "unpushed", "changed", "untracked", "conflicts", "lastCommit", "lastFetch"} {
		if v, ok := g[k]; !ok || v != nil {
			t.Errorf("gamma.%s = %v, want null", k, v)
		}
	}
	if g["sync"] != "unknown" || g["needsAttention"] != true || !strings.Contains(g["error"].(string), "not a git repository") {
		t.Errorf("gamma: %v", g)
	}
	d := by["delta"]
	if d["sync"] != "noCommits" || d["lastCommit"] != nil || d["detached"] != false || d["branch"] != "main" {
		t.Errorf("delta: %v", d)
	}
	u := by["日本 é"]
	if u == nil {
		t.Fatalf("the unicode name was damaged: %v", by)
	}
	if u["detached"] != true || u["branch"] != "" || u["sync"] != "detached" || u["unpushed"] != 1.0 || u["ahead"] != nil {
		t.Errorf("detached: %v", u)
	}
	// same order as the screen: attention first
	if rows[0]["name"] != "alpha" {
		t.Errorf("first row %v", rows[0]["name"])
	}
}

func TestJSONNoReposIsEmptyArray(t *testing.T) {
	a, out, _ := testApp(t, newFake(), false)
	if code := run(a, []string{"--json"}); code != cli.OK || strings.TrimSpace(out.String()) != "[]" {
		t.Fatalf("exit %d out %q", code, out)
	}
}

func TestJSONExitCodes(t *testing.T) {
	// A repo with an error of its own is still exit 0.
	a, _, _ := testApp(t, jsonFixture(), false)
	if code := run(a, []string{"--json"}); code != cli.OK {
		t.Errorf("repo error: exit %d", code)
	}

	// One root cannot be read, the other can: exit 0, and the problem is on stderr with the config path.
	src := jsonFixture()
	src.findErrs = []error{rootMissingError{`C:\gone`}, errors.New(`cannot read C:\dev\locked: access denied`)}
	a, out, errb := testApp(t, src, false)
	configAt(t, a, `{"roots": ["C:\\dev", "C:\\gone"]}`)
	if code := run(a, []string{"--json"}); code != cli.OK || !strings.HasPrefix(strings.TrimSpace(out.String()), "[") {
		t.Fatalf("one root fine: exit %d", code)
	}
	if e := errb.String(); !strings.Contains(e, `C:\gone does not exist. Change "roots" in `+a.configPath) || !strings.Contains(e, "access denied") {
		t.Errorf("stderr %q", e)
	}

	// No root can be read: exit 1 and nothing on stdout.
	src = newFake()
	src.findErrs = []error{rootMissingError{`C:\dev`}}
	a, out, errb = testApp(t, src, false)
	if code := run(a, []string{"--json"}); code != cli.Failure || out.Len() != 0 || !strings.Contains(errb.String(), "does not exist") {
		t.Errorf("no root: exit %d stdout %q stderr %q", code, out, errb)
	}

	// A broken config is exit 1, names the file, and the file is untouched.
	a, out, errb = testApp(t, newFake(), false)
	path := configAt(t, a, `{"roots": []}`)
	if code := run(a, []string{"--json"}); code != cli.Failure || out.Len() != 0 || !strings.Contains(errb.String(), path) {
		t.Errorf("bad config: exit %d stderr %q", code, errb)
	}
	if data, _ := os.ReadFile(path); string(data) != `{"roots": []}` {
		t.Errorf("config rewritten: %q", data)
	}

	// git missing is exit 1 with the message.
	a, out, errb = testApp(t, newFake(), false)
	a.newSource = func(Config) (Source, error) { return nil, errors.New("git was not found on PATH") }
	if code := run(a, []string{"--json"}); code != cli.Failure || !strings.Contains(errb.String(), "git was not found") {
		t.Errorf("no git: exit %d stderr %q", code, errb)
	}
}

// configAt writes a config file for a and returns its path.
func configAt(t *testing.T, a app, text string) string {
	t.Helper()
	if err := os.MkdirAll(dirOf(a.configPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(a.configPath, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return a.configPath
}

func dirOf(p string) string { return p[:strings.LastIndexAny(p, `\/`)] }

func TestUsageErrors(t *testing.T) {
	for _, args := range [][]string{{"--nope"}, {"--json", "bake"}, {"--json", "a", "b"}, {"-x"}, {"--version=maybe"}} {
		a, out, errb := testApp(t, newFake(), false)
		if code := run(a, args); code != cli.Usage {
			t.Errorf("%v: exit %d want 2", args, code)
		}
		if out.Len() != 0 || !strings.Contains(errb.String(), "repohop --help") {
			t.Errorf("%v: stdout %q stderr %q", args, out, errb)
		}
		if _, err := os.Stat(a.configPath); err == nil {
			t.Errorf("%v: created a config file", args)
		}
	}
}

func TestVersionAndHelp(t *testing.T) {
	a, out, _ := testApp(t, newFake(), false)
	if code := run(a, []string{"--version"}); code != cli.OK || !strings.HasPrefix(out.String(), "repohop ") {
		t.Errorf("version: %d %q", code, out)
	}
	if _, err := os.Stat(a.configPath); err == nil {
		t.Error("--version created a config file")
	}
	for _, flag := range []string{"--help", "-h", "--json --help"} {
		a, out, _ = testApp(t, newFake(), false)
		if code := run(a, strings.Fields(flag)); code != cli.OK || !strings.Contains(out.String(), "repohop init pwsh") ||
			strings.Contains(out.String(), "choice-file") {
			t.Errorf("%s: %d %q", flag, code, out)
		}
		if _, err := os.Stat(a.configPath); err == nil {
			t.Errorf("%s created a config file", flag)
		}
	}
}

func TestJSONWithRealGit(t *testing.T) {
	root := tempDir(t)
	clean := newRepo(t, root+`\clean`)
	dirty := newRepo(t, root+`\dirty`)
	writeFile(t, dirty+`\new.txt`, "x")
	mkGit(t, root+`\broken`)
	a, out, errb := testApp(t, nil, false)
	a.newSource = func(cfg Config) (Source, error) { return newGitSource(cfg) }
	text, _ := json.Marshal(Config{Roots: []string{root}, MaxDepth: 2, Exclude: []string{}})
	configAt(t, a, string(text))
	if code := run(a, []string{"--json"}); code != cli.OK {
		t.Fatalf("exit %d stderr %q", code, errb)
	}
	var rows []map[string]any
	if err := json.Unmarshal(out.Bytes(), &rows); err != nil || len(rows) != 3 {
		t.Fatalf("%v\n%s", err, out)
	}
	got := map[string]map[string]any{}
	for _, r := range rows {
		got[r["name"].(string)] = r
	}
	if got["clean"]["sync"] != "noRemote" || got["clean"]["needsAttention"] != false || got["clean"]["path"] != clean {
		t.Errorf("clean: %v", got["clean"])
	}
	if got["dirty"]["untracked"] != 1.0 || got["dirty"]["needsAttention"] != true {
		t.Errorf("dirty: %v", got["dirty"])
	}
	if e, _ := got["broken"]["error"].(string); !strings.Contains(e, "not a usable git folder") || got["broken"]["needsAttention"] != true {
		t.Errorf("broken: %v", got["broken"])
	}
}

func TestNoAppdataIsRefused(t *testing.T) {
	for _, v := range []string{"", `relative\folder`} {
		t.Setenv("APPDATA", v)
		if p := defaultConfigPath(); p != "" {
			t.Errorf("APPDATA=%q gave the config path %q", v, p)
		}
	}
	t.Setenv("APPDATA", `C:\Users\x\AppData\Roaming`)
	if p := defaultConfigPath(); p != `C:\Users\x\AppData\Roaming\repohop\config.json` {
		t.Errorf("path %q", p)
	}

	// without a config path, what needs the config fails and says why; the rest still works
	for _, args := range [][]string{{"--json"}, {"bake"}} {
		a, out, errb := testApp(t, newFake(), true)
		a.configPath = ""
		if code := run(a, args); code != cli.Failure || out.Len() != 0 || !strings.Contains(errb.String(), "APPDATA") {
			t.Errorf("%v: exit %d stdout %q stderr %q", args, code, out, errb)
		}
	}
	for _, args := range [][]string{{"--version"}, {"--help"}, {"init", "pwsh"}} {
		a, out, _ := testApp(t, newFake(), false)
		a.configPath = ""
		if code := run(a, args); code != cli.OK || out.Len() == 0 {
			t.Errorf("%v: exit %d", args, code)
		}
	}
	// and nothing relative was created in the current folder
	if _, err := os.Stat(filepath.Join("repohop", "config.json")); err == nil {
		t.Error("a relative config file was created")
	}
}

func jsonRows(t *testing.T, src *fakeSource) (map[string]map[string]any, []byte) {
	t.Helper()
	a, out, errb := testApp(t, src, false)
	if code := run(a, []string{"--json"}); code != cli.OK {
		t.Fatalf("exit %d, stderr %q", code, errb)
	}
	raw := out.Bytes()
	for _, b := range raw {
		if b >= 0x80 {
			t.Fatalf("output is not ASCII:\n%s", raw)
		}
	}
	var rows []map[string]any
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatalf("not json: %v\n%s", err, raw)
	}
	by := map[string]map[string]any{}
	for _, r := range rows {
		by[r["name"].(string)] = r
	}
	return by, raw
}

func TestJSONNotChecked(t *testing.T) {
	src := newFake(repoAt(`C:\dev\locked`), repoAt(`C:\dev\broken`))
	src.errs[`C:\dev\locked`] = notCheckedError{reasonSettings, "the repo's own settings include one that repohop does not know to be harmless: caf\u00e9.key"}
	src.errs[`C:\dev\broken`] = errors.New("fatal")
	by, raw := jsonRows(t, src)
	l := by["locked"]
	for k, want := range map[string]any{
		"notChecked": true, "reason": "settings", "sync": "unknown", "newFilesCounted": false, "note": "", "needsAttention": true,
	} {
		if l[k] != want {
			t.Errorf("locked.%s = %v want %v", k, l[k], want)
		}
	}
	if !strings.Contains(l["error"].(string), "caf\u00e9.key") {
		t.Errorf("locked.error = %v", l["error"])
	}
	if !strings.Contains(string(raw), `caf\u00e9.key`) {
		t.Errorf("the accent is not escaped:\n%s", raw)
	}
	for _, k := range []string{"ahead", "behind", "unpushed", "changed", "untracked", "conflicts", "lastCommit", "lastFetch"} {
		if v, ok := l[k]; !ok || v != nil {
			t.Errorf("locked.%s = %v, want null", k, v)
		}
	}
	b := by["broken"]
	if b["notChecked"] != false || b["reason"] != "" || b["newFilesCounted"] != false || b["note"] != "" || b["error"] != "fatal" {
		t.Errorf("broken: %v", b)
	}
}

func TestJSONNewFilesNotCounted(t *testing.T) {
	src := newFake(repoAt(`C:\dev\a`))
	src.states[`C:\dev\a`] = State{Branch: "main", Commit: "abc1234", Changed: 2, NewFilesNote: "a link leads out of the repo"}
	by, _ := jsonRows(t, src)
	a := by["a"]
	if v, ok := a["untracked"]; !ok || v != nil {
		t.Errorf("untracked = %v, want null", v)
	}
	if a["changed"] != 2.0 || a["newFilesCounted"] != false || a["note"] != "a link leads out of the repo" || a["notChecked"] != false || a["reason"] != "" {
		t.Errorf("a: %v", a)
	}
}
