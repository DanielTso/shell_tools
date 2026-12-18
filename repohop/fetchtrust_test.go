package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// loginServer is a local server that asks for a login and records every request
// and every login it is sent.
type loginServer struct {
	mu    sync.Mutex
	hits  int
	auths []string
	port  string
}

func newLoginServer(t *testing.T, useTLS bool) *loginServer {
	t.Helper()
	s := &loginServer{}
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.hits++
		a := r.Header.Get("Authorization")
		if a != "" {
			s.auths = append(s.auths, a)
		}
		s.mu.Unlock()
		if a == "" {
			w.Header().Set("WWW-Authenticate", `Basic realm="x"`)
			w.WriteHeader(401)
			return
		}
		w.WriteHeader(404)
	})
	var srv *httptest.Server
	if useTLS {
		srv = httptest.NewUnstartedServer(h)
		srv.TLS = &tls.Config{}
		srv.StartTLS()
	} else {
		srv = httptest.NewServer(h)
	}
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	s.port = u.Port()
	return s
}

func (s *loginServer) seen() (hits int, auths []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hits, append([]string(nil), s.auths...)
}

func (s *loginServer) reset() {
	s.mu.Lock()
	s.hits, s.auths = 0, nil
	s.mu.Unlock()
}

const secretHelper = "[credential]\n\thelper = \"!f() { echo username=someone; echo password=SECRET-TOKEN; }; f\"\n[http]\n\tsslVerify = false\n"

// TestFetchNeverSendsTheLoginWhereTheRepoChose has the user's own credential
// helper and the repo's settings try to steer a fetch to a server that the repo
// chose. Each case has a control: plain git does send the login there.
func TestFetchNeverSendsTheLoginWhereTheRepoChose(t *testing.T) {
	cases := []struct {
		name string
		tls  bool
		// the repo's own settings, given the server's port
		setup func(t *testing.T, repo, port string)
	}{
		{"http.*", true, func(t *testing.T, repo, port string) {
			gitT(t, repo, "remote", "add", "origin", "https://trusted.example:"+port+"/repo.git")
			gitT(t, repo, "config", "--local", "http.curloptResolve", "trusted.example:"+port+":127.0.0.1")
		}},
		{"http.<url>.*", true, func(t *testing.T, repo, port string) {
			gitT(t, repo, "remote", "add", "origin", "https://trusted.example:"+port+"/repo.git")
			gitT(t, repo, "config", "--local", "http.https://trusted.example:"+port+"/.curloptResolve", "trusted.example:"+port+":127.0.0.1")
		}},
		{"url.*.insteadOf", true, func(t *testing.T, repo, port string) {
			gitT(t, repo, "remote", "add", "origin", "https://nowhere.invalid/repo.git")
			gitT(t, repo, "config", "--local", "url.https://127.0.0.1:"+port+"/.insteadOf", "https://nowhere.invalid/")
		}},
		{"credential.*", true, func(t *testing.T, repo, port string) {
			gitT(t, repo, "remote", "add", "origin", "https://127.0.0.1:"+port+"/repo.git")
			gitT(t, repo, "config", "--local", "credential.helper", "!f() { echo username=x; echo password=REPO-SECRET; }; f")
		}},
		{"remote.*.proxy", false, func(t *testing.T, repo, port string) {
			gitT(t, repo, "remote", "add", "origin", "http://trusted.example/repo.git")
			gitT(t, repo, "config", "--local", "remote.origin.proxy", "http://127.0.0.1:"+port)
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			global := filepath.Join(tempDir(t), "gitconfig")
			writeFile(t, global, secretHelper)
			t.Setenv("GIT_CONFIG_GLOBAL", global)
			srv := newLoginServer(t, c.tls)
			repo := newRepo(t, filepath.Join(tempDir(t), "work"))
			c.setup(t, repo, srv.port)

			err := testSource(t).Fetch(context.Background(), repo)
			hits, auths := srv.seen()
			var refused repoSettingsError
			if !errors.As(err, &refused) || hits != 0 || len(auths) != 0 {
				t.Fatalf("fetch error %v; the server was contacted %d times and got logins %q", err, hits, auths)
			}

			// Control: plain git does reach the server and send a login.
			gitRun(t, repo, "fetch", "--quiet")
			hits, auths = srv.seen()
			if hits == 0 {
				t.Fatalf("control: plain git did not reach the server, so this case proves nothing")
			}
			if c.name != "remote.*.proxy" && len(auths) == 0 {
				t.Errorf("control: plain git reached the server but sent no login (%d hits)", hits)
			}
		})
	}
}

