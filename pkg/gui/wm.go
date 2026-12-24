package gui

import (
	"github.com/JackFurton/operating-system-in-go/pkg/gfx"
	"github.com/JackFurton/operating-system-in-go/pkg/mm"
	"github.com/JackFurton/operating-system-in-go/pkg/smp"
	"github.com/JackFurton/operating-system-in-go/pkg/timer"
)

const (
	// Window / App IDs (matched to keyboard shortcuts 1..7).
	appSysMon  = 0 // 1: System & Net Monitor
	appSnake   = 1 // 2: Snake
	appLife    = 2 // 3: Conway's Game of Life
	appFiles   = 3 // 4: File Manager
	appTerm    = 4 // 5: Terminal
	appEditor  = 5 // 6: Text Editor
	appBrowser = 6 // 7: Web Browser
	numApps    = 7

	titlebarH = 28
	taskbarH  = 34

	// Catppuccin-inspired dark theme palette.
	colBgTop        uint32 = 0x0E1324
	colBgBot        uint32 = 0x1A2340
	colBar          uint32 = 0x131522
	colBarBorder    uint32 = 0x313244
	colSurface      uint32 = 0x1E1E2E
	colSurfaceDim   uint32 = 0x181926
	colSurface2     uint32 = 0x313244
	colPanelBg      uint32 = 0x11131E
	colTitleActive  uint32 = 0x2A2D42
	colTitleDim     uint32 = 0x202232
	colBorderDim    uint32 = 0x383B52
	colText         uint32 = 0xCDD6F4
	colTextBright   uint32 = 0xEDF2FF
	colSubtext      uint32 = 0x9CA3BE
	colMuted        uint32 = 0x6C7086
	colCyan         uint32 = 0x74C7EC
	colBlue         uint32 = 0x89B4FA
	colTeal         uint32 = 0x94E2D5
	colGreen        uint32 = 0xA6E3A1
	colYellow       uint32 = 0xF9E2AF
	colPeach        uint32 = 0xFAB387
	colRed          uint32 = 0xF38BA8
	colMauve        uint32 = 0xCBA6F7
	colBtnDark      uint32 = 0x1D2033
	colRowSel       uint32 = 0x2D3048
)

// Window represents a managed desktop window with z-order, focus, and drag state.
type Window struct {
	ID        int
	Title     string
	ShortName string
	Desc      string
	X, Y      int
	W, H      int
	Accent    uint32
	Open      bool
	Minimized bool
}

func (w *Window) clientRect() (x, y, cw, ch int) {
	return w.X + 1, w.Y + titlebarH, w.W - 2, w.H - titlebarH - 1
}

func (w *Window) closeBtnRect() (x, y, bw, bh int) {
	return w.X + w.W - 24, w.Y + 4, 20, 20
}

func (w *Window) minBtnRect() (x, y, bw, bh int) {
	return w.X + w.W - 47, w.Y + 4, 20, 20
}

func (w *Window) contains(px, py int) bool {
	return px >= w.X && px < w.X+w.W && py >= w.Y && py < w.Y+w.H
}

func pointInRect(px, py, rx, ry, rw, rh int) bool {
	return px >= rx && px < rx+rw && py >= ry && py < ry+rh
}

func rectsOverlap(ax0, ay0, ax1, ay1, bx0, by0, bx1, by1 int) bool {
	return ax0 < bx1 && ax1 > bx0 && ay0 < by1 && ay1 > by0
}

