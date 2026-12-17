package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// networkError says git was not run because a repo points to a network path.
// Reading such a path would make Windows contact that host and send it the
// user's login.
type networkError struct{ what, value string }

func (e networkError) Error() string {
	return fmt.Sprintf("%s points to a network path (%s), so git was not run on this repo", e.what, e.value)
}

// unreadableError says a file that decides where git goes could not be understood.
type unreadableError struct{ what string }

func (e unreadableError) Error() string {
	return e.what + " cannot be understood, so git was not run on this repo"
}

const (
	smallFile = 64 << 10 // a .git file, commondir, alternates
	bigFile   = 4 << 20  // a config file
	// maxAlternateDepth is how many levels of alternates are followed. Git
	// follows entries read at depth 0 to 5; one more is read here, to be safe.
	maxAlternateDepth = 6
)

// readLimited reads a file that a repo controls. A file longer than max is an
// error, because what is past the limit could not be checked.
func readLimited(path string, max int64) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return "", err
	}
	if int64(len(data)) > max {
		return "", unreadableError{filepath.Base(path) + " is too long"}
	}
	return string(data), nil
}

// resolve makes a path from a file inside base absolute, without touching it.
func resolve(base, p string) string {
	p = filepath.FromSlash(strings.TrimSpace(p))
	if filepath.IsAbs(p) || strings.HasPrefix(p, `\`) {
		return p
	}
	return filepath.Join(base, p)
}

// readlink is os.Readlink; tests replace it, because a link to a network path
// needs a privilege that a test does not have.
var readlink = os.Readlink

// reachesNetwork reports whether opening path would go through a symbolic link
// or junction that points to a network path. Only the links themselves are
// looked at: the path is never opened. It follows local links for a few hops.
func reachesNetwork(path string) bool {
	for hops := 0; hops < 16; hops++ {
		vol := filepath.VolumeName(path)
		rest := strings.TrimPrefix(path[len(vol):], `\`)
		cur, redirected := vol+`\`, false
		for _, part := range strings.Split(rest, `\`) {
			if part == "" {
				continue
			}
			next := filepath.Join(cur, part)
			st, err := os.Lstat(next)
			if err != nil {
				return false // nothing there: nothing to open
			}
			if st.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
				if tag, err := reparseTag(next); err == nil && pointsElsewhere(tag) {
					target, err := readlink(next)
					if err != nil {
						return true // a link that cannot be read is not followed
					}
					if isNetworkPath(target) {
						return true
					}
					target = resolve(cur, target)
					remainder := strings.TrimPrefix(strings.TrimPrefix(path, next), `\`)
					path = filepath.Join(target, remainder)
					redirected = true
					break
				}
			}
			cur = next
		}
		if !redirected {
			return false
		}
	}
	return true // too many links: do not go there
}

// locateGit finds the git folder of a repo and its common folder, reading only
// the .git file and the commondir file, and never a network path.
func locateGit(repo string) (gitDir, common string, err error) {
	gitPath := filepath.Join(repo, ".git")
	st, err := os.Lstat(gitPath)
	if err != nil {
		return "", "", nil // git will say what is wrong
	}
	gitDir = gitPath
	if st.Mode().IsRegular() {
		text, err := readLimited(gitPath, smallFile)
		if err != nil {
			return "", "", err
		}
		for _, line := range strings.Split(text, "\n") {
			if v, ok := strings.CutPrefix(strings.TrimSpace(line), "gitdir:"); ok {
				v = strings.TrimSpace(v)
				if isNetworkPath(v) {
					return "", "", networkError{"the .git file", v}
				}
				gitDir = resolve(repo, v)
				break
			}
		}
	}
	if isNetworkPath(gitDir) || reachesNetwork(gitDir) {
		return "", "", networkError{"the .git file", gitDir}
	}
	common = gitDir
	if text, err := readLimited(filepath.Join(gitDir, "commondir"), smallFile); err == nil {
		v := strings.TrimSpace(text)
		if isNetworkPath(v) {
			return "", "", networkError{"the commondir file", v}
		}
		common = resolve(gitDir, v)
		if isNetworkPath(common) || reachesNetwork(common) {
			return "", "", networkError{"the commondir file", common}
		}
	}
	return gitDir, common, nil
}

// checkRepoFiles reads, in Go and before git runs, what can send git to another
// place: the gitdir line of the .git file, the commondir file, the config files
// (core.worktree is read as soon as git starts, before any config command can
// be given) and the chain of objects/info/alternates. A network path in any of
// them is an error, and no network path is ever opened: each file is read only
// after the path that leads to it has been checked.
func checkRepoFiles(repo string) error {
	gitDir, common, err := locateGit(repo)
	if err != nil || gitDir == "" {
		return err
	}
	for _, dir := range uniquePaths(gitDir, common) {
		for _, name := range []string{"config", "config.worktree"} {
			text, err := readLimited(filepath.Join(dir, name), bigFile)
			if os.IsNotExist(err) {
				continue
			}
			if err != nil {
				return err
			}
			if err := scanConfig(text); err != nil {
				return wrapFile(err, name)
			}
		}
	}
	seen := map[string]bool{}
	for _, dir := range uniquePaths(common, gitDir) {
		if err := checkAlternates(filepath.Join(dir, "objects"), 0, seen); err != nil {
			return err
		}
	}
	return nil
}

func uniquePaths(paths ...string) []string {
	var out []string
	seen := map[string]bool{}
	for _, p := range paths {
		if k := strings.ToLower(filepath.Clean(p)); !seen[k] {
			seen[k] = true
			out = append(out, p)
		}
	}
	return out
}

// wrapFile adds the name of the file to what a scan of it found.
func wrapFile(err error, file string) error {
	switch e := err.(type) {
	case networkError:
		e.what += " in " + file
		return e
	case unreadableError:
		e.what += " in " + file
		return e
	}
	return err
}

// checkAlternates follows objects/info/alternates the way git does: each entry
// is an object folder, relative to the folder whose file lists it, and its own
// alternates file is read in turn. Folders already seen are skipped, which ends
// loops, and the chain stops at maxAlternateDepth.
func checkAlternates(objects string, depth int, seen map[string]bool) error {
	if depth > maxAlternateDepth {
		return nil
	}
	if reachesNetwork(objects) {
		return networkError{"objects/info/alternates", objects}
	}
	text, err := readLimited(filepath.Join(objects, "info", "alternates"), smallFile)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	for _, line := range strings.Split(text, "\n") {
		v := strings.TrimSpace(line)
		if v == "" || strings.HasPrefix(v, "#") {
			continue
		}
		if strings.HasPrefix(v, `"`) {
			if u, err := strconv.Unquote(v); err == nil {
				v = u
			}
		}
		if isNetworkPath(v) {
			return networkError{"objects/info/alternates", v}
		}
		next := resolve(objects, v)
		if isNetworkPath(next) {
			return networkError{"objects/info/alternates", next}
		}
		if key := strings.ToLower(filepath.Clean(next)); !seen[key] {
			seen[key] = true
			if err := checkAlternates(next, depth+1, seen); err != nil {
				return err
			}
		}
	}
	return nil
}

