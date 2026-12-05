# Milestone 4: Preemptive Multitasking & Kernel Scheduler

In Milestone 4, GoOS becomes a true **preemptive multitasking** operating system! Multiple kernel tasks share the CPU concurrently, each with its own isolated 64 KiB PMM-allocated stack, switched automatically by the 100 Hz ARM Generic Timer even if a task runs an infinite CPU loop without ever yielding.

---

## 1. How AArch64 Context Switching Works (`kernel/arch/aarch64/context.S`)

A context switch simply saves the CPU's callee-saved registers from the outgoing task and restores them from the incoming task:
- General-purpose callee-saved registers: `x19`–`x28`, Frame Pointer (`x29`), Link Register (`x30`), Stack Pointer (`sp`)
- Floating-point / NEON callee-saved registers: `d8`–`d15`

Then `contextSwitch` executes a single `ret` instruction — which jumps to the **incoming task's** `x30` (Link Register) on the **incoming task's** stack!

### Why One `contextSwitch` Handles Both Voluntary Yields AND Timer Preemption
- **Voluntary `sched.Yield()` / `sched.SleepMs()`**: Masks IRQs, calls `contextSwitch`, and when switched back in later, returns into `Yield()` and restores IRQs.
- **Timer Preemption**: When the ARM timer fires inside a tight loop, `vectors.S` saves the *entire* volatile + NEON state (`x0..x30`, `elr_el1`, `spsr_el1`, `q0..q31`) onto the interrupted task's stack, sends `GICC_EOIR`, and calls `onPostIRQ()` -> `contextSwitch()`. When that task is scheduled again later, `contextSwitch` returns right into `goosHandleIRQ` -> `RESTORE_CONTEXT` -> `eret`, seamlessly resuming the interrupted instruction as if nothing ever happened!
- **Brand-new tasks**: Their initial `LR` points to `taskTrampoline`, which unmasks IRQs (`msr daifclr, #2`) and enters Go's `goosTaskEntry()`.

---

## 2. Go Generics in a Bare-Metal Kernel (`pkg/ksync/sync.go`)

Because we disabled TinyGo's built-in cooperative scheduler (`-scheduler=none`) to build our own preemptive OS scheduler, we also built our own Go-generic IPC channel:

```go
ch := ksync.NewChannel[int](4)
ch.Send(42)       // IRQ-safe ring buffer; yields if full
val := ch.Recv()  // yields until producer sends
```

This shows off Go generics (`type Channel[T any] struct`) running directly on bare-metal AArch64 hardware with zero OS underneath!

---

## 3. Verifying True Preemption
Our M4 self-test spawns a `cpu-spinner` task that spins in `for !spinDone { spinCount++ }` with **zero** calls to `sched.Yield()`. If our scheduler were only cooperative, the OS would hang forever. Instead, the ARM timer preempts `cpu-spinner` every 20 ms, allowing `producer`, `consumer`, and `kernel` to finish their work and shut down cleanly!
