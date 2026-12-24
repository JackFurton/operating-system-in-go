// Package sched implements GoOS's 4-core SMP preemptive round-robin kernel
// task scheduler.
//
// Each task gets its own 64 KiB kernel stack allocated from the PMM and runs in
// EL1 (or transitions into an isolated EL0 user address space via TTBR0_EL1).
// All online Cortex-A53 cores (0..3) run independent 100 Hz ARM Generic Timer
// ticks and reschedule via GICv2 SGI 0 IPIs with strict per-CPU ownership
// (`onCPU`) so no two cores can ever execute the same task or stack simultaneously.
package sched

import (
	"runtime/volatile"
	"unsafe"

	"github.com/JackFurton/operating-system-in-go/pkg/gic"
	"github.com/JackFurton/operating-system-in-go/pkg/mm"
	"github.com/JackFurton/operating-system-in-go/pkg/psci"
	"github.com/JackFurton/operating-system-in-go/pkg/timer"
	"github.com/JackFurton/operating-system-in-go/pkg/trap"
)

const (
	MaxCPUs        = 4
	MaxTasks       = 64
	TaskStackPages = 16 // 16 * 4 KiB = 64 KiB per kernel task stack
	TaskStackBytes = uintptr(TaskStackPages) * mm.PageSize
	TimeSliceTicks = 2 // 20 ms per time quantum at 100 Hz
)

// TaskState describes a task's lifecycle state.
type TaskState uint8

const (
	StateUnused TaskState = iota
	StateReady
	StateRunning
	StateSleeping
	StateDead
	StateBlocked
)

func (s TaskState) String() string {
	switch s {
	case StateReady:
		return "READY"
	case StateRunning:
		return "RUNNING"
	case StateSleeping:
		return "SLEEPING"
	case StateBlocked:
		return "BLOCKED"
	case StateDead:
		return "DEAD"
	default:
		return "UNUSED"
	}
}

// Context matches the exact register offsets saved/restored by contextSwitch in context.S.
type Context struct {
	X19, X20 uint64
	X21, X22 uint64
	X23, X24 uint64
	X25, X26 uint64
	X27, X28 uint64
	FP, LR   uint64
	SP       uint64
	SP_EL0   uint64
	D8, D9   uint64
	D10, D11 uint64
	D12, D13 uint64
	D14, D15 uint64
}

// TaskInfo is a read-only snapshot of a task for `ps` and `/proc/tasks`.
type TaskInfo struct {
	ID         uint32
	Name       string
	State      TaskState
	TicksRun   uint64
	Switches   uint64
	StackBase  uintptr
	StackBytes uintptr
}

// CPUStats reports per-core scheduler activity.
type CPUStats struct {
	Online    bool
	Ticks     uint64
	Switches  uint64
	SchedRuns uint64
	CurTID    uint32
}

type cpuState struct {
	online         uint32
	currentIdx     int
	prevIdx        int
	idleIdx        int
	sliceRemaining uint64
	needResched    uint32
	activeTTBR0    uint64
	switches       uint64
	ticks          uint64
	schedRuns      uint64
	inIdle         uint32
}

type task struct {
	id          uint32
	name        string
	state       TaskState
	ctx         Context
	fn          func()
	fnArg       func(uintptr)
	arg         uintptr
	stackBase   uintptr // 0 for boot task or secondary core boot stack
	ttbr0       uint64  // 0 = kernel root page table; non-zero = per-process EL0 L1 table
	waitChan    uintptr
	wakeTick    uint64
	ticksRun    uint64
	switches    uint64
	exitCode    int64
	killed      uint32
	isIdle      bool
	userManaged bool // true for EL0 process tasks that own a TTBR0 table & teardown path
	onCPU       int8 // -1 if not currently executing on any CPU; 0..3 = owning CPU
	pinCPU      int8 // -1 if free to run on any CPU; 0..3 = pinned to that CPU
}

//export contextSwitch
func contextSwitch(oldCtx, newCtx *Context)

//export readCoreID
func readCoreID() uint64

//go:extern taskTrampoline
var taskTrampolineSym [0]byte

var idleNames = [MaxCPUs]string{"idle", "idle1", "idle2", "idle3"}

var (
	tasks         [MaxTasks]task
	tasksSnapRing [8][MaxTasks]TaskInfo
	tasksSnapIdx  uint32
	perCPU        [MaxCPUs]cpuState
	nextTID       uint32 = 1
	rrCursor      int
	kickCursor    int
	totalSwitches uint64
	initialized   bool
	schedLock     uint32
)