// ---- reading config files in Go ----

// scanConfig reads the text of a config file the way git does and refuses it
// when a setting that sends git somewhere is a network path: core.worktree,
// core.excludesFile, core.attributesFile, core.hooksPath, include.path and
// includeIf.*.path. It also refuses a file when one of these settings is there
// but cannot be understood. Everything else in the file is skipped.
func scanConfig(text string) error {
	text = strings.TrimPrefix(text, "\xef\xbb\xbf")
	text = strings.ReplaceAll(text, "\r\n", "\n")
	section, sub := "", ""
	i := 0
	for i < len(text) {
		c := text[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			i++
		case c == '#' || c == ';':
			i = endOfLine(text, i)
		case c == '[':
			var ok bool
			section, sub, i, ok = parseHeader(text, i)
			if !ok {
				return unreadableError{"a section header"} // what follows could hide a setting
			}
		case isLetter(c):
			start := i
			for i < len(text) && (isLetter(text[i]) || text[i] >= '0' && text[i] <= '9' || text[i] == '-') {
				i++
			}
			name := strings.ToLower(text[start:i])
			for i < len(text) && (text[i] == ' ' || text[i] == '\t') {
				i++
			}
			interesting := isPathName(section, sub, name)
			if i >= len(text) || text[i] != '=' {
				if i < len(text) && text[i] != '\n' && text[i] != '#' && text[i] != ';' {
					if interesting {
						return unreadableError{"the setting " + settingName(section, sub, name)}
					}
					i = endOfLine(text, i)
				}
				continue // a name with no value is true, not a path
			}
			i++ // the =
			value, next, ok := parseValue(text, i)
			if !ok {
				if interesting {
					return unreadableError{"the setting " + settingName(section, sub, name)}
				}
				i = endOfLine(text, i)
				continue
			}
			i = next
			if interesting && isNetworkPath(value) {
				return networkError{"the setting " + settingName(section, sub, name), value}
			}
		default:
			i = endOfLine(text, i) // not something git reads as a setting
		}
	}
	return nil
}

