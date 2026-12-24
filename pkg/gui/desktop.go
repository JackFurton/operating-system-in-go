// Package gui implements GoOS's interactive compositing window manager,
// bottom taskbar, pointer/mouse interaction, dirty-rect compositor, and
// windowed apps (System & Net Monitor, Terminal, File Manager, Snake, Game of Life).
package gui

import (
	"github.com/JackFurton/operating-system-in-go/pkg/fb"
	"github.com/JackFurton/operating-system-in-go/pkg/gfx"
	"github.com/JackFurton/operating-system-in-go/pkg/kfmt"
	"github.com/JackFurton/operating-system-in-go/pkg/ksync"
	"github.com/JackFurton/operating-system-in-go/pkg/psci"
	"github.com/JackFurton/operating-system-in-go/pkg/sched"
	"github.com/JackFurton/operating-system-in-go/pkg/term"
	"github.com/JackFurton/operating-system-in-go/pkg/timer"
	"github.com/JackFurton/operating-system-in-go/pkg/uart"
	"github.com/JackFurton/operating-system-in-go/pkg/virtio"
)

// Desktop owns the compositing window manager, input routing, dirty-rect state,
// and all 5 windowed desktop apps. Stored in BSS via defaultDesktop to avoid
// TinyGo leaking-heap overhead.
type Desktop struct {
	Canvas      *gfx.Canvas
	Keyboard    *virtio.InputDevice
	Version     string
	frameCount  uint64
	serialFocus bool

	// Cross-task serial-to-desktop key queue (RunInteractiveSerial on shell -> RunDaemon on desktop).
	serialLock     ksync.SpinLock
	serialKeys     [64]int
	serialHead     int
	serialTail     int
	serialFocusReq bool

	// Window manager state.
	wins       [numApps]Window
	zOrder     [numApps]int
	focusedWin int
	menuOpen   bool

	// Pointer & window dragging state.
	ptrX      int
	ptrY      int
	dragWin   int
	dragOffX  int
	dragOffY  int

	// Dirty rectangle tracking for partial framebuffer presentation.
	dirty   bool
	dirtyX0 int
	dirtyY0 int
	dirtyX1 int
	dirtyY1 int

	// Event-driven periodic refresh timestamps (ms / sec).
	lastClockSec  uint64
	lastSysMonMs  uint64
	lastGameMs    uint64
	lastTermChkMs uint64
	lastBlinkMs   uint64
	cursorBlink   bool
	lastTermHash  uint64
	termCurRow    int
	termCurCol    int

	// Sparkline history for context switches / IRQ activity.
	sparkHist    [48]uint32
	sparkIdx     int
	lastSwitches uint64

	// Conway's Game of Life state.
	lifeCur  [lifeRows][lifeCols]bool
	lifeNext [lifeRows][lifeCols]bool
	lifeGen  uint64
	lifeStop bool

	// Snake game state.
	snakeBody  [snakeCols * snakeRows]point
	snakeLen   int
	snakeDir   point
	snakeNext  point
	snakeFood  point
	snakeScore int
	snakeBest  int
	snakeOver  bool
	rngState   uint64

	// Clickable VFS File Manager state.
	fm fileManagerState

	// Scratch buffer for GUI terminal snapshots (zero heap churn per frame).
	termSnap [term.Rows][term.Cols]term.Cell
}

var defaultDesktop Desktop

