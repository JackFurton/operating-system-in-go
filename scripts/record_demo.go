//go:build ignore

// record_demo boots GoOS headlessly in QEMU with ramfb + virtio-keyboard +
// virtio-tablet, drives the serial shell, VirtIO keyboard, and VirtIO tablet
// pointer over QMP, captures frames via QMP screendump, and encodes
// palette-optimized animated GIFs.
//
// Usage:
//   go run scripts/record_demo.go [all|terminal|snake|life] [kernel.elf] [out.gif]
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type qmpConn struct {
	conn net.Conn
	r    *bufio.Reader
}

func dialQMP(sock string) (*qmpConn, error) {
	var conn net.Conn
	var err error
	for i := 0; i < 50; i++ {
		conn, err = net.Dial("unix", sock)
		if err == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err != nil {
		return nil, err
	}
	q := &qmpConn{conn: conn, r: bufio.NewReader(conn)}
	if _, err := q.r.ReadBytes('\n'); err != nil {
		conn.Close()
		return nil, err
	}
	if err := q.exec(map[string]any{"execute": "qmp_capabilities"}); err != nil {
		conn.Close()
		return nil, err
	}
	return q, nil
}

func (q *qmpConn) exec(cmd map[string]any) error {
	b, err := json.Marshal(cmd)
	if err != nil {
		return err
	}
	if _, err := q.conn.Write(append(b, '\n')); err != nil {
		return err
	}
	for {
		line, err := q.r.ReadBytes('\n')
		if err != nil {
			return err
		}
		if bytes.Contains(line, []byte(`"return"`)) || bytes.Contains(line, []byte(`"error"`)) {
			if bytes.Contains(line, []byte(`"error"`)) {
				return fmt.Errorf("qmp error: %s", strings.TrimSpace(string(line)))
			}
			return nil
		}
	}
}

func (q *qmpConn) sendKey(qcode string) error {
	return q.sendKeys(qcode)
}

func (q *qmpConn) sendKeys(qcodes ...string) error {
	keys := make([]map[string]any, 0, len(qcodes))
	for _, kc := range qcodes {
		keys = append(keys, map[string]any{"type": "qcode", "data": kc})
	}
	return q.exec(map[string]any{
		"execute": "send-key",
		"arguments": map[string]any{
			"keys": keys,
		},
	})
}

func (q *qmpConn) movePointer(x, y int) error {
	if x < 0 {
		x = 0
	}
	if x > 799 {
		x = 799
	}
	if y < 0 {
		y = 0
	}
	if y > 599 {
		y = 599
	}
	absX := (x * 32767) / 799
	absY := (y * 32767) / 599
	return q.exec(map[string]any{
		"execute": "input-send-event",
		"arguments": map[string]any{
			"events": []map[string]any{
				{"type": "abs", "data": map[string]any{"axis": "x", "value": absX}},
				{"type": "abs", "data": map[string]any{"axis": "y", "value": absY}},
			},
		},
	})
}

func (q *qmpConn) clickPointer(x, y int) error {
	if err := q.movePointer(x, y); err != nil {
		return err
	}
	time.Sleep(60 * time.Millisecond)
	if err := q.exec(map[string]any{
		"execute": "input-send-event",
		"arguments": map[string]any{
			"events": []map[string]any{
				{"type": "btn", "data": map[string]any{"down": true, "button": "left"}},
			},
		},
	}); err != nil {
		return err
	}
	time.Sleep(55 * time.Millisecond)
	return q.exec(map[string]any{
		"execute": "input-send-event",
		"arguments": map[string]any{
			"events": []map[string]any{
				{"type": "btn", "data": map[string]any{"down": false, "button": "left"}},
			},
		},
	})
}

func (q *qmpConn) screendump(path string) error {
	return q.exec(map[string]any{
		"execute":   "screendump",
		"arguments": map[string]any{"filename": path},
	})
}

func (q *qmpConn) close() {
	_ = q.exec(map[string]any{"execute": "quit"})
	_ = q.conn.Close()
}

type rawFrame struct {
	w, h  int
	rgb   []byte
	delay int // 100ths of a second
}

func loadPPM(path string, delay int) (rawFrame, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return rawFrame{}, err
	}
	i := 0
	nextToken := func() string {
		for i < len(data) {
			c := data[i]
			if c == '#' {
				for i < len(data) && data[i] != '\n' {
					i++
				}
			} else if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
				i++
			} else {
				break
			}
		}
		start := i
		for i < len(data) && data[i] != ' ' && data[i] != '\t' && data[i] != '\r' && data[i] != '\n' {
			i++
		}
		return string(data[start:i])
	}

	if magic := nextToken(); magic != "P6" {
		return rawFrame{}, fmt.Errorf("unexpected PPM magic %q", magic)
	}
	w, _ := strconv.Atoi(nextToken())
	h, _ := strconv.Atoi(nextToken())
	_ = nextToken()
	if i < len(data) {
		i++
	}
	need := w * h * 3
	if len(data)-i < need {
		return rawFrame{}, fmt.Errorf("short PPM payload: got %d need %d", len(data)-i, need)
	}
	rgb := make([]byte, need)
	copy(rgb, data[i:i+need])
	return rawFrame{w: w, h: h, rgb: rgb, delay: delay}, nil
}

