package main

import (
	"fmt"
	"math/rand"
	"os"
	"reflect"
	"strings"
	"testing"
	"unicode/utf16"

	"golang.org/x/sys/windows/registry"
)

// u16 builds raw registry bytes from UTF-16 units.
func u16(units ...uint16) []byte {
	b := make([]byte, 0, len(units)*2)
	for _, u := range units {
		b = append(b, byte(u), byte(u>>8))
	}
	return b
}

// u16s builds raw registry bytes for text, with n NULs at the end.
func u16s(s string, nuls int) []byte {
	units := utf16.Encode([]rune(s))
	for i := 0; i < nuls; i++ {
		units = append(units, 0)
	}
	return u16(units...)
}

// splitSeeds are the texts the split tests and the fuzzer start from.
var splitSeeds = []string{
	``, `;`, `;;`, `a`, `a;`, `a;;b`, `;a`, `a;b;;`, ` a ;b `, `"a;b";c`,
	`"a;b`, `a";b;"c`, `"";a`,
}

func TestSplitThenTextIsIdentical(t *testing.T) {
	for _, s := range splitSeeds {
		if got := Split(s).Text(); got != s {
			t.Errorf("Split(%q).Text() = %q", s, got)
		}
	}
}

func FuzzSplit(f *testing.F) {
	for _, s := range splitSeeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if got := Split(s).Text(); got != s {
			t.Errorf("Split(%q).Text() = %q", s, got)
		}
	})
}

func raws(l List) []string {
	out := []string{}
	for _, it := range l.Items {
		out = append(out, it.Raw)
	}
	return out
}

func TestSplitEntries(t *testing.T) {
	tests := []struct {
		in   string
		want []string
		tail string
	}{
		{``, []string{}, ""},
		{`;`, []string{""}, ";"},
		{`;;`, []string{"", ""}, ";"},
		{`a`, []string{"a"}, ""},
		{`a;`, []string{"a"}, ";"},
		{`a;b;`, []string{"a", "b"}, ";"},
		{`a;b;;`, []string{"a", "b", ""}, ";"},
		{`a;;b`, []string{"a", "", "b"}, ""},
		{` a ;b `, []string{" a ", "b "}, ""},
		{`"";a`, []string{`""`, "a"}, ""},
	}
	for _, tc := range tests {
		l := Split(tc.in)
		if !reflect.DeepEqual(raws(l), tc.want) || l.tail != tc.tail {
			t.Errorf("Split(%q) = %q tail %q, want %q tail %q", tc.in, raws(l), l.tail, tc.want, tc.tail)
		}
		for i, it := range l.Items {
			if it.Orig != i+1 {
				t.Errorf("Split(%q) item %d has Orig %d", tc.in, i, it.Orig)
			}
		}
	}
}

