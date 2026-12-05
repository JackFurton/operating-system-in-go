# Milestone 7: Graphical Framebuffer (`ramfb`), VirtIO Keyboard & GoOS Desktop

In Milestone 7, GoOS gets a **true-color 800x600 graphical desktop** running live as a preemptively scheduled kernel task (`desktop`) right alongside the interactive serial shell!

---

## 1. QEMU `fw_cfg` & `ramfb` Framebuffer (`pkg/fb/ramfb.go`)

QEMU's `ramfb` device lets a bare-metal OS allocate any contiguous region of RAM as a linear 32-bit `XRGB8888` framebuffer (`0x00RRGGBB`) and hand its physical address to QEMU via the **Firmware Configuration (`fw_cfg`)** MMIO DMA controller (`0x0902_0000`):

1. Read `FW_CFG_FILE_DIR` (selector `0x0019`) via big-endian `fw_cfg` DMA to locate `"etc/ramfb"` and its selector ID.
2. Allocate front and back buffers from GoOS's PMM (`mm.AllocPages(469)` each for `800 * 600 * 4 = 1,920,000` bytes).
3. Write a 28-byte big-endian `RAMFBCfg` structure (`addr`, `fourcc='XR24'`, `flags=0`, `width=800`, `height=600`, `stride=3200`) via `fw_cfg` DMA.
4. Render smoothly into the back buffer and copy atomically to the front buffer (`Present()`) for tear-free graphics!

---

## 2. VirtIO Input Keyboard Driver (`pkg/virtio/input.go`)

Reusing the exact VirtIO 1.2 MMIO split-virtqueue engine we built in Milestone 5, GoOS discovers `virtio-keyboard-device` (`DeviceID = 18`), pre-populates 16 device-writable `virtioInputEvent` buffers in `eventq`, and translates Linux `evdev` scancodes (including Shift and Arrow keys) into unified key events!

---

## 3. Double-Buffered 2D Graphics Engine & Desktop (`pkg/gfx`, `pkg/gui`)

- **`pkg/gfx/canvas.go` & `font.go`**: Clipped rectangles, alpha blending, vertical gradients, rounded cards, circles, macOS-style window frames, and a full 95-glyph 8x8 ASCII bitmap font with 1x/2x scaling.
- **`pkg/gui/desktop.go`**: Runs at ~15 FPS as a real scheduled kernel task (`desktop`) with 4 interactive workspaces:
  1. **`[1] Overview`**: Live System Monitor (PMM & Kernel Heap bars, scrolling context-switch sparkline, live `sched.Tasks()` table), live Game of Life preview, and GoFS `/` directory viewer.
  2. **`[2] Snake`**: Classic playable Snake game (`WASD` / Arrow keys, `R` to restart, score & high score).
  3. **`[3] Life`**: Full-screen Conway's Game of Life seeded with a Gosper Glider Gun (`Space` randomizes, `G` resets Glider Gun, `P` pauses).
  4. **`[4] Files`**: Interactive viewer for GoFS files (`/README.txt`, `/etc/motd`) and live `/proc` telemetry (`/proc/meminfo`, `/proc/tasks`).

![GoOS Desktop Screenshot](goos-desktop.png)

---

## Launch the Graphical Desktop on macOS

```bash
make run-gui
```

Click inside the QEMU window to use your Mac keyboard directly via `virtio-keyboard-device` (`1`–`4` or `Tab` to switch apps, `WASD`/Arrows in Snake), while your terminal simultaneously runs the GoOS interactive serial shell!
