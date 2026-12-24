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