func TestSplitQuotes(t *testing.T) {
	tests := []struct {
		in   string
		want []string
	}{
		{`"a;b";c`, []string{`"a;b"`, "c"}},
		{`  "a;b"  ;c`, []string{`  "a;b"  `, "c"}},
		{`"a;b;c`, []string{`"a`, "b", "c"}},
		{`a";b;"c`, []string{`a"`, "b", `"c`}},
		{`"a;b"x;c`, []string{`"a`, `b"x`, "c"}}, // the closing quote is followed by text
		{`"a;b";`, []string{`"a;b"`}},
	}
	for _, tc := range tests {
		if got := raws(Split(tc.in)); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("Split(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestEditBytes(t *testing.T) {
	for _, tail := range []string{"", ";"} {
		cases := []struct {
			name string
			in   string
			edit func(List) List
			want string // without the tail
		}{
			{"remove first", `a;b;c`, func(l List) List { return l.Remove(0) }, `b;c`},
			{"remove middle", `a;b;c`, func(l List) List { return l.Remove(1) }, `a;c`},
			{"remove last", `a;b;c`, func(l List) List { return l.Remove(2) }, `a;b`},
			{"remove blank", `a;;c`, func(l List) List { return l.Remove(1) }, `a;c`},
			{"replace", `a;b;c`, func(l List) List { return l.Replace(1, `X Y`) }, `a;X Y;c`},
			{"replace keeps spaces elsewhere", ` a ;b; c`, func(l List) List { return l.Replace(1, `X`) }, ` a ;X; c`},
			{"move down", `a;b;c`, func(l List) List { return l.Move(0, +1) }, `b;a;c`},
			{"move up", `a;b;c`, func(l List) List { return l.Move(2, -1) }, `a;c;b`},
			{"move up at the top", `a;b;c`, func(l List) List { return l.Move(0, -1) }, `a;b;c`},
			{"move down at the end", `a;b;c`, func(l List) List { return l.Move(2, +1) }, `a;b;c`},
			{"nothing", `a;b;c`, func(l List) List { return l }, `a;b;c`},
		}
		for _, tc := range cases {
			got := tc.edit(Split(tc.in + tail)).Text()
			if got != tc.want+tail {
				t.Errorf("%s (tail %q): got %q, want %q", tc.name, tail, got, tc.want+tail)
			}
		}
	}
}

func TestRemoveTheOnlyEntry(t *testing.T) {
	for _, in := range []string{`a`, `a;`, `;`} {
		if got := Split(in).Remove(0).Text(); got != "" {
			t.Errorf("removing the only entry of %q left %q", in, got)
		}
	}
}

func TestEditKeepsVarEntries(t *testing.T) {
	const v = `%USERPROFILE%\go\bin`
	in := `C:\a;` + v + `;C:\b;C:\c`
	l := Split(in)
	for name, got := range map[string]string{
		"remove":  l.Remove(0).Text(),
		"replace": l.Replace(2, `C:\z`).Text(),
		"move":    l.Move(3, -1).Text(),
	} {
		if !strings.Contains(got, v) {
			t.Errorf("%s lost the entry: %q", name, got)
		}
	}
	if got := l.Replace(0, `C:\q`).Text(); got != `C:\q;`+v+`;C:\b;C:\c` {
		t.Errorf("replace changed other bytes: %q", got)
	}
}

func TestEditsDoNotChangeTheOldList(t *testing.T) {
	l := Split(`a;b;c;`)
	before := l.Text()
	items := append([]Item(nil), l.Items...)
	_ = l.Remove(0)
	_ = l.Replace(1, "X")
	_ = l.Move(0, +1)
	_ = l.Move(2, -1)
	if l.Text() != before || !reflect.DeepEqual(l.Items, items) {
		t.Errorf("the list changed: %q %+v", l.Text(), l.Items)
	}
}

func TestParseValueProblems(t *testing.T) {
	tests := []struct {
		name    string
		typ     uint32
		data    []byte
		text    string
		problem bool
	}{
		{"plain", registry.SZ, u16s(`a;b`, 1), `a;b`, false},
		{"expand", registry.EXPAND_SZ, u16s(`%X%;b`, 1), `%X%;b`, false},
		{"no NUL at the end", registry.EXPAND_SZ, u16s(`a;b`, 0), `a;b`, false},
		{"two NULs at the end", registry.EXPAND_SZ, u16s(`a;b`, 2), `a;b`, false},
		{"empty", registry.EXPAND_SZ, nil, ``, false},
		{"only a NUL", registry.SZ, u16s(``, 1), ``, false},
		{"binary", registry.BINARY, []byte{1, 2, 3}, ``, true},
		{"multi string", registry.MULTI_SZ, u16s(`a;b`, 2), ``, true},
		{"odd bytes", registry.SZ, append(u16s(`a`, 1), 0x41), ``, true},
		{"text after a NUL", registry.EXPAND_SZ, append(u16s(`a`, 1), u16s(`b`, 1)...), ``, true},
		{"lone high surrogate", registry.SZ, u16(0x61, 0xD800, 0x62, 0), ``, true},
		{"lone low surrogate", registry.SZ, u16(0x61, 0xDC00, 0), ``, true},
		{"high surrogate at the end", registry.SZ, u16(0x61, 0xD800), ``, true},
		{"good surrogate pair", registry.SZ, u16s("a\U0001F600", 1), "a\U0001F600", false},
	}
	for _, tc := range tests {
		v := ParseValue(tc.typ, tc.data)
		if !v.Exists || v.Type != tc.typ || string(v.Data) != string(tc.data) {
			t.Errorf("%s: Exists/Type/Data not kept: %+v", tc.name, v)
		}
		if (v.Problem != "") != tc.problem {
			t.Errorf("%s: Problem = %q, want problem %v", tc.name, v.Problem, tc.problem)
		}
		if v.Text != tc.text {
			t.Errorf("%s: Text = %q, want %q", tc.name, v.Text, tc.text)
		}
	}
}

func TestParseValueCopiesTheBytes(t *testing.T) {
	data := u16s(`abc`, 1)
	v := ParseValue(registry.SZ, data)
	data[0] = 'X'
	if v.Text != "abc" || v.Data[0] != 'a' {
		t.Errorf("value changed with its source: %+v", v)
	}
}

func TestTextValueRefusesNULAndBadText(t *testing.T) {
	if _, err := TextValue(registry.EXPAND_SZ, "a\x00b"); err == nil {
		t.Error("a NUL in the text was accepted")
	}
	if _, err := TextValue(registry.EXPAND_SZ, "a\xffb"); err == nil {
		t.Error("invalid UTF-8 was accepted")
	}
	if _, err := TextValue(registry.BINARY, "a"); err == nil {
		t.Error("a non-text type was accepted")
	}
	v, err := TextValue(registry.EXPAND_SZ, `%A%;日本`)
	if err != nil {
		t.Fatal(err)
	}
	if !v.Exists || v.Problem != "" || v.Text != `%A%;日本` || v.Type != registry.EXPAND_SZ {
		t.Errorf("value %+v", v)
	}
	if string(v.Data) != string(u16s(`%A%;日本`, 1)) {
		t.Errorf("data %v does not end in exactly one NUL", v.Data)
	}
	back := ParseValue(v.Type, v.Data)
	if !back.Same(v) || back.Text != v.Text {
		t.Errorf("round trip changed the value: %+v", back)
	}
}

func TestValueSame(t *testing.T) {
	a := ParseValue(registry.SZ, u16s("a", 1))
	if !a.Same(ParseValue(registry.SZ, u16s("a", 1))) {
		t.Error("equal values differ")
	}
	if a.Same(ParseValue(registry.EXPAND_SZ, u16s("a", 1))) {
		t.Error("type ignored")
	}
	if a.Same(ParseValue(registry.SZ, u16s("a", 2))) {
		t.Error("data ignored")
	}
	if a.Same(Value{}) || (Value{}).Same(a) || !(Value{}).Same(Value{}) {
		t.Error("existence ignored")
	}
}

func TestDiffIsEmptyOnlyWhenTextIsEqual(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	words := []string{"a", "b", "c", "", "a", "%X%\\b", " d"}
	for run := 0; run < 1000; run++ {
		var parts []string
		for i, n := 0, rng.Intn(7); i < n; i++ {
			parts = append(parts, words[rng.Intn(len(words))])
		}
		text := strings.Join(parts, ";")
		if rng.Intn(2) == 0 {
			text += ";"
		}
		before := Split(text)
		after := before
		for i, n := 0, rng.Intn(5); i < n && len(after.Items) > 0; i++ {
			k := rng.Intn(len(after.Items))
			switch rng.Intn(3) {
			case 0:
				after = after.Remove(k)
			case 1:
				after = after.Replace(k, words[rng.Intn(len(words))])
			default:
				after = after.Move(k, []int{-1, 1}[rng.Intn(2)])
			}
		}
		changes := Diff(before, after)
		if (len(changes) == 0) != (before.Text() == after.Text()) {
			t.Fatalf("run %d: %q -> %q: %d changes", run, before.Text(), after.Text(), len(changes))
		}
	}
}

func TestDiffNamesOneMove(t *testing.T) {
	var parts []string
	for i := 1; i <= 12; i++ {
		parts = append(parts, string(rune('a'+i-1)))
	}
	before := Split(strings.Join(parts, ";"))
	after := before
	for i := 9; i >= 2; i-- { // line 10 up to line 2, one step at a time
		after = after.Move(i, -1)
	}
	changes := Diff(before, after)
	if len(changes) != 1 || changes[0].Kind != Moved || changes[0].From != 10 || changes[0].To != 2 || changes[0].New != "j" {
		t.Fatalf("changes: %+v", changes)
	}
	// And the other direction: line 2 down to line 10.
	after = before
	for i := 1; i < 9; i++ {
		after = after.Move(i, +1)
	}
	changes = Diff(before, after)
	if len(changes) != 1 || changes[0].Kind != Moved || changes[0].From != 2 || changes[0].To != 10 {
		t.Fatalf("changes: %+v", changes)
	}
}

func TestDiffKinds(t *testing.T) {
	before := Split(`a;b;c;d;e`)
	after := before.Remove(1).Replace(1, `C`).Move(2, -1).Move(0, +1) // a;C;d;e -> after moves
	// a;c;d;e -> a;C;d;e -> a;d;C;e -> d;a;C;e
	after.Items = append(after.Items, Item{Raw: "new"})
	changes := Diff(before, after)
	kinds := map[ChangeKind]int{}
	for _, c := range changes {
		kinds[c.Kind]++
	}
	if kinds[Removed] != 1 || kinds[Replaced] != 1 || kinds[Added] != 1 || kinds[Moved] < 1 {
		t.Errorf("changes: %+v", changes)
	}
	for _, c := range changes {
		switch c.Kind {
		case Removed:
			if c.From != 2 || c.Old != "b" {
				t.Errorf("removed: %+v", c)
			}
		case Replaced:
			if c.From != 3 || c.Old != "c" || c.New != "C" {
				t.Errorf("replaced: %+v", c)
			}
		case Added:
			if c.To != 5 || c.New != "new" {
				t.Errorf("added: %+v", c)
			}
		}
	}
}

func TestDiffReplacedAndMovedGivesTwoChanges(t *testing.T) {
	before := Split(`a;b;c`)
	after := before.Replace(2, `C`).Move(2, -1).Move(1, -1) // c -> C, then to the front
	changes := Diff(before, after)
	var replaced, moved int
	for _, c := range changes {
		switch c.Kind {
		case Replaced:
			replaced++
		case Moved:
			moved++
		}
	}
	if replaced != 1 || moved != 1 || len(changes) != 2 {
		t.Errorf("changes: %+v", changes)
	}
}

func TestDiffTail(t *testing.T) {
	before := Split(`a;b;`)
	after := Split(`a;b`)
	after = Match(before, after)
	changes := Diff(before, after)
	if len(changes) != 1 || changes[0].Kind != Tail || changes[0].Old != ";" || changes[0].New != "" {
		t.Errorf("changes: %+v", changes)
	}
}

func TestMatchPairsEqualTextsFirstToFirst(t *testing.T) {
	before := Split(`a;b;a;c`)
	after := Match(before, Split(`c;a;a;x`))
	got := []int{}
	for _, it := range after.Items {
		got = append(got, it.Orig)
	}
	if !reflect.DeepEqual(got, []int{4, 1, 3, 0}) {
		t.Errorf("Orig values %v", got)
	}
	if after.Text() != `c;a;a;x` {
		t.Errorf("text changed: %q", after.Text())
	}
}

// ---- task 2: expanding, duplicates and rows ----

func testEnv() Env {
	return Env{"USERPROFILE": `C:\Users\dn`, "LOCALAPPDATA": `C:\Users\dn\AppData\Local`, "SYSTEMROOT": `C:\Windows`}
}

func TestExpandMatchesWindows(t *testing.T) {
	env := Env{}
	for _, kv := range os.Environ() {
		if i := strings.IndexByte(kv[1:], '='); i >= 0 { // names like "=C:" start with =
			env[strings.ToUpper(kv[:i+1])] = kv[i+2:]
		}
	}
	if env["USERPROFILE"] == "" {
		t.Skip("USERPROFILE is not set")
	}
	for _, in := range []string{
		`%USERPROFILE%\x`, `%userprofile%`, `%NOPE%\x`, `%%`, `a%`, `%USERPROFILE`,
		`%%USERPROFILE%%`, `%NOPE%USERPROFILE%`, ``, `plain`, `%USERPROFILE%%USERPROFILE%`,
		`%NOPE%%USERPROFILE%`, `x%USERPROFILE%y%`, `%%%`,
	} {
		want, err := registry.ExpandString(in)
		if err != nil {
			t.Fatal(err)
		}
		if got := env.Expand(in); got != want {
			t.Errorf("Expand(%q) = %q, Windows gives %q", in, got, want)
		}
	}
}

func TestDuplicates(t *testing.T) {
	env := testEnv()
	snap := func(user, machine string) (List, Snapshot) {
		u, _ := TextValue(registry.EXPAND_SZ, user)
		m, _ := TextValue(registry.EXPAND_SZ, machine)
		return Split(user), Snapshot{User: u, Machine: m, Env: env}
	}
	statuses := func(rows []Row) []Status {
		var out []Status
		for _, r := range rows {
			out = append(out, r.Status)
		}
		return out
	}
	d, ok := StatusDuplicate, StatusChecking
	tests := []struct {
		name          string
		user, machine string
		wantU, wantM  []Status
	}{
		{"case", `C:\A;c:\a`, ``, []Status{ok, d}, nil},
		{"trailing backslash", `C:\a;C:\a\`, ``, []Status{ok, d}, nil},
		{"forward slash", `C:\a\b;C:/a/b`, ``, []Status{ok, d}, nil},
		{"doubled backslash", `C:\a\b;C:\\a\\b`, ``, []Status{ok, d}, nil},
		{"var form", `%USERPROFILE%\go;C:\Users\dn\go`, ``, []Status{ok, d}, nil},
		{"var form reversed", `C:\Users\dn\go;%userprofile%\go`, ``, []Status{ok, d}, nil},
		{"quotes and spaces", `C:\a;" C:\a "`, ``, []Status{ok, d}, nil},
		{"user repeats machine", `C:\a;C:\b`, `C:\x;C:\A`, []Status{d, ok}, []Status{ok, ok}},
		{"machine entry is never flagged for a user copy", `C:\a`, `C:\a`, []Status{d}, []Status{ok}},
		{"three copies flag two", `C:\a;C:\A;C:\a\`, ``, []Status{ok, d, d}, nil},
		{"within machine", ``, `C:\a;C:\a`, nil, []Status{ok, d}},
		{"prefix is not a duplicate", `C:\a;C:\ab`, ``, []Status{ok, ok}, nil},
		{"empty is empty, not duplicate", `;;C:\a`, ``, []Status{StatusEmpty, StatusEmpty, ok}, nil},
	}
	for _, tc := range tests {
		l, s := snap(tc.user, tc.machine)
		gu, gm := Rows(l, s, nil)
		if !reflect.DeepEqual(statuses(gu), tc.wantU) || !reflect.DeepEqual(statuses(gm), tc.wantM) {
			t.Errorf("%s: user %v machine %v, want %v %v", tc.name, statuses(gu), statuses(gm), tc.wantU, tc.wantM)
		}
	}
	// What the flagged row points to.
	l, s := snap(`C:\a;C:\b;c:\B`, `C:\m;C:\A`)
	gu, gm := Rows(l, s, nil)
	if gu[0].DuplicateOf != "machine line 2" || gu[0].Status != StatusDuplicate {
		t.Errorf("user line 1: %+v", gu[0])
	}
	if gu[2].DuplicateOf != "user line 2" || gu[2].Line != 3 || gu[2].Scope != "user" {
		t.Errorf("user line 3: %+v", gu[2])
	}
	if gm[1].Status != StatusChecking || gm[1].Scope != "machine" || gm[1].Line != 2 {
		t.Errorf("machine line 2: %+v", gm[1])
	}
	if !strings.Contains(gu[0].Note, "machine line 2") {
		t.Errorf("note %q", gu[0].Note)
	}
}

func TestPlainTextTypeDoesNotExpand(t *testing.T) {
	env := testEnv()
	text := `%USERPROFILE%\x;C:\Users\dn\x`
	for typ, want := range map[uint32]Status{registry.EXPAND_SZ: StatusDuplicate, registry.SZ: StatusChecking} {
		u, _ := TextValue(typ, text)
		rows, _ := Rows(Split(text), Snapshot{User: u, Env: env}, nil)
		if rows[1].Status != want {
			t.Errorf("type %d: second row is %q, want %q", typ, rows[1].Status, want)
		}
	}
}

func TestRowsUseChecks(t *testing.T) {
	env := testEnv()
	text := `C:\a;C:\b; ;C:\c`
	u, _ := TextValue(registry.EXPAND_SZ, text)
	checks := map[CheckKey]Check{
		{`C:\a`, true}: {Folder: `C:\a`, Status: StatusOK},
		{`C:\b`, true}: {Folder: `C:\b`, Status: StatusMissing, Note: "gone", Suggestion: `C:\b2`},
	}
	rows, _ := Rows(Split(text), Snapshot{User: u, Env: env}, checks)
	want := []Status{StatusOK, StatusMissing, StatusEmpty, StatusChecking}
	for i, r := range rows {
		if r.Status != want[i] {
			t.Errorf("row %d: %q, want %q", i, r.Status, want[i])
		}
	}
	if rows[1].Note != "gone" || rows[1].Suggestion != `C:\b2` || rows[1].Folder != `C:\b` || rows[1].Entry != `C:\b` {
		t.Errorf("row: %+v", rows[1])
	}
	if rows[2].Entry != " " {
		t.Errorf("entry text not kept exactly: %q", rows[2].Entry)
	}
}

func TestSuggestionAlreadyListed(t *testing.T) {
	env := testEnv()
	var parts []string
	for i := 1; i <= 17; i++ {
		parts = append(parts, fmt.Sprintf(`C:\p%d`, i))
	}
	old := `C:\Users\dn\AppData\Local\Microsoft\WinGet\Packages\Gyan.FFmpeg_x\ffmpeg-8.1.2-full_build\bin`
	nu := `C:\Users\dn\AppData\Local\Microsoft\WinGet\Packages\Gyan.FFmpeg_x\ffmpeg-9.1-full_build\bin`
	parts[12] = old
	parts = append(parts, strings.ToUpper(nu)+`\`) // line 18, a different spelling
	text := strings.Join(parts, ";")
	u, _ := TextValue(registry.EXPAND_SZ, text)
	checks := map[CheckKey]Check{{old, true}: {Folder: old, Status: StatusMissing, Suggestion: nu}}
	rows, _ := Rows(Split(text), Snapshot{User: u, Env: env}, checks)
	if rows[12].SuggestionAt != "user line 18" {
		t.Errorf("SuggestionAt = %q", rows[12].SuggestionAt)
	}
	// A suggestion that is not listed has no SuggestionAt.
	checks[CheckKey{old, true}] = Check{Folder: old, Status: StatusMissing, Suggestion: `C:\elsewhere`}
	rows, _ = Rows(Split(text), Snapshot{User: u, Env: env}, checks)
	if rows[12].SuggestionAt != "" {
		t.Errorf("SuggestionAt = %q", rows[12].SuggestionAt)
	}
	// A suggestion that is in the machine list.
	m, _ := TextValue(registry.EXPAND_SZ, `C:\m1;`+nu)
	checks[CheckKey{old, true}] = Check{Folder: old, Status: StatusMissing, Suggestion: nu}
	rows, _ = Rows(Split(text), Snapshot{User: u, Machine: m, Env: env}, checks)
	if rows[12].SuggestionAt != "machine line 2" {
		t.Errorf("SuggestionAt = %q", rows[12].SuggestionAt)
	}
}

func TestIssueCount(t *testing.T) {
	want := map[Status]bool{
		StatusMissing: true, StatusEmpty: true, StatusDuplicate: true,
		StatusOK: false, StatusKept: false, StatusUnavailable: false, StatusChecking: false,
	}
	for s, w := range want {
		if s.Issue() != w {
			t.Errorf("%s.Issue() = %v", s, !w)
		}
	}
}

func TestConsistent(t *testing.T) {
	for _, s := range splitSeeds {
		if !Split(s).Consistent() {
			t.Errorf("Split(%q) is not consistent with its own text", s)
		}
	}
	// Moving a blank entry to the end makes it the tail: the same text.
	l := Split(`a;;b`).Move(1, +1)
	if l.Text() != `a;b;` || !l.Consistent() {
		t.Errorf("blank moved to the end: %q consistent %v", l.Text(), l.Consistent())
	}
	if l := Split(`a;b;`).Remove(0); !l.Consistent() {
		t.Error("removing from a list with a tail")
	}
	// Removing the entry between two stray quotes joins what is left into one quoted entry.
	l = Split(`"x;y"z;q"`)
	if len(l.Items) != 3 {
		t.Fatalf("setup: %q", raws(l))
	}
	if l.Remove(1).Consistent() {
		t.Errorf("a removal that joins entries was accepted: %q", l.Remove(1).Text())
	}
	if !l.Remove(0).Consistent() || !l.Remove(2).Consistent() {
		t.Error("harmless removals refused")
	}
}
