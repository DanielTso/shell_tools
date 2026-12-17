package main

import (
	"errors"
	"fmt"
	"strings"

	"golang.org/x/sys/windows/registry"
)

// Store is the PATH value that Save changes. regStore is the real one.
type Store interface {
	Read() (Value, error)
	Replace(old, next Value) error
}

// Saver is the one way a PATH value is changed. Store.Replace, the only place
// that writes, is called from nowhere else, and only after a backup.
type Saver struct {
	Store   Store
	Backups Backups
	Notify  func() error // tells Windows; nil means nobody is told
}

// SaveResult says what happened besides the error.
type SaveResult struct {
	BackupID  string // the backup made before the write, "" when none was needed
	NotifyErr error  // set when the value was saved but Windows was not told
}

// ErrNoChange: old and next have the same text and type, so there is nothing to save.
var ErrNoChange = errors.New("nothing to save")

// backupError wraps a failure to make the backup that comes before every write.
type backupError struct{ err error }

func (e *backupError) Error() string { return e.err.Error() }
func (e *backupError) Unwrap() error { return e.err }

// Save replaces old with next. old is the value that was on screen when the
// preview was made. The order is fixed: check, back up (and read the backup
// back), then Store.Replace, which compares, writes and reads back, and last
// tell Windows. If the write worked but Windows could not be told, the error
// is nil and NotifyErr is set. A failure at the compare, write or read back
// keeps the backup, which is a correct copy of an earlier state. There is no
// automatic rollback: another program may have written since, and the user
// should decide.
func (s Saver) Save(old, next Value, reason string) (SaveResult, error) {
	var res SaveResult
	switch {
	case old.Problem != "":
		return res, fmt.Errorf("refusing to change PATH: %s", old.Problem)
	case !next.Exists:
		return res, errors.New("refusing to save: there is no new value")
	case next.Problem != "":
		return res, fmt.Errorf("refusing to save: %s", next.Problem)
	case next.Type != registry.SZ && next.Type != registry.EXPAND_SZ:
		return res, fmt.Errorf("refusing to save: type %s is not text", typeName(next.Type))
	case old.Exists && old.Type == next.Type && old.Text == next.Text:
		return res, ErrNoChange
	}
	if old.Exists {
		id, err := s.Backups.Create(old, reason)
		if err != nil {
			return res, &backupError{err}
		}
		res.BackupID = id
	}
	if err := s.Store.Replace(old, next); err != nil {
		// A failed read-back or a mismatch means PATH was written, or may have been:
		// Windows is told anyway, so that programs started now see what is stored.
		// Every other failure left PATH as it was.
		if (errors.Is(err, ErrReadBack) || errors.Is(err, ErrReadFailed)) && s.Notify != nil {
			res.NotifyErr = s.Notify()
		}
		return res, err
	}
	if s.Notify != nil {
		res.NotifyErr = s.Notify()
	}
	return res, nil
}

// saveMessage is what the user is told, for the screen and for restore. warn is
// true for anything that is not a plain success.
func saveMessage(res SaveResult, err error) (text string, warn bool) {
	undo := ""
	if res.BackupID != "" {
		undo = " To undo: pathmedic restore " + res.BackupID
	}
	var be *backupError
	told := ""
	if res.NotifyErr != nil {
		told = " Windows did not confirm the update. If a new terminal has the old PATH, sign out and in."
	}
	switch {
	case err == nil && res.NotifyErr != nil:
		return "Saved, but Windows did not confirm the update. If a new terminal has the old PATH, sign out and in." + undo, true
	case err == nil:
		return "Saved. Open a new terminal to use it." + undo, false
	case errors.Is(err, ErrNoChange):
		return "Nothing to save.", false
	case errors.As(err, &be):
		return "Could not make a backup, so nothing was saved: " + be.Error(), true
	case errors.Is(err, ErrChanged):
		return "PATH was changed by another program. Nothing was saved.", true
	case errors.Is(err, ErrNotWritten):
		reason := strings.TrimPrefix(err.Error(), ErrNotWritten.Error()+": ")
		return "Windows refused the change: " + strings.TrimRight(reason, ". ") + ". Nothing was saved.", true
	case errors.Is(err, ErrReadFailed):
		text := "PATH was written but could not be read back to check it. Check it with pathmedic."
		return text + told + undo, true // the command comes last, so it can be copied
	case errors.Is(err, ErrReadBack):
		if res.BackupID == "" {
			return "PATH does not match what was written. Check it with pathmedic." + told, true
		}
		return "PATH does not match what was written." + told + " Put the earlier one back with: pathmedic restore " + res.BackupID, true
	}
	return "Could not save: " + err.Error(), true
}
