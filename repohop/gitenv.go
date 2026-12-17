package main

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"
)

// setting is one line of: git config --list --show-scope -z
type setting struct{ Scope, Key, Value string }

// parseSettings reads the output of `git config --list --show-scope -z`. Each
// setting is two NUL-ended fields: the scope, then the key, a newline and the
// value. A key without a value has no newline. A value may hold newlines, and a
// key such as `filter.we=ird name.clean` may hold = and spaces. A last field
// with no partner is dropped.
func parseSettings(out []byte) []setting {
	fields := strings.Split(string(out), "\x00")
	var all []setting
	for i := 0; i+1 < len(fields); i += 2 {
		key, value, _ := strings.Cut(fields[i+1], "\n")
		all = append(all, setting{Scope: fields[i], Key: key, Value: value})
	}
	return all
}

// isUser reports whether a setting comes from the user's own files, which are
// trusted. Every other scope (local, worktree, command) comes from the repo.
func (s setting) isUser() bool { return s.Scope == "system" || s.Scope == "global" }

// splitKey splits section.subsection.variable at the first and last dot.
func splitKey(key string) (section, sub, variable string, ok bool) {
	first, last := strings.Index(key, "."), strings.LastIndex(key, ".")
	if first < 0 {
		return "", "", "", false
	}
	if first == last {
		return key[:first], "", key[first+1:], true
	}
	return key[:first], key[first+1 : last], key[last+1:], true
}

// filterVars are what makes a filter run a program, in the order they are forced.
var filterVars = []string{"clean", "smudge", "process", "required"}

// overrides lists what to force for every git command in a repo, so that the
// repo's own settings cannot make git run a program.
//
//   - core.fsmonitor and core.hooksPath, always.
//   - Every filter that is defined in any scope, the user's included: clean,
//     smudge and process are set to empty and required to false. Not even the
//     user's own Git LFS filter is kept: git-lfs obeys settings of the repo
//     (lfs.extension.*) that start programs, and it writes into .git.
//   - core.sshCommand, when the user has one. It is only a marker here, which
//     keeps gitEnv from adding its own ssh command over the user's.
//
// A file that uses a filter turned off this way can show as changed. That is
// better than running a program from the repo.
func overrides(all []setting) []setting {
	out := []setting{{"", "core.fsmonitor", "false"}, {"", "core.hooksPath", "NUL"}}
	if v, ok := lastUserValue(all, func(s setting) bool { return strings.EqualFold(s.Key, "core.sshCommand") }); ok {
		out = append(out, setting{"", "core.sshCommand", v})
	}
	names := map[string]bool{}
	for _, s := range all {
		if section, sub, _, ok := splitKey(s.Key); ok && strings.EqualFold(section, "filter") && sub != "" {
			names[sub] = true
		}
	}
	sorted := make([]string, 0, len(names))
	for n := range names {
		sorted = append(sorted, n)
	}
	sort.Strings(sorted)
	for _, name := range sorted {
		for _, v := range filterVars {
			value := ""
			if v == "required" {
				value = "false"
			}
			out = append(out, setting{"", "filter." + name + "." + v, value})
		}
	}
	return out
}

// lastUserValue finds the last system or global setting that match accepts.
func lastUserValue(all []setting, match func(setting) bool) (string, bool) {
	for i := len(all) - 1; i >= 0; i-- {
		if all[i].isUser() && match(all[i]) {
			return all[i].Value, true
		}
	}
	return "", false
}

// allowedCore are the core.* settings that a repo may have for a fetch to run.
// Every setting here is one that a fetch does not use, or that is forced off
// for every git command (core.hooksPath, core.fsmonitor and every filter).
var allowedCore = setOf("hookspath", "fsmonitor", "editor", "repositoryformatversion", "filemode", "bare", "logallrefupdates", "symlinks",
	"ignorecase", "precomposeunicode", "autocrlf", "eol", "safecrlf", "longpaths", "compression", "quotepath",
	"fscache", "untrackedcache", "preloadindex", "sparsecheckout", "sparsecheckoutcone", "commentchar")

// allowedRemote are the remote.<name>.* settings that a repo may have.
var allowedRemote = setOf("url", "fetch", "pushurl", "tagopt", "prune", "prunetags", "promisor",
	"partialclonefilter", "skipdefaultupdate", "skipfetchall", "gh-resolved")

// allowedSubmodule are the submodule.<name>.* settings that a repo may have.
var allowedSubmodule = setOf("url", "active", "branch", "ignore", "update")

