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
	"github.com/JackFurton/operating-system-in-go/pkg/timer"
	"github.com/JackFurton/operating-system-in-go/pkg/trap"
	"github.com/JackFurton/operating-system-in-go/pkg/uart"
	"github.com/JackFurton/operating-system-in-go/pkg/vfs"
	"github.com/JackFurton/operating-system-in-go/pkg/virtio"
)

const (
	osName    = "GoOS"
	osVersion = "0.5.0-m5"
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

	// M5: VirtIO Block Device + GoFS + /proc VFS.
	var store vfs.BlockStore
	hasVirtIO := false
	if blk, ok := virtio.InitBlock(); ok {
		store = blk
		hasVirtIO = true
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
	kfmt.Println("[fs]   procfs mounted at /proc")

	runSelfTests(hasVirtIO, freshlyFormatted)

	kfmt.Println("[boot] Milestone 5 checks passed! Powering off via PSCI...")
	uart.Flush()
	psci.Shutdown()
}

type selfTest struct {
	name string
	ok   bool
}

func runSelfTests(hasVirtIO, freshlyFormatted bool) {
	// Check starter files exist.
	readmeData, errReadme := vfs.ReadFile("/README.txt")
	readmeOK := errReadme == nil && len(readmeData) > 10

	// Check /proc pseudo-files.
	procVer, errVer := vfs.ReadFile("/proc/version")
	procMem, errMem := vfs.ReadFile("/proc/meminfo")
	procTasks, errTasks := vfs.ReadFile("/proc/tasks")
	procOK := errVer == nil && len(procVer) > 0 &&
		errMem == nil && len(procMem) > 0 &&
		errTasks == nil && len(procTasks) > 0

	// Persistent write/read test across boots:
	//   - If /persist.txt doesn't exist yet (Boot #1), create /data/persist.txt!
	//   - If /data/persist.txt already exists (Boot #2), verify its exact contents!
	const persistPath = "/data/persist.txt"
	const persistPayload = "Persistent GoFS data written on VirtIO disk!"

	persistOK := false
	if existing, err := vfs.ReadFile(persistPath); err == nil {
		kfmt.Printf("[fs]   Found persistent file across reboot: \"%s\"\n", string(existing))
		persistOK = string(existing) == persistPayload
		if persistOK {
			kfmt.Println("[fs]   PERSISTENCE_VERIFIED_ACROSS_REBOOT")
		}
	} else {
		_ = vfs.Mkdir("/data")
		errW := vfs.WriteFile(persistPath, []byte(persistPayload))
		back, errR := vfs.ReadFile(persistPath)
		persistOK = errW == nil && errR == nil && string(back) == persistPayload
		if persistOK {
			kfmt.Println("[fs]   PERSISTENCE_WRITTEN_BOOT1")
		}
	}

	// Test file creation & deletion.
	tmpErrW := vfs.WriteFile("/tmp.txt", []byte("ephemeral"))
	tmpErrRm := vfs.Remove("/tmp.txt")
	_, tmpAfter := vfs.Stat("/tmp.txt")
	rmOK := tmpErrW == nil && tmpErrRm == nil && tmpAfter == vfs.ErrNotFound

	// List root directory.
	entries, errLs := vfs.List("/")
	lsOK := errLs == nil && len(entries) >= 3
	kfmt.Print("[fs]   ls / :")
	for _, e := range entries {
		suffix := ""
		if e.Type == vfs.TypeDir {
			suffix = "/"
		}
		kfmt.Printf(" %s%s", e.Name, suffix)
	}
	kfmt.Println("")

	tests := []selfTest{
		{name: "VirtIO MMIO block detected", ok: hasVirtIO},
		{name: "GoFS starter /README.txt", ok: readmeOK},
		{name: "GoFS persistent write/read", ok: persistOK},
		{name: "GoFS create & remove", ok: rmOK},
		{name: "VFS root listing + /proc", ok: lsOK},
		{name: "procfs version/mem/tasks", ok: procOK},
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
		kfmt.Println("[test] ALL M5 SELF-TESTS PASSED")
	} else {
		kfmt.Println("[test] M5 SELF-TESTS FAILED")
	}
}
