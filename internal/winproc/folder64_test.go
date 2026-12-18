package winproc

import (
	"encoding/binary"
	"errors"
	"testing"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The offsets used to read another process's 64-bit blocks by hand must be the
// ones the Windows structures have.
func TestFolder64OffsetsMatchTheWindowsStructures(t *testing.T) {
	var peb windows.PEB
	var pp windows.RTL_USER_PROCESS_PARAMETERS
	if got := unsafe.Offsetof(peb.ProcessParameters); got != peb64ProcessParameters {
		t.Errorf("PEB.ProcessParameters at %#x, constant says %#x", got, peb64ProcessParameters)
	}
	if got := unsafe.Offsetof(pp.CurrentDirectory); got != pp64CurrentDirectory {
		t.Errorf("CurrentDirectory at %#x, constant says %#x", got, pp64CurrentDirectory)
	}
	if got := unsafe.Offsetof(pp.CurrentDirectory.DosPath.Buffer) - unsafe.Offsetof(pp.CurrentDirectory.DosPath.Length); got != 8 {
		t.Errorf("the buffer pointer is %d bytes after the length, constant assumes 8", got)
	}
}

// fakeMem64 lays out a 64-bit PEB, parameters block and text, the way the
// structures are in another process, and returns a reader over them.
func fakeMem64(folder string, length uint16, bufAddr uint64) (uintptr, func(uintptr, []byte) error) {
	const pebAddr, ppAddr, text = 0x1000, 0x2000, 0x3000
	mem := map[uintptr][]byte{}
	peb := make([]byte, 0x40)
	binary.LittleEndian.PutUint64(peb[peb64ProcessParameters:], ppAddr)
	mem[pebAddr+peb64ProcessParameters] = peb[peb64ProcessParameters : peb64ProcessParameters+8]
	pp := make([]byte, pp64Size)
	binary.LittleEndian.PutUint16(pp[pp64CurrentDirectory:], length)
	binary.LittleEndian.PutUint16(pp[pp64CurrentDirectory+2:], length+2)
	if bufAddr == 1 {
		bufAddr = text
	}
	binary.LittleEndian.PutUint64(pp[pp64CurrentDirectory+8:], bufAddr)
	mem[ppAddr] = pp
	u := utf16.Encode([]rune(folder))
	raw := make([]byte, 2*len(u)+16) // more than asked for, as a hostile length may ask for less
	for i, c := range u {
		binary.LittleEndian.PutUint16(raw[2*i:], c)
	}
	mem[text] = raw
	return pebAddr, func(addr uintptr, buf []byte) error {
		b, ok := mem[addr]
		if !ok || len(buf) > len(b) {
			return errors.New("unreadable memory")
		}
		copy(buf, b)
		return nil
	}
}

func TestFolder64ReadsTheStructuresByOffset(t *testing.T) {
	folder := `C:\Users\x\日本`
	peb, read := fakeMem64(folder, uint16(2*len(utf16.Encode([]rune(folder)))), 1)
	got, err := folder64(peb, read)
	if err != nil || got != folder {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestFolder64RefusesWhatItCannotTrust(t *testing.T) {
	for name, c := range map[string]struct {
		length  uint16
		bufAddr uint64
	}{
		"zero length":  {0, 1},
		"odd length":   {7, 1},
		"length one":   {1, 1},
		"no buffer":    {8, 0},
		"huge, odd":    {65535, 1},
		"too long mem": {60000, 1}, // more than the fake memory holds
	} {
		peb, read := fakeMem64(`C:\a`, c.length, c.bufAddr)
		if got, err := folder64(peb, read); err == nil || got != "" {
			t.Errorf("%s: got %q, %v", name, got, err)
		}
	}
	peb, _ := fakeMem64(`C:\a`, 8, 1)
	for name, r := range map[string]func(uintptr, []byte) error{
		"nothing readable": func(uintptr, []byte) error { return errors.New("denied") },
		"no parameters":    func(a uintptr, b []byte) error { clear(b); return nil },
	} {
		if got, err := folder64(peb, r); err == nil || got != "" {
			t.Errorf("%s: got %q, %v", name, got, err)
		}
	}
}

// The block that NtQueryInformationProcess fills holds the address of another
// process's PEB. It is read into a type whose addresses are plain numbers, and
// the layout must stay the same as the Windows one.
func TestBasicInformationMirrorHasTheWindowsLayout(t *testing.T) {
	var mine processBasicInfo
	var theirs windows.PROCESS_BASIC_INFORMATION
	if unsafe.Sizeof(mine) != unsafe.Sizeof(theirs) {
		t.Errorf("size %d, Windows structure %d", unsafe.Sizeof(mine), unsafe.Sizeof(theirs))
	}
	if unsafe.Offsetof(mine.PebBaseAddress) != unsafe.Offsetof(theirs.PebBaseAddress) {
		t.Errorf("PebBaseAddress at %d, Windows structure %d", unsafe.Offsetof(mine.PebBaseAddress), unsafe.Offsetof(theirs.PebBaseAddress))
	}
}

// A live check that the address is the one the Windows structure would give.
func TestBasicInformationMirrorReadsOwnPEB(t *testing.T) {
	var mine processBasicInfo
	var theirs windows.PROCESS_BASIC_INFORMATION
	h := windows.CurrentProcess()
	if err := windows.NtQueryInformationProcess(h, windows.ProcessBasicInformation, unsafe.Pointer(&mine), uint32(unsafe.Sizeof(mine)), nil); err != nil {
		t.Fatal(err)
	}
	if err := windows.NtQueryInformationProcess(h, windows.ProcessBasicInformation, unsafe.Pointer(&theirs), uint32(unsafe.Sizeof(theirs)), nil); err != nil {
		t.Fatal(err)
	}
	if mine.PebBaseAddress == 0 || mine.PebBaseAddress != uintptr(unsafe.Pointer(theirs.PebBaseAddress)) {
		t.Errorf("mirror %#x, Windows structure %p", mine.PebBaseAddress, theirs.PebBaseAddress)
	}
}