// allowedSections are sections of which a fetch uses nothing, so every setting
// in them is fine.
var allowedSections = setOf("user", "extensions", "pull", "push", "merge", "rebase", "rerere", "init",
	"color", "status", "log", "gui", "gitg", "blame", "maintenance")

// allowedFetch are the fetch.* settings that change how a fetch reports or checks,
// not where it goes or what runs: fetch.bundleURI, for one, names an address.
var allowedFetch = setOf("prune", "prunetags", "parallel", "writecommitgraph", "showforcedupdates", "output", "fsckobjects")

// diffPrograms are the diff settings that name a program; a fetch does not diff,
// but they are left out because a program from the repo is what is refused.
var diffPrograms = setOf("external", "tool", "guitool", "command", "textconv")

func setOf(names ...string) map[string]bool {
	m := make(map[string]bool, len(names))
	for _, n := range names {
		m[n] = true
	}
	return m
}

// unsafeSettings is the allow-list for a fetch. It returns the keys of the
// repo's own settings (any scope but system and global) that are not known to
// be harmless, each once, in the order met. A fetch must not run when there are
// any: settings can run a program, choose another server or proxy, or change
// what is sent there, and a setting for a specific address beats anything this
// program forces, so refusing is the only safe answer. Names are compared
// without case. Some settings are fine only with a harmless value, and then the
// key is returned with a reason in brackets:
//
//   - remote.<name>.url must not be a network path.
//   - branch.<name>.remote must be "." or a remote that has a url, never an address.
//   - submodule.<name>.update must not be a command (it starts with !).
func unsafeSettings(all []setting) []string {
	remotes := map[string]bool{}
	for _, s := range all {
		if section, sub, variable, ok := splitKey(strings.ToLower(s.Key)); ok && section == "remote" && sub != "" && variable == "url" {
			remotes[splitKeyKeep(s.Key)] = true
		}
	}
	var out []string
	seen := map[string]bool{}
	for _, s := range all {
		if s.isUser() {
			continue
		}
		reason, ok := settingAllowed(s, remotes)
		if ok {
			continue
		}
		name := s.Key
		if reason != "" {
			name += " (" + reason + ")"
		}
		if k := strings.ToLower(name); !seen[k] {
			seen[k] = true
			out = append(out, name)
		}
	}
	return out
}

// splitKeyKeep returns the subsection of a key, with its case.
func splitKeyKeep(key string) string {
	_, sub, _, _ := splitKey(key)
	return sub
}

func settingAllowed(s setting, remotes map[string]bool) (reason string, ok bool) {
	section, sub, variable, found := splitKey(s.Key)
	if !found {
		return "", false
	}
	section, variable = strings.ToLower(section), strings.ToLower(variable)
	switch {
	case allowedSections[section]:
		return "", true
	case section == "core":
		if sub != "" || !allowedCore[variable] {
			return "", false
		}
		if (variable == "hookspath" || variable == "fsmonitor") && isNetworkPath(s.Value) {
			return "a network path", false
		}
		return "", true
	case section == "filter":
		return "", sub != "" // every filter is forced off
	case section == "diff":
		return "", !diffPrograms[variable]
	case section == "gc":
		if sub != "" {
			return "", variable == "reflogexpire" || variable == "reflogexpireunreachable"
		}
		return "", variable != "recentobjectshook" && variable != "repackfilterto"
	case section == "gpg":
		return "", sub == "" && variable == "format"
	case section == "fetch":
		return "", sub == "" && allowedFetch[variable]
	case section == "remote" && sub == "":
		return "", variable == "pushdefault"
	case section == "remote":
		if !allowedRemote[variable] {
			return "", false
		}
		if variable == "url" && isNetworkPath(s.Value) {
			return "a network path", false
		}
		return "", true
	case section == "branch":
		if sub != "" && variable == "remote" && s.Value != "." && !remotes[s.Value] {
			return "not the name of a remote", false
		}
		return "", true
	case section == "submodule" && sub == "":
		return "", variable == "active"
	case section == "submodule":
		if !allowedSubmodule[variable] {
			return "", false
		}
		if variable == "update" && strings.HasPrefix(strings.TrimSpace(s.Value), "!") {
			return "a command", false
		}
		return "", true
	case section == "commit" || section == "tag":
		return "", sub == "" && variable == "gpgsign"
	case section == "lfs":
		return "", sub == "" && variable == "repositoryformatversion"
	}
	return "", false
}

