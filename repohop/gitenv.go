package main

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"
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

// isRepo reports whether a setting is the repo's own. System and global are the
// user's, and command is what repohop forces itself. Any other scope counts as
// the repo's, so a scope that is not known is never trusted.
func (s setting) isRepo() bool {
	return s.Scope != "system" && s.Scope != "global" && s.Scope != "command"
}

// The read list (rule 12). A repo's own setting that is not on it makes the repo
// "not checked". Reading starts no program (the job allows one process), so what
// is left to keep out are the settings that make git open a path, or follow a
// name that git takes for a path.

// readCore are the core.* settings that a read may meet.
var readCore = setOf("repositoryformatversion", "filemode", "bare", "logallrefupdates", "symlinks", "ignorecase",
	"precomposeunicode", "autocrlf", "eol", "safecrlf", "longpaths", "compression", "loosecompression", "quotepath",
	"fscache", "untrackedcache", "preloadindex", "sparsecheckout", "sparsecheckoutcone", "commentchar", "commentstring",
	"abbrev", "checkstat", "trustctime", "ignorestat", "protectntfs", "protecthfs", "splitindex", "multipackindex",
	"commitgraph", "bigfilethreshold", "whitespace", "hidedotfiles", "sharedrepository", "warnambiguousrefs", "fsync",
	"fsyncmethod", "fsyncobjectfiles", "packedgitlimit", "packedgitwindowsize", "deltabasecachelimit", "editor", "pager",
	"sshcommand", "askpass")

// readCoreForm are core.* settings that hold a path git never uses here, because
// repohop forces them off (rule 9). Their value must still have the form of a
// plain path.
var readCoreForm = setOf("worktree", "hookspath", "fsmonitor")

var readSubmodule = setOf("url", "active", "branch", "ignore", "update", "fetchrecursesubmodules", "shallow")
var readSubmoduleTop = setOf("active", "recurse", "fetchjobs")

var readDiff = setOf("renames", "renamelimit", "algorithm", "context", "interhunkcontext", "mnemonicprefix", "noprefix",
	"srcprefix", "dstprefix", "relative", "colormoved", "colormovedws", "submodule", "ignoresubmodules", "indentheuristic",
	"wserrorhighlight", "statgraphwidth", "statnamewidth", "dirstat", "autorefreshindex", "suppressblankempty",
	"wordregex", "tool", "guitool", "external")
var readDiffDriver = setOf("xfuncname", "funcname", "binary", "wordregex", "cachetextconv", "algorithm", "textconv", "command")

// readSections are sections of which every setting is fine for a read.
var readSections = setOf("status", "index", "feature", "splitindex", "commitgraph", "sparse", "worktree",
	"user", "pull", "push", "merge", "rebase", "rerere", "init", "color", "column", "advice", "log", "blame", "format",
	"i18n", "gc", "maintenance", "pack", "fetch", "receive", "transfer", "uploadpack", "commit", "tag", "gpg",
	"credential", "http", "url", "alias", "mergetool", "difftool", "sequence", "stash", "help", "interactive", "notes",
	"grep", "clean", "checkout", "sendemail", "versionsort", "trailer", "gui", "gitg", "lfs", "gitflow", "tgit",
	"bugtraq", "svn", "svn-remote")

// readableName reports whether a subsection can be compared at all: valid UTF-8
// and no control character.
func readableName(sub string) bool { return utf8.ValidString(sub) && !hasControlByte(sub) }

