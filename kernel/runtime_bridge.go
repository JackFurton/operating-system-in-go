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

const (
	// Dynamic Go heap expansion grows in contiguous 2 MiB (512-page) chunks from PMM.
	goHeapChunkPages      = 512
	goHeapChunkBytes      = uintptr(goHeapChunkPages) * mm.PageSize
	// Always keep at least 16 MiB (4096 pages) free in PMM for EL0 processes, stacks, and caches.
	goHeapPMMReservePages = 4096
)

var (
	goAllocLock  uint32
	goHeapUsed   uint64
	goHeapCap    uint64
	goHeapChunks uint64
)

// zeroAligned16 zeros [addr, addr+n) where n is a multiple of 16 bytes,
// using direct word stores so goosSMPAlloc never invokes allocating helpers.
func zeroAligned16(addr, n uintptr) {
	if n == 0 {
		return
	}
	words := n / 8
	p := (*[1 << 28]uint64)(unsafe.Pointer(addr))
	for i := uintptr(0); i < words; i++ {
		p[i] = 0
	}
}

// goosSMPAlloc is GoOS's SMP-safe, IRQ-safe, dynamically expandable replacement
// for TinyGo's leaking-GC runtime.alloc.
//
// Fast path: acquires goAllocLock (IRQs masked), bumps runtime.heapptr inside
// the active chunk (starting with the static 8 MiB _go_heap), releases the lock,
// restores IRQs, and zeros [addr, addr+alignedSize) in parallel across cores.
//
// Expansion path: when the active chunk is full, releases goAllocLock and
// requests a contiguous 2 MiB (512-page) chunk from PMM via
// mm.AllocContiguousPagesReserve (guaranteeing >= 16 MiB PMM reserve headroom).
// Uses a generation check so concurrent cores hitting a chunk boundary never
// double-leak PMM chunks or trigger false OOMs.
//
// CRITICAL: This function MUST NEVER trigger any Go heap allocation.
//
//export goosSMPAlloc
//go:noinline
func goosSMPAlloc(size uintptr, layout unsafe.Pointer) unsafe.Pointer {
	_ = layout
	// Guard against uintptr/int overflow in 16-byte alignment, page rounding, and chunkBytes.
	const maxAllocBytes = uintptr(1<<24) * mm.PageSize // 64 GiB upper sanity bound
	if size > ^uintptr(0)-(mm.PageSize-1) || size > maxAllocBytes {
		goosAllocOOM(size)
		for {
			psci.WFI()
		}
	}
	aligned := (size + 15) &^ 15

	for {
		daif := psci.SaveAndDisableIRQs()
		mm.RawSpinLock(&goAllocLock)

		cur := runtimeHeapPtr
		next := cur + aligned
		if next >= cur && next <= runtimeHeapEnd {
			runtimeHeapPtr = next
			runtimeGCTotalAlloc += uint64(aligned)
			runtimeGCMallocs++
			smpAllocMeta[4]++
			goHeapUsed += uint64(aligned)
			mm.RawSpinUnlock(&goAllocLock)
			psci.RestoreIRQs(daif)

			zeroAligned16(cur, aligned)
			return unsafe.Pointer(cur)
		}

		// Current chunk does not have enough room; capture generation and expand outside lock.
		gen := goHeapChunks
		mm.RawSpinUnlock(&goAllocLock)
		psci.RestoreIRQs(daif)

		needPages := int((aligned + mm.PageSize - 1) / mm.PageSize)
		if needPages < goHeapChunkPages {
			needPages = goHeapChunkPages
		}
		chunkBytes := uintptr(needPages) * mm.PageSize

		chunkAddr, ok := mm.AllocContiguousPagesReserve(needPages, goHeapPMMReservePages)
		if !ok {
			// Another core may have expanded the heap while we checked PMM; retry if so.
			daif = psci.SaveAndDisableIRQs()
			mm.RawSpinLock(&goAllocLock)
			expanded := goHeapChunks != gen
			mm.RawSpinUnlock(&goAllocLock)
			psci.RestoreIRQs(daif)
			if expanded {
				continue
			}
			goosAllocOOM(aligned)
			for {
				psci.WFI()
			}
		}

		daif = psci.SaveAndDisableIRQs()
		mm.RawSpinLock(&goAllocLock)

		// If another core already installed a fresh chunk that fits our request,
		// return our redundant PMM chunk cleanly and retry on the shared chunk.
		if goHeapChunks != gen {
			cur2 := runtimeHeapPtr
			next2 := cur2 + aligned
			if next2 >= cur2 && next2 <= runtimeHeapEnd {
				mm.RawSpinUnlock(&goAllocLock)
				psci.RestoreIRQs(daif)
				mm.FreePages(chunkAddr, needPages)
				continue
			}
		}

		// Install the newly allocated PMM chunk. If this is a large allocation
		// whose chunk leaves less free tail than the existing chunk, keep the
		// existing chunk active and return chunkAddr as a dedicated chunk.
		oldRem := uintptr(0)
		if runtimeHeapEnd > runtimeHeapPtr {
			oldRem = runtimeHeapEnd - runtimeHeapPtr
		}
		newRem := chunkBytes - aligned
		if newRem >= oldRem {
			runtimeHeapPtr = chunkAddr + aligned
			runtimeHeapEnd = chunkAddr + chunkBytes
		}

		goHeapChunks++
		goHeapCap += uint64(chunkBytes)
		goHeapUsed += uint64(aligned)
		runtimeGCTotalAlloc += uint64(aligned)
		runtimeGCMallocs++
		smpAllocMeta[4]++

		mm.RawSpinUnlock(&goAllocLock)
		psci.RestoreIRQs(daif)

		// AllocContiguousPagesReserve already zeroed the entire PMM chunk.
		return unsafe.Pointer(chunkAddr)
	}
}

// initSMPAllocator redirects TinyGo's unsynchronized leaking-GC runtime.alloc
// to goosSMPAlloc (IRQ-safe ARMv8 hardware spinlock around heapptr/stats,
// parallel zeroing outside the lock, and dynamic 2 MiB PMM chunk expansion).
// Must be called on Core 0 during boot before secondary cores come online or IRQs are unmasked.
func initSMPAllocator() bool {
	initStart := uintptr(unsafe.Pointer(&symGoHeapStart))
	initEnd := uintptr(unsafe.Pointer(&symGoHeapEnd))
	if runtimeHeapPtr < initStart {
		runtimeHeapPtr = initStart
	}
	if runtimeHeapEnd == 0 || runtimeHeapEnd > initEnd {
		runtimeHeapEnd = initEnd
	}
	goHeapUsed = uint64(runtimeHeapPtr - initStart)
	goHeapCap = uint64(runtimeHeapEnd - initStart)
	goHeapChunks = 1
	mm.RegisterGoHeapStats(&goAllocLock, &goHeapUsed, &goHeapCap, &goHeapChunks)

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

	dst := mm.GoosSMPAllocAddr()
	if dst == 0 {
		dst = uintptr(unsafe.Pointer(&symSMPRuntimeAlloc))
	}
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