// findColorCenter scans the windowed Snake playfield for an exact RGB color.
func findColorCenter(f rawFrame, r, g, b byte) (cx, cy int, ok bool) {
	var sumX, sumY, cnt int
	for y := 100; y < 515 && y < f.h; y += 2 {
		row := y * f.w * 3
		for x := 105; x < 690 && x < f.w; x += 2 {
			p := row + x*3
			if f.rgb[p] == r && f.rgb[p+1] == g && f.rgb[p+2] == b {
				sumX += x
				sumY += y
				cnt++
			}
		}
	}
	if cnt == 0 {
		return 0, 0, false
	}
	return sumX / cnt, sumY / cnt, true
}

func buildPalette(frames []rawFrame) (color.Palette, map[uint32]uint8, uint8) {
	tryShift := func(shift uint8) (color.Palette, map[uint32]uint8, bool) {
		lut := make(map[uint32]uint8, 256)
		pal := make(color.Palette, 0, 256)
		mask := uint8(0xFF << shift)
		for _, f := range frames {
			for p := 0; p < len(f.rgb); p += 3 {
				r := f.rgb[p] & mask
				g := f.rgb[p+1] & mask
				b := f.rgb[p+2] & mask
				key := uint32(r)<<16 | uint32(g)<<8 | uint32(b)
				if _, ok := lut[key]; !ok {
					if len(pal) >= 256 {
						return nil, nil, false
					}
					lut[key] = uint8(len(pal))
					pal = append(pal, color.RGBA{R: r, G: g, B: b, A: 0xFF})
				}
			}
		}
		return pal, lut, true
	}
	for shift := uint8(0); shift <= 4; shift++ {
		if pal, lut, ok := tryShift(shift); ok {
			return pal, lut, shift
		}
	}
	pal, lut, _ := tryShift(5)
	return pal, lut, 5
}

