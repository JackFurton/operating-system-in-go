# Milestone 3: Physical Memory, Kernel Heap & AArch64 MMU Paging

In Milestone 3, GoOS takes full ownership of physical RAM and turns on the **AArch64 Memory Management Unit (MMU)** along with L1 Instruction and Data caches.

---

## 1. Physical Page Frame Allocator (`pkg/mm/pmm.go`)

Hardware virtual memory operates on **4 KiB pages**. Everything above `_pmm_start` (~118 MiB on our 128 MiB QEMU `virt` machine) is sliced into 4,096-byte page frames tracked by a compact bit-array (`[1024]uint64`):
- `1` bit per 4 KiB page -> just **8 KiB** of bitmap tracks up to **256 MiB** of physical RAM!
- `AllocPage()` / `AllocPages(n)` uses a **next-fit** scan and zeros every page before returning it (preventing stale data leaks).
- `FreePage()` / `FreePages(addr, n)` clears the bits and rewinds `pmmNextFit`.

---

## 2. Free-List Kernel Heap Allocator (`pkg/mm/heap.go`)

While the PMM hands out 4 KiB pages, kernel subsystems need arbitrary byte-sized allocations (`Kmalloc(128)`, `Kfree(ptr)`). Our kernel heap reserves 4 MiB of contiguous PMM pages and manages them as an intrusive linked list of 16-byte-aligned `heapBlock` headers:

```
┌──────────────────────┬────────────────────┬──────────────────────┬──────────┐
│ heapBlock (32 bytes) │ payload (128 B)    │ heapBlock (32 bytes) │ free ... │
└──────────────────────┴────────────────────┴──────────────────────┴──────────┘
```

- **Splitting**: If a free block is much larger than requested, `Kmalloc` splits off the remainder into a new free block.
- **Coalescing**: On `Kfree`, adjacent free blocks are merged back together so the heap resists fragmentation (our M3 self-test allocates 3 blocks, frees them out of order, and asserts `BlockCount == 1`).

---

## 3. AArch64 3-Level Page Tables & MMU (`pkg/mm/mmu.go`)

AArch64's MMU translates Virtual Addresses (VAs) to Physical Addresses (PAs) by walking radix trees of 512-entry, 4 KiB page tables. GoOS configures **39-bit Virtual Addresses** (`T0SZ = 25`, 512 GiB VA space, 4 KiB granule):

```
VA[38:30] (9 bits) -> L1 index (512 x 1 GiB)
VA[29:21] (9 bits) -> L2 index (512 x 2 MiB)
VA[20:12] (9 bits) -> L3 index (512 x 4 KiB)
VA[11:0]  (12 bits)-> Byte offset within 4 KiB page
```

### Memory Attributes (`MAIR_EL1`)
One of the most important OS concepts on ARM is that **MMIO registers and normal RAM must NEVER share caching attributes**:
- **Attr 0 (`0x00`, Device-nGnRnE)**: Non-gathering, non-reordering, no early write acknowledgement. Used for GICv2, PL011 UART, `fw_cfg`, and VirtIO MMIO so every register write hits the hardware immediately in exact order.
- **Attr 1 (`0xFF`, Normal WB-WA)**: Write-Back, Write-Allocate cacheable RAM with Inner Shareability. Used for kernel code, stacks, and heap for full CPU cache speed.
- **Null-pointer guard**: L2 entry 0 (`0x0000_0000..0x001F_FFFF`) is intentionally left **invalid** so dereferencing a `nil` pointer triggers a hardware Data Abort instead of silently corrupting memory!

### Proving Virtual Translation Works
In our M3 self-test, we call `mm.MapPage4K(0x0000_0001_0000_0000, aliasPA, mm.FlagsNormalRW)` to map a physical page at **4 GiB virtual address**, write `0xCAFEBABE_12345678` through the 4 GiB virtual pointer, and read the exact value back through its identity-mapped physical address!

---

## 4. Go Concepts Practiced Here
- **`defer` with IRQ-safe critical sections**: `state := psci.SaveAndDisableIRQs(); defer psci.RestoreIRQs(state)` guarantees interrupts are always restored on every return path!
- **Bitwise math & fixed-size arrays**: Building zero-allocation bitmaps and 512-entry hardware page tables (`type pageTable [512]uint64`) without touching the Go GC.
- **Pointer casting with `unsafe.Pointer`**: Mapping raw physical addresses to structured `heapBlock` and `pageTable` headers.
