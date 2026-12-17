package main

import (
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/windows/registry"
)

// Disk is everything a check needs from the file system, so that tests can
// use fake folders.
type Disk interface {
	Dir(path string) error               // nil when it is a folder
	Names(path string) ([]string, error) // everything in a folder
	Connected(root string) bool          // root like `C:\`; false when there is no such drive
}

// ErrNotFolder is returned by Disk.Dir for a file.
var ErrNotFolder = errors.New("this is a file, not a folder")

// Windows error numbers that mean "there is no such folder". Error 53 and 67
// (network path or name not found) are not here on purpose: an offline server
// is not a missing folder.
const (
	errFileNotFound syscall.Errno = 2
	errPathNotFound syscall.Errno = 3
	errAccessDenied syscall.Errno = 5
	errInvalidName  syscall.Errno = 123
)

// kept lists folders that are missing for a good reason: a tool makes them the
// first time it is used. They are compared by the duplicate key.
var kept = []struct{ entry, reason string }{
	{`%USERPROFILE%\go\bin`, "made by the first go install"},
	{`%APPDATA%\npm`, "made by the first global npm install"},
	{`%USERPROFILE%\.dotnet\tools`, "made by the first .NET tool install"},
}

func errnoOf(err error) (syscall.Errno, bool) {
	var e syscall.Errno
	if errors.As(err, &e) {
		return e, true
	}
	return 0, false
}

func isDriveLetter(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }

// isFullPath reports whether p starts with a drive and a separator, or is a UNC path.
func isFullPath(p string) bool {
	if len(p) >= 3 && isDriveLetter(p[0]) && p[1] == ':' && (p[2] == '\\' || p[2] == '/') {
		return true
	}
	return len(p) > 2 && (strings.HasPrefix(p, `\\`) || strings.HasPrefix(p, `//`))
}

// isDrivePath reports whether p starts with a drive letter, as in C:\x.
func isDrivePath(p string) bool {
	return len(p) >= 2 && isDriveLetter(p[0]) && p[1] == ':'
}

var unsetVar = regexp.MustCompile(`%([^%]+)%`)

// entryText returns what an entry stands for: spaces and the outer quotes
// removed, then expanded when the value type allows it.
func entryText(env Env, k CheckKey) string {
	s := strings.TrimSpace(k.Raw)
	s = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(s, `"`), `"`))
	if k.Expand {
		s = env.Expand(s)
	}
	return s
}

// formNote says what is odd about the way an entry is written.
func formNote(raw string) string {
	var notes []string
	if strings.Contains(raw, `"`) {
		notes = append(notes, "quotes: does not work in PowerShell")
	}
	if strings.TrimSpace(raw) != raw {
		notes = append(notes, "space before or after: some programs skip it")
	}
	return strings.Join(notes, "; ")
}

func joinNotes(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "":
		return a
	}
	return a + "; " + b
}

// CheckEntry looks at one entry on disk. It does not return until the disk
// answers, so callers that must not hang use a Checker.
func CheckEntry(d Disk, env Env, k CheckKey) Check {
	c := checkFolder(d, env, k)
	c.Note = joinNotes(c.Note, formNote(k.Raw))
	return c
}

