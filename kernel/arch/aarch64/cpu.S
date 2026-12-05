/*
 * GoOS Low-Level AArch64 CPU & PSCI Primitives
 */

.section .text

/* uint64 psciCall(uint64 fn, uint64 arg0, uint64 arg1, uint64 arg2) */
.global psciCall
.type psciCall, %function
psciCall:
    hvc     #0
    ret

/* uint64 readCurrentEL(void) -> returns 0, 1, 2, or 3 */
.global readCurrentEL
.type readCurrentEL, %function
readCurrentEL:
    mrs     x0, CurrentEL
    lsr     x0, x0, #2
    and     x0, x0, #3
    ret

/* uint64 readMIDR(void) -> Main ID Register (CPU implementer / part) */
.global readMIDR
.type readMIDR, %function
readMIDR:
    mrs     x0, midr_el1
    ret

/* uint64 armGetSystemTick(void) -> Architectural counter CNTPCT_EL0 */
.global armGetSystemTick
.type armGetSystemTick, %function
armGetSystemTick:
    isb
    mrs     x0, cntpct_el0
    ret

/* uint64 readCNTFRQ(void) -> Counter frequency in Hz */
.global readCNTFRQ
.type readCNTFRQ, %function
readCNTFRQ:
    mrs     x0, cntfrq_el0
    ret

/* void cpuWFI(void) -> Wait For Interrupt */
.global cpuWFI
.type cpuWFI, %function
cpuWFI:
    wfi
    ret

/* void cpuDSB(void) -> Data Synchronization Barrier */
.global cpuDSB
.type cpuDSB, %function
cpuDSB:
    dsb     sy
    ret

/* void cpuISB(void) -> Instruction Synchronization Barrier */
.global cpuISB
.type cpuISB, %function
cpuISB:
    isb
    ret
