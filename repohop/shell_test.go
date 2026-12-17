package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DanielTso/shell_tools/internal/cli"
)

func TestPwshFunctionNames(t *testing.T) {
	for _, ok := range []string{"rh", "hop-2", "a", "Hop_x", strings.Repeat("a", 32)} {
		if _, err := pwshFunction(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{
		"", "2x", "a b", "a;b", "rh\n", "x'", "é", "If", "Prompt", "repohop", "REPOHOP", "function", "return",
		"foreach", "-x", "_x", "a$b", "a.b", "a`b", `a"b`, "a(b", strings.Repeat("a", 33), "rh ", " rh", "a\x00",
	} {
		if text, err := pwshFunction(bad); err == nil || text != "" {
			t.Errorf("%q was accepted", bad)
		}
	}
}

// wantPwsh is the function of the plan, word for word, with rh as the name.
const wantPwsh = `# Defines rh: opens repohop, then moves this shell to the repo you choose.
function rh {
    $PSNativeCommandUseErrorActionPreference = $false
    $exe = Get-Command -Name repohop -CommandType Application -TotalCount 1 -ErrorAction Ignore
    if (-not $exe) {
        $global:LASTEXITCODE = 1
        Write-Error 'repohop.exe is not on PATH. In the shell_tools folder, run: go install ./repohop'
        return
    }
    $choice = [System.IO.Path]::GetTempFileName()
    try {
        & $exe --choice-file $choice @args
        if ($LASTEXITCODE -eq 0) {
            $folder = [System.IO.File]::ReadAllText($choice)
            if ($folder) { Set-Location -LiteralPath $folder }
        }
    } finally {
        [System.IO.File]::Delete($choice)
    }
}
if (Get-Alias -Name rh -ErrorAction Ignore) {
    Write-Warning 'An alias named rh hides the function of the same name. Pick another: repohop init pwsh --name NAME'
}
`

func TestPwshFunctionText(t *testing.T) {
	got, err := pwshFunction("rh")
	if err != nil {
		t.Fatal(err)
	}
	if got != wantPwsh {
		t.Fatalf("the function differs from the plan:\n%s", got)
	}
	for i := 0; i < len(got); i++ {
		if got[i] >= 0x80 {
			t.Fatalf("byte %d is not ASCII", i)
		}
	}
	if strings.Contains(got, "\r") {
		t.Error("carriage return in the text")
	}
	hop, _ := pwshFunction("hop-2")
	if want := strings.NewReplacer("function rh {", "function hop-2 {", "Defines rh:", "Defines hop-2:", "-Name rh ", "-Name hop-2 ", "named rh hides", "named hop-2 hides").Replace(wantPwsh); hop != want {
		t.Errorf("custom name:\n%s", hop)
	}
}

func TestChoiceFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "choice")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := checkChoiceFile(path); err != nil {
		t.Fatal(err)
	}
	folder := `C:\dev\日本 é`
	if err := writeChoice(path, folder); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	if !bytes.Equal(data, []byte(folder)) || bytes.HasPrefix(data, []byte("\xef\xbb\xbf")) || bytes.HasSuffix(data, []byte("\n")) {
		t.Fatalf("bytes %q", data)
	}
	// now it has content: refused, and unchanged
	if err := checkChoiceFile(path); err == nil {
		t.Error("a file with content was accepted")
	}
	if err := writeChoice(path, `C:\other`); err == nil {
		t.Error("a file with content was overwritten")
	}
	if after, _ := os.ReadFile(path); !bytes.Equal(after, []byte(folder)) {
		t.Errorf("file changed to %q", after)
	}
	// a missing file is not created
	missing := filepath.Join(dir, "missing")
	if err := writeChoice(missing, folder); err == nil {
		t.Error("writing to a missing file worked")
	}
	if err := checkChoiceFile(missing); err == nil {
		t.Error("a missing file was accepted")
	}
	if _, err := os.Stat(missing); err == nil {
		t.Error("the missing file was created")
	}
	// a folder is not a choice file
	if err := checkChoiceFile(dir); err == nil {
		t.Error("a folder was accepted")
	}
	if err := writeChoice(dir, folder); err == nil {
		t.Error("wrote to a folder")
	}
}

// ---- rh, with a fake source and screen ----

type quickFixture struct {
	a      app
	out    *bytes.Buffer
	err    *bytes.Buffer
	file   string
	screen *struct {
		called int
		filter string
	}
}