func currentCPU() int {
	cid := int(readCoreID())
	if cid < 0 || cid >= MaxCPUs {
		return 0
	}
	return cid
}

// Init converts the currently executing boot flow on Core 0 into Task 1 ("kernel")
// and spawns Core 0's idle task (Task 2, "idle"), then hooks timer, SGI 0, and
// post-IRQ preemption.
func Init() {
	state := psci.SaveAndDisableIRQs()
	mm.RawSpinLock(&schedLock)

	for i := range tasks {
		tasks[i] = task{onCPU: -1, pinCPU: -1}
	}
	for i := range perCPU {
		perCPU[i] = cpuState{
			currentIdx: -1,
			prevIdx:    -1,
			idleIdx:    -1,
		}
	}

	// Slot 0: Core 0 boot execution becomes Task 1 ("kernel").
	tasks[0] = task{
		id:     nextTID,
		name:   "kernel",
		state:  StateRunning,
		onCPU:  0,
		pinCPU: -1,
	}
	nextTID++

	// Slot 1: Core 0 dedicated idle task.
	idleSlot := spawnLocked(idleNames[0], idleLoop, nil, 0, 0, false, true, 0)

	perCPU[0] = cpuState{
		online:         1,
		currentIdx:     0,
		prevIdx:        -1,
		idleIdx:        idleSlot,
		sliceRemaining: TimeSliceTicks,
		activeTTBR0:    uint64(mm.RootTableAddr()),
	}
	initialized = true

	timer.SetTickHook(onTimerTick)
	trap.RegisterIRQ(gic.SGIResched, onReschedSGI)
	trap.SetPostIRQHook(onPostIRQ)

	mm.RawSpinUnlock(&schedLock)
	psci.RestoreIRQs(state)
}

// SecondaryLoop registers a secondary core (1..3) with the SMP scheduler using
// its boot stack as its dedicated idle task, unmasks IRQs, and enters the idle
// scheduling loop. Never returns.
func SecondaryLoop(cpuID int) {
	if cpuID <= 0 || cpuID >= MaxCPUs {
		for {
			psci.WFI()
		}
	}

	psci.DisableIRQs()
	mm.RawSpinLock(&schedLock)

	slot := -1
	for i := 0; i < MaxTasks; i++ {
		if tasks[i].state == StateUnused {
			slot = i
			break
		}
	}
	if slot < 0 {
		mm.RawSpinUnlock(&schedLock)
		for {
			psci.WFI()
		}
	}

	id := nextTID
	nextTID++
	tasks[slot] = task{
		id:        id,
		name:      idleNames[cpuID],
		state:     StateRunning,
		stackBase: 0, // uses secondary core's PMM boot stack
		isIdle:    true,
		onCPU:     int8(cpuID),
		pinCPU:    int8(cpuID),
	}

	perCPU[cpuID] = cpuState{
		online:         1,
		currentIdx:     slot,
		prevIdx:        -1,
		idleIdx:        slot,
		sliceRemaining: TimeSliceTicks,
		activeTTBR0:    uint64(mm.RootTableAddr()),
		inIdle:         1,
	}
	psci.DSB()
	mm.RawSpinUnlock(&schedLock)

	psci.EnableIRQs()
	idleLoop()
}

// CPUOnline reports whether cpuID has joined the SMP scheduler.
func CPUOnline(cpuID int) bool {
	if cpuID < 0 || cpuID >= MaxCPUs {
		return false
	}
	return (*volatile.Register32)(unsafe.Pointer(&perCPU[cpuID].online)).Get() != 0
}

// GetCPUStats returns a snapshot of scheduler activity for cpuID (0..3).
func GetCPUStats(cpuID int) CPUStats {
	if cpuID < 0 || cpuID >= MaxCPUs || !initialized {
		return CPUStats{}
	}
	state := psci.SaveAndDisableIRQs()
	mm.RawSpinLock(&schedLock)
	c := &perCPU[cpuID]
	var tid uint32
	if c.currentIdx >= 0 && c.currentIdx < MaxTasks {
		tid = tasks[c.currentIdx].id
	}
	st := CPUStats{
		Online:    c.online != 0,
		Ticks:     c.ticks,
		Switches:  c.switches,
		SchedRuns: c.schedRuns,
		CurTID:    tid,
	}
	mm.RawSpinUnlock(&schedLock)
	psci.RestoreIRQs(state)
	return st
}

func idleLoop() {
	for {
		idleWait()
	}
}