// initWindows configures the 7 desktop app windows and opens the initial
// overlapping workspace (System Monitor, File Manager, Terminal).
func (d *Desktop) initWindows() {
	d.wins[appSysMon] = Window{
		ID:        appSysMon,
		Title:     "System & Net Monitor",
		ShortName: "1:Sys",
		Desc:      "SMP cores, RAM, net, tasks",
		X:         12,
		Y:         14,
		W:         380,
		H:         416,
		Accent:    colCyan,
		Open:      true,
		Minimized: false,
	}
	d.wins[appSnake] = Window{
		ID:        appSnake,
		Title:     "GoOS Snake",
		ShortName: "2:Snake",
		Desc:      "Classic arcade snake game",
		X:         104,
		Y:         44,
		W:         588,
		H:         466,
		Accent:    colGreen,
		Open:      false,
		Minimized: false,
	}
	d.wins[appLife] = Window{
		ID:        appLife,
		Title:     "Conway's Game of Life",
		ShortName: "3:Life",
		Desc:      "Interactive cellular life",
		X:         84,
		Y:         36,
		W:         630,
		H:         474,
		Accent:    colPeach,
		Open:      false,
		Minimized: false,
	}
	d.wins[appFiles] = Window{
		ID:        appFiles,
		Title:     "File Manager (VFS)",
		ShortName: "4:Files",
		Desc:      "Browse & preview VFS files",
		X:         400,
		Y:         14,
		W:         388,
		H:         300,
		Accent:    colMauve,
		Open:      true,
		Minimized: false,
	}
	d.wins[appTerm] = Window{
		ID:        appTerm,
		Title:     "GoOS Terminal",
		ShortName: "5:Term",
		Desc:      "Interactive shell & scroll",
		X:         182,
		Y:         268,
		W:         602,
		H:         286,
		Accent:    colTeal,
		Open:      true,
		Minimized: false,
	}
	d.wins[appEditor] = Window{
		ID:        appEditor,
		Title:     "GoOS Text Editor",
		ShortName: "6:Edit",
		Desc:      "Edit & save VFS text files",
		X:         10,
		Y:         18,
		W:         378,
		H:         518,
		Accent:    colYellow,
		Open:      false,
		Minimized: false,
	}
	d.wins[appBrowser] = Window{
		ID:        appBrowser,
		Title:     "GoOS Web Browser",
		ShortName: "7:Web",
		Desc:      "HTTP, file:// & about:status",
		X:         392,
		Y:         18,
		W:         398,
		H:         518,
		Accent:    colBlue,
		Open:      false,
		Minimized: false,
	}

	// Bottom-to-top z-order: closed apps behind, then SysMon -> Files -> Term (frontmost).
	d.zOrder = [numApps]int{appSnake, appLife, appEditor, appBrowser, appSysMon, appFiles, appTerm}
	d.focusedWin = appTerm
	d.dragWin = -1
}

func (d *Desktop) taskbarY() int {
	return d.Canvas.Height - taskbarH
}

// markDirtyRect expands the pending dirty bounding box to include [x, x+w) x [y, y+h).
func (d *Desktop) markDirtyRect(x, y, w, h int) {
	if w <= 0 || h <= 0 {
		return
	}
	x0, y0 := x, y
	x1, y1 := x+w, y+h
	if x0 < 0 {
		x0 = 0
	}
	if y0 < 0 {
		y0 = 0
	}
	if x1 > d.Canvas.Width {
		x1 = d.Canvas.Width
	}
	if y1 > d.Canvas.Height {
		y1 = d.Canvas.Height
	}
	if x0 >= x1 || y0 >= y1 {
		return
	}
	if !d.dirty {
		d.dirty = true
		d.dirtyX0, d.dirtyY0, d.dirtyX1, d.dirtyY1 = x0, y0, x1, y1
		return
	}
	if x0 < d.dirtyX0 {
		d.dirtyX0 = x0
	}
	if y0 < d.dirtyY0 {
		d.dirtyY0 = y0
	}
	if x1 > d.dirtyX1 {
		d.dirtyX1 = x1
	}
	if y1 > d.dirtyY1 {
		d.dirtyY1 = y1
	}
}

func (d *Desktop) markDirtyFull() {
	d.dirty = true
	d.dirtyX0 = 0
	d.dirtyY0 = 0
	d.dirtyX1 = d.Canvas.Width
	d.dirtyY1 = d.Canvas.Height
}