func newQuick(t *testing.T, interactive bool, choice string) *quickFixture {
	t.Helper()
	src := newFake(
		Repo{Name: "bakery_ai_shop", Label: "bakery_ai_shop", Path: `C:\dev\bakery_ai_shop`},
		Repo{Name: "budget-planner", Label: "budget-planner", Path: `C:\dev\budget-planner`},
		Repo{Name: "web", Label: "web", Path: `C:\dev\web`},
		Repo{Name: "web-old", Label: "web-old", Path: `C:\dev\web-old`},
		Repo{Name: "app", Label: "app (x)", Path: `C:\dev\x\app`},
		Repo{Name: "app", Label: "app (y)", Path: `C:\dev\y\app`},
		Repo{Name: "tool1", Label: "tool1", Path: `C:\dev\tool1`},
		Repo{Name: "tool2", Label: "tool2", Path: `C:\dev\tool2`},
		Repo{Name: "tool3", Label: "tool3", Path: `C:\dev\tool3`},
		Repo{Name: "tool4", Label: "tool4", Path: `C:\dev\tool4`},
		Repo{Name: "tool5", Label: "tool5", Path: `C:\dev\tool5`},
		Repo{Name: "tool6", Label: "tool6", Path: `C:\dev\tool6`},
		Repo{Name: "tool7", Label: "tool7", Path: `C:\dev\tool7`},
	)
	a, out, errb := testApp(t, src, interactive)
	f := &quickFixture{a: a, out: out, err: errb, file: filepath.Join(t.TempDir(), "choice")}
	f.screen = &struct {
		called int
		filter string
	}{}
	f.a.screen = func(m model) (model, error) {
		f.screen.called++
		f.screen.filter = m.filter
		m.choice = choice
		return m, nil
	}
	if err := os.WriteFile(f.file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *quickFixture) written(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(f.file)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestQuickRules(t *testing.T) {
	cases := []struct {
		name        string
		words       string
		interactive bool
		choice      string // what the screen returns
		code        int
		written     string
		screenCalls int
		screenWords string
		stderr      string // text the message must hold
	}{
		{"one match, with a terminal", "bake", true, "", cli.OK, `C:\dev\bakery_ai_shop`, 0, "", ""},
		{"one match, without", "bake", false, "", cli.OK, `C:\dev\bakery_ai_shop`, 0, "", ""},
		{"exact beside a longer name", "web", false, "", cli.OK, `C:\dev\web`, 0, "", ""},
		{"told apart by label", "app (y)", false, "", cli.OK, `C:\dev\y\app`, 0, "", ""},
		{"several, with a terminal, chosen", "app", true, `C:\dev\x\app`, cli.OK, `C:\dev\x\app`, 1, "app", ""},
		{"several, with a terminal, left", "app", true, "", cli.Cancelled, "", 1, "app", ""},
		{"several, without", "app", false, "", cli.Usage, "", 0, "", "2 repos match"},
		{"several, more than five", "tool", false, "", cli.Usage, "", 0, "", "tool1, tool2, tool3, tool4, tool5, and 2 more"},
		{"none, with a terminal", "zzz", true, "", cli.Cancelled, "", 1, "zzz", ""},
		{"none, without", "zzz", false, "", cli.Failure, "", 0, "", `no repo matches "zzz"`},
		{"no words, with a terminal, chosen", "", true, `C:\dev\web`, cli.OK, `C:\dev\web`, 1, "", ""},
		{"no words, with a terminal, left", "", true, "", cli.Cancelled, "", 1, "", ""},
		{"no words, without", "", false, "", cli.Usage, "", 0, "", "needs a terminal"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newQuick(t, c.interactive, c.choice)
			args := []string{"--choice-file", f.file}
			if c.words != "" {
				args = append(args, c.words)
			}
			code := run(f.a, args)
			if code != c.code {
				t.Errorf("exit %d want %d, stderr %q", code, c.code, f.err)
			}
			if got := f.written(t); got != c.written {
				t.Errorf("choice file %q want %q", got, c.written)
			}
			if f.screen.called != c.screenCalls || f.screen.filter != c.screenWords {
				t.Errorf("screen called %d times with %q, want %d with %q", f.screen.called, f.screen.filter, c.screenCalls, c.screenWords)
			}
			if !strings.Contains(f.err.String(), c.stderr) {
				t.Errorf("stderr %q lacks %q", f.err, c.stderr)
			}
			if f.out.Len() != 0 {
				t.Errorf("stdout %q: with a choice file, nothing goes to stdout", f.out)
			}
		})
	}
}

func TestQuickScreenFailure(t *testing.T) {
	f := newQuick(t, true, "")
	f.a.screen = func(m model) (model, error) { return m, io.ErrClosedPipe }
	if code := run(f.a, []string{"--choice-file", f.file}); code != cli.Failure || f.written(t) != "" {
		t.Errorf("exit %d written %q", code, f.written(t))
	}
}

func TestQuickWords(t *testing.T) {
	// several words are one search
	f := newQuick(t, false, "")
	if code := run(f.a, []string{"--choice-file", f.file, "planner", "budg"}); code != cli.OK || f.written(t) != `C:\dev\budget-planner` {
		t.Errorf("exit %d written %q stderr %q", code, f.written(t), f.err)
	}
	// a folder error is still printed
	f = newQuick(t, false, "")
	f.a.newSource = func(Config) (Source, error) {
		s := newFake(repoAt(`C:\dev\one`))
		s.findErrs = []error{rootMissingError{`C:\gone`}}
		return s, nil
	}
	if code := run(f.a, []string{"--choice-file", f.file, "one"}); code != cli.OK || !strings.Contains(f.err.String(), `C:\gone does not exist. Change "roots" in `) {
		t.Errorf("exit %d stderr %q", code, f.err)
	}
}

func TestQuickWithoutChoiceFile(t *testing.T) {
	f := newQuick(t, false, "")
	if code := run(f.a, []string{"bake"}); code != cli.OK {
		t.Fatalf("exit %d", code)
	}
	if f.out.String() != `C:\dev\bakery_ai_shop`+"\n" || !strings.Contains(f.err.String(), "repohop init pwsh") {
		t.Errorf("stdout %q stderr %q", f.out, f.err)
	}
}

func TestChoiceFileIsCheckedFirst(t *testing.T) {
	for _, args := range [][]string{{"bake"}, {"--json"}, {"--version"}, {"--help"}, {}, {"--nope"}} {
		f := newQuick(t, true, `C:\dev\web`)
		os.WriteFile(f.file, []byte("precious"), 0o600)
		a := append([]string{"--choice-file", f.file}, args...)
		if code := run(f.a, a); code != cli.Usage {
			t.Errorf("%v: exit %d", args, code)
		}
		if f.written(t) != "precious" || f.screen.called != 0 || f.out.Len() != 0 {
			t.Errorf("%v: file %q screen %d stdout %q", args, f.written(t), f.screen.called, f.out)
		}
		if _, err := os.Stat(f.a.configPath); err == nil {
			t.Errorf("%v: config created", args)
		}
	}
	// a missing file, and a folder
	f := newQuick(t, true, "")
	for _, p := range []string{filepath.Join(t.TempDir(), "nope"), t.TempDir()} {
		if code := run(f.a, []string{"--choice-file", p, "bake"}); code != cli.Usage {
			t.Errorf("%s: exit %d", p, code)
		}
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(f.file), "nope")); err == nil {
		t.Error("created")
	}
}