func encodeGIF(outPath string, frames []rawFrame) error {
	if len(frames) == 0 {
		return fmt.Errorf("no frames captured")
	}
	pal, lut, shift := buildPalette(frames)
	mask := uint8(0xFF << shift)
	fmt.Printf("[demo-gif] Palette: %d colors (quantShift=%d) across %d captured frames\n",
		len(pal), shift, len(frames))

	w, h := frames[0].w, frames[0].h
	anim := &gif.GIF{
		LoopCount: 0,
		Config: image.Config{
			ColorModel: pal,
			Width:      w,
			Height:     h,
		},
	}

	var prevPix []uint8
	for idx, f := range frames {
		curPix := make([]uint8, w*h)
		for i, p := 0, 0; i < w*h; i, p = i+1, p+3 {
			r := f.rgb[p] & mask
			g := f.rgb[p+1] & mask
			b := f.rgb[p+2] & mask
			curPix[i] = lut[uint32(r)<<16|uint32(g)<<8|uint32(b)]
		}

		minX, minY, maxX, maxY := 0, 0, w, h
		if idx > 0 && prevPix != nil {
			minX, minY, maxX, maxY = w, h, -1, -1
			for y := 0; y < h; y++ {
				row := y * w
				for x := 0; x < w; x++ {
					if curPix[row+x] != prevPix[row+x] {
						if x < minX {
							minX = x
						}
						if x > maxX {
							maxX = x
						}
						if y < minY {
							minY = y
						}
						if y > maxY {
							maxY = y
						}
					}
				}
			}
			if maxX < minX {
				anim.Delay[len(anim.Delay)-1] += f.delay
				continue
			}
			maxX++
			maxY++
		}

		rect := image.Rect(minX, minY, maxX, maxY)
		img := image.NewPaletted(rect, pal)
		for y := minY; y < maxY; y++ {
			srcRow := y * w
			dstRow := (y - minY) * img.Stride
			copy(img.Pix[dstRow:dstRow+(maxX-minX)], curPix[srcRow+minX:srcRow+maxX])
		}

		anim.Image = append(anim.Image, img)
		anim.Delay = append(anim.Delay, f.delay)
		anim.Disposal = append(anim.Disposal, gif.DisposalNone)
		prevPix = curPix
	}

	out, err := os.Create(outPath)
	if err != nil {
		return err
	}
	defer out.Close()
	return gif.EncodeAll(out, anim)
}

