package gui

import (
	"github.com/JackFurton/operating-system-in-go/pkg/timer"
	"github.com/JackFurton/operating-system-in-go/pkg/vfs"
	"github.com/JackFurton/operating-system-in-go/pkg/virtio"
)

const (
	edMaxLines = 256
	edMaxCols  = 128
	edLineH    = 13
	edGutterW  = 34
)

type editorState struct {
	lines       [edMaxLines][edMaxCols]byte
	lineLen     [edMaxLines]int
	lineCount   int
	curLine     int
	curCol      int
	scrollY     int
	scrollX     int
	path        [128]byte
	pathLen     int
	dirty       bool
	loaded      bool
	status      [48]byte
	statusLen   int
	statusErr   bool
	statusUntil uint64
	saveBuf     [edMaxLines * (edMaxCols + 1)]byte
}

// Stored in static .bss so the editor uses zero leaking-heap memory per frame.
var edState editorState

func (d *Desktop) edInit() {
	if edState.loaded {
		return
	}
	edState.loaded = true
	d.edResetNew()
}

func (d *Desktop) edSetPath(p string) {
	n := len(p)
	if n > len(edState.path) {
		n = len(edState.path)
	}
	copy(edState.path[:n], p[:n])
	edState.pathLen = n
}

func (d *Desktop) edSetToast(msg []byte, isErr bool) {
	n := len(msg)
	if n > len(edState.status) {
		n = len(edState.status)
	}
	copy(edState.status[:n], msg[:n])
	edState.statusLen = n
	edState.statusErr = isErr
	edState.statusUntil = timer.UptimeMs() + 15000
}

func (d *Desktop) edSetToastStr(msg string, isErr bool) {
	n := len(msg)
	if n > len(edState.status) {
		n = len(edState.status)
	}
	copy(edState.status[:n], msg[:n])
	edState.statusLen = n
	edState.statusErr = isErr
	edState.statusUntil = timer.UptimeMs() + 15000
}

func (d *Desktop) edResetNew() {
	edState.lineCount = 1
	edState.lineLen[0] = 0
	edState.curLine = 0
	edState.curCol = 0
	edState.scrollY = 0
	edState.scrollX = 0
	edState.dirty = false
	d.edSetPath("/untitled.txt")
	d.edSetToastStr("New buffer", false)
}

// edOpenFile loads a VFS text file into the static BSS editor buffer and brings 6:Edit to front.
func (d *Desktop) edOpenFile(path string) {
	edState.loaded = true
	clean := vfs.CleanPath(path)
	d.edSetPath(clean)

	edState.lineCount = 1
	edState.lineLen[0] = 0
	edState.curLine = 0
	edState.curCol = 0
	edState.scrollY = 0
	edState.scrollX = 0
	edState.dirty = false

	f, err := vfs.Open(clean, vfs.O_RDONLY)
	if err != nil {
		d.edSetToastStr("New file", false)
		d.focusWindow(appEditor)
		d.markDirtyWindow(appEditor)
		return
	}
	total := 0
	for total < len(edState.saveBuf) {
		n, rerr := f.Read(edState.saveBuf[total:])
		total += n
		if rerr != nil || n == 0 {
			break
		}
	}
	_ = f.Close()

	// Parse bytes into bounded lines.
	lineIdx := 0
	col := 0
	edState.lineLen[0] = 0
	for i := 0; i < total; i++ {
		ch := edState.saveBuf[i]
		if ch == '\r' {
			continue
		}
		if ch == '\n' {
			edState.lineLen[lineIdx] = col
			if lineIdx+1 >= edMaxLines {
				break
			}
			lineIdx++
			col = 0
			edState.lineLen[lineIdx] = 0
			continue
		}
		if ch == '\t' {
			for sp := 0; sp < 2 && col < edMaxCols; sp++ {
				edState.lines[lineIdx][col] = ' '
				col++
			}
			continue
		}
		if ch < 0x20 || ch >= 0x7F {
			ch = '.'
		}
		if col < edMaxCols {
			edState.lines[lineIdx][col] = ch
			col++
		}
	}
	edState.lineLen[lineIdx] = col
	// If the file ended with a trailing newline, keep the line count cleanly without an extra blank phantom line
	// unless the file itself was empty.
	if total > 0 && edState.saveBuf[total-1] == '\n' && lineIdx > 0 && col == 0 {
		edState.lineCount = lineIdx
	} else {
		edState.lineCount = lineIdx + 1
	}
	if edState.lineCount < 1 {
		edState.lineCount = 1
		edState.lineLen[0] = 0
	}

	var b fmtBuf
	b.str("Loaded ")
	b.u64(uint64(total))
	b.str(" B")
	d.edSetToast(b.bytes(), false)

	d.focusWindow(appEditor)
	d.markDirtyWindow(appEditor)
}