// readAllowed says whether a setting is on the read list (rule 12). Names are
// compared without case. why is set when the key is refused for its value or its
// name, and empty when it is just not on the list.
func readAllowed(s setting) (why string, ok bool) {
	section, sub, variable, found := splitKey(s.Key)
	if !found {
		return "", false
	}
	if !readableName(sub) {
		return "an unreadable name", false
	}
	section, variable = strings.ToLower(section), strings.ToLower(variable)
	switch {
	case section == "extensions":
		return extensionAllowed(sub, variable, s.Value, nil)
	case section == "core":
		switch {
		case sub != "":
			return "", false
		case readCoreForm[variable]:
			if !plainForm(s.Value) {
				return "not a plain path", false
			}
			return "", true
		}
		return "", readCore[variable]
	case section == "remote" && sub == "" && strings.Count(s.Key, ".") < 2: // remote..url has an empty name
		return "", variable == "pushdefault"
	case section == "remote":
		if !plainName(sub) {
			return "not a plain name", false
		}
		return "", true
	case section == "branch" && sub != "":
		switch variable {
		case "remote", "pushremote":
			if s.Value != "." && !plainName(s.Value) {
				return "not the name of a remote", false
			}
		case "merge":
			if !refTextOK(s.Value) {
				return "not a branch name", false
			}
		}
		return "", true
	case section == "submodule" && sub == "":
		return "", readSubmoduleTop[variable]
	case section == "submodule":
		return "", readSubmodule[variable]
	case section == "diff" && sub == "":
		return "", readDiff[variable]
	case section == "diff":
		return "", readDiffDriver[variable]
	case section == "filter":
		if sub == "" || !plainName(sub) {
			return "a filter name that cannot be turned off", false
		}
		return "", true
	case section == "branch": // branch.autosetupmerge and the like
		return "", true
	}
	return "", readSections[section]
}

// notOnReadList returns the keys of the repo's own settings that are not on the
// read list, each once, in the order met, as `key` or `key (why)`. The user's
// settings, and what repohop forces, are not checked.
func notOnReadList(all []setting) []string {
	var out []string
	seen := map[string]bool{}
	for _, s := range all {
		if !s.isRepo() {
			continue
		}
		why, ok := readAllowed(s)
		if ok {
			continue
		}
		name := s.Key
		if why != "" {
			name += " (" + why + ")"
		}
		if k := strings.ToLower(name); !seen[k] {
			seen[k] = true
			out = append(out, name)
		}
	}
	return out
}

// filterVars are what makes a filter run a program, in the order they are forced.
var filterVars = []string{"clean", "smudge", "process", "required"}

