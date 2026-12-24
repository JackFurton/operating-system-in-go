package gui

import (
	"github.com/JackFurton/operating-system-in-go/pkg/mm"
	"github.com/JackFurton/operating-system-in-go/pkg/net"
	"github.com/JackFurton/operating-system-in-go/pkg/sched"
	"github.com/JackFurton/operating-system-in-go/pkg/smp"
	"github.com/JackFurton/operating-system-in-go/pkg/term"
	"github.com/JackFurton/operating-system-in-go/pkg/trap"
	"github.com/JackFurton/operating-system-in-go/pkg/vfs"
	"github.com/JackFurton/operating-system-in-go/pkg/virtio"
)

const (
	lifeCols = 60
	lifeRows = 36

	snakeCols = 28
	snakeRows = 19

	fmMaxEntries = 32
	fmMaxPreview = 4096
)

type point struct{ x, y int }

type fmEntry struct {
	name    [48]byte
	nameLen int
	isDir   bool
	size    uint32
}

type fileManagerState struct {
	cwd            [128]byte
	cwdLen         int
	entries        [fmMaxEntries]fmEntry
	entryCount     int
	selectedIdx    int
	listScroll     int
	previewPath    [192]byte
	previewPathLen int
	previewName    [64]byte
	previewNameLen int
	previewBuf     [fmMaxPreview]byte
	previewLen     int
	previewErr     bool
	previewBinary  bool
	previewScroll  int
	loaded         bool
}

// --- App 1: System & Net Monitor ---

func (d *Desktop) sampleMetrics() {
	sw := sched.TotalSwitches()
	delta := uint32(0)
	if sw >= d.lastSwitches {
		delta = uint32(sw - d.lastSwitches)
	}
	d.lastSwitches = sw
	d.sparkHist[d.sparkIdx] = delta
	d.sparkIdx = (d.sparkIdx + 1) % len(d.sparkHist)
}

func (d *Desktop) drawBar(x, y, w, h, pct int, color uint32) {
	c := d.Canvas
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	c.FillRoundedRect(x, y, w, h, 3, colPanelBg)
	fillW := (w * pct) / 100
	if fillW < 5 && pct > 0 {
		fillW = 5
	}
	if fillW > 0 {
		c.FillRoundedRect(x, y, fillW, h, 3, color)
	}
	c.DrawRect(x, y, w, h, colSurface2)
}

func (d *Desktop) drawSysMon(w *Window) {
	c := d.Canvas
	cx, cy, cw, ch := w.clientRect()
	var b fmtBuf

	// 1. 4-Core SMP CPU View.
	snap := smp.Snapshot()
	cardGap := 6
	cardW := (cw - 20 - cardGap*3) / 4
	for cid := 0; cid < smp.MaxCores; cid++ {
		px := cx + 10 + cid*(cardW+cardGap)
		py := cy + 8
		bg := colPanelBg
		border := colSurface2
		fg := colMuted
		if snap[cid].Online != 0 {
			bg = 0x162624
			border = colGreen
			fg = colGreen
		}
		c.FillRoundedRect(px, py, cardW, 34, 4, bg)
		c.DrawRect(px, py, cardW, 34, border)

		b.reset()
		b.str("CPU")
		b.u64(uint64(cid))
		c.DrawBytes(px+6, py+5, b.bytes(), fg, 1)

		// Status dot.
		c.FillCircle(px+cardW-10, py+9, 3, fg)

		b.reset()
		if snap[cid].Online != 0 {
			b.str("ON j:")
			b.u64(snap[cid].JobsDone)
		} else {
			b.str("OFFLINE")
		}
		c.DrawBytes(px+6, py+19, b.bytes(), colSubtext, 1)
	}

	// 2. PMM Physical RAM bar.
	pm := mm.Stats()
	usedKB := pm.UsedPages * 4
	totalKB := pm.TotalPages * 4
	pct := 0
	if totalKB > 0 {
		pct = int((usedKB * 100) / totalKB)
	}
	b.reset()
	b.str("PMM RAM: ")
	b.u64(usedKB / 1024)
	b.ch('/')
	b.u64(totalKB / 1024)
	b.str(" MiB (")
	b.u64(uint64(pct))
	b.str("%)")
	c.DrawBytes(cx+10, cy+50, b.bytes(), colText, 1)
	d.drawBar(cx+10, cy+62, cw-20, 12, pct, colTeal)

	// 3. Kernel Heap bar.
	hp := mm.GetHeapStats()
	hpPct := 0
	if hp.TotalBytes > 0 {
		hpPct = int((hp.UsedBytes * 100) / hp.TotalBytes)
	}
	b.reset()
	b.str("Heap: ")
	b.u64(hp.UsedBytes / 1024)
	b.ch('/')
	b.u64(hp.TotalBytes / 1024)
	b.str(" KiB | MMU: ON")
	c.DrawBytes(cx+10, cy+80, b.bytes(), colText, 1)
	d.drawBar(cx+10, cy+92, cw-20, 12, hpPct, colMauve)

	// 4. Network & HTTP Counters panel.
	ny := cy + 110
	c.FillRoundedRect(cx+10, ny, cw-20, 34, 4, colPanelBg)
	c.DrawRect(cx+10, ny, cw-20, 34, colSurface2)
	if ns := net.Default(); ns != nil && ns.Dev != nil {
		rx, tx := ns.Dev.Stats()
		httpReqs := ns.HTTPRequests()
		c.FillCircle(cx+20, ny+10, 3, colGreen)
		b.reset()
		b.str("NET 10.0.2.15  HTTP :80 req=")
		b.u64(httpReqs)
		c.DrawBytes(cx+28, ny+6, b.bytes(), colCyan, 1)

		b.reset()
		b.str("RX: ")
		b.u64(rx)
		b.str(" pkts   TX: ")
		b.u64(tx)
		b.str(" pkts")
		c.DrawBytes(cx+18, ny+20, b.bytes(), colSubtext, 1)
	} else {
		c.FillCircle(cx+20, ny+16, 3, colMuted)
		c.DrawText(cx+28, ny+12, "NET: no virtio-net device", colMuted, 1)
	}

	// 5. Scheduler Sparkline.
	sy := cy + 150
	b.reset()
	b.str("Sched sw=")
	b.u64(sched.TotalSwitches())
	b.str(" irqs=")
	b.u64(trap.TotalIRQs())
	c.DrawBytes(cx+10, sy, b.bytes(), colYellow, 1)

	gx, gy, gw, gh := cx+10, sy+12, cw-20, 48
	c.FillRect(gx, gy, gw, gh, colPanelBg)
	c.DrawRect(gx, gy, gw, gh, colSurface2)
	maxV := uint32(8)
	for _, v := range d.sparkHist {
		if v > maxV {
			maxV = v
		}
	}
	barW := (gw - 8) / len(d.sparkHist)
	if barW < 2 {
		barW = 2
	}
	for i := 0; i < len(d.sparkHist); i++ {
		val := d.sparkHist[(d.sparkIdx+i)%len(d.sparkHist)]
		bh := int((val * uint32(gh-8)) / maxV)
		if bh < 2 {
			bh = 2
		}
		bx := gx + 4 + i*barW
		c.FillRect(bx, gy+gh-4-bh, barW-1, bh, colCyan)
	}

	// 6. Active Tasks Table.
	ty := cy + 218
	th := ch - (ty - cy) - 8
	if th < 40 {
		return
	}
	c.FillRect(cx+10, ty, cw-20, th, colPanelBg)
	c.DrawRect(cx+10, ty, cw-20, th, colSurface2)
	c.DrawText(cx+16, ty+6, "TID NAME        STATE    TICKS  SW", colYellow, 1)
	c.FillRect(cx+14, ty+18, cw-28, 1, colSurface2)

	tasks := sched.Tasks()
	rowY := ty + 23
	for i := 0; i < len(tasks) && rowY+10 < ty+th; i++ {
		t := tasks[i]
		b.reset()
		b.u64(uint64(t.ID))
		b.padTo(4)
		b.strTrunc(t.Name, 11)
		b.padTo(16)
		b.strTrunc(t.State.String(), 8)
		b.padTo(25)
		b.u64(t.TicksRun)
		b.padTo(32)
		b.u64(t.Switches)

		col := colText
		if t.State == sched.StateRunning {
			col = colGreen
		} else if t.Name == "desktop" {
			col = colCyan
		}
		c.DrawBytes(cx+16, rowY, b.bytes(), col, 1)
		rowY += 13
	}
}