func main() {
	scene := "all"
	kernel := "build/goos.elf"
	outGIF := "docs/goos-demo.gif"

	if len(os.Args) > 1 {
		scene = os.Args[1]
	}
	if len(os.Args) > 2 {
		kernel = os.Args[2]
	}
	if len(os.Args) > 3 {
		outGIF = os.Args[3]
	}

	tmpDir, err := os.MkdirTemp("", "goos-demo-*")
	if err != nil {
		panic(err)
	}
	defer os.RemoveAll(tmpDir)

	disk := filepath.Join(tmpDir, "demo.img")
	if err := os.WriteFile(disk, make([]byte, 4*1024*1024), 0644); err != nil {
		panic(err)
	}
	sock := filepath.Join(tmpDir, "qmp.sock")
	ppm := filepath.Join(tmpDir, "frame.ppm")

	cmd := exec.Command("qemu-system-aarch64",
		"-machine", "virt",
		"-cpu", "cortex-a53",
		"-smp", "4",
		"-m", "128M",
		"-no-reboot",
		"-display", "none",
		"-global", "virtio-mmio.force-legacy=false",
		"-drive", fmt.Sprintf("if=none,file=%s,format=raw,id=hd0", disk),
		"-device", "virtio-blk-device,drive=hd0",
		"-netdev", "user,id=net0",
		"-device", "virtio-net-device,netdev=net0",
		"-device", "ramfb",
		"-device", "virtio-keyboard-device",
		"-device", "virtio-tablet-device",
		"-serial", "stdio",
		"-qmp", fmt.Sprintf("unix:%s,server,nowait", sock),
		"-kernel", kernel,
	)

	stdin, err := cmd.StdinPipe()
	if err != nil {
		panic(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		panic(err)
	}
	go io.Copy(io.Discard, stdout)

	if err := cmd.Start(); err != nil {
		panic(err)
	}
	defer func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
	}()

	qmp, err := dialQMP(sock)
	if err != nil {
		panic(err)
	}
	defer qmp.close()

	var frames []rawFrame
	capture := func(delayCs int) rawFrame {
		if err := qmp.screendump(ppm); err != nil {
			panic(err)
		}
		f, err := loadPPM(ppm, delayCs)
		if err != nil {
			panic(err)
		}
		frames = append(frames, f)
		return f
	}

	sendShell := func(line string) {
		_, _ = io.WriteString(stdin, line+"\n")
	}

	typeShell := func(line string, stepDelay time.Duration) {
		for i := 0; i < len(line); i++ {
			_, _ = io.WriteString(stdin, line[i:i+1])
			time.Sleep(stepDelay)
		}
		_, _ = io.WriteString(stdin, "\n")
	}

	// Wait for 4-core SMP boot, GoFS v2 mount, network stack, and compositing WM init.
	time.Sleep(1800 * time.Millisecond)

	switch scene {
	case "terminal":
		fmt.Println("[demo-gif] Recording focused GUI Terminal showcase...")
		_ = qmp.sendKeys("alt", "5")
		time.Sleep(180 * time.Millisecond)
		capture(50)

		cmds := []struct {
			cmd   string
			wait  time.Duration
			pause int
		}{
			{"cores", 260 * time.Millisecond, 90},
			{`/bin/ush -c "uls /bin | uwc -l"`, 420 * time.Millisecond, 95},
			{"ucat /README.txt | ugrep GoFS", 360 * time.Millisecond, 95},
			{"exec /bin/hello", 280 * time.Millisecond, 85},
			{"exec /bin/fault", 280 * time.Millisecond, 95},
			{"run /scripts/demo.gs", 320 * time.Millisecond, 115},
		}
		for _, item := range cmds {
			typeShell(item.cmd, 20*time.Millisecond)
			capture(16)
			time.Sleep(item.wait)
			capture(item.pause)
		}

	case "snake":
		fmt.Println("[demo-gif] Recording Snake with live framebuffer autopilot...")
		_ = qmp.sendKeys("alt", "2")
		time.Sleep(200 * time.Millisecond)
		curDir := "d"
		for step := 0; step < 52; step++ {
			f := capture(11)
			hx, hy, okH := findColorCenter(f, 0x94, 0xE2, 0xD5) // colTeal snake head
			fx, fy, okF := findColorCenter(f, 0xF3, 0x8B, 0xA8) // colRed apple
			if okH && okF {
				want := curDir
				dx := fx - hx
				dy := fy - hy
				abs := func(v int) int {
					if v < 0 {
						return -v
					}
					return v
				}
				if abs(dx) >= abs(dy) {
					if dx > 8 {
						if curDir != "a" {
							want = "d"
						} else if dy >= 0 {
							want = "s"
						} else {
							want = "w"
						}
					} else if dx < -8 {
						if curDir != "d" {
							want = "a"
						} else if dy >= 0 {
							want = "s"
						} else {
							want = "w"
						}
					}
				} else {
					if dy > 8 {
						if curDir != "w" {
							want = "s"
						} else if dx >= 0 {
							want = "d"
						} else {
							want = "a"
						}
					} else if dy < -8 {
						if curDir != "s" {
							want = "w"
						} else if dx >= 0 {
							want = "d"
						} else {
							want = "a"
						}
					}
				}
				if want != curDir {
					_ = qmp.sendKey(want)
					curDir = want
				}
			}
			time.Sleep(125 * time.Millisecond)
		}

	case "life":
		fmt.Println("[demo-gif] Recording Conway's Game of Life (Gosper Glider Gun + Randomize)...")
		_ = qmp.sendKeys("alt", "3")
		time.Sleep(200 * time.Millisecond)
		for i := 0; i < 28; i++ {
			capture(11)
			time.Sleep(130 * time.Millisecond)
		}
		_ = qmp.sendKey("spc")
		time.Sleep(150 * time.Millisecond)
		for i := 0; i < 20; i++ {
			capture(11)
			time.Sleep(130 * time.Millisecond)
		}

	default: // "all" — GoOS v2.0.0 compositing WM & feature tour
		fmt.Println("[demo-gif] Recording GoOS v2.0.0 full desktop tour...")

		// 1. Booted compositing WM desktop (System & Net Monitor + File Manager + Terminal + taskbar + mouse pointer)
		_ = qmp.movePointer(440, 295)
		time.Sleep(120 * time.Millisecond)
		capture(90)

		// 2. Run flagship GoOS v2.0.0 commands in the live GUI Terminal
		sendShell("cores")
		time.Sleep(320 * time.Millisecond)
		capture(110)

		sendShell(`/bin/ush -c "uls /bin | uwc -l"`)
		time.Sleep(480 * time.Millisecond)
		capture(110)

		sendShell("ucat /README.txt | ugrep GoFS")
		time.Sleep(420 * time.Millisecond)
		capture(125)

		// 3. Click 7:Web on the bottom taskbar with the live VirtIO tablet pointer,
		//    then click the 127.0.0.1/ bookmark to fetch & render GoOS's live HTTP page over loopback!
		_ = qmp.movePointer(564, 583)
		time.Sleep(120 * time.Millisecond)
		capture(28)
		_ = qmp.clickPointer(564, 583) // 7:Web taskbar button
		time.Sleep(260 * time.Millisecond)
		capture(75)

		_ = qmp.movePointer(636, 84) // "127.0.0.1/" quick bookmark in Web Browser
		time.Sleep(120 * time.Millisecond)
		capture(25)
		_ = qmp.clickPointer(636, 84)
		time.Sleep(950 * time.Millisecond)
		capture(150)

		// 4. Click 4:Files on the taskbar to preview /README.txt, then press 'e'
		//    to launch GUI Text Editor (6:Edit) tiled cleanly beside 7:Web!
		_ = qmp.clickPointer(327, 583) // 4:Files taskbar button
		time.Sleep(240 * time.Millisecond)
		capture(75)

		_ = qmp.sendKey("e") // Open previewed /README.txt in 6:Edit
		time.Sleep(260 * time.Millisecond)
		_ = qmp.movePointer(220, 140)
		time.Sleep(100 * time.Millisecond)
		capture(145)

		// 5. Brief cameo of Snake (2:Snake) in its floating window
		_ = qmp.clickPointer(169, 583) // 2:Snake taskbar button
		time.Sleep(220 * time.Millisecond)
		snakeMoves := []string{"", "s", "", "d", "", "w", "", "a", "", "d"}
		for _, mv := range snakeMoves {
			if mv != "" {
				_ = qmp.sendKey(mv)
			}
			time.Sleep(145 * time.Millisecond)
			capture(15)
		}

		// 6. Brief cameo of Conway's Game of Life (3:Life) in its floating window
		_ = qmp.clickPointer(248, 583) // 3:Life taskbar button
		time.Sleep(220 * time.Millisecond)
		for i := 0; i < 6; i++ {
			capture(15)
			time.Sleep(145 * time.Millisecond)
		}
		_ = qmp.sendKey("spc") // Randomize Life grid
		time.Sleep(150 * time.Millisecond)
		for i := 0; i < 5; i++ {
			capture(15)
			time.Sleep(145 * time.Millisecond)
		}

		// 7. Return smoothly to 7:Web + 6:Edit side-by-side hero view before looping
		_ = qmp.sendKeys("alt", "7")
		time.Sleep(200 * time.Millisecond)
		_ = qmp.movePointer(396, 265)
		time.Sleep(100 * time.Millisecond)
		capture(110)
	}

	qmp.close()
	_ = cmd.Wait()

	if err := encodeGIF(outGIF, frames); err != nil {
		panic(err)
	}
	fi, _ := os.Stat(outGIF)
	fmt.Printf("[demo-gif] Saved %s (%d KiB)\n", outGIF, fi.Size()/1024)
}
