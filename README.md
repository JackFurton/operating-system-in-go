# GoOS: A Bare-Metal AArch64 Operating System in Go

> *"I have no idea why I just want to see what gemini 4 is capable of"*, plus learning Go and OS internals from the metal up.

![GoOS v1.0.0 Desktop Demo running bare-metal on AArch64 QEMU](docs/goos-demo.gif)

*Live recording captured directly from QEMU's `ramfb` framebuffer (`make demo-gif`): 4-core SMP Overview (`C0`..`C3`), built-in GUI Terminal running `cores bench`, EL0 `/bin/hello`, EL0 `/bin/fault` MMU isolation, and GoScript `/scripts/demo.gs`, followed by playable Snake, Conway's Game of Life, and the GoFS / `/proc` File Explorer.*

**GoOS** is a freestanding, 64-bit ARM (**AArch64**) operating system written from scratch in **Go** (compiled to bare metal with [TinyGo](https://tinygo.org/)) and running on QEMU's `virt` machine across 4 Cortex-A53 cores.

No Linux kernel underneath. No C runtime. Around 470 lines of AArch64 assembly handle reset boot, EL1/EL0 exception vectors, context switching, EL0 transitions, and SMP secondary core bring-up + `ldaxr`/`stlxr` spinlocks. Go handles everything else: UART, GICv2, timer, PMM, kernel heap, MMU paging, preemptive scheduler, ELF64 loader, VirtIO block/net/keyboard drivers, TCP/IP + HTTP server, GoFS, `/proc`, shell, editor, scripting interpreter, and framebuffer desktop.

---

## Feature Demos

| Built-in GUI Terminal (SMP + EL0 + ICMP + GoScript) | Playable Snake (VirtIO Keyboard) | Conway's Game of Life (Gosper Glider Gun) |
| :---: | :---: | :---: |
| ![GoOS GUI Terminal](docs/demo-terminal.gif) | ![GoOS Snake](docs/demo-snake.gif) | ![GoOS Game of Life](docs/demo-life.gif) |

---

## Completed Milestones & Learning Guides

Every milestone was tracked with GitHub Milestones, Issues (`#1`-`#7`, `#17`-`#21`), Pull Requests, automated QEMU integration tests, and a Go + OS learning guide in `docs/`:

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

---

## Prerequisites (macOS Apple Silicon)

```bash
brew install qemu lld
brew tap tinygo-org/tools
brew install tinygo-org/tools/tinygo
```

## Quick Start

```bash
make build       # compile EL0 user ELFs + AArch64 assembly + TinyGo kernel
make run         # headless serial console + live HTTP server at http://127.0.0.1:18080
make run-gui     # open 800x600 QEMU desktop window + live serial shell
make test        # run full automated QEMU test suite (SMP + EL0 + HTTP + persistence)
make screenshot  # capture live ramfb desktop to docs/goos-desktop.png
make demo-gif    # record animated multi-app demo GIF to docs/goos-demo.gif
```

### Highlight Commands
- **SMP & System**: `uname`, `uptime`, `meminfo`, `ps`, `cores bench`, `demo`
- **EL0 Userspace**: `ls /bin`, `exec /bin/hello`, `exec /bin/fib`, `exec /bin/fault`
- **Networking**: `ifconfig`, `ping 10.0.2.2` (and from your Mac: `curl http://127.0.0.1:18080/api/status`)
- **Files, Editor & Scripts**: `ls`, `cat /proc/cpuinfo`, `edit /scripts/my.gs`, `run /scripts/demo.gs`, `calc (10 + 5) * 3 - 7`
- **Desktop (`make run-gui`)**: `1` Overview, `2` Snake, `3` Life, `4` Files, `5` Terminal (`Tab` / `Esc` to switch)