func checkFolder(d Disk, env Env, k CheckKey) Check {
	if strings.TrimSpace(k.Raw) == "" {
		return Check{Status: StatusEmpty}
	}
	folder := entryText(env, k)
	c := Check{Folder: folder}
	switch {
	case k.Expand && strings.Contains(folder, "%"):
		c.Status = StatusMissing
		if m := unsetVar.FindStringSubmatch(folder); m != nil {
			c.Note = "%" + m[1] + "% is not set"
		} else {
			c.Note = "contains a % that is not part of a variable name"
		}
		return c
	case !k.Expand && strings.Contains(folder, "%"):
		c.Status, c.Note = StatusMissing, "stored as plain text, so %NAME% is not replaced"
		return c
	case strings.Contains(folder, ";"):
		c.Status, c.Note = StatusUnavailable, "stands for several folders"
		return c
	case !isFullPath(folder):
		c.Status, c.Note = StatusUnavailable, "depends on the current folder"
		return c
	case isDrivePath(folder) && !d.Connected(strings.ToUpper(folder[:1])+`:\`):
		c.Status, c.Note = StatusUnavailable, fmt.Sprintf("drive %s: is not connected", strings.ToUpper(folder[:1]))
		return c
	}
	err := d.Dir(folder)
	if err == nil {
		c.Status = StatusOK
		return c
	}
	if errors.Is(err, ErrNotFolder) {
		c.Status, c.Note = StatusMissing, ErrNotFolder.Error()
		return c
	}
	e, isErrno := errnoOf(err)
	switch {
	case isErrno && (e == errFileNotFound || e == errPathNotFound || e == errInvalidName):
		if reason, ok := keptReason(env, k); ok {
			c.Status, c.Note = StatusKept, reason
			return c
		}
		c.Status = StatusMissing
		c.Suggestion = Suggest(d, env, k)
	case isErrno && e == errAccessDenied:
		c.Status, c.Note = StatusUnavailable, "(needs admin)"
	case isErrno:
		c.Status, c.Note = StatusUnavailable, e.Error()
	default:
		c.Status, c.Note = StatusUnavailable, err.Error()
	}
	return c
}

func keptReason(env Env, k CheckKey) (string, bool) {
	if !k.Expand {
		return "", false
	}
	key := dupKey(env, k.Raw, true)
	for _, kp := range kept {
		if dupKey(env, kp.entry, true) == key {
			return kp.reason, true
		}
	}
	return "", false
}

// versionWords are kept as text, because the numbers in them name a platform
// and not a version. Longest first.
var versionWords = []string{"x86_64", "amd64", "arm64", "win32", "win64", "i386", "i686", "x86", "x64"}

func isWordChar(c byte) bool {
	return c >= '0' && c <= '9' || isDriveLetter(c)
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

// splitVersion replaces each version in a folder name with # and lowers the
// case, so that names that differ only by version have the same shape. A
// version is digits, with more digits after . or _. Digits followed directly by
// a letter are not a version.
func splitVersion(name string) (shape string, version []string) {
	var b strings.Builder
	for i := 0; i < len(name); {
		c := name[i]
		if (i == 0 || !isWordChar(name[i-1])) && isDriveLetter(c) {
			rest := strings.ToLower(name[i:])
			word := ""
			for _, w := range versionWords {
				if strings.HasPrefix(rest, w) && (len(rest) == len(w) || !isWordChar(rest[len(w)])) {
					word = w
					break
				}
			}
			if word != "" {
				b.WriteString(word)
				i += len(word)
				continue
			}
		}
		if !isDigit(c) {
			b.WriteString(strings.ToLower(string(c)))
			i++
			continue
		}
		// A run of digits, then any number of .digits or _digits.
		j := i
		for j < len(name) && isDigit(name[j]) {
			j++
		}
		parts := []string{name[i:j]}
		for j+1 < len(name) && (name[j] == '.' || name[j] == '_') && isDigit(name[j+1]) {
			k := j + 1
			for k < len(name) && isDigit(name[k]) {
				k++
			}
			parts = append(parts, name[j+1:k])
			j = k
		}
		if j < len(name) && isDriveLetter(name[j]) {
			// Digits followed directly by a letter: ordinary text, one digit run at a time.
			end := i
			for end < len(name) && isDigit(name[end]) {
				end++
			}
			b.WriteString(name[i:end])
			i = end
			continue
		}
		b.WriteByte('#')
		version = append(version, parts...)
		i = j
	}
	return b.String(), version
}

// compareVersions compares numbers from left to right as numbers. A version
// that is a prefix of another is lower.
func compareVersions(a, b []string) int {
	for i := 0; i < len(a) && i < len(b); i++ {
		x, y := strings.TrimLeft(a[i], "0"), strings.TrimLeft(b[i], "0")
		switch {
		case len(x) != len(y):
			return len(x) - len(y)
		case x != y:
			return strings.Compare(x, y)
		}
	}
	return len(a) - len(b)
}

// splitPath cuts a path at \ and /, keeping the separators to put it back.
func splitPath(p string) (segs []string, seps []byte) {
	start := 0
	for i := 0; i < len(p); i++ {
		if p[i] == '\\' || p[i] == '/' {
			segs = append(segs, p[start:i])
			seps = append(seps, p[i])
			start = i + 1
		}
	}
	return append(segs, p[start:]), seps
}

func joinPath(segs []string, seps []byte) string {
	var b strings.Builder
	for i, s := range segs {
		b.WriteString(s)
		if i < len(seps) {
			b.WriteByte(seps[i])
		}
	}
	return b.String()
}

// Suggest looks for a folder that is the same path with another version. For each
// part of the path that has a version it tries every folder beside it with the
// same shape, keeping all other parts as written, and offers the highest
// version whose whole path is a folder. When two parts offer one, the higher
// version wins, then the part nearer the drive. The result keeps the entry's own
// %VAR% parts, quotes, spaces and trailing \. It returns "" when there is none.
func Suggest(d Disk, env Env, k CheckKey) string {
	raw := k.Raw
	lead := len(raw) - len(strings.TrimLeft(raw, ` "`))
	trail := len(raw) - len(strings.TrimRight(raw, ` "`))
	if lead+trail >= len(raw) {
		return ""
	}
	core := raw[lead : len(raw)-trail]
	expand := func(s string) string {
		if k.Expand {
			return env.Expand(s)
		}
		return s
	}
	if !k.Expand && strings.Contains(core, "%") {
		return ""
	}
	if full := expand(core); !isFullPath(full) || strings.Contains(full, ";") || (k.Expand && strings.Contains(full, "%")) {
		return ""
	}
	segs, seps := splitPath(core)
	fixed := 0 // parts before this index are the drive or server and share
	if strings.HasPrefix(core, `\\`) || strings.HasPrefix(core, `//`) {
		fixed = 4
	} else if isDrivePath(core) {
		fixed = 1
	}

	type candidate struct {
		part    int
		version []string
		name    string
		text    string
	}
	var best *candidate
	for i := fixed; i < len(segs); i++ {
		if strings.Contains(segs[i], "%") {
			continue
		}
		shape, own := splitVersion(segs[i])
		if len(own) == 0 {
			continue
		}
		parent := expand(joinPath(segs[:i], seps[:i]) + string(seps[i-1]))
		names, err := d.Names(parent)
		if err != nil {
			continue
		}
		sort.Strings(names)
		for _, name := range names {
			if strings.ContainsAny(name, "%;") {
				continue
			}
			sh, ver := splitVersion(name)
			if sh != shape || len(ver) == 0 {
				continue
			}
			with := append([]string(nil), segs...)
			with[i] = name
			text := joinPath(with, seps)
			if text == core || d.Dir(expand(text)) != nil {
				continue
			}
			c := candidate{i, ver, name, text}
			if best == nil || compareVersions(c.version, best.version) > 0 {
				best = &c
			}
		}
	}
	if best == nil {
		return ""
	}
	return raw[:lead] + best.text + raw[len(raw)-trail:]
}

// Checker runs checks so that a slow disk or server cannot hang the caller.
type Checker struct {
	d       Disk
	timeout time.Duration

	mu    sync.Mutex
	stuck map[CheckKey]bool // checks that are still running after their timeout
}

// NewChecker returns a Checker that stops waiting for an entry after timeout.
func NewChecker(d Disk, timeout time.Duration) *Checker {
	return &Checker{d: d, timeout: timeout, stuck: map[CheckKey]bool{}}
}

// Check checks one entry. Everything that touches the disk runs in a goroutine,
// and if it has not answered in time, the entry is "unavailable" and the
// goroutine is left behind. While a check of the same key is still stuck, Check
// answers at once and starts no second one, so pressing r cannot pile them up.
func (c *Checker) Check(env Env, k CheckKey) Check {
	late := Check{Folder: entryText(env, k), Status: StatusUnavailable,
		Note: joinNotes(fmt.Sprintf("did not answer in %g seconds", c.timeout.Seconds()), formNote(k.Raw))}
	if strings.TrimSpace(k.Raw) == "" {
		return Check{Status: StatusEmpty}
	}
	c.mu.Lock()
	if c.stuck[k] {
		c.mu.Unlock()
		return late
	}
	c.stuck[k] = true
	c.mu.Unlock()

	done := make(chan Check, 1)
	go func() {
		res := CheckEntry(c.d, env, k)
		c.mu.Lock()
		delete(c.stuck, k) // before the answer is sent, so a quick second check is not refused
		c.mu.Unlock()
		done <- res
	}()
	timer := time.NewTimer(c.timeout)
	defer timer.Stop()
	select {
	case res := <-done:
		return res
	case <-timer.C:
		return late
	}
}

// CheckAll checks every non-blank entry of both values in parallel, so the
// whole run takes about one timeout.
func (c *Checker) CheckAll(s Snapshot) map[CheckKey]Check {
	var keys []CheckKey
	seen := map[CheckKey]bool{}
	for _, v := range []Value{s.Machine, s.User} {
		for _, it := range Split(v.Text).Items {
			k := CheckKey{it.Raw, v.Type == registry.EXPAND_SZ}
			if strings.TrimSpace(it.Raw) != "" && !seen[k] {
				seen[k] = true
				keys = append(keys, k)
			}
		}
	}
	out := make(map[CheckKey]Check, len(keys))
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, k := range keys {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res := c.Check(s.Env, k)
			mu.Lock()
			out[k] = res
			mu.Unlock()
		}()
	}
	wg.Wait()
	return out
}