func (d *Desktop) markDirtyWindow(id int) {
	if id < 0 || id >= numApps {
		return
	}
	w := &d.wins[id]
	// Include drop shadow margins (+8 right, +10 bottom).
	d.markDirtyRect(w.X-1, w.Y-1, w.W+10, w.H+12)
}

func (d *Desktop) markDirtyTaskbar() {
	d.markDirtyRect(0, d.taskbarY(), d.Canvas.Width, taskbarH)
}

func (d *Desktop) markDirtyCursor(x, y int) {
	d.markDirtyRect(x, y, gfx.CursorWidth, gfx.CursorHeight)
}

// raiseWindow brings window id to the top of the z-order stack.
func (d *Desktop) raiseWindow(id int) {
	if id < 0 || id >= numApps {
		return
	}
	idx := -1
	for i := 0; i < numApps; i++ {
		if d.zOrder[i] == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return
	}
	for i := idx; i < numApps-1; i++ {
		d.zOrder[i] = d.zOrder[i+1]
	}
	d.zOrder[numApps-1] = id
}

// focusWindow opens (if closed), unminimizes, raises, and focuses window id.
func (d *Desktop) focusWindow(id int) {
	if id < 0 || id >= numApps {
		return
	}
	prev := d.focusedWin
	if prev >= 0 && prev < numApps && prev != id {
		d.markDirtyWindow(prev)
	}
	w := &d.wins[id]
	w.Open = true
	w.Minimized = false
	d.raiseWindow(id)
	d.focusedWin = id
	d.markDirtyWindow(id)
	d.markDirtyTaskbar()
}

// closeWindow closes window id and moves focus to the next topmost visible window.
func (d *Desktop) closeWindow(id int) {
	if id < 0 || id >= numApps {
		return
	}
	w := &d.wins[id]
	d.markDirtyWindow(id)
	w.Open = false
	w.Minimized = false
	if d.dragWin == id {
		d.dragWin = -1
	}
	if d.focusedWin == id {
		d.focusedWin = d.topVisibleWindow()
		if d.focusedWin >= 0 {
			d.markDirtyWindow(d.focusedWin)
		}
	}
	d.markDirtyTaskbar()
}

// minimizeWindow minimizes window id and moves focus to the next topmost visible window.
func (d *Desktop) minimizeWindow(id int) {
	if id < 0 || id >= numApps {
		return
	}
	w := &d.wins[id]
	d.markDirtyWindow(id)
	w.Minimized = true
	if d.dragWin == id {
		d.dragWin = -1
	}
	if d.focusedWin == id {
		d.focusedWin = d.topVisibleWindow()
		if d.focusedWin >= 0 {
			d.markDirtyWindow(d.focusedWin)
		}
	}
	d.markDirtyTaskbar()
}

// topVisibleWindow returns the highest z-order open, non-minimized window (or -1).
func (d *Desktop) topVisibleWindow() int {
	for i := numApps - 1; i >= 0; i-- {
		id := d.zOrder[i]
		w := &d.wins[id]
		if w.Open && !w.Minimized {
			return id
		}
	}
	return -1
}

// windowAt returns the topmost open, non-minimized window containing (px, py), or -1.
func (d *Desktop) windowAt(px, py int) int {
	if py >= d.taskbarY() {
		return -1
	}
	for i := numApps - 1; i >= 0; i-- {
		id := d.zOrder[i]
		w := &d.wins[id]
		if w.Open && !w.Minimized && w.contains(px, py) {
			return id
		}
	}
	return -1
}

