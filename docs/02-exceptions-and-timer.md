# Milestone 2: EL1 Exceptions, GICv2 Interrupts & ARM Generic Timer

In Milestone 2, GoOS graduates from a single-shot program into a real **interrupt-driven** kernel. Instead of busy-spinning in loops, the CPU can now sleep in low power (`wfi` — Wait For Interrupt) and wake up automatically when hardware events occur:
- **Periodic timer ticks** (100 Hz = every 10 ms) from the ARM Generic Timer
- **Asynchronous keyboard input** from PL011 UART0 via an interrupt-driven ring buffer
- **Rich panic diagnostics** when synchronous CPU faults (invalid memory access, illegal instructions, etc.) occur

---

## 1. AArch64 Exception Vector Table (`kernel/arch/aarch64/vectors.S`)

Whenever an exception or hardware IRQ happens at EL1, the ARM CPU stops what it's doing, saves the interrupted program counter into `ELR_EL1` and processor state into `SPSR_EL1`, masks further interrupts, and jumps to an entry in the **Exception Vector Table** pointed to by `VBAR_EL1`.

AArch64 requires:
- `VBAR_EL1` aligned to **2048 bytes (`0x800`)**
- **16 vector slots**, each **128 bytes (`0x80`)** apart, grouped into 4 categories:
  1. Current EL with `SP_EL0`
  2. Current EL with `SP_ELx` (**EL1h** — our active kernel handlers!)
  3. Lower EL using AArch64 (for future user space)
  4. Lower EL using AArch32

### Why We Save `q0..q31` Too
In `vectors.S`, `SAVE_CONTEXT` saves all 31 general-purpose registers (`x0..x30`), `ELR_EL1`, `SPSR_EL1`, **and** all 32 128-bit NEON/FP registers (`q0..q31`). Why? Because LLVM auto-vectorizes memory copies and struct zeroing using NEON registers! Saving `q0..q31` guarantees an IRQ handler written in Go can never corrupt SIMD registers in the interrupted code (or in another preempted task in Milestone 4).

---

## 2. ARM Generic Interrupt Controller v2 (`pkg/gic/gicv2.go`)

Multiple devices share a single CPU IRQ pin. The **GICv2** arbitrates between them via two MMIO blocks on QEMU `virt`:
- **Distributor (`GICD`, `0x0800_0000`)**: Enables/disables interrupt lines, sets priorities, and routes Shared Peripheral Interrupts (SPIs) to CPU cores.
- **CPU Interface (`GICC`, `0x0801_0000`)**: Delivers the highest-priority pending interrupt to the CPU (`GICC_IAR` = Acknowledge) and marks it finished (`GICC_EOIR` = End Of Interrupt).

Key QEMU `virt` IRQ IDs:
| IRQ ID | Type | Hardware Device |
| :--- | :--- | :--- |
| `30` | PPI 14 | Non-secure EL1 Physical Timer (`CNTP_*_EL0`) |
| `33` | SPI 1 | PL011 UART0 (serial keyboard input) |
| `48..79` | SPI 16..47 | VirtIO MMIO devices (disk, keyboard, GPU) |

---

## 3. ARM Generic Timer (`pkg/timer/timer.go`)

Every AArch64 CPU has a built-in architectural counter (`CNTPCT_EL0`) ticking at a fixed frequency (`CNTFRQ_EL0` = 62.5 MHz on QEMU `virt`).
To generate a **100 Hz** periodic tick:
1. Compute `reloadCycles = freqHz / 100` (625,000 cycles = 10 ms).
2. Write `reloadCycles` to `CNTP_TVAL_EL0` (countdown timer).
3. Write `1` to `CNTP_CTL_EL0` (enable timer, unmask interrupt).
4. Enable IRQ `30` in GICv2 and unmask IRQs on the CPU (`msr daifclr, #2`).

On every IRQ 30, `timer.HandleIRQ()` immediately reloads `CNTP_TVAL_EL0`, increments `tickCount`, and invokes any registered scheduler tick hook.

---

## 4. Go Concepts Practiced Here
- **Function-value dispatch tables**: `var irqHandlers [128]func()` lets drivers register clean Go callbacks (`trap.RegisterIRQ(gic.IRQTimer, timer.HandleIRQ)`) with zero allocations or reflection.
- **Critical sections in bare-metal Go**: In `pkg/uart/pl011.go`, `TryReadChar()` uses `psci.SaveAndDisableIRQs()` / `psci.RestoreIRQs(state)` to safely read the RX ring buffer without racing against `uart.HandleIRQ()`.
- **Struct layout matching assembly**: `trap.TrapFrame` mirrors the exact byte offsets pushed by `SAVE_CONTEXT` in `vectors.S` so Go reads `frame.ELR`, `frame.SPSR`, and `frame.X[0..30]` directly from the stack pointer passed in `x0`.
