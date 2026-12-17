package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/windows"
)

// File attribute and reparse tag bits used to tell links from OneDrive folders.
const (
	reparseNameSurrogate = 0x20000000 // the tag points to another path: symlink, junction
)

// reparseTag returns the reparse tag of path, or 0 when it has none. The path is
// not followed: a junction gives the tag of the junction itself.
func reparseTag(path string) (uint32, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	var data windows.Win32finddata
	h, err := windows.FindFirstFile(p, &data)
	if err != nil {
		return 0, err
	}
	windows.FindClose(h)
	if data.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT == 0 {
		return 0, nil
	}
	return data.Reserved0, nil
}

// pointsElsewhere reports whether a reparse tag is a link to another place.
// Other tags, such as OneDrive's, are ordinary folders as far as walking goes.
func pointsElsewhere(tag uint32) bool { return tag&reparseNameSurrogate != 0 }

// errNoCode is shown when VS Code cannot be found.
var errNoCode = errors.New("VS Code was not found.")

// findCode returns the path of Code.exe. It never returns code.cmd, because cmd
// treats & and % in a folder name as code. It looks up `code` on PATH and uses
// ..\Code.exe next to its bin folder, then the usual install folders.
func findCode(lookPath func(string) (string, error), env func(string) string) (string, error) {
	isFile := func(p string) bool {
		st, err := os.Stat(p)
		return err == nil && st.Mode().IsRegular()
	}
	if p, err := lookPath("code"); err == nil && p != "" {
		if strings.EqualFold(filepath.Base(p), "Code.exe") && isFile(p) {
			return p, nil
		}
		if exe := filepath.Join(filepath.Dir(p), "..", "Code.exe"); isFile(exe) {
			return filepath.Clean(exe), nil
		}
	}
	for _, c := range []struct{ base, rest string }{
		{env("LOCALAPPDATA"), `Programs\Microsoft VS Code\Code.exe`},
		{env("ProgramFiles"), `Microsoft VS Code\Code.exe`},
	} {
		if c.base == "" {
			continue
		}
		if exe := filepath.Join(c.base, c.rest); isFile(exe) {
			return exe, nil
		}
	}
	return "", errNoCode
}

// startDetached starts exe with arg as its only argument, apart from this
// program: its own console, no input or output, and not in a job. The
// environment variable that makes Electron act as Node is removed, because it
// would stop VS Code from opening a window.
func startDetached(exe, arg string) error {
	cmd := exec.Command(exe, arg)
	for _, e := range os.Environ() {
		if !strings.EqualFold(envName(e), "ELECTRON_RUN_AS_NODE") {
			cmd.Env = append(cmd.Env, e)
		}
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.DETACHED_PROCESS | windows.CREATE_NEW_PROCESS_GROUP}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

// OpenCode opens a repo in VS Code and returns at once.
func (g *gitSource) OpenCode(path string) error {
	exe, err := findCode(exec.LookPath, os.Getenv)
	if err != nil {
		return err
	}
	return startDetached(exe, path)
}