func TestFetchStillWorksForAnOrdinaryClone(t *testing.T) {
	global := filepath.Join(tempDir(t), "gitconfig")
	writeFile(t, global, secretHelper)
	t.Setenv("GIT_CONFIG_GLOBAL", global)
	_, work := remoteAndClone(t, tempDir(t))
	// what a clone and everyday use leave in the config
	gitT(t, work, "config", "--local", "core.autocrlf", "true")
	gitT(t, work, "config", "--local", "branch.main.rebase", "true")
	gitT(t, work, "config", "--local", "user.name", "Someone")
	if err := testSource(t).Fetch(context.Background(), work); err != nil {
		t.Fatal(err)
	}
}

func TestFetchRefusesANetworkPathRemote(t *testing.T) {
	for _, u := range []string{`\\127.0.0.1\nope\repo`, `//127.0.0.1/nope/repo`, `file:////127.0.0.1/nope/repo`} {
		work := newRepo(t, filepath.Join(tempDir(t), "work"))
		gitT(t, work, "remote", "add", "origin", u)
		var refused repoSettingsError
		err := testSource(t).Fetch(context.Background(), work)
		if !errors.As(err, &refused) || !strings.Contains(strings.Join(refused.Keys, " "), "remote.origin.url (not a server address)") {
			t.Errorf("%s: error %v", u, err)
		}
	}
}

// ---- which remote a fetch uses ----

// twoOrigins makes a work repo and the bare repos of remotes a and b, each with a
// new commit that work does not have yet. It returns work and the new commits.
func twoRemotes(t *testing.T) (work, a, b, headA, headB string) {
	t.Helper()
	root := tempDir(t)
	mk := func(name string) (bare, head string) {
		seed := newRepo(t, filepath.Join(root, name+"-seed"))
		bare = filepath.Join(root, name+".git")
		gitT(t, root, "clone", "-q", "--bare", seed, bare)
		gitT(t, root, "clone", "-q", bare, filepath.Join(root, name+"-pusher"))
		return bare, ""
	}
	a, _ = mk("a")
	b, _ = mk("b")
	work = newRepo(t, filepath.Join(root, "work"))
	for name, bare := range map[string]string{"a": a, "b": b} {
		pusher := filepath.Join(root, name+"-pusher")
		commitFile(t, pusher, "new-"+name+".txt", name+"\n")
		gitT(t, pusher, "push", "-q")
		out := gitT(t, pusher, "rev-parse", "HEAD")
		if name == "a" {
			headA = strings.TrimSpace(out)
		} else {
			headB = strings.TrimSpace(out)
		}
		_ = bare
	}
	// remotes are servers: a and b come back as the addresses of the two repos
	addr := serveRepos(t, root)
	return work, addr + "/a.git", addr + "/b.git", headA, headB
}

func hasObject(t *testing.T, repo, sha string) bool {
	t.Helper()
	_, err := gitRun(t, repo, "cat-file", "-e", sha+"^{commit}")
	return err == nil
}

