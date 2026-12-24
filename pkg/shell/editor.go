package shell

import (
	"github.com/JackFurton/operating-system-in-go/pkg/kfmt"
	"github.com/JackFurton/operating-system-in-go/pkg/vfs"
)

const (
	nanoMaxLines   = 512
	nanoMaxLineLen = 256
	nanoScreenRows = 24
	nanoScreenCols = 80
	nanoViewRows   = 20 // Rows 2..21
)

type nanoLine struct {
	buf [nanoMaxLineLen]byte
	n   int
}

type nanoState struct {
	lines      [nanoMaxLines]nanoLine
	numLines   int
	curRow     int
	curCol     int
	topRow     int
	leftCol    int
	dirty      bool
	path       string
	statusMsg  string
	cutBuf     [nanoMaxLineLen]byte
	cutLen     int
	hasCut     bool
	searchBuf  [64]byte
	searchLen  int
	showHelp   bool
	truncated  bool
}

// Static .bss editor buffer: zero Go-heap churn during interactive TUI editing.
var nanoEd nanoState

type ansiBufWriter struct {
	buf [512]byte
	n   int
}

func (w *ansiBufWriter) flush() {
	if w.n == 0 {
		return
	}
	if kfmt.Sink != nil {
		for i := 0; i < w.n; i++ {
			kfmt.Sink(w.buf[i])
		}
	}
	w.n = 0
}

func (w *ansiBufWriter) writeByte(c byte) {
	if w.n >= len(w.buf) {
		w.flush()
	}
	w.buf[w.n] = c
	w.n++
}

func (w *ansiBufWriter) writeStr(s string) {
	for i := 0; i < len(s); i++ {
		w.writeByte(s[i])
	}
}

func (w *ansiBufWriter) writeBytes(b []byte) {
	for i := 0; i < len(b); i++ {
		w.writeByte(b[i])
	}
}

func (w *ansiBufWriter) writeInt(v int) {
	if v < 0 {
		w.writeByte('-')
		v = -v
	}
	if v == 0 {
		w.writeByte('0')
		return
	}
	var tmp [16]byte
	i := len(tmp)
	for v > 0 {
		i--
		tmp[i] = byte('0' + v%10)
		v /= 10
	}
	for ; i < len(tmp); i++ {
		w.writeByte(tmp[i])
	}
}

func (w *ansiBufWriter) moveTo(row1, col1 int) {
	w.writeStr("\x1b[")
	w.writeInt(row1)
	w.writeByte(';')
	w.writeInt(col1)
	w.writeByte('H')
}

func (e *nanoState) reset(path string) {
	e.numLines = 1
	e.lines[0].n = 0
	e.curRow = 0
	e.curCol = 0
	e.topRow = 0
	e.leftCol = 0
	e.dirty = false
	e.path = path
	e.statusMsg = ""
	e.showHelp = false
	e.truncated = false
}

func (e *nanoState) loadFile(path string) {
	e.reset(path)
	data, err := vfs.ReadFile(path)
	if err != nil {
		e.statusMsg = "[ New File ]"
		return
	}
	e.numLines = 0
	start := 0
	for i := 0; i <= len(data); i++ {
		if i == len(data) || data[i] == '\n' {
			if i == len(data) && start == i {
				break
			}
			if e.numLines >= nanoMaxLines {
				e.truncated = true
				break
			}
			end := i
			if end > start && data[end-1] == '\r' {
				end--
			}
			seg := data[start:end]
			if len(seg) > nanoMaxLineLen {
				seg = seg[:nanoMaxLineLen]
				e.truncated = true
			}
			ln := &e.lines[e.numLines]
			ln.n = copy(ln.buf[:], seg)
			e.numLines++
			start = i + 1
		}
	}
	if e.numLines == 0 {
		e.numLines = 1
		e.lines[0].n = 0
	}
	if e.truncated {
		e.statusMsg = "[ Loaded (truncated to editor bounds) ]"
	} else {
		e.statusMsg = "[ Read " + intToStr(e.numLines) + " lines ]"
	}
}

