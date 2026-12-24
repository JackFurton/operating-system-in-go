package main

import (
	"unsafe"

	"github.com/JackFurton/operating-system-in-go/pkg/fb"
	"github.com/JackFurton/operating-system-in-go/pkg/fs/gofs"
	"github.com/JackFurton/operating-system-in-go/pkg/fs/procfs"
	"github.com/JackFurton/operating-system-in-go/pkg/gic"
	"github.com/JackFurton/operating-system-in-go/pkg/gui"
	"github.com/JackFurton/operating-system-in-go/pkg/kfmt"
	"github.com/JackFurton/operating-system-in-go/pkg/ksync"
	"github.com/JackFurton/operating-system-in-go/pkg/mm"
	"github.com/JackFurton/operating-system-in-go/pkg/net"
	"github.com/JackFurton/operating-system-in-go/pkg/psci"
	"github.com/JackFurton/operating-system-in-go/pkg/sched"
	"github.com/JackFurton/operating-system-in-go/pkg/script"
	"github.com/JackFurton/operating-system-in-go/pkg/shell"
	"github.com/JackFurton/operating-system-in-go/pkg/smp"
	"github.com/JackFurton/operating-system-in-go/pkg/term"
	"github.com/JackFurton/operating-system-in-go/pkg/timer"
	"github.com/JackFurton/operating-system-in-go/pkg/trap"
	"github.com/JackFurton/operating-system-in-go/pkg/uart"
	"github.com/JackFurton/operating-system-in-go/pkg/user"
	"github.com/JackFurton/operating-system-in-go/pkg/userbin"
	"github.com/JackFurton/operating-system-in-go/pkg/vfs"
	"github.com/JackFurton/operating-system-in-go/pkg/virtio"
)

const (
	osName    = "GoOS"
	osVersion = "2.0.0"
)

var consoleLock ksync.SpinLock

func main() {
	uart.Init()
	kfmt.Sink = func(c byte) {
		uart.PutChar(c)
		term.WriteChar(c)
	}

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

	// M3: PMM, Kernel Heap (4 MiB), AArch64 MMU, SMP-safe Go Runtime Allocator.
	mm.InitPMM(pmmStart, ramEnd)
	mm.InitHeap(1024)
	mm.InitMMU(ramStart, ramEnd)
	smpAllocOK := initSMPAllocator()

	// Upgrade console sink to SMP-safe spinlocked output before waking secondary cores.
	kfmt.Sink = func(c byte) {
		consoleLock.Lock()
		uart.PutChar(c)
		term.WriteChar(c)
		consoleLock.Unlock()
	}

	// M4: 4-Core SMP Preemptive Scheduler.
	sched.Init()
	psci.EnableIRQs()

	kfmt.Printf("[mm]   PMM=%u MiB | Heap=%u KiB | MMU=%t | SMPAlloc=%t\n",
		(mm.Stats().TotalPages*4)/1024, mm.GetHeapStats().TotalBytes/1024, mm.MMUEnabled(), smpAllocOK)

	// M11: Wake secondary Cortex-A53 cores via ARM PSCI CPU_ON into the SMP scheduler.
	onlineCores := smp.Init()
	kfmt.Printf("[smp]  %d/%d Cortex-A53 cores online (PSCI CPU_ON, shared MMU, SMP sched)\n", onlineCores, smp.MaxCores)

	// M5: VirtIO Block Device + GoFS + /proc VFS.
	var store vfs.BlockStore
	if blk, ok := virtio.InitBlock(); ok {
		blk.Transport().EnableIRQ(nil)
		store = blk
		kfmt.Printf("[virtio] Block device slot=%d irq=%u sectors=%u (%u KiB)\n",
			blk.Slot(), blk.Transport().IRQ, blk.Sectors(), blk.CapacityBytes()/1024)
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

	// M8: EL0 userspace syscall handler & bundled ELF64 binaries in /bin.
	user.Init()
	userbin.Install()
	script.InstallStarterScripts()
	kfmt.Println("[user] EL0 userspace & ELF64 loader ready (/bin/hello, /bin/fib, /bin/fault)")

	// M10: VirtIO-Net + pure-Go Ethernet/ARP/IPv4/ICMP/TCP + HTTP server on :80.
	if nic, ok := virtio.InitNet(); ok {
		nic.Transport().EnableIRQ(nil)
		netStack := net.Init(nic, osVersion)
		mac := nic.MAC()
		kfmt.Printf("[net]  virtio-net slot=%d irq=%u mac=%02x:%02x:%02x:%02x:%02x:%02x ip=10.0.2.15 http=:80\n",
			nic.Slot(), nic.Transport().IRQ, mac[0], mac[1], mac[2], mac[3], mac[4], mac[5])
		sched.Spawn("netd", netStack.RunDaemon)
	}

	// Background heartbeat daemon so `ps` shows live multi-tasking activity.
	sched.Spawn("heartbeat", func() {
		for {
			sched.SleepMs(500)
		}
	})

	// M6 + M7: Interactive shell + Graphical ramfb Desktop & VirtIO Keyboard.
	sh := shell.New(osVersion)

	if framebuf, ok := fb.Init(fb.DefaultWidth, fb.DefaultHeight); ok {
		kbd, hasKbd := virtio.InitKeyboard()
		desktop := gui.New(framebuf, kbd, osVersion)
		desktop.RenderFrame()
		hash, lit := framebuf.Checksum()
		if hasKbd && kbd.HasPointer() {
			kfmt.Printf("[gui]  ramfb %dx%d XRGB8888 + virtio-kbd (slot=%d) + virtio-tablet (slot=%d) | fbHash=%p lit=%d\n",
				framebuf.Width, framebuf.Height, kbd.Slot(), kbd.PointerSlot(), hash, lit)
		} else if hasKbd {
			kfmt.Printf("[gui]  ramfb %dx%d XRGB8888 + virtio-kbd (slot=%d) | fbHash=%p lit=%d\n",
				framebuf.Width, framebuf.Height, kbd.Slot(), hash, lit)
		} else {
			kfmt.Printf("[gui]  ramfb %dx%d XRGB8888 (serial input) | fbHash=%p lit=%d\n",
				framebuf.Width, framebuf.Height, hash, lit)
		}
		sh.GUILauncher = desktop.RunInteractiveSerial
		sched.Spawn("desktop", desktop.RunDaemon)
	} else {
		kfmt.Println("[gui]  No ramfb device detected (headless serial mode)")
	}

	// Pin shell to Core 0 so its uart.TryReadChar() local IRQ masking stays
	// mutually exclusive with PL011 UART0 RX IRQ (SPI 33 routed to Core 0).
	// All daemons, pipelines, EL0 user processes, and SMP workers run across all 4 cores.
	sched.SpawnOnCPU("shell", sh.Run, 0)

	// Boot task sleeps cleanly while shell, desktop, and daemons run.
	for {
		sched.SleepMs(1000)
	}
}
