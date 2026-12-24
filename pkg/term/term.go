// Package term provides a colored VT/ANSI scrollback terminal buffer and
// VirtIO-to-shell keystroke queue for GoOS's built-in GUI Terminal window.
package term

import "github.com/JackFurton/operating-system-in-go/pkg/psci"

const (
	Cols           = 86
	Rows           = 31
	ScrollbackRows = 256

	defaultFG uint32 = 0xCDD6F4
	reverseFG uint32 = 0x94E2D5
	keyBufLen        = 128
)

// Cell is a single character plus its RGB foreground color.
type Cell struct {
	Ch byte
	FG uint32
}

var (
	// Fixed ring buffer of terminal lines (zero Go-heap allocations).
	// Visible screen row r (0..Rows-1) lives at ring[(baseLine + r) % ScrollbackRows].
	ring       [ScrollbackRows][Cols]Cell
	baseLine   int
	histLines  int // number of scrolled-off history lines available above baseLine
	viewOffset int // 0 = live bottom; >0 = scrolled up viewOffset lines into history

	// Static alternate screen buffer for full-screen ANSI TUI apps (CSI ?1049h/l).
	altGrid            [Rows][Cols]Cell
	inAltScreen        bool
	cursorVisible      bool = true
	curReverse         bool
	savedRow           int
	savedCol           int
	savedFG            uint32 = defaultFG
	savedReverse       bool
	savedCursorVisible bool = true

	curRow int
	curCol int
	curFG  uint32 = defaultFG
	inEsc  bool
	inCSI  bool
	csiBuf [32]byte
	csiLen int

	keyBuf  [keyBufLen]byte
	keyHead int
	keyTail int
)

func init() {
	clearAllLocked()
}

func rowIdx(screenRow int) int {
	return (baseLine + screenRow) % ScrollbackRows
}

func screenRowPtr(screenRow int) *[Cols]Cell {
	if inAltScreen {
		return &altGrid[screenRow]
	}
	return &ring[rowIdx(screenRow)]
}

func effectiveFG() uint32 {
	if !curReverse {
		return curFG
	}
	if curFG == defaultFG || curFG == 0xCDD6F4 {
		return reverseFG
	}
	return curFG
}

func clearRowLocked(ringRow int) {
	for c := 0; c < Cols; c++ {
		ring[ringRow][c] = Cell{Ch: ' ', FG: defaultFG}
	}
}

func clearActiveRowLocked(screenRow int) {
	row := screenRowPtr(screenRow)
	for c := 0; c < Cols; c++ {
		row[c] = Cell{Ch: ' ', FG: defaultFG}
	}
}

func clearAltScreenLocked() {
	for r := 0; r < Rows; r++ {
		for c := 0; c < Cols; c++ {
			altGrid[r][c] = Cell{Ch: ' ', FG: defaultFG}
		}
	}
}

func clearAllLocked() {
	for r := 0; r < ScrollbackRows; r++ {
		clearRowLocked(r)
	}
	clearAltScreenLocked()
	baseLine = 0
	histLines = 0
	viewOffset = 0
	inAltScreen = false
	cursorVisible = true
	curReverse = false
	curFG = defaultFG
	curRow = 0
	curCol = 0
}

func clearScreenLocked() {
	for r := 0; r < Rows; r++ {
		clearActiveRowLocked(r)
	}
	curRow = 0
	curCol = 0
	if !inAltScreen {
		viewOffset = 0
	}
}

func enterAltScreenLocked(saveCursor bool) {
	if inAltScreen {
		clearAltScreenLocked()
		curRow = 0
		curCol = 0
		return
	}
	if saveCursor {
		savedRow = curRow
		savedCol = curCol
		savedFG = curFG
		savedReverse = curReverse
		savedCursorVisible = cursorVisible
	}
	inAltScreen = true
	clearAltScreenLocked()
	curRow = 0
	curCol = 0
	viewOffset = 0
}

func leaveAltScreenLocked(restoreCursor bool) {
	if !inAltScreen {
		return
	}
	inAltScreen = false
	if restoreCursor {
		curRow = savedRow
		curCol = savedCol
		curFG = savedFG
		curReverse = savedReverse
		cursorVisible = savedCursorVisible
		if curRow < 0 {
			curRow = 0
		} else if curRow >= Rows {
			curRow = Rows - 1
		}
		if curCol < 0 {
			curCol = 0
		} else if curCol >= Cols {
			curCol = Cols - 1
		}
	}
	viewOffset = 0
}

