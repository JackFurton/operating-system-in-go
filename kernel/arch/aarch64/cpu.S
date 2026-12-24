/*
 * GoOS Low-Level AArch64 CPU, Interrupt, Timer & PSCI Primitives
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

/* uint64 readCoreID(void) -> Current CPU Affinity 0 (0..3 on QEMU virt -smp 4) */
.global readCoreID
.type readCoreID, %function
readCoreID:
    mrs     x0, mpidr_el1
    and     x0, x0, #0xff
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

/* void writeCNTPTVAL(uint64 val) -> Set EL1 Physical Timer countdown */
.global writeCNTPTVAL
.type writeCNTPTVAL, %function
writeCNTPTVAL:
    msr     cntp_tval_el0, x0
    isb
    ret

/* void writeCNTPCTL(uint64 val) -> Enable/disable EL1 Physical Timer */
.global writeCNTPCTL
.type writeCNTPCTL, %function
writeCNTPCTL:
    msr     cntp_ctl_el0, x0
    isb
    ret

/* void setVBAR(uintptr addr) -> Install EL1 exception vector table */
.global setVBAR
.type setVBAR, %function
setVBAR:
    msr     vbar_el1, x0
    isb
    ret

/* void enableIRQs(void) -> Unmask IRQ in DAIF */
.global enableIRQs
.type enableIRQs, %function
enableIRQs:
    msr     daifclr, #2
    isb
    ret

/* void disableIRQs(void) -> Mask IRQ in DAIF */
.global disableIRQs
.type disableIRQs, %function
disableIRQs:
    msr     daifset, #2
    isb
    ret

/* uint64 saveAndDisableIRQs(void) -> Returns previous DAIF value */
.global saveAndDisableIRQs
.type saveAndDisableIRQs, %function
saveAndDisableIRQs:
    mrs     x0, daif
    msr     daifset, #2
    isb
    ret

/* void restoreIRQs(uint64 daif) -> Restore DAIF interrupt mask state */
.global restoreIRQs
.type restoreIRQs, %function
restoreIRQs:
    msr     daif, x0
    isb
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

/* void enableMMU(uint64 ttbr0, uint64 mair, uint64 tcr) */
.global enableMMU
.type enableMMU, %function
enableMMU:
    msr     mair_el1, x1
    msr     tcr_el1, x2
    msr     ttbr0_el1, x0
    isb
    tlbi    vmalle1
    dsb     sy
    isb

    mrs     x3, sctlr_el1
    orr     x3, x3, #(1 << 0)   /* M: Enable EL1&0 stage 1 MMU */
    orr     x3, x3, #(1 << 2)   /* C: Enable Data Cache */
    orr     x3, x3, #(1 << 12)  /* I: Enable Instruction Cache */
    msr     sctlr_el1, x3
    dsb     sy
    isb
    ret

/* void cpuDSBIshSt(void) -> Inner-Shareable store barrier for page table updates */
.global cpuDSBIshSt
.type cpuDSBIshSt, %function
cpuDSBIshSt:
    dsb     ishst
    ret

/* void switchTTBR0(uint64 ttbr0) -> Switch EL0/user page table root and flush local TLB */
.global switchTTBR0
.type switchTTBR0, %function
switchTTBR0:
    dsb     ishst
    msr     ttbr0_el1, x0
    isb
    tlbi    vmalle1
    dsb     nsh
    isb
    ret

/* void flushTLB(void) -> Invalidate all EL1 TLB entries across inner-shareable domain */
.global flushTLB
.type flushTLB, %function
flushTLB:
    dsb     ishst
    tlbi    vmalle1is
    dsb     ish
    isb
    ret

/* uint64 readSCTLR(void) -> Read SCTLR_EL1 */
.global readSCTLR
.type readSCTLR, %function
readSCTLR:
    mrs     x0, sctlr_el1
    ret

/* void cleanDCacheRange(uintptr addr, uintptr size) -> Clean D-cache to PoU (dc cvau) */
.global cleanDCacheRange
.type cleanDCacheRange, %function
cleanDCacheRange:
    cbz     x1, 2f
    add     x1, x0, x1
    mrs     x3, ctr_el0
    ubfx    x3, x3, #16, #4
    mov     x2, #4
    lsl     x2, x2, x3         /* x2 = D-cache minimum line size in bytes */
    sub     x3, x2, #1
    bic     x0, x0, x3         /* align start down to cache line */
1:
    dc      cvau, x0
    add     x0, x0, x2
    cmp     x0, x1
    b.lo    1b
    dsb     ish
2:
    ret

/* void flushICache(void) -> Synchronize instruction cache across all cores after loading executable code */
.global flushICache
.type flushICache, %function
flushICache:
    dsb     ish
    ic      ialluis
    dsb     ish
    isb
    ret
