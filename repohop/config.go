package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode"
)

// Config is %APPDATA%\repohop\config.json.
type Config struct {
	Roots    []string `json:"roots"`
	MaxDepth int      `json:"maxDepth"`
	Exclude  []string `json:"exclude"`
}

// DefaultConfig returns the values in the DESIGN. Every call gives its own slices.
func DefaultConfig() Config {
	return Config{
		Roots:    []string{`C:\dev`},
		MaxDepth: 5,
		Exclude:  []string{"node_modules"},
	}
}

const (
	maxDepthLimit = 20
	configAdvice  = "Fix the file, or delete it to start again with the defaults."
	backslashHint = `In JSON, write each backslash twice ("C:\\dev") or use "C:/dev".`
)

// ConfigError is a mistake in the contents of the config file. File is empty
// when the text did not come from a file. Line is 0 when it is not known.
type ConfigError struct {
	File string
	Line int
	Msg  string
	Hint string
}

func (e *ConfigError) Error() string {
	var b strings.Builder
	switch {
	case e.File != "" && e.Line > 0:
		fmt.Fprintf(&b, "config file %s, line %d: ", e.File, e.Line)
	case e.File != "":
		fmt.Fprintf(&b, "config file %s: ", e.File)
	case e.Line > 0:
		fmt.Fprintf(&b, "line %d: ", e.Line)
	}
	b.WriteString(strings.TrimSuffix(e.Msg, "."))
	b.WriteString(". ")
	if e.Hint != "" {
		b.WriteString(e.Hint + " ")
	}
	b.WriteString(configAdvice)
	return b.String()
}

// ParseConfig reads the config text. A missing line keeps its default. Mistakes
// are errors: unknown names, bad values and anything after the closing brace.
func ParseConfig(data []byte) (Config, error) {
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf")) // Go rejects a byte order mark
	if len(bytes.TrimSpace(data)) == 0 {
		return Config{}, &ConfigError{Msg: "the file is empty"}
	}
	cfg := DefaultConfig()
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return Config{}, jsonError(data, err)
	}
	end := int(dec.InputOffset())
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		rest := data[min(end, len(data)):]
		skipped := len(rest) - len(bytes.TrimLeft(rest, " \t\r\n"))
		line := lineAt(data, len(data)-len(rest)+skipped+1)
		return Config{}, &ConfigError{Line: line, Msg: "unexpected text after the closing }"}
	}
	if len(cfg.Roots) == 0 {
		return Config{}, &ConfigError{Msg: `"roots" needs at least one folder`}
	}
	roots := make([]string, len(cfg.Roots))
	for i, r := range cfg.Roots {
		if !filepath.IsAbs(r) {
			e := &ConfigError{Msg: fmt.Sprintf(`"roots" entry %q is not a full path such as C:\dev. Variables such as %%USERPROFILE%% are not expanded`, r)}
			if hasControl(r) {
				e.Hint = backslashHint
			}
			return Config{}, e
		}
		if hasControl(r) {
			return Config{}, &ConfigError{Msg: fmt.Sprintf(`"roots" entry %q has a control character in it`, r), Hint: backslashHint}
		}
		roots[i] = filepath.Clean(r)
	}
	cfg.Roots = roots
	if cfg.MaxDepth < 0 || cfg.MaxDepth > maxDepthLimit {
		return Config{}, &ConfigError{Msg: fmt.Sprintf(`"maxDepth" is %d, but it must be from 0 to %d`, cfg.MaxDepth, maxDepthLimit)}
	}
	for _, x := range cfg.Exclude {
		if x == "" || strings.ContainsAny(x, `\/`) {
			return Config{}, &ConfigError{Msg: fmt.Sprintf(`"exclude" entry %q must be a folder name only, not empty and without \ or /`, x)}
		}
	}
	if cfg.Exclude == nil {
		cfg.Exclude = []string{}
	}
	return cfg, nil
}

func hasControl(s string) bool {
	return strings.IndexFunc(s, unicode.IsControl) >= 0
}

// jsonError turns an error from encoding/json into a ConfigError.
func jsonError(data []byte, err error) *ConfigError {
	var syn *json.SyntaxError
	var typ *json.UnmarshalTypeError
	switch {
	case errors.As(err, &syn):
		e := &ConfigError{Line: lineAt(data, int(syn.Offset)), Msg: syn.Error()}
		if strings.Contains(e.Msg, "invalid escape") || strings.Contains(e.Msg, "string escape code") || strings.Contains(e.Msg, "hexadecimal character escape") {
			e.Hint = backslashHint
		}
		return e
	case errors.As(err, &typ):
		e := &ConfigError{Line: lineAt(data, int(typ.Offset))}
		if typ.Field == "" {
			e.Msg = "the file must hold one object, { ... }"
		} else {
			e.Msg = fmt.Sprintf("%q should be %s, not %s", typ.Field, kindName(typ.Type.String()), typ.Value)
		}
		return e
	case errors.Is(err, io.ErrUnexpectedEOF):
		return &ConfigError{Line: lineAt(data, len(data)), Msg: "the file ends too soon, probably a missing } or ]"}
	}
	if name, ok := strings.CutPrefix(err.Error(), "json: unknown field "); ok {
		return &ConfigError{Line: lineOfText(data, []byte(name)), Msg: "unknown name " + name + `. The names are "roots", "maxDepth" and "exclude"`}
	}
	return &ConfigError{Msg: err.Error()}
}

func kindName(goType string) string {
	switch goType {
	case "[]string":
		return "a list of text values"
	case "int":
		return "a whole number"
	}
	return goType
}

// lineAt returns the 1-based line of the byte just before offset, which is where
// encoding/json reports its errors. It returns 0 when offset is not usable.
func lineAt(data []byte, offset int) int {
	if offset <= 0 {
		return 0
	}
	offset = min(offset, len(data))
	return 1 + bytes.Count(data[:offset-1], []byte("\n"))
}

// lineOfText returns the line where text first appears, or 0.
func lineOfText(data, text []byte) int {
	if len(text) == 0 {
		return 0
	}
	i := bytes.Index(data, text)
	if i < 0 {
		return 0
	}
	return 1 + bytes.Count(data[:i], []byte("\n"))
}

// LoadConfig reads the file at path. When the file does not exist it is created
// with the defaults. An existing file is never written, however broken it is.
func LoadConfig(path string) (Config, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		cfg := DefaultConfig()
		created, cerr := createConfig(path, cfg)
		if cerr != nil {
			return Config{}, cerr
		}
		if created {
			return cfg, nil
		}
		data, err = os.ReadFile(path) // another process created it first: read that one
	}
	if err != nil {
		return Config{}, fmt.Errorf("cannot read the config file %s: %w", path, err)
	}
	cfg, err := ParseConfig(data)
	if err != nil {
		var ce *ConfigError
		if errors.As(err, &ce) {
			ce.File = path
		}
		return Config{}, err
	}
	return cfg, nil
}

// createConfig writes the defaults to a file that does not exist yet. It reports
// false, without an error, when the file appeared in the meantime.
func createConfig(path string, cfg Config) (bool, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return false, fmt.Errorf("cannot create the config folder for %s: %w", path, err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if errors.Is(err, fs.ErrExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("cannot create the config file %s: %w", path, err)
	}
	text, _ := json.MarshalIndent(cfg, "", "  ")
	_, werr := f.Write(append(text, '\n'))
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		return false, fmt.Errorf("cannot write the config file %s: %w", path, werr)
	}
	return true, nil
}