func scrollUpLocked() {
	if inAltScreen {
		for r := 0; r < Rows-1; r++ {
			altGrid[r] = altGrid[r+1]
		}
		clearActiveRowLocked(Rows - 1)
		curRow = Rows - 1
		return
	}
	baseLine = (baseLine + 1) % ScrollbackRows
	clearRowLocked(rowIdx(Rows - 1))
	maxHist := ScrollbackRows - Rows
	if histLines < maxHist {
		histLines++
	}
	if viewOffset > 0 && viewOffset < histLines {
		viewOffset++
	}
	curRow = Rows - 1
}

// parseCSIParams parses up to 8 semicolon-separated decimal CSI parameters
// without heap allocations. Empty/missing parameters yield -1.
func parseCSIParams() (params [8]int, count int, privateMode bool) {
	for i := range params {
		params[i] = -1
	}
	start := 0
	if csiLen > 0 && csiBuf[0] == '?' {
		privateMode = true
		start = 1
	}
	if start >= csiLen {
		return params, 0, privateMode
	}
	idx := 0
	val := 0
	hasDigit := false
	for i := start; i <= csiLen && idx < len(params); i++ {
		if i == csiLen || csiBuf[i] == ';' {
			if hasDigit {
				params[idx] = val
			} else {
				params[idx] = -1
			}
			idx++
			val = 0
			hasDigit = false
			continue
		}
		c := csiBuf[i]
		if c >= '0' && c <= '9' {
			val = val*10 + int(c-'0')
			hasDigit = true
		}
	}
	return params, idx, privateMode
}

func applySGRCodeLocked(code int) {
	switch code {
	case -1, 0:
		curFG = defaultFG
		curReverse = false
	case 39:
		curFG = defaultFG
	case 1:
		// Bold: brighten default text slightly; keep explicit ANSI colors intact.
		if curFG == defaultFG {
			curFG = 0xFFFFFF
		}
	case 2:
		curFG = 0xA6ADC8
	case 7:
		curReverse = true
	case 27:
		curReverse = false
	case 30:
		curFG = 0x45475A
	case 31:
		curFG = 0xF38BA8
	case 32:
		curFG = 0xA6E3A1
	case 33:
		curFG = 0xF9E2AF
	case 34:
		curFG = 0x89B4FA
	case 35:
		curFG = 0xCBA6F7
	case 36:
		curFG = 0x74C7EC
	case 37:
		curFG = 0xCDD6F4
	case 90:
		curFG = 0x6C7086
	case 91:
		curFG = 0xF38BA8
	case 92:
		curFG = 0xA6E3A1
	case 93:
		curFG = 0xF9E2AF
	case 94:
		curFG = 0x89B4FA
	case 95:
		curFG = 0xF5C2E7
	case 96:
		curFG = 0x94E2D5
	case 97:
		curFG = 0xFFFFFF
	}
}