// --- App 2: Interactive Terminal with Scrollback ---

func (d *Desktop) termLayout(w *Window) (tx, ty, tw, th, sbX, sbY, sbW, sbH, visRows, visCols int) {
	cx, cy, cw, ch := w.clientRect()
	sbW = 14
	tx, ty = cx+6, cy+6
	tw = cw - sbW - 14
	th = ch - 12
	sbX = tx + tw + 4
	sbY = ty
	sbH = th
	visRows = (th - 10) / 13
	if visRows < 1 {
		visRows = 1
	}
	if visRows > term.Rows {
		visRows = term.Rows
	}
	visCols = (tw - 12) / 8
	if visCols < 1 {
		visCols = 1
	}
	if visCols > term.Cols {
		visCols = term.Cols
	}
	return
}

// pollTermChanged takes a lightweight snapshot of the terminal and reports whether
// visible content, scroll offset, or cursor position changed.
func (d *Desktop) pollTermChanged() bool {
	curRow, curCol := term.Snapshot(&d.termSnap)
	scrollOff := term.ScrollOffset()
	var h uint64 = 14695981039346656037
	for r := 0; r < term.Rows; r++ {
		for col := 0; col < term.Cols; col++ {
			cell := d.termSnap[r][col]
			if cell.Ch != 0 && cell.Ch != ' ' {
				h ^= uint64(cell.Ch) | (uint64(r) << 8) | (uint64(col) << 16)
				h *= 1099511628211
			}
		}
	}
	h ^= uint64(curRow+2) ^ (uint64(curCol+2) << 12) ^ (uint64(scrollOff) << 24)
	if h != d.lastTermHash {
		d.lastTermHash = h
		d.termCurRow = curRow
		d.termCurCol = curCol
		return true
	}
	return false
}

func (d *Desktop) drawTerminal(w *Window) {
	c := d.Canvas
	tx, ty, tw, th, sbX, sbY, sbW, sbH, visRows, visCols := d.termLayout(w)

	c.FillRect(tx, ty, tw, th, 0x0E1019)
	c.DrawRect(tx, ty, tw, th, colSurface2)

	curRow, curCol := term.Snapshot(&d.termSnap)
	d.termCurRow = curRow
	d.termCurCol = curCol
	scrollOff := term.ScrollOffset()
	histCount := term.ScrollbackCount()

	startRow := 0
	if curRow >= 0 {
		if curRow >= visRows {
			startRow = curRow - visRows + 1
		}
	} else {
		startRow = term.Rows - visRows
		if startRow < 0 {
			startRow = 0
		}
	}

	for r := 0; r < visRows; r++ {
		sr := startRow + r
		if sr >= term.Rows {
			break
		}
		ry := ty + 6 + r*13
		for col := 0; col < visCols; col++ {
			cell := d.termSnap[sr][col]
			if cell.Ch != 0 && cell.Ch != ' ' {
				c.DrawChar(tx+6+col*8, ry, cell.Ch, cell.FG, 1)
			}
		}
	}

	// Blinking cursor when live (not scrolled back) and focused (or subtle outline if unfocused).
	if scrollOff == 0 && curRow >= startRow && curRow < startRow+visRows && curCol >= 0 && curCol < visCols {
		cx := tx + 6 + curCol*8
		cy := ty + 6 + (curRow-startRow)*13
		if w.ID == d.focusedWin {
			if d.cursorBlink {
				c.FillRect(cx, cy, 8, 10, colTeal)
			}
		} else {
			c.DrawRect(cx, cy, 8, 10, colMuted)
		}
	}

	// Scrollback indicator pill when scrolled up into history.
	if scrollOff > 0 {
		var b fmtBuf
		b.str("HIST -")
		b.u64(uint64(scrollOff))
		b.str(" [Live]")
		pillW := b.n*8 + 12
		px := tx + tw - pillW - 6
		py := ty + 5
		c.FillRoundedRect(px, py, pillW, 18, 4, colYellow)
		c.DrawBytes(px+6, py+5, b.bytes(), 0x11111B, 1)
	}

	// Right-side vertical scrollbar (Up button, track + thumb, Down button).
	c.FillRect(sbX, sbY, sbW, sbH, colPanelBg)
	c.DrawRect(sbX, sbY, sbW, sbH, colSurface2)

	// Up button (^).
	c.FillRect(sbX+1, sbY+1, sbW-2, 16, colBtnDark)
	c.DrawChar(sbX+3, sbY+5, '^', colCyan, 1)

	// Down button (v).
	dnY := sbY + sbH - 17
	c.FillRect(sbX+1, dnY, sbW-2, 16, colBtnDark)
	c.DrawChar(sbX+3, dnY+4, 'v', colCyan, 1)

	// Proportional thumb inside track.
	trackY := sbY + 18
	trackH := sbH - 36
	if trackH > 8 {
		thumbH := trackH
		if histCount > 0 {
			thumbH = (trackH * visRows) / (visRows + histCount)
			if thumbH < 16 {
				thumbH = 16
			}
			if thumbH > trackH {
				thumbH = trackH
			}
		}
		thumbY := trackY + (trackH - thumbH)
		if histCount > 0 {
			// scrollOff == 0 -> bottom of track; scrollOff == histCount -> top of track.
			thumbY = trackY + ((trackH - thumbH) * (histCount - scrollOff)) / histCount
		}
		thumbCol := colSurface2
		if w.ID == d.focusedWin {
			thumbCol = colTeal
		}
		c.FillRoundedRect(sbX+2, thumbY, sbW-4, thumbH, 3, thumbCol)
	}
}

