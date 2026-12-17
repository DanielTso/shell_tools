package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// fakeStore records what Save does to it.
type fakeStore struct {
	log        *[]string
	replaceErr error
	dir        string // backup folder, looked at when Replace is called
	seen       []string
}

func (f *fakeStore) Read() (Value, error) { return Value{}, nil }
func (f *fakeStore) Replace(old, next Value) error {
	*f.log = append(*f.log, "replace")
	if f.dir != "" {
		entries, _ := os.ReadDir(f.dir)
		for _, e := range entries {
			f.seen = append(f.seen, e.Name())
		}
	}
	return f.replaceErr
}

type saveRig struct {
	saver  Saver
	store  *fakeStore
	log    *[]string
	backup Backups
}

func newRig(t *testing.T, replaceErr, notifyErr error) saveRig {
	t.Helper()
	log := &[]string{}
	b := testBackups(t)
	st := &fakeStore{log: log, replaceErr: replaceErr, dir: b.Dir}
	return saveRig{
		saver: Saver{Store: st, Backups: b, Notify: func() error {
			*log = append(*log, "notify")
			return notifyErr
		}},
		store: st, log: log, backup: b,
	}
}

func backupFiles(t *testing.T, b Backups) []string {
	t.Helper()
	list, err := b.List()
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, i := range list {
		ids = append(ids, i.ID)
	}
	return ids
}

func TestSaveOrder(t *testing.T) {
	r := newRig(t, nil, nil)
	old := mustText(t, registry.EXPAND_SZ, `C:\a;C:\b`)
	next := mustText(t, registry.EXPAND_SZ, `C:\a`)
	res, err := r.saver.Save(old, next, "before saving edits")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(*r.log, ","); got != "replace,notify" {
		t.Errorf("order: %s", got)
	}
	if len(r.store.seen) != 1 {
		t.Errorf("the backup was not on disk when Replace was called: %v", r.store.seen)
	}
	if res.BackupID == "" || res.NotifyErr != nil {
		t.Errorf("result %+v", res)
	}
	bk, err := r.backup.Get(res.BackupID)
	if err != nil || bk.Text != `C:\a;C:\b` || bk.Reason != "before saving edits" {
		t.Errorf("backup %+v %v", bk, err)
	}
}

func TestNoBackupMeansNoWrite(t *testing.T) {
	r := newRig(t, nil, nil)
	file := filepath.Join(t.TempDir(), "afile")
	os.WriteFile(file, []byte("x"), 0o644)
	r.saver.Backups = Backups{Dir: file}
	res, err := r.saver.Save(mustText(t, registry.EXPAND_SZ, `C:\a;C:\b`), mustText(t, registry.EXPAND_SZ, `C:\a`), "r")
	if err == nil || res.BackupID != "" {
		t.Fatalf("res %+v err %v", res, err)
	}
	if len(*r.log) != 0 {
		t.Errorf("the store or notify was called: %v", *r.log)
	}
	msg, warn := saveMessage(res, err)
	if !strings.HasPrefix(msg, "Could not make a backup, so nothing was saved: ") || !warn {
		t.Errorf("message %q", msg)
	}
}

func TestSaveWithoutChangesWritesNothing(t *testing.T) {
	r := newRig(t, nil, nil)
	v := mustText(t, registry.EXPAND_SZ, `C:\a;C:\b`)
	same := ParseValue(registry.EXPAND_SZ, u16s(`C:\a;C:\b`, 2)) // different bytes, same text and type
	for _, next := range []Value{v, same} {
		res, err := r.saver.Save(v, next, "r")
		if !errors.Is(err, ErrNoChange) || res.BackupID != "" {
			t.Errorf("res %+v err %v", res, err)
		}
	}
	if len(*r.log) != 0 {
		t.Errorf("something was called: %v", *r.log)
	}
	if _, err := os.Stat(r.backup.Dir); err == nil {
		t.Error("a backup folder was made")
	}
	// A different type is a change.
	if _, err := r.saver.Save(v, mustText(t, registry.SZ, `C:\a;C:\b`), "r"); err != nil {
		t.Errorf("a type change was refused: %v", err)
	}
}

