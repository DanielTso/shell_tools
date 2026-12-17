//go:build e2e

package e2e

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

// screen is a small terminal emulator: it takes what a program writes to a
// pseudo console and keeps the grid of characters a person would see. It
// knows what Windows' ConPTY and Bubble Tea write (cursor moves, erases, the
// alternate screen, modes) and ignores colors and everything else.
//
// It also answers the questions a terminal is asked at start, so that nothing
// waits for a reply that never comes.
type screen struct {
	cols, rows int
	main, alt  [][]rune
	useAlt     bool
	altEver    bool // the alternate screen was entered at some point

	x, y        int
	wrapPending bool
	savedX      int
	savedY      int
	top, bottom int // scroll region, 0-based and inclusive

	cursorHidden bool
	modes        map[int]bool // private modes that are on

	// reply receives what the screen answers to the program, such as the
	// cursor position.
	reply func([]byte)

	// What was asked, for the log of a failure.
	Queries []string

	pending []byte // the start of a sequence or character cut by a read
	state   int
	params  []byte // CSI parameters, including a leading ? > < =
	inter   []byte // CSI intermediates
	str     []byte // OSC and similar string payload
	strEsc  bool   // an ESC was seen inside a string, so ST may follow
}

const (
	stGround = iota
	stEsc
	stEscInter
	stCSI
	stOSC
	stString // DCS, APC, PM and SOS: ignored up to ST
)

func newScreen(cols, rows int, reply func([]byte)) *screen {
	s := &screen{cols: cols, rows: rows, reply: reply, modes: map[int]bool{}}
	s.main, s.alt = newGrid(cols, rows), newGrid(cols, rows)
	s.top, s.bottom = 0, rows-1
	return s
}

func newGrid(cols, rows int) [][]rune {
	g := make([][]rune, rows)
	for i := range g {
		g[i] = make([]rune, cols)
	}
	return g
}

func (s *screen) grid() [][]rune {
	if s.useAlt {
		return s.alt
	}
	return s.main
}

// resize makes the screen a new size. The text is cleared: ConPTY and the
// program draw it again after a resize.
func (s *screen) resize(cols, rows int) {
	s.cols, s.rows = cols, rows
	s.main, s.alt = newGrid(cols, rows), newGrid(cols, rows)
	s.x, s.y = min(s.x, cols-1), min(s.y, rows-1)
	s.top, s.bottom = 0, rows-1
	s.wrapPending = false
}

// Text is the visible grid, one line per row with trailing spaces removed.
func (s *screen) Text() string {
	g := s.grid()
	lines := make([]string, len(g))
	for i, row := range g {
		var b strings.Builder
		for _, r := range row {
			if r == 0 {
				r = ' '
			}
			b.WriteRune(r)
		}
		lines[i] = strings.TrimRight(b.String(), " ")
	}
	return strings.Join(lines, "\n")
}

// Dump is Text with a frame, for failure messages.
func (s *screen) Dump() string {
	var b strings.Builder
	fmt.Fprintf(&b, "+%s+ %dx%d, alternate screen %v, cursor hidden %v\n", strings.Repeat("-", s.cols), s.cols, s.rows, s.useAlt, s.cursorHidden)
	for _, l := range strings.Split(s.Text(), "\n") {
		fmt.Fprintf(&b, "|%-*s|\n", s.cols, l)
	}
	fmt.Fprintf(&b, "+%s+", strings.Repeat("-", s.cols))
	return b.String()
}

// Feed processes bytes written by the program.
func (s *screen) Feed(data []byte) {
	buf := append(s.pending, data...)
	s.pending = nil
	for len(buf) > 0 {
		if buf[0] >= 0x80 && !utf8.FullRune(buf) {
			s.pending = append([]byte(nil), buf...)
			return
		}
		r, n := utf8.DecodeRune(buf)
		buf = buf[n:]
		s.rune(r)
	}
}

func (s *screen) rune(r rune) {
	switch s.state {
	case stGround:
		s.ground(r)
	case stEsc:
		s.esc(r)
	case stEscInter:
		if r >= 0x30 && r <= 0x7e { // the final byte
			s.state = stGround
		}
	case stCSI:
		s.csi(r)
	case stOSC, stString:
		s.stringByte(r)
	}
}

func (s *screen) ground(r rune) {
	switch {
	case r == 0x1b:
		s.state = stEsc
	case r == '\r':
		s.x, s.wrapPending = 0, false
	case r == '\n', r == 0x0b, r == 0x0c:
		s.lineFeed()
	case r == '\b':
		if s.x > 0 {
			s.x--
		}
		s.wrapPending = false
	case r == '\t':
		s.x = min((s.x/8+1)*8, s.cols-1)
	case r < 0x20 || r == 0x7f:
		// bell and the rest: nothing to show
	default:
		s.put(r)
	}
}

func (s *screen) put(r rune) {
	if s.wrapPending {
		s.x = 0
		s.lineFeed()
		s.wrapPending = false
	}
	g := s.grid()
	g[s.y][s.x] = r
	if s.x == s.cols-1 {
		s.wrapPending = true
	} else {
		s.x++
	}
}

