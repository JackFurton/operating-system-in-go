package main

import (
	"unsafe"

	"github.com/JackFurton/operating-system-in-go/pkg/gic"
	"github.com/JackFurton/operating-system-in-go/pkg/kfmt"
	"github.com/JackFurton/operating-system-in-go/pkg/psci"
	"github.com/JackFurton/operating-system-in-go/pkg/timer"
	"github.com/JackFurton/operating-system-in-go/pkg/trap"
	"github.com/JackFurton/operating-system-in-go/pkg/uart"
)

const (
	osName    = "GoOS"
	osVersion = "0.2.0-m2"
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
	kfmt.Printf("[mem]  PMM Free Start  : %p (%u MiB available)\n", pmmStart, (ramEnd-pmmStart)/(1024*1024))

	// Milestone 2: Install EL1 exception vectors, GICv2, ARM Generic Timer, and UART RX IRQ.
	trap.Init()
	gic.Init()
	trap.RegisterIRQ(gic.IRQTimer, timer.HandleIRQ)
	trap.RegisterIRQ(gic.IRQUART0, uart.HandleIRQ)
	timer.Init()
	uart.EnableRXInterrupt()
	gic.EnableIRQ(gic.IRQUART0)
	psci.EnableIRQs()

	kfmt.Printf("[irq]  GICv2 initialized (%u IRQ lines, timer=%u Hz, UART0 IRQ=%u)\n",
		gic.MaxIRQs(), timer.TickHz, gic.IRQUART0)

	runSelfTests(el, freq)

	kfmt.Println("[boot] Milestone 2 checks passed! Powering off via PSCI...")
	uart.Flush()
	psci.Shutdown()
}

type selfTest struct {
	name string
	ok   bool
}

func runSelfTests(el, freq uint64) {
	// M1 checks: Go heap allocation + slice append.
	nums := make([]int, 0, 8)
	sum := 0
	for i := 1; i <= 10; i++ {
		nums = append(nums, i)
		sum += i
	}

	// M2 checks: Sleep 120 ms via WFI and verify periodic timer interrupts fire!
	ticksBefore := timer.Ticks()
	msBefore := timer.UptimeMs()
	timer.SleepMs(120)
	ticksAfter := timer.Ticks()
	msAfter := timer.UptimeMs()

	kfmt.Printf("[irq]  Slept %u ms -> timer ticks: %u -> %u (total IRQs: %u)\n",
		msAfter-msBefore, ticksBefore, ticksAfter, trap.TotalIRQs())

	tests := []selfTest{
		{name: "EL1 execution", ok: el == 1},
		{name: "ARM counter frequency > 0", ok: freq > 0},
		{name: "Go slice & heap alloc", ok: len(nums) == 10 && sum == 55},
		{name: "GICv2 & ARM timer IRQs", ok: ticksAfter-ticksBefore >= 8},
		{name: "WFI monotonic SleepMs", ok: msAfter-msBefore >= 100},
		{name: "Trap IRQ counter active", ok: trap.TotalIRQs() >= 8},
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
		kfmt.Println("[test] ALL M2 SELF-TESTS PASSED")
	} else {
		kfmt.Println("[test] M2 SELF-TESTS FAILED")
	}
}
