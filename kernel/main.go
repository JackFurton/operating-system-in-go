package main

import (
	"unsafe"

	"github.com/JackFurton/operating-system-in-go/pkg/fs/gofs"
	"github.com/JackFurton/operating-system-in-go/pkg/fs/procfs"
	"github.com/JackFurton/operating-system-in-go/pkg/gic"
	"github.com/JackFurton/operating-system-in-go/pkg/kfmt"
	"github.com/JackFurton/operating-system-in-go/pkg/mm"
	"github.com/JackFurton/operating-system-in-go/pkg/psci"
	"github.com/JackFurton/operating-system-in-go/pkg/sched"
	"github.com/JackFurton/operating-system-in-go/pkg/shell"
	"github.com/JackFurton/operating-system-in-go/pkg/timer"
	"github.com/JackFurton/operating-system-in-go/pkg/trap"
	"github.com/JackFurton/operating-system-in-go/pkg/uart"
	"github.com/JackFurton/operating-system-in-go/pkg/vfs"
	"github.com/JackFurton/operating-system-in-go/pkg/virtio"
)

const (
	osName    = "GoOS"
	osVersion = "0.6.0-m6"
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

	kfmt.Printf("[boot] EL%u | MIDR=%p | Timer=%u MHz\n", el, midr, freq/1_000_000)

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

	// M4: Preemptive Scheduler.
	sched.Init()
	psci.EnableIRQs()

	kfmt.Printf("[mm]   PMM=%u MiB | Heap=%u KiB | MMU=%t\n",
		(mm.Stats().TotalPages*4)/1024, mm.GetHeapStats().TotalBytes/1024, mm.MMUEnabled())

	// M5: VirtIO Block Device + GoFS + /proc VFS.
	var store vfs.BlockStore
	if blk, ok := virtio.InitBlock(); ok {
		store = blk
		kfmt.Printf("[virtio] Block device slot=%d sectors=%u (%u KiB)\n",
			blk.Slot(), blk.Sectors(), blk.CapacityBytes()/1024)
	} else {
		store = gofs.NewRamDisk(512)
		kfmt.Println("[virtio] No VirtIO block device found; using 256 KiB RAM disk")
	}

	rootFS, freshlyFormatted, err := gofs.Mount(store)
	if err != nil {
		kfmt.Printf("[fs]   ERROR mounting GoFS: %s\n", err.Error())
		uart.Flush()
		psci.Shutdown()
	}
	vfs.MountRoot(rootFS)
	vfs.MountProc(procfs.New(osVersion))

	if freshlyFormatted {
		kfmt.Println("[fs]   GoFS freshly formatted and mounted at /")
	} else {
		kfmt.Println("[fs]   GoFS mounted existing persistent volume at /")
	}

	// Background heartbeat daemon so `ps` shows live multi-tasking activity.
	sched.Spawn("heartbeat", func() {
		for {
			sched.SleepMs(500)
		}
	})

	// M6: Launch interactive shell as a scheduled kernel task!
	sh := shell.New(osVersion)
	sched.Spawn("shell", sh.Run)

	// Boot task sleeps cleanly while shell & daemons own the system.
	for {
		sched.SleepMs(1000)
	}
}