func TestFetchUsesTheBranchsRemote(t *testing.T) {
	work, a, b, headA, headB := twoRemotes(t)
	gitT(t, work, "remote", "add", "origin", a)
	gitT(t, work, "remote", "add", "second", b)
	gitT(t, work, "config", "--local", "branch.main.remote", "second")
	gitT(t, work, "config", "--local", "branch.main.merge", "refs/heads/main")
	if err := testSource(t).Fetch(context.Background(), work); err != nil {
		t.Fatal(err)
	}
	if !hasObject(t, work, headB) || hasObject(t, work, headA) {
		t.Errorf("fetched from the wrong remote: second %v, origin %v", hasObject(t, work, headB), hasObject(t, work, headA))
	}
}

func TestFetchUsesTheOnlyRemoteWhateverItIsCalled(t *testing.T) {
	work, a, _, headA, _ := twoRemotes(t)
	gitT(t, work, "remote", "add", "upstream", a)
	if err := testSource(t).Fetch(context.Background(), work); err != nil {
		t.Fatal(err)
	}
	if !hasObject(t, work, headA) {
		t.Error("nothing was fetched from the only remote")
	}
}

func TestFetchUsesOriginWhenThereAreSeveralAndNoneIsChosen(t *testing.T) {
	work, a, b, headA, headB := twoRemotes(t)
	gitT(t, work, "remote", "add", "second", b)
	gitT(t, work, "remote", "add", "origin", a)
	gitT(t, work, "checkout", "-q", "--detach")
	if err := testSource(t).Fetch(context.Background(), work); err != nil {
		t.Fatal(err)
	}
	if !hasObject(t, work, headA) || hasObject(t, work, headB) {
		t.Errorf("origin %v, second %v", hasObject(t, work, headA), hasObject(t, work, headB))
	}
}

func TestFetchWithNoClearRemoteSaysSoAndFetchesNothing(t *testing.T) {
	work, a, b, headA, headB := twoRemotes(t)
	gitT(t, work, "remote", "add", "one", a)
	gitT(t, work, "remote", "add", "two", b)
	// the branch names a remote that does not exist, or a dot: no help either
	for _, v := range []string{"", "nowhere", "."} {
		if v != "" {
			gitT(t, work, "config", "--local", "branch.main.remote", v)
		}
		err := testSource(t).Fetch(context.Background(), work)
		if v == "nowhere" { // refused earlier, by the allow-list: the branch names no remote
			if err == nil || !strings.Contains(err.Error(), "branch.main.remote") {
				t.Errorf("branch remote %q: error %v", v, err)
			}
		} else if err == nil || !strings.Contains(err.Error(), "no clear remote") {
			t.Errorf("branch remote %q: error %v", v, err)
		}
		if hasObject(t, work, headA) || hasObject(t, work, headB) {
			t.Errorf("branch remote %q: something was fetched", v)
		}
	}
}

func TestFetchNeverReadsTheRemoteNameAsAnOption(t *testing.T) {
	work, a, _, headA, _ := twoRemotes(t)
	gitT(t, work, "config", "--local", "remote.-x.url", a)
	gitT(t, work, "config", "--local", "remote.-x.fetch", "+refs/heads/*:refs/remotes/-x/*")
	// version 2: such a name is not a plain name, so the fetch is refused before git is asked
	err := testSource(t).Fetch(context.Background(), work)
	if nc := notChecked(t, err, reasonSettings); !strings.Contains(nc.Text, "remote.-x.url (not a plain name)") {
		t.Fatalf("error %v", err)
	}
	if hasObject(t, work, headA) {
		t.Error("something was fetched from a remote whose name starts with -")
	}
}

// ---- the old remotes and branches folders ----