func (d *Desktop) edSave() {
	if edState.pathLen == 0 {
		d.edSetPath("/untitled.txt")
	}

	// Serialize buffer into static BSS saveBuf (zero heap allocations).
	n := 0
	for i := 0; i < edState.lineCount; i++ {
		ll := edState.lineLen[i]
		if n+ll+1 > len(edState.saveBuf) {
			break
		}
		copy(edState.saveBuf[n:n+ll], edState.lines[i][:ll])
		n += ll
		edState.saveBuf[n] = '\n'
		n++
	}

	// Avoid empty-file trailing newline if single empty line.
	if edState.lineCount == 1 && edState.lineLen[0] == 0 {
		n = 0
	}

	pathStr := string(edState.path[:edState.pathLen])
	if err := vfs.WriteFile(pathStr, edState.saveBuf[:n]); err != nil {
		if err == vfs.ErrReadOnly {
			d.edSetToastStr("Read-only FS", true)
		} else {
			d.edSetToastStr("Save failed", true)
		}
		d.markDirtyWindow(appEditor)
		return
	}
	_ = vfs.Sync()
	edState.dirty = false

	var b fmtBuf
	b.str("Saved ")
	b.u64(uint64(n))
	b.str(" B")
	d.edSetToast(b.bytes(), false)

	d.fmRefreshAfterSave(pathStr)
	d.markDirtyWindow(appEditor)
}

func (d *Desktop) edLayout(w *Window) (tbY, textX, textY, textW, textH, sbX, sbY, sbW, sbH, stY, visRows, visCols int) {
	cx, cy, cw, ch := w.clientRect()
	tbY = cy + 5
	sbW = 14
	stH := 18
	textX = cx + 6 + edGutterW
	textY = cy + 30
	textW = cw - edGutterW - sbW - 16
	textH = ch - 30 - stH - 8
	sbX = textX + textW + 4
	sbY = textY
	sbH = textH
	stY = textY + textH + 4

	visRows = (textH - 6) / edLineH
	if visRows < 1 {
		visRows = 1
	}
	visCols = (textW - 8) / 8
	if visCols < 1 {
		visCols = 1
	}
	return
}

func (d *Desktop) edEnsureCursorVisible(w *Window) {
	_, _, _, _, _, _, _, _, _, _, visRows, visCols := d.edLayout(w)
	if edState.curLine < 0 {
		edState.curLine = 0
	}
	if edState.curLine >= edState.lineCount {
		edState.curLine = edState.lineCount - 1
	}
	if edState.curCol < 0 {
		edState.curCol = 0
	}
	if edState.curCol > edState.lineLen[edState.curLine] {
		edState.curCol = edState.lineLen[edState.curLine]
	}

	if edState.curLine < edState.scrollY {
		edState.scrollY = edState.curLine
	}
	if edState.curLine >= edState.scrollY+visRows {
		edState.scrollY = edState.curLine - visRows + 1
	}
	if edState.scrollY < 0 {
		edState.scrollY = 0
	}

	if edState.curCol < edState.scrollX {
		edState.scrollX = edState.curCol
	}
	if edState.curCol >= edState.scrollX+visCols {
		edState.scrollX = edState.curCol - visCols + 1
	}
	if edState.scrollX < 0 {
		edState.scrollX = 0
	}
	d.edClampScroll(w)
}

