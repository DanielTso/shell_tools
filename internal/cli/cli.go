// Package cli holds what every tool shares on the command line: exit codes,
// JSON output, flag parsing and the plain-text confirmation.
package cli

import (
	"bufio"
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"reflect"
	"runtime/debug"
	"strings"

	"golang.org/x/sys/windows"
)

// Exit codes shared by all tools.
const (
	OK        = 0
	Failure   = 1
	Usage     = 2
	Cancelled = 3
)

// stamp is set in release builds with
// -ldflags "-X github.com/DanielTso/shell_tools/internal/cli.stamp=0.1.0".
var stamp = "dev"

// Version is what --version prints.
var Version = func() string {
	info, _ := debug.ReadBuildInfo()
	return resolveVersion(stamp, info)
}()

// resolveVersion prefers the release stamp. Without one it uses the module
// version that "go install module@version" records, without its leading v.
func resolveVersion(stamped string, info *debug.BuildInfo) string {
	if stamped != "dev" || info == nil || info.Main.Version == "" || info.Main.Version == "(devel)" {
		return stamped
	}
	return strings.TrimPrefix(info.Main.Version, "v")
}

// WriteJSON writes v as indented JSON followed by a newline. A nil slice is
// written as [] so that ConvertFrom-Json always gets an array.
//
// The output is plain ASCII: every character from U+0080 up is written as a
// \uXXXX escape, as a surrogate pair above U+FFFF. PowerShell decodes program
// output with the Windows default code page, not UTF-8, so UTF-8 text such as a
// folder named "日本 é" would reach ConvertFrom-Json damaged. Escapes survive
// any code page and decode to the same text. Only strings can hold such
// characters, so the escaping cannot change the structure. The output is
// written with a single Write, and an error from w is returned.
func WriteJSON(w io.Writer, v any) error {
	if rv := reflect.ValueOf(v); rv.IsValid() && rv.Kind() == reflect.Slice && rv.IsNil() {
		v = reflect.MakeSlice(rv.Type(), 0, 0).Interface()
	}
	var raw bytes.Buffer
	enc := json.NewEncoder(&raw)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return err
	}
	out := make([]byte, 0, raw.Len())
	for _, r := range raw.String() { // the encoder emits valid UTF-8
		switch {
		case r < 0x80:
			out = append(out, byte(r))
		case r < 0x10000:
			out = fmt.Appendf(out, "\\u%04x", r)
		default:
			r -= 0x10000
			out = fmt.Appendf(out, "\\u%04x\\u%04x", 0xd800+(r>>10), 0xdc00+(r&0x3ff))
		}
	}
	_, err := w.Write(out)
	return err
}

// ParseFlags parses fs over args, allowing flags and plain arguments in any
// order (Go's flag package alone stops at the first plain argument). Everything
// after a "--" that ends the flags is plain. A "--" that is the value of a
// text flag, as in `--msg -- 3000`, is just that value. It returns the plain
// arguments in order.
func ParseFlags(fs *flag.FlagSet, args []string) ([]string, error) {
	var plain []string
	rest := args
	for {
		if end := terminatorIndex(fs, rest); end >= 0 {
			if err := fs.Parse(rest[:end]); err != nil {
				return nil, err
			}
			return append(plain, rest[end+1:]...), nil
		}
		if err := fs.Parse(rest); err != nil {
			return nil, err
		}
		after := fs.Args()
		if len(after) == 0 {
			return plain, nil
		}
		plain = append(plain, after[0])
		rest = after[1:]
	}
}

// terminatorIndex finds the "--" that ends the flags in args, walking the way
// the flag package does: a flag that takes a value takes the next argument as
// it, whatever it looks like. It returns -1 when the first plain argument, or
// the end, comes first.
func terminatorIndex(fs *flag.FlagSet, args []string) int {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			return i
		}
		if len(a) < 2 || a[0] != '-' {
			return -1 // a plain argument
		}
		name := strings.TrimPrefix(strings.TrimPrefix(a, "-"), "-")
		if strings.Contains(name, "=") {
			continue // the value is part of this argument
		}
		f := fs.Lookup(name)
		if f == nil {
			return -1 // Parse reports the unknown flag
		}
		if b, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && b.IsBoolFlag() {
			continue
		}
		i++ // the next argument is this flag's value
	}
	return -1
}

// Interactive reports whether both stdin and stdout are consoles.
func Interactive() bool {
	return isConsole(windows.Stdin) && isConsole(windows.Stdout)
}

func isConsole(h windows.Handle) bool {
	var mode uint32
	return windows.GetConsoleMode(h, &mode) == nil
}

// Confirm writes prompt to out and reads one line from in. Only "y" or "Y"
// counts as yes; an empty line, anything else, or end of input is no.
func Confirm(in io.Reader, out io.Writer, prompt string) bool {
	fmt.Fprint(out, prompt)
	line, _ := bufio.NewReader(in).ReadString('\n')
	switch strings.TrimSpace(line) {
	case "y", "Y":
		return true
	}
	return false
}
