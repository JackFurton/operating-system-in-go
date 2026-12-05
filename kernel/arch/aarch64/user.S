/*
 * GoOS AArch64 EL1 <-> EL0 User Mode Transition
 *
 * UserRetCtx layout (14 * 8 = 112 bytes):
 *   0x00: x19, x20
 *   0x10: x21, x22
 *   0x20: x23, x24
 *   0x30: x25, x26
 *   0x40: x27, x28
 *   0x50: x29 (FP), x30 (LR)
 *   0x60: sp
 */

.section .text

/* int64 enterUserMode(uint64 entryVA, uint64 userSP, UserRetCtx *retCtx) */
.global enterUserMode
.type enterUserMode, %function
enterUserMode:
    /* Save EL1 callee-saved state so exitUserMode can return cleanly to ExecELF */
    stp     x19, x20, [x2, #0x00]
    stp     x21, x22, [x2, #0x10]
    stp     x23, x24, [x2, #0x20]
    stp     x25, x26, [x2, #0x30]
    stp     x27, x28, [x2, #0x40]
    stp     x29, x30, [x2, #0x50]
    mov     x9, sp
    str     x9,       [x2, #0x60]

    /* Mask IRQs while staging EL0 return state */
    msr     daifset, #2
    msr     sp_el0, x1
    msr     elr_el1, x0
    /* SPSR_EL1 = 0: EL0t mode, DAIF unmasked (timer IRQs stay active in EL0) */
    msr     spsr_el1, xzr
    isb

    /* Clear user-visible GPRs to avoid leaking kernel addresses into EL0 */
    mov     x0, xzr
    mov     x1, xzr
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

    /* Unmask IRQs before returning to normal EL1 execution */
    msr     daifclr, #2
    isb
    ret