// isNetworkPath reports whether a path or url is a network share: \\host,
// //host, or the same behind file:. Reaching one would make Windows contact that
// host, and send it the user's login.
func isNetworkPath(v string) bool {
	v = strings.ReplaceAll(strings.TrimSpace(v), `\`, "/")
	if rest, ok := cutPrefixFold(v, "file:"); ok {
		if after, ok := strings.CutPrefix(rest, "//"); ok {
			host, path, _ := strings.Cut(after, "/")
			if host != "" && !strings.EqualFold(host, "localhost") {
				return true
			}
			v = "/" + path
		} else {
			v = rest
		}
	}
	return strings.HasPrefix(v, "//")
}

func cutPrefixFold(s, prefix string) (string, bool) {
	if len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix) {
		return s[len(prefix):], true
	}
	return s, false
}

// localEnvVars is what `git rev-parse --local-env-vars` lists. It is written out
// so that no program has to be run to find it.
var localEnvVars = map[string]bool{
	"GIT_ALTERNATE_OBJECT_DIRECTORIES": true, "GIT_CONFIG": true, "GIT_CONFIG_PARAMETERS": true,
	"GIT_CONFIG_COUNT": true, "GIT_OBJECT_DIRECTORY": true, "GIT_DIR": true, "GIT_WORK_TREE": true,
	"GIT_IMPLICIT_WORK_TREE": true, "GIT_GRAFT_FILE": true, "GIT_INDEX_FILE": true,
	"GIT_NO_REPLACE_OBJECTS": true, "GIT_REPLACE_REF_BASE": true, "GIT_PREFIX": true,
	"GIT_SHALLOW_FILE": true, "GIT_COMMON_DIR": true,
}

// dropFromEnv says whether an environment variable must not reach git. Names
// are compared without case, as Windows does.
func dropFromEnv(name string) bool {
	n := strings.ToUpper(name)
	switch {
	case localEnvVars[n]:
		return true
	case strings.HasPrefix(n, "GIT_CONFIG_KEY_"), strings.HasPrefix(n, "GIT_CONFIG_VALUE_"):
		return true
	}
	return n == "GIT_ATTR_SOURCE" || n == "GIT_NAMESPACE" || n == "SSH_ASKPASS"
}

// envName returns the name part of NAME=value. The hidden entries Windows keeps
// for each drive's folder start with = and have no usable name.
func envName(entry string) string {
	if len(entry) > 0 && entry[0] == '=' {
		return ""
	}
	name, _, _ := strings.Cut(entry, "=")
	return name
}

// gitEnv builds the environment for a git command in repo, starting from base
// (which is not changed): variables that point git at some other repo or add
// settings are removed, prompts and programs that ask for a login are turned
// off, git may not look above the repo's parent folder, and force is passed as
// settings through GIT_CONFIG_COUNT, because -c cannot carry a name holding =.
// With reading set, git is also told not to write to the repo and not to fetch
// missing objects.
func gitEnv(base []string, repo string, force []setting, reading bool) []string {
	env := make([]string, 0, len(base)+16+2*len(force))
	for _, e := range base {
		if name := envName(e); name != "" && dropFromEnv(name) {
			continue
		}
		env = append(env, e)
	}
	set := func(name, value string) {
		kept := env[:0]
		for _, e := range env {
			if !strings.EqualFold(envName(e), name) {
				kept = append(kept, e)
			}
		}
		env = append(kept, name+"="+value)
	}
	get := func(name string) string {
		for _, e := range env {
			if strings.EqualFold(envName(e), name) {
				_, v, _ := strings.Cut(e, "=")
				return v
			}
		}
		return ""
	}
	userSSH := get("GIT_SSH_COMMAND") != "" || get("GIT_SSH") != ""
	for _, s := range force {
		if strings.EqualFold(s.Key, "core.sshCommand") {
			userSSH = true
		}
	}

	set("GIT_CEILING_DIRECTORIES", filepath.Dir(repo))
	set("GIT_TERMINAL_PROMPT", "0")
	set("GCM_INTERACTIVE", "never")
	set("GIT_ASKPASS", "")
	set("GIT_ALLOW_PROTOCOL", "file:git:http:https:ssh")
	set("LC_ALL", "C")
	if reading {
		set("GIT_OPTIONAL_LOCKS", "0")
		set("GIT_NO_LAZY_FETCH", "1")
	}
	if !userSSH {
		set("GIT_SSH_COMMAND", "ssh -oBatchMode=yes") // never wait for a password in a hidden console
	}
	if len(force) > 0 {
		set("GIT_CONFIG_COUNT", fmt.Sprint(len(force)))
		for i, s := range force {
			set(fmt.Sprintf("GIT_CONFIG_KEY_%d", i), s.Key)
			set(fmt.Sprintf("GIT_CONFIG_VALUE_%d", i), s.Value)
		}
	}
	return env
}