func (e *nanoState) saveFile() bool {
	f, err := vfs.Open(e.path, vfs.O_WRONLY|vfs.O_CREATE|vfs.O_TRUNC)
	if err != nil {
		e.statusMsg = "[ Error saving: " + err.Error() + " ]"
		return false
	}
	var outBuf [512]byte
	outN := 0
	total := 0
	flushOut := func() error {
		off := 0
		for off < outN {
			n, werr := f.Write(outBuf[off:outN])
			off += n
			if werr != nil {
				return werr
			}
		}
		outN = 0
		return nil
	}
	emitOut := func(b []byte) error {
		for i := 0; i < len(b); i++ {
			outBuf[outN] = b[i]
			outN++
			total++
			if outN == len(outBuf) {
				if err := flushOut(); err != nil {
					return err
				}
			}
		}
		return nil
	}

	var werr error
	for r := 0; r < e.numLines; r++ {
		ln := &e.lines[r]
		if ln.n > 0 {
			if werr = emitOut(ln.buf[:ln.n]); werr != nil {
				break
			}
		}
		if werr = emitOut([]byte{'\n'}); werr != nil {
			break
		}
	}
	if werr == nil {
		werr = flushOut()
	}
	cerr := f.Close()
	if werr != nil {
		e.statusMsg = "[ Save failed: " + werr.Error() + " ]"
		return false
	}
	if cerr != nil {
		e.statusMsg = "[ Save close failed: " + cerr.Error() + " ]"
		return false
	}
	e.dirty = false
	e.statusMsg = "[ Wrote " + intToStr(total) + " bytes (" + intToStr(e.numLines) + " lines) ]"
	return true
}

func (e *nanoState) clampCursor() {
	if e.curRow < 0 {
		e.curRow = 0
	}
	if e.curRow >= e.numLines {
		e.curRow = e.numLines - 1
	}
	lineLen := e.lines[e.curRow].n
	if e.curCol < 0 {
		e.curCol = 0
	}
	if e.curCol > lineLen {
		e.curCol = lineLen
	}
	if e.curRow < e.topRow {
		e.topRow = e.curRow
	}
	if e.curRow >= e.topRow+nanoViewRows {
		e.topRow = e.curRow - nanoViewRows + 1
	}
	if e.curCol < e.leftCol {
		e.leftCol = e.curCol
	}
	if e.curCol >= e.leftCol+nanoScreenCols {
		e.leftCol = e.curCol - nanoScreenCols + 1
	}
}

func (e *nanoState) insertChar(c byte) {
	ln := &e.lines[e.curRow]
	if ln.n >= nanoMaxLineLen {
		e.statusMsg = "[ Line length limit reached ]"
		return
	}
	for i := ln.n; i > e.curCol; i-- {
		ln.buf[i] = ln.buf[i-1]
	}
	ln.buf[e.curCol] = c
	ln.n++
	e.curCol++
	e.dirty = true
	e.statusMsg = ""
}

func (e *nanoState) insertNewline() {
	if e.numLines >= nanoMaxLines {
		e.statusMsg = "[ Max line count reached ]"
		return
	}
	// Shift subsequent lines down by 1.
	for r := e.numLines; r > e.curRow+1; r-- {
		e.lines[r] = e.lines[r-1]
	}
	e.numLines++

	cur := &e.lines[e.curRow]
	nxt := &e.lines[e.curRow+1]
	tailLen := cur.n - e.curCol
	if tailLen > 0 {
		copy(nxt.buf[:tailLen], cur.buf[e.curCol:cur.n])
	}
	nxt.n = tailLen
	cur.n = e.curCol

	e.curRow++
	e.curCol = 0
	e.dirty = true
	e.statusMsg = ""
}

func (e *nanoState) backspace() {
	if e.curCol > 0 {
		ln := &e.lines[e.curRow]
		for i := e.curCol - 1; i < ln.n-1; i++ {
			ln.buf[i] = ln.buf[i+1]
		}
		ln.n--
		e.curCol--
		e.dirty = true
		e.statusMsg = ""
		return
	}
	if e.curRow == 0 {
		return
	}
	prev := &e.lines[e.curRow-1]
	cur := &e.lines[e.curRow]
	if prev.n+cur.n > nanoMaxLineLen {
		e.statusMsg = "[ Cannot join: combined line exceeds max length ]"
		return
	}
	joinCol := prev.n
	if cur.n > 0 {
		copy(prev.buf[prev.n:prev.n+cur.n], cur.buf[:cur.n])
		prev.n += cur.n
	}
	for r := e.curRow; r < e.numLines-1; r++ {
		e.lines[r] = e.lines[r+1]
	}
	e.numLines--
	e.lines[e.numLines].n = 0
	e.curRow--
	e.curCol = joinCol
	e.dirty = true
	e.statusMsg = ""
}

