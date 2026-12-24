// Package term provides a colored VT/ANSI scrollback terminal buffer and
// VirtIO-to-shell keystroke queue for GoOS's built-in GUI Terminal window.
package term

import "github.com/JackFurton/operating-system-in-go/pkg/psci"

const (
	Cols           = 86
	Rows           = 31
	ScrollbackRows = 256

	defaultFG uint32 = 0xCDD6F4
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

	curRow int
	curCol int
	curFG  uint32 = defaultFG
	inEsc  bool
	inCSI  bool
	csiBuf [24]byte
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

func clearRowLocked(ringRow int) {
	for c := 0; c < Cols; c++ {
		ring[ringRow][c] = Cell{Ch: ' ', FG: defaultFG}
	}
}

func clearAllLocked() {
	for r := 0; r < ScrollbackRows; r++ {
		clearRowLocked(r)
	}
	baseLine = 0
	histLines = 0
	viewOffset = 0
	curRow = 0
	curCol = 0
}

func clearScreenLocked() {
	for r := 0; r < Rows; r++ {
		clearRowLocked(rowIdx(r))
	}
	curRow = 0
	curCol = 0
	viewOffset = 0
}

func scrollUpLocked() {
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

// parseCSIParams parses up to 4 semicolon-separated decimal CSI parameters
// without heap allocations. Empty/missing parameters yield -1.
func parseCSIParams() (params [4]int, count int) {
	for i := range params {
		params[i] = -1
	}
	if csiLen == 0 {
		return params, 0
	}
	idx := 0
	val := 0
	hasDigit := false
	for i := 0; i <= csiLen && idx < len(params); i++ {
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
	return params, idx
}

func applySGRCodeLocked(code int) {
	switch code {
	case -1, 0, 39:
		curFG = defaultFG
	case 1:
		// Bold: brighten default text slightly; keep explicit ANSI colors intact.
		if curFG == defaultFG {
			curFG = 0xFFFFFF
		}
	case 2:
		curFG = 0xA6ADC8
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
	params, count := parseCSIParams()
	p0 := params[0]

	switch final {
	case 'J': // Erase in Display
		switch p0 {
		case 2:
			clearScreenLocked()
		case 0, -1:
			// Erase from cursor to end of screen.
			rr := rowIdx(curRow)
			for c := curCol; c < Cols; c++ {
				ring[rr][c] = Cell{Ch: ' ', FG: defaultFG}
			}
			for r := curRow + 1; r < Rows; r++ {
				clearRowLocked(rowIdx(r))
			}
		case 1:
			// Erase from start of screen to cursor.
			for r := 0; r < curRow; r++ {
				clearRowLocked(rowIdx(r))
			}
			rr := rowIdx(curRow)
			for c := 0; c <= curCol && c < Cols; c++ {
				ring[rr][c] = Cell{Ch: ' ', FG: defaultFG}
			}
		}

	case 'K': // Erase in Line
		rr := rowIdx(curRow)
		switch p0 {
		case 0, -1: // Cursor to end of line
			for c := curCol; c < Cols; c++ {
				ring[rr][c] = Cell{Ch: ' ', FG: defaultFG}
			}
		case 1: // Start of line to cursor
			for c := 0; c <= curCol && c < Cols; c++ {
				ring[rr][c] = Cell{Ch: ' ', FG: defaultFG}
			}
		case 2: // Entire line
			clearRowLocked(rr)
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
			inEsc = false
		} else {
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
		rr := rowIdx(curRow)
		for curCol < nextTab {
			ring[rr][curCol] = Cell{Ch: ' ', FG: curFG}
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
			ring[rowIdx(curRow)][curCol] = Cell{Ch: c, FG: curFG}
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
	viewOffset += n
	if viewOffset > histLines {
		viewOffset = histLines
	}
	psci.RestoreIRQs(state)
}

// ScrollDown scrolls the viewport down by n lines toward the live prompt.
func ScrollDown(n int) {
	if n <= 0 {
		return
	}
	state := psci.SaveAndDisableIRQs()
	viewOffset -= n
	if viewOffset < 0 {
		viewOffset = 0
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

// Snapshot copies the current visible screen grid and cursor position for the GUI renderer.
// When scrolled up into history, cursor row/col are returned as -1,-1.
func Snapshot(dst *[Rows][Cols]Cell) (row, col int) {
	state := psci.SaveAndDisableIRQs()
	start := (baseLine - viewOffset + ScrollbackRows) % ScrollbackRows
	for r := 0; r < Rows; r++ {
		dst[r] = ring[(start+r)%ScrollbackRows]
	}
	if viewOffset == 0 {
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
	viewOffset = 0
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
