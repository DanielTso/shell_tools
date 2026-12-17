package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/windows/registry"
)

// fakeDisk is a Disk over a list of folders. Errors are the real Windows error
// numbers, so that the checks are tested on what Windows returns.
type fakeDisk struct {
	dirs    map[string]string // lower-case path -> path as written
	files   map[string]bool
	errs    map[string]error
	drives  map[string]bool // `C:\` -> connected; others are not
	calls   atomic.Int32
	blockOn string        // "dir" or "connected" blocks until release is closed
	release chan struct{} // never closed by the disk
}

func lower(p string) string { return strings.ToLower(strings.TrimRight(p, `\`)) }

// newDisk makes a disk with these folders (and their parents) and files.
func newDisk(folders ...string) *fakeDisk {
	d := &fakeDisk{dirs: map[string]string{}, files: map[string]bool{}, errs: map[string]error{},
		drives: map[string]bool{`C:\`: true}, release: make(chan struct{})}
	for _, f := range folders {
		d.addDir(f)
	}
	return d
}

func (d *fakeDisk) addDir(p string) {
	p = strings.TrimRight(p, `\`)
	for p != "" {
		d.dirs[lower(p)] = p
		i := strings.LastIndexByte(p, '\\')
		if i < 0 {
			break
		}
		p = p[:i]
	}
}

func (d *fakeDisk) Dir(p string) error {
	d.calls.Add(1)
	if d.blockOn == "dir" {
		<-d.release
	}
	if err, ok := d.errs[lower(p)]; ok {
		return &os.PathError{Op: "CreateFile", Path: p, Err: err}
	}
	if _, ok := d.dirs[lower(p)]; ok {
		return nil
	}
	if d.files[lower(p)] {
		return ErrNotFolder
	}
	return &os.PathError{Op: "CreateFile", Path: p, Err: syscall.Errno(3)}
}

func (d *fakeDisk) Names(p string) ([]string, error) {
	d.calls.Add(1)
	if _, ok := d.dirs[lower(p)]; !ok {
		return nil, &os.PathError{Op: "open", Path: p, Err: syscall.Errno(3)}
	}
	var out []string
	for l, orig := range d.dirs {
		if i := strings.LastIndexByte(l, '\\'); i >= 0 && l[:i] == lower(p) {
			out = append(out, orig[i+1:])
		}
	}
	return out, nil
}

func (d *fakeDisk) Connected(root string) bool {
	d.calls.Add(1)
	if d.blockOn == "connected" {
		<-d.release
	}
	return d.drives[strings.ToUpper(root)]
}

func checkOf(d Disk, raw string, expand bool) Check {
	return CheckEntry(d, testEnv(), CheckKey{raw, expand})
}

func TestCheckEntry(t *testing.T) {
	d := newDisk(`C:\Users\dn\bin`, `C:\Program Files\App`, `C:\Program Files\Spaced`)
	d.files[`c:\users\dn\afile`] = true
	d.errs[`c:\locked`] = syscall.Errno(5)
	d.errs[`\\gone\share`] = syscall.Errno(53)
	d.errs[`\\gone\other`] = syscall.Errno(67)
	d.errs[`c:\bad<name`] = syscall.Errno(123)
	d.errs[`c:\nopath\x`] = syscall.Errno(2)
	d.errs[`c:\weird`] = syscall.Errno(1117)

	tests := []struct {
		name   string
		raw    string
		expand bool
		status Status
		note   string // must be contained in the note
	}{
		{"a folder", `C:\Users\dn\bin`, true, StatusOK, ""},
		{"a folder through a variable", `%USERPROFILE%\bin`, true, StatusOK, ""},
		{"a variable that is not set", `%NOPE%\bin`, true, StatusMissing, `%NOPE% is not set`},
		{"percent in plain text", `%USERPROFILE%\bin`, false, StatusMissing, `stored as plain text, so %NAME% is not replaced`},
		{"stands for several folders", `%PATHLIKE%`, true, StatusUnavailable, `stands for several folders`},
		{"relative", `bin`, true, StatusUnavailable, `depends on the current folder`},
		{"drive only", `C:`, true, StatusUnavailable, `depends on the current folder`},
		{"rooted without drive", `\x`, true, StatusUnavailable, `depends on the current folder`},
		{"drive not connected", `Z:\tools`, true, StatusUnavailable, `drive Z: is not connected`},
		{"a file", `C:\Users\dn\afile`, true, StatusMissing, `this is a file, not a folder`},
		{"error 3", `C:\Users\dn\nothere`, true, StatusMissing, ``},
		{"error 2", `C:\nopath\x`, true, StatusMissing, ``},
		{"error 123", `C:\bad<name`, true, StatusMissing, ``},
		{"access denied", `C:\locked`, true, StatusUnavailable, `(needs admin)`},
		{"network path not found is not missing", `\\gone\share`, true, StatusUnavailable, `network path was not found`},
		{"network name not found is not missing", `\\gone\other`, true, StatusUnavailable, ``},
		{"any other error", `C:\weird`, true, StatusUnavailable, ``},
		{"quotes", `"C:\Users\dn\bin"`, true, StatusOK, `quotes: does not work in PowerShell`},
		{"space before", ` C:\Users\dn\bin`, true, StatusOK, `space before or after: some programs skip it`},
		{"space after", `C:\Users\dn\bin `, true, StatusOK, `space before or after: some programs skip it`},
		{"quotes on a missing folder", `"C:\nothere"`, true, StatusMissing, `quotes: does not work in PowerShell`},
		{"trailing backslash", `C:\Users\dn\bin\`, true, StatusOK, ``},
		{"blank", `   `, true, StatusEmpty, ``},
	}
	env := testEnv()
	env["PATHLIKE"] = `C:\a;C:\b`
	for _, tc := range tests {
		got := CheckEntry(d, env, CheckKey{tc.raw, tc.expand})
		if got.Status != tc.status {
			t.Errorf("%s: status %q (note %q), want %q", tc.name, got.Status, got.Note, tc.status)
		}
		if !strings.Contains(got.Note, tc.note) {
			t.Errorf("%s: note %q does not contain %q", tc.name, got.Note, tc.note)
		}
		if tc.note == "" && tc.status == StatusOK && !strings.ContainsAny(tc.raw, `" `) && got.Note != "" {
			t.Errorf("%s: unexpected note %q", tc.name, got.Note)
		}
	}
	if got := checkOf(d, `%USERPROFILE%\bin`, true); got.Folder != `C:\Users\dn\bin` {
		t.Errorf("Folder = %q", got.Folder)
	}
	if got := checkOf(d, `"C:\x"`, true); got.Folder != `C:\x` {
		t.Errorf("Folder = %q", got.Folder)
	}
}