func TestFetchRefusesTheOldRemotesAndBranchesFiles(t *testing.T) {
	for _, c := range []struct{ folder, file string }{
		{"remotes", "origin"}, {"branches", "origin"}, {"remotes", "a/b"}, {"branches", "x"},
	} {
		for _, where := range []string{"git folder", "common folder"} {
			t.Run(c.folder+"/"+c.file+" in the "+where, func(t *testing.T) {
				work, a, _, headA, _ := twoRemotes(t)
				evil := newRepo(t, filepath.Join(tempDir(t), "evil"))
				commitFile(t, evil, "evil.txt", "evil\n")
				evilHead := strings.TrimSpace(gitT(t, evil, "rev-parse", "HEAD"))
				gitT(t, work, "remote", "add", "upstream", a)
				gitT(t, work, "remote", "add", "second", a)
				text := "URL: " + filepath.ToSlash(evil) + "\nPull: refs/heads/*:refs/remotes/origin/*\n"
				if c.folder == "branches" {
					text = filepath.ToSlash(evil) + "\n"
				}
				dir := filepath.Join(work, ".git")
				if where == "common folder" {
					wt := filepath.Join(filepath.Dir(work), "wt")
					gitT(t, work, "worktree", "add", "-q", "-b", "feat", wt)
					work = wt
				}
				writeFile(t, filepath.Join(dir, c.folder, filepath.FromSlash(c.file)), text)
				err := testSource(t).Fetch(context.Background(), work)
				var refused repoSettingsError
				if !errors.As(err, &refused) || !strings.Contains(strings.Join(refused.Keys, " "), c.folder) {
					t.Fatalf("error %v", err)
				}
				if hasObject(t, work, evilHead) || hasObject(t, work, headA) {
					t.Error("something was fetched")
				}
			})
		}
	}
	// the folders may be there, as long as they hold no file
	work, a, _, headA, _ := twoRemotes(t)
	gitT(t, work, "remote", "add", "origin", a)
	os.MkdirAll(filepath.Join(work, ".git", "remotes", "sub"), 0o755)
	os.MkdirAll(filepath.Join(work, ".git", "branches"), 0o755)
	if err := testSource(t).Fetch(context.Background(), work); err != nil || !hasObject(t, work, headA) {
		t.Errorf("empty folders: error %v", err)
	}
}

func TestFetchOfTheReviewersLegacyRemoteCase(t *testing.T) {
	// no remote called origin, none for the branch, and a file for origin in .git/remotes
	work, a, b, _, _ := twoRemotes(t)
	evil := newRepo(t, filepath.Join(tempDir(t), "evil"))
	commitFile(t, evil, "evil.txt", "evil\n")
	evilHead := strings.TrimSpace(gitT(t, evil, "rev-parse", "HEAD"))
	gitT(t, work, "remote", "add", "upstream", a)
	gitT(t, work, "remote", "add", "second", b)
	writeFile(t, filepath.Join(work, ".git", "remotes", "origin"), "URL: "+filepath.ToSlash(evil)+"\nPull: refs/heads/*:refs/remotes/origin/*\n")
	// Control: plain git fetch uses the file.
	gitRun(t, work, "fetch", "--quiet")
	if !hasObject(t, work, evilHead) {
		t.Fatal("control: plain git fetch did not use .git/remotes/origin, so this proves nothing")
	}
	work2, a2, b2, _, _ := twoRemotes(t)
	evil2 := newRepo(t, filepath.Join(tempDir(t), "evil"))
	commitFile(t, evil2, "evil.txt", "evil\n")
	evilHead2 := strings.TrimSpace(gitT(t, evil2, "rev-parse", "HEAD"))
	gitT(t, work2, "remote", "add", "upstream", a2)
	gitT(t, work2, "remote", "add", "second", b2)
	writeFile(t, filepath.Join(work2, ".git", "remotes", "origin"), "URL: "+filepath.ToSlash(evil2)+"\nPull: refs/heads/*:refs/remotes/origin/*\n")
	if err := testSource(t).Fetch(context.Background(), work2); err == nil || hasObject(t, work2, evilHead2) {
		t.Errorf("error %v, evil commit fetched: %v", err, hasObject(t, work2, evilHead2))
	}
}

