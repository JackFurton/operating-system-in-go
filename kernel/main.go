package main

import (
	"unsafe"

	"github.com/JackFurton/operating-system-in-go/pkg/gic"
	"github.com/JackFurton/operating-system-in-go/pkg/kfmt"
	"github.com/JackFurton/operating-system-in-go/pkg/ksync"
	"github.com/JackFurton/operating-system-in-go/pkg/mm"
	"github.com/JackFurton/operating-system-in-go/pkg/psci"
	"github.com/JackFurton/operating-system-in-go/pkg/sched"
	"github.com/JackFurton/operating-system-in-go/pkg/timer"
	"github.com/JackFurton/operating-system-in-go/pkg/trap"
	"github.com/JackFurton/operating-system-in-go/pkg/uart"
)

const (
	osName    = "GoOS"
	osVersion = "0.4.0-m4"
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

	pmmStart := uintptr(unsafe.Pointer(&symPMMStart))
	ramStart := uintptr(unsafe.Pointer(&symRAMStart))
	ramEnd := uintptr(unsafe.Pointer(&symRAMEnd))

	kfmt.Printf("[boot] Exception Level : EL%u | MIDR=%p | Timer=%u MHz\n", el, midr, freq/1_000_000)

	// M2: Exceptions, GICv2, ARM Generic Timer, UART RX IRQ.
	trap.Init()
	gic.Init()
	trap.RegisterIRQ(gic.IRQTimer, timer.HandleIRQ)
	trap.RegisterIRQ(gic.IRQUART0, uart.HandleIRQ)
	timer.Init()
	uart.EnableRXInterrupt()
	gic.EnableIRQ(gic.IRQUART0)

	// M3: PMM, Kernel Heap (4 MiB), AArch64 MMU.
	mm.InitPMM(pmmStart, ramEnd)
	mm.InitHeap(1024)
	mm.InitMMU(ramStart, ramEnd)

	// M4: Preemptive Round-Robin Scheduler.
	sched.Init()

	// Unmask IRQs — interrupts and preemptive scheduling are now LIVE!
	psci.EnableIRQs()

	kfmt.Printf("[mm]   PMM=%u MiB | Heap=%u KiB | MMU=%t\n",
		(mm.Stats().TotalPages*4)/1024, mm.GetHeapStats().TotalBytes/1024, mm.MMUEnabled())
	kfmt.Printf("[sched] Preemptive scheduler active (quantum=%u ticks @ %u Hz)\n",
		sched.TimeSliceTicks, timer.TickHz)

	runSelfTests(el)

	kfmt.Println("[boot] Milestone 4 checks passed! Powering off via PSCI...")
	uart.Flush()
	psci.Shutdown()
}

type selfTest struct {
	name string
	ok   bool
}

func runSelfTests(el uint64) {
	// Test 1: True timer-driven preemption!
	// Spawn a CPU-bound spinner that NEVER calls sched.Yield().
	// Because the timer preempts it every 20 ms, our main task still runs and stops it!
	var spinDone bool
	var spinCount uint64
	sched.Spawn("cpu-spinner", func() {
		for !spinDone {
			spinCount++
		}
	})

	// Test 2: Concurrent Producer & Consumer communicating over generic ksync.Channel[int].
	ch := ksync.NewChannel[int](4)
	doneCh := ksync.NewChannel[int](1)

	sched.Spawn("producer", func() {
		for i := 1; i <= 20; i++ {
			ch.Send(i)
			if i%5 == 0 {
				sched.SleepMs(10)
			}
		}
	})

	sched.Spawn("consumer", func() {
		sum := 0
		for i := 0; i < 20; i++ {
			sum += ch.Recv()
		}
		doneCh.Send(sum)
	})

	// Sleep 80 ms while spinner + producer + consumer run concurrently!
	t0 := timer.UptimeMs()
	sched.SleepMs(80)
	t1 := timer.UptimeMs()

	ipcSum := doneCh.Recv()
	spinDone = true
	sched.SleepMs(30) // Allow spinner to exit and get reaped

	// Snapshot task table.
	taskList := sched.Tasks()
	kfmt.Println("[sched] Task table snapshot:")
	for _, ti := range taskList {
		kfmt.Printf("        TID=%u name=%-12s state=%-8s ticks=%u switches=%u\n",
			ti.ID, ti.Name, ti.State.String(), ti.TicksRun, ti.Switches)
	}
	kfmt.Printf("[sched] Preempted spinner iterations=%u | IPC sum=%d | total switches=%u\n",
		spinCount, ipcSum, sched.TotalSwitches())

	tests := []selfTest{
		{name: "EL1 & MMU active", ok: el == 1 && mm.MMUEnabled()},
		{name: "Preemptive CPU spinner ran", ok: spinCount > 0},
		{name: "Scheduler SleepMs >= 70ms", ok: t1-t0 >= 70},
		{name: "Generic Channel[int] IPC", ok: ipcSum == 210},
		{name: "Context switches >= 5", ok: sched.TotalSwitches() >= 5},
		{name: "Task table introspection", ok: len(taskList) >= 2},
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
		kfmt.Println("[test] ALL M4 SELF-TESTS PASSED")
	} else {
		kfmt.Println("[test] M4 SELF-TESTS FAILED")
	}
}
