# GoOS: A Bare-Metal AArch64 Operating System in Go

> *"I have no idea why I just want to see what gemini 4 is capable of"*, plus learning Go and OS internals from the metal up.

![GoOS v2.0.0 Desktop Demo running bare-metal on AArch64 QEMU](docs/goos-demo.gif)

*Live recording captured directly from QEMU's `ramfb` framebuffer (`make demo-gif`): GoOS v2.0.0 compositing Window Manager with `virtio-tablet` mouse cursor, 4-core SMP System & Net Monitor, clickable VFS File Manager, GUI Terminal running EL0 pipelines & `/bin/ush`, GUI Text Editor (`6:Edit`), async GUI Web Browser (`7:Web`), Snake, and Conway's Game of Life.*

**GoOS v2.0.0** is a freestanding, 64-bit ARM (**AArch64**) operating system written from scratch in **Go** (compiled to bare metal with [TinyGo](https://tinygo.org/)) and running on QEMU's `virt` machine across 4 Cortex-A53 cores.

No Linux kernel underneath. No C runtime. Around 945 lines of AArch64 assembly (`kernel/arch/aarch64/*.S`) handle reset boot, EL1/EL0 exception vectors, context switching, `TTBR0_EL1` address-space switching, EL0 transitions, and SMP secondary core bring-up + `ldaxr`/`stlxr` spinlocks. Pure Go handles everything else: PL011 UART, GICv2 (with secondary `GICC` & SGI IPIs), ARM Generic Timer, PMM, expandable SMP Go runtime heap, 3-level MMU paging, 4-core preemptive SMP scheduler, ELF64 loader with 29 POSIX/networking syscalls, interrupt-driven VirtIO block/net/keyboard/tablet drivers, RFC-793 TCP/UDP/DNS/`127.0.0.1` loopback + HTTP stack, GoFS v2, `/proc`, `/dev`, streaming pipes, composable shell, `nano` TUI editor, GoScript v2, and a 7-app compositing desktop.

---

## Feature Demos

| Built-in GUI Terminal (SMP + EL0 + Net + GoScript) | Playable Snake (VirtIO Keyboard) | Conway's Game of Life (Gosper Glider Gun) |
| :---: | :---: | :---: |
| ![GoOS GUI Terminal](docs/demo-terminal.gif) | ![GoOS Snake](docs/demo-snake.gif) | ![GoOS Game of Life](docs/demo-life.gif) |

---

## Completed Milestones & Learning Guides

Every milestone includes automated QEMU integration tests (`scripts/test_qemu.sh`) and a concise Go + OS learning guide in `docs/`:

| Milestone | Status | Subsystem | Learning Guide |
| :--- | :---: | :--- | :--- |
| **M1** | Done | Bare-metal AArch64 boot, PL011 UART, zero-alloc `kfmt`, PSCI power control | [`docs/01-boot-and-uart.md`](docs/01-boot-and-uart.md) |
| **M2** | Done | EL1 Exception Vectors, GICv2 interrupt controller, ARM Generic Timer (100 Hz), UART RX IRQ | [`docs/02-exceptions-and-timer.md`](docs/02-exceptions-and-timer.md) |
| **M3** | Done | Physical Page Frame Allocator (PMM), Kernel Heap, AArch64 3-level MMU Page Tables | [`docs/03-memory-and-mmu.md`](docs/03-memory-and-mmu.md) |
| **M4** | Done | Context Switching, Preemptive Round-Robin Scheduler, Sleep/Yield, Generic `Channel[T]` IPC | [`docs/04-preemptive-scheduler.md`](docs/04-preemptive-scheduler.md) |
| **M5** | Done | VirtIO 1.2 MMIO Block Driver, VFS Interface, Persistent GoFS & `/proc` | [`docs/05-virtio-and-filesystem.md`](docs/05-virtio-and-filesystem.md) |
| **M6** | Done | Interactive Shell with line editing, history, ANSI colors & system utilities | [`docs/06-shell-and-vfs.md`](docs/06-shell-and-vfs.md) |
| **M7** | Done | Graphical Framebuffer (`ramfb`), VirtIO Keyboard, 2D Graphics Engine, Desktop & Mini Apps | [`docs/07-framebuffer-and-gui.md`](docs/07-framebuffer-and-gui.md) |
| **M8** | Done | Unprivileged EL0 Userspace, `SVC #0` Syscall ABI & ELF64 Loader (`/bin/hello`, `/bin/fib`, `/bin/fault`) | [`docs/08-userspace-and-elf.md`](docs/08-userspace-and-elf.md) |
| **M9** | Done | Built-in GUI Terminal Window (`5:Term`) with ANSI colors & VirtIO keyboard shell injection | [`docs/09-gui-terminal.md`](docs/09-gui-terminal.md) |
| **M10** | Done | VirtIO-Net Driver & Pure-Go Ethernet/ARP/IPv4/ICMP/TCP + HTTP/1.0 Server (`:80` -> `localhost:18080`) | [`docs/10-networking-and-http.md`](docs/10-networking-and-http.md) |
| **M11** | Done | 4-Core SMP Bring-Up via PSCI `CPU_ON`, ARMv8 `ldaxr`/`stlxr` Spinlocks & Parallel Prime Bench | [`docs/11-smp-multicore.md`](docs/11-smp-multicore.md) |
| **M12** | Done | In-OS File Editor (`edit`), GoScript Interpreter (`run`, `calc`) & GoOS v1.0.0 | [`docs/12-editor-and-scripting.md`](docs/12-editor-and-scripting.md) |
| **M13** | Done | GoFS v2 (256 inodes, single-indirect >4 MiB files, PMM LRU block cache, 4K VirtIO-blk + Flush), streaming FD/pipe VFS, `/dev`, and composable shell (`\|`, `>`, `>>`, `<`, `$PATH`, tab-complete) | [`docs/13-smp-posix-and-ush.md`](docs/13-smp-posix-and-ush.md) |
| **M14** | Done | True 4-core SMP task scheduling, GICv2 secondary `GICC`/SGI IPIs, expandable PMM-backed SMP Go heap, and interrupt-driven VirtIO waitqueues | [`docs/13-smp-posix-and-ush.md`](docs/13-smp-posix-and-ush.md) |
| **M15** | Done | Per-process `TTBR0_EL1` POSIX EL0 userspace (29 syscalls, FD tables, `cwd`, TCP/UDP sockets), interactive EL0 shell `/bin/ush`, `/bin/netcat`, and `/bin/{ucat,uls,uwc,ugrep,sysinfo,httpget,proctest}` | [`docs/13-smp-posix-and-ush.md`](docs/13-smp-posix-and-ush.md) |
| **M16** | Done | Compositing Window Manager with `virtio-tablet` mouse pointer, dirty-rect rendering, clickable File Manager, Terminal scrollback, GUI Text Editor (`6:Edit`), async GUI Web Browser (`7:Web`), full-screen `nano` TUI editor, GoScript v2, and RFC-793 TCP/UDP/DNS/`127.0.0.1` loopback stack | [`docs/14-window-manager-and-networking.md`](docs/14-window-manager-and-networking.md) |

---

## Prerequisites (macOS Apple Silicon)

```bash
brew install qemu lld
brew tap tinygo-org/tools
brew install tinygo-org/tools/tinygo
```

## Quick Start

```bash
make build       # compile 12 EL0 user ELFs + AArch64 assembly + TinyGo kernel
make run         # headless serial console + live HTTP server at http://127.0.0.1:18080
make run-gui     # open 800x600 QEMU compositing desktop (mouse + keyboard) + serial shell
make test        # run full automated QEMU test suite (SMP + EL0 + ush + HTTP/loopback + persistence)
make screenshot  # capture live ramfb desktop to docs/goos-desktop.png
make demo-gif    # record animated multi-app demo GIF to docs/goos-demo.gif
```

### Highlight Commands (GoOS v2.0.0)

- **Pipelines, `$PATH` & EL0 Utilities**:
  - `ucat /README.txt | uwc -l` — stream a GoFS v2 file through two isolated EL0 processes over a kernel pipe
  - `uls /bin` — list all 12 compiled AArch64 EL0 binaries (`hello`, `fib`, `fault`, `ucat`, `uls`, `uwc`, `ugrep`, `sysinfo`, `httpget`, `proctest`, `ush`, `netcat`)
  - `ugrep -n GoOS /README.txt` | `sysinfo` | `proctest` | `exec /bin/fault` (verifies EL0 MMU isolation)
- **Interactive EL0 Userspace Shell (`/bin/ush`)**:
  - `/bin/ush` — drop into the pure unprivileged EL0 shell (`ush:/>`) with `cd`, `pwd`, `echo`, pipes (`|`), redirection (`<`, `>`, `>>`), `;`/`&&`, quotes, `$PWD`/`$PATH`/`$?`, and `Ctrl-C`/`Ctrl-D`
  - `/bin/ush -c "ucat /README.txt | ugrep GoOS | uwc -l"` — one-shot EL0 pipeline via `sys_pipe` + `sys_dup2` + `sys_spawn` + `sys_waitpid`
- **Networking, Loopback & POSIX Sockets**:
  - `curl http://127.0.0.1/` and `curl http://127.0.0.1/api/status` — hit GoOS's own HTTP server over the in-kernel `127.0.0.1` loopback ring
  - `netcat 127.0.0.1 80 "GET /proc/version HTTP/1.0\r\n\r\n"` — EL0 `AF_INET` TCP/UDP (`-u`) socket client (`sys_socket`/`sys_connect`/`sys_read`/`sys_write`)
  - `httpget http://127.0.0.1/api/diagnostics` | `nslookup example.com` | `ping 10.0.2.2` | `ifconfig`
  - From your Mac host while QEMU is running: `curl http://127.0.0.1:18080/api/status`
- **4-Core SMP & Kernel Telemetry**:
  - `cores bench` — parallel prime sieve across all 4 Cortex-A53 cores via SMP scheduler tasks + GICv2 SGI IPIs
  - `meminfo` (shows PMM, kernel heap, and expandable SMP Go heap chunks), `ps`, `uname`, `uptime`, `cat /proc/cpuinfo`
- **Editors & GoScript v2**:
  - `nano /notes.txt` — full-screen VT100 alternate-screen TUI editor (`^S` save, `^X` exit, `^K`/`^U` cut/paste, `^F` find, `^G` help)
  - `edit /scripts/my.gs` | `run /scripts/demo.gs` | `calc (10 + 5) * 3 - 7`
- **Compositing Desktop (`make run-gui`)**:
  - Click the **GoOS** Start button, drag window titlebars, scroll with the mouse wheel, or press **`1`–`7`** (`Alt+1`–`7` when typing in Terminal/Editor/Browser; `Tab` to cycle focus):
    - **`1` Sys** (`1:Sys`) — 4-core SMP, PMM/Heap bars, NIC/HTTP counters, scheduler sparkline, live task table
    - **`2` Snake** (`2:Snake`) — Playable arcade Snake
    - **`3` Life** (`3:Life`) — Conway's Game of Life (Gosper Glider Gun)
    - **`4` Files** (`4:Files`) — Clickable VFS File Manager (`/`, `/proc`, `/dev`) with preview and one-click `[Edit]` launch
    - **`5` Term** (`5:Term`) — 86×31 ANSI GUI Terminal with 256-line scrollback & alt-screen TUI support
    - **`6` Edit** (`6:Edit`) — GUI Text Editor (`Ctrl-S` save, `Ctrl-N` new) backed by GoFS v2
    - **`7` Web** (`7:Web`) — Async GUI Web Browser (`about:status`, `file:///README.txt`, `http://127.0.0.1/`, `/api/status`)
