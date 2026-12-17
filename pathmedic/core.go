package main

import (
	"bytes"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"golang.org/x/sys/windows/registry"
)

// Value is one registry value, exactly as stored.
type Value struct {
	Exists  bool
	Type    uint32 // registry.SZ, registry.EXPAND_SZ, or something else
	Data    []byte // raw bytes
	Text    string // decoded text, up to the first NUL
	Problem string // why this value must not be edited; "" when it may be
}

// ParseValue reads the raw bytes of a registry value. It never fails: a value
// that must not be edited gets a Problem, and its Text is left empty so that
// nothing built from it can lose text without saying so.
func ParseValue(typ uint32, data []byte) Value {
	v := Value{Exists: true, Type: typ, Data: append([]byte(nil), data...)}
	switch {
	case typ != registry.SZ && typ != registry.EXPAND_SZ:
		v.Problem = "the value is not text (registry type " + typeName(typ) + ")"
		return v
	case len(data)%2 != 0:
		v.Problem = "the value has an odd number of bytes, so it is not valid text"
		return v
	}
	units := make([]uint16, len(data)/2)
	for i := range units {
		units[i] = uint16(data[2*i]) | uint16(data[2*i+1])<<8
	}
	end := len(units)
	for i, u := range units {
		if u == 0 {
			end = i
			break
		}
	}
	for _, u := range units[min(end+1, len(units)):] {
		if u != 0 {
			v.Problem = "the value has more text after a NUL character, which a save would lose"
			return v
		}
	}
	if !validUTF16(units[:end]) {
		v.Problem = "the value is not valid UTF-16 text"
		return v
	}
	v.Text = string(utf16.Decode(units[:end]))
	return v
}

// validUTF16 reports whether every surrogate has its partner.
func validUTF16(units []uint16) bool {
	for i := 0; i < len(units); i++ {
		u := units[i]
		switch {
		case u >= 0xD800 && u < 0xDC00:
			if i+1 >= len(units) || units[i+1] < 0xDC00 || units[i+1] > 0xDFFF {
				return false
			}
			i++
		case u >= 0xDC00 && u <= 0xDFFF:
			return false
		}
	}
	return true
}

func typeName(typ uint32) string {
	switch typ {
	case registry.NONE:
		return "REG_NONE"
	case registry.SZ:
		return "REG_SZ"
	case registry.EXPAND_SZ:
		return "REG_EXPAND_SZ"
	case registry.BINARY:
		return "REG_BINARY"
	case registry.DWORD:
		return "REG_DWORD"
	case registry.MULTI_SZ:
		return "REG_MULTI_SZ"
	case registry.QWORD:
		return "REG_QWORD"
	}
	return fmt.Sprintf("%d", typ)
}

// TextValue builds the value to store for text: UTF-16 with one NUL at the end.
func TextValue(typ uint32, text string) (Value, error) {
	if typ != registry.SZ && typ != registry.EXPAND_SZ {
		return Value{}, errors.New("only REG_SZ and REG_EXPAND_SZ can hold PATH text")
	}
	if strings.ContainsRune(text, 0) {
		return Value{}, errors.New("the text contains a NUL character")
	}
	if !utf8.ValidString(text) {
		return Value{}, errors.New("the text is not valid UTF-8")
	}
	units := append(utf16.Encode([]rune(text)), 0)
	data := make([]byte, 0, len(units)*2)
	for _, u := range units {
		data = append(data, byte(u), byte(u>>8))
	}
	return Value{Exists: true, Type: typ, Data: data, Text: text}, nil
}

// Same reports whether two values are stored identically.
func (v Value) Same(o Value) bool {
	return v.Exists == o.Exists && v.Type == o.Type && bytes.Equal(v.Data, o.Data)
}

// Item is one PATH entry. Raw is its exact text.
type Item struct {
	Raw  string
	Orig int // line when loaded, from 1; 0 when new
}

// List is a PATH split into entries. tail is "" or ";" (one ; at the very end).
type List struct {
	Items []Item
	tail  string
}

// Split cuts PATH text at every ;, keeping empty entries and every space. Text
// always gives back exactly the text that was split.
func Split(text string) List {
	var l List
	if text == "" {
		return l
	}
	for i := 0; ; {
		end := entryEnd(text, i)
		l.Items = append(l.Items, Item{Raw: text[i:end], Orig: len(l.Items) + 1})
		if end == len(text) {
			break
		}
		if end+1 == len(text) {
			l.tail = ";"
			break
		}
		i = end + 1
	}
	return l
}

