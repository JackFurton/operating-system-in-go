/*
 * GoOS AArch64 EL1 Exception Vector Table
 *
 * AArch64 requires VBAR_EL1 to be 2048-byte (0x800) aligned, with 16 slots
 * spaced 128 bytes (0x80) apart:
 *   0x000..0x180 : Current EL with SP_EL0 (Sync, IRQ, FIQ, SError)
 *   0x200..0x380 : Current EL with SP_ELx (Sync, IRQ, FIQ, SError) <- EL1h
 *   0x400..0x580 : Lower EL using AArch64 (Sync, IRQ, FIQ, SError)
 *   0x600..0x780 : Lower EL using AArch32 (Sync, IRQ, FIQ, SError)
 */

.section .text

.macro VECTOR_ENTRY label
    .balign 0x80
    b \label
.endm

/*
 * Save full CPU context onto the current kernel stack:
 *   - 512 bytes for NEON/FP registers q0..q31 (prevents SIMD corruption across IRQs)
 *   - 272 bytes for GPRs x0..x30 + elr_el1 + spsr_el1 (34 * 8 = 272, 16B aligned)
 * Total frame = 784 bytes (16-byte aligned).
 * On entry to Go handler, x0 points to the GPR TrapFrame (x0..x30, elr, spsr).
 */