func applyCSILocked(final byte) {
	params, count, privateMode := parseCSIParams()
	p0 := params[0]

	if privateMode {
		switch final {
		case 'h': // DECSET
			for i := 0; i < count; i++ {
				switch params[i] {
				case 25:
					cursorVisible = true
				case 47, 1047:
					enterAltScreenLocked(false)
				case 1049:
					enterAltScreenLocked(true)
				}
			}
		case 'l': // DECRST
			for i := 0; i < count; i++ {
				switch params[i] {
				case 25:
					cursorVisible = false
				case 47, 1047:
					leaveAltScreenLocked(false)
				case 1049:
					leaveAltScreenLocked(true)
				}
			}
		}
		return
	}

	switch final {
	case 'J': // Erase in Display
		switch p0 {
		case 2:
			clearScreenLocked()
		case 0, -1:
			// Erase from cursor to end of screen.
			row := screenRowPtr(curRow)
			for c := curCol; c < Cols; c++ {
				row[c] = Cell{Ch: ' ', FG: defaultFG}
			}
			for r := curRow + 1; r < Rows; r++ {
				clearActiveRowLocked(r)
			}
		case 1:
			// Erase from start of screen to cursor.
			for r := 0; r < curRow; r++ {
				clearActiveRowLocked(r)
			}
			row := screenRowPtr(curRow)
			for c := 0; c <= curCol && c < Cols; c++ {
				row[c] = Cell{Ch: ' ', FG: defaultFG}
			}
		}

	case 'K': // Erase in Line
		row := screenRowPtr(curRow)
		switch p0 {
		case 0, -1: // Cursor to end of line
			for c := curCol; c < Cols; c++ {
				row[c] = Cell{Ch: ' ', FG: defaultFG}
			}
		case 1: // Start of line to cursor
			for c := 0; c <= curCol && c < Cols; c++ {
				row[c] = Cell{Ch: ' ', FG: defaultFG}
			}
		case 2: // Entire line
			clearActiveRowLocked(curRow)
		}

	case 'H', 'f': // Cursor Position (1-based row;col)
		r := 1
		c := 1
		if params[0] > 0 {
			r = params[0]
		}
		if params[1] > 0 {
			c = params[1]
		}
		curRow = r - 1
		curCol = c - 1
		if curRow < 0 {
			curRow = 0
		} else if curRow >= Rows {
			curRow = Rows - 1
		}
		if curCol < 0 {
			curCol = 0
		} else if curCol >= Cols {
			curCol = Cols - 1
		}

	case 'A': // Cursor Up
		n := p0
		if n <= 0 {
			n = 1
		}
		curRow -= n
		if curRow < 0 {
			curRow = 0
		}

	case 'B': // Cursor Down
		n := p0
		if n <= 0 {
			n = 1
		}
		curRow += n
		if curRow >= Rows {
			curRow = Rows - 1
		}

	case 'C': // Cursor Forward (Right)
		n := p0
		if n <= 0 {
			n = 1
		}
		curCol += n
		if curCol >= Cols {
			curCol = Cols - 1
		}

	case 'D': // Cursor Back (Left)
		n := p0
		if n <= 0 {
			n = 1
		}
		curCol -= n
		if curCol < 0 {
			curCol = 0
		}

	case 'G': // Cursor Horizontal Absolute (1-based col)
		c := p0
		if c <= 0 {
			c = 1
		}
		curCol = c - 1
		if curCol >= Cols {
			curCol = Cols - 1
		}

	case 's': // Save Cursor Position
		savedRow = curRow
		savedCol = curCol

	case 'u': // Restore Cursor Position
		curRow = savedRow
		curCol = savedCol
		if curRow < 0 {
			curRow = 0
		} else if curRow >= Rows {
			curRow = Rows - 1
		}
		if curCol < 0 {
			curCol = 0
		} else if curCol >= Cols {
			curCol = Cols - 1
		}

	case 'm': // Select Graphic Rendition (supports compound e.g. \x1b[1;32m)
		if count == 0 {
			applySGRCodeLocked(0)
			return
		}
		for i := 0; i < count; i++ {
			applySGRCodeLocked(params[i])
		}
	}
}

// WriteChar appends a single console byte (with ANSI CSI support) into the terminal grid.
func WriteChar(c byte) {
	state := psci.SaveAndDisableIRQs()
	defer psci.RestoreIRQs(state)

	if inEsc {
		if !inCSI {
			if c == '[' {
				inCSI = true
				csiLen = 0
				return
			}
			if c == '7' {
				savedRow = curRow
				savedCol = curCol
				savedFG = curFG
				savedReverse = curReverse
			} else if c == '8' {
				curRow = savedRow
				curCol = savedCol
				curFG = savedFG
				curReverse = savedReverse
			}
			inEsc = false
			return
		}
		if c >= 0x40 && c <= 0x7E {
			applyCSILocked(c)
			inCSI = false
			inEsc = false
			return
		}
		if csiLen < len(csiBuf) {
			csiBuf[csiLen] = c
			csiLen++
		}
		return
	}

	switch c {
	case 0x1B:
		inEsc = true
		inCSI = false
	case '\r':
		curCol = 0
	case '\n':
		curCol = 0
		curRow++
		if curRow >= Rows {
			scrollUpLocked()
		}
	case '\b':
		if curCol > 0 {
			curCol--
		}
	case '\t':
		nextTab := (curCol + 8) &^ 7
		if nextTab > Cols {
			nextTab = Cols
		}
		fg := effectiveFG()
		row := screenRowPtr(curRow)
		for curCol < nextTab {
			row[curCol] = Cell{Ch: ' ', FG: fg}
			curCol++
		}
		if curCol >= Cols {
			curCol = 0
			curRow++
			if curRow >= Rows {
				scrollUpLocked()
			}
		}
	default:
		if c >= 0x20 && c < 0x7F {
			if curCol >= Cols {
				curCol = 0
				curRow++
				if curRow >= Rows {
					scrollUpLocked()
				}
			}
			screenRowPtr(curRow)[curCol] = Cell{Ch: c, FG: effectiveFG()}
			curCol++
		}
	}
}