// entryEnd returns the index of the ; that ends the entry starting at i, or
// len(text). A quoted entry may hold ; only when it starts with a quote (after
// spaces) and the next quote is followed by spaces and then ; or the end. Any
// other quote is an ordinary character, so a stray quote cannot swallow the
// entries after it.
func entryEnd(text string, i int) int {
	j := i
	for j < len(text) && text[j] == ' ' {
		j++
	}
	if j < len(text) && text[j] == '"' {
		if q := strings.IndexByte(text[j+1:], '"'); q >= 0 {
			k := j + 1 + q + 1
			for k < len(text) && text[k] == ' ' {
				k++
			}
			if k == len(text) || text[k] == ';' {
				return k
			}
		}
	}
	if p := strings.IndexByte(text[i:], ';'); p >= 0 {
		return i + p
	}
	return len(text)
}

// Text joins the entries back into PATH text.
func (l List) Text() string {
	if len(l.Items) == 0 {
		return ""
	}
	parts := make([]string, len(l.Items))
	for i, it := range l.Items {
		parts[i] = it.Raw
	}
	return strings.Join(parts, ";") + l.tail
}

// Consistent reports whether splitting the text of l gives back the same
// entries. A removal or move can join a stray quote with a later one, so that
// the saved text would read as fewer entries than were on screen.
func (l List) Consistent() bool {
	a, b := l.normal(), Split(l.Text()).normal()
	if len(a.Items) != len(b.Items) || a.tail != b.tail {
		return false
	}
	for i := range a.Items {
		if a.Items[i].Raw != b.Items[i].Raw {
			return false
		}
	}
	return true
}

// normal writes a list in the one form that its text has: a blank last entry with
// no tail is the same text as a tail, and an empty list has no tail.
func (l List) normal() List {
	n := l.clone()
	if n.tail == "" && len(n.Items) > 0 && n.Items[len(n.Items)-1].Raw == "" {
		n.Items, n.tail = n.Items[:len(n.Items)-1], ";"
	}
	if len(n.Items) == 0 {
		n.tail = ""
	}
	return n
}

func (l List) clone() List {
	return List{Items: append([]Item(nil), l.Items...), tail: l.tail}
}

// Remove returns l without entry i. The old list is not changed.
func (l List) Remove(i int) List {
	n := l.clone()
	if i < 0 || i >= len(n.Items) {
		return n
	}
	n.Items = append(n.Items[:i], n.Items[i+1:]...)
	if len(n.Items) == 0 {
		n.tail = ""
	}
	return n
}

// Replace returns l with the text of entry i changed. It keeps Orig.
func (l List) Replace(i int, raw string) List {
	n := l.clone()
	if i >= 0 && i < len(n.Items) {
		n.Items[i].Raw = raw
	}
	return n
}

// Move swaps entry i with its neighbour, d being -1 or +1. At the ends the
// list is unchanged.
func (l List) Move(i, d int) List {
	n := l.clone()
	j := i + d
	if (d != -1 && d != 1) || i < 0 || i >= len(n.Items) || j < 0 || j >= len(n.Items) {
		return n
	}
	n.Items[i], n.Items[j] = n.Items[j], n.Items[i]
	return n
}

// ChangeKind says what happened to an entry.
type ChangeKind int

const (
	Removed ChangeKind = iota
	Replaced
	Moved
	Added
	Tail
)

// Change is one difference between two lists. From is a line in the old list
// and To a line in the new one; the one that does not apply is 0.
type Change struct {
	Kind     ChangeKind
	From, To int
	Old, New string
}

