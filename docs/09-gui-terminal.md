# Milestone 9: Built-in GUI Terminal Window

Milestone 9 adds a 5th desktop view (`5:Term`) that mirrors the live kernel console into an ANSI-aware terminal emulator inside the `ramfb` framebuffer and feeds VirtIO keyboard typing directly into the GoOS shell.

## Shared console buffer (`pkg/term/term.go`)

At boot, `kernel/main.go` sets `kfmt.Sink` to write each byte to both `uart.PutChar` and `term.WriteChar`. `pkg/term` maintains a 31x86 grid of `Cell{Ch, FG}` entries:
- Parses ANSI CSI sequences (`ESC [ ... m`, `2J`, `H`) so shell prompts, directory colors, and `clear` render properly on the framebuffer.
- Handles `\r`, `\n`, `\b`, line wrap, and scrolling with IRQ-safe critical sections.
- Exposes `Snapshot(dst)` so the desktop daemon copies the grid into a pre-allocated buffer with zero per-frame allocations.

## VirtIO keyboard to shell injection

`pkg/term` also holds a 128-byte IRQ-safe keystroke ring (`PushKey` / `PopKey`). When `5:Term` is active in `pkg/gui/desktop.go`, printable ASCII, Enter, Backspace, and Up/Down arrows (translated back to `ESC [ A` / `ESC [ B` for command history) are pushed into `term.PushKey`. `pkg/shell`'s `readKey()` polls both `uart.TryReadChar()` and `term.PopKey()`, so commands can be typed in either the serial console or the graphical window. Pressing `Tab` or `Esc` leaves the terminal view and returns to desktop app switching.

![GoOS GUI Terminal Demo](demo-terminal.gif)
