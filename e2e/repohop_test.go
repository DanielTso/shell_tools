//go:build e2e

package e2e

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

// repoLab is two temp git repos under one root, and the config that makes
// repohop search only there.
type repoLab struct {
	lab         labDirs
	root        string
	clean       string // a repo with nothing to commit
	dirty       string // a repo with a changed file and a new one: it needs attention
	cleanName   string
	dirtyName   string
	choiceFiles int
}

// git runs git in dir with the settings of the test computer left out, and
// fails the test if it fails.
func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not on PATH")
	}
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=e2e", "-c", "user.email=e2e@example.invalid", "-c", "commit.gpgsign=false", "-c", "core.autocrlf=false"}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=NUL", "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}

func newRepoLab(t *testing.T) *repoLab {
	t.Helper()
	l := &repoLab{lab: newLab(t), cleanName: "alpha-clean", dirtyName: "beta-dirty"}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	noOneDrive(t, root)
	l.root = filepath.Join(root, "projects")
	l.clean = project(t, l.root, l.cleanName)
	l.dirty = project(t, l.root, l.dirtyName)
	for _, dir := range []string{l.clean, l.dirty} {
		git(t, dir, "init", "-q", "-b", "main")
		git(t, dir, "add", "-A")
		git(t, dir, "commit", "-q", "-m", "chore: start")
	}
	time.Sleep(1100 * time.Millisecond) // later edits must not look "racy" to git
	if err := os.WriteFile(filepath.Join(l.dirty, "src", "server.js"), []byte("// edited\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(l.dirty, "new.txt"), []byte("new\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, _ := json.Marshal(map[string]any{"roots": []string{l.root}, "maxDepth": 5, "exclude": []string{"node_modules"}})
	if err := os.MkdirAll(filepath.Join(l.lab.appData, "repohop"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(l.lab.appData, "repohop", "config.json"), cfg, 0o600); err != nil {
		t.Fatal(err)
	}
	return l
}

// choiceFile makes the empty file that rh would make.
func (l *repoLab) choiceFile(t *testing.T) string {
	t.Helper()
	l.choiceFiles++
	p := filepath.Join(l.lab.appData, fmt.Sprintf("choice%d.txt", l.choiceFiles))
	if err := os.WriteFile(p, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// start runs repohop at 120x30 with a choice file.
func (l *repoLab) start(t *testing.T, choice string) *session {
	t.Helper()
	return startTool(t, 120, 30, tool(t, "repohop"), []string{"--choice-file", choice}, "", l.lab.env())
}

// waitSettled waits until both repos are listed, the one that needs attention
// first and selected.
func (l *repoLab) waitSettled(s *session) {
	s.t.Helper()
	s.waitUntil("both repos, "+l.dirtyName+" first and selected", func(text string) bool {
		a, b := strings.Index(text, l.dirtyName), strings.Index(text, l.cleanName)
		if a < 0 || b < 0 || a > b {
			return false
		}
		for _, line := range strings.Split(text, "\n") {
			if strings.HasPrefix(line, ">") {
				return strings.Contains(line, l.dirtyName)
			}
		}
		return false
	})
	s.settle()
}

// snapshot lists every file under the repos, .git included, with size, time
// and a hash, so that any change at all shows.
func snapshot(t *testing.T, dirs ...string) string {
	t.Helper()
	var lines []string
	for _, root := range dirs {
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			if d.IsDir() {
				lines = append(lines, fmt.Sprintf("dir  %s", p))
				return nil
			}
			data, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			sum := sha256.Sum256(data)
			lines = append(lines, fmt.Sprintf("file %s %d %d %s", p, info.Size(), info.ModTime().UnixNano(), hex.EncodeToString(sum[:8])))
			return nil
		})
		if err != nil {
			t.Fatalf("snapshot %s: %v", root, err)
		}
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}

// TestRepohopChoiceAndQuit: two repos are listed; Enter writes the chosen
// folder to the choice file; q exits 3 and writes nothing; no file in either
// repo, .git included, changes. It only reads.
func TestRepohopChoiceAndQuit(t *testing.T) {
	l := newRepoLab(t)
	before := snapshot(t, l.clean, l.dirty)

	// Enter chooses the selected repo.
	choice := l.choiceFile(t)
	s := l.start(t, choice)
	l.waitSettled(s)
	s.waitFor("the repo count", "2 repos")
	s.press(keyEnter)
	if code := s.waitExit(); code != 0 {
		s.fail("Enter exited with %d, want 0", code)
	}
	s.leftClean()
	got, err := os.ReadFile(choice)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.EqualFold(filepath.Clean(string(got)), filepath.Clean(l.dirty)) {
		t.Fatalf("the choice file holds %q, want %q", got, l.dirty)
	}

	// q chooses nothing.
	quit := l.choiceFile(t)
	s = l.start(t, quit)
	l.waitSettled(s)
	s.neverPress(keyEnter)
	s.press("q")
	if code := s.waitExit(); code != 3 {
		s.fail("q exited with %d, want 3", code)
	}
	s.leftClean()
	if data, err := os.ReadFile(quit); err != nil || len(data) != 0 {
		t.Fatalf("q must write nothing, the choice file holds %q (%v)", data, err)
	}

	if after := snapshot(t, l.clean, l.dirty); after != before {
		t.Fatalf("a file in a repo changed.\nbefore:\n%s\nafter:\n%s", before, after)
	}
}