// idleWait checks for runnable tasks under schedLock; if none exist, enters WFI
// with IRQs masked (ARMv8 WFI wakes on any pending IRQ/SGI even when PSTATE.I=1)
// and then restores IRQs so no wakeup IPI can ever be lost between check and WFI.
func idleWait() {
	state := psci.SaveAndDisableIRQs()
	mm.RawSpinLock(&schedLock)
	cpu := currentCPU()
	if hasRunnableForCPULocked(cpu) {
		cur := perCPU[cpu].currentIdx
		if tasks[cur].state == StateRunning {
			tasks[cur].state = StateReady
		}
		scheduleLocked(cpu)
		psci.RestoreIRQs(state)
		return
	}
	perCPU[cpu].inIdle = 1
	mm.RawSpinUnlock(&schedLock)
	psci.WFI()
	psci.RestoreIRQs(state)
}

// Spawn creates a new runnable kernel task with its own 64 KiB PMM stack.
// Returns the task ID (or 0 if the task table or memory is full).
func Spawn(name string, fn func()) uint32 {
	state := psci.SaveAndDisableIRQs()
	mm.RawSpinLock(&schedLock)
	slot := spawnLocked(name, fn, nil, 0, 0, false, false, -1)
	var id uint32
	var wakeMask uint8
	if slot >= 0 {
		id = tasks[slot].id
		wakeMask = pickIdleCPUMaskLocked(currentCPU(), 1, 0)
	}
	mm.RawSpinUnlock(&schedLock)
	psci.RestoreIRQs(state)
	if wakeMask != 0 {
		gic.SendSGI(gic.SGIResched, wakeMask)
	}
	return id
}

// SpawnOnCPU creates a new runnable kernel task pinned to cpuID (0..MaxCPUs-1).
// Passing a negative cpuID allows the task to run on any online CPU.
func SpawnOnCPU(name string, fn func(), cpuID int) uint32 {
	pin := int8(-1)
	if cpuID >= 0 && cpuID < MaxCPUs {
		pin = int8(cpuID)
	}
	state := psci.SaveAndDisableIRQs()
	mm.RawSpinLock(&schedLock)
	slot := spawnLocked(name, fn, nil, 0, 0, false, false, pin)
	var id uint32
	var wakeMask uint8
	if slot >= 0 {
		id = tasks[slot].id
		caller := currentCPU()
		if pin >= 0 {
			if int(pin) != caller && perCPU[pin].online != 0 && perCPU[pin].inIdle != 0 {
				wakeMask = 1 << uint(pin)
			}
		} else {
			wakeMask = pickIdleCPUMaskLocked(caller, 1, 0)
		}
	}
	mm.RawSpinUnlock(&schedLock)
	psci.RestoreIRQs(state)
	if wakeMask != 0 {
		gic.SendSGI(gic.SGIResched, wakeMask)
	}
	return id
}

// SpawnArg creates a new runnable kernel task passing an opaque uintptr argument
// without allocating a closure on the Go heap.
func SpawnArg(name string, fn func(uintptr), arg uintptr) uint32 {
	state := psci.SaveAndDisableIRQs()
	mm.RawSpinLock(&schedLock)
	slot := spawnLocked(name, nil, fn, arg, 0, false, false, -1)
	var id uint32
	var wakeMask uint8
	if slot >= 0 {
		id = tasks[slot].id
		wakeMask = pickIdleCPUMaskLocked(currentCPU(), 1, 0)
	}
	mm.RawSpinUnlock(&schedLock)
	psci.RestoreIRQs(state)
	if wakeMask != 0 {
		gic.SendSGI(gic.SGIResched, wakeMask)
	}
	return id
}

// SpawnArgWithTTBR0 creates a new runnable user-managed task bound at birth to
// a per-process EL0 L1 page table so Kill() always lets the task run its teardown.
func SpawnArgWithTTBR0(name string, fn func(uintptr), arg uintptr, ttbr0 uint64) uint32 {
	state := psci.SaveAndDisableIRQs()
	mm.RawSpinLock(&schedLock)
	slot := spawnLocked(name, nil, fn, arg, ttbr0, true, false, -1)
	var id uint32
	var wakeMask uint8
	if slot >= 0 {
		id = tasks[slot].id
		wakeMask = pickIdleCPUMaskLocked(currentCPU(), 1, 0)
	}
	mm.RawSpinUnlock(&schedLock)
	psci.RestoreIRQs(state)
	if wakeMask != 0 {
		gic.SendSGI(gic.SGIResched, wakeMask)
	}
	return id
}

