//go:build e2e

package e2e

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows/registry"
)

// TestPathmedicEditsOnScreenOnly: the list shows, d removes an entry on the
// screen only, q asks about the unsaved change, the answer y leaves without
// saving, and the registry value Path is the same before and after, byte for
// byte. It only looks: s is never pressed. It reads only the value Path.
func TestPathmedicEditsOnScreenOnly(t *testing.T) {
	before := readUserPath(t)
	if strings.TrimSpace(before.text()) == "" {
		t.Skip("the user PATH of this computer is empty, so there is no entry to remove on the screen")
	}
	lab := newLab(t)
	s := startTool(t, 120, 30, tool(t, "pathmedic"), nil, "", lab.env())
	s.neverPress("s", "S") // saving is not part of this test
	s.waitFor("the list", "pathmedic", "user PATH", "STATUS", "ENTRY", "Enter details")

	s.press("d")
	s.waitFor("the removal on the screen", "1 unsaved")
	if now := readUserPath(t); !now.equal(before) {
		s.fail("pressing d changed the registry: before %s, now %s", before, now)
	}

	s.press("q")
	s.waitFor("the question about unsaved changes", "Quit without saving 1 change?", "y = yes")
	if !s.running() {
		s.fail("q left without asking")
	}
	if now := readUserPath(t); !now.equal(before) {
		s.fail("the registry changed while the question was open: %s", now)
	}

	s.press("y") // yes, leave without saving
	if code := s.waitExit(); code != 0 {
		s.fail("leaving without saving exited with %d, want 0", code)
	}
	s.leftClean()
	if after := readUserPath(t); !after.equal(before) {
		t.Fatalf("the user PATH changed although nothing was saved:\n before %s\n after  %s", before, after)
	}
}

// TestPathmedicSaveAndRestore saves a change with d, s, y, then checks the
// registry value, the backup, and that "pathmedic restore ID --yes" gives the
// exact value and type back. It writes the real user PATH, so it runs only on
// a GitHub-hosted machine, and it puts the original back when it ends.
//
// pathmedic keeps its backups in the Local AppData folder that Windows reports,
// not in %LOCALAPPDATA%, so this test looks there, and finds its own backup as
// the file that was not in the folder before.
func TestPathmedicSaveAndRestore(t *testing.T) {
	requireHostedRunner(t)
	original := readUserPath(t)
	backups := pathmedicBackups(t)
	namesBefore := listNames(t, backups)
	t.Cleanup(func() {
		if err := writeUserPath(original); err != nil {
			t.Errorf("COULD NOT PUT THE USER PATH BACK (%s): %v", original, err)
		}
		for _, n := range newNames(namesBefore, listNames(t, backups)) {
			os.Remove(filepath.Join(backups, n)) // only what this test made
		}
	})

	// A known start: one entry that does not exist, one that keeps a %VAR%, then
	// whatever was there. The type stays REG_EXPAND_SZ, as Windows has it.
	seed := `C:\shell_tools_e2e_missing;%USERPROFILE%\e2e-keep`
	if original.exists && strings.TrimSpace(original.text()) != "" {
		seed += ";" + original.text()
	}
	seeded := stringValue(registry.EXPAND_SZ, seed)
	if err := writeUserPath(seeded); err != nil {
		t.Fatalf("seed the user PATH: %v", err)
	}
	wantAfterSave := stringValue(registry.EXPAND_SZ, strings.TrimPrefix(seed, `C:\shell_tools_e2e_missing;`))

	lab := newLab(t)
	s := startTool(t, 120, 30, tool(t, "pathmedic"), nil, "", lab.env())
	s.waitFor("the list", "user PATH", `C:\shell_tools_e2e_missing`)
	s.press("d") // the first row is the missing entry
	s.waitFor("the removal", "1 unsaved")
	s.press("s")
	s.waitFor("the review", "Save 1 change to the user PATH?", "y = yes")
	s.press(keyEnd) // the review must be read to the end before y counts
	s.press("y")
	deadline := time.Now().Add(waitLimit)
	for !readUserPath(t).equal(wantAfterSave) {
		if time.Now().After(deadline) {
			s.fail("the registry did not get the saved value.\n want %s\n have %s", wantAfterSave, readUserPath(t))
		}
		time.Sleep(100 * time.Millisecond)
	}
	s.waitGone("the save to finish", "Saving...") // q is ignored while a save runs
	s.press("q")
	if code := s.waitExit(); code != 0 {
		s.fail("q after the save exited with %d, want 0", code)
	}
	s.leftClean()

	made := newNames(namesBefore, listNames(t, backups))
	if len(made) != 1 {
		t.Fatalf("the save should make exactly one backup in %s, new files: %v", backups, made)
	}
	id := strings.TrimSuffix(made[0], ".json")
	raw, err := os.ReadFile(filepath.Join(backups, made[0]))
	if err != nil {
		t.Fatal(err)
	}
	var b struct{ Type, Text string }
	if err := json.Unmarshal(raw, &b); err != nil {
		t.Fatalf("the backup is not JSON: %v", err)
	}
	if b.Type != "REG_EXPAND_SZ" || b.Text != seed {
		t.Fatalf("the backup does not hold the value it replaced:\n type %q\n text %q\n want %q", b.Type, b.Text, seed)
	}

	out, err := exec.Command(tool(t, "pathmedic"), "restore", id, "--yes").CombinedOutput()
	if err != nil {
		t.Fatalf("pathmedic restore %s --yes: %v\n%s", id, err, out)
	}
	if got := readUserPath(t); !got.equal(seeded) {
		t.Fatalf("restore did not give the exact value and type back:\n want %s\n have %s", seeded, got)
	}
}