func (d *Desktop) handleTermClick(w *Window, px, py int) {
	tx, ty, tw, _, sbX, sbY, sbW, sbH, _, _ := d.termLayout(w)

	// Check [Live] scroll reset pill if scrolled.
	if term.ScrollOffset() > 0 {
		if pointInRect(px, py, tx+tw-140, ty+4, 136, 20) {
			term.ResetScroll()
			d.markDirtyWindow(appTerm)
			return
		}
	}

	// Check scrollbar buttons & track.
	if pointInRect(px, py, sbX, sbY, sbW, sbH) {
		if py < sbY+18 {
			term.ScrollUp(5)
		} else if py >= sbY+sbH-18 {
			term.ScrollDown(5)
		} else {
			mid := sbY + sbH/2
			if py < mid {
				term.ScrollUp(10)
			} else {
				term.ScrollDown(10)
			}
		}
		d.markDirtyWindow(appTerm)
	}
}

func (d *Desktop) handleTermWheel(delta int) {
	if delta > 0 {
		term.ScrollUp(delta * 3)
	} else if delta < 0 {
		term.ScrollDown((-delta) * 3)
	}
	d.markDirtyWindow(appTerm)
}

func (d *Desktop) handleTermKey(k int, mods uint8) {
	switch k {
	case virtio.KeyPageUp:
		term.ScrollUp(8)
		d.markDirtyWindow(appTerm)
		return
	case virtio.KeyPageDown:
		term.ScrollDown(8)
		d.markDirtyWindow(appTerm)
		return
	case virtio.KeyEnd:
		if mods&virtio.ModShift != 0 {
			term.ResetScroll()
			d.markDirtyWindow(appTerm)
			return
		}
	case virtio.KeyUp:
		term.PushKey(0x1B)
		term.PushKey('[')
		term.PushKey('A')
	case virtio.KeyDown:
		term.PushKey(0x1B)
		term.PushKey('[')
		term.PushKey('B')
	case virtio.KeyRight:
		term.PushKey(0x1B)
		term.PushKey('[')
		term.PushKey('C')
	case virtio.KeyLeft:
		term.PushKey(0x1B)
		term.PushKey('[')
		term.PushKey('D')
	case virtio.KeyEnter:
		term.PushKey('\n')
	case virtio.KeyBackspace:
		term.PushKey(0x08)
	default:
		if k >= 0x01 && k < 0x7F {
			term.PushKey(byte(k))
		}
	}
	d.markDirtyWindow(appTerm)
}

// --- App 3: Clickable VFS File Manager ---

func (d *Desktop) fmInit() {
	if d.fm.loaded {
		return
	}
	d.fm.loaded = true
	d.fmLoadDir("/")
	// Pre-select README.txt if present so the preview pane is rich immediately on boot.
	for i := 0; i < d.fm.entryCount; i++ {
		e := &d.fm.entries[i]
		if !e.isDir && e.nameLen == 10 && string(e.name[:10]) == "README.txt" {
			d.fm.selectedIdx = i
			d.fmLoadPreview("/README.txt", e.name[:e.nameLen])
			return
		}
	}
	// Otherwise preview the first regular file if any.
	for i := 0; i < d.fm.entryCount; i++ {
		e := &d.fm.entries[i]
		if !e.isDir {
			d.fm.selectedIdx = i
			d.fmOpenEntry(i)
			return
		}
	}
}

func (d *Desktop) fmSetCwd(path string) {
	if len(path) == 0 {
		path = "/"
	}
	n := len(path)
	if n > len(d.fm.cwd) {
		n = len(d.fm.cwd)
	}
	copy(d.fm.cwd[:n], path[:n])
	d.fm.cwdLen = n
}

func (d *Desktop) fmJoinPath(name []byte) string {
	var buf [192]byte
	n := copy(buf[:], d.fm.cwd[:d.fm.cwdLen])
	if n == 0 || buf[n-1] != '/' {
		if n < len(buf) {
			buf[n] = '/'
			n++
		}
	}
	n += copy(buf[n:], name)
	return vfs.CleanPath(string(buf[:n]))
}