func spawnLocked(name string, fn func(), fnArg func(uintptr), arg uintptr, ttbr0 uint64, userManaged bool, isIdle bool, pinCPU int8) int {
	reapDeadLocked()

	slot := -1
	for i := 0; i < MaxTasks; i++ {
		if tasks[i].state == StateUnused {
			slot = i
			break
		}
	}
	if slot < 0 {
		return -1
	}

	stackBase, ok := mm.AllocPages(TaskStackPages)
	if !ok {
		return -1
	}
	stackTop := (stackBase + TaskStackBytes) &^ 15

	id := nextTID
	nextTID++

	tasks[slot] = task{
		id:          id,
		name:        name,
		state:       StateReady,
		fn:          fn,
		fnArg:       fnArg,
		arg:         arg,
		stackBase:   stackBase,
		ttbr0:       ttbr0,
		userManaged: userManaged,
		isIdle:      isIdle,
		onCPU:       -1,
		pinCPU:      pinCPU,
		ctx: Context{
			SP: uint64(stackTop),
			LR: uint64(uintptr(unsafe.Pointer(&taskTrampolineSym))),
		},
	}
	return slot
}

func reapDeadLocked() {
	for i := 0; i < MaxTasks; i++ {
		if tasks[i].state == StateDead && tasks[i].onCPU < 0 {
			if tasks[i].stackBase != 0 {
				mm.FreePages(tasks[i].stackBase, TaskStackPages)
			}
			tasks[i] = task{onCPU: -1, pinCPU: -1}
		}
	}
}

func hasRunnableForCPULocked(cpu int) bool {
	for i := 0; i < MaxTasks; i++ {
		t := &tasks[i]
		if t.state == StateReady && !t.isIdle && t.onCPU < 0 && (t.pinCPU < 0 || int(t.pinCPU) == cpu) {
			return true
		}
	}
	return false
}

func pickIdleCPUMaskLocked(callerCPU int, count int, excludeMask uint8) uint8 {
	if count <= 0 {
		return 0
	}
	var mask uint8
	picked := 0
	for i := 0; i < MaxCPUs && picked < count; i++ {
		c := (kickCursor + i) % MaxCPUs
		if c == callerCPU || (excludeMask&(1<<uint(c))) != 0 {
			continue
		}
		if perCPU[c].online != 0 && perCPU[c].inIdle != 0 {
			mask |= 1 << uint(c)
			picked++
			kickCursor = (c + 1) % MaxCPUs
		}
	}
	return mask
}

func recordWokenTargetLocked(callerCPU int, pinCPU int8, wakeMask *uint8, unpinnedCount *int) {
	if pinCPU >= 0 && int(pinCPU) < MaxCPUs {
		p := int(pinCPU)
		if p == callerCPU {
			cur := perCPU[callerCPU].currentIdx
			if cur >= 0 && tasks[cur].isIdle {
				(*volatile.Register32)(unsafe.Pointer(&perCPU[callerCPU].needResched)).Set(1)
			}
		} else if perCPU[p].online != 0 && perCPU[p].inIdle != 0 {
			*wakeMask |= 1 << uint(p)
		}
		return
	}
	*unpinnedCount++
}

func finalizeWakeMaskLocked(callerCPU int, wakeMask uint8, unpinnedCount int) uint8 {
	if unpinnedCount <= 0 {
		return wakeMask
	}
	rem := unpinnedCount
	cur := perCPU[callerCPU].currentIdx
	if cur >= 0 && tasks[cur].isIdle {
		(*volatile.Register32)(unsafe.Pointer(&perCPU[callerCPU].needResched)).Set(1)
		rem--
	}
	if rem > 0 {
		wakeMask |= pickIdleCPUMaskLocked(callerCPU, rem, wakeMask)
	}
	return wakeMask
}

// finishSwitchLocked clears the previous task's onCPU ownership on the current
// CPU and releases schedLock after contextSwitch has moved onto the new stack.
func finishSwitchLocked() {
	cpu := currentCPU()
	prev := perCPU[cpu].prevIdx
	if prev >= 0 && prev < MaxTasks {
		tasks[prev].onCPU = -1
	}
	perCPU[cpu].prevIdx = -1
	mm.RawSpinUnlock(&schedLock)
}

//export goosFinishSwitch
func goosFinishSwitch() {
	finishSwitchLocked()
}

//export goosTaskEntry
func goosTaskEntry() {
	state := psci.SaveAndDisableIRQs()
	mm.RawSpinLock(&schedLock)
	cur := perCPU[currentCPU()].currentIdx
	fn := tasks[cur].fn
	fnArg := tasks[cur].fnArg
	arg := tasks[cur].arg
	mm.RawSpinUnlock(&schedLock)
	psci.RestoreIRQs(state)

	if fn != nil {
		fn()
	} else if fnArg != nil {
		fnArg(arg)
	}
	Exit()
}