func (s *screen) lineFeed() {
	if s.y == s.bottom {
		s.scrollUp(1)
	} else if s.y < s.rows-1 {
		s.y++
	}
}

func (s *screen) scrollUp(n int) {
	g := s.grid()
	for ; n > 0; n-- {
		copy(g[s.top:s.bottom], g[s.top+1:s.bottom+1])
		g[s.bottom] = make([]rune, s.cols)
	}
}

func (s *screen) scrollDown(n int) {
	g := s.grid()
	for ; n > 0; n-- {
		copy(g[s.top+1:s.bottom+1], g[s.top:s.bottom])
		g[s.top] = make([]rune, s.cols)
	}
}

func (s *screen) esc(r rune) {
	s.state = stGround
	switch r {
	case '[':
		s.state, s.params, s.inter = stCSI, nil, nil
	case ']':
		s.state, s.str, s.strEsc = stOSC, nil, false
	case 'P', 'X', '^', '_':
		s.state, s.str, s.strEsc = stString, nil, false
	case '7':
		s.savedX, s.savedY = s.x, s.y
	case '8':
		s.x, s.y = s.savedX, s.savedY
	case 'M':
		if s.y == s.top {
			s.scrollDown(1)
		} else if s.y > 0 {
			s.y--
		}
	case 'D':
		s.lineFeed()
	case 'E':
		s.x = 0
		s.lineFeed()
	case 'c':
		s.reset()
	case '(', ')', '*', '+', '#', '%', ' ':
		s.state = stEscInter
	}
}

func (s *screen) reset() {
	s.main, s.alt = newGrid(s.cols, s.rows), newGrid(s.cols, s.rows)
	s.x, s.y, s.useAlt, s.cursorHidden = 0, 0, false, false
	s.top, s.bottom = 0, s.rows-1
	s.modes = map[int]bool{}
}

func (s *screen) stringByte(r rune) {
	switch {
	case r == 0x07 && s.state == stOSC: // BEL ends an OSC
		s.endString()
	case r == 0x1b:
		s.strEsc = true
	case r == '\\' && s.strEsc: // ESC \ is ST
		s.endString()
	default:
		s.strEsc = false
		if len(s.str) < 4096 {
			s.str = append(s.str, string(r)...)
		}
	}
}

func (s *screen) endString() {
	if s.state == stOSC && len(s.str) > 0 {
		s.Queries = append(s.Queries, "OSC "+string(s.str))
	}
	s.state, s.str, s.strEsc = stGround, nil, false
}

func (s *screen) csi(r rune) {
	switch {
	case r >= 0x30 && r <= 0x3f:
		s.params = append(s.params, byte(r))
	case r >= 0x20 && r <= 0x2f:
		s.inter = append(s.inter, byte(r))
	case r >= 0x40 && r <= 0x7e:
		s.state = stGround
		s.dispatch(byte(r))
	case r == 0x1b:
		s.state = stEsc
	default:
		s.state = stGround // malformed: drop it
	}
}

// args returns the numeric parameters, with def for a missing or zero one.
func (s *screen) args(def int) []int {
	p := strings.TrimLeft(string(s.params), "?><=")
	if p == "" {
		return []int{def}
	}
	parts := strings.FieldsFunc(p, func(r rune) bool { return r == ';' || r == ':' })
	if strings.HasPrefix(p, ";") {
		parts = append([]string{""}, parts...)
	}
	out := make([]int, len(parts))
	for i, a := range parts {
		n, err := strconv.Atoi(a)
		if err != nil || n == 0 {
			n = def
		}
		out[i] = n
	}
	return out
}

