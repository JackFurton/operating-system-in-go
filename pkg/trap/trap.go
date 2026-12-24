// Package trap installs the AArch64 EL1 exception vector table (VBAR_EL1)
// and dispatches hardware IRQs and synchronous CPU exceptions into Go.
package trap

import (
	"runtime/volatile"
	"unsafe"

	"github.com/JackFurton/operating-system-in-go/pkg/gic"
	"github.com/JackFurton/operating-system-in-go/pkg/kfmt"
	"github.com/JackFurton/operating-system-in-go/pkg/psci"
	"github.com/JackFurton/operating-system-in-go/pkg/uart"
)

// TrapFrame matches the register layout pushed by SAVE_CONTEXT in vectors.S.
type TrapFrame struct {
	X    [31]uint64
	ELR  uint64
	SPSR uint64
}

//go:extern exception_vectors
var exceptionVectorsSymbol [0]byte

//export setVBAR
func setVBAR(addr uintptr)

//export readCoreID
func readCoreID() uint64

//export hwSpinLock
func hwSpinLock(lock *uint32)

//export hwSpinUnlock
func hwSpinUnlock(lock *uint32)

const (
	maxIRQHandlers = 128
	maxTrapCPUs    = 4
)

var (
	irqHandlers      [maxIRQHandlers]func()
	coreIRQCount     [maxTrapCPUs]uint64
	trapLock         uint32
	panicLock        uint32
	postIRQHook      func()
	lowerSyncHandler func(frame *TrapFrame, esr uint64, far uint64)
	lowerIRQRetHook  func()
)

// Init installs the EL1 exception vector table into VBAR_EL1.
func Init() {
	setVBAR(uintptr(unsafe.Pointer(&exceptionVectorsSymbol)))
}

// RegisterIRQ binds a Go callback to a GIC interrupt number (SGI, PPI, or SPI).
func RegisterIRQ(irq uint32, fn func()) {
	if int(irq) >= maxIRQHandlers {
		return
	}
	state := psci.SaveAndDisableIRQs()
	hwSpinLock(&trapLock)
	irqHandlers[irq] = fn
	psci.DSB()
	hwSpinUnlock(&trapLock)
	psci.RestoreIRQs(state)
}

// UnregisterIRQ removes any Go callback bound to the given GIC interrupt number.
func UnregisterIRQ(irq uint32) {
	RegisterIRQ(irq, nil)
}

// SetPostIRQHook registers a callback invoked right after EOI (used by the
// preemptive scheduler to switch tasks safely after EOI).
func SetPostIRQHook(fn func()) {
	postIRQHook = fn
}

// SetLowerSyncHandler registers the EL0 synchronous trap handler (SVC syscalls and EL0 faults).
func SetLowerSyncHandler(fn func(frame *TrapFrame, esr uint64, far uint64)) {
	lowerSyncHandler = fn
}

// SetLowerIRQReturnHook registers a callback invoked right before returning from an IRQ to EL0.
func SetLowerIRQReturnHook(fn func()) {
	lowerIRQRetHook = fn
}

// DecodeEC returns a readable label for an AArch64 ESR_EL1 Exception Class.
func DecodeEC(ec uint64) string {
	return decodeEC(ec)
}

//export goosHandleLowerSync
func goosHandleLowerSync(frame *TrapFrame, esr uint64, far uint64) {
	if lowerSyncHandler != nil {
		lowerSyncHandler(frame, esr, far)
		return
	}
	goosHandleSync(frame, esr, far)
}

// TotalIRQs returns the total number of hardware IRQs handled across all cores since boot.
func TotalIRQs() uint64 {
	var total uint64
	for i := 0; i < maxTrapCPUs; i++ {
		total += (*volatile.Register64)(unsafe.Pointer(&coreIRQCount[i])).Get()
	}
	return total
}

// CoreIRQs returns the number of hardware IRQs handled by coreID (0..3).
func CoreIRQs(coreID int) uint64 {
	if coreID < 0 || coreID >= maxTrapCPUs {
		return 0
	}
	return (*volatile.Register64)(unsafe.Pointer(&coreIRQCount[coreID])).Get()
}

