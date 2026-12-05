# Milestone 8: EL0 Userspace, SVC Syscalls, and ELF64 Loader

Milestone 8 drops out of EL1 kernel mode into unprivileged EL0 to execute real compiled AArch64 ELF64 binaries loaded from `/bin` on GoFS, with hardware MMU isolation and `SVC #0` syscalls.

## Virtual memory isolation (`pkg/mm/mmu.go`)

Kernel RAM (`0x4000_0000..0x4800_0000`) and MMIO (`0x0020_0000..0x3FFF_FFFF`) are mapped with `AP[2:1] = 0b00` (EL1 only). Any EL0 read or write to those addresses faults in hardware.

User programs are mapped into a separate 2 MiB virtual window starting at `0x8000_0000` (L1 index 2) with W^X attributes:
- Executable segments (`PF_X`): `FlagsUserRX` (`AP = EL0 RW`, `PXN = 1`, `UXN = 0`), so EL0 can run user instructions while EL1 cannot execute user memory.
- Data and 16 KiB user stack (`0x8010_0000..0x8010_4000`): `FlagsUserRW` (`PXN = 1`, `UXN = 1`), non-executable in hardware.

After copying ELF `PT_LOAD` segments into freshly allocated PMM pages, `mm.SyncICache()` runs `ic iallu` so the instruction cache fetches the newly loaded code. When the program exits or faults, all user pages are unmapped via `mm.UnmapPage4K` and freed back to the PMM.

## Entering EL0 and handling traps (`kernel/arch/aarch64/user.S`, `vectors.S`)

`enterUserMode(entryVA, userSP, retCtx)` saves EL1 callee-saved registers, loads `SP_EL0`, `ELR_EL1`, and `SPSR_EL1 = 0` (EL0t with IRQs unmasked), clears user GPRs so no kernel pointers leak, and executes `eret`.

While EL0 runs:
- Hardware IRQs land on `vec_el0_irq`, run `goosHandleIRQ` on the kernel stack, and `eret` back to EL0 so the 100 Hz timer and desktop daemon keep ticking.
- `SVC #0` instructions land on `vec_el0_sync` (`EC = 0x15`). Syscall numbers follow the Linux AArch64 register convention (`x8` = syscall number, `x0..x2` = args, `x0` = return value):
  - `64` (`SYS_WRITE`): validates the user pointer lies in `0x8000_0000..0x8020_0000` and writes to `kfmt`.
  - `93` (`SYS_EXIT`): restores EL1 via `exitUserMode` and returns the exit code to `ExecELF`.
  - `101` (`SYS_SLEEP`), `102` (`SYS_UPTIME`), `124` (`SYS_YIELD`), `172` (`SYS_GETPID`).
- Any non-SVC EL0 synchronous exception (like `EC = 0x24`, Data Abort from lower EL) logs the faulting `ELR` and `FAR`, calls `exitUserMode(..., -11)`, and returns control to the shell without crashing the kernel.

## Bundled EL0 binaries (`user/`)

Compiled freestanding with `clang --target=aarch64-unknown-none` and `ld.lld -T user/user.ld`, embedded via `//go:embed`, and installed to `/bin` on boot:
- `/bin/hello`: queries `SYS_GETPID` and `SYS_UPTIME`, sleeps 20 ms via `SYS_SLEEP`, exits 0.
- `/bin/fib`: computes Fibonacci `F(0)..F(15)` in EL0 with a mid-loop `SYS_YIELD`, exits 0.
- `/bin/fault`: deliberately reads kernel RAM at `0x40100000` from EL0 to verify hardware MMU isolation kills only the user process with status `-11`.
