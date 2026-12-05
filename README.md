# GoOS: A Bare-Metal AArch64 Operating System in Go

> *"I have no idea why I just want to see what gemini 4 is capable of"*, plus learning Go and OS internals from the metal up.

![GoOS Desktop Demo running bare-metal on AArch64 QEMU](docs/goos-demo.gif)

*Live recording captured directly from QEMU's `ramfb` framebuffer (`make demo-gif`): spawning tasks and creating `/notes` in the serial shell while driving Overview, Snake, Conway's Game of Life, and the GoFS / `/proc` File Explorer over `virtio-keyboard-device`.*

**GoOS** is a freestanding, 64-bit ARM (**AArch64**) operating system written from scratch in **Go** (compiled to bare metal with [TinyGo](https://tinygo.org/)) and running on QEMU's `virt` machine.

No Linux kernel underneath. No C runtime. Around 250 lines of AArch64 assembly handle reset boot, EL1 exception vectors, and context switching, and Go handles the rest: UART, GICv2, timer, PMM, kernel heap, MMU paging, preemptive scheduler, VirtIO DMA storage and keyboard, GoFS, `/proc`, shell, and graphical desktop.

---

## Completed Milestones & Learning Guides

Every milestone was tracked with GitHub Milestones, Issues (`#1`-`#7`), Pull Requests (`#8`-`#14`), automated QEMU integration tests, and a Go + OS learning guide in `docs/`:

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
make build       # build build/goos.elf
make run-gui     # open 800x600 QEMU desktop window + live serial shell
make run         # headless serial console
make test        # run automated QEMU integration + 2-boot persistence tests
make screenshot  # capture live ramfb desktop to docs/goos-desktop.png
make demo-gif    # record animated multi-app demo GIF to docs/goos-demo.gif
```

### Desktop Controls (`make run-gui`)
- `1`, `2`, `3`, `4`, or `Tab`: switch between **Overview**, **Snake**, **Conway's Game of Life**, and **Files**
- **Snake**: `WASD` or arrow keys to steer, `R` to restart
- **Game of Life**: `Space` to randomize, `G` for Gosper Glider Gun, `P` to pause
- **Serial Shell**: `help`, `ps`, `meminfo`, `ls`, `cat /proc/tasks`, `write /notes/hi.txt hello`, `demo`, `gui`, `reboot`, `poweroff`
