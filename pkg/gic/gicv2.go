// Package gic implements an ARM Generic Interrupt Controller v2 (GICv2) driver
// for QEMU's AArch64 `virt` machine.
package gic

import (
	"runtime/volatile"
	"unsafe"
)

const (
	// QEMU `virt` GICv2 MMIO bases.
	DistBase uintptr = 0x08000000 // GICD (Distributor)
	CPUBase  uintptr = 0x08010000 // GICC (CPU Interface)

	// Well-known QEMU `virt` IRQ numbers.
	SGIResched    uint32 = 0  // Software Generated Interrupt 0: SMP reschedule IPI
	IRQTimer      uint32 = 30 // Non-secure EL1 Physical Timer (PPI 14)
	IRQUART0      uint32 = 33 // PL011 UART0 (SPI 1)
	IRQVirtIOBase uint32 = 48 // VirtIO MMIO slot 0 (SPI 16) .. slot 31 (79)

	// Spurious interrupt ID returned by GICC_IAR when no IRQ is pending.
	IRQSpurious uint32 = 1023

	// GICD register offsets.
	gicdCTLR       = 0x000
	gicdTYPER      = 0x004
	gicdISENABLER  = 0x100
	gicdICENABLER  = 0x180
	gicdICPENDR    = 0x280
	gicdIPRIORITYR = 0x400
	gicdITARGETSR  = 0x800
	gicdICFGR      = 0xC00
	gicdSGIR       = 0xF00

	// GICC register offsets.
	giccCTLR = 0x000
	giccPMR  = 0x004
	giccBPR  = 0x008
	giccIAR  = 0x00C
	giccEOIR = 0x010
)

//export hwSpinLock
func hwSpinLock(lock *uint32)

//export hwSpinUnlock
func hwSpinUnlock(lock *uint32)

//export saveAndDisableIRQs
func saveAndDisableIRQs() uint64

//export restoreIRQs
func restoreIRQs(daif uint64)

//export cpuDSB
func cpuDSB()

//export cpuISB
func cpuISB()

//export cpuDSBIshSt
func cpuDSBIshSt()

var gicLock uint32

func distReg(offset uintptr) *volatile.Register32 {
	return (*volatile.Register32)(unsafe.Pointer(DistBase + offset))
}

func cpuReg(offset uintptr) *volatile.Register32 {
	return (*volatile.Register32)(unsafe.Pointer(CPUBase + offset))
}

// MaxIRQs returns the number of interrupt lines supported by this GICv2.
func MaxIRQs() uint32 {
	typer := distReg(gicdTYPER).Get()
	return ((typer & 0x1F) + 1) * 32
}

// Init resets and enables the GICv2 Distributor and CPU Interface on Core 0.
func Init() {
	// Disable Distributor while configuring.
	distReg(gicdCTLR).Set(0)

	numIRQs := MaxIRQs()
	if numIRQs > 256 {
		numIRQs = 256
	}

	// Disable and clear all interrupts.
	for i := uint32(0); i < numIRQs/32; i++ {
		distReg(gicdICENABLER + uintptr(i*4)).Set(0xFFFFFFFF)
		distReg(gicdICPENDR + uintptr(i*4)).Set(0xFFFFFFFF)
	}

	// Set default priority (0xA0) for all interrupts.
	for i := uint32(0); i < numIRQs/4; i++ {
		distReg(gicdIPRIORITYR + uintptr(i*4)).Set(0xA0A0A0A0)
	}

	// Route all SPIs (IRQ >= 32) to CPU 0 (target mask 0x01 per byte).
	for i := uint32(8); i < numIRQs/4; i++ {
		distReg(gicdITARGETSR + uintptr(i*4)).Set(0x01010101)
	}

	// Configure SPIs as level-sensitive (0x0).
	for i := uint32(2); i < numIRQs/16; i++ {
		distReg(gicdICFGR + uintptr(i*4)).Set(0)
	}

	// Enable Distributor (Group 0 + Group 1).
	distReg(gicdCTLR).Set(0x3)

	// Configure Core 0's banked SGI/PPI and GICC CPU Interface.
	InitCPU()
}

// InitCPU configures the calling core's banked GICv2 SGI/PPI registers and
// GICC CPU Interface. Must be called on every secondary core (cores 1..3)
// before unmasking IRQs.
func InitCPU() {
	// Disable banked PPIs (16..31) and clear any stale pending SGIs/PPIs.
	distReg(gicdICENABLER).Set(0xFFFF0000)
	distReg(gicdICPENDR).Set(0xFFFFFFFF)

	// Set default priority (0xA0) for all banked SGIs (0..15) and PPIs (16..31).
	for i := uint32(0); i < 8; i++ {
		distReg(gicdIPRIORITYR + uintptr(i*4)).Set(0xA0A0A0A0)
	}

	// Enable reschedule SGI 0 on this core.
	distReg(gicdISENABLER).Set(uint32(1) << SGIResched)

	// Configure banked CPU Interface: accept all priorities (< 0xFF) and enable.
	cpuReg(giccPMR).Set(0xFF)
	cpuReg(giccBPR).Set(0)
	cpuReg(giccCTLR).Set(0x1)
	cpuDSB()
	cpuISB()
}

// SendSGI triggers Software Generated Interrupt sgi (0..15) on the CPUs
// selected by targetMask (bit i = CPU i).
func SendSGI(sgi uint32, targetMask uint8) {
	if targetMask == 0 || sgi > 15 {
		return
	}
	cpuDSBIshSt()
	val := (uint32(targetMask) << 16) | (sgi & 0xF)
	distReg(gicdSGIR).Set(val)
}

// SendSGIOthers triggers Software Generated Interrupt sgi (0..15) on all
// online CPUs other than the calling CPU.
func SendSGIOthers(sgi uint32) {
	if sgi > 15 {
		return
	}
	cpuDSBIshSt()
	val := (uint32(1) << 24) | (sgi & 0xF)
	distReg(gicdSGIR).Set(val)
}

// SetTargetCPU routes an SPI (irq >= 32) to the CPU interface bitmask cpuMask.
func SetTargetCPU(irq uint32, cpuMask uint8) {
	if irq < 32 {
		return
	}
	state := saveAndDisableIRQs()
	hwSpinLock(&gicLock)
	regOff := uintptr((irq / 4) * 4)
	shift := (irq % 4) * 8
	reg := distReg(gicdITARGETSR + regOff)
	cur := reg.Get()
	cur &^= uint32(0xFF) << shift
	cur |= uint32(cpuMask) << shift
	reg.Set(cur)
	cpuDSB()
	hwSpinUnlock(&gicLock)
	restoreIRQs(state)
}

// EnableIRQ enables a specific interrupt line in the GICv2 Distributor.
func EnableIRQ(irq uint32) {
	regIdx := uintptr((irq / 32) * 4)
	bit := uint32(1) << (irq % 32)
	distReg(gicdISENABLER + regIdx).Set(bit)
}

// DisableIRQ disables a specific interrupt line in the GICv2 Distributor.
func DisableIRQ(irq uint32) {
	regIdx := uintptr((irq / 32) * 4)
	bit := uint32(1) << (irq % 32)
	distReg(gicdICENABLER + regIdx).Set(bit)
}

// Acknowledge reads GICC_IAR to claim the highest-priority pending interrupt.
// Returns the raw IAR value (bits [9:0] are the IRQ ID).
func Acknowledge() uint32 {
	return cpuReg(giccIAR).Get()
}

// EndOfInterrupt signals completion of the interrupt returned by Acknowledge.
func EndOfInterrupt(iar uint32) {
	cpuReg(giccEOIR).Set(iar)
}
