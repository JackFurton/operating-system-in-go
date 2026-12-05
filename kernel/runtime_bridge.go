package main

import (
	"unsafe"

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