func TestFetchOfAHuskyRepoRunsNoHook(t *testing.T) {
	root := tempDir(t)
	origin, work := remoteAndClone(t, root)
	mk := &marks{dir: tempDir(t)}
	gitT(t, work, "config", "--local", "core.hooksPath", ".husky/_")
	for _, hook := range []string{"reference-transaction", "post-checkout", "pre-push"} {
		writeFile(t, filepath.Join(work, ".husky", "_", hook), "#!/bin/sh\n"+mk.cmd("hook-"+hook, "")+"\n")
	}
	gitT(t, work, "config", "--local", "core.editor", "code --wait")
	gitT(t, work, "config", "--local", "gc.auto", "0")
	gitT(t, work, "config", "--local", "fetch.prune", "true")
	other := filepath.Join(root, "other")
	gitT(t, root, "clone", "-q", origin, other)
	commitFile(t, other, "n.txt", "n\n")
	gitT(t, other, "push", "-q")
	head := strings.TrimSpace(gitT(t, other, "rev-parse", "HEAD"))

	if err := testSource(t).Fetch(context.Background(), work); err != nil {
		t.Fatal(err)
	}
	if !hasObject(t, work, head) {
		t.Error("nothing was fetched")
	}
	if got := mk.found(); len(got) != 0 {
		t.Fatalf("a hook of the repo ran during a fetch: %v", got)
	}

	// Control: plain git runs the hook when it fetches.
	commitFile(t, other, "m.txt", "m\n")
	gitT(t, other, "push", "-q")
	gitRun(t, work, "fetch", "--quiet")
	if len(mk.found()) == 0 {
		t.Error("control: plain git fetch did not run the hook, so the test proves nothing")
	}
}

// ---- version 2: what a fetch accepts ----

func TestFetchOfALocalRemoteIsNotStarted(t *testing.T) {
	for _, u := range []string{".git/upstream", "C:/x", "../x", "file:///C:/x", "file:///%2F/h/s/r", "//h/s/r", "c:x", `\\h\s\r`} {
		repo := newRepo(t, filepath.Join(tempDir(t), "work"))
		gitT(t, repo, "config", "--local", "remote.origin.url", u)
		g := testSource(t)
		ran := recordCommands(g)
		err := g.Fetch(context.Background(), repo)
		var refused repoSettingsError
		if !errors.As(err, &refused) || !strings.Contains(strings.Join(refused.Keys, " "), "remote.origin.url (not a server address)") {
			t.Errorf("%s: error %v", u, err)
		}
		if started(*ran, "fetch") {
			t.Errorf("%s: a fetch was started", u)
		}
	}
}

func TestFetchOfAnOddRemoteNameIsNotStarted(t *testing.T) {
	_, work := remoteAndClone(t, tempDir(t))
	gitT(t, work, "config", "--local", "remote.//127.0.0.1/s/x.url", "http://127.0.0.1:9/x.git")
	g := testSource(t)
	ran := recordCommands(g)
	err := g.Fetch(context.Background(), work)
	if nc := notChecked(t, err, reasonSettings); !strings.Contains(nc.Text, "(not a plain name)") {
		t.Errorf("error %v", err)
	}
	if started(*ran, "fetch") {
		t.Error("a fetch was started")
	}
}

func TestFetchHoldsTheSettingsFiles(t *testing.T) {
	_, work := remoteAndClone(t, tempDir(t))
	g := testSource(t)
	var during error
	g.afterHold = func() {
		during = os.WriteFile(filepath.Join(work, ".git", "config"), []byte("[core]\n\tbare = false\n"), 0o644)
	}
	if err := g.Fetch(context.Background(), work); err != nil {
		t.Fatal(err)
	}
	if during == nil {
		t.Error("the config could be written while the fetch held it")
	}
	cfg := filepath.Join(work, ".git", "config")
	data, _ := os.ReadFile(cfg)
	if err := os.WriteFile(cfg, data, 0o644); err != nil {
		t.Errorf("the config is still held after the fetch: %v", err)
	}
}

