# GoOS: A Bare-Metal AArch64 Operating System in Go

> "I have no idea why I just want to see what gemini 4 is capable of", plus learning Go and OS internals from the metal up.

![GoOS Desktop running bare-metal on AArch64 QEMU](docs/goos-desktop.png)

GoOS is a freestanding 64-bit ARM (AArch64) operating system written in Go, compiled with TinyGo, and booted on QEMU's `virt` machine. There is no Linux kernel or C runtime underneath: ~250 lines of AArch64 assembly handle reset boot, EL1 exception vectors, and context switching, and Go handles the rest (UART, GICv2, timer, PMM, kernel heap, MMU, preemptive scheduler, VirtIO block and keyboard drivers, GoFS, `/proc`, shell, and framebuffer desktop).

## Milestones and learning guides

Tracked across issues #1 to #7 and PRs #8 to #14:

- M1: Boot, PL011 UART, zero-alloc `kfmt`, PSCI power control (`docs/01-boot-and-uart.md`)
- M2: EL1 exception vectors, GICv2, 100 Hz ARM Generic Timer, UART RX IRQ (`docs/02-exceptions-and-timer.md`)
- M3: Bitmap PMM, coalescing kernel heap, 3-level AArch64 MMU page tables (`docs/03-memory-and-mmu.md`)
- M4: Context switch, preemptive round-robin scheduler, generic `Channel[T]` IPC (`docs/04-preemptive-scheduler.md`)
- M5: VirtIO 1.2 MMIO block driver, VFS, persistent GoFS, `/proc` (`docs/05-virtio-and-filesystem.md`)
- M6: Interactive shell with line editing, history, and system utilities (`docs/06-shell-and-vfs.md`)
- M7: `ramfb` 800x600 framebuffer, VirtIO keyboard, 2D graphics engine, desktop and apps (`docs/07-framebuffer-and-gui.md`)

## Prerequisites (macOS Apple Silicon)

```bash
brew install qemu lld
brew tap tinygo-org/tools
brew install tinygo-org/tools/tinygo
```

## Quick start

```bash
make build       # build build/goos.elf
make run-gui     # open 800x600 QEMU desktop window + serial shell
make run         # headless serial console
make test        # run QEMU integration + 2-boot disk persistence tests
make screenshot  # capture live ramfb output to docs/goos-desktop.png
```

## Desktop controls (`make run-gui`)

- `1`, `2`, `3`, `4`, or `Tab`: switch between Overview, Snake, Game of Life, and Files
- Snake: `WASD` or arrow keys to steer, `R` to restart
- Game of Life: `Space` to randomize, `G` for Gosper Glider Gun, `P` to pause
- Serial shell: `help`, `ps`, `meminfo`, `ls`, `cat /proc/tasks`, `write /notes/hi.txt hello`, `demo`, `gui`, `reboot`, `poweroff`
