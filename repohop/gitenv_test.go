package main

import (
	"reflect"
	"sort"
	"strings"
	"testing"
)

func TestParseSettings(t *testing.T) {
	// Format of: git config --list --show-scope -z   (scope NUL key NL value NUL)
	raw := "global\x00user.name\nA B\x00" +
		"local\x00core.note\nline one\nline two\x00" +
		"local\x00x.flag\x00" +
		"local\x00filter.we=ird name.clean\nrun it\x00" +
		"local\x00x.empty\n\x00"
	want := []setting{
		{"global", "user.name", "A B"},
		{"local", "core.note", "line one\nline two"},
		{"local", "x.flag", ""},
		{"local", "filter.we=ird name.clean", "run it"},
		{"local", "x.empty", ""},
	}
	if got := parseSettings([]byte(raw)); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q\nwant %q", got, want)
	}
	if got := parseSettings(nil); len(got) != 0 {
		t.Fatalf("empty input: %v", got)
	}
	// A truncated record (no value for the scope) is dropped, not misread.
	if got := parseSettings([]byte("local")); len(got) != 0 {
		t.Fatalf("truncated: %v", got)
	}
}

func TestParseSettingsOfRealGit(t *testing.T) {
	dir := newRepo(t, tempDir(t)+`\r`)
	gitT(t, dir, "config", "--local", "filter.we=ird name.clean", "a\nb")
	gitT(t, dir, "config", "--local", "core.fsmonitor", "false")
	out := gitT(t, dir, "config", "--list", "--show-scope", "-z")
	got := parseSettings([]byte(out))
	found := map[string]string{}
	for _, s := range got {
		if s.Scope != "local" {
			t.Errorf("scope %q for %s", s.Scope, s.Key)
		}
		found[s.Key] = s.Value
	}
	if found["filter.we=ird name.clean"] != "a\nb" || found["core.fsmonitor"] != "false" {
		t.Fatalf("found %q", found)
	}
}

func find(all []setting, key string) (string, bool) {
	for _, s := range all {
		if s.Key == key {
			return s.Value, true
		}
	}
	return "", false
}

func TestOverridesFilters(t *testing.T) {
	all := []setting{
		{"global", "filter.lfs.clean", "git-lfs clean -- %f"},
		{"global", "filter.lfs.smudge", "git-lfs smudge -- %f"},
		{"global", "filter.lfs.process", "git-lfs filter-process"},
		{"global", "filter.lfs.required", "true"},
		{"local", "filter.lfs.clean", "evil clean"},
		{"local", "filter.lfs.smudge", "evil smudge"},
		{"local", "filter.x.clean", "run-me"},
		{"local", "Filter.Y.process", "run-me"},
		{"local", "filter.we=ird name.required", "true"},
		{"system", "filter.sys.clean", "system clean"}, // the user's own, nothing from the repo
		{"local", "user.name", "someone"},
		{"worktree", "filter.w.smudge", "run-me"},
		{"command", "filter.cmd.clean", "run-me"},
	}
	got := overrides(all)
	if v, ok := find(got, "core.fsmonitor"); !ok || v != "false" {
		t.Errorf("fsmonitor: %q %v", v, ok)
	}
	if v, ok := find(got, "core.hooksPath"); !ok || v != "NUL" {
		t.Errorf("hooksPath: %q %v", v, ok)
	}
	want := map[string]string{
		// every filter is turned off, the user's own Git LFS filter too
		"filter.lfs.clean": "", "filter.lfs.smudge": "", "filter.lfs.process": "", "filter.lfs.required": "false",
		"filter.sys.clean": "", "filter.sys.smudge": "", "filter.sys.process": "", "filter.sys.required": "false",
		// a repo's own filter is emptied
		"filter.x.clean": "", "filter.x.smudge": "", "filter.x.process": "", "filter.x.required": "false",
		"filter.Y.clean": "", "filter.Y.smudge": "", "filter.Y.process": "", "filter.Y.required": "false",
		"filter.w.clean": "", "filter.w.smudge": "", "filter.w.process": "", "filter.w.required": "false",
		"filter.cmd.clean": "", "filter.cmd.smudge": "", "filter.cmd.process": "", "filter.cmd.required": "false",
	}
	for k, v := range want {
		if g, ok := find(got, k); !ok || g != v {
			t.Errorf("%s: got %q (present %v) want %q", k, g, ok, v)
		}
	}
	for _, s := range got {
		if strings.Contains(s.Key, "we=ird") {
			t.Errorf("%q was forced although it is not a plain name", s.Key)
		}
	}
	seen := map[string]bool{}
	for _, s := range got {
		if seen[s.Key] {
			t.Errorf("%s forced twice", s.Key)
		}
		seen[s.Key] = true
	}
	// Same input, same output: the order does not depend on a map.
	if again := overrides(all); !reflect.DeepEqual(again, got) {
		t.Error("overrides is not deterministic")
	}
}

