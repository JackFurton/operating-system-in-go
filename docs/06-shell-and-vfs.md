# Milestone 6: Interactive Shell & System Utilities

In Milestone 6, GoOS becomes a hands-on interactive operating system! Running as its own preemptively scheduled kernel task (`shell`), the GoOS shell lets you explore every subsystem we've built so far directly from the terminal.

---

## 1. Architecture (`pkg/shell/shell.go`)

- **Cooperative + Preemptive Task Execution**: The shell runs via `sched.Spawn("shell", sh.Run)` alongside a background `heartbeat` task and the `idle` task. While waiting for keystrokes from the interrupt-driven PL011 UART ring buffer (`uart.TryReadChar()`), the shell yields to the scheduler so background tasks keep running smoothly.
- **Line Editor & ANSI Escape Sequences**: Handles Backspace/DEL (`0x08`/`0x7F`), `Ctrl+C`, `Ctrl+L`, and ANSI arrow-key sequences (`ESC [ A` / `ESC [ B`) to cycle through a 16-command ring history buffer.
- **Working Directory & VFS Integration**: Tracks `cwd` and resolves relative paths against `vfs.CleanPath(...)`, letting you `cd /proc` and `cat tasks` or `cd /etc` and `cat motd` just like Unix!

---

## 2. Try These Commands in `make run`

```
goos:/> uname
goos:/> meminfo
goos:/> ps
goos:/> ls /proc
goos:/> cat /proc/tasks
goos:/> mkdir /notes
goos:/> write /notes/diary.txt Built an AArch64 OS in Go!
goos:/> cat /notes/diary.txt
goos:/> hexdump /notes/diary.txt
goos:/> spawn worker1
goos:/> ps
goos:/> demo
goos:/> poweroff
```

When you run `make run` again, `/notes/diary.txt` is still right there on your VirtIO `build/disk.img`!
