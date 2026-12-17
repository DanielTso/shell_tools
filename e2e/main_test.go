//go:build e2e

// Package e2e starts the built tools in a Windows pseudo console, types keys
// and reads the screen. It is not part of "go test ./...": run it with
//
//	go test -tags e2e ./e2e
//
// Tests that stop programs or write the real user PATH run only on a
// GitHub-hosted machine. Everywhere else they skip.
package e2e

import (
	"bufio"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var (
	binDir  string // the built tools
	buildOK error
)

func TestMain(m *testing.M) {
	if os.Getenv("E2E_HELPER") == "server" {
		serverMain()
		return
	}
	dir, err := os.MkdirTemp("", "shell_tools_e2e_bin")
	if err != nil {
		fmt.Fprintln(os.Stderr, "e2e:", err)
		os.Exit(1)
	}
	binDir = dir
	buildOK = buildTools(dir)
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// buildTools builds the four tools with go build, as a person would.
func buildTools(dir string) error {
	goTool, err := exec.LookPath("go")
	if err != nil {
		return fmt.Errorf("go is not on PATH: %w", err)
	}
	wd, _ := os.Getwd()
	root := filepath.Dir(wd) // the test runs in e2e/
	for _, tool := range []string{"portreaper", "lockhound", "pathmedic", "repohop"} {
		cmd := exec.Command(goTool, "build", "-o", filepath.Join(dir, tool+".exe"), "./"+tool)
		cmd.Dir = root
		cmd.Env = append(os.Environ(), "GOOS=windows", "GOARCH=amd64", "CGO_ENABLED=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("building %s: %v\n%s", tool, err, out)
		}
	}
	return nil
}

// tool is the path of a built tool.
func tool(t *testing.T, name string) string {
	t.Helper()
	if buildOK != nil {
		t.Fatalf("the tools could not be built: %v", buildOK)
	}
	return filepath.Join(binDir, name+".exe")
}

// requireHostedRunner skips the test unless it runs on a throwaway GitHub-hosted
// machine. Tests that stop programs or write the user PATH call it first. It
// reads the two variables and sets nothing.
func requireHostedRunner(t *testing.T) {
	t.Helper()
	if os.Getenv("GITHUB_ACTIONS") != "true" || os.Getenv("RUNNER_ENVIRONMENT") != "github-hosted" {
		t.Skip("this test stops programs or writes the real user PATH, so it runs only on a GitHub-hosted machine (GITHUB_ACTIONS=true and RUNNER_ENVIRONMENT=github-hosted)")
	}
}

// noOneDrive makes a test refuse to work inside OneDrive.
func noOneDrive(t *testing.T, path string) {
	t.Helper()
	if strings.Contains(strings.ToLower(path), "onedrive") {
		t.Skipf("refusing to run in %q: it is in OneDrive", path)
	}
}

// toolEnv is the environment given to every tool: its settings and backups go
// to folders of the test, never to the real ones.
type labDirs struct {
	appData, localAppData string
}

func newLab(t *testing.T) labDirs {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	noOneDrive(t, root)
	l := labDirs{appData: filepath.Join(root, "appdata"), localAppData: filepath.Join(root, "localappdata")}
	for _, d := range []string{l.appData, l.localAppData} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return l
}

func (l labDirs) env() map[string]string {
	return map[string]string{
		"APPDATA":          l.appData,
		"LOCALAPPDATA":     l.localAppData,
		"SHELLTOOLS_THEME": "dark", // no question to the terminal about its background
		"NO_COLOR":         "1",
	}
}

// ---- the dummy dev server ----

// serverMain is the test binary acting as a dev server: it listens on a free
// port on the loopback address, holds the file named by E2E_HOLD open if there
// is one, and stays in the folder it was started in. It ends when its input
// closes, so a test that dies leaves nothing behind, and after three minutes
// whatever happens.
func serverMain() {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		fmt.Println("error", err)
		os.Exit(1)
	}
	var held *os.File
	if p := os.Getenv("E2E_HOLD"); p != "" {
		if held, err = os.OpenFile(p, os.O_RDWR|os.O_CREATE, 0o600); err != nil {
			fmt.Println("error", err)
			os.Exit(1)
		}
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Write([]byte("ok"))
			c.Close()
		}
	}()
	fmt.Printf("ready %d\n", ln.Addr().(*net.TCPAddr).Port)
	go func() { time.Sleep(3 * time.Minute); os.Exit(0) }()
	bufio.NewReader(os.Stdin).ReadByte() // returns when the test closes the pipe, or ends
	_ = held
	os.Exit(0)
}

// server is a running dummy dev server, started by this test.
type server struct {
	cmd  *exec.Cmd
	port int
	pid  int
	done chan struct{}
}

// startServer runs a dev server whose working folder is dir. If hold is not
// empty it keeps that file open.
func startServer(t *testing.T, dir, hold string) *server {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "E2E_HELPER=server", "E2E_HOLD="+hold)
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	s := &server{cmd: cmd, pid: cmd.Process.Pid, done: make(chan struct{})}
	go func() { cmd.Wait(); close(s.done) }()
	t.Cleanup(func() {
		in.Close()
		select {
		case <-s.done:
		case <-time.After(3 * time.Second):
			cmd.Process.Kill() // our own child
			<-s.done
		}
	})
	line := make(chan string, 1)
	go func() {
		l, _ := bufio.NewReader(out).ReadString('\n')
		line <- l
	}()
	select {
	case l := <-line:
		if _, err := fmt.Sscanf(strings.TrimSpace(l), "ready %d", &s.port); err != nil || s.port == 0 {
			t.Fatalf("the dummy server did not start: %q", l)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the dummy server did not start in time")
	}
	return s
}

func (s *server) running() bool {
	select {
	case <-s.done:
		return false
	default:
		return true
	}
}

// answers reports whether something still answers on the server's port.
func (s *server) answers() bool {
	c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", s.port), 2*time.Second)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

// waitEnded waits until the server has ended, which is what a stop does.
func (s *server) waitEnded(t *testing.T) {
	t.Helper()
	select {
	case <-s.done:
	case <-time.After(waitLimit):
		t.Fatalf("the server (PID %d) was not stopped within %s", s.pid, waitLimit)
	}
}

// project makes a dummy project folder (with a space and an accent in its name,
// as real ones have) holding a src folder, and returns its true path.
func project(t *testing.T, root, name string) string {
	t.Helper()
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Join(dir, "src"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "src", "server.js"), []byte("// a dummy dev server\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}
