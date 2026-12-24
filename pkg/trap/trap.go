// Package trap installs the AArch64 EL1 exception vector table (VBAR_EL1)
// and dispatches hardware IRQs and synchronous CPU exceptions into Go.
package trap

import (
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

const maxIRQHandlers = 128

var (
	irqHandlers      [maxIRQHandlers]func()
	irqCount         uint64
	postIRQHook      func()
	lowerSyncHandler func(frame *TrapFrame, esr uint64, far uint64)
	lowerIRQRetHook  func()
)

// Init installs the EL1 exception vector table into VBAR_EL1.
func Init() {
	setVBAR(uintptr(unsafe.Pointer(&exceptionVectorsSymbol)))
}

// RegisterIRQ binds a Go callback to a GIC interrupt number.
func RegisterIRQ(irq uint32, fn func()) {
	if int(irq) < maxIRQHandlers {
		irqHandlers[irq] = fn
	}
}

// SetPostIRQHook registers a callback invoked right after EOI (used by the
// preemptive scheduler in Milestone 4 to switch tasks safely after EOI).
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

// TotalIRQs returns the number of hardware IRQs handled since boot.
func TotalIRQs() uint64 {
	return irqCount
}

//export goosHandleIRQ
func goosHandleIRQ(frame *TrapFrame) {
	iar := gic.Acknowledge()
	irqID := iar & 0x3FF

	if irqID == gic.IRQSpurious {
		return
	}

	irqCount++
	if int(irqID) < maxIRQHandlers && irqHandlers[irqID] != nil {
		irqHandlers[irqID]()
	}

	// Signal End-Of-Interrupt BEFORE any potential context switch in postIRQHook!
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
	ec := (esr >> 26) & 0x3F
	iss := esr & 0x1FFFFFF

	kfmt.Println("")
	kfmt.Println("================ KERNEL PANIC (SYNC EXCEPTION) ================")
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
	psci.Shutdown()
}

//export goosHandleUnhandled
func goosHandleUnhandled(kind uint64, esr uint64, elr uint64, far uint64) {
	kfmt.Println("")
	kfmt.Println("=============== KERNEL PANIC (UNHANDLED VECTOR) ===============")
	kfmt.Printf("  Vector : %u\n", kind)
	kfmt.Printf("  ESR    : %p\n", esr)
	kfmt.Printf("  ELR    : %p\n", elr)
	kfmt.Printf("  FAR    : %p\n", far)
	kfmt.Println("===============================================================")
	uart.Flush()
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
