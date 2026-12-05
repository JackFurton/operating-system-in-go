# Milestone 4: Preemptive Multitasking and Kernel Scheduler

Milestone 4 adds preemptive multitasking in EL1. Each task gets its own 64 KiB PMM-allocated stack and is time-sliced every 20 ms (2 ticks at 100 Hz) by the ARM Generic Timer, even if it loops without calling `sched.Yield()`.

## AArch64 context switch (`kernel/arch/aarch64/context.S`)

`contextSwitch(oldCtx, newCtx)` saves the outgoing task's callee-saved registers and loads the incoming task's:
- General-purpose: `x19..x28`, frame pointer (`x29`), link register (`x30`), and stack pointer (`sp`).
- FP/NEON: `d8..d15`.

Then `ret` branches to the incoming task's `x30` on the incoming task's stack.

One `contextSwitch` handles three cases because IRQs are always masked when it's called:
- Voluntary `sched.Yield()` or `sched.SleepMs()`: masks IRQs, switches out, and restores IRQs when switched back in.
- Timer preemption: `vectors.S` pushes full volatile and NEON state (`x0..x30`, `elr_el1`, `spsr_el1`, `q0..q31`) onto the interrupted task's stack, sends `GICC_EOIR`, and calls `onPostIRQ()` then `contextSwitch()`. When resumed later, `contextSwitch` returns into `goosHandleIRQ`, `RESTORE_CONTEXT`, and `eret`, picking up at the exact interrupted instruction.
- Newly spawned tasks: their initial `LR` points to `taskTrampoline`, which unmasks IRQs (`msr daifclr, #2`) before calling `goosTaskEntry()`.

## Generic kernel IPC (`pkg/ksync/sync.go`)

Since TinyGo's built-in scheduler is disabled (`-scheduler=none`), `pkg/ksync` implements an IRQ-safe `SpinLock` and a bounded generic ring-buffer channel:

```go
ch := ksync.NewChannel[int](4)
ch.Send(42)      // yields if full
val := ch.Recv() // yields until a value arrives
```

## Verifying preemption

The M4 self-test spawns a `cpu-spinner` task running `for !spinDone { spinCount++ }` with no `sched.Yield()`. On a cooperative scheduler that would hang forever. With timer preemption, the spinner runs (>90M iterations in 80 ms) while `producer` and `consumer` pass 20 messages through `ksync.Channel[int]` and the kernel shuts down cleanly.
