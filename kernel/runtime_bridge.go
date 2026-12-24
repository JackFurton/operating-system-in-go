package main

import (
	"runtime/volatile"
	"unsafe"

	"github.com/JackFurton/operating-system-in-go/pkg/kfmt"
	"github.com/JackFurton/operating-system-in-go/pkg/mm"
	"github.com/JackFurton/operating-system-in-go/pkg/psci"
	"github.com/JackFurton/operating-system-in-go/pkg/uart"
)

// Linker script symbols exported as zero-sized extern variables.
//
//go:extern _kernel_start
var symKernelStart [0]byte

//go:extern _kernel_end
var symKernelEnd [0]byte

//go:extern _go_heap_start
var symGoHeapStart [0]byte

//go:extern _go_heap_end
var symGoHeapEnd [0]byte

//go:extern _pmm_start
var symPMMStart [0]byte

//go:extern _ram_start
var symRAMStart [0]byte

//go:extern _ram_end
var symRAMEnd [0]byte

//go:extern _boot_dtb
var bootDTB uintptr

// TinyGo leaking-GC runtime globals bound via go:linkname so our SMP-safe
// assembly allocator (smpRuntimeAlloc in kernel/arch/aarch64/smp.S) operates
// directly on the exact runtime heap state without races across cores 0..3.
//
//go:linkname runtimeAlloc runtime.alloc
func runtimeAlloc(size uintptr, layout unsafe.Pointer) unsafe.Pointer

//go:linkname runtimeHeapPtr runtime.heapptr
var runtimeHeapPtr uintptr

//go:linkname runtimeHeapEnd runtime.heapEnd
var runtimeHeapEnd uintptr

//go:linkname runtimeGCTotalAlloc runtime.gcTotalAlloc
var runtimeGCTotalAlloc uint64

//go:linkname runtimeGCMallocs runtime.gcMallocs
var runtimeGCMallocs uint64

//go:extern smpRuntimeAlloc
var symSMPRuntimeAlloc [0]byte

//go:extern smpAllocMeta
var smpAllocMeta [5]uint64

//export getAllocProbeAddr
func getAllocProbeAddr() uintptr

// goosAllocProbe is a tiny exported stub whose sole purpose is emitting a direct
// AArch64 B or BL to TinyGo's internal runtime.alloc so initSMPAllocator can
// locate runtime.alloc's exact runtime address cleanly without hardcoded offsets.
//
//export goosAllocProbe
//go:noinline
func goosAllocProbe(size uintptr) unsafe.Pointer {
	return runtimeAlloc(size, nil)
}

// initSMPAllocator redirects TinyGo's unsynchronized leaking-GC runtime.alloc
// to smpRuntimeAlloc (IRQ-safe ARMv8 hardware spinlock around heapptr/stats,
// parallel zeroing outside the lock). Must be called on Core 0 during boot
// before secondary cores come online or IRQs are unmasked.
func initSMPAllocator() bool {
	smpAllocMeta[0] = uint64(uintptr(unsafe.Pointer(&runtimeHeapPtr)))
	smpAllocMeta[1] = uint64(uintptr(unsafe.Pointer(&runtimeHeapEnd)))
	smpAllocMeta[2] = uint64(uintptr(unsafe.Pointer(&runtimeGCTotalAlloc)))
	smpAllocMeta[3] = uint64(uintptr(unsafe.Pointer(&runtimeGCMallocs)))
	smpAllocMeta[4] = 0
	psci.DSB()

	// Locate runtime.alloc by decoding the B / BL instruction inside goosAllocProbe.
	probeAddr := getAllocProbeAddr()
	var targetAlloc uintptr
	for i := uintptr(0); i < 16; i++ {
		pc := probeAddr + i*4
		insn := *(*uint32)(unsafe.Pointer(pc))
		op := insn >> 26
		// AArch64 B (0b000101 = 0x05) or BL (0b100101 = 0x25).
		if op == 0x05 || op == 0x25 {
			imm26 := int64(insn & 0x03FFFFFF)
			if imm26&(1<<25) != 0 {
				imm26 |= ^int64(0x03FFFFFF)
			}
			targetAlloc = uintptr(int64(pc) + imm26*4)
			break
		}
	}
	if targetAlloc == 0 {
		return false
	}

	dst := uintptr(unsafe.Pointer(&symSMPRuntimeAlloc))
	delta := int64(dst) - int64(targetAlloc)
	if (delta&3) != 0 || delta < -(1<<27) || delta >= (1<<27) {
		return false
	}

	// Encode unconditional AArch64 branch: B <delta>.
	branchInsn := uint32(0x14000000) | (uint32(delta>>2) & 0x03FFFFFF)
	(*volatile.Register32)(unsafe.Pointer(targetAlloc)).Set(branchInsn)
	mm.SyncICacheRange(targetAlloc, 4)

	// Verify the redirect is active via a real allocation through runtime.alloc.
	before := smpAllocCount()
	p := goosAllocProbe(32)
	after := smpAllocCount()
	return p != nil && after > before
}

func smpAllocCount() uint64 {
	return (*volatile.Register64)(unsafe.Pointer(&smpAllocMeta[4])).Get()
}

//export goosAllocOOM
func goosAllocOOM(size uintptr) {
	kfmt.Printf("\n[mm] FATAL: Go runtime heap exhausted (requested %u bytes)\n", uint64(size))
	uart.Flush()
	psci.Shutdown()
}

// TinyGo AArch64 runtime hooks.
// TinyGo's arm64 runtime delegates debug output, exit, sleep, and memory info
// to these exported C-ABI symbols. We wire them directly to our bare-metal
// PL011 UART, ARM architectural counter, and PSCI drivers!

//export svcOutputDebugString
func svcOutputDebugString(str *uint8, size uint64) uint64 {
	if str == nil || size == 0 {
		return 0
	}
	p := unsafe.Pointer(str)
	for i := uint64(0); i < size; i++ {
		uart.PutChar(*(*byte)(unsafe.Add(p, uintptr(i))))
	}
	uart.PutChar('\n')
	return 0
}

//export svcExitProcess
func svcExitProcess(code int) {
	uart.Flush()
	psci.Shutdown()
}

//export __nx_exit
func nxExit(code int, stackTop uintptr, exitFunction uintptr) {
	uart.Flush()
	psci.Shutdown()
}

//export svcSleepThread
func svcSleepThread(nanos uint64) {
	freq := psci.CounterFreq()
	if freq == 0 {
		return
	}
	ticks := (nanos * freq) / 1_000_000_000
	start := psci.CounterTicks()
	for psci.CounterTicks()-start < ticks {
	}
}

//export svcSetHeapSize
func svcSetHeapSize(addr *uintptr, length uint64) uint64 {
	if addr != nil {
		*addr = uintptr(unsafe.Pointer(&symGoHeapStart))
	}
	return 0
}

//export svcGetInfo
func svcGetInfo(output *uint64, id0 uint32, handle uint32, id1 uint64) uint64 {
	if output == nil {
		return 0
	}
	const infoTotalMemory = 6
	if id0 == infoTotalMemory {
		*output = uint64(uintptr(unsafe.Pointer(&symRAMEnd)) - uintptr(unsafe.Pointer(&symRAMStart)))
	} else {
		*output = uint64(uintptr(unsafe.Pointer(&symKernelEnd)) - uintptr(unsafe.Pointer(&symKernelStart)))
	}
	return 0
}

//export tinygo_scanstack
func tinygoScanStack(sp uintptr) {
	// Unused with gc=leaking; present to satisfy TinyGo's asm_arm64.S when defer/longjmp is linked.
}