// cycleFocus advances focus to the next open, non-minimized window (or opens SysMon if none).
func (d *Desktop) cycleFocus() {
	// Collect open visible windows in canonical ID order for predictable Tab cycling.
	var vis [numApps]int
	n := 0
	for id := 0; id < numApps; id++ {
		if d.wins[id].Open && !d.wins[id].Minimized {
			vis[n] = id
			n++
		}
	}
	if n == 0 {
		d.focusWindow(appSysMon)
		return
	}
	if n == 1 {
		d.focusWindow(vis[0])
		return
	}
	curPos := -1
	for i := 0; i < n; i++ {
		if vis[i] == d.focusedWin {
			curPos = i
			break
		}
	}
	nextID := vis[(curPos+1)%n]
	d.focusWindow(nextID)
}

// restoreOverview restores the default Overview workspace layout and focuses System Monitor.
func (d *Desktop) restoreOverview() {
	d.wins[appSysMon].Open = true
	d.wins[appSysMon].Minimized = false
	d.wins[appFiles].Open = true
	d.wins[appFiles].Minimized = false
	d.wins[appTerm].Open = true
	d.wins[appTerm].Minimized = false
	d.focusWindow(appSysMon)
	d.markDirtyFull()
}

// drawWindowChrome renders active or inactive window chrome, drop shadow, title, and buttons.
func (d *Desktop) drawWindowChrome(w *Window) {
	c := d.Canvas
	focused := w.ID == d.focusedWin

	// 1. Drop shadow.
	if focused {
		c.FillRectAlpha(w.X+6, w.Y+8, w.W, w.H, 0x000000, 110)
	} else {
		c.FillRectAlpha(w.X+4, w.Y+5, w.W, w.H, 0x000000, 65)
	}

	// 2. Window body & titlebar colors.
	bodyCol := colSurfaceDim
	titleCol := colTitleDim
	titleFg := colSubtext
	borderCol := colBorderDim
	badgeCol := gfx.Blend(colTitleDim, w.Accent, 130)
	if focused {
		bodyCol = colSurface
		titleCol = colTitleActive
		titleFg = colTextBright
		borderCol = gfx.Blend(colSurface2, w.Accent, 145)
		badgeCol = w.Accent
	}

	// Body & rounded titlebar.
	c.FillRoundedRect(w.X, w.Y, w.W, w.H, 7, bodyCol)
	c.FillRoundedRect(w.X, w.Y, w.W, titlebarH, 7, titleCol)
	c.FillRect(w.X, w.Y+titlebarH-7, w.W, 7, titleCol)

	// Accent strip under titlebar.
	if focused {
		c.FillRect(w.X+1, w.Y+titlebarH-2, w.W-2, 2, w.Accent)
	} else {
		c.FillRect(w.X+1, w.Y+titlebarH-1, w.W-2, 1, colSurface2)
	}

	// Outer 1px border.
	c.DrawRect(w.X, w.Y, w.W, w.H, borderCol)

	// App badge + title.
	c.FillRoundedRect(w.X+9, w.Y+7, 13, 13, 3, badgeCol)
	c.DrawText(w.X+29, w.Y+10, w.Title, titleFg, 1)

	// Minimize button (_).
	mx, my, mw, mh := w.minBtnRect()
	minHover := pointInRect(d.ptrX, d.ptrY, mx, my, mw, mh) && d.windowAt(d.ptrX, d.ptrY) == w.ID
	minBg := colBtnDark
	minFg := colMuted
	if focused {
		minBg = 0x35374B
		minFg = colYellow
	}
	if minHover {
		minBg = colYellow
		minFg = 0x11111B
	}
	c.FillRoundedRect(mx, my, mw, mh, 4, minBg)
	c.FillRect(mx+5, my+13, 10, 2, minFg)

	// Close button (X).
	cx, cy, cw, ch := w.closeBtnRect()
	closeHover := pointInRect(d.ptrX, d.ptrY, cx, cy, cw, ch) && d.windowAt(d.ptrX, d.ptrY) == w.ID
	closeBg := colBtnDark
	closeFg := colMuted
	if focused {
		closeBg = 0x3A2937
		closeFg = colRed
	}
	if closeHover {
		closeBg = colRed
		closeFg = 0x11111B
	}
	c.FillRoundedRect(cx, cy, cw, ch, 4, closeBg)
	// Crisp 2px-thick X using DrawLine.
	c.DrawLine(cx+6, cy+6, cx+13, cy+13, closeFg)
	c.DrawLine(cx+7, cy+6, cx+13, cy+12, closeFg)
	c.DrawLine(cx+13, cy+6, cx+6, cy+13, closeFg)
	c.DrawLine(cx+12, cy+6, cx+6, cy+12, closeFg)
}