// New initializes the GoOS compositing Window Manager over an active framebuffer
// and optional VirtIO keyboard/tablet input device.
func New(framebuf *fb.Framebuffer, kbd *virtio.InputDevice, version string) *Desktop {
	c := gfx.NewCanvas(framebuf)
	c.InitWallpaper(colBgTop, colBgBot)

	if kbd != nil {
		kbd.SetPointerBounds(framebuf.Width, framebuf.Height)
	}
	ps := virtio.PointerState()
	if kbd != nil {
		ps = kbd.PointerState()
	}

	defaultDesktop = Desktop{
		Canvas:      c,
		Keyboard:    kbd,
		Version:     version,
		ptrX:        ps.X,
		ptrY:        ps.Y,
		dragWin:     -1,
		cursorBlink: true,
		rngState:    0x9E3779B97F4A7C15 ^ psci.CounterTicks(),
	}
	d := &defaultDesktop
	edState.loaded = false
	webState.loaded = false
	d.initWindows()
	d.seedGliderGun()
	d.resetSnake()
	d.fmInit()
	d.sampleMetrics()
	d.markDirtyFull()
	return d
}

// RunDesktop runs the desktop compositor daemon loop (alias for RunDaemon).
func RunDesktop(d *Desktop) {
	if d != nil {
		d.RunDaemon()
	}
}

// RenderFrame renders one full composited frame and presents it to the live framebuffer.
func (d *Desktop) RenderFrame() {
	d.sampleMetrics()
	d.markDirtyFull()
	d.compositeDirty()
}

// compositeDirty redraws ONLY the accumulated dirty bounding box into the back
// buffer and flushes that sub-region to the live front buffer via PresentRect.
func (d *Desktop) compositeDirty() {
	if !d.dirty {
		return
	}
	c := d.Canvas
	dx0, dy0, dx1, dy1 := d.dirtyX0, d.dirtyY0, d.dirtyX1, d.dirtyY1
	dw, dh := dx1-dx0, dy1-dy0
	if dw <= 0 || dh <= 0 {
		d.dirty = false
		return
	}

	d.frameCount++

	// 1. Clip to dirty rect and restore cached static wallpaper.
	c.SetClip(dx0, dy0, dw, dh)
	c.BlitWallpaperRect(dx0, dy0, dw, dh)

	// 2. Composite open, non-minimized windows back-to-front in z-order.
	for i := 0; i < numApps; i++ {
		id := d.zOrder[i]
		w := &d.wins[id]
		if !w.Open || w.Minimized {
			continue
		}
		// Shadow-expanded bounding box overlap test.
		if !rectsOverlap(w.X-1, w.Y-1, w.X+w.W+9, w.Y+w.H+11, dx0, dy0, dx1, dy1) {
			continue
		}

		c.SetClip(dx0, dy0, dw, dh)
		d.drawWindowChrome(w)

		// Clip app contents strictly to intersection(dirtyRect, windowClientRect).
		cx, cy, cw, ch := w.clientRect()
		c.SetClip(dx0, dy0, dw, dh)
		c.IntersectClip(cx, cy, cw, ch)
		_, _, icw, ich := c.ClipRect()
		if icw > 0 && ich > 0 {
			switch id {
			case appSysMon:
				d.drawSysMon(w)
			case appSnake:
				d.drawSnake(w)
			case appLife:
				d.drawLife(w)
			case appFiles:
				d.drawFileManager(w)
			case appTerm:
				d.drawTerminal(w)
			case appEditor:
				d.drawEditor(w)
			case appBrowser:
				d.drawBrowser(w)
			}
		}
	}

	// 3. Draw bottom taskbar if dirty rect intersects it.
	if dy1 > d.taskbarY() {
		c.SetClip(dx0, dy0, dw, dh)
		d.drawTaskbar()
	}

	// 3b. Draw floating GoOS Start/Launcher menu popup on top of windows & taskbar.
	if d.menuOpen {
		mx, my, mw, mh := d.startMenuRect()
		if rectsOverlap(mx-1, my-1, mx+mw+9, my+mh+11, dx0, dy0, dx1, dy1) {
			c.SetClip(dx0, dy0, dw, dh)
			d.drawStartMenu()
		}
	}

	// 4. Draw crisp software arrow cursor on top of everything.
	c.SetClip(dx0, dy0, dw, dh)
	c.DrawCursor(d.ptrX, d.ptrY)

	c.ResetClip()

	// 5. Present only the dirty rectangle to the scanout buffer.
	if dx0 == 0 && dy0 == 0 && dx1 == c.Width && dy1 == c.Height {
		c.Present()
	} else {
		c.PresentRect(dx0, dy0, dw, dh)
	}
	d.dirty = false
}

