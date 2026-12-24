// Package timer drives the AArch64 EL1 Non-Secure Physical Generic Timer
// (CNTP_*_EL0) to generate periodic system ticks and track monotonic uptime.
package timer

import (
	"runtime/volatile"
	"unsafe"

	"github.com/JackFurton/operating-system-in-go/pkg/gic"
	"github.com/JackFurton/operating-system-in-go/pkg/psci"
)

const (
	// TickHz is the system timer frequency (100 Hz = 10 ms per tick).
	TickHz uint64 = 100

	maxTimerCPUs = 4
)

//export writeCNTPTVAL
func writeCNTPTVAL(val uint64)

//export writeCNTPCTL
func writeCNTPCTL(val uint64)

//export readCoreID
func readCoreID() uint64

var (
	freqHz        uint64
	reloadCycles  uint64
	bootCounter   uint64
	tickCount     uint64
	perCoreTicks  [maxTimerCPUs]uint64
	onTickHandler func()
)

// Init configures the ARM Generic Timer on Core 0 to fire at TickHz (100 Hz) via GIC IRQ 30.
func Init() {
	freqHz = psci.CounterFreq()
	if freqHz == 0 {
		freqHz = 62_500_000
	}
	reloadCycles = freqHz / TickHz
	bootCounter = psci.CounterTicks()
	(*volatile.Register64)(unsafe.Pointer(&tickCount)).Set(0)
	for i := range perCoreTicks {
		(*volatile.Register64)(unsafe.Pointer(&perCoreTicks[i])).Set(0)
	}

	// Arm countdown and enable timer (bit 0 = ENABLE, bit 1 = IMASK=0).
	writeCNTPTVAL(reloadCycles)
	writeCNTPCTL(1)

	// Enable PPI 14 (IRQ 30) in Core 0's banked GICv2 distributor enable register.
	gic.EnableIRQ(gic.IRQTimer)
}

// InitSecondary configures and enables the calling secondary core's private
// ARM Generic Timer (PPI 30) at TickHz (100 Hz) for per-core SMP preemption.
func InitSecondary() {
	if reloadCycles == 0 {
		f := psci.CounterFreq()
		if f == 0 {
			f = 62_500_000
		}
		reloadCycles = f / TickHz
	}
	writeCNTPTVAL(reloadCycles)
	writeCNTPCTL(1)
	gic.EnableIRQ(gic.IRQTimer)
}

// SetTickHook registers a callback invoked on every timer IRQ (used by the scheduler).
func SetTickHook(fn func()) {
	onTickHandler = fn
}

// HandleIRQ is called by the trap dispatcher when IRQ 30 fires on any core.
func HandleIRQ() {
	// Rearm this core's timer immediately to prevent drift.
	writeCNTPTVAL(reloadCycles)

	cid := readCoreID()
	if cid < maxTimerCPUs {
		r := (*volatile.Register64)(unsafe.Pointer(&perCoreTicks[cid]))
		r.Set(r.Get() + 1)
	}

	// Only Core 0 advances the global monotonic wall-clock tick counter.
	if cid == 0 {
		r := (*volatile.Register64)(unsafe.Pointer(&tickCount))
		r.Set(r.Get() + 1)
	}

	if onTickHandler != nil {
		onTickHandler()
	}
}

// Ticks returns the total number of Core 0 wall-clock timer interrupts since timer.Init().
func Ticks() uint64 {
	return (*volatile.Register64)(unsafe.Pointer(&tickCount)).Get()
}

// CoreTicks returns the number of 100 Hz timer interrupts handled by the given core.
func CoreTicks(coreID int) uint64 {
	if coreID < 0 || coreID >= maxTimerCPUs {
		return 0
	}
	return (*volatile.Register64)(unsafe.Pointer(&perCoreTicks[coreID])).Get()
}

// FreqHz returns the hardware counter frequency in Hz.
func FreqHz() uint64 {
	return freqHz
}

// UptimeMs returns monotonic milliseconds elapsed since timer.Init().
func UptimeMs() uint64 {
	if freqHz == 0 {
		return 0
	}
	elapsed := psci.CounterTicks() - bootCounter
	return (elapsed * 1000) / freqHz
}

// UptimeUs returns monotonic microseconds elapsed since timer.Init().
func UptimeUs() uint64 {
	if freqHz == 0 {
		return 0
	}
	elapsed := psci.CounterTicks() - bootCounter
	return (elapsed * 1_000_000) / freqHz
}

// SleepMs halts the CPU with WFI until at least ms milliseconds have elapsed.
// Requires IRQs to be enabled so timer interrupts wake the CPU.
func SleepMs(ms uint64) {
	target := UptimeMs() + ms
	for UptimeMs() < target {
		psci.WFI()
	}
}
