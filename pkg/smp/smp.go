// Package smp brings up secondary Cortex-A53 cores via ARM PSCI CPU_ON,
// initializes per-core GICv2 + ARM Generic Timer interrupts so all 4 cores
// participate in true SMP task scheduling, and runs parallel compute benchmarks.
package smp

import (
	"runtime/volatile"
	"unsafe"

	"github.com/JackFurton/operating-system-in-go/pkg/gic"
	"github.com/JackFurton/operating-system-in-go/pkg/mm"
	"github.com/JackFurton/operating-system-in-go/pkg/psci"
	"github.com/JackFurton/operating-system-in-go/pkg/sched"
	"github.com/JackFurton/operating-system-in-go/pkg/timer"
)

const (
	MaxCores      = 4
	secStackPages = 8 // 32 KiB per secondary core
	secStackBytes = uintptr(secStackPages) * mm.PageSize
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

//export readCoreID
func readCoreID() uint64

//export cpuSEV
func cpuSEV()

//export cpuWFE
func cpuWFE()

// CoreInfo holds per-core hardware, scheduler, and workload telemetry.
type CoreInfo struct {
	ID         uint64
	Online     uint32
	MMUOn      uint32
	MIDR       uint64
	JobsDone   uint64
	LastPrimes uint64
	Ticks      uint64
	Switches   uint64
	SchedRuns  uint64
}

type primeJob struct {
	start uint64
	end   uint64
}

var (
	cores       [MaxCores]CoreInfo
	onlineCnt   uint64 = 1
	benchRunMu  uint32
	benchActive uint32
	benchLock   uint32
	benchTotal  uint64
	benchRemain uint64
	benchJobs   [MaxCores]primeJob
	primeNames  = [MaxCores]string{"prime-0", "prime-1", "prime-2", "prime-3"}
)

// Init records Core 0 and attempts to wake cores 1..3 via ARM PSCI CPU_ON.
// Each woken secondary core enables the shared MMU, configures its banked GICv2
// CPU interface and 100 Hz ARM Generic Timer, and joins the SMP scheduler.
// Safe to call even if QEMU was started with -smp 1.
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
		// Wait up to 300 ms for woken secondary cores to enable MMU, GIC, timer,
		// and join the SMP scheduler.
		deadline := timer.UptimeMs() + 300
		for schedOnlineCount() < 1+started && timer.UptimeMs() < deadline {
		}
	}
	return OnlineCount()
}

func schedOnlineCount() int {
	psci.DSB()
	n := 0
	for i := 0; i < MaxCores; i++ {
		if (*volatile.Register32)(unsafe.Pointer(&cores[i].Online)).Get() != 0 && sched.CPUOnline(i) {
			n++
		}
	}
	return n
}

