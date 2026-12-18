package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
)

// This file holds the trust rules of "Repo trust, version 2" (repohop/DESIGN.md)
// as plain Go over a small file-system interface, so that tests can use fakes
// and can say that nothing at some place was opened.

type entryKind int

const (
	kindMissing entryKind = iota
	kindFile
	kindFolder
	kindLink
)

type entryInfo struct {
	Kind     entryKind
	Dir      bool // for a link: it is a link to a folder
	Size     int64
	ModTime  time.Time
	Target   string // a link's stored target; "" when it could not be read
	Relative bool
}

type dirEntry struct {
	Name string
	Kind entryKind // never kindMissing
	Dir  bool
}

// linkOnWayError says a part of a path, before its last part, is a link.
type linkOnWayError struct{ Path string }

func (e linkOnWayError) Error() string { return e.Path + " is a link" }

var (
	errAbsent  = errors.New("not there")
	errTooLong = errors.New("too long to check")
	errNotFile = errors.New("not a regular file")
)

// repoFS is how the rules reach the disk. Paths are absolute. Nothing follows a link.
type repoFS interface {
	// Look says what is at path. Something missing, the last part or one before
	// it, is kindMissing with no error. A link as the last part is kindLink. A
	// link before the last part is a linkOnWayError. Any other error means it
	// could not be checked.
	Look(path string) (entryInfo, error)
	// Read gives a regular file's content. errAbsent, errTooLong, errNotFile, a
	// linkOnWayError (also when the file itself is a link), or another error.
	Read(path string, max int64) ([]byte, error)
	// Walk lists dir and everything below it, names only, with paths relative
	// to dir. It enters a folder only when visit returns true, never a link.
	// A folder that is not there gives errAbsent.
	Walk(ctx context.Context, dir string, visit func(rel string, e dirEntry) bool) error
	// Hold opens a regular file so that nobody can write, replace or rename it
	// until it is closed.
	Hold(path string) (io.Closer, error)
	// TruePath gives the path Windows knows a folder by: long names, true case,
	// links in the trusted part resolved.
	TruePath(path string) (string, error)
}

// gitPlace is where a repo's git data is, and what was read to find out.
type gitPlace struct {
	Repo           string            // the row's folder
	GitDir         string            // rule 2
	Common         string            // rule 3; the same as GitDir for an ordinary repo
	Legacy         []string          // rule 24: files under remotes\ and branches\
	walkIncomplete bool              // the walk of the work folder stopped early (checkWorkFolder)
	files          map[string]string // rule 8: path -> SHA-256 in hex, or "absent"
	index          indexStamp        // rule 19
}

type indexStamp struct {
	Taken   bool // stampIndex was called; changed compares the index only then
	Present bool
	Size    int64
	ModTime time.Time
}

const (
	smallFileLimit  = 64 << 10 // a .git file, commondir, alternates
	configFileLimit = 4 << 20
)

const (
	linkSentence      = "%s is a link, and repohop does not follow links inside a repo"
	notUsableSentence = "%s is not a usable git folder"
)

func refuse(r reason, format string, args ...any) notCheckedError {
	return notCheckedError{Reason: r, Text: fmt.Sprintf(format, args...)}
}

// refuseFor turns an error from repoFS into a refusal: a link on the way gives
// reason link, and anything else reason gitFolder, because a file that cannot be
// looked at cannot be trusted. Only "not there" is ever taken for absent, and
// callers decide that before they get here.
func refuseFor(err error, path string) notCheckedError {
	var onWay linkOnWayError
	if errors.As(err, &onWay) {
		return refuse(reasonLink, linkSentence, cutText(onWay.Path))
	}
	var nc notCheckedError
	if errors.As(err, &nc) {
		return nc
	}
	return refuse(reasonGitFolder, "%s could not be checked: %v", cutText(path), err)
}

// showPath is path relative to repo when it is inside it, else as it is.
func showPath(repo, path string) string {
	if repo != "" && len(path) > len(repo) && strings.EqualFold(path[:len(repo)], repo) && path[len(repo)] == '\\' {
		return path[len(repo)+1:]
	}
	return path
}