// Exit terminates the calling task with status 0 and schedules another task.
func Exit() {
	ExitWithCode(0)
}

// ExitWithCode terminates the calling task with the given exit status.
func ExitWithCode(code int64) {
	psci.DisableIRQs()
	mm.RawSpinLock(&schedLock)
	cpu := currentCPU()
	cur := perCPU[cpu].currentIdx
	tasks[cur].exitCode = code
	tasks[cur].ttbr0 = 0
	tasks[cur].waitChan = 0
	tasks[cur].state = StateDead
	scheduleLocked(cpu)
	// Unreachable.
	for {
		psci.WFI()
	}
}

// Yield voluntarily gives up the CPU to the next ready task.
func Yield() {
	if !initialized {
		return
	}
	state := psci.SaveAndDisableIRQs()
	mm.RawSpinLock(&schedLock)
	cpu := currentCPU()
	cur := perCPU[cpu].currentIdx
	if tasks[cur].state == StateRunning {
		tasks[cur].state = StateReady
	}
	scheduleLocked(cpu)
	psci.RestoreIRQs(state)
}

// SleepMs puts the calling task into StateSleeping for at least ms milliseconds.
func SleepMs(ms uint64) {
	if !initialized {
		timer.SleepMs(ms)
		return
	}
	if ms == 0 {
		Yield()
		return
	}
	ticks := (ms*timer.TickHz + 999) / 1000
	if ticks == 0 {
		ticks = 1
	}

	state := psci.SaveAndDisableIRQs()
	mm.RawSpinLock(&schedLock)
	cpu := currentCPU()
	cur := perCPU[cpu].currentIdx
	if tasks[cur].state == StateDead {
		scheduleLocked(cpu)
		psci.RestoreIRQs(state)
		return
	}
	if (*volatile.Register32)(unsafe.Pointer(&tasks[cur].killed)).Get() != 0 {
		mm.RawSpinUnlock(&schedLock)
		psci.RestoreIRQs(state)
		return
	}
	tasks[cur].wakeTick = timer.Ticks() + ticks
	tasks[cur].state = StateSleeping
	scheduleLocked(cpu)
	psci.RestoreIRQs(state)
}

// BlockCurrent puts the calling task into StateBlocked waiting on key until
// WakeOne(key) or WakeAll(key) marks it runnable again.
func BlockCurrent(key uintptr) {
	if !initialized || key == 0 {
		return
	}
	state := psci.SaveAndDisableIRQs()
	mm.RawSpinLock(&schedLock)
	cpu := currentCPU()
	cur := perCPU[cpu].currentIdx
	if tasks[cur].state == StateDead {
		scheduleLocked(cpu)
		psci.RestoreIRQs(state)
		return
	}
	if (*volatile.Register32)(unsafe.Pointer(&tasks[cur].killed)).Get() != 0 {
		mm.RawSpinUnlock(&schedLock)
		psci.RestoreIRQs(state)
		return
	}
	tasks[cur].waitChan = key
	tasks[cur].state = StateBlocked
	scheduleLocked(cpu)
	psci.RestoreIRQs(state)
}

// BlockUnlock atomically marks the current task blocked on key while releasing
// lockWord under schedLock protection, preventing lost-wakeup races.
// Caller MUST enter with IRQs masked and lockWord held; IRQs remain masked on return.
func BlockUnlock(key uintptr, lockWord *uint32) {
	if !initialized || key == 0 {
		if lockWord != nil {
			mm.RawSpinUnlock(lockWord)
		}
		return
	}
	mm.RawSpinLock(&schedLock)
	cpu := currentCPU()
	cur := perCPU[cpu].currentIdx
	if tasks[cur].state == StateDead {
		if lockWord != nil {
			mm.RawSpinUnlock(lockWord)
		}
		scheduleLocked(cpu)
		return
	}
	if (*volatile.Register32)(unsafe.Pointer(&tasks[cur].killed)).Get() != 0 {
		if lockWord != nil {
			mm.RawSpinUnlock(lockWord)
		}
		mm.RawSpinUnlock(&schedLock)
		return
	}
	tasks[cur].waitChan = key
	tasks[cur].state = StateBlocked
	if lockWord != nil {
		mm.RawSpinUnlock(lockWord)
	}
	scheduleLocked(cpu)
}

