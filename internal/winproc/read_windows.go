package winproc

import (
	"encoding/binary"
	"errors"
	"fmt"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// ntProcessCommandLineInformation is PROCESS_INFORMATION_CLASS 60.
const ntProcessCommandLineInformation = 60

// Take lists the running processes and the services they host. It fails if
// the service list cannot be read, because carrying on would make processes
// that host a service look stoppable.
func Take() (*Snapshot, error) { return takeWith(time.Now) }

// takeWith is Take with an injectable clock.
func takeWith(clock func() time.Time) (*Snapshot, error) {
	// Recorded before the list is taken, on purpose: a failure then hides a brand
	// new process for one refresh, instead of letting a PID that was reused in
	// between pass as the process that was listed.
	taken := clock()
	entries, err := listProcesses()
	if err != nil {
		return nil, fmt.Errorf("list processes: %w", err)
	}
	services, err := listServices()
	if err != nil {
		return nil, fmt.Errorf("list services: %w", err)
	}
	s := newSnapshot(entries, services, readDetails)
	s.taken = taken
	return s, nil
}

func listProcesses() ([]entry, error) {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(snap)
	var e windows.ProcessEntry32
	e.Size = uint32(unsafe.Sizeof(e))
	var out []entry
	for err = windows.Process32First(snap, &e); err == nil; err = windows.Process32Next(snap, &e) {
		out = append(out, entry{PID: e.ProcessID, ParentPID: e.ParentProcessID, Name: windows.UTF16ToString(e.ExeFile[:])})
	}
	if !errors.Is(err, windows.ERROR_NO_MORE_FILES) {
		return nil, err
	}
	return out, nil
}

// listServices maps a PID to the names of the services it hosts.
func listServices() (map[uint32][]string, error) {
	scm, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_ENUMERATE_SERVICE)
	if err != nil {
		return nil, err
	}
	defer windows.CloseServiceHandle(scm)

	// Per-user services (0x40, 0x80) host code too; older systems reject those bits.
	const withUserServices = windows.SERVICE_WIN32 | 0x40 | 0x80
	out, err := enumServices(scm, withUserServices)
	if err != nil {
		out, err = enumServices(scm, windows.SERVICE_WIN32)
	}
	return out, err
}

func enumServices(scm windows.Handle, svcType uint32) (map[uint32][]string, error) {
	out := map[uint32][]string{}
	var resume uint32
	var buf []uint64 // 8-byte aligned, because it is cast to a struct of pointers
	var size uint32
	for {
		var ptr *byte
		if len(buf) > 0 {
			ptr = (*byte)(unsafe.Pointer(&buf[0]))
		}
		var need, count uint32
		err := windows.EnumServicesStatusEx(scm, windows.SC_ENUM_PROCESS_INFO, svcType, windows.SERVICE_ACTIVE,
			ptr, size, &need, &count, &resume, nil)
		if count > 0 && ptr != nil {
			items := unsafe.Slice((*windows.ENUM_SERVICE_STATUS_PROCESS)(unsafe.Pointer(ptr)), count)
			for _, it := range items {
				if pid := it.ServiceStatusProcess.ProcessId; pid != 0 {
					out[pid] = append(out[pid], windows.UTF16PtrToString(it.ServiceName))
				}
			}
		}
		if err == nil {
			return out, nil
		}
		if !errors.Is(err, windows.ERROR_MORE_DATA) {
			return nil, err
		}
		if need > size {
			size = need
			buf = make([]uint64, (size+7)/8)
			resume = 0 // restart with the bigger buffer rather than trust a partial page
			out = map[uint32][]string{}
		}
	}
}

// readDetails reads everything it can about one process. Each detail has its
// own read, so a refusal loses only that detail.
func readDetails(e entry) Info {
	in := Info{Name: baseName(e.Name)}
	in.PID = e.PID
	var sid uint32
	if windows.ProcessIdToSessionId(e.PID, &sid) == nil {
		in.Session = sid
	}
	if e.PID == 0 || e.PID == 4 { // Idle and System cannot be opened
		return in
	}

	if h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, e.PID); err == nil {
		in.Path = queryPath(h)
		in.Started = startTime(h)
		in.CommandLine = readCommandLine(h)
		windows.CloseHandle(h)
	}

	folder, err := readFolder(e.PID)
	applyFolder(&in, folder, err)
	return in
}