func (e *nanoState) deleteChar() {
	ln := &e.lines[e.curRow]
	if e.curCol < ln.n {
		for i := e.curCol; i < ln.n-1; i++ {
			ln.buf[i] = ln.buf[i+1]
		}
		ln.n--
		e.dirty = true
		e.statusMsg = ""
		return
	}
	if e.curRow+1 >= e.numLines {
		return
	}
	nxt := &e.lines[e.curRow+1]
	if ln.n+nxt.n > nanoMaxLineLen {
		e.statusMsg = "[ Cannot join: combined line exceeds max length ]"
		return
	}
	if nxt.n > 0 {
		copy(ln.buf[ln.n:ln.n+nxt.n], nxt.buf[:nxt.n])
		ln.n += nxt.n
	}
	for r := e.curRow + 1; r < e.numLines-1; r++ {
		e.lines[r] = e.lines[r+1]
	}
	e.numLines--
	e.lines[e.numLines].n = 0
	e.dirty = true
	e.statusMsg = ""
}

func (e *nanoState) cutLine() {
	cur := &e.lines[e.curRow]
	e.cutLen = copy(e.cutBuf[:], cur.buf[:cur.n])
	e.hasCut = true
	if e.numLines == 1 {
		cur.n = 0
		e.curCol = 0
	} else {
		for r := e.curRow; r < e.numLines-1; r++ {
			e.lines[r] = e.lines[r+1]
		}
		e.numLines--
		e.lines[e.numLines].n = 0
		if e.curRow >= e.numLines {
			e.curRow = e.numLines - 1
		}
	}
	e.dirty = true
	e.statusMsg = "[ Cut 1 line ]"
}

func (e *nanoState) pasteLine() {
	if !e.hasCut {
		e.statusMsg = "[ Cut buffer is empty ]"
		return
	}
	if e.numLines >= nanoMaxLines {
		e.statusMsg = "[ Max line count reached ]"
		return
	}
	for r := e.numLines; r > e.curRow; r-- {
		e.lines[r] = e.lines[r-1]
	}
	e.numLines++
	dst := &e.lines[e.curRow]
	dst.n = copy(dst.buf[:], e.cutBuf[:e.cutLen])
	if e.curRow+1 < e.numLines {
		e.curRow++
	}
	e.curCol = 0
	e.dirty = true
	e.statusMsg = "[ Pasted 1 line ]"
}

func (e *nanoState) findNext(query []byte) bool {
	if len(query) == 0 {
		return false
	}
	for offset := 0; offset <= e.numLines; offset++ {
		r := (e.curRow + offset) % e.numLines
		ln := &e.lines[r]
		startCol := 0
		if offset == 0 {
			startCol = e.curCol + 1
		}
		if startCol > ln.n {
			continue
		}
		for c := startCol; c+len(query) <= ln.n; c++ {
			match := true
			for k := 0; k < len(query); k++ {
				if ln.buf[c+k] != query[k] {
					match = false
					break
				}
			}
			if match {
				e.curRow = r
				e.curCol = c
				return true
			}
		}
	}
	return false
}

