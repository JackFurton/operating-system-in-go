/*
 * GoOS AArch64 SMP Secondary Core Entry & ARMv8 Hardware Atomics
 */

.section .text

/*
 * secondaryEntry(x0 = coreID)
 * Invoked by QEMU PSCI CPU_ON (0xC4000003) on cores 1..3 in EL1 with MMU off.
 */
.global secondaryEntry
.type secondaryEntry, %function
secondaryEntry:
    /* Mask all exceptions during secondary bring-up */
    msr     daifset, #0xf

    /* Enable FPU / NEON in EL1 & EL0 */
    mov     x1, #(3 << 20)
    msr     cpacr_el1, x1
    isb

    /* Preserve coreID in callee-saved x19 */
    mov     x19, x0

    /* Load this core's PMM-allocated stack top from smpStackTops[coreID] */
    adrp    x1, smpStackTops
    add     x1, x1, :lo12:smpStackTops
    ldr     x2, [x1, x19, lsl #3]
    mov     sp, x2

    /* Install shared EL1 exception vector table */
    adrp    x1, exception_vectors
    add     x1, x1, :lo12:exception_vectors
    msr     vbar_el1, x1
    isb

    /* Enable shared AArch64 MMU & I/D caches using Core 0's page tables */
    adrp    x3, smpTTBR0
    add     x3, x3, :lo12:smpTTBR0
    ldr     x0, [x3]
    adrp    x3, smpMAIR
    add     x3, x3, :lo12:smpMAIR
    ldr     x1, [x3]
    adrp    x3, smpTCR
    add     x3, x3, :lo12:smpTCR
    ldr     x2, [x3]
    bl      enableMMU

    /* Enter Go secondary worker loop with coreID in x0 */
    mov     x0, x19
    bl      goosSecondaryMain

1:
    wfe
    b       1b

/* void hwSpinLock(uint32 *lock) -> ARMv8 ldaxr/stlxr hardware spinlock */
.global hwSpinLock
.type hwSpinLock, %function
hwSpinLock:
    mov     w2, #1
1:
    ldaxr   w1, [x0]
    cbnz    w1, 2f
    stlxr   w3, w2, [x0]
    cbnz    w3, 1b
    ret
2:
    clrex
    wfe
    b       1b

/* void hwSpinUnlock(uint32 *lock) */
.global hwSpinUnlock
.type hwSpinUnlock, %function
hwSpinUnlock:
    stlr    wzr, [x0]
    dsb     ish
    sev
    ret

/* uint64 hwAtomicAdd64(uint64 *ptr, uint64 delta) -> returns new value */
.global hwAtomicAdd64
.type hwAtomicAdd64, %function
hwAtomicAdd64:
1:
    ldaxr   x2, [x0]
    add     x2, x2, x1
    stlxr   w3, x2, [x0]
    cbnz    w3, 1b
    mov     x0, x2
    ret

/* void cpuSEV(void) -> Send Event to wake WFE-waiting secondary cores */
.global cpuSEV
.type cpuSEV, %function
cpuSEV:
    dsb     ishst
    sev
    ret

/* void cpuWFE(void) -> Wait For Event */
.global cpuWFE
.type cpuWFE, %function
cpuWFE:
    wfe
    ret

/* uintptr getAllocProbeAddr(void) -> returns runtime address of goosAllocProbe */
.global getAllocProbeAddr
.type getAllocProbeAddr, %function
getAllocProbeAddr:
    adrp    x0, goosAllocProbe
    add     x0, x0, :lo12:goosAllocProbe
    ret

/*
 * smpRuntimeAlloc(size uintptr, layout unsafe.Pointer) unsafe.Pointer
 *
 * SMP-safe, IRQ-safe drop-in replacement for TinyGo's leaking-GC runtime.alloc.
 * Patched onto runtime.alloc's entry point during single-core early boot before
 * secondary cores or IRQs start. Serializes heapptr / gcTotalAlloc / gcMallocs
 * updates with an ARMv8 ldaxr/stlxr hardware spinlock while zeroing the newly
 * allocated block outside the lock with IRQs restored for full 4-core parallelism.
 */
.global smpRuntimeAlloc
.type smpRuntimeAlloc, %function
smpRuntimeAlloc:
    stp     x29, x30, [sp, #-48]!
    mov     x29, sp
    stp     x19, x20, [sp, #16]
    stp     x21, x22, [sp, #32]

    /* x19 = alignUp(size, 16) with overflow check */
    adds    x19, x0, #15
    b.hs    .Lsmp_alloc_oom_unlocked
    and     x19, x19, #~15

    /* Save DAIF in x20 and mask IRQs to prevent same-core IRQ re-entrancy deadlock */
    mrs     x20, daif
    msr     daifset, #2
    isb

    /* Acquire ARMv8 hardware spinlock: smpGoAllocLock */
    adrp    x21, smpGoAllocLock
    add     x21, x21, :lo12:smpGoAllocLock
    mov     w2, #1
1:
    ldaxr   w1, [x21]
    cbnz    w1, 2f
    stlxr   w3, w2, [x21]
    cbnz    w3, 1b
    b       3f
2:
    clrex
    wfe
    b       1b

3:
    adrp    x9, smpAllocMeta
    add     x9, x9, :lo12:smpAllocMeta
    ldr     x10, [x9, #0]           /* &runtime.heapptr */
    ldr     x11, [x9, #8]           /* &runtime.heapEnd */
    ldr     x12, [x9, #16]          /* &runtime.gcTotalAlloc */
    ldr     x13, [x9, #24]          /* &runtime.gcMallocs */

    ldr     x22, [x10]              /* addr = heapptr */
    adds    x8, x22, x19            /* new_heapptr = addr + alignedSize */
    b.hs    .Lsmp_alloc_oom_locked

    ldr     x14, [x11]              /* heapEnd */
    cmp     x8, x14
    b.hi    .Lsmp_alloc_oom_locked

    str     x8, [x10]               /* runtime.heapptr = new_heapptr */

    ldr     x14, [x12]
    add     x14, x14, x19
    str     x14, [x12]              /* runtime.gcTotalAlloc += alignedSize */

    ldr     x14, [x13]
    add     x14, x14, #1
    str     x14, [x13]              /* runtime.gcMallocs++ */

    ldr     x14, [x9, #32]          /* smpAllocCalls++ */
    add     x14, x14, #1
    str     x14, [x9, #32]

    /* Release spinlock and restore IRQs before zeroing memory */
    stlr    wzr, [x21]
    dsb     ish
    sev
    msr     daif, x20
    isb

    /* Zero [x22, x22 + x19) in 16-byte chunks outside lock */
    cbz     x19, .Lsmp_alloc_done
    mov     x0, x22
    mov     x1, x19
.Lsmp_alloc_zero:
    stp     xzr, xzr, [x0], #16
    subs    x1, x1, #16
    b.ne    .Lsmp_alloc_zero

.Lsmp_alloc_done:
    mov     x0, x22
    ldp     x21, x22, [sp, #32]
    ldp     x19, x20, [sp, #16]
    ldp     x29, x30, [sp], #48
    ret

.Lsmp_alloc_oom_locked:
    stlr    wzr, [x21]
    dsb     ish
    sev
    msr     daif, x20
    isb
.Lsmp_alloc_oom_unlocked:
    mov     x0, x19
    bl      goosAllocOOM
4:
    wfe
    b       4b

.section .bss
.align 8
.global smpStackTops
smpStackTops:
    .quad 0, 0, 0, 0, 0, 0, 0, 0

.global smpTTBR0
smpTTBR0:
    .quad 0

.global smpMAIR
smpMAIR:
    .quad 0

.global smpTCR
smpTCR:
    .quad 0

.global smpGoAllocLock
smpGoAllocLock:
    .word 0
    .word 0

/*
 * smpAllocMeta layout (5 * 8 = 40 bytes):
 *   [0] = &runtime.heapptr
 *   [1] = &runtime.heapEnd
 *   [2] = &runtime.gcTotalAlloc
 *   [3] = &runtime.gcMallocs
 *   [4] = total calls served by smpRuntimeAlloc
 */
.global smpAllocMeta
smpAllocMeta:
    .quad 0, 0, 0, 0, 0