func (d *Desktop) fmGoUp() {
	if d.fm.cwdLen <= 1 {
		return
	}
	// Strip last path component.
	end := d.fm.cwdLen - 1
	for end > 0 && d.fm.cwd[end] != '/' {
		end--
	}
	if end == 0 {
		d.fmLoadDir("/")
	} else {
		d.fmLoadDir(string(d.fm.cwd[:end]))
	}
}

func (d *Desktop) fmLoadDir(path string) {
	clean := vfs.CleanPath(path)
	entries, err := vfs.List(clean)
	if err != nil {
		return
	}
	d.fmSetCwd(clean)
	d.fm.entryCount = 0
	d.fm.selectedIdx = -1
	d.fm.listScroll = 0

	// Put directories first, then regular files (simple 2-pass copy, zero sorting allocs).
	for pass := 0; pass < 2; pass++ {
		wantDir := pass == 0
		for i := 0; i < len(entries) && d.fm.entryCount < fmMaxEntries; i++ {
			e := entries[i]
			isDir := e.Type == vfs.TypeDir
			if isDir != wantDir {
				continue
			}
			dst := &d.fm.entries[d.fm.entryCount]
			nl := len(e.Name)
			if nl > len(dst.name) {
				nl = len(dst.name)
			}
			copy(dst.name[:nl], e.Name[:nl])
			dst.nameLen = nl
			dst.isDir = isDir
			dst.size = e.Size
			d.fm.entryCount++
		}
	}
}

func (d *Desktop) fmLoadPreview(fullPath string, displayName []byte) {
	pl := len(fullPath)
	if pl > len(d.fm.previewPath) {
		pl = len(d.fm.previewPath)
	}
	copy(d.fm.previewPath[:pl], fullPath[:pl])
	d.fm.previewPathLen = pl

	nl := len(displayName)
	if nl > len(d.fm.previewName) {
		nl = len(d.fm.previewName)
	}
	copy(d.fm.previewName[:nl], displayName[:nl])
	d.fm.previewNameLen = nl
	d.fm.previewScroll = 0
	d.fm.previewLen = 0
	d.fm.previewErr = false
	d.fm.previewBinary = false

	f, err := vfs.Open(fullPath, vfs.O_RDONLY)
	if err != nil {
		d.fm.previewErr = true
		return
	}
	defer f.Close()

	total := 0
	for total < fmMaxPreview {
		n, rerr := f.Read(d.fm.previewBuf[total:])
		total += n
		if rerr != nil || n == 0 {
			break
		}
	}
	d.fm.previewLen = total

	// Detect binary data (e.g. ELF binaries in /bin).
	nonPrint := 0
	checkLen := total
	if checkLen > 128 {
		checkLen = 128
	}
	for i := 0; i < checkLen; i++ {
		b := d.fm.previewBuf[i]
		if b == 0 || (b < 0x20 && b != '\n' && b != '\r' && b != '\t') {
			nonPrint++
		}
	}
	if checkLen > 0 && nonPrint*4 > checkLen {
		d.fm.previewBinary = true
	}
}

func (d *Desktop) fmOpenEntry(idx int) {
	if idx < 0 || idx >= d.fm.entryCount {
		return
	}
	e := &d.fm.entries[idx]
	full := d.fmJoinPath(e.name[:e.nameLen])
	if e.isDir {
		d.fmLoadDir(full)
	} else {
		d.fm.selectedIdx = idx
		d.fmLoadPreview(full, e.name[:e.nameLen])
	}
}

func (d *Desktop) fmHasParent() bool {
	return d.fm.cwdLen > 1
}

func (d *Desktop) fmCanEditPreview() bool {
	return d.fm.previewPathLen > 0 && d.fm.previewNameLen > 0 && !d.fm.previewErr && !d.fm.previewBinary
}

func (d *Desktop) fmRefreshAfterSave(savedPath string) {
	if !d.fm.loaded {
		return
	}
	if d.fm.previewPathLen > 0 && bytesEqStr(d.fm.previewPath[:d.fm.previewPathLen], savedPath) {
		var nameCopy [64]byte
		nl := d.fm.previewNameLen
		copy(nameCopy[:nl], d.fm.previewName[:nl])
		d.fmLoadPreview(savedPath, nameCopy[:nl])
		if d.wins[appFiles].Open && !d.wins[appFiles].Minimized {
			d.markDirtyWindow(appFiles)
		}
	}
}

func (d *Desktop) fmLayout(w *Window) (listX, listY, listW, listH, prevX, prevY, prevW, prevH int) {
	cx, cy, cw, ch := w.clientRect()
	listX = cx + 8
	listY = cy + 30
	listW = 148
	listH = ch - 38
	prevX = listX + listW + 8
	prevY = listY
	prevW = cw - listW - 24
	prevH = listH
	return
}

