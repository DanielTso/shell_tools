package main

import (
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// psParse only parses a line with PowerShell's own parser, which runs nothing,
// and says whether it is one command with exactly one argument equal to want.
const psParse = `$t=$null;$e=$null
$ast=[System.Management.Automation.Language.Parser]::ParseInput($env:PSQ_LINE,[ref]$t,[ref]$e)
$cmds=$ast.FindAll({param($n) $n -is [System.Management.Automation.Language.CommandAst]},$true)
$ok=($e.Count -eq 0) -and ($ast.EndBlock.Statements.Count -eq 1) -and ($cmds.Count -eq 1) -and
 ($cmds[0].CommandElements.Count -eq 2) -and ($cmds[0].CommandElements[1].Value -ceq $env:PSQ_WANT)
if($ok){'OK'}else{'BAD'}`

// The quoted path must be one argument to PowerShell's parser, whichever quote
// character the path holds. Nothing in the path is run.
func TestPsQuoteIsOneArgumentToThePowerShellParser(t *testing.T) {
	exe, err := exec.LookPath("powershell.exe")
	if err != nil {
		t.Skip("no Windows PowerShell")
	}
	for _, path := range []string{
		`C:\plain`,
		`C:\it's here`,
		"C:\\x\u2019;Start-Process calc;\u2019",
		"C:\\a\u2018;calc;\u2018b",
		"C:\\a\u201a;calc;\u201ab\u201b;calc;\u201bc",
		"C:\\$(calc) `x \"y\"",
	} {
		cmd := exec.Command(exe, "-NoProfile", "-NonInteractive", "-Command", psParse)
		cmd.Env = append(os.Environ(), "PSQ_LINE=lockhound "+psQuote(path), "PSQ_WANT="+path)
		done := make(chan struct{})
		var out []byte
		go func() { out, err = cmd.CombinedOutput(); close(done) }()
		select {
		case <-done:
		case <-time.After(60 * time.Second):
			_ = cmd.Process.Kill()
			t.Fatal("PowerShell did not answer")
		}
		if got := strings.TrimSpace(string(out)); err != nil || got != "OK" {
			t.Errorf("path %q: quoted as %s; PowerShell parser says %q (%v)", path, psQuote(path), got, err)
		}
	}
}
