package main

import (
	"bytes"
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// fakeSource is a Source over made-up data. It is safe for concurrent use.
type fakeSource struct {
	mu         sync.Mutex
	repos      []Repo
	findErrs   []error
	states     map[string]State
	errs       map[string]error // State fails with this
	hang       map[string]bool  // State waits until its context ends
	fetchErrs  map[string]error
	fetchGate  chan struct{} // when set, Fetch waits for a value from it
	active     int
	maxActive  int
	onFetch    func() // called when a Fetch starts
	stateCalls map[string]int
	fetched    []string
	opened     []string
	openErr    error
}

func newFake(repos ...Repo) *fakeSource {
	f := &fakeSource{
		repos: repos, states: map[string]State{}, errs: map[string]error{}, hang: map[string]bool{},
		fetchErrs: map[string]error{}, stateCalls: map[string]int{},
	}
	for _, r := range repos {
		f.states[r.Path] = cleanState()
	}
	return f
}

func repoAt(path string) Repo {
	name := filepath.Base(path)
	return Repo{Name: name, Label: name, Path: path}
}

// cleanState is a repo on main, level with its upstream, with nothing to do.
func cleanState() State {
	return State{
		Branch: "main", Commit: "abc1234", Upstream: "origin/main", HasRemote: true,
		LastCommit: time.Now().Add(-48 * time.Hour), CommonDir: `C:\fake\.git`,
	}
}

func (f *fakeSource) Find(ctx context.Context) ([]Repo, []error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Repo(nil), f.repos...), f.findErrs
}

func (f *fakeSource) State(ctx context.Context, path string) (State, error) {
	f.mu.Lock()
	f.stateCalls[path]++
	hang, err, st := f.hang[path], f.errs[path], f.states[path]
	f.mu.Unlock()
	if hang {
		<-ctx.Done()
		return State{}, ctx.Err()
	}
	if err != nil {
		return State{}, err
	}
	return st, nil
}

func (f *fakeSource) Fetch(ctx context.Context, path string) error {
	f.mu.Lock()
	f.fetched = append(f.fetched, path)
	f.active++
	f.maxActive = max(f.maxActive, f.active)
	err, gate, started := f.fetchErrs[path], f.fetchGate, f.onFetch
	f.mu.Unlock()
	if started != nil {
		started()
	}
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			err = ctx.Err()
		}
	}
	f.mu.Lock()
	f.active--
	f.mu.Unlock()
	return err
}

func (f *fakeSource) OpenCode(path string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.opened = append(f.opened, path)
	return f.openErr
}

// testApp builds an app over src with a config file in a temp folder.
func testApp(t *testing.T, src Source, interactive bool) (app, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	var out, errb bytes.Buffer
	return app{
		out: &out, err: &errb,
		interactive: func() bool { return interactive },
		configPath:  filepath.Join(t.TempDir(), "repohop", "config.json"),
		newSource:   func(Config) (Source, error) { return src, nil },
		screen:      func(m model) (model, error) { return m, nil },
	}, &out, &errb
}