// settingName is the key as git writes it: section.subsection.name.
func settingName(section, sub, name string) string {
	if sub != "" {
		return section + "." + sub + "." + name
	}
	return section + "." + name
}

func isLetter(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }

// isPathName says whether section.name (with its subsection) is one of the
// settings that name a file or folder git opens on its own.
func isPathName(section, sub, name string) bool {
	switch section {
	case "core":
		return name == "worktree" || name == "excludesfile" || name == "attributesfile" || name == "hookspath"
	case "include":
		return name == "path"
	case "includeif":
		return name == "path"
	}
	return false
}

// endOfLine returns the index of the newline that ends the line holding i, or
// the length of the text. A backslash at the end continues nothing here: git
// ends a comment at the first newline, so the next line can hold a setting.
func endOfLine(text string, i int) int {
	if n := strings.IndexByte(text[i:], '\n'); n >= 0 {
		return i + n
	}
	return len(text)
}

// parseHeader reads [section], [section.sub] or [section "sub"] starting at the
// [. The section is empty for forms that are not a plain section name.
func parseHeader(text string, i int) (section, sub string, next int, ok bool) {
	i++ // the [
	start := i
	for i < len(text) && (isLetter(text[i]) || text[i] >= '0' && text[i] <= '9' || text[i] == '-' || text[i] == '.') {
		i++
	}
	name := strings.ToLower(text[start:i])
	switch {
	case i < len(text) && text[i] == ']':
		if strings.Contains(name, ".") {
			return "", "", i + 1, true // the old form of a subsection
		}
		return name, "", i + 1, true
	case i < len(text) && (text[i] == ' ' || text[i] == '\t'):
		for i < len(text) && (text[i] == ' ' || text[i] == '\t') {
			i++
		}
		if i >= len(text) || text[i] != '"' {
			return "", "", i, false
		}
		i++
		var b strings.Builder
		for i < len(text) && text[i] != '"' {
			if text[i] == '\n' {
				return "", "", i, false
			}
			if text[i] == '\\' && i+1 < len(text) {
				i++
			}
			b.WriteByte(text[i])
			i++
		}
		if i+1 >= len(text) || text[i+1] != ']' {
			return "", "", i, false
		}
		if name == "includeif" {
			return name, b.String(), i + 2, true
		}
		return "", "", i + 2, true // another section with a subsection
	}
	return "", "", i, false
}