// RunDaemon drives the event-driven window manager loop (~16 ms input poll latency).
// When idle with no input or active animation ticks, zero pixels are redrawn.
func (d *Desktop) RunDaemon() {
	now := timer.UptimeMs()
	d.lastClockSec = now / 1000
	d.lastSysMonMs = now
	d.lastGameMs = now
	d.lastTermChkMs = now
	d.lastBlinkMs = now

	for {
		// 0. Drain cross-task serial key queue from RunInteractiveSerial() (desktop is sole WM mutator).
		d.drainSerialQueue()

		// 1. Drain VirtIO keyboard events.
		if d.Keyboard != nil {
			for {
				k, ok := d.Keyboard.TryReadKey()
				if !ok {
					break
				}
				d.handleKey(k, d.Keyboard.Modifiers())
			}

			// 2. Drain VirtIO tablet/mouse pointer events.
			for i := 0; i < 16; i++ {
				ps, changed := d.Keyboard.PollPointer()
				if !changed {
					break
				}
				d.handlePointer(ps)
			}
		}

		now = timer.UptimeMs()

		// 3. Periodic clock update (1 Hz) -> dirty only taskbar.
		sec := now / 1000
		if sec != d.lastClockSec {
			d.lastClockSec = sec
			d.markDirtyTaskbar()
		}

		// 4. Periodic System & Net Monitor metrics refresh (2 Hz) when visible.
		if now-d.lastSysMonMs >= 500 {
			d.lastSysMonMs = now
			d.sampleMetrics()
			if d.wins[appSysMon].Open && !d.wins[appSysMon].Minimized {
				d.markDirtyWindow(appSysMon)
			}
		}

		// 5. Game ticks (~7 Hz) ONLY when Snake or Life windows are open & visible.
		if now-d.lastGameMs >= 140 {
			d.lastGameMs = now
			if d.wins[appSnake].Open && !d.wins[appSnake].Minimized && !d.snakeOver {
				d.stepSnake()
				d.markDirtyWindow(appSnake)
			}
			if d.wins[appLife].Open && !d.wins[appLife].Minimized && !d.lifeStop {
				d.stepLife()
				d.markDirtyWindow(appLife)
			}
		}

		// 6. Terminal live output change detection (~16 Hz) & cursor blink (2 Hz).
		if d.wins[appTerm].Open && !d.wins[appTerm].Minimized {
			if now-d.lastTermChkMs >= 60 {
				d.lastTermChkMs = now
				if d.pollTermChanged() {
					d.markDirtyWindow(appTerm)
				}
			}
		}

		// 6b. Poll async background HTTP browser fetch completion.
		d.pollBrowserFetch()

		// 6c. Cursor blink (2 Hz) for whichever text-input window is focused.
		if now-d.lastBlinkMs >= 500 {
			if d.focusedWin == appTerm && d.wins[appTerm].Open && !d.wins[appTerm].Minimized {
				d.lastBlinkMs = now
				d.cursorBlink = !d.cursorBlink
				d.markDirtyWindow(appTerm)
			} else if d.focusedWin == appEditor && d.wins[appEditor].Open && !d.wins[appEditor].Minimized {
				d.lastBlinkMs = now
				d.cursorBlink = !d.cursorBlink
				d.markDirtyWindow(appEditor)
			} else if d.focusedWin == appBrowser && webState.urlFocused && d.wins[appBrowser].Open && !d.wins[appBrowser].Minimized {
				d.lastBlinkMs = now
				d.cursorBlink = !d.cursorBlink
				d.markDirtyWindow(appBrowser)
			}
		}

		// 7. Composite and present ONLY if something actually changed!
		if d.dirty {
			d.compositeDirty()
		}

		sched.SleepMs(16) // <= 16 ms pointer & keyboard response latency
	}
}