// applyFolder records the result of reading a working folder. A folder that
// could not be read stays empty, and counts as not checked (NeedsAdmin) when
// access was denied or the process is a 32-bit one, whose folder must never be
// guessed from the 64-bit block.
func applyFolder(in *Info, folder string, err error) {
	switch {
	case err == nil:
		in.Folder = folderClean(folder)
	case errors.Is(err, windows.ERROR_ACCESS_DENIED), errors.Is(err, errWow64):
		in.NeedsAdmin = true
	}
}

func queryPath(h windows.Handle) string {
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &n); err != nil {
		return ""
	}
	return windows.UTF16ToString(buf[:n])
}

func startTime(h windows.Handle) time.Time {
	var c, x, k, u windows.Filetime
	if err := windows.GetProcessTimes(h, &c, &x, &k, &u); err != nil {
		return time.Time{}
	}
	if c.Nanoseconds() == 0 {
		return time.Time{}
	}
	return time.Unix(0, c.Nanoseconds())
}

func readCommandLine(h windows.Handle) string {
	var need uint32
	buf := make([]uint64, 64)
	for try := 0; try < 4; try++ {
		err := windows.NtQueryInformationProcess(h, ntProcessCommandLineInformation,
			unsafe.Pointer(&buf[0]), uint32(len(buf)*8), &need)
		if err == nil {
			us := (*windows.NTUnicodeString)(unsafe.Pointer(&buf[0]))
			return us.String()
		}
		if st, ok := err.(windows.NTStatus); ok &&
			(st == windows.STATUS_INFO_LENGTH_MISMATCH || st == windows.STATUS_BUFFER_OVERFLOW || st == windows.STATUS_BUFFER_TOO_SMALL) &&
			int(need) > len(buf)*8 {
			buf = make([]uint64, (need+7)/8)
			continue
		}
		return ""
	}
	return ""
}

// errWow64 marks a failure to read the working folder of a 32-bit process.
var errWow64 = errors.New("32-bit process: working folder not readable")

// ntProcessWow64Information is PROCESS_INFORMATION_CLASS 26: the address of the
// 32-bit PEB of a 32-bit process on 64-bit Windows, or 0 for a 64-bit one.
const ntProcessWow64Information = 26

// readFolder reads CurrentDirectory from the process's own memory, through its
// PEB. It needs read access to the process, which is refused for other
// accounts' and protected processes.
//
// A 32-bit process has two PEBs. The 64-bit one is left over from how it was
// started and always shows the system folder, so it must not be used: the
// 32-bit block is read instead, and if that fails there is no folder at all.
func readFolder(pid uint32) (string, error) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.PROCESS_VM_READ, false, pid)
	if err != nil {
		return "", err
	}
	defer windows.CloseHandle(h)

	// read fills buf from the other process's memory, and never asks for more
	// bytes than buf holds.
	read := func(addr uintptr, buf []byte) error {
		if len(buf) == 0 {
			return errors.New("nothing to read")
		}
		var n uintptr
		return windows.ReadProcessMemory(h, addr, &buf[0], uintptr(len(buf)), &n)
	}

	var wow uintptr
	if err := windows.NtQueryInformationProcess(h, ntProcessWow64Information,
		unsafe.Pointer(&wow), uint32(unsafe.Sizeof(wow)), nil); err != nil {
		// Without knowing whether it is a 32-bit process, the 64-bit block cannot be trusted.
		return "", fmt.Errorf("%w: %w", errWow64, ntErr(err))
	}
	if wow != 0 {
		folder, err := folder32(wow, read)
		if err != nil {
			return "", fmt.Errorf("%w: %w", errWow64, err)
		}
		return folder, nil
	}

	var pbi processBasicInfo
	if err := windows.NtQueryInformationProcess(h, windows.ProcessBasicInformation,
		unsafe.Pointer(&pbi), uint32(unsafe.Sizeof(pbi)), nil); err != nil {
		return "", ntErr(err)
	}
	if pbi.PebBaseAddress == 0 {
		return "", errors.New("no PEB")
	}
	// Nothing of the other process is read into a Go type: its memory holds
	// whatever that program wrote, and a pointer field with a hostile value must
	// never be where the garbage collector can see it. The blocks are read as
	// bytes and the few fields needed are decoded by offset.
	return folder64(pbi.PebBaseAddress, read)
}

// cwdBuffer makes the buffer for a working folder whose byte length, length,
// was read from another process's memory, which can hold any value. A length
// that is zero or odd cannot be a UTF-16 string and is refused. The size it
// returns is the number of bytes of the buffer, and is the only size that may
// be given to ReadProcessMemory.
func cwdBuffer(length uint16) ([]uint16, uintptr, error) {
	if length == 0 || length%2 != 0 {
		return nil, 0, errors.New("empty working folder")
	}
	buf := make([]uint16, length/2)
	return buf, uintptr(len(buf)) * 2, nil
}