func (e *nanoState) render(w *ansiBufWriter, promptText string) {
	e.clampCursor()

	w.writeStr("\x1b[?25l") // Hide cursor while redrawing

	// --- Row 1: Titlebar (reverse video) ---
	w.moveTo(1, 1)
	w.writeStr("\x1b[0;7m")
	left := " GoOS nano  " + e.path
	if e.dirty {
		left += " *"
	}
	right := "Ln " + intToStr(e.curRow+1) + "/" + intToStr(e.numLines) + ", Col " + intToStr(e.curCol+1) + " "
	maxLeft := nanoScreenCols - len(right) - 1
	if maxLeft < 8 {
		maxLeft = 8
	}
	if len(left) > maxLeft {
		left = left[:maxLeft]
	}
	w.writeStr(left)
	pad := nanoScreenCols - len(left) - len(right)
	for i := 0; i < pad; i++ {
		w.writeByte(' ')
	}
	w.writeStr(right)
	w.writeStr("\x1b[27;0m")

	// --- Rows 2..21: Viewport or Help Overlay ---
	if e.showHelp {
		helpLines := [14]string{
			"  GoOS nano - Full-Screen ANSI Text Editor Help",
			"  -------------------------------------------------------------",
			"  Ctrl-S / Ctrl-O    Save file to GoFS",
			"  Ctrl-X             Exit editor (prompts if buffer modified)",
			"  Ctrl-K             Cut current line into clipboard",
			"  Ctrl-U             Paste clipboard line at cursor",
			"  Ctrl-F / Ctrl-W    Find text (Enter repeats last search)",
			"  Ctrl-C             Show current cursor position",
			"  Ctrl-L             Force full screen redraw",
			"  Ctrl-G             Toggle this help screen",
			"  Arrows / PgUp/Dn   Move cursor and scroll viewport",
			"  Home/End (^A/^E)   Jump to start or end of line",
			"  Enter / Bksp / Del Split lines, join lines, and edit mid-line",
			"  Press any key to return to editing...",
		}
		for vr := 0; vr < nanoViewRows; vr++ {
			w.moveTo(2+vr, 1)
			if vr == 0 {
				w.writeStr("\x1b[1;36m")
				w.writeStr(helpLines[vr])
				w.writeStr("\x1b[0m")
			} else if vr < len(helpLines) {
				w.writeStr(helpLines[vr])
			}
			w.writeStr("\x1b[K")
		}
	} else {
		for vr := 0; vr < nanoViewRows; vr++ {
			w.moveTo(2+vr, 1)
			docRow := e.topRow + vr
			if docRow < e.numLines {
				ln := &e.lines[docRow]
				if e.leftCol < ln.n {
					end := e.leftCol + nanoScreenCols
					if end > ln.n {
						end = ln.n
					}
					for c := e.leftCol; c < end; c++ {
						b := ln.buf[c]
						if b >= 0x20 && b < 0x7F {
							w.writeByte(b)
						} else if b == '\t' {
							w.writeByte(' ')
						} else {
							w.writeByte('.')
						}
					}
				}
			} else {
				w.writeStr("\x1b[2m~\x1b[0m")
			}
			w.writeStr("\x1b[K")
		}
	}

	// --- Row 22: Status / Prompt Bar ---
	w.moveTo(22, 1)
	if promptText != "" {
		w.writeStr("\x1b[7m")
		if len(promptText) > nanoScreenCols {
			promptText = promptText[:nanoScreenCols]
		}
		w.writeStr(promptText)
		for i := len(promptText); i < nanoScreenCols; i++ {
			w.writeByte(' ')
		}
		w.writeStr("\x1b[27;0m")
	} else if e.statusMsg != "" {
		w.writeStr("\x1b[33m")
		msg := e.statusMsg
		if len(msg) > nanoScreenCols {
			msg = msg[:nanoScreenCols]
		}
		w.writeStr(msg)
		w.writeStr("\x1b[0m\x1b[K")
	} else {
		w.writeStr("\x1b[K")
	}

	// --- Rows 23..24: Shortcut Help Footer ---
	w.moveTo(23, 1)
	w.writeStr("\x1b[7m^S\x1b[27m Save  \x1b[7m^X\x1b[27m Exit  \x1b[7m^K\x1b[27m Cut Line  \x1b[7m^U\x1b[27m Paste  \x1b[7m^F\x1b[27m Find  \x1b[7m^G\x1b[27m Help\x1b[K")
	w.moveTo(24, 1)
	w.writeStr("\x1b[2mArrows/Home/End/PgUp/PgDn Move  |  Enter Split  |  Bksp/Del Edit  |  ^L Redraw\x1b[0m\x1b[K")

	// Position cursor at active document cell (or prompt end) and reveal it.
	if promptText != "" {
		col := len(promptText) + 1
		if col > nanoScreenCols {
			col = nanoScreenCols
		}
		w.moveTo(22, col)
	} else if !e.showHelp {
		w.moveTo(2+(e.curRow-e.topRow), 1+(e.curCol-e.leftCol))
	} else {
		w.moveTo(22, 1)
	}
	w.writeStr("\x1b[?25h")
	w.flush()
}