func (d *Desktop) taskbarAppRect(id int) (x, y, w, h int) {
	return 52 + id*79, d.taskbarY() + 4, 76, 26
}

func (d *Desktop) taskbarBrandRect() (x, y, w, h int) {
	return 4, d.taskbarY() + 4, 44, 26
}

func (d *Desktop) startMenuRect() (x, y, w, h int) {
	w = 258
	h = 28 + numApps*28 + 1 + 26 + 4
	x = 4
	y = d.taskbarY() - h - 4
	return
}

func (d *Desktop) markDirtyStartMenu() {
	mx, my, mw, mh := d.startMenuRect()
	d.markDirtyRect(mx-1, my-1, mw+10, mh+12)
}

func (d *Desktop) closeStartMenu() {
	if !d.menuOpen {
		return
	}
	d.menuOpen = false
	d.markDirtyStartMenu()
	d.markDirtyTaskbar()
}

func (d *Desktop) toggleStartMenu() {
	d.menuOpen = !d.menuOpen
	d.markDirtyStartMenu()
	d.markDirtyTaskbar()
}

// drawStartMenu renders the clickable GoOS Start/Launcher popup menu above the GoOS button.
func (d *Desktop) drawStartMenu() {
	c := d.Canvas
	mx, my, mw, mh := d.startMenuRect()
	var b fmtBuf

	// Drop shadow.
	c.FillRectAlpha(mx+6, my+6, mw, mh, 0x000000, 125)

	// Main surface & border.
	c.FillRoundedRect(mx, my, mw, mh, 7, colSurface)
	c.FillRoundedRect(mx, my, mw, 28, 7, colTitleActive)
	c.FillRect(mx, my+21, mw, 7, colTitleActive)
	c.FillRect(mx+1, my+27, mw-2, 1, colCyan)
	c.DrawRect(mx, my, mw, mh, colCyan)

	// Menu header.
	c.DrawText(mx+10, my+10, "GoOS Launcher", colTextBright, 1)
	b.reset()
	b.ch('v')
	b.str(d.Version)
	c.DrawBytes(mx+mw-10-b.n*8, my+10, b.bytes(), colCyan, 1)

	// 7 clickable app rows.
	rowY := my + 29
	for id := 0; id < numApps; id++ {
		w := &d.wins[id]
		hover := pointInRect(d.ptrX, d.ptrY, mx+2, rowY, mw-4, 27)
		if hover {
			c.FillRect(mx+2, rowY, mw-4, 27, colRowSel)
			c.FillRect(mx+2, rowY, 3, 27, w.Accent)
		}

		// Colored app badge.
		c.FillRoundedRect(mx+10, rowY+7, 10, 12, 2, w.Accent)
		if w.Open && !w.Minimized {
			c.FillCircle(mx+15, rowY+13, 2, 0x11111B)
		}

		// Title + shortcut pill.
		titleFg := colText
		if hover {
			titleFg = colTextBright
		}
		c.DrawText(mx+26, rowY+4, w.Title, titleFg, 1)

		b.reset()
		b.ch('[')
		b.u64(uint64(id + 1))
		b.ch(']')
		c.DrawBytes(mx+mw-32, rowY+4, b.bytes(), w.Accent, 1)

		// Subtitle description.
		c.DrawText(mx+26, rowY+16, w.Desc, colMuted, 1)
		rowY += 28
	}

	// Separator & footer button: Restore Overview.
	c.FillRect(mx+6, rowY, mw-12, 1, colSurface2)
	footY := rowY + 4
	footHover := pointInRect(d.ptrX, d.ptrY, mx+6, footY, mw-12, 22)
	footBg := colBtnDark
	footFg := colTeal
	if footHover {
		footBg = colSurface2
		footFg = colTextBright
	}
	c.FillRoundedRect(mx+6, footY, mw-12, 22, 4, footBg)
	c.DrawRect(mx+6, footY, mw-12, 22, colSurface2)
	c.DrawText(mx+32, footY+7, "Restore Default Overview", footFg, 1)
}

