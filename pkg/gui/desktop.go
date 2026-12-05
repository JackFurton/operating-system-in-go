// Package gui implements GoOS's graphical desktop compositor, top bar,
// live System Monitor, playable Snake game, Conway's Game of Life, and VFS Explorer.
package gui

import (
	"github.com/JackFurton/operating-system-in-go/pkg/fb"
	"github.com/JackFurton/operating-system-in-go/pkg/gfx"
	"github.com/JackFurton/operating-system-in-go/pkg/kfmt"
	"github.com/JackFurton/operating-system-in-go/pkg/mm"
	"github.com/JackFurton/operating-system-in-go/pkg/psci"
	"github.com/JackFurton/operating-system-in-go/pkg/sched"
	"github.com/JackFurton/operating-system-in-go/pkg/smp"
	"github.com/JackFurton/operating-system-in-go/pkg/term"
	"github.com/JackFurton/operating-system-in-go/pkg/timer"
	"github.com/JackFurton/operating-system-in-go/pkg/trap"
	"github.com/JackFurton/operating-system-in-go/pkg/uart"
	"github.com/JackFurton/operating-system-in-go/pkg/vfs"
	"github.com/JackFurton/operating-system-in-go/pkg/virtio"
)

const (
	appOverview = 0
	appSnake    = 1
	appLife     = 2
	appFiles    = 3
	appTerm     = 4
	numApps     = 5

	// Catppuccin-inspired dark theme palette.
	colBgTop     uint32 = 0x111528
	colBgBot     uint32 = 0x1A223D
	colBar       uint32 = 0x181825
	colSurface   uint32 = 0x1E1E2E
	colSurface2  uint32 = 0x313244
	colText      uint32 = 0xCDD6F4
	colSubtext   uint32 = 0xA6ADC8
	colCyan      uint32 = 0x74C7EC
	colTeal      uint32 = 0x94E2D5
	colGreen     uint32 = 0xA6E3A1
	colYellow    uint32 = 0xF9E2AF
	colPeach     uint32 = 0xFAB387
	colRed       uint32 = 0xF38BA8
	colMauve     uint32 = 0xCBA6F7

	lifeCols = 60
	lifeRows = 36

	snakeCols = 30
	snakeRows = 19
)

type point struct{ x, y int }

// Desktop manages the framebuffer canvas, input, and mini apps.
type Desktop struct {
	Canvas       *gfx.Canvas
	Keyboard     *virtio.InputDevice
	Version      string
	activeApp    int
	frameCount   uint64
	serialFocus  bool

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
	snakeTick  uint64
	rngState   uint64

	// Files view selection.
	fileTab int

	// Scratch buffer for GUI terminal snapshots (avoids heap churn per frame).
	termSnap [term.Rows][term.Cols]term.Cell
}

// New creates a new GoOS Desktop over an initialized framebuffer & optional VirtIO keyboard.
func New(framebuf *fb.Framebuffer, kbd *virtio.InputDevice, version string) *Desktop {
	d := &Desktop{
		Canvas:   gfx.NewCanvas(framebuf),
		Keyboard: kbd,
		Version:  version,
		rngState: 0x9E3779B97F4A7C15 ^ psci.CounterTicks(),
	}
	d.seedGliderGun()
	d.resetSnake()
	return d
}

// RenderFrame renders one complete frame and presents it to the live framebuffer.
func (d *Desktop) RenderFrame() {
	d.frameCount++
	d.sampleMetrics()
	if d.frameCount%2 == 0 && !d.lifeStop {
		d.stepLife()
	}
	if d.activeApp == appSnake && d.frameCount%2 == 0 {
		d.stepSnake()
	}

	c := d.Canvas
	// 1. Desktop wallpaper gradient + subtle grid lines.
	c.FillGradientV(0, 0, c.Width, c.Height, colBgTop, colBgBot)
	for gx := 0; gx < c.Width; gx += 40 {
		c.FillRectAlpha(gx, 36, 1, c.Height-36, 0x45475A, 30)
	}
	for gy := 36; gy < c.Height; gy += 40 {
		c.FillRectAlpha(0, gy, c.Width, 1, 0x45475A, 30)
	}

	// 2. Top status / app switcher bar.
	d.drawTopBar()

	// 3. Active workspace window(s).
	switch d.activeApp {
	case appOverview:
		d.drawOverview()
	case appSnake:
		d.drawSnake()
	case appLife:
		d.drawLife()
	case appFiles:
		d.drawFiles()
	case appTerm:
		d.drawTerminal()
	}

	// 4. Bottom hint strip.
	c.FillRectAlpha(0, c.Height-22, c.Width, 22, 0x11111B, 190)
	hint := "Keys: [1] Overview  [2] Snake  [3] Life  [4] Files  [5] Term  [Tab] Next"
	if d.activeApp == appTerm {
		hint = "GUI Terminal: type shell commands directly (Enter to run, Tab/Esc to switch app)"
	} else if d.serialFocus {
		hint += "  [Q/Esc] Shell"
	}
	c.DrawText(14, c.Height-15, hint, colSubtext, 1)

	c.Present()
}