func TestJSONHelpVersionThroughRhLeaveTheFileEmpty(t *testing.T) {
	for _, args := range [][]string{{"--json"}, {"--help"}, {"--version"}} {
		f := newQuick(t, true, `C:\dev\web`)
		if code := run(f.a, append([]string{"--choice-file", f.file}, args...)); code != cli.OK {
			t.Errorf("%v: exit %d stderr %q", args, code, f.err)
		}
		if f.written(t) != "" || f.screen.called != 0 {
			t.Errorf("%v: wrote %q, screen %d", args, f.written(t), f.screen.called)
		}
	}
}

func TestInit(t *testing.T) {
	f := newQuick(t, false, "")
	if code := run(f.a, []string{"init", "pwsh"}); code != cli.OK || f.out.String() != wantPwsh || f.err.Len() != 0 {
		t.Errorf("exit %d stdout %q stderr %q", code, f.out, f.err)
	}
	if _, err := os.Stat(f.a.configPath); err == nil {
		t.Error("init created a config file")
	}
	// with a terminal, the setup line goes to stderr and stdout holds only the function
	f = newQuick(t, true, "")
	if code := run(f.a, []string{"init", "pwsh"}); code != cli.OK || f.out.String() != wantPwsh ||
		!strings.Contains(f.err.String(), "Invoke-Expression (& repohop init pwsh | Out-String)") {
		t.Errorf("exit %d stdout %q stderr %q", code, f.out, f.err)
	}
	f = newQuick(t, true, "")
	if code := run(f.a, []string{"init", "pwsh", "--name", "hop"}); code != cli.OK ||
		!strings.Contains(f.out.String(), "function hop {") || !strings.Contains(f.err.String(), "init pwsh --name hop |") {
		t.Errorf("exit %d stdout %q stderr %q", code, f.out, f.err)
	}
	for _, args := range [][]string{
		{"init"}, {"init", "bash"}, {"init", "pwsh", "extra"}, {"init", "pwsh", "--name", "If"}, {"init", "pwsh", "--name", "a b"},
		{"init", "pwsh", "--json"}, {"--name", "x", "bake"}, {"--name", "x", "--json"},
	} {
		f = newQuick(t, true, "")
		code := run(f.a, args)
		if code != cli.Usage || f.out.Len() != 0 {
			t.Errorf("%v: exit %d stdout %q", args, code, f.out)
		}
	}
	// with a choice file, init is just a word to find
	f = newQuick(t, true, "")
	if code := run(f.a, []string{"--choice-file", f.file, "init"}); code != cli.Cancelled || f.screen.called != 1 || f.screen.filter != "init" {
		t.Errorf("exit %d screen %d %q", code, f.screen.called, f.screen.filter)
	}
}