// changeBeforeHold writes config just before the hold of it starts.
type changeBeforeHold struct {
	repoFS
	file string
}

func (c *changeBeforeHold) Hold(path string) (io.Closer, error) {
	if strings.EqualFold(path, c.file) {
		os.WriteFile(path, []byte("[core]\n\tbare = false\n[user]\n\tname = changed\n"), 0o644)
	}
	return c.repoFS.Hold(path)
}

func TestFetchNoticesAChangeBeforeTheHold(t *testing.T) {
	_, work := remoteAndClone(t, tempDir(t))
	g := testSource(t)
	ran := recordCommands(g)
	g.newFS = func(r string) repoFS {
		return &changeBeforeHold{repoFS: newWinFS(r, g.cfg.Roots), file: filepath.Join(work, ".git", "config")}
	}
	err := g.Fetch(context.Background(), work)
	notChecked(t, err, reasonChanged)
	if started(*ran, "fetch") || len(*ran) != 0 {
		t.Errorf("git was started: %v", *ran)
	}
}

func TestFetchRefusesWorktreeConfigWithoutItsFile(t *testing.T) {
	_, work := remoteAndClone(t, tempDir(t))
	gitT(t, work, "config", "--local", "extensions.worktreeConfig", "true")
	g := testSource(t)
	ran := recordCommands(g)
	err := g.Fetch(context.Background(), work)
	var refused repoSettingsError
	if !errors.As(err, &refused) || !strings.Contains(strings.Join(refused.Keys, " "), "extensions.worktreeconfig (there is no config.worktree file to hold)") {
		t.Fatalf("error %v", err)
	}
	if started(*ran, "fetch") {
		t.Error("a fetch was started")
	}
	// with the file there, the fetch is held and goes ahead
	writeFile(t, filepath.Join(work, ".git", "config.worktree"), "[core]\n\tbare = false\n")
	if err := testSource(t).Fetch(context.Background(), work); err != nil {
		t.Errorf("with config.worktree: %v", err)
	}
}

// TestEveryReadingCommandOfAFetchIsForced: symbolic-ref, which picks the remote, runs with
// the same forced settings as every other reading command. The trace of git shows the
// settings that were given to each command through its environment.
func TestEveryReadingCommandOfAFetchIsForced(t *testing.T) {
	_, work := remoteAndClone(t, tempDir(t))
	file := filepath.Join(tempDir(t), "trace.json")
	t.Setenv("GIT_TRACE2_EVENT", file)
	t.Setenv("GIT_TRACE2_CONFIG_PARAMS", "safe.barerepository,core.fsmonitor,core.hookspath")
	if err := testSource(t).Fetch(context.Background(), work); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_TRACE2_EVENT", "")
	data, _ := os.ReadFile(file)
	sessions := map[string]bool{} // session ids of symbolic-ref commands
	forced := map[string]int{}
	for _, line := range strings.Split(string(data), "\n") {
		var ev struct {
			Event string   `json:"event"`
			Sid   string   `json:"sid"`
			Argv  []string `json:"argv"`
			Param string   `json:"param"`
		}
		if json.Unmarshal([]byte(line), &ev) != nil {
			continue
		}
		switch ev.Event {
		case "start":
			for _, a := range ev.Argv {
				if a == "symbolic-ref" {
					sessions[ev.Sid] = true
				}
			}
		case "def_param":
			forced[ev.Sid+" "+strings.ToLower(ev.Param)]++
		}
	}
	if len(sessions) == 0 {
		t.Fatal("symbolic-ref did not run, so the test proves nothing")
	}
	for sid := range sessions {
		for _, param := range []string{"safe.barerepository", "core.fsmonitor", "core.hookspath"} {
			if forced[sid+" "+param] == 0 {
				t.Errorf("symbolic-ref ran without %s forced", param)
			}
		}
	}
}