func (d *Desktop) edClampScroll(w *Window) {
	_, _, _, _, _, _, _, _, _, _, visRows, _ := d.edLayout(w)
	maxScroll := edState.lineCount - visRows
	if maxScroll < 0 {
		maxScroll = 0
	}
	if edState.scrollY < 0 {
		edState.scrollY = 0
	}
	if edState.scrollY > maxScroll {
		edState.scrollY = maxScroll
	}
}

func (d *Desktop) drawEditor(w *Window) {
	d.edInit()
	c := d.Canvas
	cx, _, cw, _ := w.clientRect()
	tbY, textX, textY, textW, textH, sbX, sbY, sbW, sbH, stY, visRows, visCols := d.edLayout(w)
	var b fmtBuf

	// 1. Top Toolbar: [New] [Save] + Path (+ dirty *) + Status Toast.
	newX, newW := cx+6, 36
	newBg := colBtnDark
	if pointInRect(d.ptrX, d.ptrY, newX, tbY, newW, 20) && d.windowAt(d.ptrX, d.ptrY) == appEditor {
		newBg = colSurface2
	}
	c.FillRoundedRect(newX, tbY, newW, 20, 4, newBg)
	c.DrawRect(newX, tbY, newW, 20, colSurface2)
	c.DrawText(newX+6, tbY+6, "New", colCyan, 1)

	saveX, saveW := newX+newW+4, 44
	saveBg := colBtnDark
	saveBorder := colSurface2
	saveFg := colGreen
	if edState.dirty {
		saveBorder = colYellow
		saveFg = colYellow
	}
	if pointInRect(d.ptrX, d.ptrY, saveX, tbY, saveW, 20) && d.windowAt(d.ptrX, d.ptrY) == appEditor {
		saveBg = colSurface2
	}
	c.FillRoundedRect(saveX, tbY, saveW, 20, 4, saveBg)
	c.DrawRect(saveX, tbY, saveW, 20, saveBorder)
	c.DrawText(saveX+6, tbY+6, "Save", saveFg, 1)

	// Toast pill on right side of toolbar when active.
	showToast := edState.statusLen > 0 && timer.UptimeMs() <= edState.statusUntil
	toastW := 0
	if showToast {
		toastW = edState.statusLen*8 + 10
		if toastW > 116 {
			toastW = 116
		}
		toastX := cx + cw - toastW - 6
		toastBg := uint32(0x182B24)
		toastBorder := colGreen
		toastFg := colGreen
		if edState.statusErr {
			toastBg = 0x331B24
			toastBorder = colRed
			toastFg = colRed
		}
		c.FillRoundedRect(toastX, tbY, toastW, 20, 4, toastBg)
		c.DrawRect(toastX, tbY, toastW, 20, toastBorder)
		b.reset()
		b.rawTrunc(edState.status[:edState.statusLen], (toastW-8)/8)
		c.DrawBytes(toastX+5, tbY+6, b.bytes(), toastFg, 1)
	}

	// File path pill with dirty '*' indicator.
	pathX := saveX + saveW + 4
	pathW := (cx + cw - 6) - pathX
	if showToast {
		pathW -= toastW + 4
	}
	if pathW < 40 {
		pathW = 40
	}
	c.FillRoundedRect(pathX, tbY, pathW, 20, 4, colPanelBg)
	c.DrawRect(pathX, tbY, pathW, 20, colSurface2)

	maxPathChars := (pathW - 12) / 8
	if edState.dirty && maxPathChars > 2 {
		maxPathChars -= 2
	}
	b.reset()
	b.rawTrunc(edState.path[:edState.pathLen], maxPathChars)
	if edState.dirty {
		b.str(" *")
	}
	pathCol := colTextBright
	if edState.dirty {
		pathCol = colYellow
	}
	c.DrawBytes(pathX+6, tbY+6, b.bytes(), pathCol, 1)

	// 2. Line Numbers Gutter + Main Text Viewport.
	gutterX := cx + 6
	c.FillRect(gutterX, textY, edGutterW, textH, 0x141622)
	c.DrawRect(gutterX, textY, edGutterW, textH, colSurface2)

	c.FillRect(textX, textY, textW, textH, 0x0E1019)
	c.DrawRect(textX, textY, textW, textH, colSurface2)

	for r := 0; r < visRows; r++ {
		li := edState.scrollY + r
		if li >= edState.lineCount {
			break
		}
		ry := textY + 4 + r*edLineH
		isCurLine := li == edState.curLine

		// Active line highlight.
		if isCurLine {
			c.FillRect(gutterX+1, ry-1, edGutterW-2, edLineH, 0x202336)
			c.FillRect(textX+1, ry-1, textW-2, edLineH, 0x191C2B)
		}

		// Right-aligned 3-digit line number.
		num := uint64(li + 1)
		b.reset()
		if num < 10 {
			b.str("  ")
		} else if num < 100 {
			b.ch(' ')
		}
		b.u64(num)
		numCol := colMuted
		if isCurLine {
			numCol = colYellow
		}
		c.DrawBytes(gutterX+5, ry+2, b.bytes(), numCol, 1)

		// Visible text slice of line li.
		ll := edState.lineLen[li]
		if edState.scrollX < ll {
			end := edState.scrollX + visCols
			if end > ll {
				end = ll
			}
			c.DrawBytes(textX+4, ry+2, edState.lines[li][edState.scrollX:end], colText, 1)
		}

		// Cursor caret on active line.
		if isCurLine && edState.curCol >= edState.scrollX && edState.curCol <= edState.scrollX+visCols {
			curPx := textX + 4 + (edState.curCol-edState.scrollX)*8
			if curPx < textX+textW-2 {
				if w.ID == d.focusedWin {
					if d.cursorBlink {
						c.FillRect(curPx, ry, 2, 11, colYellow)
					}
				} else {
					c.FillRect(curPx, ry, 2, 11, colMuted)
				}
			}
		}
	}

	// 3. Vertical Scrollbar.
	c.FillRect(sbX, sbY, sbW, sbH, colPanelBg)
	c.DrawRect(sbX, sbY, sbW, sbH, colSurface2)
	c.FillRect(sbX+1, sbY+1, sbW-2, 16, colBtnDark)
	c.DrawChar(sbX+3, sbY+5, '^', colYellow, 1)
	dnY := sbY + sbH - 17
	c.FillRect(sbX+1, dnY, sbW-2, 16, colBtnDark)
	c.DrawChar(sbX+3, dnY+4, 'v', colYellow, 1)

	trackY := sbY + 18
	trackH := sbH - 36
	if trackH > 8 {
		thumbH := trackH
		maxScroll := edState.lineCount - visRows
		if maxScroll > 0 {
			thumbH = (trackH * visRows) / edState.lineCount
			if thumbH < 16 {
				thumbH = 16
			}
			if thumbH > trackH {
				thumbH = trackH
			}
		}
		thumbY := trackY
		if maxScroll > 0 {
			sy := edState.scrollY
			if sy < 0 {
				sy = 0
			}
			if sy > maxScroll {
				sy = maxScroll
			}
			thumbY = trackY + ((trackH - thumbH) * sy) / maxScroll
		}
		thumbCol := colSurface2
		if w.ID == d.focusedWin {
			thumbCol = colYellow
		}
		c.FillRoundedRect(sbX+2, thumbY, sbW-4, thumbH, 3, thumbCol)
	}

	// 4. Bottom Status Bar.
	c.FillRect(cx+6, stY, cw-12, 16, 0x151724)
	c.DrawRect(cx+6, stY, cw-12, 16, colSurface2)

	b.reset()
	b.str("Ln ")
	b.u64(uint64(edState.curLine + 1))
	b.str(", Col ")
	b.u64(uint64(edState.curCol + 1))
	b.str(" | ")
	b.u64(uint64(edState.lineCount))
	b.str(" lines")
	if edState.dirty {
		b.str(" [MOD]")
	}
	c.DrawBytes(cx+12, stY+4, b.bytes(), colSubtext, 1)

	c.DrawText(cx+cw-114, stY+4, "Ctrl-S | Esc", colMuted, 1)
}

