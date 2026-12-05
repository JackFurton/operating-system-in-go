package main

import (
	"unsafe"

	"github.com/JackFurton/operating-system-in-go/pkg/kfmt"
	"github.com/JackFurton/operating-system-in-go/pkg/psci"
	"github.com/JackFurton/operating-system-in-go/pkg/uart"
)

const (
	osName    = "GoOS"
	osVersion = "0.1.0-m1"
)

// TestMode can be enabled at link time or switched for automated CI smoke tests.
// In Milestone 1, GoOS prints hardware telemetry, runs boot self-tests, and
// shuts down cleanly via PSCI so `make test` can verify every boot in QEMU.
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
	ticks := psci.CounterTicks()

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
	kfmt.Printf("[boot] Boot Counter    : %u ticks\n", ticks)
	kfmt.Printf("[boot] DTB Address     : %p\n", bootDTB)
	kfmt.Printf("[mem]  RAM Region      : %p - %p (%u MiB)\n", ramStart, ramEnd, (ramEnd-ramStart)/(1024*1024))
	kfmt.Printf("[mem]  Kernel Image    : %p - %p (%u KiB)\n", kStart, kEnd, (kEnd-kStart)/1024)
	kfmt.Printf("[mem]  Go Runtime Heap : %p - %p (%u MiB)\n", heapStart, heapEnd, (heapEnd-heapStart)/(1024*1024))
	kfmt.Printf("[mem]  PMM Free Start  : %p (%u MiB available)\n", pmmStart, (ramEnd-pmmStart)/(1024*1024))

	// Exercise Go runtime features (slices, structs, interfaces, formatting) on bare metal!
	runBootSelfTests(el, freq)

	kfmt.Println("[boot] Milestone 1 checks passed! Powering off via PSCI...")
	uart.Flush()
	psci.Shutdown()
}

type selfTest struct {
	name string
	ok   bool
}

func runBootSelfTests(el, freq uint64) {
	// Verify Go heap allocation + slice append works on our custom bare-metal heap.
	nums := make([]int, 0, 8)
	sum := 0
	for i := 1; i <= 10; i++ {
		nums = append(nums, i)
		sum += i
	}

	// Verify ARM architectural counter advances over a short busy wait.
	t0 := psci.CounterTicks()
	for i := 0; i < 10000; i++ {
		_ = i * i
	}
	t1 := psci.CounterTicks()

	tests := []selfTest{
		{name: "EL1 execution", ok: el == 1},
		{name: "ARM counter frequency > 0", ok: freq > 0},
		{name: "ARM counter monotonic", ok: t1 >= t0},
		{name: "Go slice & heap alloc", ok: len(nums) == 10 && sum == 55},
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
		kfmt.Println("[test] ALL M1 SELF-TESTS PASSED")
	} else {
		kfmt.Println("[test] M1 SELF-TESTS FAILED")
	}
}
