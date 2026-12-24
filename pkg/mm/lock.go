package mm

//export hwSpinLock
func hwSpinLock(lock *uint32)

//export hwSpinUnlock
func hwSpinUnlock(lock *uint32)

// RawSpinLock acquires an ARMv8 ldaxr/stlxr hardware spinlock without altering IRQ state.
// Callers in EL1 must disable IRQs before calling RawSpinLock to avoid IRQ re-entrancy deadlocks.
func RawSpinLock(lock *uint32) {
	hwSpinLock(lock)
}

// RawSpinUnlock releases an ARMv8 hardware spinlock and signals waiting cores via SEV.
func RawSpinUnlock(lock *uint32) {
	hwSpinUnlock(lock)
}
