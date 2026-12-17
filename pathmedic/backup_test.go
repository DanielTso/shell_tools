package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows/registry"
)

var t0 = time.Date(2026, 12, 17, 14, 32, 5, 0, time.Local)

func testBackups(t *testing.T) Backups {
	t.Helper()
	return Backups{Dir: filepath.Join(t.TempDir(), "pathmedic", "backups"), Now: func() time.Time { return t0 }}
}

func TestBackupRoundTrip(t *testing.T) {
	long := strings.Repeat(`C:\Program Files\Long Folder\bin;`, 130)
	texts := []string{
		`%USERPROFILE%\go\bin;C:\a`, `C:\a&b;C:\<x>;"C:\q"`, `C:\日本\bin;C:\emoji😀`, `C:\a;C:\b;`, long, ``, `;`, `;;C:\a;;`,
	}
	for _, typ := range []uint32{registry.EXPAND_SZ, registry.SZ} {
		for _, text := range texts {
			b := testBackups(t)
			v := mustText(t, typ, text)
			id, err := b.Create(v, "before saving edits")
			if err != nil {
				t.Fatalf("%q: %v", text, err)
			}
			if id != "20261217-143205" {
				t.Errorf("id %q", id)
			}
			got, err := b.Get(id)
			if err != nil {
				t.Fatalf("%q: %v", text, err)
			}
			back, err := got.Value()
			if err != nil || !back.Same(v) || back.Text != text {
				t.Errorf("%q: value %+v, err %v", text, back, err)
			}
			if got.Reason != "before saving edits" || got.ID != id || got.Version != 1 || !got.Created.Equal(t0) {
				t.Errorf("fields: %+v", got)
			}
			if wantType := map[uint32]string{registry.EXPAND_SZ: "REG_EXPAND_SZ", registry.SZ: "REG_SZ"}[typ]; got.Type != wantType {
				t.Errorf("type %q", got.Type)
			}
			if got.Length != len(utf16Units(text)) {
				t.Errorf("length %d", got.Length)
			}
		}
	}
}

func utf16Units(s string) []uint16 { return u16Decode(u16s(s, 0)) }

func u16Decode(b []byte) []uint16 {
	out := make([]uint16, len(b)/2)
	for i := range out {
		out[i] = uint16(b[2*i]) | uint16(b[2*i+1])<<8
	}
	return out
}