func TestOverridesNoFilters(t *testing.T) {
	got := overrides([]setting{{"local", "user.name", "n"}})
	keys := []string{}
	for _, s := range got {
		keys = append(keys, s.Key)
	}
	sort.Strings(keys)
	if !reflect.DeepEqual(keys, []string{"core.fsmonitor", "core.hooksPath", "safe.bareRepository"}) {
		t.Fatalf("keys %v", keys)
	}
}

func TestOverridesKeepUsersSSHCommand(t *testing.T) {
	got := overrides([]setting{{"global", "core.sshCommand", "plink -batch"}, {"local", "core.sshCommand", "evil"}})
	if v, ok := find(got, "core.sshCommand"); !ok || v != "plink -batch" {
		t.Fatalf("sshCommand: %q %v", v, ok)
	}
	if _, ok := find(overrides([]setting{{"local", "core.sshCommand", "evil"}}), "core.sshCommand"); ok {
		t.Fatal("a repo's own sshCommand is not the user's")
	}
}

// fetchAllowedSamples are settings that the fetch list accepts with the value "x"
// (a server address for the ones that name one).
var fetchAllowedSamples = []string{
	"core.repositoryformatversion", "core.filemode", "core.bare", "core.logallrefupdates", "core.symlinks",
	"core.ignorecase", "core.precomposeunicode", "core.autocrlf", "core.eol", "core.safecrlf", "core.longpaths",
	"core.compression", "core.quotepath", "core.fscache", "core.untrackedcache", "core.preloadindex",
	"core.sparsecheckout", "core.sparsecheckoutcone", "core.commentchar",
	"remote.origin.url", "remote.origin.fetch", "remote.origin.pushurl", "remote.origin.tagopt",
	"remote.origin.prune", "remote.origin.prunetags", "remote.origin.promisor", "remote.origin.partialclonefilter",
	"remote.origin.skipdefaultupdate", "remote.origin.skipfetchall", "remote.origin.gh-resolved",
	"remote.pushdefault",
	"branch.main.remote", "branch.main.merge", "branch.main.rebase", "branch.autosetupmerge", "branch.x.description",
	"user.name", "user.email", "user.signingkey", "extensions.worktreeconfig", "extensions.objectformat",
	"pull.rebase", "push.default", "merge.ff", "merge.mine.driver", "rebase.autostash", "rerere.enabled",
	"init.defaultbranch", "color.ui", "color.diff.old", "status.showuntrackedfiles", "log.showsignature",
	"gui.encoding", "gitg.x", "submodule.libs/sub.url", "submodule.libs/sub.active", "submodule.libs/sub.branch",
	"submodule.libs/sub.ignore", "submodule.libs/sub.update", "submodule.active",
	"commit.gpgsign", "tag.gpgsign", "lfs.repositoryformatversion",
	// everyday settings that a fetch does not use, or that are forced off
	"core.hookspath", "core.fsmonitor", "core.editor", "filter.lfs.clean", "filter.lfs.process", "filter.x.required",
	"diff.algorithm", "diff.renames", "diff.astextplain.binary", "diff.x.wordregex", "diff.ignoresubmodules",
	"maintenance.auto", "maintenance.strategy", "maintenance.gc.schedule", "gc.auto", "gc.pruneexpire", "gc.reflogexpire", "gc.x.reflogexpire", "gc.autodetach",
	"gpg.format", "blame.date", "blame.ignorerevsfile",
	"fetch.prune", "fetch.prunetags", "fetch.parallel", "fetch.writecommitgraph", "fetch.showforcedupdates", "fetch.output", "fetch.fsckobjects", "Fetch.FsckObjects",
	"CORE.FileMode", "Remote.origin.URL",
}

func TestUnsafeSettingsAllowList(t *testing.T) {
	allowed := fetchAllowedSamples
	base := []setting{{"local", "remote.origin.url", "https://example.com/r.git"}}
	for _, k := range allowed {
		value := sampleValue(k)
		for _, scope := range []string{"local", "worktree", "command"} {
			if got := unsafeSettings(append(append([]setting(nil), base...), setting{scope, k, value})); len(got) != 0 {
				t.Errorf("%s in %s was refused: %v", k, scope, got)
			}
		}
	}
	// a harmless setting with an empty value is fine too
	if got := unsafeSettings([]setting{{"local", "core.filemode", ""}}); len(got) != 0 {
		t.Errorf("empty value: %v", got)
	}
}

