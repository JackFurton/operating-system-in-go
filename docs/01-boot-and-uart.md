# Milestone 1: Bare-Metal AArch64 Boot, PL011 UART, and TinyGo

Milestone 1 boots a freestanding 64-bit ARM (AArch64) Go kernel on QEMU's `virt` machine with no Linux kernel or C runtime underneath.

## Why TinyGo instead of standard Go

Standard Go (`gc`) compiles assuming an OS is already running and emits syscalls (`mmap`, `clone`, `futex`, `write`) for memory, threads, and goroutines. TinyGo uses LLVM and targets bare metal directly.

Our custom target in `targets/aarch64-virt.json` sets two things that matter for kernel work:
- `"scheduler": "none"` disables TinyGo's cooperative goroutine scheduler so GoOS can run its own preemptive AArch64 scheduler in Milestone 4.
- `"gc": "leaking"` uses a bump allocator over an 8 MiB runtime region so a stop-the-world GC pause never fires inside an interrupt handler. Our own PMM and kernel heap manage the remaining 118 MiB of RAM starting in Milestone 3.

## How the CPU boots (`kernel/arch/aarch64/boot.S`)

When QEMU runs `qemu-system-aarch64 -machine virt -kernel build/goos.elf`:
1. QEMU loads the ELF segments into physical RAM at `0x40100000` (from `kernel/linker.ld`), leaving `0x40000000..0x400FFFFF` clear for the Device Tree Blob (DTB) whose address is passed in `x0`.
2. Execution enters `_start` in EL1 (kernel mode) with the MMU off and interrupts masked.
3. `boot.S` does only what assembly has to do:
   - Masks all exceptions (`msr daifset, #0xf`).
   - Parks secondary cores via `MPIDR_EL1` so only core 0 runs boot init.
   - Enables FPU and NEON (`CPACR_EL1.FPEN = 0b11`). LLVM emits SIMD instructions for struct copies and zeroing, so skipping this traps on the first Go struct init.
   - Points `sp` at `_stack_top` (256 KiB stack reserved in the linker script).
   - Zeroes `.bss` so uninitialized Go package globals start at 0.
   - Branches to `main`, which initializes the TinyGo runtime and calls `main()` in `kernel/main.go`.

## Memory-mapped I/O (`pkg/uart/pl011.go`)

ARM peripherals live at fixed physical addresses rather than separate I/O ports. On QEMU `virt`, PL011 UART0 is at `0x0900_0000`.

Plain Go pointer dereferences like `*(*uint32)(ptr)` can be reordered or hoisted out of polling loops by LLVM. TinyGo's `runtime/volatile` emits actual volatile loads and stores:

```go
func reg32(offset uintptr) *volatile.Register32 {
    return (*volatile.Register32)(unsafe.Pointer(BaseAddr + offset))
}

func PutRaw(c byte) {
    for reg32(regFR).Get()&frTXFF != 0 {
    }
    reg32(regDR).Set(uint32(c))
}
```

Go features used in this milestone:
- `unsafe.Pointer` and `uintptr` to turn physical addresses into typed register pointers.
- `runtime/volatile` so status polling loops aren't optimized away.
- Zero-allocation formatting in `pkg/kfmt` via type switches and fixed stack arrays (`var buf [64]byte`), avoiding `fmt` reflection and heap allocations during early boot, IRQs, or panics.
- `//export` and `//go:extern` to call assembly helpers (`psciCall`, `readCurrentEL`, `armGetSystemTick`) and read linker symbols (`_kernel_start`, `_pmm_start`, `_ram_end`) as zero-sized extern arrays.

## Shutdown via ARM PSCI (`pkg/psci/psci.go`)

Rather than spinning forever at the end of boot, GoOS calls QEMU's PSCI interface via `hvc #0`:
- `0x84000008` (`PSCI_SYSTEM_OFF`) powers off QEMU with exit code 0.
- `0x84000009` (`PSCI_SYSTEM_RESET`) reboots the VM.

## Commands

```bash
make build   # assemble boot.S/cpu.S and compile kernel with TinyGo
make run     # boot GoOS in QEMU
make test    # run automated QEMU boot assertions
```
