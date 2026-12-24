// Package sched implements GoOS's preemptive round-robin kernel task scheduler.
//
// Each task gets its own 64 KiB kernel stack allocated from the PMM and runs in
// EL1 (or transitions into an isolated EL0 user address space via TTBR0_EL1).
// The ARM Generic Timer (100 Hz) drives preemptive time-slicing via
// trap.SetPostIRQHook, while tasks can also cooperatively Yield(), SleepMs(),
// or block on scheduler wait queues without spin-yielding.
package sched

import (
	"unsafe"

	"github.com/JackFurton/operating-system-in-go/pkg/mm"
	"github.com/JackFurton/operating-system-in-go/pkg/psci"
	"github.com/JackFurton/operating-system-in-go/pkg/timer"
	"github.com/JackFurton/operating-system-in-go/pkg/trap"
)

const (
	MaxTasks       = 32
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

type task struct {
	id        uint32
	name      string
	state     TaskState
	ctx       Context
	fn        func()
	fnArg     func(uintptr)
	arg       uintptr
	stackBase uintptr // 0 for boot task (uses linker boot stack)
	ttbr0     uint64  // 0 = kernel root page table; non-zero = per-process EL0 L1 table
	waitChan  uintptr
	wakeTick  uint64
	ticksRun  uint64
	switches  uint64
	exitCode    int64
	killed      bool
	isIdle      bool
	userManaged bool // true for EL0 process tasks that own a TTBR0 table & teardown path
}

//export contextSwitch
func contextSwitch(oldCtx, newCtx *Context)

//go:extern taskTrampoline
var taskTrampolineSym [0]byte

var (
	tasks          [MaxTasks]task
	tasksSnapRing  [4][MaxTasks]TaskInfo
	tasksSnapIdx   uint32
	currentIdx     int
	nextTID        uint32 = 1
	sliceRemaining uint64 = TimeSliceTicks
	needResched    bool
	totalSwitches  uint64
	initialized    bool
	schedLock      uint32
)

// Init converts the currently executing boot flow into Task 1 ("kernel") and
// spawns the idle task (Task 2, "idle"), then hooks timer & post-IRQ preemption.
func Init() {
	state := psci.SaveAndDisableIRQs()
	mm.RawSpinLock(&schedLock)

	for i := range tasks {
		tasks[i] = task{}
	}

	// Slot 0: current boot execution becomes Task 1 ("kernel").
	tasks[0] = task{
		id:    nextTID,
		name:  "kernel",
		state: StateRunning,
	}
	nextTID++
	currentIdx = 0
	sliceRemaining = TimeSliceTicks
	initialized = true

	// Slot 1: idle task runs WFI whenever no other task is runnable.
	spawnLocked("idle", idleLoop, nil, 0, 0, false, true)

	timer.SetTickHook(onTimerTick)
	trap.SetPostIRQHook(onPostIRQ)

	mm.RawSpinUnlock(&schedLock)
	psci.RestoreIRQs(state)
}

func idleLoop() {
	for {
		psci.WFI()
		Yield()
	}
}

// Spawn creates a new runnable kernel task with its own 64 KiB PMM stack.
// Returns the task ID (or 0 if the task table or memory is full).
func Spawn(name string, fn func()) uint32 {
	state := psci.SaveAndDisableIRQs()
	mm.RawSpinLock(&schedLock)
	id := spawnLocked(name, fn, nil, 0, 0, false, false)
	mm.RawSpinUnlock(&schedLock)
	psci.RestoreIRQs(state)
	return id
}

// SpawnArg creates a new runnable kernel task passing an opaque uintptr argument
// without allocating a closure on the Go heap.
func SpawnArg(name string, fn func(uintptr), arg uintptr) uint32 {
	state := psci.SaveAndDisableIRQs()
	mm.RawSpinLock(&schedLock)
	id := spawnLocked(name, nil, fn, arg, 0, false, false)
	mm.RawSpinUnlock(&schedLock)
	psci.RestoreIRQs(state)
	return id
}

// SpawnArgWithTTBR0 creates a new runnable user-managed task bound at birth to
// a per-process EL0 L1 page table so Kill() always lets the task run its teardown.
func SpawnArgWithTTBR0(name string, fn func(uintptr), arg uintptr, ttbr0 uint64) uint32 {
	state := psci.SaveAndDisableIRQs()
	mm.RawSpinLock(&schedLock)
	id := spawnLocked(name, nil, fn, arg, ttbr0, true, false)
	mm.RawSpinUnlock(&schedLock)
	psci.RestoreIRQs(state)
	return id
}

func spawnLocked(name string, fn func(), fnArg func(uintptr), arg uintptr, ttbr0 uint64, userManaged bool, isIdle bool) uint32 {
	reapDeadLocked()

	slot := -1
	for i := 0; i < MaxTasks; i++ {
		if tasks[i].state == StateUnused {
			slot = i
			break
		}
	}
	if slot < 0 {
		return 0
	}

	stackBase, ok := mm.AllocPages(TaskStackPages)
	if !ok {
		return 0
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
		ctx: Context{
			SP: uint64(stackTop),
			LR: uint64(uintptr(unsafe.Pointer(&taskTrampolineSym))),
		},
	}
	return id
}

func reapDeadLocked() {
	for i := 0; i < MaxTasks; i++ {
		if i == currentIdx {
			continue
		}
		if tasks[i].state == StateDead {
			if tasks[i].stackBase != 0 {
				mm.FreePages(tasks[i].stackBase, TaskStackPages)
			}
			tasks[i] = task{}
		}
	}
}

//export goosTaskEntry
func goosTaskEntry() {
	fn := tasks[currentIdx].fn
	fnArg := tasks[currentIdx].fnArg
	arg := tasks[currentIdx].arg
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
	tasks[currentIdx].exitCode = code
	tasks[currentIdx].ttbr0 = 0
	tasks[currentIdx].waitChan = 0
	tasks[currentIdx].state = StateDead
	scheduleLocked()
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
	if tasks[currentIdx].state == StateRunning {
		tasks[currentIdx].state = StateReady
	}
	scheduleLocked()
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
	tasks[currentIdx].wakeTick = timer.Ticks() + ticks
	tasks[currentIdx].state = StateSleeping
	scheduleLocked()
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
	tasks[currentIdx].waitChan = key
	tasks[currentIdx].state = StateBlocked
	scheduleLocked()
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
	tasks[currentIdx].waitChan = key
	tasks[currentIdx].state = StateBlocked
	if lockWord != nil {
		mm.RawSpinUnlock(lockWord)
	}
	scheduleLocked()
}

// WakeOne transitions a single task blocked on key back to StateReady.
func WakeOne(key uintptr) bool {
	if !initialized || key == 0 {
		return false
	}
	state := psci.SaveAndDisableIRQs()
	mm.RawSpinLock(&schedLock)
	woken := false
	for i := 0; i < MaxTasks; i++ {
		if tasks[i].state == StateBlocked && tasks[i].waitChan == key {
			tasks[i].waitChan = 0
			tasks[i].state = StateReady
			woken = true
			break
		}
	}
	if woken && tasks[currentIdx].isIdle {
		needResched = true
	}
	mm.RawSpinUnlock(&schedLock)
	psci.RestoreIRQs(state)
	return woken
}

// WakeAll transitions every task blocked on key back to StateReady.
func WakeAll(key uintptr) int {
	if !initialized || key == 0 {
		return 0
	}
	state := psci.SaveAndDisableIRQs()
	mm.RawSpinLock(&schedLock)
	woken := 0
	for i := 0; i < MaxTasks; i++ {
		if tasks[i].state == StateBlocked && tasks[i].waitChan == key {
			tasks[i].waitChan = 0
			tasks[i].state = StateReady
			woken++
		}
	}
	if woken > 0 && tasks[currentIdx].isIdle {
		needResched = true
	}
	mm.RawSpinUnlock(&schedLock)
	psci.RestoreIRQs(state)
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
	tasks[currentIdx].ttbr0 = ttbr0
	target := uintptr(ttbr0)
	if target == 0 {
		target = mm.RootTableAddr()
	}
	mm.RawSpinUnlock(&schedLock)
	mm.SwitchTTBR0(target)
	psci.RestoreIRQs(state)
}

// Kill terminates (or marks killed for clean EL0 teardown) the task with the given TID.
// Refuses to kill the kernel boot task (slot 0) or the idle task.
func Kill(tid uint32) bool {
	if !initialized || tid == 0 {
		return false
	}
	state := psci.SaveAndDisableIRQs()
	mm.RawSpinLock(&schedLock)
	for i := 0; i < MaxTasks; i++ {
		if tasks[i].id != tid || tasks[i].state == StateUnused || tasks[i].state == StateDead {
			continue
		}
		if i == 0 || tasks[i].isIdle {
			mm.RawSpinUnlock(&schedLock)
			psci.RestoreIRQs(state)
			return false
		}
		tasks[i].killed = true
		tasks[i].exitCode = -9

		if tasks[i].userManaged {
			// User process task: keep runnable so its start/trap/teardown path
			// frees its user page table and wakes WaitPID without leaking pages.
			if tasks[i].state == StateSleeping || tasks[i].state == StateBlocked {
				tasks[i].waitChan = 0
				tasks[i].state = StateReady
			}
			mm.RawSpinUnlock(&schedLock)
			psci.RestoreIRQs(state)
			return true
		}

		tasks[i].waitChan = 0
		tasks[i].state = StateDead
		if i == currentIdx {
			scheduleLocked()
		} else {
			mm.RawSpinUnlock(&schedLock)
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
	return tasks[currentIdx].killed
}

// CurrentID returns the TID of the currently running task.
func CurrentID() uint32 {
	if !initialized {
		return 0
	}
	return tasks[currentIdx].id
}

// TotalSwitches returns the total number of context switches performed since boot.
func TotalSwitches() uint64 {
	return totalSwitches
}

// Tasks returns a snapshot of all active tasks for `ps` and `/proc/tasks`.
// Uses a rotating fixed buffer ring to avoid leaking-heap allocations on hot paths.
func Tasks() []TaskInfo {
	state := psci.SaveAndDisableIRQs()
	mm.RawSpinLock(&schedLock)
	reapDeadLocked()

	bufIdx := tasksSnapIdx & 3
	tasksSnapIdx++
	n := 0
	for i := 0; i < MaxTasks; i++ {
		t := &tasks[i]
		if t.state == StateUnused {
			continue
		}
		sb := TaskStackBytes
		if t.stackBase == 0 {
			sb = 256 * 1024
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

// onTimerTick runs inside the ARM timer IRQ (IRQs masked, before EOI).
func onTimerTick() {
	if !initialized {
		return
	}
	mm.RawSpinLock(&schedLock)
	now := timer.Ticks()
	tasks[currentIdx].ticksRun++

	// Wake any sleeping tasks whose wake deadline has arrived.
	wokeAny := false
	for i := 0; i < MaxTasks; i++ {
		if tasks[i].state == StateSleeping && now >= tasks[i].wakeTick {
			tasks[i].state = StateReady
			wokeAny = true
		}
	}

	// Preempt immediately if currently idling and a real task just woke up.
	if tasks[currentIdx].isIdle && wokeAny {
		needResched = true
		mm.RawSpinUnlock(&schedLock)
		return
	}

	if sliceRemaining > 0 {
		sliceRemaining--
	}
	if sliceRemaining == 0 {
		needResched = true
	}
	mm.RawSpinUnlock(&schedLock)
}

// onPostIRQ runs right after GICC_EOIR with IRQs still masked.
func onPostIRQ() {
	if !initialized || !needResched {
		return
	}
	mm.RawSpinLock(&schedLock)
	if !needResched {
		mm.RawSpinUnlock(&schedLock)
		return
	}
	needResched = false
	if tasks[currentIdx].state == StateRunning {
		tasks[currentIdx].state = StateReady
	}
	scheduleLocked()
}

// scheduleLocked picks the next runnable task (round-robin, preferring non-idle),
// switches TTBR0_EL1 when moving between address spaces, and performs the AArch64
// context switch. Must be called with IRQs masked and schedLock held; unlocks
// schedLock before switching or returning.
func scheduleLocked() {
	reapDeadLocked()

	nextIdx := -1
	idleIdx := -1

	// Round-robin search starting right after currentIdx, preferring non-idle tasks.
	for offset := 1; offset <= MaxTasks; offset++ {
		idx := (currentIdx + offset) % MaxTasks
		if tasks[idx].state == StateReady {
			if tasks[idx].isIdle {
				idleIdx = idx
			} else {
				nextIdx = idx
				break
			}
		}
	}

	if nextIdx < 0 {
		// Fall back to idle task if no regular task is ready.
		if idleIdx >= 0 {
			nextIdx = idleIdx
		} else if tasks[currentIdx].state == StateReady {
			nextIdx = currentIdx
		} else {
			mm.RawSpinUnlock(&schedLock)
			return
		}
	}

	sliceRemaining = TimeSliceTicks
	if nextIdx == currentIdx {
		tasks[currentIdx].state = StateRunning
		mm.RawSpinUnlock(&schedLock)
		return
	}

	prevIdx := currentIdx
	prevTTBR0 := tasks[prevIdx].ttbr0
	if prevTTBR0 == 0 {
		prevTTBR0 = uint64(mm.RootTableAddr())
	}
	nextTTBR0 := tasks[nextIdx].ttbr0
	if nextTTBR0 == 0 {
		nextTTBR0 = uint64(mm.RootTableAddr())
	}

	currentIdx = nextIdx
	tasks[nextIdx].state = StateRunning
	tasks[nextIdx].switches++
	totalSwitches++

	mm.RawSpinUnlock(&schedLock)

	if nextTTBR0 != prevTTBR0 {
		mm.SwitchTTBR0(uintptr(nextTTBR0))
	}

	contextSwitch(&tasks[prevIdx].ctx, &tasks[nextIdx].ctx)
}
