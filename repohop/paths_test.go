package main

import (
	"errors"
	"strings"
	"testing"
)

func asNotChecked(t *testing.T, err error, want reason) {
	t.Helper()
	var nc notCheckedError
	if !errors.As(err, &nc) {
		t.Fatalf("error %v (%T) is not a notCheckedError", err, err)
	}
	if nc.Reason != want {
		t.Errorf("reason %q, want %q (%v)", nc.Reason, want, err)
	}
}

func TestPlainPath(t *testing.T) {
	const base = `C:\r\.git`
	for in, want := range map[string]string{
		`sub\x`:             `C:\r\.git\sub\x`,
		`..\.git\modules\a`: `C:\r\.git\modules\a`,
		`C:\a\b`:            `C:\a\b`,
		`c:/a/b`:            `c:\a\b`,
		`C:\`:               `C:\`,
		`C:/`:               `C:\`,
	} {
		got, err := plainPath(base, in)
		if err != nil || got != want {
			t.Errorf("%q: got %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{
		`\\h\s`, `//h/s`, `\\?\C:\a`, `\??\UNC\h\s`, `\??\C:\a`, `\\.\C:`, `\a`, `C:a`, `C:a\..\b`, `a:b`,
		`a.\b`, `a \b`, ``, "a\x00b", "a\nb", "a\xffb", `..\..\..\x`, `C:\a\b:s`, `C:\..`, "a\x7fb", `a\b.`, `a\b `,
		`\\?\Volume{1}\x`, `C:\a\b::$DATA`,
	} {
		got, err := plainPath(base, in)
		if err == nil {
			t.Errorf("%q was accepted as %q", in, got)
			continue
		}
		asNotChecked(t, err, reasonPath)
	}
}

func TestPlainPathIsCleanedFirst(t *testing.T) {
	for in, want := range map[string]string{
		`C:\r\x\..\lnk`: `C:\r\lnk`,
		`C:\r\\a`:       `C:\r\a`,
		`C:\r\.\a`:      `C:\r\a`,
	} {
		if got, err := plainPath(`C:\r\.git`, in); err != nil || got != want {
			t.Errorf("%q: got %q, %v; want %q", in, got, err, want)
		}
	}
}

func TestPlainForm(t *testing.T) {
	for _, in := range []string{``, `true`, `.husky/_`, `../../../sub`, `C:/hooks`, `hooks`, `a/b/c`} {
		if !plainForm(in) {
			t.Errorf("%q should have the form of a plain path", in)
		}
	}
	for _, in := range []string{`//h/s`, `\\h\s`, `\hooks`, `C:hooks`, `a:b`, `a./b`, "a\nb", "a\xffb", `a /b`, `\\?\C:\x`} {
		if plainForm(in) {
			t.Errorf("%q should not have the form of a plain path", in)
		}
	}
}

func TestPlainName(t *testing.T) {
	for _, in := range []string{`origin`, `git-crypt`, `my_fork.2`, `a`, strings.Repeat("a", 100)} {
		if !plainName(in) {
			t.Errorf("%q refused", in)
		}
	}
	for _, in := range []string{``, `-x`, `.x`, `a/b`, `//h/s`, `a b`, "\xff", strings.Repeat("a", 101), "caf\u00e9", `a\b`, `a:b`} {
		if plainName(in) {
			t.Errorf("%q accepted", in)
		}
	}
}

func TestIndexNames(t *testing.T) {
	for _, c := range [][2]string{
		{"100644", `//h/s/x`}, {"100644", `/x`}, {"100644", `C:/x`}, {"100644", `a/../x`}, {"100644", `../x`},
		{"100644", `a\b`}, {"100644", `a//b`}, {"100644", `a./b`}, {"100644", `a:b`}, {"100644", ``},
		{"100644", "a\nb"}, {"100644", `dir/`}, {"040000", `dir//`}, {"100644", `a /b`}, {"100644", `.`}, {"100644", `a/.`},
		{"040000", `/`}, {"100644", "a\x7fb"},
	} {
		if indexNameOK(c[0], c[1]) {
			t.Errorf("mode %s name %q was accepted", c[0], c[1])
		}
	}
	for _, c := range [][2]string{
		{"100644", `a/b.txt`}, {"100644", `my file.txt`}, {"100644", "caf\u00e9.txt"}, {"100644", "caf\xe9.txt"},
		{"040000", `dir/`}, {"160000", `libs/sub`}, {"100644", `.gitignore`}, {"100644", `a b/c`},
	} {
		if !indexNameOK(c[0], c[1]) {
			t.Errorf("mode %s name %q was refused", c[0], c[1])
		}
	}
}

func TestRefText(t *testing.T) {
	for _, in := range []string{`refs/heads/main`, `refs/heads/feat/x`, ``} {
		if !refTextOK(in) {
			t.Errorf("%q refused", in)
		}
	}
	for _, in := range []string{`refs/heads/../../x`, `//h/s`, `a\b`, `a:b`, "a\nb", `/x`} {
		if refTextOK(in) {
			t.Errorf("%q accepted", in)
		}
	}
}

func TestServerAddress(t *testing.T) {
	for _, in := range []string{
		`https://github.com/a/b`, `HTTP://h/x`, `git@github.com:a/b.git`, `gh:me/repo`, `ssh://git@h:22/a/b`,
		`git://h/x`, `https://user@host.example`, `host.example:path`,
	} {
		if !serverAddress(in) {
			t.Errorf("%q refused", in)
		}
	}
	for _, in := range []string{
		`.git/upstream`, `C:/x`, `../x`, `file:///C:/x`, `file:///%2F/h/s/r`, `//h/s/r`, `\\h\s\r`, `c:x`, `https:///x`,
		`ext::sh -c x`, `-oProxyCommand=x`, ``, `https://-x/y`, `https://@/x`, `https://u@-h/x`, "https://h/\nx",
		`https://h\x`, "https://h/\xff", `a/b:c`, `host:`, `a:b`, `x@host:`, `bad user@host:p`, `-x@host:p`, `file://h/x`,
		`ssh://`, `foo::bar`, `h.example://x`,
	} {
		if serverAddress(in) {
			t.Errorf("%q accepted", in)
		}
	}
}

func TestNotCheckedErrorText(t *testing.T) {
	long := strings.Repeat("a", 200)
	if got := cutText(long); len([]rune(got)) != 83 || !strings.HasSuffix(got, "...") {
		t.Errorf("cutText gave %d runes: %q", len([]rune(got)), got)
	}
	if got := cutText("a\x00b\xff"); strings.ContainsAny(got, "\x00\xff") {
		t.Errorf("cutText left control or invalid bytes: %q", got)
	}
}
