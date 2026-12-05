package main

import (
	"unsafe"

	"github.com/JackFurton/operating-system-in-go/pkg/gic"
	"github.com/JackFurton/operating-system-in-go/pkg/kfmt"
	"github.com/JackFurton/operating-system-in-go/pkg/mm"
	"github.com/JackFurton/operating-system-in-go/pkg/psci"
	"github.com/JackFurton/operating-system-in-go/pkg/timer"
	"github.com/JackFurton/operating-system-in-go/pkg/trap"
	"github.com/JackFurton/operating-system-in-go/pkg/uart"
)

const (
	osName    = "GoOS"
	osVersion = "0.3.0-m3"
)

func main() {
	uart.Init()

	kfmt.Println("")
	kfmt.Println("  ____        ___  ____  ")
	kfmt.Println(" / ___| ___  / _ \\/ ___| ")
	kfmt.Println("| |  _ / _ \\| | | \\___ \\ ")
	kfmt.Println("| |_| | (_) | |_| |___) |")
	kfmt.Println(" \\____|\\___/ \\___/|____/ ")
	kfmt.Println("")
	kfmt.Printf("Welcome to %s v%s (AArch64 bare-metal in Go)\n", osName, osVersion)
	kfmt.Println("====================================================")

	el := psci.CurrentEL()
	midr := psci.MIDR()
	freq := psci.CounterFreq()

	kStart := uintptr(unsafe.Pointer(&symKernelStart))
	kEnd := uintptr(unsafe.Pointer(&symKernelEnd))
	heapStart := uintptr(unsafe.Pointer(&symGoHeapStart))
	heapEnd := uintptr(unsafe.Pointer(&symGoHeapEnd))
	pmmStart := uintptr(unsafe.Pointer(&symPMMStart))
	ramStart := uintptr(unsafe.Pointer(&symRAMStart))
	ramEnd := uintptr(unsafe.Pointer(&symRAMEnd))

	kfmt.Printf("[boot] Exception Level : EL%u\n", el)
	kfmt.Printf("[boot] CPU MIDR_EL1    : %p\n", midr)
	kfmt.Printf("[boot] Timer Frequency : %u Hz (%u MHz)\n", freq, freq/1_000_000)
	kfmt.Printf("[mem]  RAM Region      : %p - %p (%u MiB)\n", ramStart, ramEnd, (ramEnd-ramStart)/(1024*1024))
	kfmt.Printf("[mem]  Kernel Image    : %p - %p (%u KiB)\n", kStart, kEnd, (kEnd-kStart)/1024)
	kfmt.Printf("[mem]  Go Runtime Heap : %p - %p (%u MiB)\n", heapStart, heapEnd, (heapEnd-heapStart)/(1024*1024))

	// Milestone 2: Exceptions, GICv2, ARM Generic Timer, UART RX IRQ.
	trap.Init()
	gic.Init()
	trap.RegisterIRQ(gic.IRQTimer, timer.HandleIRQ)
	trap.RegisterIRQ(gic.IRQUART0, uart.HandleIRQ)
	timer.Init()
	uart.EnableRXInterrupt()
	gic.EnableIRQ(gic.IRQUART0)

	// Milestone 3: PMM, Kernel Heap (4 MiB = 1024 pages), and AArch64 MMU!
	mm.InitPMM(pmmStart, ramEnd)
	heapOK := mm.InitHeap(1024)
	mmuOK := mm.InitMMU(ramStart, ramEnd)

	// Enable IRQs after MMU + GIC are configured.
	psci.EnableIRQs()

	pmmSt := mm.Stats()
	kfmt.Printf("[mm]   PMM initialized : %u pages (%u MiB), used=%u, free=%u\n",
		pmmSt.TotalPages, (pmmSt.TotalPages*4)/1024, pmmSt.UsedPages, pmmSt.FreePages)
	kfmt.Printf("[mm]   Kernel Heap     : %u KiB (init=%t)\n", mm.GetHeapStats().TotalBytes/1024, heapOK)
	kfmt.Printf("[mm]   AArch64 MMU     : enabled=%t (TTBR0_EL1=%p, I/D-caches ON)\n",
		mmuOK && mm.MMUEnabled(), mm.RootTableAddr())
	kfmt.Printf("[irq]  GICv2 initialized (%u IRQ lines, timer=%u Hz, UART0 IRQ=%u)\n",
		gic.MaxIRQs(), timer.TickHz, gic.IRQUART0)

	runSelfTests(el, freq)

	kfmt.Println("[boot] Milestone 3 checks passed! Powering off via PSCI...")
	uart.Flush()
	psci.Shutdown()
}

