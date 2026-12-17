package main

import (
	"bufio"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// helperMain runs in a child copy of the test binary: it listens on a random
// port, prints it, and waits to be stopped by the test that started it.
func helperMain() {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		fmt.Println("error", err)
		os.Exit(1)
	}
	fmt.Println(l.Addr().(*net.TCPAddr).Port)
	time.Sleep(2 * time.Minute)
	os.Exit(0)
}

// startListener starts a helper that listens and returns when it is ready.
// Tests only ever stop helpers that they started.
func startListener(t *testing.T) *liveHelper {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^$", "--", "portreaper-helper-marker")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "PORTREAPER_TEST_HELPER=1")
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	h := &liveHelper{cmd: cmd, pid: uint32(cmd.Process.Pid), dir: dir, done: make(chan struct{})}
	t.Cleanup(func() {
		cmd.Process.Kill() // our own child; harmless if already gone
		<-h.done
	})
	line, _ := bufio.NewReader(out).ReadString('\n')
	p, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil {
		t.Fatalf("helper did not report a port: %q", line)
	}
	h.port = uint16(p)
	go func() { cmd.Wait(); close(h.done) }()
	return h
}