func (s *screen) dispatch(final byte) {
	marker := byte(0)
	if len(s.params) > 0 && strings.IndexByte("?><=", s.params[0]) >= 0 {
		marker = s.params[0]
	}
	inter := string(s.inter)
	a := s.args(1)
	n := a[0]
	g := s.grid()
	s.wrapPending = false
	switch {
	case marker == '?' && (final == 'h' || final == 'l'):
		for _, m := range s.args(0) {
			s.setMode(m, final == 'h')
		}
	case marker != 0:
		if final == 'c' || final == 'q' || final == 'u' || final == 'p' {
			s.ask(final, marker)
		}
	case inter == "$" && final == 'p':
		s.Queries = append(s.Queries, "mode query "+string(s.params))
	case inter != "":
		// cursor style, soft reset and the like
	default:
		switch final {
		case 'A':
			s.y = max(s.y-n, s.top)
		case 'B', 'e':
			s.y = min(s.y+n, s.bottom)
		case 'C', 'a':
			s.x = min(s.x+n, s.cols-1)
		case 'D':
			s.x = max(s.x-n, 0)
		case 'E':
			s.x, s.y = 0, min(s.y+n, s.bottom)
		case 'F':
			s.x, s.y = 0, max(s.y-n, s.top)
		case 'G', '`':
			s.x = clamp(n-1, 0, s.cols-1)
		case 'd':
			s.y = clamp(n-1, 0, s.rows-1)
		case 'H', 'f':
			row, col := 1, 1
			if len(a) > 0 {
				row = a[0]
			}
			if len(a) > 1 {
				col = a[1]
			}
			s.y, s.x = clamp(row-1, 0, s.rows-1), clamp(col-1, 0, s.cols-1)
		case 'J':
			s.eraseDisplay(s.args(0)[0])
		case 'K':
			s.eraseLine(s.args(0)[0])
		case 'X':
			for i := s.x; i < min(s.x+n, s.cols); i++ {
				g[s.y][i] = 0
			}
		case '@':
			row := g[s.y]
			n = min(n, s.cols-s.x)
			copy(row[s.x+n:], row[s.x:s.cols-n])
			for i := s.x; i < s.x+n; i++ {
				row[i] = 0
			}
		case 'P':
			row := g[s.y]
			n = min(n, s.cols-s.x)
			copy(row[s.x:], row[s.x+n:])
			for i := s.cols - n; i < s.cols; i++ {
				row[i] = 0
			}
		case 'L':
			if s.y >= s.top && s.y <= s.bottom {
				top := s.top
				s.top = s.y
				s.scrollDown(n)
				s.top = top
			}
		case 'M':
			if s.y >= s.top && s.y <= s.bottom {
				top := s.top
				s.top = s.y
				s.scrollUp(n)
				s.top = top
			}
		case 'S':
			s.scrollUp(n)
		case 'T':
			s.scrollDown(n)
		case 'r':
			top, bottom := 1, s.rows
			if len(a) > 0 {
				top = a[0]
			}
			if len(a) > 1 {
				bottom = a[1]
			}
			if top < bottom && bottom <= s.rows {
				s.top, s.bottom = top-1, bottom-1
			} else {
				s.top, s.bottom = 0, s.rows-1
			}
			s.x, s.y = 0, 0
		case 's':
			s.savedX, s.savedY = s.x, s.y
		case 'u':
			s.x, s.y = s.savedX, s.savedY
		case 'n':
			switch s.args(0)[0] {
			case 6:
				s.send(fmt.Sprintf("\x1b[%d;%dR", s.y+1, s.x+1))
			case 5:
				s.send("\x1b[0n")
			}
		case 'c':
			s.Queries = append(s.Queries, "DA1")
			s.send("\x1b[?62;c")
		case 't':
			s.Queries = append(s.Queries, "window op "+string(s.params))
		}
	}
}

// ask notes a question whose answer is left out on purpose: the programs must
// not wait for it.
func (s *screen) ask(final, marker byte) {
	s.Queries = append(s.Queries, fmt.Sprintf("CSI %c%s%c", marker, s.params[1:], final))
}

func (s *screen) send(text string) {
	if s.reply != nil {
		s.reply([]byte(text))
	}
}

func (s *screen) setMode(m int, on bool) {
	if on {
		s.modes[m] = true
	} else {
		delete(s.modes, m)
	}
	switch m {
	case 25:
		s.cursorHidden = !on
	case 1049, 1047, 47:
		if on {
			s.altEver = true
			if !s.useAlt {
				s.savedX, s.savedY = s.x, s.y
				s.useAlt = true
				s.alt = newGrid(s.cols, s.rows)
			}
		} else if s.useAlt {
			s.useAlt = false
			if m == 1049 {
				s.x, s.y = s.savedX, s.savedY
			}
		}
	}
}

func (s *screen) eraseDisplay(mode int) {
	g := s.grid()
	switch mode {
	case 0:
		s.eraseLine(0)
		for y := s.y + 1; y < s.rows; y++ {
			g[y] = make([]rune, s.cols)
		}
	case 1:
		s.eraseLine(1)
		for y := 0; y < s.y; y++ {
			g[y] = make([]rune, s.cols)
		}
	case 2, 3:
		for y := range g {
			g[y] = make([]rune, s.cols)
		}
	}
}

func (s *screen) eraseLine(mode int) {
	row := s.grid()[s.y]
	from, to := 0, s.cols
	switch mode {
	case 0:
		from = s.x
	case 1:
		to = s.x + 1
	}
	for i := from; i < min(to, s.cols); i++ {
		row[i] = 0
	}
}

func clamp(v, lo, hi int) int { return max(lo, min(v, hi)) }

// terminalLeftClean lists what a program left switched on that a shell would
// not expect: the alternate screen, a hidden cursor, mouse reporting, bracketed
// paste, focus reports and the like.
func (s *screen) leftOn() []string {
	var out []string
	if s.useAlt {
		out = append(out, "alternate screen")
	}
	if s.cursorHidden {
		out = append(out, "hidden cursor")
	}
	names := map[int]string{
		1000: "mouse reporting (1000)", 1002: "mouse reporting (1002)", 1003: "mouse reporting (1003)",
		1006: "SGR mouse (1006)", 2004: "bracketed paste", 1004: "focus reporting",
	}
	for m, name := range names {
		if s.modes[m] {
			out = append(out, name)
		}
	}
	return out
}
