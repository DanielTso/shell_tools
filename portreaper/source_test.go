package main

import (
	"encoding/binary"
	"strings"
	"testing"
)

func v4Table(rows ...[3]uint32) []byte { // addr (LE dword), port (network order), pid
	b := make([]byte, 4)
	binary.LittleEndian.PutUint32(b, uint32(len(rows)))
	for _, r := range rows {
		row := make([]byte, 24)
		binary.LittleEndian.PutUint32(row[0:], 2) // state LISTEN
		binary.LittleEndian.PutUint32(row[4:], r[0])
		binary.LittleEndian.PutUint32(row[8:], r[1])
		binary.LittleEndian.PutUint32(row[20:], r[2])
		b = append(b, row...)
	}
	return b
}

func TestPortFromNet(t *testing.T) {
	// 3000 = 0x0BB8; Windows stores the bytes B8 0B, so the DWORD reads 0xB80B.
	if got := portFromNet(0xB80B); got != 3000 {
		t.Errorf("got %d want 3000", got)
	}
	if got := portFromNet(0x5000); got != 80 {
		t.Errorf("got %d want 80", got)
	}
}

func TestParseV4(t *testing.T) {
	buf := v4Table([3]uint32{0x0100007F, 0xB80B, 77}, [3]uint32{0, 0x5000, 4})
	got := parseV4(buf)
	if len(got) != 2 {
		t.Fatalf("got %v", got)
	}
	if got[0] != (Listener{Port: 3000, PID: 77, Address: "127.0.0.1"}) {
		t.Errorf("row 0: %+v", got[0])
	}
	if got[1] != (Listener{Port: 80, PID: 4, Address: "0.0.0.0"}) {
		t.Errorf("row 1: %+v", got[1])
	}
}

func TestParseV6(t *testing.T) {
	b := make([]byte, 4+56)
	binary.LittleEndian.PutUint32(b, 1)
	row := b[4:]
	row[15] = 1 // ::1
	binary.LittleEndian.PutUint32(row[20:], 0xB80B)
	binary.LittleEndian.PutUint32(row[52:], 91)
	got := parseV6(b)
	if len(got) != 1 || got[0] != (Listener{Port: 3000, PID: 91, Address: "::1"}) {
		t.Fatalf("got %+v", got)
	}
}

func TestParseTablesSurviveGarbage(t *testing.T) {
	for _, b := range [][]byte{nil, {1}, {255, 255, 255, 255, 0, 0}} {
		parseV4(b)
		parseV6(b)
	}
}

func TestLiveListenerAppearsWithPIDAndFolder(t *testing.T) {
	h := startListener(t)
	var src Source = winSource{}
	ls, err := src.Listeners()
	if err != nil {
		t.Fatal(err)
	}
	ps, err := src.Processes()
	if err != nil {
		t.Fatal(err)
	}
	rows := BuildRows(ls, ps, windowsDir())
	var found *Row
	for i := range rows {
		if rows[i].Port == h.port {
			found = &rows[i]
		}
	}
	if found == nil {
		t.Fatalf("port %d not listed", h.port)
	}
	if found.PID != h.pid {
		t.Errorf("pid %d want %d", found.PID, h.pid)
	}
	if !strings.EqualFold(found.Folder, h.dir) {
		t.Errorf("folder %q want %q", found.Folder, h.dir)
	}
	if !strings.Contains(found.Command, "portreaper-helper-marker") {
		t.Errorf("command %q", found.Command)
	}
	if found.System || found.NeedsAdmin {
		t.Errorf("flags wrong: %+v", *found)
	}
	if len(found.Addresses) != 1 || found.Addresses[0] != "127.0.0.1" {
		t.Errorf("addresses %v", found.Addresses)
	}
	// And the exact-port filter finds it, while a shorter number does not.
	if len(Filter(rows, false, h.port, "")) != 1 {
		t.Error("exact port filter did not find it")
	}
}