// RunDaemon runs continuously as a scheduled background kernel task (~15 FPS),
// handling VirtIO keyboard input directly in the QEMU GUI window!
func (d *Desktop) RunDaemon() {
	for {
		// Poll VirtIO keyboard events from the QEMU graphical window.
		if d.Keyboard != nil {
			for {
				k, ok := d.Keyboard.TryReadKey()
				if !ok {
					break
				}
				d.handleKey(k)
			}
		}
		d.RenderFrame()
		sched.SleepMs(66) // ~15 FPS
	}
}

// RunInteractiveSerial captures serial console keys for the GUI (invoked by `gui` command).
// Pressing 'q' or Esc returns serial control back to the shell.
func (d *Desktop) RunInteractiveSerial() {
	d.serialFocus = true
	kfmt.Println("[gui] Serial keyboard attached to GoOS Desktop.")
	kfmt.Println("[gui] Use 1-4 or Tab to switch apps, WASD/arrows in Snake, Space in Life, Q/Esc to exit.")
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
			// Check for ANSI arrow sequence (ESC [ A/B/C/D) vs plain Esc.
			sched.SleepMs(10)
			if next1, ok1 := uart.TryReadChar(); ok1 && next1 == '[' {
				if next2, ok2 := uart.TryReadChar(); ok2 {
					switch next2 {
					case 'A':
						d.handleKey(virtio.KeyUp)
					case 'B':
						d.handleKey(virtio.KeyDown)
					case 'C':
						d.handleKey(virtio.KeyRight)
					case 'D':
						d.handleKey(virtio.KeyLeft)
					}
					continue
				}
			}
			break
		}
		d.handleKey(int(c))
	}
	d.serialFocus = false
	kfmt.Println("[gui] Returned to GoOS shell (desktop remains live in QEMU window).")
}

func (d *Desktop) handleKey(k int) {
	if k == virtio.KeyTab {
		d.activeApp = (d.activeApp + 1) % numApps
		return
	}

	// In Terminal view, route typing directly to the GoOS shell; Esc leaves Terminal.
	if d.activeApp == appTerm {
		switch k {
		case virtio.KeyEsc:
			d.activeApp = appOverview
		case virtio.KeyUp:
			term.PushKey(0x1B)
			term.PushKey('[')
			term.PushKey('A')
		case virtio.KeyDown:
			term.PushKey(0x1B)
			term.PushKey('[')
			term.PushKey('B')
		case virtio.KeyEnter:
			term.PushKey('\n')
		case virtio.KeyBackspace:
			term.PushKey(0x08)
		default:
			if k >= 0x20 && k < 0x7F {
				term.PushKey(byte(k))
			}
		}
		return
	}

	switch k {
	case '1':
		d.activeApp = appOverview
		return
	case '2':
		d.activeApp = appSnake
		return
	case '3':
		d.activeApp = appLife
		return
	case '4':
		d.activeApp = appFiles
		return
	case '5':
		d.activeApp = appTerm
		return
	}

	switch d.activeApp {
	case appSnake:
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
			}
		}
	case appLife:
		switch k {
		case ' ':
			d.seedRandomLife()
		case 'g', 'G':
			d.seedGliderGun()
		case 'p', 'P':
			d.lifeStop = !d.lifeStop
		}
	case appFiles:
		switch k {
		case 'a', 'A', virtio.KeyLeft:
			if d.fileTab > 0 {
				d.fileTab--
			}
		case 'd', 'D', virtio.KeyRight, ' ':
			d.fileTab = (d.fileTab + 1) % 4
		}
	}
}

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

