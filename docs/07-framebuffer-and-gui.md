# Milestone 7: Graphical Framebuffer (`ramfb`), VirtIO Keyboard, and Desktop

Milestone 7 adds an 800x600 32-bit graphical desktop running as a scheduled kernel task (`desktop`) concurrently with the serial shell.

## QEMU `fw_cfg` and `ramfb` (`pkg/fb/ramfb.go`)

QEMU's `ramfb` device scans out a linear `XRGB8888` (`0x00RRGGBB`) framebuffer directly from guest RAM once configured over the `fw_cfg` MMIO DMA interface (`0x0902_0000`):

1. Read `FW_CFG_FILE_DIR` (selector `0x0019`) via big-endian `fw_cfg` DMA and find `"etc/ramfb"`.
2. Allocate front and back buffers from the PMM (469 pages each for `800 * 600 * 4 = 1,920,000` bytes).
3. Write the 28-byte big-endian `RAMFBCfg` (`addr`, fourcc `0x34325258`, `flags=0`, `width=800`, `height=600`, `stride=3200`) to `etc/ramfb` via `fw_cfg` DMA.
4. Draw into the back buffer and copy to the front buffer in `Present()` to avoid tearing.

## VirtIO keyboard driver (`pkg/virtio/input.go`)

Using the VirtIO 1.2 MMIO transport from Milestone 5, GoOS finds `virtio-keyboard-device` (`DeviceID = 18`), pre-populates 16 device-writable `virtioInputEvent` buffers on `eventq`, and translates Linux `evdev` scancodes (including Shift and arrows) into key events.

## 2D graphics and desktop (`pkg/gfx`, `pkg/gui`)

`pkg/gfx` implements clipped rectangles, alpha blending, vertical gradients, rounded rects, circles, window chrome, and a 95-glyph 8x8 ASCII bitmap font with 1x/2x scaling.

`pkg/gui/desktop.go` renders at ~15 FPS with four switchable views:
1. Overview (`1`): PMM and heap bars, scrolling context-switch sparkline, live `sched.Tasks()` table, live Game of Life preview, and root directory listing.
2. Snake (`2`): `WASD` or arrow keys to move, `R` to restart, score and best score.
3. Life (`3`): 60x36 Conway's Game of Life seeded with a Gosper Glider Gun (`Space` randomizes, `G` resets Glider Gun, `P` pauses).
4. Files (`4`): viewer for `/README.txt`, `/etc/motd`, `/proc/meminfo`, and `/proc/tasks`.

![GoOS Desktop Screenshot](goos-desktop.png)

![GoOS Snake](demo-snake.gif)

![GoOS Game of Life](demo-life.gif)

## Running with a window

```bash
make run-gui
```

Click the QEMU window to send keys over `virtio-keyboard-device` (`1`..`4` or `Tab` to switch views, `WASD`/arrows in Snake) while the terminal keeps running the GoOS serial shell.
