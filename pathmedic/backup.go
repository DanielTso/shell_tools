package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"golang.org/x/sys/windows/registry"
)

// Backup is one saved copy of the PATH value, stored as one JSON file.
type Backup struct {
	Version int       `json:"version"` // 1
	ID      string    `json:"id"`
	Created time.Time `json:"created"`
	Reason  string    `json:"reason"` // "before saving edits" or "before restoring <id>"
	Type    string    `json:"type"`   // "REG_EXPAND_SZ" or "REG_SZ"
	Length  int       `json:"length"` // UTF-16 units in Text
	Text    string    `json:"text"`
}

// BackupInfo is a backup as listed. A damaged file has only its ID.
type BackupInfo struct {
	Backup
	Entries int  `json:"entries"`
	Damaged bool `json:"damaged"`
}

// Backups is the folder of backup files. Now is the clock; nil means time.Now.
type Backups struct {
	Dir string
	Now func() time.Time
}

var backupID = regexp.MustCompile(`^\d{8}-\d{6}(-\d+)?$`)

const maxBackupSize = 8 << 20 // a real one is a few KB; refuse to read anything huge

func typeFromName(name string) (uint32, bool) {
	switch name {
	case "REG_EXPAND_SZ":
		return registry.EXPAND_SZ, true
	case "REG_SZ":
		return registry.SZ, true
	}
	return 0, false
}

// Value turns a backup back into the value it was taken from. It fails when
// the file does not describe a text value: that is what "damaged" means.
func (b Backup) Value() (Value, error) {
	typ, ok := typeFromName(b.Type)
	if !ok {
		return Value{}, fmt.Errorf("unknown type %q", b.Type)
	}
	if n := len(utf16.Encode([]rune(b.Text))); n != b.Length {
		return Value{}, fmt.Errorf("length is %d but the text has %d characters", b.Length, n)
	}
	v, err := TextValue(typ, b.Text)
	if err != nil {
		return Value{}, err
	}
	return v, nil
}

// check says why a backup read from the file called fileID cannot be used.
func (b Backup) check(fileID string) error {
	switch {
	case b.Version != 1:
		return fmt.Errorf("version %d is not known", b.Version)
	case b.ID != fileID:
		return fmt.Errorf("it says it is %q", b.ID)
	}
	_, err := b.Value()
	return err
}

func (b Backups) now() time.Time {
	if b.Now != nil {
		return b.Now()
	}
	return time.Now()
}

// Create saves v and returns the new id. It writes the file, syncs it, reads it
// back and checks that it describes the same value; on any failure the partial
// file is removed. An existing backup is never overwritten.
func (b Backups) Create(v Value, reason string) (id string, err error) {
	switch {
	case !v.Exists:
		return "", errors.New("there is no value to back up")
	case v.Problem != "":
		return "", fmt.Errorf("the value cannot be backed up: %s", v.Problem)
	}
	tname := map[uint32]string{registry.EXPAND_SZ: "REG_EXPAND_SZ", registry.SZ: "REG_SZ"}[v.Type]
	if tname == "" {
		return "", fmt.Errorf("the value cannot be backed up: type %s", typeName(v.Type))
	}
	if err := os.MkdirAll(b.Dir, 0o755); err != nil {
		return "", fmt.Errorf("make the backup folder: %w", err)
	}
	created := b.now()
	base := created.Format("20060102-150405")
	for n := 1; n <= 1000; n++ {
		id = base
		if n > 1 {
			id = base + "-" + strconv.Itoa(n)
		}
		path := filepath.Join(b.Dir, id+".json")
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("create the backup file: %w", err)
		}
		if err := writeBackup(f, Backup{
			Version: 1, ID: id, Created: created, Reason: reason, Type: tname,
			Length: len(utf16.Encode([]rune(v.Text))), Text: v.Text,
		}); err != nil {
			os.Remove(path)
			return "", err
		}
		if err := b.verify(id, v); err != nil {
			os.Remove(path)
			return "", err
		}
		return id, nil
	}
	return "", errors.New("could not find a free backup name")
}

func writeBackup(f *os.File, bk Backup) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false) // keep & < > readable in the file
	enc.SetIndent("", "  ")
	if err := enc.Encode(bk); err != nil {
		f.Close()
		return fmt.Errorf("write the backup: %w", err)
	}
	_, err := f.Write(buf.Bytes())
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("write the backup: %w", err)
	}
	return nil
}

// verify reads the file back and checks that it describes v.
func (b Backups) verify(id string, v Value) error {
	got, err := b.Get(id)
	if err != nil {
		return fmt.Errorf("the backup could not be read back: %w", err)
	}
	back, err := got.Value()
	if err != nil || back.Type != v.Type || back.Text != v.Text {
		return errors.New("the backup read back differently from what was written")
	}
	return nil
}

// Get reads one backup. The id must be of the form 20261217-143205, so that it
// can never be a path.
func (b Backups) Get(id string) (Backup, error) {
	if !backupID.MatchString(id) {
		return Backup{}, fmt.Errorf("%q is not a backup id", id)
	}
	path := filepath.Join(b.Dir, id+".json")
	fi, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return Backup{}, fmt.Errorf("there is no backup %s", id)
	}
	if err != nil {
		return Backup{}, fmt.Errorf("read backup %s: %w", id, err)
	}
	if !fi.Mode().IsRegular() || fi.Size() > maxBackupSize {
		return Backup{}, fmt.Errorf("backup %s is damaged: not an ordinary file of a sensible size", id)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return Backup{}, fmt.Errorf("read backup %s: %w", id, err)
	}
	var bk Backup
	if err := json.Unmarshal(data, &bk); err != nil {
		return Backup{}, fmt.Errorf("backup %s is damaged: %v", id, err)
	}
	if err := bk.check(id); err != nil {
		return Backup{}, fmt.Errorf("backup %s is damaged: %v", id, err)
	}
	return bk, nil
}

// List returns every backup, newest first. A file that cannot be used is listed
// as damaged. No folder is an empty list, and the folder is not made.
func (b Backups) List() ([]BackupInfo, error) {
	entries, err := os.ReadDir(b.Dir)
	if errors.Is(err, os.ErrNotExist) {
		return []BackupInfo{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the backup folder: %w", err)
	}
	out := []BackupInfo{}
	for _, e := range entries {
		id, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || e.IsDir() || !backupID.MatchString(id) {
			continue
		}
		bk, err := b.Get(id)
		if err != nil {
			out = append(out, BackupInfo{Backup: Backup{ID: id}, Damaged: true})
			continue
		}
		out = append(out, BackupInfo{Backup: bk, Entries: len(Split(bk.Text).Items)})
	}
	sort.Slice(out, func(i, j int) bool { return idNewer(out[i].ID, out[j].ID) })
	return out, nil
}

// idNewer orders ids by date and time, then by the number after the dash.
func idNewer(a, b string) bool {
	ab, an := splitID(a)
	bb, bn := splitID(b)
	if ab != bb {
		return ab > bb
	}
	return an > bn
}

// splitID returns the date and time part of a valid id, and its number: 1 when
// there is no -N at the end.
func splitID(id string) (base string, n int) {
	const baseLen = len("20060102-150405")
	if len(id) <= baseLen+1 {
		return id, 1
	}
	n, _ = strconv.Atoi(id[baseLen+1:])
	return id[:baseLen], n
}