// Diff lists what has to happen to turn before into after, using Orig to know
// which entry is which. It is empty exactly when the texts are equal.
func Diff(before, after List) []Change {
	if before.Text() == after.Text() {
		return nil
	}
	byOrig := map[int]int{} // Orig -> index in before
	for i, it := range before.Items {
		byOrig[it.Orig] = i
	}
	type pair struct{ b, a int }
	var matched []pair
	seen := map[int]bool{}
	var changes []Change
	for a, it := range after.Items {
		b, ok := byOrig[it.Orig]
		if it.Orig == 0 || !ok || seen[b] {
			changes = append(changes, Change{Kind: Added, To: a + 1, New: it.Raw})
			continue
		}
		seen[b] = true
		matched = append(matched, pair{b, a})
	}
	for b, it := range before.Items {
		if !seen[b] {
			changes = append(changes, Change{Kind: Removed, From: b + 1, Old: it.Raw})
		}
	}
	seq := make([]int, len(matched))
	for i, p := range matched {
		seq[i] = p.b
	}
	stays := longestIncreasing(seq)
	for i, p := range matched {
		old, now := before.Items[p.b].Raw, after.Items[p.a].Raw
		if old != now {
			changes = append(changes, Change{Kind: Replaced, From: p.b + 1, To: p.a + 1, Old: old, New: now})
		}
		if !stays[i] {
			changes = append(changes, Change{Kind: Moved, From: p.b + 1, To: p.a + 1, Old: old, New: now})
		}
	}
	if before.tail != after.tail {
		changes = append(changes, Change{Kind: Tail, Old: before.tail, New: after.tail})
	}
	sortChanges(changes)
	return changes
}

// sortChanges orders changes for display: removals and replacements by old
// line, then moves, then additions by new line, then the tail.
func sortChanges(cs []Change) {
	rank := func(c Change) int {
		switch c.Kind {
		case Removed, Replaced:
			return 0
		case Moved:
			return 1
		case Added:
			return 2
		}
		return 3
	}
	key := func(c Change) int {
		if c.Kind == Added {
			return c.To
		}
		return c.From
	}
	for i := 1; i < len(cs); i++ { // insertion sort: stable, and lists are short
		for j := i; j > 0; j-- {
			a, b := cs[j-1], cs[j]
			if rank(a) < rank(b) || (rank(a) == rank(b) && key(a) <= key(b)) {
				break
			}
			cs[j-1], cs[j] = b, a
		}
	}
}

// longestIncreasing marks the entries of seq (distinct numbers) that form a
// longest increasing run. Ties go to the earliest run, so the answer is the
// same every time.
func longestIncreasing(seq []int) []bool {
	n := len(seq)
	length := make([]int, n)
	prev := make([]int, n)
	best := -1
	for i := range seq {
		length[i], prev[i] = 1, -1
		for j := 0; j < i; j++ {
			if seq[j] < seq[i] && length[j]+1 > length[i] {
				length[i], prev[i] = length[j]+1, j
			}
		}
		if best < 0 || length[i] > length[best] {
			best = i
		}
	}
	keep := make([]bool, n)
	for i := best; i >= 0; i = prev[i] {
		keep[i] = true
	}
	return keep
}

// Match returns after with Orig set to the line of the entry in before that has
// equal text, pairing equal texts first to first. Entries with no partner get
// 0. It is for a restore, which knows only the new text.
func Match(before, after List) List {
	n := after.clone()
	used := make([]bool, len(before.Items))
	for i, it := range n.Items {
		n.Items[i].Orig = 0
		for b, bt := range before.Items {
			if !used[b] && bt.Raw == it.Raw {
				used[b] = true
				n.Items[i].Orig = bt.Orig
				break
			}
		}
	}
	return n
}

// Env is the environment used to expand %NAME% for checking. Names are upper case.
type Env map[string]string

// Expand replaces %NAME% the way Windows does: names ignore case, an unknown
// %NAME% stays as written, and its second % can start the next name.
func (e Env) Expand(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		if s[i] != '%' {
			b.WriteByte(s[i])
			i++
			continue
		}
		j := strings.IndexByte(s[i+1:], '%')
		if j < 0 {
			b.WriteString(s[i:])
			break
		}
		name := s[i+1 : i+1+j]
		if val, ok := e[strings.ToUpper(name)]; ok && name != "" {
			b.WriteString(val)
			i += j + 2
			continue
		}
		b.WriteString(s[i : i+1+j]) // "%name" as written; the closing % starts the next name
		i += 1 + j
	}
	return b.String()
}

// Status is the health of one entry.
type Status string

