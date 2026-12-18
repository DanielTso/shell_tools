package main

import (
	"strings"
	"unicode/utf8"
)

// reason is the short code of why the trust rules refused a repo. The codes are
// the ones --json shows.
type reason string

const (
	reasonLink      reason = "link"
	reasonPath      reason = "path"
	reasonGitFolder reason = "gitFolder"
	reasonInclude   reason = "include"
	reasonSettings  reason = "settings"
	reasonIndexName reason = "indexName"
	reasonTooBig    reason = "tooBig"
	reasonChanged   reason = "changed"
)

// notCheckedError says the trust rules refused a repo. It is not a git failure.
type notCheckedError struct {
	Reason reason
	Text   string
}

func (e notCheckedError) Error() string { return e.Text }

// maxShown is how long a text from a repo may be in a message.
const maxShown = 80

// cutText makes a text that came from a repo fit in a message: control
// characters and bytes that are not UTF-8 become ?, and a text longer than 80
// characters is cut and ends in "...".
func cutText(s string) string {
	var b strings.Builder
	n := 0
	for _, r := range strings.ToValidUTF8(s, "\uFFFD") {
		if n == maxShown {
			b.WriteString("...")
			break
		}
		if r < 0x20 || r == 0x7f || r == utf8.RuneError {
			r = '?'
		}
		b.WriteRune(r)
		n++
	}
	return b.String()
}

// hasControlByte reports whether s has a byte below 0x20 or 0x7f.
func hasControlByte(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}

func isLetterByte(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }
func isDigitByte(c byte) bool  { return c >= '0' && c <= '9' }

// endsInDotOrSpace reports whether a part of a path ends in a character that
// Windows drops when it opens the name.
func endsInDotOrSpace(part string) bool {
	return part != "" && (part[len(part)-1] == '.' || part[len(part)-1] == ' ')
}