//export goosHandleIRQ
func goosHandleIRQ(frame *TrapFrame) {
	iar := gic.Acknowledge()
	irqID := iar & 0x3FF

	if irqID == gic.IRQSpurious {
		return
	}

	cid := readCoreID()
	if cid < maxTrapCPUs {
		r := (*volatile.Register64)(unsafe.Pointer(&coreIRQCount[cid]))
		r.Set(r.Get() + 1)
	}
	var fn func()
	if int(irqID) < maxIRQHandlers {
		hwSpinLock(&trapLock)
		fn = irqHandlers[irqID]
		hwSpinUnlock(&trapLock)
	}
	if fn != nil {
		fn()
	}

	// Signal End-Of-Interrupt BEFORE any potential context switch in postIRQHook!
	// Pass raw iar so SGI source CPUID bits [12:10] are preserved for GICv2.
	gic.EndOfInterrupt(iar)

	if postIRQHook != nil {
		postIRQHook()
	}

	// If returning to EL0t (SPSR.M[3:0] == 0), allow userspace manager to handle pending kills.
	if lowerIRQRetHook != nil && (frame.SPSR&0xF) == 0 {
		lowerIRQRetHook()
	}
}

//export goosHandleSync
func goosHandleSync(frame *TrapFrame, esr uint64, far uint64) {
	hwSpinLock(&panicLock)
	ec := (esr >> 26) & 0x3F
	iss := esr & 0x1FFFFFF

	kfmt.Println("")
	kfmt.Println("================ KERNEL PANIC (SYNC EXCEPTION) ================")
	kfmt.Printf("  CPU : %u\n", readCoreID())
	kfmt.Printf("  EC  : 0x%02x (%s)\n", ec, decodeEC(ec))
	kfmt.Printf("  ESR : %p (ISS=0x%x)\n", esr, iss)
	kfmt.Printf("  ELR : %p\n", frame.ELR)
	kfmt.Printf("  FAR : %p\n", far)
	kfmt.Printf("  SPSR: %p\n", frame.SPSR)
	kfmt.Printf("  X0  : %p  X1  : %p\n", frame.X[0], frame.X[1])
	kfmt.Printf("  X2  : %p  X3  : %p\n", frame.X[2], frame.X[3])
	kfmt.Printf("  X29 : %p  X30 : %p\n", frame.X[29], frame.X[30])
	kfmt.Println("===============================================================")
	uart.Flush()
	hwSpinUnlock(&panicLock)
	psci.Shutdown()
}

//export goosHandleUnhandled
func goosHandleUnhandled(kind uint64, esr uint64, elr uint64, far uint64) {
	hwSpinLock(&panicLock)
	kfmt.Println("")
	kfmt.Println("=============== KERNEL PANIC (UNHANDLED VECTOR) ===============")
	kfmt.Printf("  CPU    : %u\n", readCoreID())
	kfmt.Printf("  Vector : %u\n", kind)
	kfmt.Printf("  ESR    : %p\n", esr)
	kfmt.Printf("  ELR    : %p\n", elr)
	kfmt.Printf("  FAR    : %p\n", far)
	kfmt.Println("===============================================================")
	uart.Flush()
	hwSpinUnlock(&panicLock)
	psci.Shutdown()
}

func decodeEC(ec uint64) string {
	switch ec {
	case 0x00:
		return "Unknown reason"
	case 0x07:
		return "FPU/SIMD access trapped"
	case 0x15:
		return "SVC instruction (AArch64)"
	case 0x20:
		return "Instruction Abort (lower EL)"
	case 0x21:
		return "Instruction Abort (current EL)"
	case 0x22:
		return "PC alignment fault"
	case 0x24:
		return "Data Abort (lower EL)"
	case 0x25:
		return "Data Abort (current EL)"
	case 0x26:
		return "SP alignment fault"
	case 0x3C:
		return "BRK instruction"
	default:
		return "Other synchronous exception"
	}
}