func TestCheckEntryNeverCallsConnectedForAServer(t *testing.T) {
	d := newDisk()
	d.errs[`\\srv\share`] = syscall.Errno(53)
	checkOf(d, `\\srv\share`, true)
	checkOf(d, `bin`, true)
	checkOf(d, `%NOPE%`, true)
	if n := d.calls.Load(); n != 1 { // one Dir call, no Connected, no more
		t.Errorf("%d disk calls", n)
	}
}

func TestGoBinIsKeptBeforeItExists(t *testing.T) {
	d := newDisk(`C:\Users\dn`)
	got := checkOf(d, `%USERPROFILE%\go\bin`, true)
	if got.Status != StatusKept || got.Status.Issue() || got.Note == "" {
		t.Errorf("before it exists: %+v", got)
	}
	// The same folder spelled differently is also kept.
	if got := checkOf(d, `c:\users\dn\go\bin\`, true); got.Status != StatusKept {
		t.Errorf("other spelling: %+v", got)
	}
	d.addDir(`C:\Users\dn\go\bin`)
	if got := checkOf(d, `%USERPROFILE%\go\bin`, true); got.Status != StatusOK {
		t.Errorf("when it exists: %+v", got)
	}
	// The other two on the list.
	d = newDisk(`C:\Users\dn`)
	for _, raw := range []string{`%APPDATA%\npm`, `%USERPROFILE%\.dotnet\tools`} {
		env := testEnv()
		env["APPDATA"] = `C:\Users\dn\AppData\Roaming`
		if got := CheckEntry(d, env, CheckKey{raw, true}); got.Status != StatusKept {
			t.Errorf("%s: %+v", raw, got)
		}
	}
	// Plain text does not expand, so it is missing, not kept.
	if got := checkOf(d, `%USERPROFILE%\go\bin`, false); got.Status != StatusMissing {
		t.Errorf("plain text: %+v", got)
	}
}

func TestSplitVersion(t *testing.T) {
	tests := []struct {
		name    string
		shape   string
		version []string
	}{
		{`PyCharm 2025.2.4`, `pycharm #`, []string{"2025", "2", "4"}},
		{`ffmpeg-8.1.2-full_build`, `ffmpeg-#-full_build`, []string{"8", "1", "2"}},
		{`rclone-v1.76.1-windows-amd64`, `rclone-v#-windows-amd64`, []string{"1", "76", "1"}},
		{`Python314`, `python#`, []string{"314"}},
		{`jdk1.8.0_402`, `jdk#`, []string{"1", "8", "0", "402"}},
		{`Gyan.FFmpeg_Microsoft.Winget.Source_8wekyb3d8bbwe`, `gyan.ffmpeg_microsoft.winget.source_8wekyb3d8bbwe`, nil},
		{`app-1a2b3c`, `app-1a2b3c`, nil},
		{`tool-x86_64-1.2`, `tool-x86_64-#`, []string{"1", "2"}},
		{`tool-x64`, `tool-x64`, nil},
		{`Tool-X86`, `tool-x86`, nil},
		{`win32tools-2`, `win32tools-#`, []string{"2"}},
		{`plain`, `plain`, nil},
		{`v2.`, `v#.`, []string{"2"}},
		{`1.2a`, `1.2a`, nil},
	}
	for _, tc := range tests {
		shape, ver := splitVersion(tc.name)
		if shape != tc.shape || !reflect.DeepEqual(ver, tc.version) {
			t.Errorf("splitVersion(%q) = %q %v, want %q %v", tc.name, shape, ver, tc.shape, tc.version)
		}
	}
}

