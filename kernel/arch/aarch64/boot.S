/*
 * GoOS AArch64 Reset & Boot Stub
 *
 * QEMU `virt` enters _start in EL1 (non-secure) with:
 *   - MMU disabled, D-cache/I-cache disabled
 *   - Interrupts masked
 *   - x0 = pointer to Device Tree Blob (DTB)
 */

.section .text.boot, "ax"
.global _start
.type _start, %function

_start:
    /* 1. Mask all exceptions (Debug, SError, IRQ, FIQ) while booting */
    msr     daifset, #0xf

    /* 2. Park secondary cores (if booted with -smp > 1); only core 0 boots */
    mrs     x1, mpidr_el1
    and     x1, x1, #0xff
    cbnz    x1, .Lpark_core

    /* 3. Enable FPU / Advanced SIMD (NEON) in EL1 & EL0 (CPACR_EL1.FPEN = 0b11)
     *    Without this, LLVM-generated SIMD memcpy/zeroing instructions trap! */
    mov     x1, #(3 << 20)
    msr     cpacr_el1, x1
    isb

    /* 4. Set up the EL1 boot stack */
    adrp    x1, _stack_top
    add     x1, x1, :lo12:_stack_top
    mov     sp, x1

    /* 5. Zero out the .bss section (16 bytes at a time, _bss_start.._bss_end aligned) */
    adrp    x1, _bss_start
    add     x1, x1, :lo12:_bss_start
    adrp    x2, _bss_end
    add     x2, x2, :lo12:_bss_end
.Lzero_bss:
    cmp     x1, x2
    b.hs    .Lbss_done
    stp     xzr, xzr, [x1], #16
    b       .Lzero_bss
.Lbss_done:

    /* 6. Save DTB pointer for the kernel */
    adrp    x1, _boot_dtb
    add     x1, x1, :lo12:_boot_dtb
    str     x0, [x1]

    /* 7. Populate TinyGo runtime config pointer (_context) */
    adrp    x1, _goos_runtime_config
    add     x1, x1, :lo12:_goos_runtime_config
    adrp    x2, _context
    add     x2, x2, :lo12:_context
    str     x1, [x2]

    /* 8. Jump into TinyGo's exported main() -> runtime.run() -> main.main() */
    bl      main

.Lpark_core:
    wfe
    b       .Lpark_core

/*
 * Static TinyGo heap override table (matches runtime_nintendoswitch configEntry layout):
 *   Entry 0: Key=3 (OverrideHeap), Flags=0, Value[0]=_go_heap_start, Value[1]=_go_heap_size
 *   Entry 1: Key=0 (EndOfList)
 */
.section .rodata
.align 8
_goos_runtime_config:
    .word   3               /* Key: envEntryTypeOverrideHeap */
    .word   0               /* Flags */
    .quad   _go_heap_start  /* Heap base */
    .quad   _go_heap_size   /* Heap length */
    .word   0               /* Key: envEntryTypeEndOfList */
    .word   0               /* Flags */
    .quad   0
    .quad   0

/* Runtime bridge globals referenced by TinyGo runtime */
.section .bss
.align 8
.global _boot_dtb
_boot_dtb:
    .quad   0

.global _saved_return_address
_saved_return_address:
    .quad   0

.global _context
_context:
    .quad   0

.global _main_thread
_main_thread:
    .quad   0