// nanoKey constants for decoded escape sequences.
const (
	nkNone = iota + 256
	nkUp
	nkDown
	nkLeft
	nkRight
	nkHome
	nkEnd
	nkPgUp
	nkPgDn
	nkDel
	nkEsc
)

func (s *Shell) readNanoKey() int {
	c := s.readKey()
	if c != 0x1B {
		return int(c)
	}
	next1, ok := s.tryReadKeyTimeout(25)
	if !ok {
		return nkEsc
	}
	if next1 == 'O' { // SS3 sequences
		next2, ok := s.tryReadKeyTimeout(25)
		if !ok {
			return nkEsc
		}
		switch next2 {
		case 'A':
			return nkUp
		case 'B':
			return nkDown
		case 'C':
			return nkRight
		case 'D':
			return nkLeft
		case 'H':
			return nkHome
		case 'F':
			return nkEnd
		}
		return nkNone
	}
	if next1 != '[' {
		return nkNone
	}

	// Read CSI parameter bytes until final byte 0x40..0x7E.
	var seq [16]byte
	seqLen := 0
	var final byte
	for {
		b, ok := s.tryReadKeyTimeout(25)
		if !ok {
			return nkEsc
		}
		if b >= 0x40 && b <= 0x7E {
			final = b
			break
		}
		if seqLen < len(seq) {
			seq[seqLen] = b
			seqLen++
		}
	}

	switch final {
	case 'A':
		return nkUp
	case 'B':
		return nkDown
	case 'C':
		return nkRight
	case 'D':
		return nkLeft
	case 'H':
		return nkHome
	case 'F':
		return nkEnd
	case '~':
		if seqLen >= 1 {
			code := 0
			valid := false
			for i := 0; i < seqLen; i++ {
				if seq[i] == ';' {
					break
				}
				if seq[i] < '0' || seq[i] > '9' {
					valid = false
					break
				}
				code = code*10 + int(seq[i]-'0')
				valid = true
			}
			if valid {
				switch code {
				case 1, 7:
					return nkHome
				case 3:
					return nkDel
				case 4, 8:
					return nkEnd
				case 5:
					return nkPgUp
				case 6:
					return nkPgDn
				}
			}
		}
	}
	return nkNone
}

func (s *Shell) nanoPromptFind(e *nanoState, w *ansiBufWriter) {
	var qBuf [64]byte
	qLen := 0
	for {
		prompt := "Find"
		if e.searchLen > 0 {
			prompt += " [" + string(e.searchBuf[:e.searchLen]) + "]"
		}
		prompt += ": " + string(qBuf[:qLen])
		e.render(w, prompt)

		k := s.readNanoKey()
		switch k {
		case '\r', '\n':
			if qLen > 0 {
				e.searchLen = copy(e.searchBuf[:], qBuf[:qLen])
			}
			if e.searchLen == 0 {
				e.statusMsg = "[ Search cancelled ]"
				return
			}
			if e.findNext(e.searchBuf[:e.searchLen]) {
				e.statusMsg = "[ Found \"" + string(e.searchBuf[:e.searchLen]) + "\" at Ln " +
					intToStr(e.curRow+1) + ", Col " + intToStr(e.curCol+1) + " ]"
			} else {
				e.statusMsg = "[ Not found: \"" + string(e.searchBuf[:e.searchLen]) + "\" ]"
			}
			return
		case nkEsc, 0x03, 0x18: // Esc, Ctrl-C, Ctrl-X cancel
			e.statusMsg = "[ Search cancelled ]"
			return
		case 0x08, 0x7F:
			if qLen > 0 {
				qLen--
			}
		default:
			if k >= 0x20 && k < 0x7F && qLen < len(qBuf) {
				qBuf[qLen] = byte(k)
				qLen++
			}
		}
	}
}

