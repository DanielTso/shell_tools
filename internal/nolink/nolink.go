// Package nolink opens a path one part at a time without following a symbolic
// link or a junction, and reads and lists through the handle it checked.
//
// A name that is checked and then opened again by its path can be a different
// thing the second time. Here each part is opened relative to the handle of the
// part before it, with "do not follow", and what the handle says it is gets
// checked before anything behind it is touched.
//
// Names are taken as written: "report.txt." is not "report.txt". A part of a
// path is one plain name, with no separator, no ":" and no wildcard.
//
// ErrNotFound and ErrBadName come back as the bare values, so a caller may
// compare with == or use errors.Is. Other failures are Windows errors wrapped
// with the path, so errors.Is(err, windows.ERROR_SHARING_VIOLATION) works.
//
// OpenBase is the one place that follows links, and it follows them in its own
// path. Give it only a drive, a volume, or a path the user typed, never a path
// that came from a repo or from another place that is not trusted.
//
// An entry is found by its long name in any letter case, or by its short 8.3
// name, as Windows and git open it. Open then opens the entry's own long name,
// so what is opened is what was looked at, and every path it reports is made of
// long names. When the folder answers for some other name, the error is
// ErrNameMismatch, never ErrNotFound: the caller could not check, and must not
// take the name for absent. A name is at most 255 UTF-16 units.
//
// Walk calls visit as each buffer of a folder is read, and enters the subfolders
// it chose only when that folder's listing has ended. A caller that must bound
// the work cancels its context from inside visit, and Walk stops within one
// buffer. List reads a whole folder and cannot be stopped.
//
// The package knows nothing of git or of Restart Manager.
package nolink

import (
	"errors"
	"fmt"
	"time"
)

var (
	ErrNotFound = errors.New("not found")               // a part does not exist
	ErrBadName  = errors.New("not a single plain name") // see Handle.Open
	ErrTooLong  = errors.New("longer than the limit")   // Handle.ReadAll

	// ErrNameMismatch says the folder answered a lookup with an entry whose
	// name, long or short, is not the one asked for. It is NOT ErrNotFound: the
	// name may well exist, so a caller must treat it as "could not be checked".
	ErrNameMismatch = errors.New("the folder answered for a different name")
)

const (
	fileAttributeDirectory    = 0x10
	fileAttributeReparsePoint = 0x400
	reparseTagNameSurrogate   = 0x20000000
)

// LinkError says a part of a path is a symbolic link, a junction or another
// reparse point that points elsewhere. It was not followed.
type LinkError struct {
	Path       string // the link's own path, as walked
	Index      int    // which of the parts given to Open it is, from 0
	Tag        uint32 // its reparse tag
	Attributes uint32 // the link's own attributes: FILE_ATTRIBUTE_DIRECTORY says it is a link to a folder
	Target     string // where it points, as stored (the substitute name); "" when TargetErr is set
	Relative   bool   // a symbolic link stored relative to its own folder
	TargetErr  error  // why the target could not be read
}

func (e *LinkError) Error() string {
	if e.TargetErr != nil {
		return fmt.Sprintf("%s is a link (tag %#x) whose target could not be read: %v", e.Path, e.Tag, e.TargetErr)
	}
	return fmt.Sprintf("%s is a link (tag %#x) to %s", e.Path, e.Tag, e.Target)
}

// Access says what the last part of an Open is opened for.
type Access int

const (
	Look Access = iota // attributes only: works on a file someone else holds alone
	Read               // read a file, or list a folder
	Hold               // Read, and nobody else can write, replace, rename or delete it until Close
)

// Entry is one name in a folder, as the folder's own listing gives it.
type Entry struct {
	Name       string
	Attributes uint32
	Tag        uint32 // the reparse tag; 0 when Attributes has no FILE_ATTRIBUTE_REPARSE_POINT
}

// IsDir reports whether the entry is a folder, or a link to one.
func (e Entry) IsDir() bool { return e.Attributes&fileAttributeDirectory != 0 }

// IsLink reports whether the entry points elsewhere. See IsLink.
func (e Entry) IsLink() bool { return IsLink(e.Attributes, e.Tag) }

// IsLink reports whether attributes and tag describe something that points
// elsewhere: a reparse point whose tag has the name-surrogate bit, 0x20000000.
// A OneDrive placeholder is a reparse point too, but it is not a link.
func IsLink(attributes, tag uint32) bool {
	return attributes&fileAttributeReparsePoint != 0 && tag&reparseTagNameSurrogate != 0
}

// Info is what a handle says about what it opened.
type Info struct {
	Attributes uint32
	Tag        uint32
	Size       int64
	ModTime    time.Time
}
