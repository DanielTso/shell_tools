package main

import (
	"encoding/json"
	"fmt"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestMain isolates git from the machine's own settings for this process only,
// and lets the test binary act as a helper program when REPOHOP_TEST_MODE is
// set: "main" runs the real main, "hang" starts a copy of itself that sleeps and
// writes both PIDs to REPOHOP_TEST_OUT, "sleep" sleeps, and "record" appends its
// arguments to REPOHOP_TEST_OUT as one JSON line, and "exit3" exits with code 3.
func TestMain(m *testing.M) {
	switch os.Getenv("REPOHOP_TEST_MODE") {
	case "main":
		main()
		os.Exit(0)
	case "hang":
		helperHang()
	case "sleep":
		time.Sleep(2 * time.Minute)
		os.Exit(0)
	case "record":
		helperRecord()
	case "recordenv":
		helperRecordEnv()
	case "exit3": // stands in for leaving the screen with nothing chosen
		os.Exit(3)
	case "execpath": // a git that answers --exec-path only, with the text in REPOHOP_TEST_EXECPATH
		for _, a := range os.Args[1:] {
			if a == "--exec-path" {
				fmt.Println(os.Getenv("REPOHOP_TEST_EXECPATH"))
				os.Exit(0)
			}
		}
		os.Exit(3)
	case "cwd":
		wd, _ := os.Getwd()
		os.WriteFile(os.Getenv("REPOHOP_TEST_OUT"), []byte(wd), 0o600)
		os.Exit(0)
	}

	empty, err := os.CreateTemp("", "repohop-gitconfig-*")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	empty.Close()
	for k, v := range map[string]string{
		"GIT_CONFIG_NOSYSTEM": "1",
		"GIT_CONFIG_GLOBAL":   empty.Name(),
		"GIT_AUTHOR_NAME":     "Test Author", "GIT_AUTHOR_EMAIL": "author@example.invalid",
		"GIT_COMMITTER_NAME": "Test Committer", "GIT_COMMITTER_EMAIL": "committer@example.invalid",
	} {
		os.Setenv(k, v)
	}
	code := m.Run()
	os.Remove(empty.Name())
	os.Exit(code)
}

// helperHang starts a copy of this program that sleeps, records both PIDs, and
// sleeps itself.
func helperHang() {
	child := exec.Command(os.Args[0])
	child.Env = append(os.Environ(), "REPOHOP_TEST_MODE=sleep")
	if err := child.Start(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	line := fmt.Sprintf("%d %d\n", os.Getpid(), child.Process.Pid)
	if err := os.WriteFile(os.Getenv("REPOHOP_TEST_OUT"), []byte(line), 0o600); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	time.Sleep(2 * time.Minute)
	os.Exit(0)
}

// helperRecord appends its arguments, as a JSON array on one line.
func helperRecord() {
	line, _ := json.Marshal(os.Args[1:])
	f, err := os.OpenFile(os.Getenv("REPOHOP_TEST_OUT"), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	f.Write(append(line, '\n'))
	f.Close()
	os.Exit(0)
}

// helperRecordEnv writes whether ELECTRON_RUN_AS_NODE reached it.
func helperRecordEnv() {
	_, set := os.LookupEnv("ELECTRON_RUN_AS_NODE")
	if err := os.WriteFile(os.Getenv("REPOHOP_TEST_OUT"), []byte(fmt.Sprint(set)), 0o600); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

// readPIDs reads the two PIDs written by the hang helper.
func readPIDs(t *testing.T, path string) (int, int) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	f := strings.Fields(string(data))
	if len(f) != 2 {
		t.Fatalf("pid file: %q", data)
	}
	a, _ := strconv.Atoi(f[0])
	b, _ := strconv.Atoi(f[1])
	return a, b
}

// inTempOnly refuses any folder that is not inside the system temp folder, or
// that is inside the checkout this test runs from, so that a mistake in a test
// can never make git write somewhere that matters.
func inTempOnly(t *testing.T, dir string) string {
	t.Helper()
	abs, err := filepath.Abs(dir)
	if err != nil {
		t.Fatal(err)
	}
	abs, _ = filepath.EvalSymlinks(abs)
	temp, _ := filepath.EvalSymlinks(os.TempDir())
	wd, _ := os.Getwd()
	checkout, _ := filepath.EvalSymlinks(filepath.Dir(wd))
	if !within(abs, temp) || within(abs, checkout) || within(checkout, abs) {
		t.Fatalf("refusing to run git in %s: it is not a temp folder of its own", dir)
	}
	return abs
}

// within reports whether path is inside root, or is root, ignoring case.
func within(path, root string) bool {
	rel, err := filepath.Rel(strings.ToLower(root), strings.ToLower(path))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// gitT runs git in dir, fails the test on error and returns the output. The
// folder must be a temp folder, git is told to look nowhere above it, and the
// machine's git settings are not read.
func gitT(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := gitRun(t, dir, args...)
	if err != nil {
		t.Fatalf("git %s in %s: %v\n%s", strings.Join(args, " "), dir, err, out)
	}
	return out
}

func gitRun(t *testing.T, dir string, args ...string) (string, error) {
	t.Helper()
	abs := inTempOnly(t, dir)
	cmd := exec.Command("git", append([]string{"-C", abs}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CEILING_DIRECTORIES="+filepath.Dir(abs), "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// newRepo makes a repo in dir with one commit and returns dir.
func newRepo(t *testing.T, dir string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	gitT(t, dir, "init", "-q", "-b", "main")
	writeFile(t, filepath.Join(dir, "README.md"), "hello\n")
	gitT(t, dir, "add", "README.md")
	gitT(t, dir, "commit", "-q", "-m", "first")
	return dir
}

// commitFile writes a file and commits it.
func commitFile(t *testing.T, dir, name, content string) {
	t.Helper()
	writeFile(t, filepath.Join(dir, name), content)
	gitT(t, dir, "add", "--", name)
	gitT(t, dir, "commit", "-q", "-m", "change "+name)
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// tempDir is t.TempDir with symbolic links resolved, so paths compare equal to
// what git prints.
func tempDir(t *testing.T) string {
	t.Helper()
	d, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// mkJunction makes a junction at link that points to target. It needs no
// privilege. The cleanup removes the junction itself, never what it points to.
func mkJunction(t *testing.T, link, target string) {
	t.Helper()
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
		t.Fatalf("cannot make a junction: %v %s", err, out)
	}
	t.Cleanup(func() { os.Remove(link) })
}

// mkSymlink makes a symbolic link, or skips the test where Windows refuses to.
func mkSymlink(t *testing.T, link, target string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skip("this machine cannot create symbolic links")
	}
	t.Cleanup(func() { os.Remove(link) })
}

// serveRepos serves the bare repos in root over http on 127.0.0.1 through git's
// own git-http-backend, and returns the address to put before a repo's name:
// address + "/name.git". Only the test uses it, and only on the loopback
// address, so nothing leaves this machine. Repos are read-only here.
func serveRepos(t *testing.T, root string) string {
	t.Helper()
	out, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		t.Fatalf("git --exec-path: %v", err)
	}
	backend := filepath.Join(filepath.FromSlash(strings.TrimSpace(string(out))), "git-http-backend.exe")
	if _, err := os.Stat(backend); err != nil {
		t.Skipf("git-http-backend.exe is not there (%v), so there is no server for a fetch", err)
	}
	h := &cgi.Handler{
		Path: backend,
		Env:  []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"},
		InheritEnv: []string{"PATH", "SystemRoot", "SYSTEMROOT", "TEMP", "TMP", "USERPROFILE", "HOMEDRIVE", "HOMEPATH",
			"GIT_CONFIG_GLOBAL", "GIT_CONFIG_NOSYSTEM"},
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv.URL
}