// overrides lists what to force for every git command in a repo, so that the
// repo's own settings cannot make git run a program, open a bare folder or use
// a work folder of the repo's choosing.
//
//   - core.fsmonitor and core.hooksPath, always, and safe.bareRepository, so
//     that a folder with a fake .git next to HEAD, objects and refs is not read
//     as a bare repo.
//   - core.sshCommand, when the user has one. It is only a marker here, which
//     keeps gitEnv from adding its own ssh command over the user's.
//   - Every filter that is defined in any scope, the user's included, and whose
//     name is a plain name: clean, smudge and process are set to empty and
//     required to false. Not even the user's own Git LFS filter is kept:
//     git-lfs obeys settings of the repo (lfs.extension.*) that start programs,
//     and it writes into .git. A name that is not a plain name cannot be
//     forced off exactly, so a repo that has one is refused (the read list) and
//     the one-process job is what stops it.
//
// A file that uses a filter turned off this way can show as changed. That is
// better than running a program from the repo.
func overrides(all []setting) []setting {
	out := []setting{{"", "core.fsmonitor", "false"}, {"", "core.hooksPath", "NUL"}, {"", "safe.bareRepository", "explicit"}}
	if v, ok := lastUserValue(all, func(s setting) bool { return strings.EqualFold(s.Key, "core.sshCommand") }); ok {
		out = append(out, setting{"", "core.sshCommand", v})
	}
	names := map[string]bool{}
	for _, s := range all {
		if section, sub, _, ok := splitKey(s.Key); ok && strings.EqualFold(section, "filter") && plainName(sub) {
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
		if (all[i].Scope == "system" || all[i].Scope == "global") && match(all[i]) {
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
var allowedSections = setOf("user", "pull", "push", "merge", "rebase", "rerere", "init",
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
// repo's own settings (see setting.isRepo) that are not known to be harmless,
// each once, in the order met. A fetch must not run when there are any:
// settings can run a program, choose another server or proxy, or change what is
// sent there, and a setting for a specific address beats anything this program
// forces, so refusing is the only safe answer. Names are compared without case.
// Some settings are fine only with a harmless value, and then the key is
// returned with a reason in brackets:
//
//   - remote.<name>.url must be a server address, and the name a plain name.
//   - remote.<name>.promisor needs such a url, extensions.partialClone must name
//     such a remote.
//   - branch.<name>.remote must be "." or a remote that has such a url.
//   - core.hooksPath and core.fsmonitor must have the form of a plain path.
//   - submodule.<name>.update must not be a command (it starts with !).
func unsafeSettings(all []setting) []string {
	remotes := map[string]bool{} // remotes that have a url that is a server address
	for _, s := range all {
		if section, sub, variable, ok := splitKey(strings.ToLower(s.Key)); ok && section == "remote" && sub != "" && variable == "url" &&
			serverAddress(s.Value) {
			remotes[splitKeyKeep(s.Key)] = true
		}
	}
	var out []string
	seen := map[string]bool{}
	for _, s := range all {
		if !s.isRepo() {
			continue
		}
		reason, ok := fetchAllowed(s, remotes)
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

// fetchAllowed says whether a setting is on the fetch list. remotes holds the
// remotes that have a url that is a server address.
func fetchAllowed(s setting, remotes map[string]bool) (reason string, ok bool) {
	section, sub, variable, found := splitKey(s.Key)
	if !found {
		return "", false
	}
	section, variable = strings.ToLower(section), strings.ToLower(variable)
	switch {
	case section == "extensions":
		return extensionAllowed(sub, variable, s.Value, remotes)
	case allowedSections[section]:
		return "", true
	case section == "core":
		if sub != "" || !allowedCore[variable] {
			return "", false
		}
		if (variable == "hookspath" || variable == "fsmonitor") && !plainForm(s.Value) {
			return "not a plain path", false
		}
		return "", true
	case section == "filter":
		return "", sub != "" && plainName(sub) // every filter is forced off
	case section == "diff":
		if sub == "" {
			return "", readDiff[variable] && !diffPrograms[variable]
		}
		return "", diffDriverFetch[variable]
	case section == "gc":
		if sub != "" {
			return "", variable == "reflogexpire" || variable == "reflogexpireunreachable"
		}
		return "", variable != "recentobjectshook" && variable != "repackfilterto"
	case section == "gpg":
		return "", sub == "" && variable == "format"
	case section == "fetch":
		return "", sub == "" && allowedFetch[variable]
	case section == "remote" && sub == "" && strings.Count(s.Key, ".") < 2: // remote..url has an empty name
		return "", variable == "pushdefault"
	case section == "remote":
		if !plainName(sub) {
			return "not a plain name", false
		}
		if !allowedRemote[variable] {
			return "", false
		}
		switch variable {
		case "url":
			if !serverAddress(s.Value) {
				return "not a server address", false
			}
		case "promisor":
			if !remotes[sub] {
				return "a promisor remote without an address", false
			}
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

// diffDriverFetch are the diff.<driver>.* settings that a fetch may meet.
var diffDriverFetch = setOf("xfuncname", "funcname", "binary", "wordregex", "cachetextconv", "algorithm")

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
// GIT_WORK_TREE is the repo itself, so that the repo cannot choose another work
// folder, and GIT_ALLOW_PROTOCOL leaves out file. With reading set, git is also told not to write to the repo and not to fetch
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
	set("GIT_ALLOW_PROTOCOL", "git:http:https:ssh") // no file: and no ext:, for reading too
	set("GIT_WORK_TREE", repo)                      // so that core.worktree of the repo is never used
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

// extensionAllowed is the list of extensions.* settings, by name and with checked
// values, for reading and for fetching. An extension can carry a place: with
// core.repositoryformatversion=1, extensions.refStorage=files://<folder> makes
// git read HEAD and every ref from that folder, and a network path there is
// opened by every reading command. So only the values git itself uses are
// allowed: refStorage files or reftable, objectFormat and compatObjectFormat
// sha1 or sha256, three booleans, and a partial clone of a plain-named remote.
// remotes is nil for reading, and for a fetch holds the remotes that have a
// server address, one of which a partial clone must name.
func extensionAllowed(sub, variable, value string, remotes map[string]bool) (why string, ok bool) {
	if sub != "" {
		return "", false
	}
	bad := "not a value that repohop knows"
	switch variable {
	case "refstorage":
		if value == "files" || value == "reftable" {
			return "", true
		}
	case "objectformat", "compatobjectformat":
		if value == "sha1" || value == "sha256" {
			return "", true
		}
	case "worktreeconfig", "preciousobjects", "relativeworktrees":
		switch strings.ToLower(value) {
		case "", "true", "false", "yes", "no", "on", "off", "1", "0":
			return "", true
		}
	case "partialclone":
		bad = "not the name of a remote"
		if remotes == nil && plainName(value) || remotes != nil && remotes[value] {
			return "", true
		}
	default:
		return "", false
	}
	return bad, false
}