func (d *Desktop) enqueueSerialKey(k int) {
	d.serialLock.Lock()
	next := (d.serialHead + 1) % len(d.serialKeys)
	if next != d.serialTail {
		d.serialKeys[d.serialHead] = k
		d.serialHead = next
	}
	d.serialLock.Unlock()
}

func (d *Desktop) drainSerialQueue() {
	for {
		d.serialLock.Lock()
		if d.serialFocusReq {
			d.serialFocusReq = false
			d.serialLock.Unlock()
			if d.focusedWin == appTerm {
				d.focusWindow(appSysMon)
			}
			continue
		}
		if d.serialHead == d.serialTail {
			d.serialLock.Unlock()
			return
		}
		k := d.serialKeys[d.serialTail]
		d.serialTail = (d.serialTail + 1) % len(d.serialKeys)
		d.serialLock.Unlock()
		d.handleKey(k, 0)
	}
}

// RunInteractiveSerial captures serial console keys for the GUI (invoked by `gui` command).
// Pressing 'q' or Esc returns serial control back to the shell.
// All key events are forwarded via serialLock + ring buffer so RunDaemon remains the sole WM mutator.
func (d *Desktop) RunInteractiveSerial() {
	d.serialLock.Lock()
	d.serialFocus = true
	d.serialFocusReq = true
	d.serialLock.Unlock()

	kfmt.Println("[gui] Serial keyboard attached to GoOS Window Manager.")
	kfmt.Println("[gui] Keys: 1-7 open/focus apps, Tab cycle window, WASD/arrows in Snake, Q/Esc exit.")
	for {
		c, ok := uart.TryReadChar()
		if !ok {
			sched.SleepMs(20)
			continue
		}
		if c == 'q' || c == 'Q' {
			break
		}
		if c == 0x1B {
			sched.SleepMs(10)
			if next1, ok1 := uart.TryReadChar(); ok1 && next1 == '[' {
				if next2, ok2 := uart.TryReadChar(); ok2 {
					switch next2 {
					case 'A':
						d.enqueueSerialKey(virtio.KeyUp)
					case 'B':
						d.enqueueSerialKey(virtio.KeyDown)
					case 'C':
						d.enqueueSerialKey(virtio.KeyRight)
					case 'D':
						d.enqueueSerialKey(virtio.KeyLeft)
					}
					continue
				}
			}
			break
		}
		d.enqueueSerialKey(int(c))
	}
	d.serialLock.Lock()
	d.serialFocus = false
	d.serialLock.Unlock()
	kfmt.Println("[gui] Returned to GoOS shell (desktop remains live in QEMU window).")
}