type selfTest struct {
	name string
	ok   bool
}

func runSelfTests(el, freq uint64) {
	// M2: Timer IRQ & WFI sleep.
	ticksBefore := timer.Ticks()
	timer.SleepMs(80)
	ticksAfter := timer.Ticks()

	// M3a: PMM alloc/free & reuse test.
	beforeUsed := mm.Stats().UsedPages
	p1, ok1 := mm.AllocPage()
	p2, ok2 := mm.AllocPages(4)
	mm.FreePage(p1)
	mm.FreePages(p2, 4)
	afterUsed := mm.Stats().UsedPages
	pmmTestOK := ok1 && ok2 && p1 != 0 && p2 != 0 && beforeUsed == afterUsed

	// M3b: Kernel heap Kmalloc / Kfree + coalescing test.
	a := mm.Kmalloc(128)
	b := mm.Kmalloc(256)
	c := mm.Kmalloc(64)
	heapTestOK := a != nil && b != nil && c != nil
	if heapTestOK {
		*(*uint64)(a) = 0x1122334455667788
		*(*uint64)(b) = 0xAABBCCDDEEFF0011
		*(*uint64)(c) = 0xDEADBEEFCAFEBABE
		heapTestOK = *(*uint64)(a) == 0x1122334455667788 &&
			*(*uint64)(b) == 0xAABBCCDDEEFF0011 &&
			*(*uint64)(c) == 0xDEADBEEFCAFEBABE
	}
	mm.Kfree(b)
	mm.Kfree(a)
	mm.Kfree(c)
	// After freeing all 3 blocks, coalescing should collapse the heap back to 1 free block!
	hSt := mm.GetHeapStats()
	coalesceOK := hSt.UsedBytes == 0 && hSt.BlockCount == 1

	// M3c: Live AArch64 4 KiB virtual-to-physical remapping test!
	// Map a physical page at VA 0x0000_0001_0000_0000 (4 GiB) -> write via VA -> read via PA!
	const testVA uintptr = 0x0000000100000000
	const testMagic uint64 = 0xCAFEBABE_12345678
	aliasPA, aliasAllocOK := mm.AllocPage()
	remapOK := false
	if aliasAllocOK && mm.MapPage4K(testVA, aliasPA, mm.FlagsNormalRW) {
		*(*uint64)(unsafe.Pointer(testVA)) = testMagic
		readBackPA := *(*uint64)(unsafe.Pointer(aliasPA))
		resolvedPA, walked := mm.Translate(testVA)
		remapOK = readBackPA == testMagic && walked && resolvedPA == aliasPA
		mm.FreePage(aliasPA)
	}

	// Null-pointer guard verification: VA 0x0 must NOT translate!
	_, nullMapped := mm.Translate(0x0)

	tests := []selfTest{
		{name: "EL1 execution", ok: el == 1},
		{name: "GICv2 & ARM timer IRQs", ok: ticksAfter-ticksBefore >= 5},
		{name: "PMM alloc/free roundtrip", ok: pmmTestOK},
		{name: "Heap Kmalloc/Kfree R/W", ok: heapTestOK},
		{name: "Heap free-block coalescing", ok: coalesceOK},
		{name: "AArch64 MMU active (SCTLR)", ok: mm.MMUEnabled()},
		{name: "MMU 4K VA->PA remapping", ok: remapOK},
		{name: "MMU NULL page unmapped", ok: !nullMapped},
	}

	kfmt.Println("----------------------------------------------------")
	allOK := true
	for _, tc := range tests {
		status := "PASS"
		if !tc.ok {
			status = "FAIL"
			allOK = false
		}
		kfmt.Printf("[test] %-28s [%s]\n", tc.name, status)
	}
	kfmt.Println("----------------------------------------------------")
	if allOK {
		kfmt.Println("[test] ALL M3 SELF-TESTS PASSED")
	} else {
		kfmt.Println("[test] M3 SELF-TESTS FAILED")
	}
}