//export goosSecondaryMain
func goosSecondaryMain(coreID uint64) {
	if coreID >= MaxCores {
		for {
			cpuWFE()
		}
	}

	cores[coreID].ID = coreID
	cores[coreID].MIDR = psci.MIDR()
	cores[coreID].MMUOn = 1

	// Initialize this core's banked GICv2 CPU Interface + SGI 0 + 100 Hz Timer PPI 30.
	gic.InitCPU()
	timer.InitSecondary()

	psci.DSB()
	(*volatile.Register32)(unsafe.Pointer(&cores[coreID].Online)).Set(1)
	hwAtomicAdd64(&onlineCnt, 1)
	cpuSEV()

	// Unmask IRQs and enter the SMP scheduler loop to execute real tasks.
	sched.SecondaryLoop(int(coreID))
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

// Snapshot returns per-core hardware, workload, and SMP scheduler telemetry
// for `cores`, `/proc/cpuinfo`, and GUI Monitor.
func Snapshot() [MaxCores]CoreInfo {
	psci.DSB()
	snap := cores
	for i := 0; i < MaxCores; i++ {
		cs := sched.GetCPUStats(i)
		snap[i].Ticks = timer.CoreTicks(i)
		snap[i].Switches = cs.Switches
		snap[i].SchedRuns = cs.SchedRuns
	}
	return snap
}

func primeWorker(jobIdx uintptr) {
	j := benchJobs[jobIdx]
	cnt := countPrimesRange(j.start, j.end)

	cid := readCoreID()
	if cid < MaxCores {
		hwAtomicAdd64(&cores[cid].JobsDone, 1)
		(*volatile.Register64)(unsafe.Pointer(&cores[cid].LastPrimes)).Set(cnt)
	}

	state := psci.SaveAndDisableIRQs()
	mm.RawSpinLock(&benchLock)
	benchTotal += cnt
	if benchRemain > 0 {
		benchRemain--
	}
	done := benchRemain == 0
	mm.RawSpinUnlock(&benchLock)
	psci.RestoreIRQs(state)

	if done {
		sched.WakeAll(uintptr(unsafe.Pointer(&benchRemain)))
	}
}

// RunPrimeBench counts all prime numbers in [2, limit) in parallel across all
// online Cortex-A53 cores by dispatching real SMP scheduler worker tasks and
// synchronizing via ARMv8 hardware spinlocks and scheduler wait-queues.
func RunPrimeBench(limit uint64) (totalPrimes uint64, elapsedMs uint64, activeCores int) {
	// Serialize concurrent RunPrimeBench invocations cleanly without blocking IRQs.
	for {
		st := psci.SaveAndDisableIRQs()
		mm.RawSpinLock(&benchRunMu)
		if benchActive == 0 {
			benchActive = 1
			mm.RawSpinUnlock(&benchRunMu)
			psci.RestoreIRQs(st)
			break
		}
		mm.RawSpinUnlock(&benchRunMu)
		psci.RestoreIRQs(st)
		sched.Yield()
	}

	t0 := timer.UptimeMs()
	activeCores = OnlineCount()
	if activeCores <= 0 {
		st := psci.SaveAndDisableIRQs()
		mm.RawSpinLock(&benchRunMu)
		benchActive = 0
		mm.RawSpinUnlock(&benchRunMu)
		psci.RestoreIRQs(st)
		return 0, 0, 0
	}

	st := psci.SaveAndDisableIRQs()
	mm.RawSpinLock(&benchLock)
	benchTotal = 0
	benchRemain = uint64(activeCores)
	mm.RawSpinUnlock(&benchLock)
	psci.RestoreIRQs(st)

	chunk := limit / uint64(activeCores)

	// Spawn activeCores-1 real parallel worker tasks on the SMP scheduler.
	// SpawnArg kicks idle cores via GICv2 SGI 0 immediately!
	for idx := 1; idx < activeCores; idx++ {
		lo := uint64(idx) * chunk
		hi := lo + chunk
		if idx == activeCores-1 {
			hi = limit
		}
		benchJobs[idx] = primeJob{start: lo, end: hi}
		if sched.SpawnArg(primeNames[idx], primeWorker, uintptr(idx)) == 0 {
			// Task table full fallback: compute inline below.
			cnt := countPrimesRange(lo, hi)
			st := psci.SaveAndDisableIRQs()
			mm.RawSpinLock(&benchLock)
			benchTotal += cnt
			benchRemain--
			mm.RawSpinUnlock(&benchLock)
			psci.RestoreIRQs(st)
		}
	}

	// Current core computes chunk 0 simultaneously with the spawned workers.
	hi0 := chunk
	if activeCores == 1 {
		hi0 = limit
	}
	cnt0 := countPrimesRange(2, hi0)
	cid0 := readCoreID()
	if cid0 < MaxCores {
		hwAtomicAdd64(&cores[cid0].JobsDone, 1)
		(*volatile.Register64)(unsafe.Pointer(&cores[cid0].LastPrimes)).Set(cnt0)
	}

	waitKey := uintptr(unsafe.Pointer(&benchRemain))
	state := psci.SaveAndDisableIRQs()
	mm.RawSpinLock(&benchLock)
	benchTotal += cnt0
	if benchRemain > 0 {
		benchRemain--
	}
	for benchRemain > 0 {
		sched.BlockUnlock(waitKey, &benchLock)
		mm.RawSpinLock(&benchLock)
	}
	total := benchTotal
	mm.RawSpinUnlock(&benchLock)
	psci.RestoreIRQs(state)

	st2 := psci.SaveAndDisableIRQs()
	mm.RawSpinLock(&benchRunMu)
	benchActive = 0
	mm.RawSpinUnlock(&benchRunMu)
	psci.RestoreIRQs(st2)

	psci.DSB()
	t1 := timer.UptimeMs()
	return total, t1 - t0, activeCores
}

// StressResult summarizes a multi-core concurrent Go-heap & scheduler stress test.
type StressResult struct {
	Workers     int
	TotalAllocs uint64
	Corruptions uint64
	CoreHits    [MaxCores]uint64
	ElapsedMs   uint64
}

const (
	maxStressWorkers = 8
	maxStressIters   = 256
)

var (
	stressMu       uint32
	stressRemain   uint64
	stressCorrupt  uint64
	stressCoreHits [MaxCores]uint64
	stressIters    int
	stressBufs     [maxStressWorkers][maxStressIters][]byte
	stressNames    = [maxStressWorkers]string{
		"alloc-0", "alloc-1", "alloc-2", "alloc-3",
		"alloc-4", "alloc-5", "alloc-6", "alloc-7",
	}
)

func stressWorker(workerID uintptr) {
	w := int(workerID)
	iters := stressIters

	for i := 0; i < iters; i++ {
		cid := readCoreID()
		if cid < MaxCores {
			hwAtomicAdd64(&stressCoreHits[cid], 1)
		}
		sz := 32 + ((w*17 + i*13) % 192)
		buf := make([]byte, sz)
		tag := byte((w*37 + i*11 + 1) & 0xFF)
		for k := 0; k < sz; k++ {
			buf[k] = tag ^ byte(k)
		}
		stressBufs[w][i] = buf
		if (i & 15) == 15 {
			sched.Yield()
		}
	}

	var bad uint64
	for i := 0; i < iters; i++ {
		buf := stressBufs[w][i]
		sz := 32 + ((w*17 + i*13) % 192)
		if len(buf) != sz {
			bad++
			continue
		}
		tag := byte((w*37 + i*11 + 1) & 0xFF)
		for k := 0; k < sz; k++ {
			if buf[k] != (tag ^ byte(k)) {
				bad++
				break
			}
		}
	}
	if bad > 0 {
		hwAtomicAdd64(&stressCorrupt, bad)
	}

	state := psci.SaveAndDisableIRQs()
	mm.RawSpinLock(&stressMu)
	if stressRemain > 0 {
		stressRemain--
	}
	done := stressRemain == 0
	mm.RawSpinUnlock(&stressMu)
	psci.RestoreIRQs(state)

	if done {
		sched.WakeAll(uintptr(unsafe.Pointer(&stressRemain)))
	}
}

// RunAllocStress spawns parallel Go-allocating tasks across all online cores,
// writes unique per-task byte patterns into every slice, forces yields/migrations,
// and verifies zero heap corruption or overlapping allocations.
func RunAllocStress(workers, itersPerWorker int) StressResult {
	if workers < 1 {
		workers = 1
	}
	if workers > maxStressWorkers {
		workers = maxStressWorkers
	}
	if itersPerWorker < 1 {
		itersPerWorker = 1
	}
	if itersPerWorker > maxStressIters {
		itersPerWorker = maxStressIters
	}

	t0 := timer.UptimeMs()
	stressIters = itersPerWorker
	stressCorrupt = 0
	for i := 0; i < MaxCores; i++ {
		stressCoreHits[i] = 0
	}
	for w := 0; w < workers; w++ {
		for i := 0; i < itersPerWorker; i++ {
			stressBufs[w][i] = nil
		}
	}

	state := psci.SaveAndDisableIRQs()
	mm.RawSpinLock(&stressMu)
	stressRemain = uint64(workers)
	mm.RawSpinUnlock(&stressMu)
	psci.RestoreIRQs(state)

	for w := 1; w < workers; w++ {
		if sched.SpawnArg(stressNames[w], stressWorker, uintptr(w)) == 0 {
			stressWorker(uintptr(w))
		}
	}
	stressWorker(0)

	waitKey := uintptr(unsafe.Pointer(&stressRemain))
	state = psci.SaveAndDisableIRQs()
	mm.RawSpinLock(&stressMu)
	for stressRemain > 0 {
		sched.BlockUnlock(waitKey, &stressMu)
		mm.RawSpinLock(&stressMu)
	}
	mm.RawSpinUnlock(&stressMu)
	psci.RestoreIRQs(state)

	// Clear references so slices don't linger in BSS table.
	for w := 0; w < workers; w++ {
		for i := 0; i < itersPerWorker; i++ {
			stressBufs[w][i] = nil
		}
	}

	return StressResult{
		Workers:     workers,
		TotalAllocs: uint64(workers * itersPerWorker),
		Corruptions: stressCorrupt,
		CoreHits:    stressCoreHits,
		ElapsedMs:   timer.UptimeMs() - t0,
	}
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