const (
	StatusOK          Status = "ok"
	StatusMissing     Status = "missing"
	StatusEmpty       Status = "empty"
	StatusDuplicate   Status = "duplicate"
	StatusUnavailable Status = "unavailable"
	StatusKept        Status = "kept"
	StatusChecking    Status = "checking"
)

// Issue reports whether the status counts as a problem to fix.
func (s Status) Issue() bool {
	return s == StatusMissing || s == StatusEmpty || s == StatusDuplicate
}

// Row is one entry as shown and as printed by --json.
type Row struct {
	Scope        string `json:"scope"`  // "user" or "machine"
	Line         int    `json:"line"`   // position in the current list, from 1
	Entry        string `json:"entry"`  // exact text
	Folder       string `json:"folder"` // the folder that was checked
	Status       Status `json:"status"`
	Note         string `json:"note"`
	Suggestion   string `json:"suggestion"`   // full text of the replacement entry
	SuggestionAt string `json:"suggestionAt"` // "user line 18" when that folder is already listed
	DuplicateOf  string `json:"duplicateOf"`  // "machine line 4"
}

// Check is the result of looking at one entry on disk.
type Check struct {
	Folder     string
	Status     Status
	Note       string
	Suggestion string
}

// CheckKey identifies a check. Expand is false for a plain REG_SZ value, where
// %NAME% is not replaced.
type CheckKey struct {
	Raw    string
	Expand bool
}

// Snapshot is what was read from the registry.
type Snapshot struct {
	User, Machine Value
	Env           Env
}

// dupKey is the text two entries must share to be the same folder: expanded,
// without spaces and quotes, and with a cleaned separator and case.
func dupKey(env Env, raw string, expand bool) string {
	s := raw
	if expand {
		s = env.Expand(s)
	}
	s = strings.TrimSpace(strings.ReplaceAll(strings.TrimSpace(s), `"`, ""))
	return strings.ToLower(filepath.Clean(s))
}

// Rows builds the rows for the user list on screen and the machine list read
// from Snapshot. Windows puts the machine PATH in front of the user PATH, so
// the later copy of a folder is the one flagged, and the first never is.
func Rows(user List, s Snapshot, checks map[CheckKey]Check) (userRows, machineRows []Row) {
	machine := Split(s.Machine.Text)
	mExp := s.Machine.Type == registry.EXPAND_SZ
	uExp := s.User.Type == registry.EXPAND_SZ

	type spot struct {
		scope string
		line  int
	}
	first := map[string]spot{} // key -> first place, in search order
	for _, l := range []struct {
		scope  string
		list   List
		expand bool
	}{{"machine", machine, mExp}, {"user", user, uExp}} {
		for i, it := range l.list.Items {
			if strings.TrimSpace(it.Raw) == "" {
				continue
			}
			k := dupKey(s.Env, it.Raw, l.expand)
			if _, ok := first[k]; !ok {
				first[k] = spot{l.scope, i + 1}
			}
		}
	}
	where := func(sp spot) string { return fmt.Sprintf("%s line %d", sp.scope, sp.line) }

	build := func(scope string, l List, expand bool, seen map[string]spot) []Row {
		var rows []Row
		for i, it := range l.Items {
			r := Row{Scope: scope, Line: i + 1, Entry: it.Raw}
			c, haveCheck := checks[CheckKey{it.Raw, expand}]
			if haveCheck {
				r.Folder = c.Folder
			}
			switch {
			case strings.TrimSpace(it.Raw) == "":
				r.Status = StatusEmpty
			default:
				k := dupKey(s.Env, it.Raw, expand)
				if sp, ok := seen[k]; ok {
					r.Status = StatusDuplicate
					r.DuplicateOf = where(sp)
					r.Note = "same folder as " + r.DuplicateOf
				} else {
					seen[k] = spot{scope, i + 1}
					if haveCheck {
						r.Status, r.Note, r.Suggestion = c.Status, c.Note, c.Suggestion
						if c.Suggestion != "" {
							if sp, ok := first[dupKey(s.Env, c.Suggestion, expand)]; ok {
								r.SuggestionAt = where(sp)
							}
						}
					} else {
						r.Status = StatusChecking
					}
				}
			}
			rows = append(rows, r)
		}
		return rows
	}
	seen := map[string]spot{}
	machineRows = build("machine", machine, mExp, seen)
	userRows = build("user", user, uExp, seen)
	return userRows, machineRows
}
