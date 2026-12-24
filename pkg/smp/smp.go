// Package smp brings up secondary Cortex-A53 cores via ARM PSCI CPU_ON,
// provides ARMv8 hardware spinlocks/atomics, and dispatches parallel compute
// workloads across all online cores.
package smp

import (
	"runtime/volatile"
	"unsafe"

	"github.com/JackFurton/operating-system-in-go/pkg/mm"
	"github.com/JackFurton/operating-system-in-go/pkg/psci"
	"github.com/JackFurton/operating-system-in-go/pkg/timer"
)

const (
	MaxCores       = 4
	secStackPages  = 8 // 32 KiB per secondary core
	secStackBytes  = uintptr(secStackPages) * mm.PageSize
)

//go:extern secondaryEntry
var secondaryEntrySym [0]byte

//go:extern smpStackTops
var smpStackTops [8]uint64

//go:extern smpTTBR0
var smpTTBR0 uint64

//go:extern smpMAIR
var smpMAIR uint64

//go:extern smpTCR
var smpTCR uint64

//export hwAtomicAdd64
func hwAtomicAdd64(ptr *uint64, delta uint64) uint64

//export cpuSEV
func cpuSEV()

//export cpuWFE
func cpuWFE()

// CoreInfo holds per-core hardware and workload telemetry.
type CoreInfo struct {
	ID       uint64
	Online   uint32
	MMUOn    uint32
	MIDR     uint64
	JobsDone uint64
	LastPrimes uint64
}

type workSlice struct {
	epoch  uint32 // bumped by Core 0 to dispatch work
	start  uint64
	end    uint64
	done   uint32
	result uint64
}

var (
	cores      [MaxCores]CoreInfo
	work       [MaxCores]workSlice
	onlineCnt  uint64 = 1
	benchLock  uint32
	benchTotal uint64
)

// Init records Core 0 and attempts to wake cores 1..3 via ARM PSCI CPU_ON.
// Safe to call even if QEMU was started with -smp 1 (PSCI returns error for missing cores).
func Init() int {
	cores[0] = CoreInfo{
		ID:     0,
		Online: 1,
		MMUOn:  1,
		MIDR:   psci.MIDR(),
	}

	smpTTBR0 = uint64(mm.RootTableAddr())
	smpMAIR = mm.MAIRValue()
	smpTCR = mm.TCRValue()
	psci.DSB()

	entryAddr := uint64(uintptr(unsafe.Pointer(&secondaryEntrySym)))
	started := 0
	for cid := uint64(1); cid < MaxCores; cid++ {
		stBase, ok := mm.AllocPages(secStackPages)
		if !ok {
			break
		}
		smpStackTops[cid] = uint64((stBase + secStackBytes) &^ 15)
		psci.DSB()

		rc := psci.CPUOn(cid, entryAddr, cid)
		if rc == 0 {
			started++
		} else {
			mm.FreePages(stBase, secStackPages)
		}
	}

	if started > 0 {
		// Wait up to 200 ms for woken secondary cores to finish MMU init and check in.
		deadline := timer.UptimeMs() + 200
		for OnlineCount() < 1+started && timer.UptimeMs() < deadline {
		}
	}
	return OnlineCount()
}

//export goosSecondaryMain
func goosSecondaryMain(coreID uint64) {
	if coreID >= MaxCores {
		for {
			cpuWFE()
		}
	}

	// Zero heap allocations on secondary cores (TinyGo runtime heap belongs to Core 0).
	cores[coreID].ID = coreID
	cores[coreID].MIDR = psci.MIDR()
	cores[coreID].MMUOn = 1
	psci.DSB()
	(*volatile.Register32)(unsafe.Pointer(&cores[coreID].Online)).Set(1)
	hwAtomicAdd64(&onlineCnt, 1)
	cpuSEV()

	var seenEpoch uint32
	epochReg := (*volatile.Register32)(unsafe.Pointer(&work[coreID].epoch))
	doneReg := (*volatile.Register32)(unsafe.Pointer(&work[coreID].done))

	for {
		ep := epochReg.Get()
		if ep == seenEpoch {
			cpuWFE()
			continue
		}
		seenEpoch = ep
		psci.DSB()

		start := work[coreID].start
		end := work[coreID].end
		cnt := countPrimesRange(start, end)
		work[coreID].result = cnt
		cores[coreID].LastPrimes = cnt
		cores[coreID].JobsDone++

		// Exercise ARMv8 hardware spinlock across all 4 cores simultaneously.
		mm.RawSpinLock(&benchLock)
		benchTotal += cnt
		mm.RawSpinUnlock(&benchLock)

		psci.DSB()
		doneReg.Set(ep)
		cpuSEV()
	}
}

