# Milestone 3: Physical Memory, Kernel Heap, and AArch64 MMU Paging

Milestone 3 adds a physical page frame allocator, a coalescing kernel heap, and 3-level AArch64 MMU page tables with L1 instruction and data caches enabled.

## Physical page frame allocator (`pkg/mm/pmm.go`)

RAM above `_pmm_start` (~118 MiB on our 128 MiB QEMU `virt` machine) is divided into 4 KiB page frames tracked by a static bitmap (`[1024]uint64`). One bit per 4 KiB page means 8 KiB of bitmap covers up to 256 MiB of RAM.

`AllocPage()` and `AllocPages(n)` use a next-fit scan and zero every returned page. `FreePage()` and `FreePages(addr, n)` clear those bits and pull `pmmNextFit` back so freed pages get reused quickly.

## Kernel heap allocator (`pkg/mm/heap.go`)

For sub-page allocations (`Kmalloc` and `Kfree`), the heap reserves 4 MiB (1024 contiguous PMM pages) and tracks them with 32-byte intrusive `heapBlock` headers:

```
+----------------------+--------------------+----------------------+----------+
| heapBlock (32 bytes) | payload (128 B)    | heapBlock (32 bytes) | free ... |
+----------------------+--------------------+----------------------+----------+
```

When a free block is larger than needed, `Kmalloc` splits off the tail into a new free block. When `Kfree` runs, it sweeps and merges adjacent free blocks to limit fragmentation. The M3 self-test allocates 3 blocks, frees them out of order, and checks that `BlockCount == 1`.

## AArch64 3-level page tables and MMU (`pkg/mm/mmu.go`)

GoOS configures 39-bit virtual addresses (`T0SZ = 25`, 512 GiB VA space, 4 KiB granule):

```
VA[38:30] (9 bits) -> L1 index (512 x 1 GiB)
VA[29:21] (9 bits) -> L2 index (512 x 2 MiB)
VA[20:12] (9 bits) -> L3 index (512 x 4 KiB)
VA[11:0]  (12 bits)-> offset within 4 KiB page
```

MMIO and normal RAM can't share caching attributes on ARM, so `MAIR_EL1` defines separate memory types:
- Attr 0 (`0x00`, Device-nGnRnE): used for GICv2, PL011 UART, `fw_cfg`, and VirtIO MMIO so register reads and writes hit hardware in order without caching.
- Attr 1 (`0xFF`, Normal WB-WA, Inner Shareable): used for kernel code, stacks, and heap.
- Null-pointer guard: L2 entry 0 (`0x0000_0000..0x001F_FFFF`) is left invalid so dereferencing `nil` triggers a Data Abort instead of corrupting low memory.

To verify real virtual translation, `mm.MapPage4K(0x0000_0001_0000_0000, aliasPA, mm.FlagsNormalRW)` maps a physical page at 4 GiB, writes `0xCAFEBABE_12345678` through the virtual address, and reads it back through its identity-mapped physical address.

## Go patterns used here

- `state := psci.SaveAndDisableIRQs(); defer psci.RestoreIRQs(state)` keeps IRQ restoration automatic across early returns.
- Fixed-size arrays (`type pageTable [512]uint64`) map directly onto 4 KiB hardware tables with zero GC overhead.
- `unsafe.Pointer` casts map raw physical addresses to `heapBlock` and `pageTable` structs.