func TestConflictAndWriteErrorsDoNotNotify(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"conflict", ErrChanged, "PATH was changed by another program. Nothing was saved."},
		{"write", fmt.Errorf("%w: %v", ErrNotWritten, errors.New("Access is denied.")), "Windows refused the change: Access is denied. Nothing was saved."},
	} {
		r := newRig(t, tc.err, nil)
		res, err := r.saver.Save(mustText(t, registry.EXPAND_SZ, `C:\a;C:\b`), mustText(t, registry.EXPAND_SZ, `C:\a`), "r")
		if !errors.Is(err, tc.err) && err != tc.err {
			t.Errorf("%s: err %v", tc.name, err)
		}
		if got := strings.Join(*r.log, ","); got != "replace" {
			t.Errorf("%s: calls %s", tc.name, got)
		}
		if res.BackupID == "" || len(backupFiles(t, r.backup)) != 1 {
			t.Errorf("%s: the backup is gone: %+v", tc.name, res)
		}
		msg, warn := saveMessage(res, err)
		if !warn || !strings.HasPrefix(msg, tc.want) {
			t.Errorf("%s: message %q", tc.name, msg)
		}
	}
}

// After a read-back failure PATH was written (or may have been), so Windows is still
// told: new programs must see what is stored now.
func TestReadBackFailuresStillTellWindows(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"mismatch", ErrReadBack, "PATH does not match what was written. Put the earlier one back with: pathmedic restore "},
		{"could not read", ErrReadFailed, "PATH was written but could not be read back to check it. Check it with pathmedic. To undo: pathmedic restore "},
	} {
		r := newRig(t, tc.err, nil)
		res, err := r.saver.Save(mustText(t, registry.EXPAND_SZ, `C:\a;C:\b`), mustText(t, registry.EXPAND_SZ, `C:\a`), "r")
		if !errors.Is(err, tc.err) {
			t.Errorf("%s: err %v", tc.name, err)
		}
		if got := strings.Join(*r.log, ","); got != "replace,notify" {
			t.Errorf("%s: calls %s", tc.name, got)
		}
		if res.BackupID == "" || res.NotifyErr != nil {
			t.Errorf("%s: result %+v", tc.name, res)
		}
		msg, warn := saveMessage(res, err)
		if !warn || msg != tc.want+res.BackupID {
			t.Errorf("%s: message %q", tc.name, msg)
		}
	}
	// And when Windows cannot be told either, the message says so.
	r := newRig(t, ErrReadFailed, errors.New("no answer"))
	res, err := r.saver.Save(mustText(t, registry.EXPAND_SZ, `C:\a;C:\b`), mustText(t, registry.EXPAND_SZ, `C:\a`), "r")
	if msg, _ := saveMessage(res, err); res.NotifyErr == nil || !strings.Contains(msg, "Windows did not confirm the update") ||
		!strings.HasSuffix(msg, "pathmedic restore "+res.BackupID) { // the command comes last, so it can be copied
		t.Errorf("message %q", msg)
	}
}

func TestNotifyFailureIsStillSaved(t *testing.T) {
	r := newRig(t, nil, errors.New("timed out"))
	res, err := r.saver.Save(mustText(t, registry.EXPAND_SZ, `C:\a;C:\b`), mustText(t, registry.EXPAND_SZ, `C:\a`), "r")
	if err != nil || res.NotifyErr == nil || res.BackupID == "" {
		t.Fatalf("res %+v err %v", res, err)
	}
	msg, warn := saveMessage(res, err)
	if !strings.HasPrefix(msg, "Saved") || !warn || !strings.Contains(msg, "sign out and in") {
		t.Errorf("message %q", msg)
	}
}

func TestSaveRefusesAProblemValue(t *testing.T) {
	r := newRig(t, nil, nil)
	bad := ParseValue(registry.BINARY, []byte{1, 2})
	if _, err := r.saver.Save(bad, mustText(t, registry.EXPAND_SZ, "a"), "r"); err == nil {
		t.Error("an old value with a problem was accepted")
	}
	if _, err := r.saver.Save(mustText(t, registry.EXPAND_SZ, "a"), bad, "r"); err == nil {
		t.Error("a new value with a problem was accepted")
	}
	if _, err := r.saver.Save(mustText(t, registry.EXPAND_SZ, "a"), Value{}, "r"); err == nil {
		t.Error("a missing new value was accepted")
	}
	if len(*r.log) != 0 {
		t.Errorf("calls: %v", *r.log)
	}
	if _, err := os.Stat(r.backup.Dir); err == nil {
		t.Error("a backup was made")
	}
}

func TestSaveWhenThereIsNoValueYet(t *testing.T) {
	r := newRig(t, nil, nil)
	res, err := r.saver.Save(Value{}, mustText(t, registry.EXPAND_SZ, `C:\a`), "r")
	if err != nil || res.BackupID != "" {
		t.Fatalf("res %+v err %v", res, err)
	}
	if got := strings.Join(*r.log, ","); got != "replace,notify" {
		t.Errorf("calls %s", got)
	}
	if msg, _ := saveMessage(res, err); msg != "Saved. Open a new terminal to use it." {
		t.Errorf("message %q", msg)
	}
}