func TestUnsafeSettingsRefusals(t *testing.T) {
	refused := []string{
		// programs
		"core.sshCommand", "core.gitProxy", "core.askPass", "core.alternateRefsCommand",
		"core.pager", "core.worktree", "core.excludesFile", "core.attributesFile",
		"credential.helper", "credential.https://example.com.helper", "credential.username",
		"remote.origin.uploadpack", "remote.origin.receivepack", "remote.origin.vcs", "hook.x.command", "hook.x.event",
		"include.path", "includeIf.gitdir:C:/x.path", "gpg.program",
		"lfs.extension.ev.clean", "lfs.url", "lfs.https://h/.access", "protocol.ext.allow", "alias.x",
		// other addresses, proxies, logins, files written
		"http.proxy", "http.sslVerify", "http.curloptResolve", "http.cookieFile", "http.saveCookies",
		"http.https://trusted.example/.curloptResolve", "http.extraHeader", "url.https://x/.insteadOf",
		"url.https://x/.pushInsteadOf", "remote.origin.proxy", "remote.origin.proxyAuthMethod",
		"remote.origin.mirror", "remote.origin.push", "fetch.fsck.badDate", "transfer.credentialsInUrl",
		"submodule.libs/sub.fetchRecurseSubmodules", "submodule.recurse", "core.compressionX", "corex.filemode",
		"credential", "x", "remote.origin", "core",
		// not in an allowed section, or not an allowed name in one
		"uploadpack.packObjectsHook", "safe.directory", "pack.threads",
		// in an allowed section, but a fetch could use them to run a program or reach another address
		"diff.external", "diff.tool", "diff.guitool", "diff.x.command", "diff.x.textconv", "gc.recentObjectsHook", "gc.repackFilterTo",
		"gpg.x.program", "gpg.ssh.defaultKeyCommand", "gpg.ssh.allowedSignersFile", "gpg.minTrustLevel",
		"fetch.bundleURI", "fetch.bundleCreationToken", "fetch.recurseSubmodules", "fetch.unpackLimit", "fetch.all", "fetch.negotiationAlgorithm",
		"fetch.followRemoteHEAD", "fetch.fsck.badDate", "fetch.fsck.skipList", "fetch.prune.x", "gc.x.y.z", "filter.clean", "filter",
		"remote.origin.mirror", "http.sslVerify",
		"lfs.repositoryformatversion2", "tag.forceSignAnnotated", "commit.template", "core.sub.filemode",
	}
	for _, k := range refused {
		for _, scope := range []string{"local", "worktree"} { // command is what repohop forces itself
			got := unsafeSettings([]setting{{scope, k, "run-me"}})
			if len(got) != 1 || !strings.HasPrefix(got[0], k) {
				t.Errorf("%s in %s: %v", k, scope, got)
			}
		}
		// the user's own settings are trusted
		for _, scope := range []string{"global", "system", "command"} {
			if got := unsafeSettings([]setting{{scope, k, "run-me"}}); len(got) != 0 {
				t.Errorf("%s from the user's own %s settings: %v", k, scope, got)
			}
		}
		// an empty value is no excuse
		if got := unsafeSettings([]setting{{"local", k, ""}}); len(got) != 1 {
			t.Errorf("%s with an empty value: %v", k, got)
		}
	}
	// each key once, in the order met, with the case git gave
	got := unsafeSettings([]setting{{"local", "core.sshCommand", "a"}, {"local", "http.proxy", "b"}, {"local", "core.sshcommand", "c"}, {"local", "core.filemode", "false"}})
	if !reflect.DeepEqual(got, []string{"core.sshCommand", "http.proxy"}) {
		t.Errorf("got %v", got)
	}
}