func (d *Desktop) drawFileManager(w *Window) {
	d.fmInit()
	c := d.Canvas
	cx, cy, cw, _ := w.clientRect()
	listX, listY, listW, listH, prevX, prevY, prevW, prevH := d.fmLayout(w)
	var b fmtBuf

	// 1. Toolbar: [Up] [Ref] + Path Bar.
	upBg := colBtnDark
	upFg := colMuted
	if d.fmHasParent() {
		upFg = colCyan
		if pointInRect(d.ptrX, d.ptrY, cx+8, cy+6, 34, 18) {
			upBg = colSurface2
		}
	}
	c.FillRoundedRect(cx+8, cy+6, 34, 18, 4, upBg)
	c.DrawRect(cx+8, cy+6, 34, 18, colSurface2)
	c.DrawText(cx+17, cy+11, "Up", upFg, 1)

	refBg := colBtnDark
	if pointInRect(d.ptrX, d.ptrY, cx+46, cy+6, 38, 18) {
		refBg = colSurface2
	}
	c.FillRoundedRect(cx+46, cy+6, 38, 18, 4, refBg)
	c.DrawRect(cx+46, cy+6, 38, 18, colSurface2)
	c.DrawText(cx+53, cy+11, "Ref", colTeal, 1)

	// Path box.
	pathX, pathW := cx+88, cw-96
	c.FillRoundedRect(pathX, cy+6, pathW, 18, 4, colPanelBg)
	c.DrawRect(pathX, cy+6, pathW, 18, colSurface2)
	c.DrawBytes(pathX+6, cy+11, d.fm.cwd[:d.fm.cwdLen], colMauve, 1)

	// 2. Left Directory List Pane.
	c.FillRect(listX, listY, listW, listH, colPanelBg)
	c.DrawRect(listX, listY, listW, listH, colSurface2)

	hasParent := d.fmHasParent()
	totalRows := d.fm.entryCount
	if hasParent {
		totalRows++
	}
	rowH := 16
	visRows := (listH - 8) / rowH
	maxChars := (listW - 36) / 8
	if maxChars < 4 {
		maxChars = 4
	}

	for r := 0; r < visRows; r++ {
		rowIdx := d.fm.listScroll + r
		if rowIdx >= totalRows {
			break
		}
		ry := listY + 4 + r*rowH
		if hasParent && rowIdx == 0 {
			c.DrawText(listX+6, ry+4, "[D]", colYellow, 1)
			c.DrawText(listX+34, ry+4, "..", colYellow, 1)
			continue
		}
		eIdx := rowIdx
		if hasParent {
			eIdx--
		}
		e := &d.fm.entries[eIdx]
		if eIdx == d.fm.selectedIdx {
			c.FillRect(listX+2, ry, listW-4, rowH-1, colRowSel)
			c.FillRect(listX+2, ry, 2, rowH-1, colMauve)
		}
		if e.isDir {
			c.DrawText(listX+6, ry+4, "[D]", colCyan, 1)
			b.reset()
			b.rawTrunc(e.name[:e.nameLen], maxChars)
			c.DrawBytes(listX+34, ry+4, b.bytes(), colCyan, 1)
		} else {
			c.DrawText(listX+6, ry+4, " - ", colMuted, 1)
			b.reset()
			b.rawTrunc(e.name[:e.nameLen], maxChars)
			fg := colText
			if eIdx == d.fm.selectedIdx {
				fg = colTextBright
			}
			c.DrawBytes(listX+34, ry+4, b.bytes(), fg, 1)
		}
	}

	// 3. Right File Preview Pane.
	c.FillRect(prevX, prevY, prevW, prevH, colPanelBg)
	c.DrawRect(prevX, prevY, prevW, prevH, colSurface2)

	// Preview Header + [Edit] + Scroll buttons.
	c.FillRect(prevX+1, prevY+1, prevW-2, 20, 0x171A28)
	c.FillRect(prevX+1, prevY+21, prevW-2, 1, colSurface2)

	canEdit := d.fmCanEditPreview()
	if d.fm.previewNameLen > 0 {
		maxHdrChars := (prevW - 86) / 8
		if canEdit {
			maxHdrChars = (prevW - 144) / 8
		}
		if maxHdrChars < 4 {
			maxHdrChars = 4
		}
		b.reset()
		b.rawTrunc(d.fm.previewName[:d.fm.previewNameLen], maxHdrChars)
		b.str(" (")
		b.u64(uint64(d.fm.previewLen))
		b.str("B)")
		c.DrawBytes(prevX+6, prevY+7, b.bytes(), colYellow, 1)
	} else {
		c.DrawText(prevX+6, prevY+7, "Click a file to preview", colMuted, 1)
	}

	// Clickable [Edit] button for text files -> opens directly in 6:Edit.
	if canEdit {
		ex, ey, ew, eh := prevX+prevW-74, prevY+3, 38, 15
		editBg := colBtnDark
		if pointInRect(d.ptrX, d.ptrY, ex, ey, ew, eh) && d.windowAt(d.ptrX, d.ptrY) == appFiles {
			editBg = colSurface2
		}
		c.FillRoundedRect(ex, ey, ew, eh, 3, editBg)
		c.DrawRect(ex, ey, ew, eh, colYellow)
		c.DrawText(ex+3, ey+4, "Edit", colYellow, 1)
	}

	// Small preview scroll buttons (^ and v).
	c.FillRect(prevX+prevW-32, prevY+3, 13, 15, colBtnDark)
	c.DrawChar(prevX+prevW-29, prevY+7, '^', colSubtext, 1)
	c.FillRect(prevX+prevW-16, prevY+3, 13, 15, colBtnDark)
	c.DrawChar(prevX+prevW-13, prevY+7, 'v', colSubtext, 1)

	if d.fm.previewErr {
		c.DrawText(prevX+8, prevY+30, "Error reading file", colRed, 1)
		return
	}
	if d.fm.previewNameLen == 0 {
		return
	}
	if d.fm.previewBinary {
		c.DrawText(prevX+8, prevY+30, "[Binary ELF / data file]", colPeach, 1)
		// Render first 4 hex/ASCII rows cleanly.
		b.reset()
		b.str("Size: ")
		b.u64(uint64(d.fm.previewLen))
		b.str(" bytes")
		c.DrawBytes(prevX+8, prevY+46, b.bytes(), colSubtext, 1)
		if d.fm.previewLen >= 4 && d.fm.previewBuf[0] == 0x7F && d.fm.previewBuf[1] == 'E' && d.fm.previewBuf[2] == 'L' && d.fm.previewBuf[3] == 'F' {
			c.DrawText(prevX+8, prevY+62, "Format: AArch64 ELF64", colTeal, 1)
		}
		return
	}

	// Render soft-wrapped text preview lines starting from d.fm.previewScroll.
	maxCols := (prevW - 14) / 8
	if maxCols < 8 {
		maxCols = 8
	}
	lineY := prevY + 28
	lineIdx := 0
	pos := 0
	for pos < d.fm.previewLen {
		if lineY+10 >= prevY+prevH-4 {
			break
		}
		// Find end of raw line (up to '\n').
		nl := pos
		for nl < d.fm.previewLen && d.fm.previewBuf[nl] != '\n' {
			nl++
		}
		rawEnd := nl
		if rawEnd > pos && d.fm.previewBuf[rawEnd-1] == '\r' {
			rawEnd--
		}

		// Soft-wrap [pos, rawEnd) into chunks of at most maxCols characters.
		if rawEnd == pos {
			if lineIdx >= d.fm.previewScroll {
				lineY += 12
			}
			lineIdx++
		} else {
			cur := pos
			for cur < rawEnd {
				if lineY+10 >= prevY+prevH-4 {
					break
				}
				chunkEnd := cur + maxCols
				if chunkEnd > rawEnd {
					chunkEnd = rawEnd
				} else {
					// Try to break cleanly at a space boundary if one exists in the second half.
					split := chunkEnd
					for split > cur+maxCols/2 && d.fm.previewBuf[split-1] != ' ' {
						split--
					}
					if split > cur+maxCols/2 {
						chunkEnd = split
					}
				}
				if lineIdx >= d.fm.previewScroll {
					b.reset()
					for j := cur; j < chunkEnd && b.n < maxCols; j++ {
						ch := d.fm.previewBuf[j]
						if ch == '\t' {
							b.str("  ")
						} else if ch >= 0x20 && ch < 0x7F {
							b.ch(ch)
						} else {
							b.ch('.')
						}
					}
					c.DrawBytes(prevX+6, lineY, b.bytes(), colText, 1)
					lineY += 12
				}
				lineIdx++
				cur = chunkEnd
				// Skip leading space on wrapped continuation line.
				if cur < rawEnd && d.fm.previewBuf[cur] == ' ' {
					cur++
				}
			}
		}

		if nl < d.fm.previewLen {
			pos = nl + 1
		} else {
			pos = d.fm.previewLen
		}
	}
}

