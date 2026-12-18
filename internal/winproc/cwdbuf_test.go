package winproc

import "testing"

// The length of the working folder comes from another process's memory, so it
// is checked before it sizes a buffer.
func TestCwdBufferRejectsBadLengths(t *testing.T) {
	for _, length := range []uint16{0, 1, 3, 41, 65535} {
		if buf, size, err := cwdBuffer(length); err == nil || buf != nil || size != 0 {
			t.Errorf("length %d: got buf %v size %d err %v, want an error and nothing else", length, buf, size, err)
		}
	}
}

func TestCwdBufferSizeNeverPassesTheBuffer(t *testing.T) {
	for _, length := range []uint16{2, 4, 40, 520, 65534} {
		buf, size, err := cwdBuffer(length)
		if err != nil {
			t.Fatalf("length %d: %v", length, err)
		}
		if len(buf) != int(length)/2 {
			t.Errorf("length %d: %d elements, want %d", length, len(buf), length/2)
		}
		if size != uintptr(len(buf))*2 || size != uintptr(length) {
			t.Errorf("length %d: read size %d for a buffer of %d bytes", length, size, len(buf)*2)
		}
	}
}
