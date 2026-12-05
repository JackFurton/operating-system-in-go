# Milestone 11: 4-Core SMP Support via PSCI `CPU_ON`

Milestone 11 boots GoOS across 4 Cortex-A53 cores (`-smp 4`), brings secondary cores online via ARM PSCI, enables the shared AArch64 MMU on every core, and runs parallel compute workloads synchronized with ARMv8 hardware spinlocks.

## Bringing up secondary cores (`kernel/arch/aarch64/smp.S`, `pkg/smp/smp.go`)

Under QEMU `virt -smp 4`, only Core 0 enters `_start`; cores 1..3 wait powered off in PSCI. After Core 0 initializes the PMM and MMU:
1. `smp.Init()` allocates a 32 KiB stack from the PMM for each secondary core and publishes `smpTTBR0`, `smpMAIR`, and `smpTCR`.
2. Core 0 calls `psci.CPUOn(coreID, secondaryEntry, coreID)` (`HVC64` function `0xC4000003`).
3. Each secondary core enters `secondaryEntry` in EL1 with MMU off, enables FPU/NEON (`CPACR_EL1`), switches to its private stack, installs the shared `VBAR_EL1`, calls `enableMMU` with Core 0's page tables, and enters `goosSecondaryMain(coreID)`.

Secondary cores perform zero Go heap allocations so they never contend with Core 0's TinyGo bump allocator, communicating through fixed static structs and volatile/atomic memory operations.

## ARMv8 hardware spinlocks and parallel prime benchmark

`smp.S` implements true multi-core synchronization with load-acquire/store-release exclusive instructions (`ldaxr`/`stlxr`) and event signaling (`wfe`/`sev`):
- `hwSpinLock` / `hwSpinUnlock` for mutual exclusion across physical cores.
- `hwAtomicAdd64` for lock-free 64-bit counters.

Running `cores bench` in the GoOS shell splits `[2, 100000)` across all 4 Cortex-A53 cores simultaneously and accumulates the total (`9592` primes) under `hwSpinLock`. Live core status is also exposed at `/proc/cpuinfo` and as `C0`..`C3` badges in the desktop System Monitor.