// Offsets in the 32-bit structures of a 32-bit process, which a 64-bit program
// has to read by hand: PEB32.ProcessParameters, and in
// RTL_USER_PROCESS_PARAMETERS32 the UNICODE_STRING32 of CurrentDirectory.DosPath
// (Length and MaximumLength as 16-bit numbers, then a 32-bit buffer address).
const (
	peb32ProcessParameters = 0x10
	pp32CurrentDirectory   = 0x24
	pp32Size               = pp32CurrentDirectory + 8
)

// folder32 reads the working folder from the 32-bit PEB at peb, through read.
func folder32(peb uintptr, read func(addr uintptr, buf []byte) error) (string, error) {
	var word [4]byte
	if err := read(peb+peb32ProcessParameters, word[:]); err != nil {
		return "", err
	}
	params := uintptr(binary.LittleEndian.Uint32(word[:]))
	if params == 0 {
		return "", errors.New("no process parameters")
	}
	var block [pp32Size]byte
	if err := read(params, block[:]); err != nil {
		return "", err
	}
	length := uintptr(binary.LittleEndian.Uint16(block[pp32CurrentDirectory:]))
	addr := uintptr(binary.LittleEndian.Uint32(block[pp32CurrentDirectory+4:]))
	if length == 0 || length%2 != 0 || addr == 0 {
		return "", errors.New("empty working folder")
	}
	raw := make([]byte, length)
	if err := read(addr, raw); err != nil {
		return "", err
	}
	u := make([]uint16, length/2)
	for i := range u {
		u[i] = binary.LittleEndian.Uint16(raw[2*i:])
	}
	return windows.UTF16ToString(u), nil
}

// ntErr turns an NTSTATUS into the matching Win32 error where there is one, so
// callers can test for ERROR_ACCESS_DENIED the same way for both kinds.
func ntErr(err error) error {
	if st, ok := err.(windows.NTStatus); ok {
		if st == windows.STATUS_ACCESS_DENIED {
			return windows.ERROR_ACCESS_DENIED
		}
		return syscall.Errno(st.Errno())
	}
	return err
}

// Offsets in the 64-bit structures of a 64-bit process: PEB.ProcessParameters,
// and in RTL_USER_PROCESS_PARAMETERS the UNICODE_STRING of CurrentDirectory.DosPath
// (Length and MaximumLength as 16-bit numbers, four bytes of padding, then the
// 64-bit buffer address). A test checks them against the structures in x/sys.
const (
	peb64ProcessParameters = 0x20
	pp64CurrentDirectory   = 0x38
	pp64Size               = pp64CurrentDirectory + 16
)

// folder64 reads the working folder from the 64-bit PEB at peb, through read.
func folder64(peb uintptr, read func(addr uintptr, buf []byte) error) (string, error) {
	var word [8]byte
	if err := read(peb+peb64ProcessParameters, word[:]); err != nil {
		return "", err
	}
	params := uintptr(binary.LittleEndian.Uint64(word[:]))
	if params == 0 {
		return "", errors.New("no process parameters")
	}
	var block [pp64Size]byte
	if err := read(params, block[:]); err != nil {
		return "", err
	}
	length := binary.LittleEndian.Uint16(block[pp64CurrentDirectory:])
	addr := uintptr(binary.LittleEndian.Uint64(block[pp64CurrentDirectory+8:]))
	if addr == 0 {
		return "", errors.New("empty working folder")
	}
	buf, size, err := cwdBuffer(length)
	if err != nil {
		return "", err
	}
	raw := make([]byte, size) // exactly the bytes of buf
	if err := read(addr, raw); err != nil {
		return "", err
	}
	for i := range buf {
		buf[i] = binary.LittleEndian.Uint16(raw[2*i:])
	}
	return windows.UTF16ToString(buf), nil
}

// processBasicInfo is PROCESS_BASIC_INFORMATION with every address as a plain
// number. The one in x/sys types PebBaseAddress as a pointer, but it is an
// address in another process, which Go must not treat as one of its own.
type processBasicInfo struct {
	ExitStatus                   int32
	PebBaseAddress               uintptr
	AffinityMask                 uintptr
	BasePriority                 int32
	UniqueProcessID              uintptr
	InheritedFromUniqueProcessID uintptr
}