func TestSaveMessages(t *testing.T) {
	const id = "20261217-143205"
	tests := []struct {
		name string
		res  SaveResult
		err  error
		want string
		warn bool
	}{
		{"saved", SaveResult{BackupID: id}, nil, "Saved. Open a new terminal to use it. To undo: pathmedic restore " + id, false},
		{"saved without a backup", SaveResult{}, nil, "Saved. Open a new terminal to use it.", false},
		{"notify failed", SaveResult{BackupID: id, NotifyErr: errors.New("x")}, nil,
			"Saved, but Windows did not confirm the update. If a new terminal has the old PATH, sign out and in. To undo: pathmedic restore " + id, true},
		{"notify failed without a backup", SaveResult{NotifyErr: errors.New("x")}, nil,
			"Saved, but Windows did not confirm the update. If a new terminal has the old PATH, sign out and in.", true},
		{"nothing to save", SaveResult{}, ErrNoChange, "Nothing to save.", false},
		{"no backup", SaveResult{}, &backupError{errors.New("disk full")}, "Could not make a backup, so nothing was saved: disk full", true},
		{"conflict", SaveResult{BackupID: id}, ErrChanged, "PATH was changed by another program. Nothing was saved.", true},
		{"refused", SaveResult{BackupID: id}, fmt.Errorf("%w: %v", ErrNotWritten, errors.New("Access is denied.")),
			"Windows refused the change: Access is denied. Nothing was saved.", true},
		{"read back", SaveResult{BackupID: id}, ErrReadBack,
			"PATH does not match what was written. Put the earlier one back with: pathmedic restore " + id, true},
		{"could not read back", SaveResult{BackupID: id}, ErrReadFailed,
			"PATH was written but could not be read back to check it. Check it with pathmedic. To undo: pathmedic restore " + id, true},
		{"could not read back, no backup", SaveResult{}, ErrReadFailed,
			"PATH was written but could not be read back to check it. Check it with pathmedic.", true},
		{"read back without a backup", SaveResult{}, ErrReadBack,
			"PATH does not match what was written. Check it with pathmedic.", true},
		{"anything else", SaveResult{}, errors.New("refusing to write"), "Could not save: refusing to write", true},
	}
	for _, tc := range tests {
		got, warn := saveMessage(tc.res, tc.err)
		if got != tc.want || warn != tc.warn {
			t.Errorf("%s:\n got  %q %v\n want %q %v", tc.name, got, warn, tc.want, tc.warn)
		}
	}
}

func TestSaveThenRestoreOnATempKey(t *testing.T) {
	for _, typ := range []uint32{registry.EXPAND_SZ, registry.SZ} {
		s := tempStore(t)
		const original = `%USERPROFILE%\go\bin;C:\a;C:\gone;;%SystemRoot%\system32;`
		setText(t, s, typ, original)
		wantType, wantData, _ := stored(t, s, "Path")
		notified := 0
		saver := Saver{Store: s, Backups: testBackups(t), Notify: func() error { notified++; return nil }}

		old := mustRead(t, s)
		next := mustText(t, typ, Split(original).Remove(2).Remove(2).Text())
		res, err := saver.Save(old, next, "before saving edits")
		if err != nil || res.BackupID == "" {
			t.Fatalf("save: %+v %v", res, err)
		}
		if gt, gd, _ := stored(t, s, "Path"); gt != typ || !bytes.Equal(gd, next.Data) {
			t.Fatalf("the edit was not stored: %d %v", gt, gd)
		}
		// Restore: put the backup back, with the value as it is now as `old`.
		bk, err := saver.Backups.Get(res.BackupID)
		if err != nil {
			t.Fatal(err)
		}
		want, err := bk.Value()
		if err != nil {
			t.Fatal(err)
		}
		res2, err := saver.Save(mustRead(t, s), want, "before restoring "+res.BackupID)
		if err != nil {
			t.Fatal(err)
		}
		gt, gd, _ := stored(t, s, "Path")
		if gt != wantType || !bytes.Equal(gd, wantData) {
			t.Errorf("type %d: restored %d %q, want %d %q", typ, gt, gd, wantType, wantData)
		}
		if notified != 2 || res2.BackupID == res.BackupID || len(backupFiles(t, saver.Backups)) != 2 {
			t.Errorf("notified %d times, backups %v", notified, backupFiles(t, saver.Backups))
		}
	}
}

// ---- telling Windows, on a window the test made ----

