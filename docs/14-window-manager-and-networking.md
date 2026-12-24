# Milestone 16: Compositing Window Manager, Editors, GoScript v2 & RFC-793 Networking

Milestone 16 completes GoOS v2.0.0 with a mouse-driven compositing Window Manager over `ramfb` and `virtio-tablet`, 7 desktop apps (including a GUI Text Editor and an async GUI Web Browser), a full-screen `nano` TUI editor, GoScript v2, and a full RFC-793 TCP, UDP, DNS, and `127.0.0.1` loopback network stack.

---

## Compositing Window Manager & Pointer Input (`pkg/gui/wm.go`, `desktop.go`, `pkg/virtio/input.go`, `pkg/gfx/cursor.go`)

### `virtio-tablet` pointer & software cursor

`virtio.InitKeyboard()` discovers both `virtio-keyboard-device` and `virtio-tablet-device` (`DeviceID = 18`). For the pointer device, `input.go` queries `VIRTIO_INPUT_CFG_ABS_INFO` to scale absolute `EV_ABS` coordinates cleanly to the `800×600` framebuffer, tracks `BTN_LEFT`/`BTN_RIGHT`/`BTN_MIDDLE` pressed/released edges and `REL_WHEEL` scroll ticks, and tracks keyboard `Shift`/`Ctrl`/`Alt` modifiers. `gfx.Canvas.DrawCursor` draws a crisp 12×18 outlined arrow cursor with a soft drop shadow at the pointer hotspot.

### Dirty-rectangle compositor & zero-heap-churn desktop

The entire `Desktop` struct and per-app states live in static `.bss` so interactive rendering produces zero Go-heap churn:
- **Z-order & chrome**: 7 overlapping windows with titlebars, minimize/close buttons, click-to-focus, titlebar drag-to-move (clamped above the 34 px taskbar), a bottom taskbar with live 4-core/RAM/clock status, and a clickable **GoOS** Start/Launcher popup menu.
- **Dirty-rect pipeline**: every mutation (cursor move, window drag, terminal output, clock tick) expands a single dirty bounding box via `markDirtyRect`. `compositeDirty()` clips the canvas to that box, blits only that slice of the cached wallpaper (`BlitWallpaperRect`), redraws only overlapping open windows clipped to `intersection(dirtyRect, clientRect)`, draws the cursor on top, and flushes only the dirty region to `ramfb` via `PresentRect`. Idle frames redraw zero pixels.

---

## The 7 Desktop Apps (`pkg/gui/apps.go`, `editor_app.go`, `browser_app.go`, `pkg/term/term.go`)

Switch apps by clicking the taskbar or **GoOS** launcher menu, or pressing **`1`–`7`** (`Alt+1`–`7` when a text window is focused; `Tab` cycles focus):