func TestBackupFileIsReadableJSON(t *testing.T) {
	b := testBackups(t)
	id, err := b.Create(mustText(t, registry.EXPAND_SZ, `C:\a&b;<c>`), "before saving edits")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(b.Dir, id+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(raw, []byte("\n  \"")) {
		t.Errorf("not indented:\n%s", raw)
	}
	if !bytes.Contains(raw, []byte(`C:\\a&b;<c>`)) {
		t.Errorf("the text is not readable in the file:\n%s", raw)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"version", "id", "created", "reason", "type", "length", "text"} {
		if _, ok := m[k]; !ok {
			t.Errorf("field %q missing", k)
		}
	}
}

func TestBackupsInTheSameSecond(t *testing.T) {
	b := testBackups(t)
	var ids []string
	for i := 0; i < 3; i++ {
		id, err := b.Create(mustText(t, registry.EXPAND_SZ, strings.Repeat("a", i+1)), "r")
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if want := []string{"20261217-143205", "20261217-143205-2", "20261217-143205-3"}; !reflect.DeepEqual(ids, want) {
		t.Fatalf("ids %v", ids)
	}
	first, err := b.Get(ids[0])
	if err != nil || first.Text != "a" {
		t.Errorf("the first backup changed: %+v %v", first, err)
	}
	if third, _ := b.Get(ids[2]); third.Text != "aaa" {
		t.Errorf("third: %+v", third)
	}
}

func TestBackupFailsWhenTheFolderCannotBeMade(t *testing.T) {
	file := filepath.Join(t.TempDir(), "afile")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{file, filepath.Join(file, "sub")} {
		b := Backups{Dir: dir, Now: func() time.Time { return t0 }}
		if id, err := b.Create(mustText(t, registry.EXPAND_SZ, "a"), "r"); err == nil || id != "" {
			t.Errorf("%s: id %q err %v", dir, id, err)
		}
	}
	if data, _ := os.ReadFile(file); string(data) != "x" {
		t.Errorf("the file was changed: %q", data)
	}
}

func TestBackupRefusesWhatCannotBeBackedUp(t *testing.T) {
	b := testBackups(t)
	if _, err := b.Create(Value{}, "r"); err == nil {
		t.Error("a missing value was backed up")
	}
	if _, err := b.Create(ParseValue(registry.BINARY, []byte{1, 2}), "r"); err == nil {
		t.Error("a value with a problem was backed up")
	}
	if entries, _ := os.ReadDir(b.Dir); len(entries) != 0 {
		t.Errorf("files were left: %v", entries)
	}
}

func TestBackupIDCannotBeAPath(t *testing.T) {
	b := testBackups(t)
	if _, err := b.Create(mustText(t, registry.EXPAND_SZ, "a"), "r"); err != nil {
		t.Fatal(err)
	}
	// A valid backup file outside the folder, which a path id could reach.
	outside := filepath.Join(filepath.Dir(b.Dir), "x.json")
	good, _ := os.ReadFile(filepath.Join(b.Dir, "20261217-143205.json"))
	if err := os.WriteFile(outside, good, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{`..\x`, `../x`, `C:\x`, `20261217-143205\..\x`, `20261217-143205\..\..\backups\20261217-143205`,
		``, `20261217-143205.json`, `20261217-143205-`, `20261217-14320`, ` 20261217-143205`, "20261217-143205\n", `x`, `2026121-143205`} {
		if _, err := b.Get(id); err == nil {
			t.Errorf("Get(%q) worked", id)
		}
	}
	if _, err := b.Get("20261217-143205"); err != nil {
		t.Errorf("the valid id was refused: %v", err)
	}
}

func TestDamagedBackup(t *testing.T) {
	good := Backup{Version: 1, ID: "20261217-143205", Created: t0, Reason: "r", Type: "REG_EXPAND_SZ", Length: 3, Text: `C:\`}
	mut := func(f func(b *Backup)) []byte {
		b := good
		f(&b)
		out, _ := json.Marshal(b)
		return out
	}
	cases := map[string][]byte{
		"not json":         []byte("hello"),
		"empty file":       nil,
		"truncated":        mut(func(b *Backup) {})[:20],
		"trailing garbage": append(mut(func(b *Backup) {}), []byte(` {"x":1}`)...),
		"version":          mut(func(b *Backup) { b.Version = 2 }),
		"no version":       mut(func(b *Backup) { b.Version = 0 }),
		"unknown type":     mut(func(b *Backup) { b.Type = "REG_BINARY" }),
		"empty type":       mut(func(b *Backup) { b.Type = "" }),
		"id differs":       mut(func(b *Backup) { b.ID = "20261217-143206" }),
		"length too big":   mut(func(b *Backup) { b.Length = 4 }),
		"length too small": mut(func(b *Backup) { b.Length = 2 }),
		"NUL in the text":  mut(func(b *Backup) { b.Text = "C:\x00" }),
	}
	for name, content := range cases {
		b := testBackups(t)
		os.MkdirAll(b.Dir, 0o755)
		if err := os.WriteFile(filepath.Join(b.Dir, "20261217-143205.json"), content, 0o644); err != nil {
			t.Fatal(err)
		}
		list, err := b.List()
		if err != nil || len(list) != 1 || !list[0].Damaged || list[0].ID != "20261217-143205" {
			t.Errorf("%s: list %+v err %v", name, list, err)
		}
		if _, err := b.Get("20261217-143205"); err == nil {
			t.Errorf("%s: Get worked", name)
		}
	}
	// The same file, undamaged, is fine.
	b := testBackups(t)
	os.MkdirAll(b.Dir, 0o755)
	os.WriteFile(filepath.Join(b.Dir, "20261217-143205.json"), mut(func(b *Backup) {}), 0o644)
	if got, err := b.Get("20261217-143205"); err != nil || got.Text != `C:\` {
		t.Errorf("good file: %+v %v", got, err)
	}
	if list, _ := b.List(); len(list) != 1 || list[0].Damaged || list[0].Entries != 1 {
		t.Errorf("list: %+v", list)
	}
}

func TestBackupListIsNewestFirst(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "backups")
	clock := t0
	b := Backups{Dir: dir, Now: func() time.Time { return clock }}
	step := func(d time.Duration, text string) {
		clock = clock.Add(d)
		_, err := b.Create(mustText(t, registry.EXPAND_SZ, text), "r")
		if err != nil {
			t.Fatal(err)
		}
	}
	step(0, `a;b`)
	step(0, `a;b;c`) // same second: -2
	step(0, `a`)     // -3
	step(time.Second, `a;b;c;d`)
	step(time.Hour, ``)
	step(-36*time.Hour, `x`) // the clock went back; an older id
	os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("not a backup"), 0o644)
	os.WriteFile(filepath.Join(dir, "20260101-000000.json"), []byte("{"), 0o644) // damaged and old
	os.Mkdir(filepath.Join(dir, "20270101-000000.json"), 0o755)                  // a folder is not a backup
	list, err := b.List()
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, i := range list {
		got = append(got, i.ID)
	}
	// Order by the id's date and time, newest first, and -3 before -2 before none.
	want := []string{"20261217-153206", "20261217-143206", "20261217-143205-3", "20261217-143205-2", "20261217-143205", "20261216-033206", "20260101-000000"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("order: %v\nwant:  %v", got, want)
	}
	// Entries are counted from the text.
	byID := map[string]BackupInfo{}
	for _, i := range list {
		byID[i.ID] = i
	}
	if byID["20261217-143205-2"].Entries != 3 || byID["20261217-143206"].Entries != 4 || byID["20261217-153206"].Entries != 0 {
		t.Errorf("entries: %+v", byID)
	}
	if !byID["20260101-000000"].Damaged || byID["20261217-143205"].Damaged {
		t.Errorf("damaged flags: %+v", byID)
	}
}

func TestBackupListWithoutAFolder(t *testing.T) {
	b := Backups{Dir: filepath.Join(t.TempDir(), "nope", "backups")}
	list, err := b.List()
	if err != nil || len(list) != 0 {
		t.Errorf("list %v err %v", list, err)
	}
	if _, err := b.Get("20261217-143205"); err == nil {
		t.Error("Get worked with no folder")
	}
	if _, err := os.Stat(b.Dir); err == nil {
		t.Error("List made the folder")
	}
}