func (d *Desktop) handleFilesClick(w *Window, px, py int) {
	d.fmInit()
	cx, cy, _, _ := w.clientRect()
	listX, listY, listW, listH, prevX, prevY, prevW, _ := d.fmLayout(w)

	// Toolbar [Up] button.
	if pointInRect(px, py, cx+8, cy+6, 34, 18) {
		d.fmGoUp()
		d.markDirtyWindow(appFiles)
		return
	}
	// Toolbar [Ref] button.
	if pointInRect(px, py, cx+46, cy+6, 38, 18) {
		d.fmLoadDir(string(d.fm.cwd[:d.fm.cwdLen]))
		d.markDirtyWindow(appFiles)
		return
	}
	// Preview header [Edit] button -> open previewed text file in 6:Edit.
	if d.fmCanEditPreview() && pointInRect(px, py, prevX+prevW-74, prevY+3, 38, 15) {
		d.edOpenFile(string(d.fm.previewPath[:d.fm.previewPathLen]))
		return
	}
	// Preview scroll buttons.
	if pointInRect(px, py, prevX+prevW-32, prevY+3, 13, 15) {
		if d.fm.previewScroll > 0 {
			d.fm.previewScroll -= 3
			if d.fm.previewScroll < 0 {
				d.fm.previewScroll = 0
			}
			d.markDirtyWindow(appFiles)
		}
		return
	}
	if pointInRect(px, py, prevX+prevW-16, prevY+3, 13, 15) {
		d.fm.previewScroll += 3
		d.markDirtyWindow(appFiles)
		return
	}
	// Click inside left directory list.
	if pointInRect(px, py, listX, listY+4, listW, listH-8) {
		row := (py - (listY + 4)) / 16
		idx := d.fm.listScroll + row
		hasParent := d.fmHasParent()
		if hasParent && idx == 0 {
			d.fmGoUp()
			d.markDirtyWindow(appFiles)
			return
		}
		eIdx := idx
		if hasParent {
			eIdx--
		}
		if eIdx >= 0 && eIdx < d.fm.entryCount {
			d.fmOpenEntry(eIdx)
			d.markDirtyWindow(appFiles)
		}
	}
}

func (d *Desktop) handleFilesWheel(w *Window, px, py, delta int) {
	listX, listY, listW, listH, _, _, _, _ := d.fmLayout(w)
	if pointInRect(px, py, listX, listY, listW, listH) {
		if delta > 0 && d.fm.listScroll > 0 {
			d.fm.listScroll--
		} else if delta < 0 && d.fm.listScroll+1 < d.fm.entryCount {
			d.fm.listScroll++
		}
	} else {
		if delta > 0 {
			d.fm.previewScroll -= 3
			if d.fm.previewScroll < 0 {
				d.fm.previewScroll = 0
			}
		} else if delta < 0 {
			d.fm.previewScroll += 3
		}
	}
	d.markDirtyWindow(appFiles)
}

func (d *Desktop) handleFilesKey(k int) {
	d.fmInit()
	switch k {
	case virtio.KeyUp, 'k', 'K':
		if d.fm.selectedIdx > 0 {
			d.fm.selectedIdx--
		} else if d.fm.entryCount > 0 {
			d.fm.selectedIdx = 0
		}
		if d.fm.selectedIdx >= 0 && !d.fm.entries[d.fm.selectedIdx].isDir {
			d.fmOpenEntry(d.fm.selectedIdx)
		}
	case virtio.KeyDown, 'j', 'J':
		if d.fm.selectedIdx+1 < d.fm.entryCount {
			d.fm.selectedIdx++
			if !d.fm.entries[d.fm.selectedIdx].isDir {
				d.fmOpenEntry(d.fm.selectedIdx)
			}
		}
	case virtio.KeyEnter, ' ':
		if d.fm.selectedIdx >= 0 && d.fm.selectedIdx < d.fm.entryCount {
			d.fmOpenEntry(d.fm.selectedIdx)
		}
	case virtio.KeyBackspace:
		d.fmGoUp()
	case virtio.KeyPageUp:
		d.fm.previewScroll -= 5
		if d.fm.previewScroll < 0 {
			d.fm.previewScroll = 0
		}
	case virtio.KeyPageDown:
		d.fm.previewScroll += 5
	case 'e', 'E':
		if d.fmCanEditPreview() {
			d.edOpenFile(string(d.fm.previewPath[:d.fm.previewPathLen]))
			return
		}
	}
	d.markDirtyWindow(appFiles)
}

// --- App 4: Playable Snake inside a Draggable Window ---

func (d *Desktop) nextRand() uint64 {
	x := d.rngState
	x ^= x << 13
	x ^= x >> 7
	x ^= x << 17
	d.rngState = x
	return x
}