func (d *Desktop) handlePointer(ps virtio.PointerData) {
	oldX, oldY := d.ptrX, d.ptrY
	d.ptrX, d.ptrY = ps.X, ps.Y

	// Always invalidate old and new cursor footprints when pointer moved.
	if d.ptrX != oldX || d.ptrY != oldY {
		d.markDirtyCursor(oldX, oldY)
		d.markDirtyCursor(d.ptrX, d.ptrY)

		// Update hover highlight on Start Menu popup when open.
		if d.menuOpen {
			mx, my, mw, mh := d.startMenuRect()
			if pointInRect(oldX, oldY, mx, my, mw, mh) || pointInRect(d.ptrX, d.ptrY, mx, my, mw, mh) {
				d.markDirtyStartMenu()
			}
		}

		// Update hover highlight on taskbar if pointer entered/left/moved inside it.
		if oldY >= d.taskbarY() || d.ptrY >= d.taskbarY() {
			d.markDirtyTaskbar()
		}

		// Update titlebar button hover highlights cleanly when hovering over window chrome.
		if wid := d.windowAt(oldX, oldY); wid >= 0 {
			w := &d.wins[wid]
			if oldY < w.Y+titlebarH {
				d.markDirtyRect(w.X+w.W-52, w.Y, 52, titlebarH)
			}
		}
		if wid := d.windowAt(d.ptrX, d.ptrY); wid >= 0 {
			w := &d.wins[wid]
			if d.ptrY < w.Y+titlebarH {
				d.markDirtyRect(w.X+w.W-52, w.Y, 52, titlebarH)
			}
		}

		// Handle active titlebar drag-to-move (including final motion coalesced with button release).
		if d.dragWin >= 0 && (ps.Buttons&virtio.BtnLeft != 0 || ps.Released&virtio.BtnLeft != 0) {
			w := &d.wins[d.dragWin]
			d.markDirtyWindow(d.dragWin)
			nx := d.ptrX - d.dragOffX
			ny := d.ptrY - d.dragOffY
			// Keep titlebar reachable on screen.
			if nx < -(w.W - 80) {
				nx = -(w.W - 80)
			}
			if nx > d.Canvas.Width-80 {
				nx = d.Canvas.Width - 80
			}
			if ny < 0 {
				ny = 0
			}
			maxY := d.taskbarY() - titlebarH
			if ny > maxY {
				ny = maxY
			}
			w.X = nx
			w.Y = ny
			d.markDirtyWindow(d.dragWin)
		}
	}

	// Left button released -> stop dragging.
	if ps.Released&virtio.BtnLeft != 0 {
		d.dragWin = -1
	}

	// Left button pressed -> Start Menu, taskbar, window chrome, or window client click.
	if ps.Pressed&virtio.BtnLeft != 0 {
		if d.menuOpen {
			mx, my, mw, mh := d.startMenuRect()
			if pointInRect(d.ptrX, d.ptrY, mx, my, mw, mh) {
				d.handleStartMenuClick(d.ptrX, d.ptrY)
				return
			}
			bx, by, bw, bh := d.taskbarBrandRect()
			if pointInRect(d.ptrX, d.ptrY, bx, by, bw, bh) {
				d.toggleStartMenu()
				return
			}
			d.closeStartMenu()
		}
		if d.ptrY >= d.taskbarY() {
			d.handleTaskbarClick(d.ptrX, d.ptrY)
		} else if wid := d.windowAt(d.ptrX, d.ptrY); wid >= 0 {
			w := &d.wins[wid]
			// Check Close (X) and Minimize (_) buttons first.
			cx, cy, cw, ch := w.closeBtnRect()
			if pointInRect(d.ptrX, d.ptrY, cx, cy, cw, ch) {
				d.closeWindow(wid)
			} else if mx, my, mw, mh := w.minBtnRect(); pointInRect(d.ptrX, d.ptrY, mx, my, mw, mh) {
				d.minimizeWindow(wid)
			} else {
				// Click-to-raise & focus.
				wasFocused := d.focusedWin == wid
				if !wasFocused {
					d.focusWindow(wid)
				}
				// Titlebar drag start vs client click.
				if d.ptrY < w.Y+titlebarH {
					d.dragWin = wid
					d.dragOffX = d.ptrX - w.X
					d.dragOffY = d.ptrY - w.Y
				} else {
					switch wid {
					case appTerm:
						d.handleTermClick(w, d.ptrX, d.ptrY)
					case appFiles:
						d.handleFilesClick(w, d.ptrX, d.ptrY)
					case appSnake:
						d.handleSnakeClick(w, d.ptrX, d.ptrY)
					case appLife:
						d.handleLifeClick(w, d.ptrX, d.ptrY)
					case appEditor:
						d.handleEditorClick(w, d.ptrX, d.ptrY)
					case appBrowser:
						d.handleBrowserClick(w, d.ptrX, d.ptrY)
					}
				}
			}
		} else {
			// Clicked empty desktop wallpaper -> unfocus current window.
			if d.focusedWin >= 0 {
				prev := d.focusedWin
				d.focusedWin = -1
				d.markDirtyWindow(prev)
				d.markDirtyTaskbar()
			}
		}
	}

	// Mouse scroll wheel -> route to window under pointer (or focused window).
	if ps.Wheel != 0 {
		target := d.windowAt(d.ptrX, d.ptrY)
		if target < 0 {
			target = d.focusedWin
		}
		switch target {
		case appTerm:
			d.handleTermWheel(ps.Wheel)
		case appFiles:
			d.handleFilesWheel(&d.wins[appFiles], d.ptrX, d.ptrY, ps.Wheel)
		case appEditor:
			d.handleEditorWheel(&d.wins[appEditor], ps.Wheel)
		case appBrowser:
			d.handleBrowserWheel(&d.wins[appBrowser], ps.Wheel)
		}
	}
}