func TestSuggest(t *testing.T) {
	env := testEnv()
	env["LOCALAPPDATA"] = `C:\L`
	tests := []struct {
		name    string
		folders []string
		raw     string
		want    string
	}{
		{"2025.10 beats 2025.9",
			[]string{`C:\Apps\Tool 2025.9\bin`, `C:\Apps\Tool 2025.10\bin`},
			`C:\Apps\Tool 2025.1\bin`, `C:\Apps\Tool 2025.10\bin`},
		{"a newer folder without bin is skipped",
			[]string{`C:\Apps\Tool 3.0`, `C:\Apps\Tool 2.0\bin`},
			`C:\Apps\Tool 1.0\bin`, `C:\Apps\Tool 2.0\bin`},
		{"a leftover old folder without bin still finds the new one",
			[]string{`C:\JetBrains\PyCharm 2025.2.4\plugins`, `C:\JetBrains\PyCharm 2025.3\bin`},
			`C:\JetBrains\PyCharm 2025.2.4\bin`, `C:\JetBrains\PyCharm 2025.3\bin`},
		{"two versioned parts, the second changes",
			[]string{`C:\T\suite-1.0\mod-3.0\bin`, `C:\T\suite-1.0\mod-2.0`},
			`C:\T\suite-1.0\mod-2.0\bin`, `C:\T\suite-1.0\mod-3.0\bin`},
		{"two versioned parts, the first changes",
			[]string{`C:\T\suite-2.0\mod-2.0\bin`, `C:\T\suite-1.0`},
			`C:\T\suite-1.0\mod-2.0\bin`, `C:\T\suite-2.0\mod-2.0\bin`},
		{"x64 never suggests x86",
			[]string{`C:\a\tool-x86-2.0\bin`},
			`C:\a\tool-x64-1.0\bin`, ``},
		{"x64 suggests x64",
			[]string{`C:\a\tool-x86-2.0\bin`, `C:\a\tool-x64-2.0\bin`},
			`C:\a\tool-x64-1.0\bin`, `C:\a\tool-x64-2.0\bin`},
		{"a folder named with a semicolon is skipped",
			[]string{`C:\a\x;1.0\bin`, `C:\a\x;0.5`},
			`C:\a\x;0.9\bin`, ``},
		{"a folder named with a percent is skipped",
			[]string{`C:\a\x%1.0\bin`},
			`C:\a\x%0.9\bin`, ``},
		{"quotes, variable, spaces and trailing backslash are kept",
			[]string{`C:\L\App 2.0\bin`, `C:\L\App 1.5`},
			`  "%LOCALAPPDATA%\App 1.0\bin\" `, `  "%LOCALAPPDATA%\App 2.0\bin\" `},
		{"no version gives none",
			[]string{`C:\a\tool\bin`, `C:\a\other\bin`},
			`C:\a\old\bin`, ``},
		{"a version only in a fixed part gives none",
			[]string{`C:\L2.0\x`},
			`%LOCALAPPDATA%\x`, ``},
		{"the case of the folder name is that of the disk",
			[]string{`C:\a\App 2.0\bin`},
			`C:\a\app 1.0\bin`, `C:\a\App 2.0\bin`},
		{"not a full path",
			[]string{`C:\a\App 2.0\bin`},
			`App 1.0\bin`, ``},
		{"nothing beside it",
			[]string{`C:\a`},
			`C:\a\App 1.0\bin`, ``},
		{"the parent is gone too",
			[]string{`C:\a`},
			`C:\a\b\App 1.0\bin`, ``},
	}
	for _, tc := range tests {
		d := newDisk(tc.folders...)
		if got := Suggest(d, env, CheckKey{tc.raw, true}); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestSuggestWorksOnlyForMissing(t *testing.T) {
	d := newDisk(`C:\Apps\Tool 2.0\bin`, `C:\Apps\Tool 1.0\bin`)
	if got := checkOf(d, `C:\Apps\Tool 1.0\bin`, true); got.Status != StatusOK || got.Suggestion != "" {
		t.Errorf("ok entry: %+v", got)
	}
	d = newDisk(`C:\Apps\Tool 2.0\bin`)
	if got := checkOf(d, `C:\Apps\Tool 1.0\bin`, true); got.Status != StatusMissing || got.Suggestion != `C:\Apps\Tool 2.0\bin` {
		t.Errorf("missing entry: %+v", got)
	}
	d.errs[`c:\apps\tool 1.0\bin`] = syscall.Errno(5)
	if got := checkOf(d, `C:\Apps\Tool 1.0\bin`, true); got.Suggestion != "" {
		t.Errorf("unavailable entry got a suggestion: %+v", got)
	}
}

func TestSuggestionIsAFolderThatExists(t *testing.T) {
	root := t.TempDir()
	for _, p := range []string{`app-1\bin`, `app-2\bin`, `app-3\lib`, `lib-9\x`} {
		if err := os.MkdirAll(filepath.Join(root, p), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "app-4"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	entry := filepath.Join(root, `app-0`, `bin`)
	got := Suggest(winDisk{}, testEnv(), CheckKey{entry, true})
	if got != filepath.Join(root, `app-2`, `bin`) {
		t.Fatalf("suggested %q", got)
	}
	if fi, err := os.Stat(got); err != nil || !fi.IsDir() {
		t.Errorf("the suggestion is not a folder: %v", err)
	}
	// And the real disk agrees with the fake about statuses.
	if c := CheckEntry(winDisk{}, testEnv(), CheckKey{entry, true}); c.Status != StatusMissing || c.Suggestion != got {
		t.Errorf("check: %+v", c)
	}
	if c := CheckEntry(winDisk{}, testEnv(), CheckKey{filepath.Join(root, "app-4"), true}); c.Status != StatusMissing || !strings.Contains(c.Note, "file") {
		t.Errorf("file: %+v", c)
	}
	if c := CheckEntry(winDisk{}, testEnv(), CheckKey{filepath.Join(root, "app-1", "bin"), true}); c.Status != StatusOK {
		t.Errorf("folder: %+v", c)
	}
}

func TestSlowDiskTimesOut(t *testing.T) {
	for _, tc := range []struct{ block, raw string }{{"dir", `C:\slow`}, {"connected", `Z:\slow`}} {
		d := newDisk()
		d.blockOn = tc.block
		t.Cleanup(func() { close(d.release) })
		c := NewChecker(d, 20*time.Millisecond)
		k := CheckKey{tc.raw, true}

		start := time.Now()
		got := c.Check(testEnv(), k)
		if got.Status != StatusUnavailable || !strings.Contains(got.Note, "did not answer") {
			t.Errorf("%s: %+v", tc.block, got)
		}
		if time.Since(start) > 2*time.Second {
			t.Errorf("%s: took %v", tc.block, time.Since(start))
		}
		calls := d.calls.Load()
		start = time.Now()
		again := c.Check(testEnv(), k)
		if again.Status != StatusUnavailable {
			t.Errorf("%s: second check %+v", tc.block, again)
		}
		if time.Since(start) > 10*time.Millisecond {
			t.Errorf("%s: the second check waited %v", tc.block, time.Since(start))
		}
		if d.calls.Load() != calls {
			t.Errorf("%s: the second check called the disk again", tc.block)
		}
	}
}

func TestCheckerAnswersAgainAfterAStuckCheckEnds(t *testing.T) {
	d := newDisk(`C:\ok`)
	d.blockOn = "dir"
	c := NewChecker(d, 20*time.Millisecond)
	k := CheckKey{`C:\ok`, true}
	if got := c.Check(testEnv(), k); got.Status != StatusUnavailable {
		t.Fatalf("%+v", got)
	}
	close(d.release)
	deadline := time.Now().Add(2 * time.Second)
	for {
		if got := c.Check(testEnv(), k); got.Status == StatusOK {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the checker never recovered")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestCheckerReturnsFastAnswersAtOnce(t *testing.T) {
	d := newDisk(`C:\ok`)
	c := NewChecker(d, time.Minute)
	for i := 0; i < 3; i++ { // the same key again and again must not look stuck
		if got := c.Check(testEnv(), CheckKey{`C:\ok`, true}); got.Status != StatusOK {
			t.Fatalf("round %d: %+v", i, got)
		}
	}
}

func TestCheckAllRunsInParallel(t *testing.T) {
	d := newDisk()
	d.blockOn = "dir"
	t.Cleanup(func() { close(d.release) })
	var parts []string
	for i := 0; i < 20; i++ {
		parts = append(parts, `C:\slow`+string(rune('a'+i)))
	}
	text := strings.Join(parts, ";")
	u, _ := TextValue(registry.EXPAND_SZ, text)
	m, _ := TextValue(registry.EXPAND_SZ, `C:\machine`)
	c := NewChecker(d, 100*time.Millisecond)
	start := time.Now()
	checks := c.CheckAll(Snapshot{User: u, Machine: m, Env: testEnv()})
	if el := time.Since(start); el > time.Second {
		t.Errorf("took %v for 21 entries with a 100 ms timeout", el)
	}
	if len(checks) != 21 {
		t.Errorf("%d results", len(checks))
	}
	for k, v := range checks {
		if v.Status != StatusUnavailable {
			t.Errorf("%v: %+v", k, v)
		}
	}
}

func TestCheckAllSkipsBlankEntriesAndKeysOnType(t *testing.T) {
	d := newDisk(`C:\a`)
	u, _ := TextValue(registry.SZ, `C:\a;;  ;C:\a`) // REG_SZ
	m, _ := TextValue(registry.EXPAND_SZ, `C:\a`)
	checks := NewChecker(d, time.Second).CheckAll(Snapshot{User: u, Machine: m, Env: testEnv()})
	if _, ok := checks[CheckKey{`C:\a`, false}]; !ok {
		t.Errorf("no key for the plain-text user entry: %v", checks)
	}
	if _, ok := checks[CheckKey{`C:\a`, true}]; !ok {
		t.Errorf("no key for the machine entry: %v", checks)
	}
	if len(checks) != 2 {
		t.Errorf("%d results: %v", len(checks), checks)
	}
}