func (d *Desktop) resetSnake() {
	d.snakeLen = 4
	cx, cy := snakeCols/2, snakeRows/2
	for i := 0; i < d.snakeLen; i++ {
		d.snakeBody[i] = point{cx - i, cy}
	}
	d.snakeDir = point{1, 0}
	d.snakeNext = point{1, 0}
	d.snakeScore = 0
	d.snakeOver = false
	d.placeFood()
}

func (d *Desktop) placeFood() {
	for tries := 0; tries < 200; tries++ {
		fx := int(d.nextRand() % snakeCols)
		fy := int(d.nextRand() % snakeRows)
		hit := false
		for i := 0; i < d.snakeLen; i++ {
			if d.snakeBody[i].x == fx && d.snakeBody[i].y == fy {
				hit = true
				break
			}
		}
		if !hit {
			d.snakeFood = point{fx, fy}
			return
		}
	}
	d.snakeFood = point{1, 1}
}

func (d *Desktop) stepSnake() {
	if d.snakeOver {
		return
	}
	d.snakeDir = d.snakeNext
	head := d.snakeBody[0]
	nx := head.x + d.snakeDir.x
	ny := head.y + d.snakeDir.y
	if nx < 0 || nx >= snakeCols || ny < 0 || ny >= snakeRows {
		d.snakeOver = true
		return
	}
	for i := 0; i < d.snakeLen-1; i++ {
		if d.snakeBody[i].x == nx && d.snakeBody[i].y == ny {
			d.snakeOver = true
			return
		}
	}

	ate := nx == d.snakeFood.x && ny == d.snakeFood.y
	if ate && d.snakeLen < len(d.snakeBody) {
		d.snakeLen++
		d.snakeScore += 10
		if d.snakeScore > d.snakeBest {
			d.snakeBest = d.snakeScore
		}
	}
	for i := d.snakeLen - 1; i > 0; i-- {
		d.snakeBody[i] = d.snakeBody[i-1]
	}
	d.snakeBody[0] = point{nx, ny}
	if ate {
		d.placeFood()
	}
}

func (d *Desktop) drawSnake(w *Window) {
	c := d.Canvas
	cx, cy, cw, _ := w.clientRect()
	var b fmtBuf

	// Header strip.
	b.reset()
	b.str("SCORE: ")
	b.u64(uint64(d.snakeScore))
	c.DrawBytes(cx+16, cy+10, b.bytes(), colGreen, 1)

	b.reset()
	b.str("BEST: ")
	b.u64(uint64(d.snakeBest))
	c.DrawBytes(cx+140, cy+10, b.bytes(), colYellow, 1)

	b.reset()
	b.str("LEN: ")
	b.u64(uint64(d.snakeLen))
	c.DrawBytes(cx+260, cy+10, b.bytes(), colCyan, 1)

	// Clickable [Restart] button.
	rx, ry, rw, rh := cx+cw-90, cy+5, 76, 18
	c.FillRoundedRect(rx, ry, rw, rh, 4, colBtnDark)
	c.DrawRect(rx, ry, rw, rh, colGreen)
	c.DrawText(rx+10, ry+5, "Restart", colGreen, 1)

	// Playfield.
	cell := 20
	gw := snakeCols * cell
	gh := snakeRows * cell
	gx := cx + (cw-gw)/2
	gy := cy + 32

	c.FillRect(gx, gy, gw, gh, colPanelBg)
	c.DrawRect(gx-1, gy-1, gw+2, gh+2, colCyan)

	for row := 0; row < snakeRows; row++ {
		for col := 0; col < snakeCols; col++ {
			if (row+col)%2 == 0 {
				c.FillRect(gx+col*cell, gy+row*cell, cell, cell, 0x151726)
			}
		}
	}

	// Food apple.
	fcx := gx + d.snakeFood.x*cell + cell/2
	fcy := gy + d.snakeFood.y*cell + cell/2
	c.FillCircle(fcx, fcy, cell/2-3, colRed)
	c.FillCircle(fcx-2, fcy-2, 2, colYellow)

	// Snake body.
	for i := d.snakeLen - 1; i >= 0; i-- {
		seg := d.snakeBody[i]
		col := colGreen
		if i == 0 {
			col = colTeal
		} else if i%2 == 0 {
			col = 0x89D88B
		}
		c.FillRoundedRect(gx+seg.x*cell+2, gy+seg.y*cell+2, cell-4, cell-4, 4, col)
	}

	if d.snakeOver {
		ox, oy := gx+(gw-320)/2, gy+(gh-90)/2
		c.FillRectAlpha(ox, oy, 320, 90, 0x11111B, 225)
		c.DrawRect(ox, oy, 320, 90, colRed)
		c.DrawText(ox+80, oy+20, "GAME OVER!", colRed, 2)
		c.DrawText(ox+46, oy+56, "Press R / Space or click Restart", colText, 1)
	}
}

func (d *Desktop) handleSnakeClick(w *Window, px, py int) {
	cx, cy, cw, _ := w.clientRect()
	if pointInRect(px, py, cx+cw-90, cy+5, 76, 18) || d.snakeOver {
		d.resetSnake()
		d.markDirtyWindow(appSnake)
	}
}

func (d *Desktop) handleSnakeKey(k int) {
	switch k {
	case 'w', 'W', virtio.KeyUp:
		if d.snakeDir.y != 1 {
			d.snakeNext = point{0, -1}
		}
	case 's', 'S', virtio.KeyDown:
		if d.snakeDir.y != -1 {
			d.snakeNext = point{0, 1}
		}
	case 'a', 'A', virtio.KeyLeft:
		if d.snakeDir.x != 1 {
			d.snakeNext = point{-1, 0}
		}
	case 'd', 'D', virtio.KeyRight:
		if d.snakeDir.x != -1 {
			d.snakeNext = point{1, 0}
		}
	case 'r', 'R', ' ', virtio.KeyEnter:
		if d.snakeOver || k == 'r' || k == 'R' {
			d.resetSnake()
			d.markDirtyWindow(appSnake)
		}
	}
}

// --- App 5: Conway's Game of Life inside a Draggable Window ---