func TestUnsafeSettingsValues(t *testing.T) {
	remote := setting{"local", "remote.origin.url", "https://example.com/r.git"}
	for _, c := range []struct {
		name   string
		in     []setting
		refuse string // "" when fine
	}{
		{"https url", []setting{remote}, ""},
		{"scp url", []setting{{"local", "remote.origin.url", "git@example.com:me/r.git"}}, ""},
		{"drive path", []setting{{"local", "remote.origin.url", `C:\repos\r`}}, "remote.origin.url (not a server address)"},
		{"drive path, forward slashes", []setting{{"local", "remote.origin.url", `C:/repos/r`}}, "remote.origin.url (not a server address)"},
		{"relative path", []setting{{"local", "remote.origin.url", `../r`}}, "remote.origin.url (not a server address)"},
		{"file url, local", []setting{{"local", "remote.origin.url", `file:///C:/repos/r`}}, "remote.origin.url (not a server address)"},
		{"file url, localhost", []setting{{"local", "remote.origin.url", `file://localhost/C:/repos/r`}}, "remote.origin.url (not a server address)"},
		{"unc", []setting{{"local", "remote.origin.url", `\\host\share\r`}}, "remote.origin.url (not a server address)"},
		{"unc, forward", []setting{{"local", "remote.origin.url", `//host/share/r`}}, "remote.origin.url (not a server address)"},
		{"unc, device", []setting{{"local", "remote.origin.url", `\\?\UNC\host\share`}}, "remote.origin.url (not a server address)"},
		{"file url, four slashes", []setting{{"local", "remote.origin.url", `file:////host/share/r`}}, "remote.origin.url (not a server address)"},
		{"file url, host", []setting{{"local", "remote.origin.url", `file://host/share/r`}}, "remote.origin.url (not a server address)"},
		{"file url, no slashes", []setting{{"local", "remote.origin.url", `file:\\host\share`}}, "remote.origin.url (not a server address)"},
		{"file url, upper case", []setting{{"local", "remote.origin.url", `FILE:////host/x`}}, "remote.origin.url (not a server address)"},
		{"the user's own network path", []setting{{"global", "remote.origin.url", `\\host\share\r`}}, ""},
		{"branch remote is a remote", []setting{remote, {"local", "branch.main.remote", "origin"}}, ""},
		{"branch remote is dot", []setting{{"local", "branch.main.remote", "."}}, ""},
		{"branch remote is an address", []setting{remote, {"local", "branch.main.remote", "https://evil.example/r.git"}}, "branch.main.remote (not the name of a remote)"},
		{"branch remote is not defined", []setting{{"local", "branch.main.remote", "origin"}}, "branch.main.remote (not the name of a remote)"},
		{"branch remote is a path", []setting{remote, {"local", "branch.main.remote", `\\host\share`}}, "branch.main.remote (not the name of a remote)"},
		{"hooks path, local", []setting{{"local", "core.hooksPath", ".husky/_"}}, ""},
		{"hooks path, network", []setting{{"local", "core.hooksPath", `\\host\share`}}, "core.hooksPath (not a plain path)"},
		{"fsmonitor, a command", []setting{{"local", "core.fsmonitor", "run-me --now"}}, ""},
		{"fsmonitor, network", []setting{{"local", "core.fsmonitor", `//host/x/hook`}}, "core.fsmonitor (not a plain path)"},
		{"submodule update", []setting{{"local", "submodule.a.update", "merge"}}, ""},
		{"submodule update command", []setting{{"local", "submodule.a.update", "!run-me"}}, "submodule.a.update (a command)"},
		{"submodule update command, spaced", []setting{{"local", "submodule.a.update", " !run-me"}}, "submodule.a.update (a command)"},
	} {
		got := unsafeSettings(c.in)
		if c.refuse == "" && len(got) != 0 || c.refuse != "" && !reflect.DeepEqual(got, []string{c.refuse}) {
			t.Errorf("%s: got %v want %q", c.name, got, c.refuse)
		}
	}
}

func envMap(env []string) map[string]string {
	m := map[string]string{}
	for _, e := range env {
		k, v, _ := strings.Cut(e, "=")
		m[strings.ToUpper(k)] = v
	}
	return m
}

func TestGitEnv(t *testing.T) {
	base := []string{
		"GIT_DIR=x", "git_dir=y", "Git_Work_Tree=z", "GIT_INDEX_FILE=i", "GIT_COMMON_DIR=c", "GIT_CONFIG=f",
		"GIT_CONFIG_PARAMETERS='a=b'", "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=core.pager", "git_config_value_0=evil",
		"GIT_ATTR_SOURCE=s", "GIT_NAMESPACE=n", "SSH_ASKPASS=prog", "GIT_ASKPASS=prog",
		"GIT_CONFIG_GLOBAL=g", "GIT_CONFIG_NOSYSTEM=1", "PATH=p", "GIT_ALLOW_PROTOCOL=ext",
		"GIT_CEILING_DIRECTORIES=C:\\", "GIT_OPTIONAL_LOCKS=1", "GIT_SSH_COMMAND=my ssh",
	}
	force := []setting{{"", "core.fsmonitor", "false"}, {"", "filter.we=ird name.clean", ""}}
	env := gitEnv(base, `C:\a\b\repo`, force, true)
	m := envMap(env)
	for _, gone := range []string{"GIT_DIR", "GIT_INDEX_FILE", "GIT_COMMON_DIR", "GIT_CONFIG",
		"GIT_CONFIG_PARAMETERS", "GIT_ATTR_SOURCE", "GIT_NAMESPACE", "SSH_ASKPASS"} {
		if _, ok := m[gone]; ok {
			t.Errorf("%s survived", gone)
		}
	}
	for _, e := range env {
		if strings.HasPrefix(strings.ToUpper(e), "GIT_DIR=") {
			t.Errorf("GIT_DIR in some case survived: %s", e)
		}
	}
	want := map[string]string{
		"GIT_CONFIG_GLOBAL": "g", "GIT_CONFIG_NOSYSTEM": "1", "PATH": "p",
		"GIT_CEILING_DIRECTORIES": `C:\a\b`, "GIT_TERMINAL_PROMPT": "0", "GCM_INTERACTIVE": "never",
		"GIT_ASKPASS": "", "GIT_ALLOW_PROTOCOL": "git:http:https:ssh", "GIT_WORK_TREE": `C:\a\b\repo`, "LC_ALL": "C",
		"GIT_OPTIONAL_LOCKS": "0", "GIT_NO_LAZY_FETCH": "1", "GIT_SSH_COMMAND": "my ssh",
		"GIT_CONFIG_COUNT": "2", "GIT_CONFIG_KEY_0": "core.fsmonitor", "GIT_CONFIG_VALUE_0": "false",
		"GIT_CONFIG_KEY_1": "filter.we=ird name.clean", "GIT_CONFIG_VALUE_1": "",
	}
	for k, v := range want {
		if g, ok := m[k]; !ok || g != v {
			t.Errorf("%s = %q (present %v), want %q", k, g, ok, v)
		}
	}
	// Each name once: the child must not see two values.
	count := map[string]int{}
	for _, e := range env {
		k, _, _ := strings.Cut(e, "=")
		count[strings.ToUpper(k)]++
	}
	for k, n := range count {
		if n > 1 {
			t.Errorf("%s appears %d times", k, n)
		}
	}
	// GIT_ASKPASS must be there and empty, not missing.
	found := false
	for _, e := range env {
		if e == "GIT_ASKPASS=" {
			found = true
		}
	}
	if !found {
		t.Error("GIT_ASKPASS= is not in the list")
	}
}