| Key | App | Highlights |
| :---: | :--- | :--- |
| **`1`** | `1:Sys` — System & Net Monitor | 4-core SMP status badges, PMM & Heap usage bars, NIC `10.0.2.15` / HTTP `:80` counters, scheduler context-switch sparkline, and live task table |
| **`2`** | `2:Snake` — GoOS Snake | Classic arcade Snake with score/best tracking |
| **`3`** | `3:Life` — Conway's Game of Life | Interactive cellular automaton seeded with a Gosper Glider Gun |
| **`4`** | `4:Files` — File Manager (VFS) | Clickable directory browser across `/`, `/proc`, and `/dev` with scrollable text preview and a one-click **`[Edit]`** button that opens files directly in `6:Edit` |
| **`5`** | `5:Term` — GoOS Terminal | 86×31 VT/ANSI terminal (`pkg/term/term.go`) backed by a 256-row static ring scrollback buffer (wheel/scrollbar/PgUp-PgDn) plus a dedicated `CSI ?1049h`/`l` alternate screen buffer for full-screen TUI apps like `nano` |
| **`6`** | `6:Edit` — GoOS Text Editor | Multi-line GUI editor (`256×128` static BSS buffer) with line-number gutter, dirty `*` marker, vertical scrollbar, toolbar **Save**/**New**, and `Ctrl-S`/`Ctrl-N` shortcuts synced straight to GoFS v2 |
| **`7`** | `7:Web` — GoOS Web Browser | Editable URL bar, back/forward history, quick bookmarks (`about:status`, `file:///README.txt`, `http://127.0.0.1/`, `/api/status`), and lightweight HTML/text rendering |

### Non-blocking async HTTP fetch in `7:Web`

Because network I/O can block for seconds, `browser_app.go` never calls `net.HTTPGet` on the compositor task. Navigating to an `http://` URL bumps a request generation counter (`reqGen`) and wakes a background worker task (`webFetchWorker`) that fetches the URL and writes the response into static BSS `respBody` under `fetchLock`. The compositor polls `fetchDone` during its 16 ms tick loop and renders the page only if `respGen == reqGen`, keeping window dragging, mouse motion, and typing responsive during fetches.

---

## Full-Screen `nano` TUI Editor & GoScript v2 (`pkg/shell/editor.go`, `pkg/script/script.go`)

### `nano` TUI editor

Running `nano <file>` (or `edit --tui <file>`) switches the terminal into its VT100 alternate screen (`\x1b[?1049h`), renders a 24×80 full-screen editor over a static BSS 512×256 line buffer, and restores the shell screen cleanly on exit (`\x1b[?1049l`). Supported shortcuts:
- `Ctrl-S` / `Ctrl-O`: save to GoFS
- `Ctrl-X`: exit (prompts to save/discard/cancel when modified)
- `Ctrl-K` / `Ctrl-U`: cut and paste whole lines
- `Ctrl-F` / `Ctrl-W`: search forward; `Ctrl-G`: help; `Ctrl-C`: cursor position; arrows / `Home` / `End` / `PgUp` / `PgDn`

The original line-oriented `edit <file>` remains available (`:p`, `:d`, `:i`, `:r`, `:c`, `:w`, `:wq`, `:q`) for serial/scripted use.

### GoScript v2

`pkg/script/script.go` upgrades GoScript into a compact typed language with pre-allocated parser/call stacks (zero heap churn in tight loops):
- **Types & operators**: 64-bit signed integers and strings (`+` concatenation), `||`, `&&`, `!`, `==`, `!=`, `<`, `<=`, `>`, `>=`, `+`, `-`, `*`, `/`, `%`, unary `+/-`.
- **Control flow & functions**: `if`/`elif`/`else`/`end`, `while`, `repeat`, `break`, `continue`, `sleep`, and `fn name(a, b) ... return ... end` with local scopes and recursion.
- **Built-ins**: `len`, `substr`, `str`, `int`, `argc`, `argv`, `readfile`, `writefile`, `exists`, `uptime`, `httpget`, `dns`.

---

## RFC-793 TCP, UDP, DNS & `127.0.0.1` Loopback Stack (`pkg/net/`)

The bare-metal pure-Go network stack now supports full outbound and inbound networking over QEMU SLIRP (`10.0.2.15/24`, gateway `10.0.2.2`, DNS `10.0.2.3`) as well as in-kernel loopback:
- **Segmented RFC-793 TCP (`pkg/net/tcp.go`)**: 24 connection slots in BSS, each with 16 KiB RX/TX ring buffers, full state machine (`CLOSED`, `SYN_SENT`, `SYN_RCVD`, `ESTABLISHED`, `FIN_WAIT_1`, `FIN_WAIT_2`, `CLOSE_WAIT`, `LAST_ACK`, `TIME_WAIT`), MSS 1460 segmentation, exponential-backoff retransmission (`250 ms` to `4000 ms`, up to 6 retries), and outbound `DialTCP`.
- **UDP & RFC-1035 DNS (`pkg/net/udp.go`, `dns.go`)**: 8 UDP socket slots (`UDPExchange`) powering an RFC-1035 DNS A-record resolver against `10.0.2.3:53` (with `localhost` resolved directly to `127.0.0.1`), exposed via shell `nslookup` and `SYS_DNS_RESOLVE`.
- **In-kernel `127.0.0.1` loopback (`pkg/net/stack.go`)**: packets addressed to `127.0.0.0/8` or `10.0.2.15` bypass VirtIO-Net and enqueue into a 32-frame BSS ring (`loRing`), immediately waking `netd` via `Dev.WakeRX()`. This allows GoOS's own `curl`, `/bin/httpget`, `/bin/netcat`, GoScript `httpget()`, and the `7:Web` browser to query GoOS's built-in HTTP server directly on `http://127.0.0.1/`.
- **HTTP client & server (`pkg/net/http.go`)**: `HTTPGet` implements HTTP/1.1 with `Content-Length` and chunked transfer decoding (up to 256 KiB); the built-in server on port `:80` (forwarded to `http://127.0.0.1:18080` on the host) serves `/` (live HTML dashboard), `/api/status` (JSON telemetry), `/api/diagnostics` (multi-segment TCP report), and any readable VFS or `/proc` path.

Try it inside GoOS:

```sh
curl http://127.0.0.1/api/status
curl http://127.0.0.1/api/diagnostics | wc -l
netcat 127.0.0.1 80 "GET /proc/meminfo HTTP/1.0\r\n\r\n"
nano /notes.txt
```