func (d *Desktop) drawTopBar() {
	c := d.Canvas
	c.FillRect(0, 0, c.Width, 36, colBar)
	c.FillRect(0, 35, c.Width, 1, 0x313244)

	// Brand pill
	c.FillRoundedRect(10, 6, 108, 24, 6, colCyan)
	c.DrawText(20, 14, "GoOS AArch64", 0x11111B, 1)

	// App tabs
	tabs := [numApps]string{"1:Overview", "2:Snake", "3:Life", "4:Files", "5:Term"}
	tx := 124
	for i := 0; i < numApps; i++ {
		w := len(tabs[i])*8 + 14
		if i == d.activeApp {
			c.FillRoundedRect(tx, 6, w, 24, 6, colSurface2)
			c.DrawRect(tx, 6, w, 24, colCyan)
			c.DrawText(tx+7, 14, tabs[i], colCyan, 1)
		} else {
			c.DrawText(tx+7, 14, tabs[i], colSubtext, 1)
		}
		tx += w + 6
	}

	// Right-side live RAM % and uptime clock
	pm := mm.Stats()
	usedMiB := (pm.UsedPages * 4) / 1024
	totalMiB := (pm.TotalPages * 4) / 1024
	ramStr := "RAM " + u64Str(usedMiB) + "/" + u64Str(totalMiB) + "M"
	c.DrawText(c.Width-218, 14, ramStr, colTeal, 1)

	sec := timer.UptimeMs() / 1000
	hh := (sec / 3600) % 24
	mmTime := (sec / 60) % 60
	ss := sec % 60
	clock := twoDigit(hh) + ":" + twoDigit(mmTime) + ":" + twoDigit(ss)
	c.FillRoundedRect(c.Width-86, 6, 76, 24, 6, colSurface2)
	c.DrawText(c.Width-79, 14, clock, colYellow, 1)
}

