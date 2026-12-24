/*
 * GoOS AArch64 Context Switch & Task Entry Trampoline
 *
 * Callee-saved register context layout (matches sched.Context in pkg/sched/sched.go):
 *   0x00: x19, x20
 *   0x10: x21, x22
 *   0x20: x23, x24
 *   0x30: x25, x26
 *   0x40: x27, x28
 *   0x50: x29 (FP), x30 (LR)
 *   0x60: sp
 *   0x68: sp_el0
 *   0x70: d8,  d9
 *   0x80: d10, d11
 *   0x90: d12, d13
 *   0xA0: d14, d15
 */

.section .text

/* void contextSwitch(Context *oldCtx, Context *newCtx) */
.global contextSwitch
.type contextSwitch, %function
contextSwitch:
    /* Save old task callee-saved registers and SP_EL0 into *x0 */
    stp     x19, x20, [x0, #0x00]
    stp     x21, x22, [x0, #0x10]
    stp     x23, x24, [x0, #0x20]
    stp     x25, x26, [x0, #0x30]
    stp     x27, x28, [x0, #0x40]
    stp     x29, x30, [x0, #0x50]
    mov     x9, sp
    mrs     x10, sp_el0
    stp     x9,  x10, [x0, #0x60]
    stp     d8,  d9,  [x0, #0x70]
    stp     d10, d11, [x0, #0x80]
    stp     d12, d13, [x0, #0x90]
    stp     d14, d15, [x0, #0xA0]

    /* Restore new task callee-saved registers and SP_EL0 from *x1 */
    ldp     x19, x20, [x1, #0x00]
    ldp     x21, x22, [x1, #0x10]
    ldp     x23, x24, [x1, #0x20]
    ldp     x25, x26, [x1, #0x30]
    ldp     x27, x28, [x1, #0x40]
    ldp     x29, x30, [x1, #0x50]
    ldp     x9,  x10, [x1, #0x60]
    mov     sp, x9
    msr     sp_el0, x10
    ldp     d8,  d9,  [x1, #0x70]
    ldp     d10, d11, [x1, #0x80]
    ldp     d12, d13, [x1, #0x90]
    ldp     d14, d15, [x1, #0xA0]

    ret

/*
 * taskTrampoline is the initial LR for newly spawned tasks.
 * contextSwitch is always entered with IRQs masked and schedLock held.
 * A brand-new task releases schedLock (and clears prev task's onCPU) via
 * goosFinishSwitch before unmasking IRQs and entering Go's goosTaskEntry().
 */
.global taskTrampoline
.type taskTrampoline, %function
taskTrampoline:
    bl      goosFinishSwitch
    msr     daifclr, #2
    isb
    bl      goosTaskEntry
1:
    wfi
    b       1b
