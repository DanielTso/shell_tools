package main

import (
	"encoding/binary"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"golang.org/x/sys/windows"

	"github.com/DanielTso/shell_tools/internal/nolink"
)

// fakeLinks is a small file system of entries and links. It records every step
// taken, so a test can see that nothing past an online-only folder was touched
// and that every node was let go of.
type fakeLinks struct {
	entries map[string][2]uint32 // lower-case path -> attributes, reparse tag
	names   map[string]string    // lower-case path -> the path as it is really written
	links   map[string]string    // lower-case path -> the target as stored
	rel     map[string]bool      // relative symlinks
	noTrue  map[string]bool      // lower-case paths that Windows cannot give a true path for
	trueAs  map[string]string    // lower-case path -> the true path Windows gives for it, when that is another name

	roots     []string // every root opened
	children  []string // every child step, as the path it makes
	linkReads []string
	live      int // nodes with a handle that have not been closed
}

func newFakeLinks() *fakeLinks {
	return &fakeLinks{entries: map[string][2]uint32{}, names: map[string]string{}, links: map[string]string{},
		rel: map[string]bool{}, noTrue: map[string]bool{}, trueAs: map[string]string{}}
}

func (f *fakeLinks) set(p string, attrs, tag uint32) {
	f.entries[lc(p)] = [2]uint32{attrs, tag}
	f.names[lc(p)] = p
}

func (f *fakeLinks) dir(p string)  { f.set(p, windows.FILE_ATTRIBUTE_DIRECTORY, 0) }
func (f *fakeLinks) file(p string) { f.set(p, windows.FILE_ATTRIBUTE_ARCHIVE, 0) }
func (f *fakeLinks) offline(p string) {
	f.set(p, windows.FILE_ATTRIBUTE_DIRECTORY|windows.FILE_ATTRIBUTE_RECALL_ON_OPEN, 0)
}
func (f *fakeLinks) junction(p, target string) {
	f.set(p, windows.FILE_ATTRIBUTE_DIRECTORY|windows.FILE_ATTRIBUTE_REPARSE_POINT, windows.IO_REPARSE_TAG_MOUNT_POINT)
	f.links[lc(p)] = target
}

// symlink is a symbolic link to a folder that also carries the offline mark.
func (f *fakeLinks) offlineSymlink(p, target string) {
	f.set(p, windows.FILE_ATTRIBUTE_DIRECTORY|windows.FILE_ATTRIBUTE_REPARSE_POINT|windows.FILE_ATTRIBUTE_OFFLINE, windows.IO_REPARSE_TAG_SYMLINK)
	f.links[lc(p)] = target
}

type fakeNode struct {
	f      *fakeLinks
	path   string // really written
	attrs  uint32
	tag    uint32
	handle bool
	closed bool
}

func (f *fakeLinks) root(r string) (pathNode, error) {
	f.roots = append(f.roots, r)
	f.live++
	return &fakeNode{f: f, path: r, attrs: windows.FILE_ATTRIBUTE_DIRECTORY, handle: true}, nil
}

func (n *fakeNode) child(name string) (pathNode, error) {
	if !n.handle {
		panic("a step was taken below a part that has no handle: " + n.path)
	}
	p := joinPath(n.path, name)
	n.f.children = append(n.f.children, p)
	e, ok := n.f.entries[lc(p)]
	if !ok {
		return nil, windows.ERROR_FILE_NOT_FOUND
	}
	real := n.f.names[lc(p)]
	c := &fakeNode{f: n.f, path: joinPath(n.path, filepath.Base(real)), attrs: e[0], tag: e[1]}
	c.handle = !nolink.IsLink(c.attrs, c.tag) && c.attrs&onlineOnlyAttrs == 0
	if c.handle {
		n.f.live++
	}
	return c, nil
}

func (n *fakeNode) name() string {
	if i := strings.LastIndexByte(n.path, '\\'); i >= 0 && i < len(n.path)-1 {
		return n.path[i+1:]
	}
	return n.path
}

func (n *fakeNode) info() (uint32, uint32) { return n.attrs, n.tag }

