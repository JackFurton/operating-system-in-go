# GoOS — A Bare-Metal AArch64 Operating System in Go

> *"I have no idea why I just want to see what gemini 4 is capable of"* — and to learn Go and Operating Systems from the metal up.

![GoOS Desktop running bare-metal on AArch64 QEMU](docs/goos-desktop.png)

**GoOS** is a freestanding, 64-bit ARM (**AArch64**) operating system written from scratch in **Go** (compiled to bare metal with [TinyGo](https://tinygo.org/)) and running on QEMU's `virt` machine.

No Linux kernel underneath. No C runtime. Just ~250 lines of AArch64 assembly for reset boot, EL1 exception vectors, and register context switching — and **100% pure Go** for everything else: drivers, MMU paging, preemptive scheduler, VirtIO DMA storage, persistent filesystem, interactive shell, and graphical desktop!

---

## Completed Milestones & Learning Guides

Every milestone was tracked with GitHub Milestones, Issues (`#1`–`#7`), Pull Requests (`#8`–`#14`), automated QEMU integration tests, and a dedicated Go + OS learning guide in `docs/`:

| Milestone | Status | Subsystem | Learning Guide |
| :--- | :---: | :--- | :--- |
| **M1** | Done | Bare-metal AArch64 boot, PL011 UART, zero-alloc `kfmt`, PSCI power control | [`docs/01-boot-and-uart.md`](docs/01-boot-and-uart.md) |
| **M2** | Done | EL1 Exception Vectors, GICv2 interrupt controller, ARM Generic Timer (100 Hz), UART RX IRQ | [`docs/02-exceptions-and-timer.md`](docs/02-exceptions-and-timer.md) |
| **M3** | Done | Physical Page Frame Allocator (PMM), Kernel Heap, AArch64 3-level MMU Page Tables | [`docs/03-memory-and-mmu.md`](docs/03-memory-and-mmu.md) |
| **M4** | Done | Context Switching, Preemptive Round-Robin Scheduler, Sleep/Yield, Generic `Channel[T]` IPC | [`docs/04-preemptive-scheduler.md`](docs/04-preemptive-scheduler.md) |
| **M5** | Done | VirtIO 1.2 MMIO Block Driver, VFS Interface, Persistent GoFS & `/proc` | [`docs/05-virtio-and-filesystem.md`](docs/05-virtio-and-filesystem.md) |
| **M6** | Done | Interactive Shell with line editing, history, ANSI colors & system utilities | [`docs/06-shell-and-vfs.md`](docs/06-shell-and-vfs.md) |
| **M7** | Done | Graphical Framebuffer (`ramfb`), VirtIO Keyboard, 2D Graphics Engine, Desktop & Mini Apps | [`docs/07-framebuffer-and-gui.md`](docs/07-framebuffer-and-gui.md) |

---

## Prerequisites (macOS Apple Silicon)

```bash
brew install qemu lld
brew tap tinygo-org/tools
brew install tinygo-org/tools/tinygo
```

## Quick Start

```bash
# Build kernel ELF (build/goos.elf)
make build

# Run with graphical desktop window + live serial shell simultaneously!
make run-gui

# Run headless (serial console only)
make run

# Run full automated QEMU integration + persistence test suite
make test

# Capture a fresh screenshot of the live framebuffer desktop
make screenshot
```

### Desktop Controls (`make run-gui`)
- **`1` / `2` / `3` / `4`** or **`Tab`**: Switch between **Overview**, **Snake**, **Conway's Game of Life**, and **Files Explorer**
- **Snake**: `WASD` or Arrow keys to steer, `R` to restart
- **Game of Life**: `Space` to randomize, `G` for Gosper Glider Gun, `P` to pause
- **Serial Shell**: Type `help`, `ps`, `meminfo`, `ls`, `cat /proc/tasks`, `write /notes/hi.txt hello`, `demo`, `gui`, `reboot`, or `poweroff`