// ---- rh in a real PowerShell ----

// rhSetup is a folder with a copy of the test binary as repohop.exe, a config
// pointing at repos made here, and nothing else of the machine's.
type rhSetup struct {
	pwsh                   string
	dir, bin, repos, start string
	tmp, out               string
	env                    []string
	pathNoBin              string
}

func newRhSetup(t *testing.T, names []string) *rhSetup {
	t.Helper()
	pwsh, err := exec.LookPath("pwsh")
	if err != nil {
		t.Skip("pwsh is not installed") // the only reason this test may skip
	}
	s := &rhSetup{pwsh: pwsh, dir: tempDir(t)}
	s.bin = filepath.Join(s.dir, "bin")
	s.repos = filepath.Join(s.dir, "repos")
	s.start = filepath.Join(s.dir, "start")
	s.tmp = filepath.Join(s.dir, "tmp")
	s.out = filepath.Join(s.dir, "result.json")
	appdata := filepath.Join(s.dir, "appdata")
	for _, d := range []string{s.bin, s.repos, s.start, s.tmp, filepath.Join(appdata, "repohop")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	copyFile(t, os.Args[0], filepath.Join(s.bin, "repohop.exe"))
	for _, n := range names {
		mkGit(t, filepath.Join(s.repos, n))
	}
	cfg, _ := json.Marshal(Config{Roots: []string{s.repos}, MaxDepth: 2, Exclude: []string{}})
	writeFile(t, filepath.Join(appdata, "repohop", "config.json"), string(cfg))
	nameJSON, _ := json.Marshal(names)
	writeFile(t, filepath.Join(s.dir, "names.json"), string(nameJSON))

	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal("git is not installed")
	}
	sys := os.Getenv("SystemRoot")
	s.pathNoBin = strings.Join([]string{filepath.Dir(pwsh), filepath.Dir(git), filepath.Join(sys, "System32"), sys}, ";")
	for _, e := range os.Environ() {
		k := strings.ToUpper(strings.SplitN(e, "=", 2)[0])
		switch k {
		case "PATH", "APPDATA", "TEMP", "TMP", "REPOHOP_TEST_MODE", "REPOHOP_TEST_OUT":
			continue
		}
		s.env = append(s.env, e)
	}
	s.env = append(s.env, "PATH="+s.bin+";"+s.pathNoBin, "APPDATA="+appdata, "TEMP="+s.tmp, "TMP="+s.tmp,
		"REPOHOP_TEST_MODE=main", "RH_NAMES="+filepath.Join(s.dir, "names.json"), "RH_START="+s.start, "RH_OUT="+s.out,
		"RH_PATH_NO_BIN="+s.pathNoBin, "POWERSHELL_TELEMETRY_OPTOUT=1", "POWERSHELL_UPDATECHECK=Off")
	return s
}

func copyFile(t *testing.T, from, to string) {
	t.Helper()
	in, err := os.Open(from)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := os.Create(to)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, in); err != nil {
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
}