.macro SAVE_CONTEXT
    sub     sp, sp, #512
    stp     q0,  q1,  [sp, #0]
    stp     q2,  q3,  [sp, #32]
    stp     q4,  q5,  [sp, #64]
    stp     q6,  q7,  [sp, #96]
    stp     q8,  q9,  [sp, #128]
    stp     q10, q11, [sp, #160]
    stp     q12, q13, [sp, #192]
    stp     q14, q15, [sp, #224]
    stp     q16, q17, [sp, #256]
    stp     q18, q19, [sp, #288]
    stp     q20, q21, [sp, #320]
    stp     q22, q23, [sp, #352]
    stp     q24, q25, [sp, #384]
    stp     q26, q27, [sp, #416]
    stp     q28, q29, [sp, #448]
    stp     q30, q31, [sp, #480]

    sub     sp, sp, #272
    stp     x0,  x1,  [sp, #0]
    stp     x2,  x3,  [sp, #16]
    stp     x4,  x5,  [sp, #32]
    stp     x6,  x7,  [sp, #48]
    stp     x8,  x9,  [sp, #64]
    stp     x10, x11, [sp, #80]
    stp     x12, x13, [sp, #96]
    stp     x14, x15, [sp, #112]
    stp     x16, x17, [sp, #128]
    stp     x18, x19, [sp, #144]
    stp     x20, x21, [sp, #160]
    stp     x22, x23, [sp, #176]
    stp     x24, x25, [sp, #192]
    stp     x26, x27, [sp, #208]
    stp     x28, x29, [sp, #224]

    mrs     x21, elr_el1
    mrs     x22, spsr_el1
    stp     x30, x21, [sp, #240]
    str     x22,      [sp, #256]
.endm

.macro RESTORE_CONTEXT
    ldp     x30, x21, [sp, #240]
    ldr     x22,      [sp, #256]
    msr     elr_el1,  x21
    msr     spsr_el1, x22

    ldp     x0,  x1,  [sp, #0]
    ldp     x2,  x3,  [sp, #16]
    ldp     x4,  x5,  [sp, #32]
    ldp     x6,  x7,  [sp, #48]
    ldp     x8,  x9,  [sp, #64]
    ldp     x10, x11, [sp, #80]
    ldp     x12, x13, [sp, #96]
    ldp     x14, x15, [sp, #112]
    ldp     x16, x17, [sp, #128]
    ldp     x18, x19, [sp, #144]
    ldp     x20, x21, [sp, #160]
    ldp     x22, x23, [sp, #176]
    ldp     x24, x25, [sp, #192]
    ldp     x26, x27, [sp, #208]
    ldp     x28, x29, [sp, #224]
    add     sp, sp, #272

    ldp     q0,  q1,  [sp, #0]
    ldp     q2,  q3,  [sp, #32]
    ldp     q4,  q5,  [sp, #64]
    ldp     q6,  q7,  [sp, #96]
    ldp     q8,  q9,  [sp, #128]
    ldp     q10, q11, [sp, #160]
    ldp     q12, q13, [sp, #192]
    ldp     q14, q15, [sp, #224]
    ldp     q16, q17, [sp, #256]
    ldp     q18, q19, [sp, #288]
    ldp     q20, q21, [sp, #320]
    ldp     q22, q23, [sp, #352]
    ldp     q24, q25, [sp, #384]
    ldp     q26, q27, [sp, #416]
    ldp     q28, q29, [sp, #448]
    ldp     q30, q31, [sp, #480]
    add     sp, sp, #512
.endm

.balign 0x800
.global exception_vectors
exception_vectors:
    /* Current EL with SP_EL0 */
    VECTOR_ENTRY vec_unhandled_0
    VECTOR_ENTRY vec_unhandled_1
    VECTOR_ENTRY vec_unhandled_2
    VECTOR_ENTRY vec_unhandled_3

    /* Current EL with SP_ELx (EL1h, active kernel mode) */
    VECTOR_ENTRY vec_el1h_sync
    VECTOR_ENTRY vec_el1h_irq
    VECTOR_ENTRY vec_el1h_fiq
    VECTOR_ENTRY vec_el1h_serror

    /* Lower EL using AArch64 (EL0 user programs) */
    VECTOR_ENTRY vec_el0_sync
    VECTOR_ENTRY vec_el0_irq
    VECTOR_ENTRY vec_unhandled_10
    VECTOR_ENTRY vec_unhandled_11

    /* Lower EL using AArch32 */
    VECTOR_ENTRY vec_unhandled_12
    VECTOR_ENTRY vec_unhandled_13
    VECTOR_ENTRY vec_unhandled_14
    VECTOR_ENTRY vec_unhandled_15

vec_el1h_sync:
    SAVE_CONTEXT
    mov     x0, sp
    mrs     x1, esr_el1
    mrs     x2, far_el1
    bl      goosHandleSync
    RESTORE_CONTEXT
    eret

vec_el1h_irq:
    SAVE_CONTEXT
    mov     x0, sp
    bl      goosHandleIRQ
    RESTORE_CONTEXT
    eret

vec_el0_sync:
    SAVE_CONTEXT
    mov     x0, sp
    mrs     x1, esr_el1
    mrs     x2, far_el1
    bl      goosHandleLowerSync
    RESTORE_CONTEXT
    eret

vec_el0_irq:
    SAVE_CONTEXT
    mov     x0, sp
    bl      goosHandleIRQ
    RESTORE_CONTEXT
    eret

vec_el1h_fiq:
    mov     x0, #6
    b       vec_unhandled_common

vec_el1h_serror:
    mov     x0, #7
    b       vec_unhandled_common

vec_unhandled_0:  mov x0, #0;  b vec_unhandled_common
vec_unhandled_1:  mov x0, #1;  b vec_unhandled_common
vec_unhandled_2:  mov x0, #2;  b vec_unhandled_common
vec_unhandled_3:  mov x0, #3;  b vec_unhandled_common
vec_unhandled_10: mov x0, #10; b vec_unhandled_common
vec_unhandled_11: mov x0, #11; b vec_unhandled_common
vec_unhandled_12: mov x0, #12; b vec_unhandled_common
vec_unhandled_13: mov x0, #13; b vec_unhandled_common
vec_unhandled_14: mov x0, #14; b vec_unhandled_common
vec_unhandled_15: mov x0, #15; b vec_unhandled_common

vec_unhandled_common:
    mrs     x1, esr_el1
    mrs     x2, elr_el1
    mrs     x3, far_el1
    bl      goosHandleUnhandled
1:
    wfe
    b       1b