func (d *Desktop) clearLife() {
	for r := 0; r < lifeRows; r++ {
		for col := 0; col < lifeCols; col++ {
			d.lifeCur[r][col] = false
		}
	}
	d.lifeGen = 0
}

func (d *Desktop) seedGliderGun() {
	d.clearLife()
	coords := [][2]int{
		{5, 1}, {5, 2}, {6, 1}, {6, 2},
		{5, 11}, {6, 11}, {7, 11}, {4, 12}, {8, 12}, {3, 13}, {9, 13}, {3, 14}, {9, 14},
		{6, 15}, {4, 16}, {8, 16}, {5, 17}, {6, 17}, {7, 17}, {6, 18},
		{3, 21}, {4, 21}, {5, 21}, {3, 22}, {4, 22}, {5, 22}, {2, 23}, {6, 23},
		{1, 25}, {2, 25}, {6, 25}, {7, 25},
		{3, 35}, {4, 35}, {3, 36}, {4, 36},
	}
	for _, pt := range coords {
		r, col := pt[0]+3, pt[1]+4
		if r < lifeRows && col < lifeCols {
			d.lifeCur[r][col] = true
		}
	}
}

func (d *Desktop) seedRandomLife() {
	d.clearLife()
	for r := 0; r < lifeRows; r++ {
		for col := 0; col < lifeCols; col++ {
			d.lifeCur[r][col] = (d.nextRand() & 3) == 0
		}
	}
}

func (d *Desktop) stepLife() {
	for r := 0; r < lifeRows; r++ {
		for col := 0; col < lifeCols; col++ {
			n := 0
			for dr := -1; dr <= 1; dr++ {
				for dc := -1; dc <= 1; dc++ {
					if dr == 0 && dc == 0 {
						continue
					}
					rr := (r + dr + lifeRows) % lifeRows
					cc := (col + dc + lifeCols) % lifeCols
					if d.lifeCur[rr][cc] {
						n++
					}
				}
			}
			alive := d.lifeCur[r][col]
			d.lifeNext[r][col] = (alive && (n == 2 || n == 3)) || (!alive && n == 3)
		}
	}
	d.lifeCur = d.lifeNext
	d.lifeGen++
}

func (d *Desktop) drawLife(w *Window) {
	c := d.Canvas
	cx, cy, cw, _ := w.clientRect()
	var b fmtBuf

	// Toolbar buttons: [Pause/Play] [Random] [Glider] [Clear] + Gen counter.
	playLabel := "Pause"
	playCol := colYellow
	if d.lifeStop {
		playLabel = "Play "
		playCol = colGreen
	}
	c.FillRoundedRect(cx+12, cy+6, 56, 20, 4, colBtnDark)
	c.DrawRect(cx+12, cy+6, 56, 20, playCol)
	c.DrawText(cx+20, cy+12, playLabel, playCol, 1)

	c.FillRoundedRect(cx+74, cy+6, 64, 20, 4, colBtnDark)
	c.DrawRect(cx+74, cy+6, 64, 20, colTeal)
	c.DrawText(cx+82, cy+12, "Random", colTeal, 1)

	c.FillRoundedRect(cx+144, cy+6, 64, 20, 4, colBtnDark)
	c.DrawRect(cx+144, cy+6, 64, 20, colPeach)
	c.DrawText(cx+152, cy+12, "Glider", colPeach, 1)

	c.FillRoundedRect(cx+214, cy+6, 56, 20, 4, colBtnDark)
	c.DrawRect(cx+214, cy+6, 56, 20, colRed)
	c.DrawText(cx+222, cy+12, "Clear", colRed, 1)

	b.reset()
	b.str("Gen: ")
	b.u64(d.lifeGen)
	b.str("  (click cells!)")
	c.DrawBytes(cx+286, cy+12, b.bytes(), colSubtext, 1)

	// Grid.
	cell := 10
	gw := lifeCols * cell
	gh := lifeRows * cell
	gx := cx + (cw-gw)/2
	gy := cy + 34

	c.FillRect(gx, gy, gw, gh, colPanelBg)
	c.DrawRect(gx-1, gy-1, gw+2, gh+2, colSurface2)

	for r := 0; r < lifeRows; r++ {
		for col := 0; col < lifeCols; col++ {
			if d.lifeCur[r][col] {
				color := colTeal
				if (r+col)%3 == 0 {
					color = colGreen
				}
				c.FillRect(gx+col*cell+1, gy+r*cell+1, cell-2, cell-2, color)
			}
		}
	}
}

func (d *Desktop) handleLifeClick(w *Window, px, py int) {
	cx, cy, cw, _ := w.clientRect()
	if pointInRect(px, py, cx+12, cy+6, 56, 20) {
		d.lifeStop = !d.lifeStop
		d.markDirtyWindow(appLife)
		return
	}
	if pointInRect(px, py, cx+74, cy+6, 64, 20) {
		d.seedRandomLife()
		d.markDirtyWindow(appLife)
		return
	}
	if pointInRect(px, py, cx+144, cy+6, 64, 20) {
		d.seedGliderGun()
		d.markDirtyWindow(appLife)
		return
	}
	if pointInRect(px, py, cx+214, cy+6, 56, 20) {
		d.clearLife()
		d.markDirtyWindow(appLife)
		return
	}
	// Click inside grid toggles cell.
	cell := 10
	gw := lifeCols * cell
	gh := lifeRows * cell
	gx := cx + (cw-gw)/2
	gy := cy + 34
	if pointInRect(px, py, gx, gy, gw, gh) {
		col := (px - gx) / cell
		row := (py - gy) / cell
		if row >= 0 && row < lifeRows && col >= 0 && col < lifeCols {
			d.lifeCur[row][col] = !d.lifeCur[row][col]
			d.markDirtyWindow(appLife)
		}
	}
}

func (d *Desktop) handleLifeKey(k int) {
	switch k {
	case ' ':
		d.seedRandomLife()
	case 'g', 'G':
		d.seedGliderGun()
	case 'p', 'P':
		d.lifeStop = !d.lifeStop
	case 'c', 'C':
		d.clearLife()
	}
	d.markDirtyWindow(appLife)
}