// ScrollUp scrolls the viewport up by n lines into the scrollback history.
func ScrollUp(n int) {
	if n <= 0 {
		return
	}
	state := psci.SaveAndDisableIRQs()
	if !inAltScreen {
		viewOffset += n
		if viewOffset > histLines {
			viewOffset = histLines
		}
	}
	psci.RestoreIRQs(state)
}

// ScrollDown scrolls the viewport down by n lines toward the live prompt.
func ScrollDown(n int) {
	if n <= 0 {
		return
	}
	state := psci.SaveAndDisableIRQs()
	if !inAltScreen {
		viewOffset -= n
		if viewOffset < 0 {
			viewOffset = 0
		}
	}
	psci.RestoreIRQs(state)
}

// ResetScroll snaps the viewport back to the live bottom screen.
func ResetScroll() {
	state := psci.SaveAndDisableIRQs()
	viewOffset = 0
	psci.RestoreIRQs(state)
}

// ScrollOffset returns how many lines above the live prompt the viewport is scrolled.
func ScrollOffset() int {
	state := psci.SaveAndDisableIRQs()
	v := viewOffset
	psci.RestoreIRQs(state)
	return v
}

// ScrollbackCount returns the number of scrollback history lines currently retained.
func ScrollbackCount() int {
	state := psci.SaveAndDisableIRQs()
	h := histLines
	psci.RestoreIRQs(state)
	return h
}

// InAltScreen reports whether the terminal is currently displaying the alternate screen buffer.
func InAltScreen() bool {
	state := psci.SaveAndDisableIRQs()
	v := inAltScreen
	psci.RestoreIRQs(state)
	return v
}

// CursorVisible reports whether the terminal cursor is currently visible (CSI ?25h/l).
func CursorVisible() bool {
	state := psci.SaveAndDisableIRQs()
	v := cursorVisible
	psci.RestoreIRQs(state)
	return v
}

// Snapshot copies the current visible screen grid and cursor position for the GUI renderer.
// When scrolled up into history or when the cursor is hidden, cursor row/col are returned as -1,-1.
func Snapshot(dst *[Rows][Cols]Cell) (row, col int) {
	state := psci.SaveAndDisableIRQs()
	if inAltScreen {
		*dst = altGrid
		if cursorVisible {
			row, col = curRow, curCol
		} else {
			row, col = -1, -1
		}
		psci.RestoreIRQs(state)
		return row, col
	}
	start := (baseLine - viewOffset + ScrollbackRows) % ScrollbackRows
	for r := 0; r < Rows; r++ {
		dst[r] = ring[(start+r)%ScrollbackRows]
	}
	if viewOffset == 0 && cursorVisible {
		row, col = curRow, curCol
	} else {
		row, col = -1, -1
	}
	psci.RestoreIRQs(state)
	return row, col
}

// PushKey injects a byte from the GUI VirtIO keyboard into the shell's input queue.
func PushKey(b byte) {
	state := psci.SaveAndDisableIRQs()
	if !inAltScreen {
		viewOffset = 0
	}
	next := (keyHead + 1) % keyBufLen
	if next != keyTail {
		keyBuf[keyHead] = b
		keyHead = next
	}
	psci.RestoreIRQs(state)
}

// PopKey dequeues a byte injected by the GUI terminal if available.
func PopKey() (byte, bool) {
	state := psci.SaveAndDisableIRQs()
	if keyHead == keyTail {
		psci.RestoreIRQs(state)
		return 0, false
	}
	b := keyBuf[keyTail]
	keyTail = (keyTail + 1) % keyBufLen
	psci.RestoreIRQs(state)
	return b, true
}