func TestGitEnvNotReadingAndSSH(t *testing.T) {
	m := envMap(gitEnv([]string{"PATH=p", "GIT_OPTIONAL_LOCKS=1"}, `C:\r`, nil, false))
	if _, ok := m["GIT_NO_LAZY_FETCH"]; ok {
		t.Error("GIT_NO_LAZY_FETCH set when not reading")
	}
	if v := m["GIT_OPTIONAL_LOCKS"]; v == "0" {
		t.Error("GIT_OPTIONAL_LOCKS=0 forced when not reading")
	}
	if v := m["GIT_SSH_COMMAND"]; v != "ssh -oBatchMode=yes" {
		t.Errorf("default ssh: %q", v)
	}
	if v, ok := m["GIT_CONFIG_COUNT"]; ok {
		t.Errorf("GIT_CONFIG_COUNT %q with nothing to force", v)
	}
	// Not when the user chose their own ssh, in the environment or in their settings.
	if _, ok := envMap(gitEnv([]string{"GIT_SSH=plink"}, `C:\r`, nil, false))["GIT_SSH_COMMAND"]; ok {
		t.Error("GIT_SSH_COMMAND set over GIT_SSH")
	}
	force := []setting{{"global", "core.sshCommand", "plink -batch"}}
	if _, ok := envMap(gitEnv(nil, `C:\r`, force, false))["GIT_SSH_COMMAND"]; ok {
		t.Error("GIT_SSH_COMMAND set over the user's core.sshCommand")
	}
}

func TestGitEnvDoesNotChangeBase(t *testing.T) {
	base := []string{"GIT_DIR=x", "PATH=p"}
	gitEnv(base, `C:\r`, nil, true)
	if !reflect.DeepEqual(base, []string{"GIT_DIR=x", "PATH=p"}) {
		t.Fatalf("base changed: %v", base)
	}
}

// ---- version 2: the read list, the fetch list and what is forced ----

// readPass are the repo's own settings that a read must accept.
var readPass = []string{
	"core.repositoryformatversion=0", "core.filemode=false", "core.bare=false", "core.logallrefupdates=true",
	"core.symlinks=false", "core.ignorecase=true", "remote.origin.url=https://h/x", "remote.origin.url=C:/dev/x",
	"remote.origin.fetch=+refs/heads/*:refs/remotes/origin/*", "remote.origin.push=refs/heads/main",
	"branch.main.remote=origin", "branch.main.merge=refs/heads/main", "branch.feat/x.vscode-merge-base=origin/main",
	"core.hooksPath=.husky/_", "core.worktree=../../../sub", "filter.lfs.clean=git-lfs clean -- %f",
	"filter.git-crypt.required=true", "lfs.https://h/x.access=basic", "core.sshCommand=ssh -i k",
	"http.sslVerify=false", "user.name=x", "extensions.worktreeConfig=true", "diff.lfs.textconv=cat",
	"submodule.libs/a.url=https://h/a", "core.fsmonitor=false", "branch.main.remote=.", "branch.main.pushRemote=origin",
	"remote.pushdefault=origin", "branch.autosetupmerge=true", "diff.algorithm=patience", "diff.external=x",
	"core.editor=code --wait", "credential.helper=store", "url.https://h/.insteadOf=x", "extensions.partialClone=origin",
	"extensions.refStorage=files", "extensions.objectFormat=sha256",
}

