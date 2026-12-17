package main

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestLoadConfigCreatesDefaults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "repohop", "config.json")
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(cfg, DefaultConfig()) {
		t.Fatalf("first load: %+v", cfg)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("file not created: %v", err)
	}
	again, err := LoadConfig(path)
	if err != nil || !reflect.DeepEqual(again, cfg) {
		t.Fatalf("second load: %+v %v", again, err)
	}
	if after, _ := os.ReadFile(path); string(after) != string(data) {
		t.Fatal("the second load rewrote the file")
	}
	want := DefaultConfig()
	if len(want.Roots) != 1 || want.Roots[0] != `C:\dev` || want.MaxDepth != 5 ||
		!reflect.DeepEqual(want.Exclude, []string{"node_modules"}) {
		t.Fatalf("defaults: %+v", want)
	}
}

func TestLoadConfigNeverRewrites(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	for _, content := range []string{"{ nope", "", `{"roots": []}`, "\xef\xbb\xbf{\"maxDepth\": 99}"} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		before, _ := os.Stat(path)
		if _, err := LoadConfig(path); err == nil {
			t.Fatalf("%q: no error", content)
		} else {
			if !strings.Contains(err.Error(), path) {
				t.Errorf("error does not name the file: %v", err)
			}
			if !strings.HasSuffix(err.Error(), "Fix the file, or delete it to start again with the defaults.") {
				t.Errorf("error does not end with the advice: %v", err)
			}
		}
		after, _ := os.ReadFile(path)
		if string(after) != content {
			t.Fatalf("%q was rewritten to %q", content, after)
		}
		if st, _ := os.Stat(path); !st.ModTime().Equal(before.ModTime()) {
			t.Fatalf("%q: modified", content)
		}
	}
}

func TestLoadConfigDoesNotCreateWhenFolderCannotBeMade(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "file")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := LoadConfig(filepath.Join(blocker, "sub", "config.json"))
	if err == nil || !strings.Contains(err.Error(), "config.json") {
		t.Fatalf("err %v", err)
	}
	var ce *ConfigError
	if errors.As(err, &ce) {
		t.Fatalf("an input/output failure is not a mistake in the file: %v", err)
	}
}

const wantHint = `In JSON, write each backslash twice ("C:\\dev") or use "C:/dev".`

func TestParseConfigMistakes(t *testing.T) {
	cases := []struct {
		name, in string
		want     string // text the error must contain
	}{
		{"single backslash", `{"roots": ["C:\dev"]}`, wantHint},
		{"backslash t is a tab", `{"roots": ["C:\temp"]}`, wantHint},
		{"backslash n", `{"roots": ["C:\new"]}`, wantHint},
		{"backslash u", `{"roots": ["C:\users"]}`, wantHint},
		{"trailing comma", `{"roots": ["C:\\dev"],}`, "line 1"},
		{"unknown name", `{"rots": ["C:\\dev"]}`, `"rots"`},
		{"roots is text", `{"roots": "C:\\dev"}`, `"roots"`},
		{"null roots", `{"roots": null}`, "at least one"},
		{"empty roots", `{"roots": []}`, "at least one"},
		{"relative root", `{"roots": ["dev"]}`, "full path"},
		{"drive relative root", `{"roots": ["C:dev"]}`, "full path"},
		{"percent root", `{"roots": ["%USERPROFILE%\\dev"]}`, "full path"},
		{"empty root", `{"roots": [""]}`, "full path"},
		{"depth -1", `{"maxDepth": -1}`, "maxDepth"},
		{"depth 21", `{"maxDepth": 21}`, "maxDepth"},
		{"depth text", `{"maxDepth": "5"}`, "maxDepth"},
		{"slash in exclude", `{"exclude": ["a\\b"]}`, "exclude"},
		{"forward slash in exclude", `{"exclude": ["a/b"]}`, "exclude"},
		{"empty exclude", `{"exclude": [""]}`, "exclude"},
		{"two objects", `{} {}`, "after"},
		{"text after", `{"maxDepth": 3} x`, "after"},
		{"empty file", ``, "empty"},
		{"only spaces", " \n ", "empty"},
		{"not an object", `[1]`, "object"},
	}
	for _, c := range cases {
		_, err := ParseConfig([]byte(c.in))
		if err == nil {
			t.Errorf("%s: no error", c.name)
			continue
		}
		if !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %q lacks %q", c.name, err, c.want)
		}
		if !strings.HasSuffix(err.Error(), "Fix the file, or delete it to start again with the defaults.") {
			t.Errorf("%s: no advice at the end: %q", c.name, err)
		}
		if c.want != wantHint && strings.Contains(err.Error(), wantHint) {
			t.Errorf("%s: backslash hint where it does not belong: %q", c.name, err)
		}
	}
}

func TestParseConfigLineNumber(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"syntax", "{\n  \"roots\": [\"C:\\\\dev\"],\n  \"maxDepth\": ,\n}", "line 3"},
		{"escape", "{\n\n  \"roots\": [\"C:\\dev\"]\n}", "line 3"},
		{"type", "{\n  \"roots\": [\"C:\\\\dev\"],\n  \"maxDepth\": \"x\"\n}", "line 3"},
		{"unknown name", "{\n  \"roots\": [\"C:\\\\dev\"],\n  \"depth\": 3\n}", "line 3"},
		{"trailing", "{\n}\nx", "line 3"},
	}
	for _, c := range cases {
		_, err := ParseConfig([]byte(c.in))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %s", c.name, err, c.want)
		}
	}
}

func TestParseConfigAccepts(t *testing.T) {
	def := DefaultConfig()
	cases := []struct {
		name, in string
		want     Config
	}{
		{"byte order mark", "\xef\xbb\xbf{\"maxDepth\": 2}", Config{def.Roots, 2, def.Exclude}},
		{"forward slashes", `{"roots": ["C:/dev", "D:/a/b/"]}`, Config{[]string{`C:\dev`, `D:\a\b`}, 5, def.Exclude}},
		{"missing fields keep defaults", `{}`, def},
		{"zero depth", `{"maxDepth": 0}`, Config{def.Roots, 0, def.Exclude}},
		{"depth 20", `{"maxDepth": 20}`, Config{def.Roots, 20, def.Exclude}},
		{"empty exclude list", `{"exclude": []}`, Config{def.Roots, 5, []string{}}},
		{"drive root", `{"roots": ["C:\\"]}`, Config{[]string{`C:\`}, 5, def.Exclude}},
		{"cleaned", `{"roots": ["C:\\dev\\x\\..\\y"]}`, Config{[]string{`C:\dev\y`}, 5, def.Exclude}},
		{"trailing space and newline", "{}\n \n", def},
	}
	for _, c := range cases {
		got, err := ParseConfig([]byte(c.in))
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %+v want %+v", c.name, got, c.want)
		}
	}
}

func TestDefaultConfigIsACopy(t *testing.T) {
	a := DefaultConfig()
	a.Roots[0] = "X"
	a.Exclude[0] = "X"
	if b := DefaultConfig(); b.Roots[0] == "X" || b.Exclude[0] == "X" {
		t.Fatal("DefaultConfig shares its slices")
	}
}