// cmdNano launches GoOS's full-screen ANSI TUI text editor (nano-style).
func (s *Shell) cmdNano(args []string, io *cmdIO) int {
	if len(args) == 0 {
		io.errPrintln("usage: nano <file>")
		return 1
	}
	if !io.isTTY() {
		io.errPrintln("nano: interactive terminal required")
		return 1
	}

	path := s.resolvePath(args[0])
	e := &nanoEd
	e.loadFile(path)

	var w ansiBufWriter
	// Enter alt-screen and clear.
	w.writeStr("\x1b[?1049h\x1b[2J\x1b[H")
	w.flush()

	defer func() {
		// Restore normal screen, attributes, and visible cursor on exit.
		w.writeStr("\x1b[0m\x1b[?25h\x1b[?1049l")
		w.flush()
	}()

	for {
		e.render(&w, "")
		k := s.readNanoKey()

		if e.showHelp {
			e.showHelp = false
			continue
		}

		switch k {
		case nkNone, nkEsc:
			// Ignore unrecognized escape sequences / bare Esc.

		case 0x13, 0x0F: // Ctrl-S / Ctrl-O: Save
			e.saveFile()

		case 0x18: // Ctrl-X: Exit
			if !e.dirty {
				return 0
			}
			// Prompt for save/discard/cancel (supports Y, N, or double Ctrl-X).
			e.render(&w, "Save modified buffer? [Y] Save & Exit  [N/^X] Discard  [Esc] Cancel")
			ans := s.readNanoKey()
			switch ans {
			case 'y', 'Y', 0x13:
				if e.saveFile() {
					return 0
				}
			case 'n', 'N', 0x18:
				return 0
			default:
				e.statusMsg = "[ Exit cancelled ]"
			}

		case 0x0B: // Ctrl-K: Cut line
			e.cutLine()

		case 0x15: // Ctrl-U: Paste line
			e.pasteLine()

		case 0x06, 0x17: // Ctrl-F / Ctrl-W: Find
			s.nanoPromptFind(e, &w)

		case 0x07: // Ctrl-G: Help
			e.showHelp = true

		case 0x0C: // Ctrl-L: Force redraw
			w.writeStr("\x1b[2J\x1b[H")
			w.flush()

		case 0x03: // Ctrl-C: Show cursor position
			mod := ""
			if e.dirty {
				mod = " [modified]"
			}
			e.statusMsg = "[ Ln " + intToStr(e.curRow+1) + "/" + intToStr(e.numLines) +
				", Col " + intToStr(e.curCol+1) + mod + " ]"

		case nkUp:
			if e.curRow > 0 {
				e.curRow--
			}

		case nkDown:
			if e.curRow+1 < e.numLines {
				e.curRow++
			}

		case nkLeft:
			if e.curCol > 0 {
				e.curCol--
			} else if e.curRow > 0 {
				e.curRow--
				e.curCol = e.lines[e.curRow].n
			}

		case nkRight:
			if e.curCol < e.lines[e.curRow].n {
				e.curCol++
			} else if e.curRow+1 < e.numLines {
				e.curRow++
				e.curCol = 0
			}

		case nkHome, 0x01: // Home / Ctrl-A
			e.curCol = 0

		case nkEnd, 0x05: // End / Ctrl-E
			e.curCol = e.lines[e.curRow].n

		case nkPgUp:
			e.curRow -= nanoViewRows
			if e.curRow < 0 {
				e.curRow = 0
			}

		case nkPgDn:
			e.curRow += nanoViewRows
			if e.curRow >= e.numLines {
				e.curRow = e.numLines - 1
			}

		case '\r', '\n':
			e.insertNewline()

		case 0x08, 0x7F: // Backspace
			e.backspace()

		case nkDel, 0x04: // Delete / Ctrl-D
			e.deleteChar()

		case '\t':
			e.insertChar(' ')
			e.insertChar(' ')

		default:
			if k >= 0x20 && k < 0x7F {
				e.insertChar(byte(k))
			}
		}
	}
}

