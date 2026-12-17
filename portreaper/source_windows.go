package main

import (
	"encoding/binary"
	"fmt"
	"net/netip"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/DanielTso/shell_tools/internal/winproc"
)

var (
	iphlpapi                = windows.NewLazySystemDLL("iphlpapi.dll")
	procGetExtendedTcpTable = iphlpapi.NewProc("GetExtendedTcpTable")
)

const (
	afInet                 = 2
	afInet6                = 23
	tcpTableOwnerPIDListen = 3 // TCP_TABLE_OWNER_PID_LISTENER
)

// winSource reads the real machine.
type winSource struct{}

func (winSource) Listeners() ([]Listener, error) {
	v4, err := tcpTable(afInet)
	if err != nil {
		return nil, fmt.Errorf("read IPv4 listeners: %w", err)
	}
	v6, err := tcpTable(afInet6)
	if err != nil {
		return nil, fmt.Errorf("read IPv6 listeners: %w", err)
	}
	return append(parseV4(v4), parseV6(v6)...), nil
}

func (winSource) Processes() (Processes, error) { return winproc.Take() }

// tcpTable calls GetExtendedTcpTable, growing the buffer until the table fits:
// it can grow between the size call and the read.
func tcpTable(family uint32) ([]byte, error) {
	size := uint32(16 * 1024)
	for try := 0; try < 16; try++ {
		buf := make([]byte, size)
		r, _, _ := procGetExtendedTcpTable.Call(
			uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)),
			0, uintptr(family), tcpTableOwnerPIDListen, 0)
		switch windows.Errno(r) {
		case 0:
			return buf[:size], nil
		case windows.ERROR_INSUFFICIENT_BUFFER:
			size += size/4 + 4096 // room to grow while we retry
		default:
			return nil, windows.Errno(r)
		}
	}
	return nil, fmt.Errorf("table kept growing")
}

// portFromNet converts the port as Windows stores it (network byte order in the
// low 16 bits of a DWORD) to a plain number.
func portFromNet(dword uint32) uint16 {
	return uint16(dword&0xff)<<8 | uint16(dword>>8&0xff)
}

// MIB_TCPROW_OWNER_PID: state, localAddr, localPort, remoteAddr, remotePort, pid (6 DWORDs).
func parseV4(buf []byte) []Listener {
	const rowSize = 24
	n, rows, ok := tableRows(buf, rowSize)
	if !ok {
		return nil
	}
	out := make([]Listener, 0, n)
	for i := 0; i < n; i++ {
		row := rows[i*rowSize:]
		var a [4]byte
		copy(a[:], row[4:8])
		out = append(out, Listener{
			Address: netip.AddrFrom4(a).String(),
			Port:    portFromNet(binary.LittleEndian.Uint32(row[8:12])),
			PID:     binary.LittleEndian.Uint32(row[20:24]),
		})
	}
	return out
}

// MIB_TCP6ROW_OWNER_PID: localAddr[16], scopeId, localPort, remoteAddr[16],
// remoteScopeId, remotePort, state, pid.
func parseV6(buf []byte) []Listener {
	const rowSize = 56
	n, rows, ok := tableRows(buf, rowSize)
	if !ok {
		return nil
	}
	out := make([]Listener, 0, n)
	for i := 0; i < n; i++ {
		row := rows[i*rowSize:]
		var a [16]byte
		copy(a[:], row[0:16])
		out = append(out, Listener{
			Address: netip.AddrFrom16(a).String(),
			Port:    portFromNet(binary.LittleEndian.Uint32(row[20:24])),
			PID:     binary.LittleEndian.Uint32(row[52:56]),
		})
	}
	return out
}

// tableRows checks the count in the header against the buffer length.
func tableRows(buf []byte, rowSize int) (n int, rows []byte, ok bool) {
	if len(buf) < 4 {
		return 0, nil, false
	}
	n = int(binary.LittleEndian.Uint32(buf[:4]))
	if n < 0 || 4+n*rowSize > len(buf) {
		n = (len(buf) - 4) / rowSize // trust the buffer, not the header
	}
	return n, buf[4:], true
}

// windowsDir returns the Windows folder, such as C:\Windows.
func windowsDir() string {
	d, err := windows.GetSystemWindowsDirectory()
	if err != nil {
		return `C:\Windows`
	}
	return d
}