func (d *Desktop) handleEditorClick(w *Window, px, py int) {
	d.edInit()
	cx, _, _, _ := w.clientRect()
	tbY, textX, textY, textW, textH, sbX, sbY, sbW, sbH, _, visRows, _ := d.edLayout(w)

	// Toolbar [New].
	if pointInRect(px, py, cx+6, tbY, 36, 20) {
		d.edResetNew()
		d.markDirtyWindow(appEditor)
		return
	}
	// Toolbar [Save].
	if pointInRect(px, py, cx+46, tbY, 44, 20) {
		d.edSave()
		return
	}
	// Vertical scrollbar click.
	if pointInRect(px, py, sbX, sbY, sbW, sbH) {
		if py < sbY+18 {
			edState.scrollY -= 3
		} else if py >= sbY+sbH-18 {
			edState.scrollY += 3
		} else {
			mid := sbY + sbH/2
			if py < mid {
				edState.scrollY -= visRows - 2
			} else {
				edState.scrollY += visRows - 2
			}
		}
		d.edClampScroll(w)
		d.markDirtyWindow(appEditor)
		return
	}
	// Click inside text viewport -> position cursor.
	if pointInRect(px, py, textX, textY, textW, textH) {
		row := (py - (textY + 4)) / edLineH
		if row < 0 {
			row = 0
		}
		targetLine := edState.scrollY + row
		if targetLine >= edState.lineCount {
			targetLine = edState.lineCount - 1
		}
		if targetLine < 0 {
			targetLine = 0
		}
		col := (px - (textX + 4) + 4) / 8
		if col < 0 {
			col = 0
		}
		targetCol := edState.scrollX + col
		if targetCol > edState.lineLen[targetLine] {
			targetCol = edState.lineLen[targetLine]
		}
		edState.curLine = targetLine
		edState.curCol = targetCol
		d.cursorBlink = true
		d.lastBlinkMs = timer.UptimeMs()
		d.markDirtyWindow(appEditor)
	}
}