func (d *Desktop) handleStartMenuClick(px, py int) {
	mx, my, mw, _ := d.startMenuRect()
	rowY := my + 29
	for id := 0; id < numApps; id++ {
		if pointInRect(px, py, mx+2, rowY, mw-4, 27) {
			d.closeStartMenu()
			d.focusWindow(id)
			return
		}
		rowY += 28
	}
	footY := rowY + 4
	if pointInRect(px, py, mx+6, footY, mw-12, 22) {
		d.closeStartMenu()
		d.restoreOverview()
	}
}

// drawTaskbar renders the bottom taskbar with GoOS menu launcher, all 7 app buttons,
// live 4-core CPU indicator, RAM %, and uptime clock (zero heap allocations).
func (d *Desktop) drawTaskbar() {
	c := d.Canvas
	ty := d.taskbarY()

	c.FillRect(0, ty, c.Width, taskbarH, colBar)
	c.FillRect(0, ty, c.Width, 1, colBarBorder)

	// Brand GoOS menu launcher pill (x=4..48).
	bx, by, bw, bh := d.taskbarBrandRect()
	brandBg := colCyan
	if d.menuOpen || pointInRect(d.ptrX, d.ptrY, bx, by, bw, bh) {
		brandBg = colTeal
	}
	c.FillRoundedRect(bx, by, bw, bh, 5, brandBg)
	if d.menuOpen {
		c.DrawRect(bx, by, bw, bh, colTextBright)
	}
	c.DrawText(bx+6, by+9, "GoOS", 0x11111B, 1)

	// 7 app launcher + active window buttons (x=52..602, each 76px wide + 3px gap).
	for id := 0; id < numApps; id++ {
		w := &d.wins[id]
		rx, ry, rw, rh := d.taskbarAppRect(id)
		hover := pointInRect(d.ptrX, d.ptrY, rx, ry, rw, rh)
		isFocused := w.Open && !w.Minimized && id == d.focusedWin

		bg := colBar
		fg := colMuted
		if isFocused {
			bg = colSurface2
			fg = colTextBright
		} else if w.Open && !w.Minimized {
			bg = 0x222436
			fg = colText
		} else if w.Open && w.Minimized {
			bg = 0x1A1C2A
			fg = colSubtext
		}
		if hover && !isFocused {
			bg = 0x2B2E44
			fg = colTextBright
		}

		c.FillRoundedRect(rx, ry, rw, rh, 5, bg)
		if isFocused {
			c.DrawRect(rx, ry, rw, rh, gfx.Blend(colSurface2, w.Accent, 160))
		} else if w.Open {
			c.DrawRect(rx, ry, rw, rh, 0x2D3044)
		}

		// Colored app icon dot.
		dotCol := w.Accent
		if !w.Open {
			dotCol = gfx.Blend(colBar, w.Accent, 120)
		}
		c.FillRoundedRect(rx+5, ry+8, 6, 10, 2, dotCol)
		if w.Open && w.Minimized {
			c.FillRect(rx+7, ry+10, 2, 6, bg)
		}

		c.DrawText(rx+15, ry+9, w.ShortName, fg, 1)

		// Bottom running/active indicator bar.
		if isFocused {
			c.FillRect(rx+8, ry+rh-2, rw-16, 2, w.Accent)
		} else if w.Open && !w.Minimized {
			c.FillRect(rx+20, ry+rh-2, rw-40, 2, gfx.Blend(colBar, w.Accent, 150))
		}
	}

	// Compact right system tray (x=606..796): 4C + bars, RAM%, and HH:MM:SS clock.
	var fb fmtBuf

	// 1) CPU / SMP indicator pill (x=606..654, w=48).
	cpuX, cpuY, cpuW, cpuH := 606, ty+4, 48, 26
	c.FillRoundedRect(cpuX, cpuY, cpuW, cpuH, 5, colBtnDark)
	c.DrawRect(cpuX, cpuY, cpuW, cpuH, 0x2C2F44)
	online := smp.OnlineCount()
	fb.reset()
	fb.u64(uint64(online))
	fb.ch('C')
	c.DrawBytes(cpuX+4, cpuY+9, fb.bytes(), colGreen, 1)

	// 4 mini core activity bars inside CPU pill (x+24..x+43).
	snap := smp.Snapshot()
	curDelta := d.sparkHist[(d.sparkIdx+len(d.sparkHist)-1)%len(d.sparkHist)]
	for cid := 0; cid < smp.MaxCores; cid++ {
		barX := cpuX + 24 + cid*5
		barH := 4
		barCol := colMuted
		if snap[cid].Online != 0 {
			barCol = colGreen
			if cid == 0 {
				h := int(curDelta) + 5
				if h > 16 {
					h = 16
				}
				barH = h
				barCol = colCyan
			} else {
				barH = 6 + int(snap[cid].JobsDone%6)*2
				if barH > 16 {
					barH = 16
				}
			}
		}
		c.FillRect(barX, cpuY+21-barH, 4, barH, barCol)
	}

	// 2) RAM usage pill (x=657..721, w=64).
	ramX, ramY, ramW, ramH := 657, ty+4, 64, 26
	c.FillRoundedRect(ramX, ramY, ramW, ramH, 5, colBtnDark)
	c.DrawRect(ramX, ramY, ramW, ramH, 0x2C2F44)
	pm := mm.Stats()
	pct := uint64(0)
	if pm.TotalPages > 0 {
		pct = (pm.UsedPages * 100) / pm.TotalPages
	}
	fb.reset()
	if pct >= 100 {
		fb.str("RAM100%")
	} else {
		fb.str("RAM ")
		fb.u64(pct)
		fb.ch('%')
	}
	c.DrawBytes(ramX+4, ramY+9, fb.bytes(), colTeal, 1)

	// 3) Live uptime clock pill (x=724..796, w=72).
	clkX, clkY, clkW, clkH := 724, ty+4, 72, 26
	c.FillRoundedRect(clkX, clkY, clkW, clkH, 5, colBtnDark)
	c.DrawRect(clkX, clkY, clkW, clkH, 0x2C2F44)
	sec := timer.UptimeMs() / 1000
	fb.reset()
	fb.twoDigit((sec / 3600) % 24)
	fb.ch(':')
	fb.twoDigit((sec / 60) % 60)
	fb.ch(':')
	fb.twoDigit(sec % 60)
	c.DrawBytes(clkX+4, clkY+9, fb.bytes(), colYellow, 1)
}

// handleTaskbarClick processes a left-click on the bottom taskbar.
func (d *Desktop) handleTaskbarClick(px, py int) {
	bx, by, bw, bh := d.taskbarBrandRect()
	if pointInRect(px, py, bx, by, bw, bh) {
		d.toggleStartMenu()
		return
	}
	if d.menuOpen {
		d.closeStartMenu()
	}
	for id := 0; id < numApps; id++ {
		rx, ry, rw, rh := d.taskbarAppRect(id)
		if pointInRect(px, py, rx, ry, rw, rh) {
			w := &d.wins[id]
			if !w.Open || w.Minimized {
				d.focusWindow(id)
			} else if d.focusedWin == id {
				d.minimizeWindow(id)
			} else {
				d.focusWindow(id)
			}
			return
		}
	}
}