func (d *Desktop) drawOverview() {
	c := d.Canvas

	// Left Window: System Monitor
	wx, wy, ww, wh := 20, 52, 410, 510
	c.DrawWindow(wx, wy, ww, wh, "System Monitor (EL1 + MMU)", colCyan)

	// Kernel Banner + live SMP core pills
	c.DrawText(wx+16, wy+42, "GoOS "+d.Version, colCyan, 2)
	snap := smp.Snapshot()
	for cid := 0; cid < smp.MaxCores; cid++ {
		px := wx + 228 + cid*42
		py := wy + 40
		col := colSurface2
		fg := colSubtext
		if snap[cid].Online != 0 {
			col = 0x243B32
			fg = colGreen
		}
		c.FillRoundedRect(px, py, 36, 18, 4, col)
		c.DrawRect(px, py, 36, 18, fg)
		c.DrawText(px+8, py+5, "C"+u64Str(uint64(cid)), fg, 1)
	}
	c.DrawText(wx+16, wy+68, "ARM Cortex-A53 x"+u64Str(uint64(smp.OnlineCount()))+" | TinyGo Bare-Metal | 100Hz", colSubtext, 1)

	// Memory Progress Bar
	pm := mm.Stats()
	usedKB := pm.UsedPages * 4
	totalKB := pm.TotalPages * 4
	pct := 0
	if totalKB > 0 {
		pct = int((usedKB * 100) / totalKB)
	}
	c.DrawText(wx+16, wy+92, "Physical RAM (PMM): "+u64Str(usedKB/1024)+" / "+u64Str(totalKB/1024)+" MiB ("+u64Str(uint64(pct))+"%)", colText, 1)
	d.drawBar(wx+16, wy+106, ww-32, 16, pct, colTeal)

	// Kernel Heap Bar
	hp := mm.GetHeapStats()
	hpPct := 0
	if hp.TotalBytes > 0 {
		hpPct = int((hp.UsedBytes * 100) / hp.TotalBytes)
	}
	c.DrawText(wx+16, wy+132, "Kernel Heap: "+u64Str(hp.UsedBytes)+" B / "+u64Str(hp.TotalBytes/1024)+" KiB | MMU: ON", colText, 1)
	d.drawBar(wx+16, wy+146, ww-32, 14, hpPct, colMauve)

	// Context Switch Sparkline
	c.DrawText(wx+16, wy+174, "Scheduler Activity (switches="+u64Str(sched.TotalSwitches())+" irqs="+u64Str(trap.TotalIRQs())+")", colYellow, 1)
	sx, sy, sw, sh := wx+16, wy+188, ww-32, 74
	c.FillRect(sx, sy, sw, sh, 0x11111B)
	c.DrawRect(sx, sy, sw, sh, colSurface2)
	maxV := uint32(8)
	for _, v := range d.sparkHist {
		if v > maxV {
			maxV = v
		}
	}
	barW := (sw - 8) / len(d.sparkHist)
	if barW < 2 {
		barW = 2
	}
	for i := 0; i < len(d.sparkHist); i++ {
		val := d.sparkHist[(d.sparkIdx+i)%len(d.sparkHist)]
		bh := int((val * uint32(sh-10)) / maxV)
		if bh < 2 {
			bh = 2
		}
		bx := sx + 4 + i*barW
		c.FillRect(bx, sy+sh-4-bh, barW-2, bh, colCyan)
	}

	// Active Tasks Table
	c.DrawText(wx+16, wy+278, "Scheduled Kernel Tasks (pkg/sched):", colGreen, 1)
	c.FillRect(wx+16, wy+292, ww-32, 200, 0x11111B)
	c.DrawRect(wx+16, wy+292, ww-32, 200, colSurface2)
	c.DrawText(wx+24, wy+300, "TID  NAME          STATE     TICKS   SW", colYellow, 1)
	c.FillRect(wx+20, wy+312, ww-40, 1, colSurface2)

	tasks := sched.Tasks()
	ty := wy + 320
	for i := 0; i < len(tasks) && i < 12; i++ {
		t := tasks[i]
		row := padR(u64Str(uint64(t.ID)), 5) +
			padR(t.Name, 14) +
			padR(t.State.String(), 10) +
			padR(u64Str(t.TicksRun), 8) +
			u64Str(t.Switches)
		col := colText
		if t.State == sched.StateRunning {
			col = colGreen
		} else if t.Name == "desktop" {
			col = colCyan
		}
		c.DrawText(wx+24, ty, row, col, 1)
		ty += 14
	}

	// Right Top Window: Live Conway's Game of Life Preview
	rx, ry, rw, rh := 446, 52, 334, 244
	c.DrawWindow(rx, ry, rw, rh, "Game of Life (Gen "+u64Str(d.lifeGen)+")", colGreen)
	c.FillRect(rx+14, ry+40, 306, 190, 0x11111B)
	cell := 5
	for row := 0; row < lifeRows && row*cell < 185; row++ {
		for col := 0; col < lifeCols && col*cell < 300; col++ {
			if d.lifeCur[row][col] {
				c.FillRect(rx+17+col*cell, ry+43+row*cell, cell-1, cell-1, colGreen)
			}
		}
	}

	// Right Bottom Window: GoFS & Architecture Summary
	bx, by, bw, bh := 446, 312, 334, 250
	c.DrawWindow(bx, by, bw, bh, "VirtIO Storage & GoFS (/)", colMauve)
	c.DrawText(bx+16, by+42, "Mounted Filesystems:", colMauve, 1)
	c.DrawText(bx+16, by+56, "  /      GoFS (VirtIO MMIO Block)", colText, 1)
	c.DrawText(bx+16, by+70, "  /proc  procfs (live kernel telemetry)", colText, 1)

	c.DrawText(bx+16, by+94, "Root Directory (/):", colYellow, 1)
	if entries, err := vfs.List("/"); err == nil {
		ey := by + 110
		for i := 0; i < len(entries) && i < 6; i++ {
			e := entries[i]
			tag := "[FILE] "
			col := colText
			if e.Type == vfs.TypeDir {
				tag = "[DIR]  "
				col = colCyan
			}
			c.DrawText(bx+20, ey, tag+e.Name, col, 1)
			ey += 14
		}
	}

	c.FillRoundedRect(bx+14, by+202, bw-28, 34, 6, colSurface2)
	c.DrawText(bx+24, by+210, "Press [2] to play Snake!", colPeach, 1)
	c.DrawText(bx+24, by+222, "Press [3] for Full Life | [4] Files", colSubtext, 1)
}

func (d *Desktop) drawBar(x, y, w, h, pct int, color uint32) {
	c := d.Canvas
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	c.FillRoundedRect(x, y, w, h, 4, 0x11111B)
	fillW := (w * pct) / 100
	if fillW < 6 && pct > 0 {
		fillW = 6
	}
	if fillW > 0 {
		c.FillRoundedRect(x, y, fillW, h, 4, color)
	}
	c.DrawRect(x, y, w, h, colSurface2)
}

// --- App 2: Playable Snake ---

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