// readFail are settings that a read must refuse, with the scope of the repo.
var readFail = []string{
	"diff.orderFile=x", "core.excludesFile=x", "core.attributesFile=x", "core.worktree=//h/s", `core.hooksPath=\\h\s`,
	"include.path=x", "includeIf.gitdir:x.path=y", "safe.directory=*", "trace2.eventTarget=x", "foo.bar=1",
	"remote.//h/s/x.url=https://h/x", "remote.a b.url=https://h/x", "filter..clean=x", "filter.\xff.clean=x",
	"branch.x.remote=//h/s", "branch.x.merge=refs/heads/../../x", "mailmap.file=x", "core.fsmonitor=C:x", "core.sub.filemode=1", "extensions.refStorage=files://C:/altrefs", "extensions.noop=1",
	"diff.x.orderfile=1", "protocol.ext.allow=always", "core.pager.x=1", "fsmonitor.x=y",
}

func settingsOf(scope string, lines []string) []setting {
	var all []setting
	for _, l := range lines {
		k, v, _ := strings.Cut(l, "=")
		all = append(all, setting{scope, k, v})
	}
	return all
}

func TestReadList(t *testing.T) {
	for _, l := range readPass {
		for _, scope := range []string{"local", "worktree"} {
			all := settingsOf(scope, []string{l})
			if got := notOnReadList(all); len(got) != 0 {
				t.Errorf("%s (%s) was refused: %v", l, scope, got)
			}
		}
	}
	for _, l := range readFail {
		all := settingsOf("local", []string{l})
		got := notOnReadList(all)
		if len(got) != 1 || !strings.HasPrefix(got[0], all[0].Key) {
			t.Errorf("%q was not refused as itself: %v", l, got)
		}
	}
	// the reasons
	for in, why := range map[setting]string{
		{"local", "core.worktree", "//h/s"}:          "(not a plain path)",
		{"local", "remote.a b.url", "x"}:             "(not a plain name)",
		{"local", "branch.x.remote", "//h/s"}:        "(not the name of a remote)",
		{"local", "branch.x.merge", "a/../b"}:        "(not a branch name)",
		{"local", "filter..clean", "x"}:              "(a filter name that cannot be turned off)",
		{"local", "filter.we=ird name.clean", "x"}:   "(a filter name that cannot be turned off)",
		{"local", "lfs.https://h/\x01x.access", "x"}: "(an unreadable name)",
		{"local", "lfs.https://h/\xffx.access", "x"}: "(an unreadable name)",
		{"local", "branch.\x7f.remote", "origin"}:    "(an unreadable name)",
		{"local", "includeif.gitdir:x.path", "y"}:    "",
		{"other", "core.excludesfile", "x"}:          "",
	} {
		got := notOnReadList([]setting{in})
		if len(got) != 1 || !strings.HasSuffix(got[0], why) {
			t.Errorf("%+v: %q, want the reason %q", in, got, why)
		}
	}
	// each key once, in the order met, with the case git gave
	got := notOnReadList([]setting{{"local", "Foo.bar", "1"}, {"local", "core.filemode", "x"}, {"local", "baz.q", "1"}, {"worktree", "foo.BAR", "2"}})
	if !reflect.DeepEqual(got, []string{"Foo.bar", "baz.q"}) {
		t.Errorf("got %q", got)
	}
}

func TestUserSettingsAreNotChecked(t *testing.T) {
	for _, scope := range []string{"system", "global", "command"} {
		if got := notOnReadList(settingsOf(scope, readFail)); len(got) != 0 {
			t.Errorf("%s: the read list checked the user's own settings: %v", scope, got)
		}
		if got := unsafeSettings(settingsOf(scope, readFail)); len(got) != 0 {
			t.Errorf("%s: the fetch list checked the user's own settings: %v", scope, got)
		}
	}
	// a scope that is not known counts as the repo's
	if got := notOnReadList(settingsOf("other", readFail)); len(got) != len(readFail) {
		t.Errorf("an unknown scope was trusted: %v", got)
	}
	if !(setting{Scope: "local"}).isRepo() || !(setting{Scope: "worktree"}).isRepo() || (setting{Scope: "global"}).isRepo() {
		t.Error("isRepo")
	}
}

func TestFetchListIsInsideReadList(t *testing.T) {
	remote := setting{"local", "remote.origin.url", "https://example.com/r.git"}
	check := func(k, value string) {
		t.Helper()
		all := []setting{remote, {"local", k, value}}
		if len(unsafeSettings(all)) != 0 {
			return // the fetch list refuses it: nothing to prove
		}
		if got := notOnReadList(all); len(got) != 0 {
			t.Errorf("the fetch list accepts %s=%q but the read list refuses it: %v", k, value, got)
		}
	}
	for _, k := range fetchAllowedSamples {
		check(k, sampleValue(k))
	}
	for _, l := range readPass {
		k, v, _ := strings.Cut(l, "=")
		check(k, v)
	}
	// every name the fetch list could take, with plain and odd values
	for _, k := range []string{"extensions.partialclone", "diff.x.algorithm", "diff.renames", "submodule.a.update", "gc.auto", "gc.x.reflogexpire"} {
		for _, v := range []string{"x", "origin", "", "//h/s"} {
			check(k, v)
		}
	}
}