// fingerprint is the SHA-256 of what was read, in hex.
func fingerprint(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

const absent = "absent"

// read reads a file for the rules and keeps its fingerprint (rule 8). A file that
// is not there is kept as "absent", and errAbsent comes back.
func (p *gitPlace) read(fs repoFS, path string, max int64) ([]byte, error) {
	data, err := fs.Read(path, max)
	switch {
	case err == nil:
		p.files[path] = fingerprint(data)
	case errors.Is(err, errAbsent):
		p.files[path] = absent
	}
	return data, err
}

// needKind looks at path and wants it to be of one kind. A link is reason link,
// any other kind is reason gitFolder.
func needKind(fs repoFS, repo, path string, want entryKind) error {
	info, err := fs.Look(path)
	if err != nil {
		return refuseFor(err, path)
	}
	switch info.Kind {
	case want:
		return nil
	case kindLink:
		return refuse(reasonLink, linkSentence, cutText(showPath(repo, path)))
	}
	return refuse(reasonGitFolder, notUsableSentence, cutText(showPath(repo, path)))
}

// pathFromFile makes the text a repo's file holds into a path, as in rule P. The
// refusal names the file.
func pathFromFile(repo, file, base, text string) (string, error) {
	path, err := plainPath(base, text)
	if err != nil {
		return "", refuse(reasonPath, "%s names a path that is not a plain local path: %s", cutText(showPath(repo, file)), cutText(text))
	}
	return path, nil
}

func trimLineEnds(s string) string { return strings.TrimRight(s, "\r\n") }

// findGitFolders is rules 1 to 3: where the git folder and the common folder
// are, found by reading only what git reads to find out, through no-link opens.
func findGitFolders(fs repoFS, repo string) (*gitPlace, error) {
	p := &gitPlace{Repo: repo, files: map[string]string{}}
	dotGit := repo + `\.git`
	info, err := fs.Look(dotGit)
	if err != nil {
		return nil, refuseFor(err, dotGit)
	}
	switch info.Kind {
	case kindFolder:
		p.GitDir = dotGit
	case kindFile:
		data, err := p.read(fs, dotGit, smallFileLimit)
		if err != nil {
			return nil, refuseFor(err, dotGit)
		}
		const start = "gitdir: "
		text, ok := strings.CutPrefix(trimLineEnds(string(data)), start)
		if !ok || text == "" {
			return nil, refuse(reasonGitFolder, notUsableSentence, cutText(showPath(repo, dotGit)))
		}
		if p.GitDir, err = pathFromFile(repo, dotGit, repo, text); err != nil {
			return nil, err
		}
	case kindLink:
		return nil, refuse(reasonLink, linkSentence, cutText(showPath(repo, dotGit)))
	default:
		return nil, refuse(reasonGitFolder, notUsableSentence, cutText(showPath(repo, dotGit)))
	}
	if err := needKind(fs, repo, p.GitDir, kindFolder); err != nil {
		return nil, err
	}
	if err := needKind(fs, repo, p.GitDir+`\HEAD`, kindFile); err != nil {
		return nil, err
	}
	p.Common = p.GitDir
	commondir := p.GitDir + `\commondir`
	info, err = fs.Look(commondir)
	if err != nil {
		return nil, refuseFor(err, commondir)
	}
	switch info.Kind {
	case kindMissing:
		p.files[commondir] = absent
	case kindFile:
		data, err := p.read(fs, commondir, smallFileLimit)
		if err != nil {
			return nil, refuseFor(err, commondir)
		}
		text := trimLineEnds(string(data))
		if text == "" {
			return nil, refuse(reasonGitFolder, notUsableSentence, cutText(showPath(repo, commondir)))
		}
		if p.Common, err = pathFromFile(repo, commondir, p.GitDir, text); err != nil {
			return nil, err
		}
	case kindLink:
		return nil, refuse(reasonLink, linkSentence, cutText(showPath(repo, commondir)))
	default:
		return nil, refuse(reasonGitFolder, notUsableSentence, cutText(showPath(repo, commondir)))
	}
	for _, path := range []string{p.Common, p.Common + `\objects`, p.Common + `\refs`} {
		if err := needKind(fs, repo, path, kindFolder); err != nil {
			return nil, err
		}
	}
	return p, nil
}

// checkRootFiles is rule 7: files git reads from the work folder's top that must
// not be links.
func checkRootFiles(fs repoFS, repo string) error {
	for _, name := range []string{".gitmodules", ".gitattributes", ".gitignore"} {
		info, err := fs.Look(repo + `\` + name)
		if err != nil {
			return refuseFor(err, repo+`\`+name)
		}
		if info.Kind == kindLink {
			return refuse(reasonLink, linkSentence, name)
		}
	}
	return nil
}

// checkSettingsFiles is rule 6: config must exist and, with config.worktree when
// it is there, may not hold the bytes of an include. Git follows an include as
// soon as it starts, so this is the only moment that works.
func checkSettingsFiles(fs repoFS, p *gitPlace) error {
	for _, c := range []struct {
		path    string
		needed  bool
		display string
	}{
		{p.Common + `\config`, true, "config"},
		{p.GitDir + `\config.worktree`, false, "config.worktree"},
	} {
		data, err := p.read(fs, c.path, configFileLimit)
		switch {
		case errors.Is(err, errAbsent) && !c.needed:
			continue
		case errors.Is(err, errAbsent):
			return refuse(reasonGitFolder, notUsableSentence, cutText(showPath(p.Repo, c.path)))
		case err != nil:
			return refuseFor(err, c.path)
		}
		if hasIncludeBytes(data) {
			return refuse(reasonInclude, "%s includes other settings files", cutText(showPath(p.Repo, c.path)))
		}
	}
	return nil
}

// hasIncludeBytes reports whether data holds "[include", compared without case.
// Every spelling of an include section that git accepts has these bytes in it,
// which is what TestIncludeSpellingsGitAccepts keeps true.
func hasIncludeBytes(data []byte) bool {
	const word = "include"
	for i := 0; i+1+len(word) <= len(data); i++ {
		if data[i] != '[' {
			continue
		}
		j := 0
		for j < len(word) && data[i+1+j]|0x20 == word[j] {
			j++
		}
		if j == len(word) {
			return true
		}
	}
	return false
}

// ---- the git folders and alternates (rules 4 and 5) ----

// maxGitEntries is how many entries the git folders and the alternates may hold
// together. It is a variable so that tests can lower it.
var maxGitEntries = 500000

// isInside reports whether path is root or below it, by whole parts, without case.
func isInside(path, root string) bool {
	root = strings.TrimRight(root, `\`)
	return strings.EqualFold(path, root) ||
		len(path) > len(root) && strings.EqualFold(path[:len(root)], root) && path[len(root)] == '\\'
}

// withCommas writes n as 500,000.
func withCommas(n int) string {
	s := fmt.Sprint(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

func tooBigGit() notCheckedError {
	return refuse(reasonTooBig, "the git folder has more than %s entries, which is too many to check", withCommas(maxGitEntries))
}

// oldRemoteFolders are the git folders in which git still reads files that name a
// remote. The settings check never sees them.
var oldRemoteFolders = []string{"remotes", "branches"}

func (p *gitPlace) noteLegacy(dir, rel string) {
	abs := dir + `\` + rel
	for _, base := range []string{p.Common, p.GitDir} {
		for _, folder := range oldRemoteFolders {
			if isInside(abs, base+`\`+folder) {
				name := strings.ReplaceAll(abs[len(base)+1:], `\`, "/") + " (an old way to name a remote)"
				for _, have := range p.Legacy {
					if strings.EqualFold(have, name) {
						return
					}
				}
				p.Legacy = append(p.Legacy, name)
				return
			}
		}
	}
}

// walkFolder walks one folder by names, entering no link. Every entry counts
// against left. With legacy set, files in remotes and branches are noted.
func walkFolder(ctx context.Context, fs repoFS, p *gitPlace, dir string, left *int, legacy bool) error {
	wctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var problem error
	stop := func(err error) bool {
		if problem == nil {
			problem = err
			cancel()
		}
		return false
	}
	err := fs.Walk(wctx, dir, func(rel string, e dirEntry) bool {
		if problem != nil {
			return false
		}
		if *left--; *left < 0 {
			return stop(tooBigGit())
		}
		if e.Kind == kindLink {
			return stop(refuse(reasonLink, linkSentence, cutText(showPath(p.Repo, dir+`\`+rel))))
		}
		if legacy && e.Kind == kindFile {
			p.noteLegacy(dir, rel)
		}
		return e.Kind == kindFolder
	})
	switch {
	case problem != nil:
		return problem
	case ctx.Err() != nil:
		return ctx.Err()
	case err != nil:
		return refuseFor(err, dir)
	}
	return nil
}

// walkGitFolders is rules 4 and 5: the common folder, the git folder when it is
// not inside it, and the chain of alternates are walked by names, and nothing in
// them may be a link. All of them share one budget.
func walkGitFolders(ctx context.Context, fs repoFS, p *gitPlace) error {
	left := maxGitEntries
	dirs := []string{p.Common}
	if !isInside(p.GitDir, p.Common) {
		dirs = append(dirs, p.GitDir)
	}
	for _, dir := range dirs {
		if err := walkFolder(ctx, fs, p, dir, &left, true); err != nil {
			return err
		}
	}
	objects := p.Common + `\objects`
	return walkAlternates(ctx, fs, p, objects, 0, map[string]bool{strings.ToLower(objects): true}, &left)
}

// alternatesDepth is the last level of alternates that is read. Git follows
// entries read at depth 0 to 5; one more is read here, to be safe.
const alternatesDepth = 6

// walkAlternates reads objects\info\alternates, and walks every folder it names
// the way rule 4 does, then reads that folder's own alternates, six levels deep.
// A line is a path as the file holds it: nothing is trimmed and a quoted line is
// refused, so that there is no quoting to get wrong. A folder that is not there
// is skipped, as git does.
func walkAlternates(ctx context.Context, fs repoFS, p *gitPlace, objects string, depth int, seen map[string]bool, left *int) error {
	if depth > alternatesDepth {
		return nil
	}
	file := objects + `\info\alternates`
	data, err := p.read(fs, file, smallFileLimit)
	switch {
	case errors.Is(err, errAbsent):
		return nil
	case err != nil:
		return refuseFor(err, file)
	}
	for _, line := range strings.Split(string(data), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, `"`) {
			return refuse(reasonPath, "%s names a path that is not a plain local path: %s", cutText(showPath(p.Repo, file)), cutText(line))
		}
		dir, err := pathFromFile(p.Repo, file, objects, line)
		if err != nil {
			return err
		}
		key := strings.ToLower(dir)
		if seen[key] {
			continue
		}
		seen[key] = true
		info, err := fs.Look(dir)
		if err != nil {
			return refuseFor(err, dir)
		}
		switch info.Kind {
		case kindLink:
			return refuse(reasonLink, linkSentence, cutText(showPath(p.Repo, dir)))
		case kindFolder:
		default:
			continue // not there, or not a folder: git skips it
		}
		if err := walkFolder(ctx, fs, p, dir, left, false); err != nil {
			return err
		}
		if err := walkAlternates(ctx, fs, p, dir, depth+1, seen, left); err != nil {
			return err
		}
	}
	return nil
}

// checkGitData is rules 1 to 6 for one git folder, in the order 1, 2, 3, 6, 4, 5:
// the settings files are looked at before the long walk, because an include is
// followed the moment git starts.
func checkGitData(ctx context.Context, fs repoFS, folder string) (*gitPlace, error) {
	p, err := findGitFolders(fs, folder)
	if err != nil {
		return nil, err
	}
	if err := checkSettingsFiles(fs, p); err != nil {
		return nil, err
	}
	if err := walkGitFolders(ctx, fs, p); err != nil {
		return nil, err
	}
	return p, nil
}

// checkBeforeGit is everything that must hold before any git command runs in a
// repo: rules 1 to 6, then rule 7.
func checkBeforeGit(ctx context.Context, fs repoFS, repo string) (*gitPlace, error) {
	if err := checkRepoFolderName(repo); err != nil {
		return nil, err
	}
	p, err := checkGitData(ctx, fs, repo)
	if err != nil {
		return nil, err
	}
	if err := checkRootFiles(fs, repo); err != nil {
		return nil, err
	}
	return p, nil
}

// stampIndex keeps whether the index is there, its size and its date, so that
// changed can tell that it moved while git was reading it.
func (p *gitPlace) stampIndex(fs repoFS) error {
	st, err := indexNow(fs, p)
	if err != nil {
		return err
	}
	p.index = st
	return nil
}

func indexNow(fs repoFS, p *gitPlace) (indexStamp, error) {
	path := p.GitDir + `\index`
	info, err := fs.Look(path)
	if err != nil {
		return indexStamp{}, refuseFor(err, path)
	}
	switch info.Kind {
	case kindMissing:
		return indexStamp{Taken: true}, nil
	case kindFile:
		return indexStamp{Taken: true, Present: true, Size: info.Size, ModTime: info.ModTime}, nil
	case kindLink:
		return indexStamp{}, refuse(reasonLink, linkSentence, cutText(showPath(p.Repo, path)))
	}
	return indexStamp{}, refuse(reasonGitFolder, notUsableSentence, cutText(showPath(p.Repo, path)))
}

// changed is rule 19: it reads every file of rule 8 again and, when the index was
// stamped, looks at the index again. Any difference is true.
func (p *gitPlace) changed(fs repoFS) (bool, error) {
	for path, was := range p.files {
		data, err := fs.Read(path, configFileLimit)
		now := ""
		switch {
		case err == nil:
			now = fingerprint(data)
		case errors.Is(err, errAbsent):
			now = absent
		case errors.Is(err, errTooLong):
			return true, nil
		default:
			return false, refuseFor(err, path)
		}
		if now != was {
			return true, nil
		}
	}
	if p.index.Taken {
		now, err := indexNow(fs, p)
		if err != nil {
			return false, err
		}
		if now.Present != p.index.Present || now.Size != p.index.Size || !now.ModTime.Equal(p.index.ModTime) {
			return true, nil
		}
	}
	return false, nil
}

// ---- the index and submodules (rules 14 and 15) ----

type indexEntry struct{ Mode, Name string }

// parseIndex reads `git ls-files --stage -z`: records "<mode> <id> <stage>\t<name>",
// each ended by a NUL. The name is everything after the first tab.
func parseIndex(out []byte) ([]indexEntry, error) {
	var es []indexEntry
	records := strings.Split(string(out), "\x00")
	for i, rec := range records {
		if rec == "" && i == len(records)-1 {
			continue
		}
		meta, name, ok := strings.Cut(rec, "\t")
		mode, _, _ := strings.Cut(meta, " ")
		if !ok || len(mode) != 6 || strings.Trim(mode, "01234567") != "" {
			return nil, fmt.Errorf("git gave an unreadable index record: %s", cutText(rec))
		}
		es = append(es, indexEntry{Mode: mode, Name: name})
	}
	return es, nil
}

// checkIndexNames is rule 14: every name in the index must be a plain relative
// name. A name outside the repo, or one that Windows cannot hold, would make git
// look at a place that the repo does not own.
func checkIndexNames(es []indexEntry) error {
	for _, e := range es {
		if !indexNameOK(e.Mode, e.Name) {
			return refuse(reasonIndexName, "the index names a file outside the repo, or one Windows cannot hold: %s", cutText(e.Name))
		}
	}
	return nil
}

// maxSubmodules is how many submodules of one repo are checked. More are refused,
// because they could not all be checked. It is a variable so that tests can lower it.
var maxSubmodules = 2000

// checkSubmoduleFolders is rule 15: every submodule that is checked out gets
// rules 1 to 6 for its own folder, because status opens it and follows its .git
// file. The files that were read are added to p, for rule 19.
func checkSubmoduleFolders(ctx context.Context, fs repoFS, p *gitPlace, es []indexEntry) error {
	n := 0
	for _, e := range es {
		if e.Mode != "160000" {
			continue
		}
		if n++; n > maxSubmodules {
			return refuse(reasonTooBig, "this repo has more than %d submodules, which is too many to check", maxSubmodules)
		}
	}
	for _, e := range es {
		if e.Mode != "160000" {
			continue
		}
		dir := p.Repo + `\` + strings.ReplaceAll(e.Name, "/", `\`)
		info, err := fs.Look(dir + `\.git`)
		if err == nil && info.Kind == kindMissing {
			continue // not checked out
		}
		var sub *gitPlace
		if err == nil {
			sub, err = checkGitData(ctx, fs, dir)
		}
		if err != nil {
			var nc notCheckedError
			if errors.As(err, &nc) {
				return notCheckedError{Reason: nc.Reason, Text: "submodule " + cutText(e.Name) + ": " + nc.Text}
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			nc = refuseFor(err, dir)
			return notCheckedError{Reason: nc.Reason, Text: "submodule " + cutText(e.Name) + ": " + nc.Text}
		}
		for path, sum := range sub.files {
			p.files[path] = sum
		}
		p.Legacy = append(p.Legacy, sub.Legacy...)
	}
	return nil
}

// ---- the work folder and new files (rules 16 and 17) ----

// maxWorkEntries is how many files and folders the work folder may hold before
// new files are not counted. It is a variable so that tests can lower it.
var maxWorkEntries = 300000

// checkWorkFolder decides whether git may look for new files. To count them git
// walks the work folder, and reads any .git it meets in a new folder, so this
// walks it first, by names, entering no link and no .git folder. A refusal is the
// error. note is "" when new files can be counted, and otherwise says why not: a
// link that leads out of the repo, too many entries, or a part that could not be
// read.
func checkWorkFolder(ctx context.Context, fs repoFS, p *gitPlace) (note string, err error) {
	wctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var problem error
	over := false
	left := maxWorkEntries
	// The folders the walk went into. A link to a folder is only fine when it leads into one of
	// them: git follows a junction, and a .git folder is one the walk never enters.
	entered := map[string]bool{strings.ToLower(p.Repo): true}
	type folderLink struct{ rel, target string }
	var links []folderLink
	setNote := func(s string) {
		if note == "" {
			note = s
		}
	}
	stop := func(err error) bool {
		if problem == nil {
			problem = err
			cancel()
		}
		return false
	}
	werr := fs.Walk(wctx, p.Repo, func(rel string, e dirEntry) bool {
		if problem != nil || over {
			return false
		}
		if strings.EqualFold(e.Name, ".git") {
			if strings.EqualFold(rel, ".git") {
				return false // the repo's own, already checked
			}
			dir := p.Repo
			if i := strings.LastIndex(rel, `\`); i >= 0 {
				dir = p.Repo + `\` + rel[:i]
			}
			if err := nestedGit(fs, p.Repo, dir, p.files); err != nil {
				return stop(err)
			}
			return false
		}
		if left--; left < 0 {
			over = true
			setNote(fmt.Sprintf("this repo has more than %s files and folders", withCommas(maxWorkEntries)))
			cancel()
			return false
		}
		if e.Kind == kindLink {
			path := p.Repo + `\` + rel
			info, err := fs.Look(path)
			if err != nil {
				return stop(refuseFor(err, path))
			}
			if info.Kind != kindLink { // it changed since it was listed
				return stop(refuse(reasonChanged, "the repo changed while it was being read; press r to read it again"))
			}
			out, err := linkLeadsOut(p.Repo, path, info)
			if err != nil {
				return stop(err)
			}
			if out {
				setNote(cutText(rel) + " is a link that leads out of this repo")
			} else if info.Dir {
				if target, err := linkTarget(p.Repo, path, info); err == nil {
					links = append(links, folderLink{rel, target})
				}
			}
			return false
		}
		if e.Kind == kindFolder {
			entered[strings.ToLower(p.Repo+`\`+rel)] = true
			return true
		}
		return false
	})
	if problem == nil {
		for _, l := range links {
			if !leadsIntoWalked(fs, p.Repo, l.target, entered) {
				setNote(cutText(l.rel) + " is a link that leads out of this repo")
			}
		}
	}
	switch {
	case problem != nil:
		return "", problem
	case over:
		p.walkIncomplete = true
		return note, nil
	case ctx.Err() != nil:
		return "", ctx.Err()
	case werr != nil:
		var onWay linkOnWayError
		if errors.As(werr, &onWay) {
			return "", refuseFor(werr, p.Repo)
		}
		p.walkIncomplete = true
		setNote(fmt.Sprintf("%s could not be read: %v", cutText(showPath(p.Repo, p.Repo)), werr))
	}
	return note, nil
}

// checkNestedGit looks at what git would look at in a folder of the work tree
// that has a .git, and at nothing more: when git finds a .git file it follows
// its gitdir line, and when it finds a .git folder it probes HEAD, objects and
// refs, and a commondir. Something missing or incomplete is fine, because git
// then takes the folder for an ordinary one.
func checkNestedGit(fs repoFS, repo, dir string) error { return nestedGit(fs, repo, dir, nil) }

// nestedGit is checkNestedGit that also keeps a fingerprint of the .git file and of
// commondir in files (rule 8), when it is not nil, so that rule 19 notices a swap.
func nestedGit(fs repoFS, repo, dir string, files map[string]string) error {
	keep := func(path string, data []byte, err error) {
		switch {
		case files == nil:
		case err == nil:
			files[path] = fingerprint(data)
		case errors.Is(err, errAbsent):
			files[path] = absent
		}
	}
	dotGit := dir + `\.git`
	info, err := fs.Look(dotGit)
	if err != nil {
		return refuseFor(err, dotGit)
	}
	nested := dotGit
	switch info.Kind {
	case kindMissing:
		return nil
	case kindLink:
		return refuse(reasonLink, linkSentence, cutText(showPath(repo, dotGit)))
	case kindFile:
		data, err := fs.Read(dotGit, smallFileLimit)
		keep(dotGit, data, err)
		switch {
		case errors.Is(err, errAbsent):
			return nil
		case err != nil:
			return refuseFor(err, dotGit)
		}
		text, ok := strings.CutPrefix(trimLineEnds(string(data)), "gitdir: ")
		if !ok {
			return nil // not a repo to git
		}
		if nested, err = pathFromFile(repo, dotGit, dir, text); err != nil {
			return err
		}
	}
	info, err = fs.Look(nested)
	if err != nil {
		return refuseFor(err, nested)
	}
	switch info.Kind {
	case kindLink:
		return refuse(reasonLink, linkSentence, cutText(showPath(repo, nested)))
	case kindFolder:
	default:
		return nil
	}
	for _, name := range []string{"HEAD", "commondir", "objects", "refs"} {
		if err := notLink(fs, repo, nested+`\`+name); err != nil {
			return err
		}
	}
	commondir := nested + `\commondir`
	data, err := fs.Read(commondir, smallFileLimit)
	keep(commondir, data, err)
	switch {
	case errors.Is(err, errAbsent), errors.Is(err, errNotFile):
		return nil
	case err != nil:
		return refuseFor(err, commondir)
	}
	common, err := pathFromFile(repo, commondir, nested, trimLineEnds(string(data)))
	if err != nil {
		return err
	}
	for _, path := range []string{common, common + `\objects`, common + `\refs`} {
		if err := notLink(fs, repo, path); err != nil {
			return err
		}
	}
	return nil
}

// notLink refuses a path that is a link, or has one on the way. Anything else,
// missing included, is fine.
func notLink(fs repoFS, repo, path string) error {
	info, err := fs.Look(path)
	if err != nil {
		return refuseFor(err, path)
	}
	if info.Kind == kindLink {
		return refuse(reasonLink, linkSentence, cutText(showPath(repo, path)))
	}
	return nil
}

// linkLeadsOut reads a link's stored target. out is true when it is a link to a
// folder that is outside repo. A target that is not a relative path or a drive
// path (\??\X:\...) cannot be judged: \??\UNC\, \Device\, \??\Volume{ and
// \GLOBAL??\ are all refused, and so is a target that could not be read.
func linkLeadsOut(repo, linkPath string, e entryInfo) (out bool, err error) {
	target, err := linkTarget(repo, linkPath, e)
	if err != nil {
		return false, err
	}
	if !e.Dir {
		return false, nil
	}
	return !isInside(target, repo), nil
}

// checkRepoFolderName refuses a repo whose path has a part that ends in a dot
// or a space, or names a device. The no-link walk opens such a name as written,
// but git and the search for repos follow the Windows rules, which drop the dot
// or the space and land in another folder. A check of one folder and a run in
// another is what this must never allow, so nothing is opened for such a repo.
func checkRepoFolderName(repo string) error {
	rest := repo
	if len(rest) >= 3 && rest[1] == ':' {
		rest = rest[3:]
	}
	for _, part := range strings.Split(rest, `\`) {
		if part != "" && (endsInDotOrSpace(part) || isDeviceName(part)) {
			return refuse(reasonPath, "%s names a path that is not a plain local path: %s", cutText(repo), cutText(part))
		}
	}
	return nil
}

// leadsIntoWalked reports whether a link to a folder leads into a folder that the
// walk of the work folder went into, so that everything git can reach through it
// was looked at. A link into a .git folder does not: the walk never enters one,
// and git follows a .git file behind a junction. Names are compared as Windows
// knows them (long, in true letter case), so a short name such as GIT~1 or
// another letter case cannot get past it. When the target cannot be looked at, it
// does not lead into a walked folder.
func leadsIntoWalked(fs repoFS, repo, target string, entered map[string]bool) bool {
	if entered[strings.ToLower(target)] {
		return true
	}
	trueRepo, err := fs.TruePath(repo)
	if err != nil {
		return false
	}
	trueTarget, err := fs.TruePath(target)
	if err != nil || !isInside(trueTarget, trueRepo) {
		return false
	}
	key := repo
	if rest := strings.TrimLeft(trueTarget[len(strings.TrimRight(trueRepo, `\`)):], `\`); rest != "" {
		key = repo + `\` + rest
	}
	return entered[strings.ToLower(key)]
}

// linkTarget is the place a link points to, as a drive path, when its stored
// target is one that can be judged (see linkLeadsOut).
func linkTarget(repo, linkPath string, e entryInfo) (string, error) {
	bad := func() (string, error) {
		return "", refuse(reasonLink, "%s is a link to a place that cannot be checked", cutText(showPath(repo, linkPath)))
	}
	if e.Target == "" {
		return bad()
	}
	folder := linkPath
	if i := strings.LastIndex(folder, `\`); i > 0 {
		folder = folder[:i]
	}
	text := e.Target
	if !e.Relative {
		rest, ok := strings.CutPrefix(text, `\??\`)
		if !ok || len(rest) < 3 || !isLetterByte(rest[0]) || rest[1] != ':' || rest[2] != '\\' {
			return bad()
		}
		text = rest
	}
	target, err := plainPath(folder, text)
	if err != nil {
		return bad()
	}
	return target, nil
}

// checkTrackedPaths is for a walk of the work folder that did not finish (too
// many entries, or a folder that could not be listed). Git is then told not to
// look for new files, but it still follows a .git file in a folder that has taken
// the place of a tracked file, and the walk may not have got there. So every
// folder on the way to a tracked path is looked at through a no-link open: a link
// is refused, a folder is judged as the walk judges a nested .git, and a look
// that fails for any reason but "not there" refuses the repo. Submodules are
// checked by checkSubmoduleFolders.
func checkTrackedPaths(ctx context.Context, fs repoFS, p *gitPlace, es []indexEntry) error {
	seen := map[string]entryKind{}
	for _, e := range es {
		if e.Mode == "160000" {
			continue
		}
		dir := p.Repo
		for _, part := range strings.Split(strings.TrimSuffix(e.Name, "/"), "/") {
			if err := ctx.Err(); err != nil {
				return err
			}
			dir += `\` + part
			key := strings.ToLower(dir)
			kind, done := seen[key]
			if !done {
				info, err := fs.Look(dir)
				if err != nil {
					return refuseFor(err, dir)
				}
				kind = info.Kind
				seen[key] = kind
				switch kind {
				case kindLink:
					return refuse(reasonLink, linkSentence, cutText(showPath(p.Repo, dir)))
				case kindFolder:
					if err := nestedGit(fs, p.Repo, dir, p.files); err != nil {
						return err
					}
				}
			}
			if kind != kindFolder {
				break
			}
		}
	}
	return nil
}