func (d *Desktop) drawSnake() {
	c := d.Canvas
	wx, wy, ww, wh := 50, 48, 700, 518
	c.DrawWindow(wx, wy, ww, wh, "GoOS Snake  (WASD / Arrows to move, R to restart)", colGreen)

	// Score header
	c.DrawText(wx+20, wy+42, "SCORE: "+u64Str(uint64(d.snakeScore)), colGreen, 2)
	c.DrawText(wx+240, wy+42, "BEST: "+u64Str(uint64(d.snakeBest)), colYellow, 2)
	c.DrawText(wx+460, wy+48, "LEN: "+u64Str(uint64(d.snakeLen)), colCyan, 1)

	// Playfield
	cell := 22
	gx := wx + (ww-snakeCols*cell)/2
	gy := wy + 74
	gw := snakeCols * cell
	gh := snakeRows * cell

	c.FillRect(gx, gy, gw, gh, 0x11111B)
	c.DrawRect(gx-1, gy-1, gw+2, gh+2, colCyan)

	// Subtle checkerboard
	for row := 0; row < snakeRows; row++ {
		for col := 0; col < snakeCols; col++ {
			if (row+col)%2 == 0 {
				c.FillRect(gx+col*cell, gy+row*cell, cell, cell, 0x151726)
			}
		}
	}

	// Draw food apple
	fcx := gx + d.snakeFood.x*cell + cell/2
	fcy := gy + d.snakeFood.y*cell + cell/2
	c.FillCircle(fcx, fcy, cell/2-3, colRed)
	c.FillCircle(fcx-2, fcy-2, 2, colYellow)

	// Draw snake segments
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
		c.FillRectAlpha(gx+150, gy+150, 360, 100, 0x11111B, 220)
		c.DrawRect(gx+150, gy+150, 360, 100, colRed)
		c.DrawText(gx+240, gy+174, "GAME OVER!", colRed, 2)
		c.DrawText(gx+205, gy+212, "Press R or Space to play again", colText, 1)
	}
}

// --- App 3: Conway's Game of Life ---

func (d *Desktop) clearLife() {
	for r := 0; r < lifeRows; r++ {
		for c := 0; c < lifeCols; c++ {
			d.lifeCur[r][c] = false
		}
	}
	d.lifeGen = 0
}

func (d *Desktop) seedGliderGun() {
	d.clearLife()
	// Classic Gosper Glider Gun pattern
	coords := [][2]int{
		{5, 1}, {5, 2}, {6, 1}, {6, 2},
		{5, 11}, {6, 11}, {7, 11}, {4, 12}, {8, 12}, {3, 13}, {9, 13}, {3, 14}, {9, 14},
		{6, 15}, {4, 16}, {8, 16}, {5, 17}, {6, 17}, {7, 17}, {6, 18},
		{3, 21}, {4, 21}, {5, 21}, {3, 22}, {4, 22}, {5, 22}, {2, 23}, {6, 23},
		{1, 25}, {2, 25}, {6, 25}, {7, 25},
		{3, 35}, {4, 35}, {3, 36}, {4, 36},
	}
	for _, pt := range coords {
		r, c := pt[0]+3, pt[1]+4
		if r < lifeRows && c < lifeCols {
			d.lifeCur[r][c] = true
		}
	}
}

func (d *Desktop) seedRandomLife() {
	d.clearLife()
	for r := 0; r < lifeRows; r++ {
		for c := 0; c < lifeCols; c++ {
			d.lifeCur[r][c] = (d.nextRand() & 3) == 0
		}
	}
}

func (d *Desktop) stepLife() {
	for r := 0; r < lifeRows; r++ {
		for c := 0; c < lifeCols; c++ {
			n := 0
			for dr := -1; dr <= 1; dr++ {
				for dc := -1; dc <= 1; dc++ {
					if dr == 0 && dc == 0 {
						continue
					}
					rr := (r + dr + lifeRows) % lifeRows
					cc := (c + dc + lifeCols) % lifeCols
					if d.lifeCur[rr][cc] {
						n++
					}
				}
			}
			alive := d.lifeCur[r][c]
			d.lifeNext[r][c] = (alive && (n == 2 || n == 3)) || (!alive && n == 3)
		}
	}
	d.lifeCur = d.lifeNext
	d.lifeGen++
}