func (n *fakeNode) link() (string, bool, error) {
	n.f.linkReads = append(n.f.linkReads, n.path)
	return n.f.links[lc(n.path)], n.f.rel[lc(n.path)], nil
}

func (n *fakeNode) truePath() (string, bool) {
	if !n.handle || n.f.noTrue[lc(n.path)] {
		return "", false
	}
	if p, ok := n.f.trueAs[lc(n.path)]; ok {
		return p, true
	}
	return n.path, true
}

func (n *fakeNode) close() {
	if n.handle && !n.closed {
		n.closed = true
		n.f.live--
	}
}

func (f *fakeLinks) wasStepped(p string) bool {
	for _, a := range f.children {
		if strings.EqualFold(a, p) {
			return true
		}
	}
	return false
}

func TestResolveLinksLeavesAPlainPathAlone(t *testing.T) {
	f := newFakeLinks()
	f.dir(`C:\a`)
	f.dir(`C:\a\b`)
	r, err := resolveLinks(f, `C:\a\b`)
	got, online := r.Path, r.Online
	if err != nil || online || got != `C:\a\b` {
		t.Fatalf("got %q %v %v", got, online, err)
	}
	r, err = resolveLinks(f, `C:\`)
	got = r.Path
	if err != nil || got != `C:\` {
		t.Fatalf("root: %q %v", got, err)
	}
	if len(f.linkReads) != 0 {
		t.Errorf("read links: %q", f.linkReads)
	}
}

func TestResolveLinksFollowsAChainAndAnInnerLink(t *testing.T) {
	f := newFakeLinks()
	f.dir(`C:\real`)
	f.dir(`C:\real\sub`)
	f.dir(`C:\work`)
	f.junction(`C:\work\one`, `\??\C:\work\two`)
	f.junction(`C:\work\two`, `\??\C:\real`)
	r, err := resolveLinks(f, `C:\work\one\sub`)
	got, online := r.Path, r.Online
	if err != nil || online || got != `C:\real\sub` {
		t.Fatalf("got %q %v %v", got, online, err)
	}
}

func TestResolveLinksFollowsARelativeSymlink(t *testing.T) {
	f := newFakeLinks()
	f.dir(`C:\real`)
	f.dir(`C:\work`)
	f.junction(`C:\work\rel`, `..\real`)
	f.rel[lc(`C:\work\rel`)] = true
	r, err := resolveLinks(f, `C:\work\rel`)
	got := r.Path
	if err != nil || got != `C:\real` {
		t.Fatalf("got %q %v", got, err)
	}
}

func TestResolveLinksStopsAtALoopOrALongChain(t *testing.T) {
	f := newFakeLinks()
	f.dir(`C:\work`)
	f.junction(`C:\work\a`, `\??\C:\work\b`)
	f.junction(`C:\work\b`, `\??\C:\work\a`)
	if _, err := resolveLinks(f, `C:\work\a`); !errors.Is(err, errLinkLoop) {
		t.Fatalf("loop: %v", err)
	}
	g := newFakeLinks()
	g.dir(`C:\work`)
	g.dir(`C:\end`)
	for i := 0; i < maxLinkHops+2; i++ {
		next := `\??\C:\work\l` + string(rune('b'+i))
		if i == maxLinkHops+1 {
			next = `\??\C:\end`
		}
		g.junction(`C:\work\l`+string(rune('a'+i)), next)
	}
	if _, err := resolveLinks(g, `C:\work\la`); !errors.Is(err, errLinkLoop) {
		t.Fatalf("long chain: %v", err)
	}
	if f.live != 0 || g.live != 0 {
		t.Errorf("nodes left open: %d and %d", f.live, g.live)
	}
}

func TestResolveLinksRefusesAnetworkTargetWithoutTouchingIt(t *testing.T) {
	f := newFakeLinks()
	f.dir(`C:\work`)
	for _, target := range []string{`\??\UNC\server\share\x`, `\\server\share`, `\\?\UNC\server\share`} {
		f.junction(`C:\work\net`, target)
		f.roots, f.children, f.linkReads = nil, nil, nil
		if _, err := resolveLinks(f, `C:\work\net\inner`); !errors.Is(err, errNetwork) {
			t.Errorf("%s: %v", target, err)
		}
		if len(f.children) != 2 { // C:\work and C:\work\net, nothing beyond
			t.Errorf("%s: stepped %q", target, f.children)
		}
		if len(f.roots) != 1 || f.roots[0] != `C:\` {
			t.Errorf("%s: roots %q", target, f.roots)
		}
	}
	if f.live != 0 {
		t.Errorf("%d nodes left open", f.live)
	}
}

func TestResolveLinksRefusesAMappedNetworkDriveThroughALink(t *testing.T) {
	old := driveType
	driveType = func(root string) uint32 {
		if strings.HasPrefix(strings.ToUpper(root), "Q:") {
			return windows.DRIVE_REMOTE
		}
		return old(root)
	}
	t.Cleanup(func() { driveType = old })
	f := newFakeLinks()
	f.dir(`C:\work`)
	f.junction(`C:\work\net`, `\??\Q:\share`)
	if _, err := resolveLinks(f, `C:\work\net`); !errors.Is(err, errNetwork) {
		t.Fatalf("got %v", err)
	}
	for _, r := range f.roots {
		if strings.HasPrefix(strings.ToUpper(r), "Q:") {
			t.Errorf("the network drive was opened: %q", f.roots)
		}
	}
}

func TestResolveLinksOpensNothingBelowAnOnlineOnlyPart(t *testing.T) {
	f := newFakeLinks()
	f.dir(`C:\work`)
	f.offline(`C:\cloud`)
	f.dir(`C:\cloud\inside`)
	f.junction(`C:\work\link`, `\??\C:\cloud`)
	r, err := resolveLinks(f, `C:\work\link\inside\file.txt`)
	got, online := r.Path, r.Online
	if err != nil || !online || !strings.EqualFold(got, `C:\cloud\inside\file.txt`) {
		t.Fatalf("got %q %v %v", got, online, err)
	}
	if r.Below != `C:\cloud` {
		t.Errorf("below %q", r.Below)
	}
	if f.wasStepped(`C:\cloud\inside`) {
		t.Errorf("looked inside an online-only folder: %q", f.children)
	}
	if f.live != 0 {
		t.Errorf("%d nodes left open", f.live)
	}
}

func TestResolveLinksOnlyFollowsDriveAndVolumeTargets(t *testing.T) {
	f := newFakeLinks()
	f.dir(`C:\work`)
	f.dir(`D:\ok`)
	f.dir(`C:\ok`)
	f.dir(`\\?\Volume{1234}\ok`)
	for _, c := range []struct {
		target string
		ok     bool
	}{
		{`\??\C:\ok`, true},
		{`\??\d:\ok`, true},
		{`\??\Volume{1234}\ok`, true},
		{`\??\GLOBALROOT\Device\HarddiskVolume3\x`, false},
		{`\Device\HarddiskVolume3\x`, false},
		{`\??\pipe\x`, false},
		{`\??\Global\C:\x`, false},
		{`something-else`, false},
	} {
		f.junction(`C:\work\j`, c.target)
		_, err := resolveLinks(f, `C:\work\j`)
		if c.ok {
			if err != nil {
				t.Errorf("%s was refused: %v", c.target, err)
			}
			continue
		}
		if !errors.Is(err, errLinkTarget) {
			t.Errorf("%s: %v, want errLinkTarget", c.target, err)
		}
	}
}

func TestResolveLinksReturnsTheAttributesItRead(t *testing.T) {
	f := newFakeLinks()
	f.dir(`C:\work`)
	f.file(`C:\work\file.txt`)
	r, err := resolveLinks(f, `C:\work\file.txt`)
	if err != nil || r.Folder() || r.Attrs != windows.FILE_ATTRIBUTE_ARCHIVE {
		t.Fatalf("file: %+v %v", r, err)
	}
	r, _ = resolveLinks(f, `C:\work`)
	if !r.Folder() {
		t.Errorf("folder: %+v", r)
	}
	// Through a link: the attributes are those of what it leads to.
	f.junction(`C:\work\j`, `\??\C:\work`)
	if r, _ = resolveLinks(f, `C:\work\j`); !r.Folder() || r.Path != `C:\work` {
		t.Errorf("link: %+v", r)
	}
	// Below an online-only folder nothing is known of the last part.
	f.offline(`C:\cloud`)
	r, _ = resolveLinks(f, `C:\cloud\sub\x`)
	if !r.Online || r.Folder() || r.Below != `C:\cloud` || r.Path != `C:\cloud\sub\x` {
		t.Errorf("below online-only: %+v", r)
	}
	if r, _ = resolveLinks(f, `C:\cloud`); !r.Online || !r.Folder() {
		t.Errorf("the online-only folder itself: %+v", r)
	}
}

func TestResolveLinksReportsAMissingPart(t *testing.T) {
	f := newFakeLinks()
	f.dir(`C:\work`)
	f.junction(`C:\work\broken`, `\??\C:\nowhere`)
	if _, err := resolveLinks(f, `C:\work\broken`); !errors.Is(err, windows.ERROR_FILE_NOT_FOUND) {
		t.Fatalf("got %v", err)
	}
	if f.live != 0 {
		t.Errorf("%d nodes left open", f.live)
	}
}

// The link test comes before the online-only test. A symbolic link that also
// carries the offline mark is a link: read for where it leads, and not taken for
// a file that is not on this PC.
func TestLinkWithOfflineMarkIsReadAsALink(t *testing.T) {
	f := newFakeLinks()
	f.dir(`C:\a`)
	f.offlineSymlink(`C:\a\out`, `\??\UNC\h\s`)
	_, err := resolveLinks(f, `C:\a\out\app.dll`)
	if !errors.Is(err, errNetwork) {
		t.Fatalf("a link to the network marked offline gave %v, want errNetwork", err)
	}
	for _, p := range f.children {
		if strings.HasPrefix(p, `\\`) {
			t.Errorf("stepped to %q", p)
		}
	}

	g := newFakeLinks()
	g.dir(`C:\a`)
	g.dir(`C:\real`)
	g.file(`C:\real\app.dll`)
	g.offlineSymlink(`C:\a\out`, `\??\C:\real`)
	r, err := resolveLinks(g, `C:\a\out\app.dll`)
	if err != nil || r.Online || r.Path != `C:\real\app.dll` {
		t.Fatalf("a link to a local folder marked offline: %+v %v", r, err)
	}
	if g.live != 0 {
		t.Errorf("%d nodes left open", g.live)
	}
}

// The same with a real junction, which needs no privilege: the offline mark is
// set on the junction itself, and a path through it must still be followed.
func TestLiveJunctionWithOfflineMarkIsReadAsALink(t *testing.T) {
	root := tempRoot(t)
	real := filepath.Join(root, "real")
	writeFile(t, filepath.Join(real, "app.dll"))
	link := filepath.Join(root, "out")
	mkJunction(t, link, real)
	setOffline(t, link)
	// The mark is on the junction and not on what it leads to.
	if a, err := windows.GetFileAttributes(utf16Ptr(t, real)); err != nil || a&windows.FILE_ATTRIBUTE_OFFLINE != 0 {
		t.Fatalf("the mark went to the folder behind the junction: %x %v", a, err)
	}
	got, err := ResolveTarget(filepath.Join(link, "app.dll"))
	if err != nil || got.OnlineOnly || got.Path != filepath.Join(real, "app.dll") {
		t.Fatalf("a junction marked offline was not read as a link: %+v %v", got, err)
	}
	if c := newWinSource().Canonical(link); c != real {
		t.Errorf("Canonical %q, want %q", c, real)
	}
}

func utf16Ptr(t *testing.T, s string) *uint16 {
	t.Helper()
	p, err := windows.UTF16PtrFromString(s)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestResolveLinksUsesTheLongNamesOfTheFolders(t *testing.T) {
	f := newFakeLinks()
	f.dir(`C:\Program Files`)
	f.dir(`C:\Program Files\Real Folder`)
	var r linkResult
	var err error
	r, err = resolveLinks(f, `c:\PROGRAM FILES\real folder`)
	if err != nil || r.Path != `C:\Program Files\Real Folder` || r.True != `C:\Program Files\Real Folder` {
		t.Fatalf("got %+v %v", r, err)
	}
	// An online-only part is named in full too, and what was typed below it stays as typed.
	f.offline(`C:\Cloud Folder`)
	r, err = resolveLinks(f, `C:\CLOUD folder\Typed\As\Is`)
	if err != nil || !r.Online || r.Below != `C:\Cloud Folder` || r.Path != `C:\Cloud Folder\Typed\As\Is` || r.True != "" {
		t.Fatalf("got %+v %v", r, err)
	}
}

func TestResolveLinksAsksForTheTruePathOfTheLastPartOnly(t *testing.T) {
	f := newFakeLinks()
	f.dir(`C:\a`)
	f.dir(`C:\a\b`)
	r, err := resolveLinks(f, `C:\a\b`)
	if err != nil || r.True != `C:\a\b` {
		t.Fatalf("got %+v %v", r, err)
	}
	f.noTrue[lc(`C:\a\b`)] = true
	if r, err = resolveLinks(f, `C:\a\b`); err != nil || r.True != "" || r.Path != `C:\a\b` {
		t.Fatalf("Windows could not say: %+v %v", r, err)
	}
}

func TestLinkErrWordsNolinkErrors(t *testing.T) {
	if err := linkErr(nolink.ErrNotFound); !errors.Is(err, windows.ERROR_FILE_NOT_FOUND) {
		t.Errorf("not found: %v", err)
	}
	if err := linkErr(nolink.ErrBadName); !errors.Is(err, windows.ERROR_INVALID_NAME) {
		t.Errorf("bad name: %v", err)
	}
	// A folder that answered for another name could not be read. It must never read as absent.
	err := linkErr(nolink.ErrNameMismatch)
	if !errors.Is(err, nolink.ErrNameMismatch) || errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) || errors.Is(err, windows.ERROR_INVALID_NAME) {
		t.Errorf("a mismatch became %v", err)
	}
}

func reparseBuffer(tag uint32, sub, print string, flags uint32) []byte {
	enc := func(s string) []byte {
		var b []byte
		for _, u := range utf16.Encode([]rune(s)) {
			b = binary.LittleEndian.AppendUint16(b, u)
		}
		return b
	}
	subB, printB := enc(sub), enc(print)
	var buf []byte
	buf = binary.LittleEndian.AppendUint32(buf, tag)
	buf = binary.LittleEndian.AppendUint16(buf, 0) // data length, not used by the parser
	buf = binary.LittleEndian.AppendUint16(buf, 0)
	buf = binary.LittleEndian.AppendUint16(buf, 0)                   // substitute name offset
	buf = binary.LittleEndian.AppendUint16(buf, uint16(len(subB)))   // and length
	buf = binary.LittleEndian.AppendUint16(buf, uint16(len(subB)))   // print name offset
	buf = binary.LittleEndian.AppendUint16(buf, uint16(len(printB))) // and length
	if tag == windows.IO_REPARSE_TAG_SYMLINK {
		buf = binary.LittleEndian.AppendUint32(buf, flags)
	}
	buf = append(buf, subB...)
	return append(buf, printB...)
}

func TestParseReparse(t *testing.T) {
	for _, c := range []struct {
		name string
		buf  []byte
		want string
		rel  bool
		ok   bool
	}{
		{"junction", reparseBuffer(windows.IO_REPARSE_TAG_MOUNT_POINT, `\??\C:\real`, `C:\real`, 0), `\??\C:\real`, false, true},
		{"absolute symlink", reparseBuffer(windows.IO_REPARSE_TAG_SYMLINK, `\??\D:\x`, `D:\x`, 0), `\??\D:\x`, false, true},
		{"relative symlink", reparseBuffer(windows.IO_REPARSE_TAG_SYMLINK, `..\x`, `..\x`, 1), `..\x`, true, true},
		{"network symlink", reparseBuffer(windows.IO_REPARSE_TAG_SYMLINK, `\??\UNC\s\share`, `\\s\share`, 0), `\??\UNC\s\share`, false, true},
		{"another kind of reparse point", reparseBuffer(0x9000001A, "x", "x", 0), "", false, false},
		{"too short", []byte{3, 0, 0}, "", false, false},
		{"offsets past the end", append(reparseBuffer(windows.IO_REPARSE_TAG_MOUNT_POINT, `\??\C:\a`, `C:\a`, 0)[:20], 1), "", false, false},
	} {
		got, rel, ok := parseReparse(c.buf)
		if got != c.want || rel != c.rel || ok != c.ok {
			t.Errorf("%s: got %q %v %v, want %q %v %v", c.name, got, rel, ok, c.want, c.rel, c.ok)
		}
	}
}

func TestLinkTarget(t *testing.T) {
	for _, c := range []struct {
		raw, base string
		rel       bool
		want      string
	}{
		{`\??\C:\real`, `C:\work`, false, `C:\real`},
		{`\\?\C:\real`, `C:\work`, false, `C:\real`},
		{`\??\UNC\server\share\x`, `C:\work`, false, `\\server\share\x`},
		{`\??\Volume{1234}\dir`, `C:\work`, false, `\\?\Volume{1234}\dir`},
		{`..\real`, `C:\work\sub`, true, `C:\work\real`},
		{`real`, `C:\work`, true, `C:\work\real`},
		{`\other\x`, `C:\work`, true, `C:\other\x`},
		{`D:\x`, `C:\work`, true, `D:\x`},
	} {
		if got := linkTarget(c.raw, c.base, c.rel); got != c.want {
			t.Errorf("linkTarget(%q, %q, %v) = %q, want %q", c.raw, c.base, c.rel, got, c.want)
		}
	}
}

// ---- live, in the test's own folders ----

func offlineFolder(t *testing.T, parent, name string) string {
	t.Helper()
	dir := filepath.Join(parent, name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	setOffline(t, dir)
	return dir
}

func TestLiveJunctionToAnOnlineOnlyFolderIsNeverOpened(t *testing.T) {
	root := tempRoot(t)
	cloud := offlineFolder(t, root, "cloud")
	one := filepath.Join(root, "one")
	two := filepath.Join(root, "two")
	mkJunction(t, two, cloud)
	mkJunction(t, one, two) // a chain of two
	opened := spyOpener(t)

	got, err := ResolveTarget(one)
	if err != nil || !got.OnlineOnly || !got.Folder {
		t.Fatalf("got %+v %v", got, err)
	}
	if !strings.EqualFold(got.Path, cloud) {
		t.Errorf("path %q, want the folder it leads to: %q", got.Path, cloud)
	}
	if c := newWinSource().Canonical(one); !strings.EqualFold(c, cloud) {
		t.Errorf("Canonical %q, want the resolved path %q, not the text", c, cloud)
	}
	if p := openedAtOrBelow(*opened, cloud); p != "" {
		t.Fatalf("opened %q, in an online-only folder: %q", p, *opened)
	}
	// Through the junction to a file: the same.
	file := writeFile(t, filepath.Join(root, "plain", "cloud.txt"))
	setOffline(t, file)
	mkJunction(t, filepath.Join(root, "toplain"), filepath.Join(root, "plain"))
	got, err = ResolveTarget(filepath.Join(root, "toplain", "cloud.txt"))
	if p := openedAtOrBelow(*opened, file); err != nil || !got.OnlineOnly || got.Folder || p != "" {
		t.Fatalf("file through a junction: %+v %v opened %q", got, err, *opened)
	}
}

func TestLiveJunctionToAnOrdinaryFolderIsFollowed(t *testing.T) {
	root := tempRoot(t)
	real := filepath.Join(root, "Real-Folder")
	if err := os.MkdirAll(real, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	mkJunction(t, link, real)
	if got, err := ResolveTarget(strings.ToUpper(link)); err != nil || got.Path != real || !got.Folder || got.OnlineOnly {
		t.Fatalf("got %+v %v", got, err)
	}
	if got := newWinSource().Canonical(link); got != real {
		t.Errorf("Canonical %q want %q", got, real)
	}
	gone := filepath.Join(root, "gone")
	if err := os.MkdirAll(gone, 0o700); err != nil {
		t.Fatal(err)
	}
	broken := filepath.Join(root, "broken")
	mkJunction(t, broken, gone)
	os.Remove(gone)
	if _, err := ResolveTarget(broken); !errors.Is(err, errNotFound) {
		t.Errorf("a junction to nowhere: %v", err)
	}
}

func TestLiveSymlinkToTheNetworkIsRefusedWithoutTouchingIt(t *testing.T) {
	root := tempRoot(t)
	link := filepath.Join(root, "netlink")
	if out, err := exec.Command("cmd", "/c", "mklink", "/D", link, `\\lockhound-test-server.invalid\share`).CombinedOutput(); err != nil {
		t.Skipf("cannot make a symbolic link here: %v: %s", err, out)
	}
	t.Cleanup(func() { os.Remove(link) })
	start := time.Now()
	if _, err := ResolveTarget(link); !errors.Is(err, errNetwork) {
		t.Fatalf("got %v", err)
	}
	if got := newWinSource().Canonical(link); got != networkFolder {
		t.Errorf("Canonical %q, want %q", got, networkFolder)
	}
	if time.Since(start) > 2*time.Second {
		t.Errorf("took %v: was the network touched?", time.Since(start))
	}
}

func TestCanonicalFolderBehindLinks(t *testing.T) {
	target := Target{Path: `C:\proj`, Folder: true}
	inTarget := func(p string) bool { _, ok := Inside(target.Path, p); return ok }
	f := newFakeLinks()
	f.dir(`C:\proj`)
	f.dir(`C:\proj\real`)
	f.dir(`D:\outside`)
	f.offline(`D:\cloud`)
	f.dir(`D:\cloud\deep`)
	f.junction(`C:\proj\toOutside`, `\??\D:\outside`)
	f.junction(`C:\proj\toNet`, `\??\UNC\server\share`)
	f.junction(`C:\proj\toCloud`, `\??\D:\cloud`)
	f.junction(`C:\proj\toDevice`, `\??\GLOBALROOT\Device\HarddiskVolume3\x`)
	f.junction(`C:\proj\toNowhere`, `\??\D:\nowhere`)
	f.junction(`C:\proj\loopA`, `\??\C:\proj\loopB`)
	f.junction(`C:\proj\loopB`, `\??\C:\proj\loopA`)
	for _, c := range []struct {
		folder string
		inside bool   // may be reported as inside the target
		want   string // "" means: could not be told
		exact  bool
	}{
		{`C:\proj\real`, true, `C:\proj\real`, false},
		{`C:\proj\toOutside`, false, `D:\outside`, true},
		{`C:\proj\toCloud\deep`, false, `D:\cloud\deep`, true}, // online-only: the resolved path, not the text
		{`C:\proj\toNet`, false, networkFolder, true},
		{`C:\proj\toDevice`, false, "", true},
		{`C:\proj\toNowhere`, false, "", true},
		{`C:\proj\loopA`, false, "", true},
	} {
		got := canonicalFolder(f, c.folder)
		if c.exact && got != c.want {
			t.Errorf("%s: got %q want %q", c.folder, got, c.want)
		}
		if got != "" && inTarget(got) != c.inside {
			t.Errorf("%s: %q inside the target is %v, want %v", c.folder, got, inTarget(got), c.inside)
		}
	}
	if !strings.HasPrefix(networkFolder, `\\`) {
		t.Error("the network stand-in must not look like a local path")
	}
}

// A working folder is walked from its drive and its true path is asked from the
// last handle. Nothing is opened a second time by its name.
func TestCanonicalFolderOpensNothingByNameAgain(t *testing.T) {
	f := newFakeLinks()
	f.dir(`C:\Proj`)
	f.dir(`C:\Proj\Real`)
	f.dir(`D:\Outside`)
	f.junction(`C:\Proj\to`, `\??\D:\Outside`)
	for _, c := range []struct{ folder, want string }{
		{`c:\proj\REAL`, `C:\Proj\Real`},
		{`C:\Proj\to`, `D:\Outside`},
	} {
		f.roots, f.children = nil, nil
		if got := canonicalFolder(f, c.folder); got != c.want {
			t.Errorf("%s: got %q, want %q", c.folder, got, c.want)
		}
		for _, r := range f.roots {
			if len(r) != 3 || r[1] != ':' || r[2] != '\\' {
				t.Errorf("%s: a root that is not a drive was opened: %q", c.folder, r)
			}
		}
		for _, p := range f.children {
			if strings.Count(p, `\`) == 0 {
				t.Errorf("%s: odd step %q", c.folder, p)
			}
		}
	}
	// The answer is the fake's true path, whatever the text said.
	f.noTrue[lc(`C:\Proj\Real`)] = true
	if got := canonicalFolder(f, `c:\proj\real`); got != `C:\Proj\Real` {
		t.Errorf("no true path: got %q, want the walked path", got)
	}
	if f.live != 0 {
		t.Errorf("%d nodes left open", f.live)
	}
}

func TestCanonicalFolderDoesNotOpenANetworkTarget(t *testing.T) {
	f := newFakeLinks()
	f.dir(`C:\proj`)
	f.junction(`C:\proj\net`, `\??\UNC\h\s\x`)
	if got := canonicalFolder(f, `C:\proj\net\deeper`); got != networkFolder {
		t.Fatalf("got %q, want %q", got, networkFolder)
	}
	for _, r := range f.roots {
		if strings.HasPrefix(r, `\\`) {
			t.Errorf("a network root was opened: %q", r)
		}
	}
	for _, p := range f.children {
		if strings.HasPrefix(p, `\\`) || strings.Contains(strings.ToLower(p), `\deeper`) {
			t.Errorf("a step at or below the target: %q", p)
		}
	}
	if f.live != 0 {
		t.Errorf("%d nodes left open", f.live)
	}
}

// A folder on a volume that is mounted in a folder: Windows gives the true path
// through the mount point, which is a link. The walk must not use it.
func mountFake() *fakeLinks {
	f := newFakeLinks()
	f.dir(`C:\mnt`)
	f.junction(`C:\mnt\x`, `\??\Volume{1234}\`)
	f.dir(`\\?\Volume{1234}\sub`)
	f.file(`\\?\Volume{1234}\sub\a.txt`)
	f.trueAs[lc(`\\?\Volume{1234}\sub`)] = `C:\mnt\x\sub`
	f.trueAs[lc(`\\?\Volume{1234}\sub\a.txt`)] = `C:\mnt\x\sub\a.txt`
	return f
}

func TestResolveTargetOnAMountedVolumeKeepsTheLinkFreePathToWalk(t *testing.T) {
	old := realLinks
	realLinks = mountFake()
	t.Cleanup(func() { realLinks = old })
	got, err := ResolveTarget(`C:\mnt\x\sub`)
	if err != nil {
		t.Fatal(err)
	}
	want := Target{Path: `C:\mnt\x\sub`, Folder: true, Walk: `\\?\Volume{1234}\sub`, Looked: `\\?\Volume{1234}\sub`}
	if got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	if got.show(`\\?\Volume{1234}\sub\d\a.txt`) != `C:\mnt\x\sub\d\a.txt` || got.show(`\\?\Volume{1234}\sub`) != `C:\mnt\x\sub` {
		t.Errorf("show: %q", got.show(`\\?\Volume{1234}\sub\d\a.txt`))
	}
	if got.toWalk(`C:\mnt\x\sub\d\a.txt`) != `\\?\Volume{1234}\sub\d\a.txt` {
		t.Errorf("toWalk: %q", got.toWalk(`C:\mnt\x\sub\d\a.txt`))
	}
	// An ordinary target has no second form.
	realLinks = func() pathFS { f := newFakeLinks(); f.dir(`C:\a`); return f }()
	if got, err := ResolveTarget(`C:\a`); err != nil || got.Walk != "" || got.Path != `C:\a` || got.walk() != `C:\a` {
		t.Errorf("ordinary: %+v %v", got, err)
	}
}
