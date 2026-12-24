/*
 * GoOS AArch64 EL1 <-> EL0 User Mode Transition
 *
 * UserRetCtx layout (22 * 8 = 176 bytes):
 *   0x00: x19, x20
 *   0x10: x21, x22
 *   0x20: x23, x24
 *   0x30: x25, x26
 *   0x40: x27, x28
 *   0x50: x29 (FP), x30 (LR)
 *   0x60: sp, (pad)
 *   0x70: d8,  d9
 *   0x80: d10, d11
 *   0x90: d12, d13
 *   0xA0: d14, d15
 */

.section .text

/* int64 enterUserMode(uint64 entryVA, uint64 userSP, uint64 argc, uint64 argvVA, UserRetCtx *retCtx) */
.global enterUserMode
.type enterUserMode, %function
enterUserMode:
    /* Save EL1 callee-saved state so exitUserMode can return cleanly to runProc */
    stp     x19, x20, [x4, #0x00]
    stp     x21, x22, [x4, #0x10]
    stp     x23, x24, [x4, #0x20]
    stp     x25, x26, [x4, #0x30]
    stp     x27, x28, [x4, #0x40]
    stp     x29, x30, [x4, #0x50]
    mov     x9, sp
    str     x9,       [x4, #0x60]
    stp     d8,  d9,  [x4, #0x70]
    stp     d10, d11, [x4, #0x80]
    stp     d12, d13, [x4, #0x90]
    stp     d14, d15, [x4, #0xA0]

    /* Mask IRQs while staging EL0 return state */
    msr     daifset, #2
    msr     sp_el0, x1
    msr     elr_el1, x0
    /* SPSR_EL1 = 0: EL0t mode, DAIF unmasked (timer IRQs stay active in EL0) */
    msr     spsr_el1, xzr
    isb

    /* Pass argc in x0 and argv pointer in x1; clear remaining GPRs to avoid kernel leaks */
    mov     x0, x2
    mov     x1, x3
    mov     x2, xzr
    mov     x3, xzr
    mov     x4, xzr
    mov     x5, xzr
    mov     x6, xzr
    mov     x7, xzr
    mov     x8, xzr
    mov     x9, xzr
    mov     x10, xzr
    mov     x11, xzr
    mov     x12, xzr
    mov     x13, xzr
    mov     x14, xzr
    mov     x15, xzr
    mov     x16, xzr
    mov     x17, xzr
    mov     x18, xzr
    mov     x19, xzr
    mov     x20, xzr
    mov     x21, xzr
    mov     x22, xzr
    mov     x23, xzr
    mov     x24, xzr
    mov     x25, xzr
    mov     x26, xzr
    mov     x27, xzr
    mov     x28, xzr
    mov     x29, xzr
    mov     x30, xzr

    eret

/* void exitUserMode(UserRetCtx *retCtx, int64 exitCode) -> returns exitCode from enterUserMode */
.global exitUserMode
.type exitUserMode, %function
exitUserMode:
    mov     x10, x0
    mov     x0, x1

    ldp     x19, x20, [x10, #0x00]
    ldp     x21, x22, [x10, #0x10]
    ldp     x23, x24, [x10, #0x20]
    ldp     x25, x26, [x10, #0x30]
    ldp     x27, x28, [x10, #0x40]
    ldp     x29, x30, [x10, #0x50]
    ldr     x9,       [x10, #0x60]
    mov     sp, x9
    ldp     d8,  d9,  [x10, #0x70]
    ldp     d10, d11, [x10, #0x80]
    ldp     d12, d13, [x10, #0x90]
    ldp     d14, d15, [x10, #0xA0]

    /* Unmask IRQs before returning to normal EL1 execution */
    msr     daifclr, #2
    isb
    ret