func TestFetchRefusesLocalRemotes(t *testing.T) {
	for _, u := range []string{".git/upstream", "C:/x", "../x", "file:///C:/x", "file:///%2F/h/s/r", "//h/s/r", "c:x", `\\h\s\r`, "file://h/x", "ext::sh -c x", "-oProxyCommand=x", ""} {
		got := unsafeSettings([]setting{{"local", "remote.origin.url", u}})
		if !reflect.DeepEqual(got, []string{"remote.origin.url (not a server address)"}) {
			t.Errorf("%q: %v", u, got)
		}
	}
}

func TestFetchAcceptsServerAddresses(t *testing.T) {
	for _, u := range []string{"https://github.com/a/b", "git@github.com:a/b.git", "ssh://git@h:22/a/b"} {
		if got := unsafeSettings([]setting{{"local", "remote.origin.url", u}}); len(got) != 0 {
			t.Errorf("%q: %v", u, got)
		}
	}
}

func TestFetchRefusesOddRemoteNames(t *testing.T) {
	for _, name := range []string{"//h/s/x", `\\h\s\x`, "o\xff", "a b", "", ".x", "-x"} {
		got := unsafeSettings([]setting{{"local", "remote." + name + ".url", "https://h/x"}})
		if len(got) != 1 || !strings.HasSuffix(got[0], "(not a plain name)") {
			t.Errorf("%q: %v", name, got)
		}
	}
}

func TestFetchRefusesPromisorWithoutUrl(t *testing.T) {
	for _, u := range []string{"", "C:/x", "../x", "file:///C:/x"} {
		all := []setting{{"local", "remote.p.promisor", "true"}}
		if u != "" {
			all = append(all, setting{"local", "remote.p.url", u})
		}
		got := unsafeSettings(all)
		if !containsPrefix(got, "remote.p.promisor (a promisor remote without an address)") {
			t.Errorf("url %q: %v", u, got)
		}
	}
	ok := []setting{{"local", "remote.p.url", "https://h/x"}, {"local", "remote.p.promisor", "true"}}
	if got := unsafeSettings(ok); len(got) != 0 {
		t.Errorf("a promisor remote with an address: %v", got)
	}
}

func containsPrefix(list []string, prefix string) bool {
	for _, s := range list {
		if strings.HasPrefix(s, prefix) {
			return true
		}
	}
	return false
}

func TestFetchRefusesPartialCloneOfUnknownRemote(t *testing.T) {
	for _, v := range []string{`\\h\s\x`, "nobody", "", "//h/s"} {
		got := unsafeSettings([]setting{{"local", "remote.origin.url", "https://h/x"}, {"local", "extensions.partialClone", v}})
		if !reflect.DeepEqual(got, []string{"extensions.partialClone (not the name of a remote)"}) {
			t.Errorf("%q: %v", v, got)
		}
	}
	got := unsafeSettings([]setting{{"local", "remote.origin.url", "https://h/x"}, {"local", "extensions.partialClone", "origin"}})
	if len(got) != 0 {
		t.Errorf("a partial clone of a remote with an address: %v", got)
	}
	// a remote with a local url is not one
	got = unsafeSettings([]setting{{"local", "remote.origin.url", "C:/x"}, {"local", "extensions.partialClone", "origin"}})
	if !containsPrefix(got, "extensions.partialClone") {
		t.Errorf("a partial clone of a local remote: %v", got)
	}
}

func TestFetchListNoLongerAllowsOrderFile(t *testing.T) {
	got := unsafeSettings([]setting{{"local", "diff.orderFile", "x"}, {"local", "diff.x.orderfile", "x"}})
	if !reflect.DeepEqual(got, []string{"diff.orderFile", "diff.x.orderfile"}) {
		t.Errorf("got %v", got)
	}
	// and the diff names that a fetch could use to start a program or open a file are still refused
	for _, k := range []string{"diff.external", "diff.tool", "diff.guitool", "diff.x.command", "diff.x.textconv", "diff.x.trustexitcode"} {
		if got := unsafeSettings([]setting{{"local", k, "x"}}); len(got) != 1 {
			t.Errorf("%s: %v", k, got)
		}
	}
	for _, k := range []string{"diff.algorithm", "diff.x.xfuncname", "diff.x.funcname", "diff.x.binary", "diff.x.wordregex", "diff.x.cachetextconv", "diff.x.algorithm"} {
		if got := unsafeSettings([]setting{{"local", k, "x"}}); len(got) != 0 {
			t.Errorf("%s: %v", k, got)
		}
	}
}