func (d *Desktop) drawLife() {
	c := d.Canvas
	wx, wy, ww, wh := 30, 48, 740, 518
	status := "RUNNING"
	if d.lifeStop {
		status = "PAUSED"
	}
	c.DrawWindow(wx, wy, ww, wh, "Conway's Game of Life (Gen "+u64Str(d.lifeGen)+", "+status+")", colTeal)
	c.DrawText(wx+16, wy+40, "[Space] Randomize   [G] Gosper Glider Gun   [P] Pause/Resume", colSubtext, 1)

	cell := 12
	gx := wx + (ww-lifeCols*cell)/2
	gy := wy + 60
	c.FillRect(gx, gy, lifeCols*cell, lifeRows*cell, 0x11111B)
	c.DrawRect(gx-1, gy-1, lifeCols*cell+2, lifeRows*cell+2, colSurface2)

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

// --- App 4: Files & /proc Explorer ---

func (d *Desktop) drawFiles() {
	c := d.Canvas
	wx, wy, ww, wh := 30, 48, 740, 518
	c.DrawWindow(wx, wy, ww, wh, "GoFS & /proc File Explorer  (Left/Right or Space to switch file)", colMauve)

	paths := [4]string{"/README.txt", "/etc/motd", "/proc/meminfo", "/proc/tasks"}
	tx := wx + 18
	for i := 0; i < 4; i++ {
		tw := len(paths[i])*8 + 20
		if i == d.fileTab {
			c.FillRoundedRect(tx, wy+42, tw, 24, 6, colMauve)
			c.DrawText(tx+10, wy+50, paths[i], 0x11111B, 1)
		} else {
			c.FillRoundedRect(tx, wy+42, tw, 24, 6, colSurface2)
			c.DrawText(tx+10, wy+50, paths[i], colText, 1)
		}
		tx += tw + 10
	}

	// File preview box
	px, py, pw, ph := wx+18, wy+78, ww-36, 420
	c.FillRect(px, py, pw, ph, 0x11111B)
	c.DrawRect(px, py, pw, ph, colSurface2)

	selected := paths[d.fileTab]
	data, err := vfs.ReadFile(selected)
	if err != nil {
		c.DrawText(px+16, py+16, "Error reading "+selected+": "+err.Error(), colRed, 1)
		return
	}

	c.DrawText(px+16, py+14, "File: "+selected+" ("+u64Str(uint64(len(data)))+" bytes)", colYellow, 1)
	c.FillRect(px+12, py+28, pw-24, 1, colSurface2)

	// Render text lines cleanly
	ly := py + 40
	lineStart := 0
	for i := 0; i <= len(data) && ly < py+ph-16; i++ {
		if i == len(data) || data[i] == '\n' {
			ln := string(data[lineStart:i])
			if len(ln) > 84 {
				ln = ln[:84]
			}
			c.DrawText(px+16, ly, ln, colText, 1)
			ly += 14
			lineStart = i + 1
		}
	}
}

// --- App 5: Built-in GUI Terminal ---

func (d *Desktop) drawTerminal() {
	c := d.Canvas
	wx, wy, ww, wh := 24, 46, 752, 520
	c.DrawWindow(wx, wy, ww, wh, "GoOS Terminal  (live shell mirror + VirtIO keyboard)", colCyan)

	px, py, pw, ph := wx+12, wy+38, ww-24, wh-48
	c.FillRect(px, py, pw, ph, 0x11111B)
	c.DrawRect(px, py, pw, ph, colSurface2)

	curRow, curCol := term.Snapshot(&d.termSnap)
	for r := 0; r < term.Rows; r++ {
		ry := py + 8 + r*15
		if ry+10 >= py+ph {
			break
		}
		for col := 0; col < term.Cols; col++ {
			cell := d.termSnap[r][col]
			if cell.Ch != 0 && cell.Ch != ' ' {
				c.DrawChar(px+10+col*8, ry, cell.Ch, cell.FG, 1)
			}
		}
	}

	// Blinking block cursor
	if (d.frameCount/4)%2 == 0 && curRow >= 0 && curRow < term.Rows && curCol >= 0 && curCol < term.Cols {
		cx := px + 10 + curCol*8
		cy := py + 8 + curRow*15
		c.FillRect(cx, cy, 8, 10, colTeal)
	}
}

func u64Str(v uint64) string {
	if v == 0 {
		return "0"
	}
	var buf [24]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	return string(buf[i:])
}

func twoDigit(v uint64) string {
	return string([]byte{byte('0' + (v/10)%10), byte('0' + v%10)})
}

func padR(s string, width int) string {
	for len(s) < width {
		s += " "
	}
	return s
}