var (
	kernel32              = windows.NewLazySystemDLL("kernel32.dll")
	pRegisterClassExW     = user32.NewProc("RegisterClassExW")
	pUnregisterClassW     = user32.NewProc("UnregisterClassW")
	pCreateWindowExW      = user32.NewProc("CreateWindowExW")
	pDestroyWindow        = user32.NewProc("DestroyWindow")
	pDefWindowProcW       = user32.NewProc("DefWindowProcW")
	pGetMessageW          = user32.NewProc("GetMessageW")
	pDispatchMessageW     = user32.NewProc("DispatchMessageW")
	pPostQuitMessage      = user32.NewProc("PostQuitMessage")
	pSendMessageW         = user32.NewProc("SendMessageW")
	pGetModuleHandleW     = kernel32.NewProc("GetModuleHandleW")
	wmApp                 = uint32(0x8000)
	hwndMessage           = ^uintptr(2) // HWND_MESSAGE, which is (HWND)-3
	testWindowClassNumber atomic.Int32
)

type wndClassEx struct {
	size       uint32
	style      uint32
	wndProc    uintptr
	clsExtra   int32
	wndExtra   int32
	instance   uintptr
	icon       uintptr
	cursor     uintptr
	background uintptr
	menuName   *uint16
	className  *uint16
	iconSm     uintptr
}

type msgStruct struct {
	hwnd    uintptr
	message uint32
	wParam  uintptr
	lParam  uintptr
	time    uint32
	ptX     int32
	ptY     int32
}

type received struct {
	msg    uint32
	wparam uintptr
	text   string
}

// messageWindow makes a hidden message-only window on its own locked thread
// and returns it, what it received, and a function that destroys it.
func messageWindow(t *testing.T) (hwnd windows.HWND, got *[]received, mu *sync.Mutex, destroy func()) {
	t.Helper()
	var list []received
	got, mu = &list, &sync.Mutex{}
	className, _ := syscall.UTF16PtrFromString(fmt.Sprintf("pathmedic-test-window-%d-%d", os.Getpid(), testWindowClassNumber.Add(1)))
	ready := make(chan windows.HWND, 1)
	done := make(chan struct{})

	// The last parameter is a *uint16, not a uintptr, so that go vet accepts
	// reading the text it points to.
	proc := syscall.NewCallback(func(h windows.HWND, msg uint32, wparam uintptr, lparam *uint16) uintptr {
		switch msg {
		case 0x001A: // WM_SETTINGCHANGE
			text := ""
			if lparam != nil {
				text = windows.UTF16PtrToString(lparam)
			}
			mu.Lock()
			list = append(list, received{msg, wparam, text})
			mu.Unlock()
			return 1
		case wmApp:
			pDestroyWindow.Call(uintptr(h))
			return 0
		case 0x0002: // WM_DESTROY
			pPostQuitMessage.Call(0)
			return 0
		}
		r, _, _ := pDefWindowProcW.Call(uintptr(h), uintptr(msg), wparam, uintptr(unsafe.Pointer(lparam)))
		return r
	})

	go func() {
		defer close(done)
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		inst, _, _ := pGetModuleHandleW.Call(0)
		wc := wndClassEx{wndProc: proc, instance: inst, className: className}
		wc.size = uint32(unsafe.Sizeof(wc))
		if a, _, err := pRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc))); a == 0 {
			t.Errorf("RegisterClassEx: %v", err)
			ready <- 0
			return
		}
		defer pUnregisterClassW.Call(uintptr(unsafe.Pointer(className)), inst)
		h, _, err := pCreateWindowExW.Call(0, uintptr(unsafe.Pointer(className)), uintptr(unsafe.Pointer(className)),
			0, 0, 0, 0, 0, hwndMessage, 0, inst, 0)
		if h == 0 {
			t.Errorf("CreateWindowEx: %v", err)
			ready <- 0
			return
		}
		ready <- windows.HWND(h)
		var m msgStruct
		for {
			r, _, _ := pGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
			if int32(r) <= 0 {
				return
			}
			pDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
		}
	}()
	hwnd = <-ready
	if hwnd == 0 {
		t.FailNow()
	}
	var once sync.Once
	destroy = func() {
		once.Do(func() {
			pSendMessageW.Call(uintptr(hwnd), uintptr(wmApp), 0, 0)
			<-done
		})
	}
	t.Cleanup(destroy)
	return hwnd, got, mu, destroy
}

func TestSettingChangeReachesOneWindow(t *testing.T) {
	hwnd, got, mu, destroy := messageWindow(t)
	if err := sendSettingChange(hwnd, "pathmedic-test", time.Second); err != nil {
		t.Fatalf("send: %v", err)
	}
	mu.Lock()
	list := append([]received(nil), *got...)
	mu.Unlock()
	if len(list) != 1 || list[0].msg != 0x1A || list[0].wparam != 0 || list[0].text != "pathmedic-test" {
		t.Errorf("received %+v", list)
	}
	destroy()
	if err := sendSettingChange(hwnd, "pathmedic-test", time.Second); err == nil {
		t.Error("a destroyed window answered")
	}
}
