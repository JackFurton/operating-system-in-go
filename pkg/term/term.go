// Package term provides a colored VT/ANSI scrollback terminal buffer and
// VirtIO-to-shell keystroke queue for GoOS's built-in GUI Terminal window.
package term

import "github.com/JackFurton/operating-system-in-go/pkg/psci"

const (
	Cols = 86
	Rows = 31

	defaultFG uint32 = 0xCDD6F4
	keyBufLen        = 128
)

// Cell is a single character plus its RGB foreground color.
type Cell struct {
	Ch byte
	FG uint32
}

var (
	grid    [Rows][Cols]Cell
	curRow  int
	curCol  int
	curFG   uint32 = defaultFG
	inEsc   bool
	inCSI   bool
	csiBuf  [16]byte
	csiLen  int

	keyBuf  [keyBufLen]byte
	keyHead int
	keyTail int
)

func init() {
	clearLocked()
}

func clearLocked() {
	for r := 0; r < Rows; r++ {
		for c := 0; c < Cols; c++ {
			grid[r][c] = Cell{Ch: ' ', FG: defaultFG}
		}
	}
	curRow = 0
	curCol = 0
}

func scrollUpLocked() {
	for r := 1; r < Rows; r++ {
		grid[r-1] = grid[r]
	}
	for c := 0; c < Cols; c++ {
		grid[Rows-1][c] = Cell{Ch: ' ', FG: defaultFG}
	}
	curRow = Rows - 1
}

func applyCSILocked(final byte) {
	param := string(csiBuf[:csiLen])
	switch final {
	case 'J':
		if param == "2" {
			clearLocked()
		}
	case 'H':
		curRow = 0
		curCol = 0
	case 'm':
		switch param {
		case "", "0":
			curFG = defaultFG
		case "31":
			curFG = 0xF38BA8
		case "32":
			curFG = 0xA6E3A1
		case "33":
			curFG = 0xF9E2AF
		case "34":
			curFG = 0x89B4FA
		case "36":
			curFG = 0x74C7EC
		case "2":
			curFG = 0xA6ADC8
		}
	}
}

// WriteChar appends a single console byte (with basic ANSI CSI support) into the terminal grid.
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
	default:
		if c >= 0x20 && c < 0x7F {
			if curCol >= Cols {
				curCol = 0
				curRow++
				if curRow >= Rows {
					scrollUpLocked()
				}
			}
			grid[curRow][curCol] = Cell{Ch: c, FG: curFG}
			curCol++
		}
	}
}

// Snapshot copies the current screen grid and cursor position for the GUI renderer.
func Snapshot(dst *[Rows][Cols]Cell) (row, col int) {
	state := psci.SaveAndDisableIRQs()
	*dst = grid
	row, col = curRow, curCol
	psci.RestoreIRQs(state)
	return row, col
}

// PushKey injects a byte from the GUI VirtIO keyboard into the shell's input queue.
func PushKey(b byte) {
	state := psci.SaveAndDisableIRQs()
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
