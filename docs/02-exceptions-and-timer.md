# Milestone 2: EL1 Exceptions, GICv2 Interrupts, and ARM Generic Timer

Milestone 2 moves GoOS from polling to hardware interrupts. The CPU can sleep with `wfi` (Wait For Interrupt) and wake up on 100 Hz timer ticks, PL011 UART receive interrupts, or synchronous CPU faults.

## EL1 exception vector table (`kernel/arch/aarch64/vectors.S`)

On an exception or IRQ at EL1, the CPU saves the interrupted PC into `ELR_EL1` and processor state into `SPSR_EL1`, masks further interrupts, and jumps into the vector table pointed to by `VBAR_EL1`.

AArch64 requires `VBAR_EL1` aligned to 2048 bytes (`0x800`), with 16 slots spaced 128 bytes (`0x80`) apart:
1. Current EL with `SP_EL0`
2. Current EL with `SP_ELx` (EL1h, our active kernel handlers)
3. Lower EL using AArch64
4. Lower EL using AArch32

`SAVE_CONTEXT` saves `x0..x30`, `ELR_EL1`, `SPSR_EL1`, and all 32 128-bit NEON registers (`q0..q31`). LLVM auto-vectorizes copies and zeroing with NEON, so saving `q0..q31` prevents a Go IRQ handler from clobbering SIMD registers in interrupted code or a preempted task.

## GICv2 driver (`pkg/gic/gicv2.go`)

QEMU `virt` exposes GICv2 at two MMIO bases:
- Distributor (`GICD`, `0x0800_0000`): enables/disables interrupt lines, sets priorities, and routes SPIs to CPU 0.
- CPU Interface (`GICC`, `0x0801_0000`): claims the pending IRQ (`GICC_IAR`) and signals completion (`GICC_EOIR`).

IRQ numbers used on QEMU `virt`:

| IRQ ID | Type | Hardware Device |
| :--- | :--- | :--- |
| `30` | PPI 14 | Non-secure EL1 Physical Timer (`CNTP_*_EL0`) |
| `33` | SPI 1 | PL011 UART0 RX |
| `48..79` | SPI 16..47 | VirtIO MMIO slots 0..31 |

## ARM Generic Timer (`pkg/timer/timer.go`)

The architectural counter (`CNTPCT_EL0`) ticks at `CNTFRQ_EL0` (62.5 MHz on QEMU `virt`). To fire at 100 Hz:
1. Compute `reloadCycles = freqHz / 100` (625,000 cycles, 10 ms).
2. Write `reloadCycles` to `CNTP_TVAL_EL0`.
3. Write `1` to `CNTP_CTL_EL0` (enabled, unmasked).
4. Enable IRQ `30` in GICv2 and unmask IRQs on the CPU (`msr daifclr, #2`).

On each IRQ 30, `timer.HandleIRQ()` reloads `CNTP_TVAL_EL0`, increments `tickCount`, and runs any registered scheduler tick hook.

## Go patterns used here

- Fixed dispatch table (`var irqHandlers [128]func()`) lets drivers register Go callbacks with no heap allocations or reflection.
- Critical sections in `pkg/uart/pl011.go` save and restore DAIF (`psci.SaveAndDisableIRQs()` / `psci.RestoreIRQs()`) so `TryReadChar()` doesn't race with `uart.HandleIRQ()`.
- `trap.TrapFrame` matches the exact stack frame layout pushed by `SAVE_CONTEXT` in `vectors.S` so Go reads `frame.ELR`, `frame.SPSR`, and `frame.X[0..30]` directly from `x0`.
