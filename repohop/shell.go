package main

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
)

// pwshText is the PowerShell function that provides rh. It is plain ASCII,
// because PowerShell may decode it with code page 437. {{NAME}} is the name.
const pwshText = `# Defines {{NAME}}: opens repohop, then moves this shell to the repo you choose.
function {{NAME}} {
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
if (Get-Alias -Name {{NAME}} -ErrorAction Ignore) {
    Write-Warning 'An alias named {{NAME}} hides the function of the same name. Pick another: repohop init pwsh --name NAME'
}
`

var validName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{0,31}$`)

// reservedNames cannot be function names. A PowerShell keyword would be a parse
// error in every new shell. They are compared without case.
var reservedNames = map[string]bool{
	"prompt": true, "repohop": true,
	"begin": true, "break": true, "catch": true, "class": true, "clean": true, "continue": true,
	"data": true, "define": true, "do": true, "dynamicparam": true, "else": true, "elseif": true,
	"end": true, "enum": true, "exit": true, "filter": true, "finally": true, "for": true,
	"foreach": true, "from": true, "function": true, "hidden": true, "if": true, "in": true,
	"inlinescript": true, "parallel": true, "param": true, "process": true, "return": true,
	"sequence": true, "static": true, "switch": true, "throw": true, "trap": true, "try": true,
	"until": true, "using": true, "var": true, "while": true, "workflow": true,
}

// pwshFunction returns the function text with name in place of rh. A name that
// is not plain letters, digits, _ and -, or that PowerShell would not accept as
// a function name, is an error, and nothing is returned.
func pwshFunction(name string) (string, error) {
	if !validName.MatchString(name) {
		return "", fmt.Errorf("%q is not a usable name: use a letter, then up to 31 letters, digits, _ or -", name)
	}
	if reservedNames[strings.ToLower(name)] {
		return "", fmt.Errorf("%q cannot be used as a name: PowerShell or repohop uses it already", name)
	}
	return strings.ReplaceAll(pwshText, "{{NAME}}", name), nil
}

// checkChoiceFile makes sure path is a file that exists, is an ordinary file
// (not a folder or a link), and is empty, so that a mistake cannot overwrite a
// real file. rh makes such a file itself.
func checkChoiceFile(path string) error {
	st, err := os.Lstat(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return fmt.Errorf("--choice-file %s does not exist. rh creates it; do not use this option yourself", path)
	case err != nil:
		return fmt.Errorf("--choice-file %s cannot be read: %v", path, err)
	case !st.Mode().IsRegular():
		return fmt.Errorf("--choice-file %s is not an ordinary file. Nothing was written", path)
	case st.Size() != 0:
		return fmt.Errorf("--choice-file %s is not empty. Nothing was written", path)
	}
	return nil
}

// writeChoice writes the chosen folder to the choice file: UTF-8, no byte order
// mark, no newline. It never creates the file, and it refuses one that has
// content.
func writeChoice(path, folder string) error {
	if err := checkChoiceFile(path); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY, 0) // no O_CREATE: the file must exist
	if err != nil {
		return err
	}
	_, werr := f.WriteString(folder)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	return werr
}
