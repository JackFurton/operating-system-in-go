// Package sched implements GoOS's preemptive round-robin kernel task scheduler.
//
// Each task gets its own 64 KiB kernel stack allocated from the PMM and runs in
// EL1. The ARM Generic Timer (100 Hz) drives preemptive time-slicing via
// trap.SetPostIRQHook, while tasks can also cooperatively Yield() or SleepMs().
package sched

import (
	"unsafe"

	"github.com/JackFurton/operating-system-in-go/pkg/mm"
	"github.com/JackFurton/operating-system-in-go/pkg/psci"
	"github.com/JackFurton/operating-system-in-go/pkg/timer"
	"github.com/JackFurton/operating-system-in-go/pkg/trap"
)

const (
	MaxTasks        = 32
	TaskStackPages  = 16 // 16 * 4 KiB = 64 KiB per kernel task stack
	TaskStackBytes  = uintptr(TaskStackPages) * mm.PageSize
	TimeSliceTicks  = 2 // 20 ms per time quantum at 100 Hz
)

// TaskState describes a task's lifecycle state.
type TaskState uint8

const (
	StateUnused TaskState = iota
	StateReady
	StateRunning
	StateSleeping
	StateDead
)

func (s TaskState) String() string {
	switch s {
	case StateReady:
		return "READY"
	case StateRunning:
		return "RUNNING"
	case StateSleeping:
		return "SLEEPING"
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
	_pad     uint64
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
	id         uint32
	name       string
	state      TaskState
	ctx        Context
	fn         func()
	stackBase  uintptr // 0 for boot task (uses linker boot stack)
	wakeTick   uint64
	ticksRun   uint64
	switches   uint64
	isIdle     bool
}

//export contextSwitch
func contextSwitch(oldCtx, newCtx *Context)

//go:extern taskTrampoline
var taskTrampolineSym [0]byte

var (
	tasks          [MaxTasks]task
	currentIdx     int
	nextTID        uint32 = 1
	sliceRemaining uint64 = TimeSliceTicks
	needResched    bool
	totalSwitches  uint64
	initialized    bool
)

// Init converts the currently executing boot flow into Task 1 ("kernel") and
// spawns the idle task (Task 2, "idle"), then hooks timer & post-IRQ preemption.
func Init() {
	state := psci.SaveAndDisableIRQs()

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
	spawnLocked("idle", idleLoop, true)

	timer.SetTickHook(onTimerTick)
	trap.SetPostIRQHook(onPostIRQ)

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
	id := spawnLocked(name, fn, false)
	psci.RestoreIRQs(state)
	return id
}

func spawnLocked(name string, fn func(), isIdle bool) uint32 {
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
		id:        id,
		name:      name,
		state:     StateReady,
		fn:        fn,
		stackBase: stackBase,
		isIdle:    isIdle,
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
	if fn != nil {
		fn()
	}
	Exit()
}

// Exit terminates the calling task and immediately schedules another task.
func Exit() {
	psci.DisableIRQs()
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
	tasks[currentIdx].wakeTick = timer.Ticks() + ticks
	tasks[currentIdx].state = StateSleeping
	scheduleLocked()
	psci.RestoreIRQs(state)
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
func Tasks() []TaskInfo {
	state := psci.SaveAndDisableIRQs()
	reapDeadLocked()
	var out []TaskInfo
	for i := 0; i < MaxTasks; i++ {
		t := &tasks[i]
		if t.state == StateUnused {
			continue
		}
		sb := TaskStackBytes
		if t.stackBase == 0 {
			sb = 256 * 1024
		}
		out = append(out, TaskInfo{
			ID:         t.id,
			Name:       t.name,
			State:      t.state,
			TicksRun:   t.ticksRun,
			Switches:   t.switches,
			StackBase:  t.stackBase,
			StackBytes: sb,
		})
	}
	psci.RestoreIRQs(state)
	return out
}

// onTimerTick runs inside the ARM timer IRQ (IRQs masked, before EOI).
func onTimerTick() {
	if !initialized {
		return
	}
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
		return
	}

	if sliceRemaining > 0 {
		sliceRemaining--
	}
	if sliceRemaining == 0 {
		needResched = true
	}
}

// onPostIRQ runs right after GICC_EOIR with IRQs still masked.
func onPostIRQ() {
	if !initialized || !needResched {
		return
	}
	needResched = false
	if tasks[currentIdx].state == StateRunning {
		tasks[currentIdx].state = StateReady
	}
	scheduleLocked()
}

// scheduleLocked picks the next runnable task (round-robin, preferring non-idle)
// and performs the AArch64 context switch. Must be called with IRQs masked.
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
			return
		}
	}

	sliceRemaining = TimeSliceTicks
	if nextIdx == currentIdx {
		tasks[currentIdx].state = StateRunning
		return
	}

	prevIdx := currentIdx
	currentIdx = nextIdx
	tasks[nextIdx].state = StateRunning
	tasks[nextIdx].switches++
	totalSwitches++

	contextSwitch(&tasks[prevIdx].ctx, &tasks[nextIdx].ctx)
}