// WakeOne transitions a single task blocked on key back to StateReady and kicks
// the pinned or an idle core via SGI 0 if available.
func WakeOne(key uintptr) bool {
	if !initialized || key == 0 {
		return false
	}
	state := psci.SaveAndDisableIRQs()
	mm.RawSpinLock(&schedLock)
	cpu := currentCPU()
	woken := false
	var wakeMask uint8
	unpinned := 0
	for i := 0; i < MaxTasks; i++ {
		if tasks[i].state == StateBlocked && tasks[i].waitChan == key {
			tasks[i].waitChan = 0
			tasks[i].state = StateReady
			recordWokenTargetLocked(cpu, tasks[i].pinCPU, &wakeMask, &unpinned)
			woken = true
			break
		}
	}
	if woken {
		wakeMask = finalizeWakeMaskLocked(cpu, wakeMask, unpinned)
	}
	mm.RawSpinUnlock(&schedLock)
	psci.RestoreIRQs(state)
	if wakeMask != 0 {
		gic.SendSGI(gic.SGIResched, wakeMask)
	}
	return woken
}

// WakeAll transitions every task blocked on key back to StateReady and kicks
// pinned and idle cores via SGI 0.
func WakeAll(key uintptr) int {
	if !initialized || key == 0 {
		return 0
	}
	state := psci.SaveAndDisableIRQs()
	mm.RawSpinLock(&schedLock)
	cpu := currentCPU()
	woken := 0
	var wakeMask uint8
	unpinned := 0
	for i := 0; i < MaxTasks; i++ {
		if tasks[i].state == StateBlocked && tasks[i].waitChan == key {
			tasks[i].waitChan = 0
			tasks[i].state = StateReady
			recordWokenTargetLocked(cpu, tasks[i].pinCPU, &wakeMask, &unpinned)
			woken++
		}
	}
	if woken > 0 {
		wakeMask = finalizeWakeMaskLocked(cpu, wakeMask, unpinned)
	}
	mm.RawSpinUnlock(&schedLock)
	psci.RestoreIRQs(state)
	if wakeMask != 0 {
		gic.SendSGI(gic.SGIResched, wakeMask)
	}
	return woken
}

// SetCurrentTTBR0 binds the current task to a per-process EL0 L1 page table
// (or 0 to revert to the kernel root table) and switches hardware TTBR0_EL1.
func SetCurrentTTBR0(ttbr0 uint64) {
	if !initialized {
		return
	}
	state := psci.SaveAndDisableIRQs()
	mm.RawSpinLock(&schedLock)
	cpu := currentCPU()
	cur := perCPU[cpu].currentIdx
	tasks[cur].ttbr0 = ttbr0
	target := uintptr(ttbr0)
	if target == 0 {
		target = mm.RootTableAddr()
	}
	perCPU[cpu].activeTTBR0 = uint64(target)
	mm.SwitchTTBR0(target)
	mm.RawSpinUnlock(&schedLock)
	psci.RestoreIRQs(state)
}

// Kill terminates (or marks killed for clean EL0 teardown) the task with the given TID.
// Refuses to kill the kernel boot task (slot 0) or any idle task.
func Kill(tid uint32) bool {
	if !initialized || tid == 0 {
		return false
	}
	state := psci.SaveAndDisableIRQs()
	mm.RawSpinLock(&schedLock)
	cpu := currentCPU()
	cur := perCPU[cpu].currentIdx

	for i := 0; i < MaxTasks; i++ {
		if tasks[i].id != tid || tasks[i].state == StateUnused || tasks[i].state == StateDead {
			continue
		}
		if i == 0 || tasks[i].isIdle {
			mm.RawSpinUnlock(&schedLock)
			psci.RestoreIRQs(state)
			return false
		}
		(*volatile.Register32)(unsafe.Pointer(&tasks[i].killed)).Set(1)
		tasks[i].exitCode = -9

		var kickMask uint8
		if tasks[i].onCPU >= 0 && int(tasks[i].onCPU) != cpu {
			kickMask = 1 << uint(tasks[i].onCPU)
		}

		if tasks[i].userManaged {
			// User process task: keep runnable so its start/trap/teardown path
			// frees its user page table and wakes WaitPID without leaking pages.
			if tasks[i].state == StateSleeping || tasks[i].state == StateBlocked {
				tasks[i].waitChan = 0
				tasks[i].state = StateReady
				unpinned := 0
				recordWokenTargetLocked(cpu, tasks[i].pinCPU, &kickMask, &unpinned)
				kickMask = finalizeWakeMaskLocked(cpu, kickMask, unpinned)
			}
			mm.RawSpinUnlock(&schedLock)
			psci.RestoreIRQs(state)
			if kickMask != 0 {
				gic.SendSGI(gic.SGIResched, kickMask)
			}
			return true
		}

		tasks[i].waitChan = 0
		tasks[i].state = StateDead
		if i == cur {
			scheduleLocked(cpu)
		} else {
			mm.RawSpinUnlock(&schedLock)
			if kickMask != 0 {
				gic.SendSGI(gic.SGIResched, kickMask)
			}
		}
		psci.RestoreIRQs(state)
		return true
	}
	mm.RawSpinUnlock(&schedLock)
	psci.RestoreIRQs(state)
	return false
}

