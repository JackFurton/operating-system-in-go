package mm

import (
	"unsafe"

	"github.com/JackFurton/operating-system-in-go/pkg/psci"
)

//go:extern goosSMPAlloc
var symGoosSMPAlloc [0]byte

var (
	goHeapLockPtr   *uint32
	goHeapUsedPtr   *uint64
	goHeapCapPtr    *uint64
	goHeapChunksPtr *uint64
)

// GoosSMPAllocAddr returns the linked code address of the expandable SMP Go
// runtime allocator exported by kernel/runtime_bridge.go.
func GoosSMPAllocAddr() uintptr {
	return uintptr(unsafe.Pointer(&symGoosSMPAlloc))
}

// RegisterGoHeapStats binds the live Go runtime heap counters and their
// protecting hardware spinlock so mm.GoHeapStats() and mm.GetHeapStats() can
// report consistent snapshots without any Go heap allocations.
func RegisterGoHeapStats(lock *uint32, used, capBytes, chunks *uint64) {
	goHeapLockPtr = lock
	goHeapUsedPtr = used
	goHeapCapPtr = capBytes
	goHeapChunksPtr = chunks
}

// GoHeapStats returns live TinyGo runtime heap telemetry:
//   - used: total bytes allocated from the Go runtime heap
//   - cap: total capacity bytes (initial static _go_heap + dynamic PMM chunks)
//   - chunks: total heap chunks (1 = initial static heap, >1 = expanded from PMM)
func GoHeapStats() (used, cap, chunks uint64) {
	if goHeapLockPtr == nil || goHeapUsedPtr == nil || goHeapCapPtr == nil || goHeapChunksPtr == nil {
		return 0, 0, 0
	}
	state := psci.SaveAndDisableIRQs()
	RawSpinLock(goHeapLockPtr)
	used = *goHeapUsedPtr
	cap = *goHeapCapPtr
	chunks = *goHeapChunksPtr
	RawSpinUnlock(goHeapLockPtr)
	psci.RestoreIRQs(state)
	return used, cap, chunks
}