// OnlineCount returns how many AArch64 cores are currently online (1..4).
func OnlineCount() int {
	psci.DSB()
	n := 0
	for i := 0; i < MaxCores; i++ {
		if (*volatile.Register32)(unsafe.Pointer(&cores[i].Online)).Get() != 0 {
			n++
		}
	}
	return n
}

// Snapshot returns per-core telemetry for `cores`, `/proc/cpuinfo`, and GUI Monitor.
func Snapshot() [MaxCores]CoreInfo {
	psci.DSB()
	return cores
}

// RunPrimeBench counts all prime numbers in [2, limit) in parallel across all
// online Cortex-A53 cores using ARMv8 hardware spinlocks for accumulation.
func RunPrimeBench(limit uint64) (totalPrimes uint64, elapsedMs uint64, activeCores int) {
	t0 := timer.UptimeMs()

	var active [MaxCores]int
	for i := 0; i < MaxCores; i++ {
		if (*volatile.Register32)(unsafe.Pointer(&cores[i].Online)).Get() != 0 {
			active[activeCores] = i
			activeCores++
		}
	}
	if activeCores == 0 {
		return 0, 0, 0
	}

	state := psci.SaveAndDisableIRQs()
	mm.RawSpinLock(&benchLock)
	benchTotal = 0
	mm.RawSpinUnlock(&benchLock)
	psci.RestoreIRQs(state)

	chunk := limit / uint64(activeCores)
	var epoch uint32 = work[0].epoch + 1
	work[0].epoch = epoch

	// Dispatch chunks to secondary cores first so they run in true parallel with Core 0!
	for idx := 1; idx < activeCores; idx++ {
		cid := active[idx]
		lo := uint64(idx) * chunk
		hi := lo + chunk
		if idx == activeCores-1 {
			hi = limit
		}
		work[cid].start = lo
		work[cid].end = hi
		work[cid].result = 0
		psci.DSB()
		(*volatile.Register32)(unsafe.Pointer(&work[cid].epoch)).Set(epoch)
	}
	cpuSEV()

	// Core 0 computes its own chunk [2, chunk) simultaneously.
	hi0 := chunk
	if activeCores == 1 {
		hi0 = limit
	}
	cnt0 := countPrimesRange(2, hi0)
	cores[0].LastPrimes = cnt0
	cores[0].JobsDone++
	state = psci.SaveAndDisableIRQs()
	mm.RawSpinLock(&benchLock)
	benchTotal += cnt0
	mm.RawSpinUnlock(&benchLock)
	psci.RestoreIRQs(state)

	// Wait for all secondary cores to finish.
	for idx := 1; idx < activeCores; idx++ {
		cid := active[idx]
		doneReg := (*volatile.Register32)(unsafe.Pointer(&work[cid].done))
		for doneReg.Get() != epoch {
			cpuWFE()
		}
	}

	psci.DSB()
	t1 := timer.UptimeMs()
	return benchTotal, t1 - t0, activeCores
}

func countPrimesRange(lo, hi uint64) uint64 {
	if lo < 2 {
		lo = 2
	}
	var count uint64
	for n := lo; n < hi; n++ {
		if isPrime(n) {
			count++
		}
	}
	return count
}

func isPrime(n uint64) bool {
	if n < 2 {
		return false
	}
	if n == 2 || n == 3 {
		return true
	}
	if n%2 == 0 || n%3 == 0 {
		return false
	}
	for d := uint64(5); d*d <= n; d += 6 {
		if n%d == 0 || n%(d+2) == 0 {
			return false
		}
	}
	return true
}