func (d *Desktop) handleEditorWheel(w *Window, delta int) {
	d.edInit()
	if delta > 0 {
		edState.scrollY -= delta * 3
	} else if delta < 0 {
		edState.scrollY += (-delta) * 3
	}
	d.edClampScroll(w)
	d.markDirtyWindow(appEditor)
}

func (d *Desktop) handleEditorKey(k int, mods uint8) {
	d.edInit()
	w := &d.wins[appEditor]
	_, _, _, _, _, _, _, _, _, _, visRows, _ := d.edLayout(w)

	// Ctrl-S saves buffer.
	if k == 0x13 || (mods&virtio.ModCtrl != 0 && (k == 's' || k == 'S')) {
		d.edSave()
		return
	}
	// Ctrl-N creates new buffer.
	if k == 0x0E || (mods&virtio.ModCtrl != 0 && (k == 'n' || k == 'N')) {
		d.edResetNew()
		d.markDirtyWindow(appEditor)
		return
	}

	d.cursorBlink = true
	d.lastBlinkMs = timer.UptimeMs()

	switch k {
	case virtio.KeyUp:
		if edState.curLine > 0 {
			edState.curLine--
			if edState.curCol > edState.lineLen[edState.curLine] {
				edState.curCol = edState.lineLen[edState.curLine]
			}
		}
	case virtio.KeyDown:
		if edState.curLine+1 < edState.lineCount {
			edState.curLine++
			if edState.curCol > edState.lineLen[edState.curLine] {
				edState.curCol = edState.lineLen[edState.curLine]
			}
		}
	case virtio.KeyLeft:
		if edState.curCol > 0 {
			edState.curCol--
		} else if edState.curLine > 0 {
			edState.curLine--
			edState.curCol = edState.lineLen[edState.curLine]
		}
	case virtio.KeyRight:
		if edState.curCol < edState.lineLen[edState.curLine] {
			edState.curCol++
		} else if edState.curLine+1 < edState.lineCount {
			edState.curLine++
			edState.curCol = 0
		}
	case virtio.KeyHome:
		edState.curCol = 0
	case virtio.KeyEnd:
		edState.curCol = edState.lineLen[edState.curLine]
	case virtio.KeyPageUp:
		step := visRows - 2
		if step < 1 {
			step = 1
		}
		edState.curLine -= step
		if edState.curLine < 0 {
			edState.curLine = 0
		}
		edState.scrollY -= step
		if edState.scrollY < 0 {
			edState.scrollY = 0
		}
		if edState.curCol > edState.lineLen[edState.curLine] {
			edState.curCol = edState.lineLen[edState.curLine]
		}
	case virtio.KeyPageDown:
		step := visRows - 2
		if step < 1 {
			step = 1
		}
		edState.curLine += step
		if edState.curLine >= edState.lineCount {
			edState.curLine = edState.lineCount - 1
		}
		edState.scrollY += step
		d.edClampScroll(w)
		if edState.curCol > edState.lineLen[edState.curLine] {
			edState.curCol = edState.lineLen[edState.curLine]
		}
	case virtio.KeyEnter:
		if edState.lineCount >= edMaxLines {
			d.edSetToastStr("Max 256 lines", true)
			d.markDirtyWindow(appEditor)
			return
		}
		cl := edState.curLine
		cc := edState.curCol
		ll := edState.lineLen[cl]
		// Shift lines below cl down by 1.
		for i := edState.lineCount; i > cl+1; i-- {
			edState.lines[i] = edState.lines[i-1]
			edState.lineLen[i] = edState.lineLen[i-1]
		}
		tailLen := ll - cc
		if tailLen > 0 {
			copy(edState.lines[cl+1][:tailLen], edState.lines[cl][cc:ll])
		}
		edState.lineLen[cl+1] = tailLen
		edState.lineLen[cl] = cc
		edState.lineCount++
		edState.curLine++
		edState.curCol = 0
		edState.dirty = true
	case virtio.KeyBackspace:
		cl := edState.curLine
		cc := edState.curCol
		if cc > 0 {
			ll := edState.lineLen[cl]
			copy(edState.lines[cl][cc-1:ll-1], edState.lines[cl][cc:ll])
			edState.lineLen[cl] = ll - 1
			edState.curCol--
			edState.dirty = true
		} else if cl > 0 {
			prevLen := edState.lineLen[cl-1]
			curLen := edState.lineLen[cl]
			avail := edMaxCols - prevLen
			toCopy := curLen
			if toCopy > avail {
				toCopy = avail
			}
			if toCopy > 0 {
				copy(edState.lines[cl-1][prevLen:prevLen+toCopy], edState.lines[cl][:toCopy])
			}
			edState.lineLen[cl-1] = prevLen + toCopy
			// Shift lines after cl up by 1.
			for i := cl; i+1 < edState.lineCount; i++ {
				edState.lines[i] = edState.lines[i+1]
				edState.lineLen[i] = edState.lineLen[i+1]
			}
			edState.lineCount--
			edState.curLine = cl - 1
			edState.curCol = prevLen
			edState.dirty = true
		}
	case virtio.KeyDelete:
		cl := edState.curLine
		cc := edState.curCol
		ll := edState.lineLen[cl]
		if cc < ll {
			copy(edState.lines[cl][cc:ll-1], edState.lines[cl][cc+1:ll])
			edState.lineLen[cl] = ll - 1
			edState.dirty = true
		} else if cl+1 < edState.lineCount {
			nextLen := edState.lineLen[cl+1]
			avail := edMaxCols - ll
			toCopy := nextLen
			if toCopy > avail {
				toCopy = avail
			}
			if toCopy > 0 {
				copy(edState.lines[cl][ll:ll+toCopy], edState.lines[cl+1][:toCopy])
			}
			edState.lineLen[cl] = ll + toCopy
			for i := cl + 1; i+1 < edState.lineCount; i++ {
				edState.lines[i] = edState.lines[i+1]
				edState.lineLen[i] = edState.lineLen[i+1]
			}
			edState.lineCount--
			edState.dirty = true
		}
	default:
		if k >= 0x20 && k < 0x7F {
			cl := edState.curLine
			cc := edState.curCol
			ll := edState.lineLen[cl]
			if ll < edMaxCols {
				for i := ll; i > cc; i-- {
					edState.lines[cl][i] = edState.lines[cl][i-1]
				}
				edState.lines[cl][cc] = byte(k)
				edState.lineLen[cl] = ll + 1
				edState.curCol++
				edState.dirty = true
			}
		}
	}

	d.edEnsureCursorVisible(w)
	d.markDirtyWindow(appEditor)
}