// IsKilled reports whether the current task has been marked for termination via Kill().
func IsKilled() bool {
	if !initialized {
		return false
	}
	state := psci.SaveAndDisableIRQs()
	cur := perCPU[currentCPU()].currentIdx
	killed := (*volatile.Register32)(unsafe.Pointer(&tasks[cur].killed)).Get() != 0
	psci.RestoreIRQs(state)
	return killed
}

// CurrentID returns the TID of the currently running task on the calling CPU.
func CurrentID() uint32 {
	if !initialized {
		return 0
	}
	state := psci.SaveAndDisableIRQs()
	cur := perCPU[currentCPU()].currentIdx
	id := tasks[cur].id
	psci.RestoreIRQs(state)
	return id
}

// TotalSwitches returns the total number of context switches across all cores since boot.
func TotalSwitches() uint64 {
	return (*volatile.Register64)(unsafe.Pointer(&totalSwitches)).Get()
}

// Tasks returns a snapshot of all active tasks for `ps` and `/proc/tasks`.
// Uses a rotating fixed buffer ring to avoid leaking-heap allocations on hot paths.
func Tasks() []TaskInfo {
	state := psci.SaveAndDisableIRQs()
	mm.RawSpinLock(&schedLock)
	reapDeadLocked()

	bufIdx := tasksSnapIdx & 7
	tasksSnapIdx++
	n := 0
	for i := 0; i < MaxTasks; i++ {
		t := &tasks[i]
		if t.state == StateUnused {
			continue
		}
		sb := TaskStackBytes
		if t.stackBase == 0 {
			if t.isIdle {
				sb = 32 * 1024
			} else {
				sb = 256 * 1024
			}
		}
		tasksSnapRing[bufIdx][n] = TaskInfo{
			ID:         t.id,
			Name:       t.name,
			State:      t.state,
			TicksRun:   t.ticksRun,
			Switches:   t.switches,
			StackBase:  t.stackBase,
			StackBytes: sb,
		}
		n++
	}
	mm.RawSpinUnlock(&schedLock)
	psci.RestoreIRQs(state)
	return tasksSnapRing[bufIdx][:n]
}

// onReschedSGI handles GICv2 SGI 0 reschedule IPIs on any core.
func onReschedSGI() {
	if !initialized {
		return
	}
	cpu := currentCPU()
	(*volatile.Register32)(unsafe.Pointer(&perCPU[cpu].needResched)).Set(1)
}

// onTimerTick runs inside the ARM timer IRQ on EVERY online core (IRQs masked, before EOI).
func onTimerTick() {
	if !initialized {
		return
	}
	cpu := currentCPU()
	mm.RawSpinLock(&schedLock)
	if perCPU[cpu].online == 0 || perCPU[cpu].currentIdx < 0 {
		mm.RawSpinUnlock(&schedLock)
		return
	}

	perCPU[cpu].ticks++
	curIdx := perCPU[cpu].currentIdx
	tasks[curIdx].ticksRun++

	// Core 0 advances the wall-clock tick counter, so Core 0 wakes expired sleepers
	// and routes reschedule SGIs to pinned targets and idle peer cores.
	var wakeMask uint8
	if cpu == 0 {
		now := timer.Ticks()
		unpinned := 0
		for i := 0; i < MaxTasks; i++ {
			if tasks[i].state == StateSleeping && now >= tasks[i].wakeTick {
				tasks[i].state = StateReady
				recordWokenTargetLocked(cpu, tasks[i].pinCPU, &wakeMask, &unpinned)
			}
		}
		wakeMask = finalizeWakeMaskLocked(cpu, wakeMask, unpinned)
	}

	if tasks[curIdx].isIdle {
		if hasRunnableForCPULocked(cpu) {
			(*volatile.Register32)(unsafe.Pointer(&perCPU[cpu].needResched)).Set(1)
		}
		mm.RawSpinUnlock(&schedLock)
		if wakeMask != 0 {
			gic.SendSGI(gic.SGIResched, wakeMask)
		}
		return
	}

	if perCPU[cpu].sliceRemaining > 0 {
		perCPU[cpu].sliceRemaining--
	}
	if perCPU[cpu].sliceRemaining == 0 {
		(*volatile.Register32)(unsafe.Pointer(&perCPU[cpu].needResched)).Set(1)
	}
	mm.RawSpinUnlock(&schedLock)

	if wakeMask != 0 {
		gic.SendSGI(gic.SGIResched, wakeMask)
	}
}