func (d *Desktop) handleKey(k int, mods uint8) {
	// Global shortcuts that work regardless of focused window.
	if k == virtio.KeyTab {
		d.closeStartMenu()
		d.cycleFocus()
		return
	}
	if mods&virtio.ModAlt != 0 {
		switch k {
		case '1':
			d.closeStartMenu()
			d.focusWindow(appSysMon)
			return
		case '2':
			d.closeStartMenu()
			d.focusWindow(appSnake)
			return
		case '3':
			d.closeStartMenu()
			d.focusWindow(appLife)
			return
		case '4':
			d.closeStartMenu()
			d.focusWindow(appFiles)
			return
		case '5':
			d.closeStartMenu()
			d.focusWindow(appTerm)
			return
		case '6':
			d.closeStartMenu()
			d.focusWindow(appEditor)
			return
		case '7':
			d.closeStartMenu()
			d.focusWindow(appBrowser)
			return
		}
	}

	// Esc closes Start Menu, unfocuses Browser URL bar, or returns focus to System Monitor.
	if k == virtio.KeyEsc {
		if d.menuOpen {
			d.closeStartMenu()
			return
		}
		if d.focusedWin == appBrowser && webState.urlFocused {
			webState.urlFocused = false
			d.markDirtyWindow(appBrowser)
			return
		}
		d.focusWindow(appSysMon)
		return
	}

	// Text-capturing windows receive direct keyboard input before app-switching digits.
	if d.focusedWin == appTerm && d.wins[appTerm].Open && !d.wins[appTerm].Minimized {
		d.handleTermKey(k, mods)
		return
	}
	if d.focusedWin == appEditor && d.wins[appEditor].Open && !d.wins[appEditor].Minimized {
		d.handleEditorKey(k, mods)
		return
	}
	if d.focusedWin == appBrowser && webState.urlFocused && d.wins[appBrowser].Open && !d.wins[appBrowser].Minimized {
		d.handleBrowserKey(k, mods)
		return
	}

	// Number keys 1-7 focus / reopen the 7 apps when no text field is capturing typing.
	switch k {
	case '1':
		d.closeStartMenu()
		d.focusWindow(appSysMon)
		return
	case '2':
		d.closeStartMenu()
		d.focusWindow(appSnake)
		return
	case '3':
		d.closeStartMenu()
		d.focusWindow(appLife)
		return
	case '4':
		d.closeStartMenu()
		d.focusWindow(appFiles)
		return
	case '5':
		d.closeStartMenu()
		d.focusWindow(appTerm)
		return
	case '6':
		d.closeStartMenu()
		d.focusWindow(appEditor)
		return
	case '7':
		d.closeStartMenu()
		d.focusWindow(appBrowser)
		return
	}

	// Route app-specific keyboard input to the focused window.
	switch d.focusedWin {
	case appSnake:
		d.handleSnakeKey(k)
	case appLife:
		d.handleLifeKey(k)
	case appFiles:
		d.handleFilesKey(k)
	case appBrowser:
		d.handleBrowserKey(k, mods)
	case appSysMon:
		if k == 'r' || k == 'R' {
			d.sampleMetrics()
			d.markDirtyWindow(appSysMon)
		}
	}
}
