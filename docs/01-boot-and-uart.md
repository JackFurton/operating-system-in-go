# Milestone 1: Bare-Metal AArch64 Boot, PL011 UART & TinyGo

Welcome to the first GoOS learning guide! In this milestone, we took an empty repository and booted a real **64-bit ARM (AArch64)** operating system kernel written in **Go** on QEMU's `virt` machine — with zero Linux kernel or C runtime underneath.

---

## 1. Why Is Running Go on Bare Metal Interesting?

Standard Go (`gc`) compiles programs assuming an operating system already exists underneath: it calls Linux/macOS syscalls (`mmap`, `clone`, `futex`, `write`) to manage heap memory, OS threads, and goroutines.

To write an **operating system itself** in Go, we use **[TinyGo](https://tinygo.org/)**, an LLVM-based Go compiler built for bare-metal targets. By configuring our own target specification ([`targets/aarch64-virt.json`](../targets/aarch64-virt.json)) with:
- `"scheduler": "none"` — disables TinyGo's cooperative goroutine scheduler so *our* OS can build its own preemptive AArch64 scheduler in Milestone 4.
- `"gc": "leaking"` — uses a deterministic bump-pointer allocator over a dedicated 8 MiB runtime region so stop-the-world GC pauses never fire inside interrupt handlers, while our own Physical Memory Manager (PMM) and Kernel Heap manage the rest of RAM (Milestone 3).

---

## 2. How the CPU Boots (`kernel/arch/aarch64/boot.S`)

When QEMU starts `qemu-system-aarch64 -machine virt -kernel build/goos.elf`:
1. QEMU loads the ELF segments directly into physical RAM starting at `0x40100000` (defined in [`kernel/linker.ld`](../kernel/linker.ld)), leaving `0x40000000..0x400FFFFF` clear for the **Device Tree Blob (DTB)** whose address QEMU passes in register `x0`.
2. The CPU enters `_start` in **EL1** (Exception Level 1 — kernel mode) with MMU off and interrupts masked.
3. Our tiny assembly stub in [`kernel/arch/aarch64/boot.S`](../kernel/arch/aarch64/boot.S) performs the minimum work assembly is required for:
   - **Mask interrupts** (`msr daifset, #0xf`) so nothing interrupts early boot.
   - **Park secondary cores** by checking `MPIDR_EL1` so only core 0 runs boot initialization.
   - **Enable FPU / NEON** (`CPACR_EL1.FPEN = 0b11`). *OS Dev Gotcha:* Modern LLVM loves emitting SIMD instructions for struct copies and memory zeroing; without enabling `CPACR_EL1`, the very first Go struct initialization traps!
   - **Set up the stack pointer (`sp`)** to `_stack_top` (256 KiB stack reserved by the linker script).
   - **Zero `.bss`** so all uninitialized Go package globals start at `0`, as the Go language spec guarantees.
   - **Jump to `main`**, which initializes the Go runtime and calls our Go `main()` in [`kernel/main.go`](../kernel/main.go)!

---

## 3. Memory-Mapped I/O (MMIO) in Go (`pkg/uart/pl011.go`)

On ARM hardware, peripherals are controlled by reading and writing special physical memory addresses rather than special CPU I/O instructions. On QEMU `virt`, the **ARM PrimeCell PL011 UART0** lives at `0x0900_0000`.

In Go, writing a raw pointer dereference like `*(*uint32)(ptr) = val` can be **reordered or optimized away** by the compiler (for example, polling a status register in a loop might get hoisted out of the loop!). TinyGo provides `runtime/volatile`:

```go
func reg32(offset uintptr) *volatile.Register32 {
    return (*volatile.Register32)(unsafe.Pointer(BaseAddr + offset))
}

func PutRaw(c byte) {
    for reg32(regFR).Get()&frTXFF != 0 {
        // Busy-wait until Transmit FIFO is not full
    }
    reg32(regDR).Set(uint32(c))
}
```

### Go Concepts Practiced Here
- **`unsafe.Pointer` & `uintptr`**: Converting hardware physical addresses into typed Go register pointers.
- **`runtime/volatile`**: Emitting LLVM `volatile` loads/stores so hardware polling loops are never optimized away.
- **Zero-allocation formatting (`pkg/kfmt`)**: Why kernels avoid Go's `fmt` package (reflection + heap allocations aren't safe inside panics or interrupt handlers!) and how to build a clean type-switched formatter (`switch v := arg.(type)`) using fixed stack arrays (`var buf [64]byte`).
- **`//export` & `//go:extern` directives**: Calling AArch64 assembly functions (`psciCall`, `readCurrentEL`, `armGetSystemTick`) from Go and reading linker script addresses (`_kernel_start`, `_pmm_start`, `_ram_end`) as zero-sized extern arrays (`var symKernelStart [0]byte`).

---

## 4. Clean Shutdown via ARM PSCI (`pkg/psci/psci.go`)

Instead of halting in an infinite loop, GoOS talks to QEMU's hypervisor/firmware layer using the **ARM Power State Coordination Interface (PSCI)**:
- `PSCI_SYSTEM_OFF` (`0x84000008`) invoked with `hvc #0` cleanly powers off QEMU with exit code `0`.
- `PSCI_SYSTEM_RESET` (`0x84000009`) cleanly reboots the VM.

---

## Try It Yourself

```bash
make build   # Assemble boot.S/cpu.S + compile Go kernel with TinyGo
make run     # Boot GoOS in QEMU
make test    # Run automated QEMU boot & self-test assertions
```