// run runs a script with pwsh -NoProfile -NonInteractive -File and returns what
// the script wrote to its result file.
func (s *rhSetup) run(t *testing.T, script string) []rhResult {
	t.Helper()
	path := filepath.Join(s.dir, "script.ps1")
	writeFile(t, path, script)
	cmd := exec.Command(s.pwsh, "-NoProfile", "-NonInteractive", "-File", path)
	cmd.Dir = s.start
	cmd.Env = s.env
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		t.Fatalf("pwsh: %v\n%s", err, out.String())
	}
	data, err := os.ReadFile(s.out)
	if err != nil {
		t.Fatalf("no result file: %v\n%s", err, out.String())
	}
	var results []rhResult
	if err := json.Unmarshal(bytes.TrimPrefix(data, []byte("\xef\xbb\xbf")), &results); err != nil {
		t.Fatalf("result: %v\n%s", err, data)
	}
	return results
}

type rhResult struct {
	Name  string `json:"name"`
	Code  int    `json:"code"`
	Cwd   string `json:"cwd"`
	Temp  int    `json:"temp"`
	Error string `json:"error"`
}

const rhScriptHead = `
$ErrorActionPreference = 'Stop'
Invoke-Expression (& repohop init pwsh | Out-String)
$results = @()
function Record($name, $code, $error) {
    $script:results += [pscustomobject]@{
        name = $name; code = $code; cwd = (Get-Location).ProviderPath
        temp = @(Get-ChildItem -LiteralPath $env:TEMP -Force).Count; error = $error
    }
}
`

const rhScriptTail = `
[System.IO.File]::WriteAllText($env:RH_OUT, (ConvertTo-Json -InputObject @($results) -Compress), (New-Object System.Text.UTF8Encoding $false))
`

func TestRhMovesShell(t *testing.T) {
	names := []string{"with space", "a[1]", "it's", "日é", "a;b&c$(x)`d", "x%PATH%^"}
	s := newRhSetup(t, names)
	results := s.run(t, rhScriptHead+`
$names = Get-Content -LiteralPath $env:RH_NAMES -Raw -Encoding utf8 | ConvertFrom-Json
foreach ($n in $names) {
    Set-Location -LiteralPath $env:RH_START
    rh $n
    Record $n $LASTEXITCODE ''
}
`+rhScriptTail)
	if len(results) != len(names) {
		t.Fatalf("%d results: %+v", len(results), results)
	}
	for i, r := range results {
		want := filepath.Join(s.repos, names[i])
		if r.Name != names[i] || r.Code != 0 || !strings.EqualFold(r.Cwd, want) || r.Temp != 0 {
			t.Errorf("%q: %+v, want folder %s", names[i], r, want)
		}
	}
}

func TestRhStaysPut(t *testing.T) {
	names := []string{"with space", "a[1]", "alpha"}
	s := newRhSetup(t, names)
	results := s.run(t, rhScriptHead+`
Set-Location -LiteralPath $env:RH_START
foreach ($c in @(
    @{ label = 'no match'; words = @('zzzz') },
    @{ label = 'several'; words = @('a') },
    @{ label = 'json'; words = @('--json') },
    @{ label = 'help'; words = @('--help') },
    @{ label = 'version'; words = @('--version') },
    @{ label = 'bad flag'; words = @('--nope') }
)) {
    $null = rh @($c.words) 2>$null
    Record $c.label $LASTEXITCODE ''
}
$env:REPOHOP_TEST_MODE = 'exit3'
$null = rh 2>$null
Record 'left with nothing chosen' $LASTEXITCODE ''
$env:REPOHOP_TEST_MODE = 'main'
$env:PATH = $env:RH_PATH_NO_BIN
$ErrorActionPreference = 'Continue'
$message = (rh anything 2>&1 | Out-String)
Record 'missing repohop' $LASTEXITCODE $message
`+rhScriptTail)
	want := map[string]int{"no match": 1, "several": 2, "json": 0, "help": 0, "version": 0, "bad flag": 2, "left with nothing chosen": 3, "missing repohop": 1}
	if len(results) != len(want) {
		t.Fatalf("%d results: %+v", len(results), results)
	}
	for _, r := range results {
		if code, ok := want[r.Name]; !ok || r.Code != code {
			t.Errorf("%s: exit %d, want %d", r.Name, r.Code, code)
		}
		if !strings.EqualFold(r.Cwd, s.start) || r.Temp != 0 {
			t.Errorf("%s: folder %s, %d files left in temp", r.Name, r.Cwd, r.Temp)
		}
		if r.Name == "missing repohop" && !strings.Contains(r.Error, "go install") {
			t.Errorf("message %q", r.Error)
		}
	}
}