// cmdEdit launches GoOS's interactive line-oriented file editor on a GoFS file,
// or delegates to the full-screen ANSI TUI editor when invoked with -t / --tui.
// Keeping line-oriented mode as default preserves 100% compatibility with scripts/test_qemu.sh.
func (s *Shell) cmdEdit(args []string, io *cmdIO) int {
	if len(args) == 0 {
		io.errPrintln("usage: edit [--tui] <file>  (or use 'nano <file>' for full-screen TUI)")
		return 1
	}
	if args[0] == "--tui" || args[0] == "-t" {
		return s.cmdNano(args[1:], io)
	}
	path := s.resolvePath(args[0])

	var lines []string
	if data, err := vfs.ReadFile(path); err == nil {
		start := 0
		for i := 0; i <= len(data); i++ {
			if i == len(data) || data[i] == '\n' {
				if i == len(data) && start == i {
					break
				}
				ln := string(data[start:i])
				if len(ln) > 0 && ln[len(ln)-1] == '\r' {
					ln = ln[:len(ln)-1]
				}
				lines = append(lines, ln)
				start = i + 1
			}
		}
	}

	kfmt.Printf("%sGoOS Editor: %s (%d lines)%s\n", ansiCyan, path, len(lines), ansiReset)
	kfmt.Println("Commands: :p (print), :d <n> (delete), :i <n> <text> (insert), :r <n> <text> (replace), :c (clear), :w (save), :wq (save & quit), :q (quit)")
	kfmt.Println("Any other text appends a new line. (Tip: use 'nano <file>' for full-screen editing.)")

	printBuf := func() {
		if len(lines) == 0 {
			kfmt.Println("  (empty buffer)")
			return
		}
		for i, ln := range lines {
			kfmt.Printf("  %s%2d%s | %s\n", ansiDim, i+1, ansiReset, ln)
		}
	}

	saveBuf := func() bool {
		// Pre-size single buffer instead of O(N^2) string concatenation.
		total := 0
		for _, ln := range lines {
			total += len(ln) + 1
		}
		out := make([]byte, 0, total)
		for _, ln := range lines {
			out = append(out, ln...)
			out = append(out, '\n')
		}
		if err := vfs.WriteFile(path, out); err != nil {
			kfmt.Printf("%sedit: save failed: %s%s\n", ansiRed, err.Error(), ansiReset)
			return false
		}
		kfmt.Printf("%ssaved %d bytes (%d lines) to %s%s\n", ansiGreen, len(out), len(lines), path, ansiReset)
		return true
	}

	printBuf()

	for {
		kfmt.Printf("%sedit[%d]> %s", ansiYellow, len(lines)+1, ansiReset)
		line := s.readLine()
		switch {
		case line == ":p":
			printBuf()
		case line == ":c":
			lines = nil
			kfmt.Println("buffer cleared")
		case line == ":w":
			saveBuf()
		case line == ":wq":
			if saveBuf() {
				return 0
			}
		case line == ":q":
			return 0
		case len(line) >= 3 && line[:3] == ":d ":
			idx := parseSmallInt(trimWS(line[3:]))
			if idx < 1 || idx > len(lines) {
				kfmt.Println("edit: invalid line number")
			} else {
				lines = append(lines[:idx-1], lines[idx:]...)
				kfmt.Printf("deleted line %d\n", idx)
			}
		case len(line) >= 3 && line[:3] == ":i ":
			rest := trimWS(line[3:])
			sp := indexByte(rest, ' ')
			if sp <= 0 {
				kfmt.Println("usage: :i <line> <text>")
				continue
			}
			idx := parseSmallInt(rest[:sp])
			txt := rest[sp+1:]
			if idx < 1 || idx > len(lines)+1 {
				kfmt.Println("edit: invalid line number")
			} else {
				lines = append(lines, "")
				for j := len(lines) - 1; j > idx-1; j-- {
					lines[j] = lines[j-1]
				}
				lines[idx-1] = txt
				kfmt.Printf("inserted line %d\n", idx)
			}
		case len(line) >= 3 && line[:3] == ":r ":
			rest := trimWS(line[3:])
			sp := indexByte(rest, ' ')
			if sp <= 0 {
				kfmt.Println("usage: :r <line> <text>")
				continue
			}
			idx := parseSmallInt(rest[:sp])
			txt := rest[sp+1:]
			if idx < 1 || idx > len(lines) {
				kfmt.Println("edit: invalid line number")
			} else {
				lines[idx-1] = txt
				kfmt.Printf("replaced line %d\n", idx)
			}
		default:
			lines = append(lines, line)
		}
	}
}

func parseSmallInt(s string) int {
	if len(s) == 0 {
		return -1
	}
	val := 0
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return -1
		}
		val = val*10 + int(s[i]-'0')
	}
	return val
}