// plainShape checks what plainPath and plainForm have in common (rule P): text
// that is valid UTF-8 without control characters, in one of the two forms. It
// returns the text with / turned into \, and whether it starts with a drive.
func plainShape(text string) (s string, drive bool, ok bool) {
	if text == "" || !utf8.ValidString(text) || hasControlByte(text) {
		return "", false, false
	}
	s = strings.ReplaceAll(text, "/", `\`)
	if len(s) >= 3 && isLetterByte(s[0]) && s[1] == ':' && s[2] == '\\' {
		return s, true, !strings.Contains(s[2:], ":")
	}
	if strings.HasPrefix(s, `\`) || strings.Contains(s, ":") {
		return "", false, false
	}
	return s, false, true
}

// plainPath checks text taken from a repo's file (rule P) and makes it
// absolute. base is the folder the file is in: an absolute drive path. Nothing
// is looked at: the text is cleaned first, then judged. The error is a
// notCheckedError with reason "path".
func plainPath(base, text string) (string, error) {
	bad := func() (string, error) {
		return "", notCheckedError{reasonPath, "a path that is not a plain local path: " + cutText(text)}
	}
	s, drive, ok := plainShape(text)
	if !ok {
		return bad()
	}
	var driveName string
	var parts []string
	if drive {
		driveName = s[:2]
		s = s[3:]
	} else {
		if len(base) < 2 || base[1] != ':' || !isLetterByte(base[0]) {
			return bad()
		}
		driveName = base[:2]
		for _, p := range strings.Split(base[2:], `\`) {
			if p != "" {
				parts = append(parts, p)
			}
		}
	}
	for _, p := range strings.Split(s, `\`) {
		switch {
		case p == "" || p == ".":
		case p == "..":
			if len(parts) == 0 {
				return bad() // above the drive
			}
			parts = parts[:len(parts)-1]
		case endsInDotOrSpace(p), isDeviceName(p):
			return bad()
		default:
			parts = append(parts, p)
		}
	}
	return driveName + `\` + strings.Join(parts, `\`), nil
}

// plainForm reports whether a setting's value has the form of a plain path. It
// resolves nothing, and leaves . and .. alone. An empty value has the form.
func plainForm(text string) bool {
	if text == "" {
		return true
	}
	s, drive, ok := plainShape(text)
	if !ok {
		return false
	}
	if drive {
		s = s[3:]
	}
	for _, p := range strings.Split(s, `\`) {
		if p != "." && p != ".." && endsInDotOrSpace(p) {
			return false
		}
	}
	return true
}

// plainName is rule N: a nickname for a remote or a filter, 1 to 100 bytes from
// A-Z a-z 0-9 . _ -, not starting with . or -.
func plainName(s string) bool {
	if s == "" || len(s) > 100 || s[0] == '.' || s[0] == '-' {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !isLetterByte(c) && !isDigitByte(c) && c != '.' && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

// indexNameOK is rule 14: a name in the index must be a plain relative name.
// mode 040000 (a sparse folder) may end in one /. Bytes above 0x7f are allowed,
// valid UTF-8 or not.
func indexNameOK(mode, name string) bool {
	if mode == "040000" {
		name = strings.TrimSuffix(name, "/")
	}
	if name == "" || hasControlByte(name) || strings.ContainsAny(name, `\:`) || name[0] == '/' {
		return false
	}
	for _, p := range strings.Split(name, "/") {
		if p == "" || p == "." || p == ".." || endsInDotOrSpace(p) || isDeviceName(p) {
			return false
		}
	}
	return true
}

// refTextOK checks the value of branch.<name>.merge: no control character, \, :
// or .., and no leading /. Empty is fine.
func refTextOK(s string) bool {
	return !hasControlByte(s) && !strings.ContainsAny(s, `\:`) && !strings.Contains(s, "..") && !strings.HasPrefix(s, "/")
}

// serverAddress is rule 22: a remote's url that can only reach a server.
//
//   - http://, https://, ssh:// or git:// (any letter case) with a host;
//   - [user@]host:path, where git takes the text for an ssh address.
//
// A local path, file:, and anything that has the form of another scheme are not
// server addresses.
func serverAddress(url string) bool {
	if url == "" || !utf8.ValidString(url) || hasControlByte(url) || strings.Contains(url, `\`) || url[0] == '-' {
		return false
	}
	lower := strings.ToLower(url)
	for _, scheme := range []string{"http://", "https://", "ssh://", "git://"} {
		if strings.HasPrefix(lower, scheme) {
			authority, _, _ := strings.Cut(url[len(scheme):], "/")
			if authority == "" {
				return false
			}
			host := authority[strings.LastIndex(authority, "@")+1:]
			host, _, _ = strings.Cut(host, ":")
			return host != "" && host[0] != '-'
		}
	}
	head, path, ok := strings.Cut(url, ":")
	if !ok || path == "" || strings.Contains(head, "/") {
		return false
	}
	// Another scheme (file://, ext::) is not an ssh address, whatever it looks like.
	if strings.HasPrefix(path, "//") || path[0] == ':' {
		return false
	}
	user, host := "", head
	if i := strings.LastIndex(head, "@"); i >= 0 {
		user, host = head[:i], head[i+1:]
		if user == "" {
			return false
		}
		for i := 0; i < len(user); i++ {
			c := user[i]
			if !isLetterByte(c) && !isDigitByte(c) && c != '.' && c != '_' && c != '-' {
				return false
			}
		}
	}
	if len(host) < 2 || !isLetterByte(host[0]) && !isDigitByte(host[0]) {
		return false
	}
	for i := 0; i < len(host); i++ {
		c := host[i]
		if !isLetterByte(c) && !isDigitByte(c) && c != '.' && c != '-' {
			return false
		}
	}
	return true
}

// isDeviceName reports whether a part of a path is a name that Windows takes for
// a device: CON, PRN, AUX, NUL, CONIN$, CONOUT$, COM0 to COM9 and LPT0 to LPT9
// (also with the superscript digits 1, 2 and 3), in any letter case, with any
// extension, and with trailing dots and spaces. Opening such a name opens the
// device, not a file.
func isDeviceName(part string) bool {
	base, _, _ := strings.Cut(part, ".")
	u := strings.ToUpper(strings.TrimRight(base, " "))
	switch u {
	case "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$":
		return true
	}
	if rest, ok := strings.CutPrefix(u, "COM"); ok {
		return isDeviceDigit(rest)
	}
	if rest, ok := strings.CutPrefix(u, "LPT"); ok {
		return isDeviceDigit(rest)
	}
	return false
}

func isDeviceDigit(s string) bool {
	return len(s) == 1 && s[0] >= '0' && s[0] <= '9' || s == "\u00b9" || s == "\u00b2" || s == "\u00b3"
}
