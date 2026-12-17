package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"reflect"
	"strings"
	"testing"
)

func TestWriteJSONNilSliceIsEmptyArray(t *testing.T) {
	var buf bytes.Buffer
	var v []int
	if err := WriteJSON(&buf, v); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(buf.String()); got != "[]" {
		t.Fatalf("got %q, want []", got)
	}
}

func TestWriteJSONIndentedAndNoHTMLEscape(t *testing.T) {
	var buf bytes.Buffer
	type row struct {
		Cmd string `json:"cmd"`
	}
	if err := WriteJSON(&buf, []row{{Cmd: "a<b&c"}}); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if !strings.Contains(out, "\n  ") {
		t.Errorf("not indented: %q", out)
	}
	if !strings.Contains(out, "a<b&c") {
		t.Errorf("html escaped: %q", out)
	}
}

func newFS() (*flag.FlagSet, *bool, *bool) {
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	tree := fs.Bool("tree", false, "")
	yes := fs.Bool("yes", false, "")
	return fs, tree, yes
}

func TestParseFlagsAnyOrder(t *testing.T) {
	for _, args := range [][]string{
		{"3000", "--tree", "--yes"},
		{"--tree", "3000", "--yes"},
		{"--tree", "--yes", "3000"},
	} {
		fs, tree, yes := newFS()
		plain, err := ParseFlags(fs, args)
		if err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		if !reflect.DeepEqual(plain, []string{"3000"}) || !*tree || !*yes {
			t.Errorf("%v: plain=%v tree=%v yes=%v", args, plain, *tree, *yes)
		}
	}
}

func TestParseFlagsDoubleDash(t *testing.T) {
	fs, tree, yes := newFS()
	plain, err := ParseFlags(fs, []string{"--tree", "--", "--yes", "x"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(plain, []string{"--yes", "x"}) || !*tree || *yes {
		t.Errorf("plain=%v tree=%v yes=%v", plain, *tree, *yes)
	}
}

func TestParseFlagsUnknownFlagErrors(t *testing.T) {
	fs, _, _ := newFS()
	if _, err := ParseFlags(fs, []string{"3000", "--nope"}); err == nil {
		t.Fatal("want error")
	}
}

func TestParseFlagsNoArgs(t *testing.T) {
	fs, _, _ := newFS()
	plain, err := ParseFlags(fs, nil)
	if err != nil || len(plain) != 0 {
		t.Fatalf("plain=%v err=%v", plain, err)
	}
}

func TestConfirm(t *testing.T) {
	cases := map[string]bool{
		"y\n": true, "Y\n": true, "y": true, " y \n": true,
		"\n": false, "": false, "yes please\n": false, "n\n": false, "yes\n": false,
	}
	for in, want := range cases {
		var out bytes.Buffer
		if got := Confirm(strings.NewReader(in), &out, "Stop? [y/N] "); got != want {
			t.Errorf("Confirm(%q)=%v want %v", in, got, want)
		}
		if !strings.Contains(out.String(), "Stop?") {
			t.Errorf("prompt not written for %q", in)
		}
	}
}

func newTextFS() (fs *flag.FlagSet, msg *string, tree, yes *bool) {
	fs = flag.NewFlagSet("t", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	msg = fs.String("msg", "", "")
	tree = fs.Bool("tree", false, "")
	yes = fs.Bool("yes", false, "")
	return
}

func TestParseFlagsDoubleDashAsTextFlagValue(t *testing.T) {
	cases := []struct {
		args  []string
		msg   string
		plain []string
		yes   bool
	}{
		{[]string{"--msg", "--", "3000", "--yes"}, "--", []string{"3000"}, true},
		{[]string{"3000", "--msg", "--", "--yes"}, "--", []string{"3000"}, true},
		{[]string{"--msg=--", "3000"}, "--", []string{"3000"}, false},
		{[]string{"--msg", "x", "--", "--yes"}, "x", []string{"--yes"}, false},   // a real terminator
		{[]string{"--msg", "--", "--", "--yes"}, "--", []string{"--yes"}, false}, // value, then terminator
		{[]string{"--tree", "--", "--msg", "x"}, "", []string{"--msg", "x"}, false},
	}
	for _, c := range cases {
		fs, msg, _, yes := newTextFS()
		plain, err := ParseFlags(fs, c.args)
		if err != nil {
			t.Errorf("%v: %v", c.args, err)
			continue
		}
		if *msg != c.msg || !reflect.DeepEqual(plain, c.plain) || *yes != c.yes {
			t.Errorf("%v: msg=%q plain=%v yes=%v, want msg=%q plain=%v yes=%v", c.args, *msg, plain, *yes, c.msg, c.plain, c.yes)
		}
	}
}

func TestWriteJSONIsASCII(t *testing.T) {
	type row struct {
		Folder string `json:"folder"`
		Key    map[string]int
	}
	const text = "日本 é 😀 <&>"
	var buf bytes.Buffer
	in := []row{{Folder: text, Key: map[string]int{"é": 1}}}
	if err := WriteJSON(&buf, in); err != nil {
		t.Fatal(err)
	}
	for i, b := range buf.Bytes() {
		if b >= 0x80 {
			t.Fatalf("byte %d is 0x%x in %q", i, b, buf.String())
		}
	}
	out := buf.String()
	if !strings.Contains(out, `\u65e5\u672c \u00e9 \ud83d\ude00 <&>`) {
		t.Errorf("not escaped as expected: %q", out)
	}
	if !strings.Contains(out, "\n  ") || !strings.HasSuffix(out, "]\n") {
		t.Errorf("indent or final newline lost: %q", out)
	}
	var back []row
	if err := json.Unmarshal(buf.Bytes(), &back); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back, in) {
		t.Errorf("round trip: %+v", back)
	}
}

type failWriter struct{ err error }

func (f failWriter) Write([]byte) (int, error) { return 0, f.err }

func TestWriteJSONReturnsWriteError(t *testing.T) {
	boom := errors.New("pipe closed")
	if err := WriteJSON(failWriter{boom}, []string{"日本"}); !errors.Is(err, boom) {
		t.Fatalf("got %v", err)
	}
}