// parseValue reads the value that follows an = the way git does: quotes, the
// escapes \\ \" \n \t \b, comments after # or ; outside quotes, and a backslash
// at the end of a line that continues it. Spaces around the value are dropped.
// ok is false when the value cannot be understood.
func parseValue(text string, i int) (value string, next int, ok bool) {
	var b strings.Builder
	quote, comment, spaces := false, false, 0
	for ; i < len(text); i++ {
		c := text[i]
		switch {
		case c == '\n':
			if quote {
				return "", i, false
			}
			return b.String(), i, true
		case comment:
			continue
		case (c == ' ' || c == '\t') && !quote:
			spaces++
			continue
		case !quote && (c == '#' || c == ';'):
			comment = true
			continue
		}
		if spaces > 0 && b.Len() > 0 {
			b.WriteString(strings.Repeat(" ", spaces))
		}
		spaces = 0
		switch c {
		case '\\':
			i++
			if i >= len(text) {
				return "", i, false
			}
			switch text[i] {
			case '\n':
			case 't':
				b.WriteByte('\t')
			case 'b':
				b.WriteByte('\b')
			case 'n':
				b.WriteByte('\n')
			case '\\', '"':
				b.WriteByte(text[i])
			default:
				return "", i, false
			}
		case '"':
			quote = !quote
		default:
			b.WriteByte(c)
		}
	}
	if quote {
		return "", i, false
	}
	return b.String(), i, true
}

// ---- the settings git reads once it has started ----

// isPathSetting says whether key is one of the settings that name a file or
// folder git reads or runs from while looking at a repo.
func isPathSetting(key string) bool {
	section, sub, variable, ok := splitKey(strings.ToLower(key))
	if !ok {
		return false
	}
	switch {
	case section == "include" && sub == "" && variable == "path":
		return true
	case section == "includeif" && variable == "path":
		return true
	case section == "core" && sub == "":
		return variable == "worktree" || variable == "excludesfile" || variable == "attributesfile" || variable == "hookspath"
	}
	return false
}

// checkSettingPaths reports the first of the repo's own settings that names a
// network path. The user's own settings are trusted.
func checkSettingPaths(all []setting) error {
	for _, s := range all {
		if !s.isUser() && isPathSetting(s.Key) && isNetworkPath(s.Value) {
			return networkError{"the setting " + strings.ToLower(s.Key), s.Value}
		}
	}
	return nil
}

// ---- submodules ----

// maxSubmodules is how many submodules of one repo are checked. More are an
// error, because they could not all be checked.
var maxSubmodules = 2000

// checkSubmodules lists the submodules of a repo with `git ls-files --stage`
// (mode 160000), which only reads the index and opens nothing inside a
// submodule, and checks the files of each one that is checked out. Status opens
// each submodule it looks at, and so follows its .git file. With
// --ignore-submodules=dirty it opens the first level only, which a test keeps
// true.
func (g *gitSource) checkSubmodules(ctx context.Context, repo string) error {
	out, err := g.git(ctx, repo, overrides(nil), true, "ls-files", "--stage", "-z")
	if err != nil {
		return err
	}
	n := 0
	for _, entry := range strings.Split(string(out), "\x00") {
		meta, path, ok := strings.Cut(entry, "\t")
		if !ok || !strings.HasPrefix(meta, "160000 ") {
			continue
		}
		if n++; n > maxSubmodules {
			return fmt.Errorf("this repo has more than %d submodules, which cannot all be checked, so git was not run on it", maxSubmodules)
		}
		sub := filepath.Join(repo, filepath.FromSlash(path))
		if reachesNetwork(sub) {
			return fmt.Errorf("submodule %s: %w", path, networkError{"the path to it", sub})
		}
		if _, err := os.Lstat(filepath.Join(sub, ".git")); err != nil {
			continue // not checked out
		}
		if err := checkRepoFiles(sub); err != nil {
			return fmt.Errorf("submodule %s: %w", path, err)
		}
	}
	return nil
}
