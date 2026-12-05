# Milestone 6: Interactive Shell and System Utilities

Milestone 6 adds an interactive serial shell running as a scheduled kernel task (`shell`) alongside the background `heartbeat`, `desktop`, and `idle` tasks.

## Architecture (`pkg/shell/shell.go`)

The shell runs via `sched.Spawn("shell", sh.Run)`. When no byte is ready in the interrupt-driven PL011 UART ring buffer (`uart.TryReadChar()`), it calls `sched.Yield()` so other tasks run without stalling.

Input handling supports Backspace/DEL (`0x08`/`0x7F`), `Ctrl+C`, `Ctrl+L`, and ANSI up/down arrow sequences (`ESC [ A` and `ESC [ B`) over a 16-entry history ring. Working directory state (`cwd`) resolves relative paths through `vfs.CleanPath`, so `cd /proc` and `cat tasks` work the same way as regular files on GoFS.

## Example session (`make run`)

```
goos:/> uname
goos:/> meminfo
goos:/> ps
goos:/> ls /proc
goos:/> cat /proc/tasks
goos:/> mkdir /notes
goos:/> write /notes/diary.txt Built an AArch64 OS in Go
goos:/> cat /notes/diary.txt
goos:/> hexdump /notes/diary.txt
goos:/> spawn worker1
goos:/> ps
goos:/> demo
goos:/> poweroff
```

Files written under `/` persist in `build/disk.img` across reboots.