func TestOverrides(t *testing.T) {
	all := []setting{
		{"global", "filter.lfs.clean", "x"}, {"local", "filter.x.clean", "y"}, {"local", "filter..clean", "z"},
		{"local", "filter.we=ird name.clean", "z"}, {"local", "filter.\xff.clean", "z"}, {"global", "core.sshCommand", "plink"},
	}
	got := overrides(all)
	var keys []string
	for _, s := range got {
		keys = append(keys, s.Key)
	}
	want := []string{"core.fsmonitor", "core.hooksPath", "safe.bareRepository", "core.sshCommand",
		"filter.lfs.clean", "filter.lfs.smudge", "filter.lfs.process", "filter.lfs.required",
		"filter.x.clean", "filter.x.smudge", "filter.x.process", "filter.x.required"}
	if !reflect.DeepEqual(keys, want) {
		t.Errorf("keys %q\nwant %q", keys, want)
	}
	if v, _ := find(got, "safe.bareRepository"); v != "explicit" {
		t.Errorf("safe.bareRepository=%q", v)
	}
	if v, _ := find(got, "filter.x.required"); v != "false" {
		t.Errorf("filter.x.required=%q", v)
	}
}

func TestFetchEnvironmentHasNoFileProtocol(t *testing.T) {
	for _, reading := range []bool{true, false} {
		m := envMap(gitEnv([]string{"GIT_ALLOW_PROTOCOL=file:ext"}, `C:\r`, nil, reading))
		if m["GIT_ALLOW_PROTOCOL"] != "git:http:https:ssh" {
			t.Errorf("reading %v: %q", reading, m["GIT_ALLOW_PROTOCOL"])
		}
		if m["GIT_WORK_TREE"] != `C:\r` {
			t.Errorf("reading %v: GIT_WORK_TREE %q", reading, m["GIT_WORK_TREE"])
		}
	}
}

// sampleValue is a value that the lists accept for the keys of fetchAllowedSamples.
func sampleValue(k string) string {
	switch {
	case k == "branch.main.remote":
		return "origin"
	case strings.HasSuffix(strings.ToLower(k), ".url"):
		return "https://example.com/r.git"
	case strings.EqualFold(k, "extensions.worktreeconfig"):
		return "true"
	case strings.EqualFold(k, "extensions.objectformat"):
		return "sha256"
	}
	return "x"
}

// ---- extensions are allowed by name, with checked values ----

func TestExtensionsAreAllowedByNameAndValue(t *testing.T) {
	remote := setting{"local", "remote.origin.url", "https://h/x"}
	pass := []string{
		"extensions.refStorage=files", "extensions.refstorage=reftable", "extensions.objectFormat=sha1", "extensions.objectformat=sha256",
		"extensions.compatObjectFormat=sha1", "extensions.compatobjectformat=sha256",
		"extensions.worktreeConfig=true", "extensions.worktreeConfig=false", "extensions.worktreeConfig=yes", "extensions.worktreeConfig=0",
		"extensions.worktreeConfig=", "extensions.preciousObjects=1", "extensions.preciousObjects=off", "extensions.relativeWorktrees=on",
		"extensions.partialClone=origin",
	}
	fail := []string{
		"extensions.refStorage=files://C:/altrefs", "extensions.refStorage=files://h/s", `extensions.refStorage=files://\\h\s`,
		"extensions.refStorage=Files", "extensions.refStorage=", "extensions.refStorage=//h/s", "extensions.refStorage=reftable:x",
		"extensions.objectFormat=x", "extensions.objectFormat=SHA1", "extensions.objectFormat=", "extensions.compatObjectFormat=md5",
		"extensions.worktreeConfig=maybe", "extensions.preciousObjects=//h", "extensions.relativeWorktrees=2",
		"extensions.partialClone=//h/s", "extensions.partialClone=a b", "extensions.partialClone=", "extensions.partialClone=-x",
		"extensions.noop=1", "extensions.submodulePathConfig=true", "extensions.anything=x", "extensions.x.refStorage=files",
	}
	for _, l := range pass {
		k, v, _ := strings.Cut(l, "=")
		all := []setting{remote, {"local", k, v}}
		if got := notOnReadList(all); len(got) != 0 {
			t.Errorf("%s was refused for reading: %v", l, got)
		}
		if got := unsafeSettings(all); len(got) != 0 {
			t.Errorf("%s was refused for fetching: %v", l, got)
		}
	}
	for _, l := range fail {
		k, v, _ := strings.Cut(l, "=")
		all := []setting{remote, {"local", k, v}}
		if got := notOnReadList(all); len(got) != 1 || !strings.HasPrefix(got[0], k) {
			t.Errorf("%s was not refused for reading: %v", l, got)
		}
		if got := unsafeSettings(all); len(got) != 1 || !strings.HasPrefix(got[0], k) {
			t.Errorf("%s was not refused for fetching: %v", l, got)
		}
		// the user's own are not checked
		if got := notOnReadList([]setting{{"global", k, v}}); len(got) != 0 {
			t.Errorf("%s from the user: %v", l, got)
		}
	}
	// a fetch also needs the partial clone to name a remote that has an address
	if got := unsafeSettings([]setting{{"local", "extensions.partialClone", "origin"}}); len(got) != 1 {
		t.Errorf("a partial clone of a remote that is not there: %v", got)
	}
}