// onPostIRQ runs right after GICC_EOIR with IRQs still masked.
func onPostIRQ() {
	if !initialized {
		return
	}
	cpu := currentCPU()
	nr := (*volatile.Register32)(unsafe.Pointer(&perCPU[cpu].needResched))
	if nr.Get() == 0 {
		return
	}
	mm.RawSpinLock(&schedLock)
	if perCPU[cpu].online == 0 || nr.Get() == 0 {
		mm.RawSpinUnlock(&schedLock)
		return
	}
	nr.Set(0)
	curIdx := perCPU[cpu].currentIdx
	if tasks[curIdx].state == StateRunning {
		tasks[curIdx].state = StateReady
	}
	scheduleLocked(cpu)
}

// scheduleLocked picks the next runnable task for cpu (round-robin, preferring
// non-idle tasks not owned by any other core), switches TTBR0_EL1 if needed,
// and executes contextSwitch while keeping schedLock held until the target stack
// is active and finishSwitchLocked() clears prev.onCPU and unlocks schedLock.
func scheduleLocked(cpu int) {
	reapDeadLocked()

	curIdx := perCPU[cpu].currentIdx
	idleIdx := perCPU[cpu].idleIdx
	nextIdx := -1

	// Round-robin search preferring non-idle tasks that are not owned by another core.
	start := rrCursor
	for offset := 1; offset <= MaxTasks; offset++ {
		idx := (start + offset) % MaxTasks
		t := &tasks[idx]
		if t.state != StateReady || t.isIdle {
			continue
		}
		if t.onCPU >= 0 && idx != curIdx {
			continue
		}
		if t.pinCPU >= 0 && int(t.pinCPU) != cpu {
			continue
		}
		nextIdx = idx
		rrCursor = idx
		break
	}

	if nextIdx < 0 {
		// Fall back to THIS CPU's dedicated idle task.
		if idleIdx >= 0 && (tasks[idleIdx].state == StateReady || idleIdx == curIdx) {
			nextIdx = idleIdx
		} else if tasks[curIdx].state == StateReady {
			nextIdx = curIdx
		} else {
			mm.RawSpinUnlock(&schedLock)
			return
		}
	}

	perCPU[cpu].sliceRemaining = TimeSliceTicks
	if nextIdx == curIdx {
		tasks[curIdx].state = StateRunning
		tasks[curIdx].onCPU = int8(cpu)
		if tasks[curIdx].isIdle {
			perCPU[cpu].inIdle = 1
		} else {
			perCPU[cpu].inIdle = 0
		}
		mm.RawSpinUnlock(&schedLock)
		return
	}

	prevIdx := curIdx
	nextTTBR0 := tasks[nextIdx].ttbr0
	if nextTTBR0 == 0 {
		nextTTBR0 = uint64(mm.RootTableAddr())
	}

	perCPU[cpu].prevIdx = prevIdx
	perCPU[cpu].currentIdx = nextIdx
	tasks[nextIdx].state = StateRunning
	tasks[nextIdx].onCPU = int8(cpu)
	tasks[nextIdx].switches++
	perCPU[cpu].switches++
	if tasks[nextIdx].isIdle {
		perCPU[cpu].inIdle = 1
	} else {
		perCPU[cpu].inIdle = 0
		perCPU[cpu].schedRuns++
	}
	(*volatile.Register64)(unsafe.Pointer(&totalSwitches)).Set(totalSwitches + 1)

	if nextTTBR0 != perCPU[cpu].activeTTBR0 {
		perCPU[cpu].activeTTBR0 = nextTTBR0
		mm.SwitchTTBR0(uintptr(nextTTBR0))
	}

	// Keep schedLock held across contextSwitch so no other core can pick or reap
	// prevIdx while this CPU is still saving prevIdx's registers on prevIdx's stack.
	contextSwitch(&tasks[prevIdx].ctx, &tasks[nextIdx].ctx)
	finishSwitchLocked()
}
