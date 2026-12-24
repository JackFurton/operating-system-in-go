// Package mm implements GoOS's memory management subsystem:
//   - Physical Page Frame Allocator (PMM) using a bitmap over 4 KiB pages
//   - Free-list Kernel Heap Allocator (Kmalloc / Kfree) with coalescing
//   - AArch64 4 KiB-granule MMU page tables (39-bit VA, 3-level walk)
package mm

import (
	"unsafe"

	"github.com/JackFurton/operating-system-in-go/pkg/psci"
)

const (
	// PageSize is the AArch64 4 KiB translation granule.
	PageSize uintptr = 4096
	// maxPMMPages supports up to 65,536 pages (256 MiB of managed physical RAM).
	maxPMMPages = 65536
)

// PMMStats reports physical page frame usage.
type PMMStats struct {
	StartAddr  uintptr
	EndAddr    uintptr
	TotalPages uint64
	UsedPages  uint64
	FreePages  uint64
}

var (
	pmmBitmap  [maxPMMPages / 64]uint64 // 1 = allocated, 0 = free
	pmmBase    uintptr
	pmmTotal   uint64
	pmmUsed    uint64
	pmmReady   bool
	pmmNextFit uint64
	pmmLock    uint32
)

// InitPMM initializes the physical page frame allocator over [start, end).
func InitPMM(start, end uintptr) {
	// Page-align start upward and end downward.
	start = (start + PageSize - 1) &^ (PageSize - 1)
	end = end &^ (PageSize - 1)
	if end <= start {
		return
	}

	pages := uint64((end - start) / PageSize)
	if pages > maxPMMPages {
		pages = maxPMMPages
	}

	pmmBase = start
	pmmTotal = pages
	pmmUsed = 0
	pmmNextFit = 0
	for i := range pmmBitmap {
		pmmBitmap[i] = 0
	}
	pmmReady = true
}

func bitmapTest(idx uint64) bool {
	return (pmmBitmap[idx/64] & (1 << (idx % 64))) != 0
}

func bitmapSet(idx uint64) {
	pmmBitmap[idx/64] |= 1 << (idx % 64)
}

func bitmapClear(idx uint64) {
	pmmBitmap[idx/64] &^= 1 << (idx % 64)
}

func zeroMemory(addr uintptr, bytes uintptr) {
	// Zero 8 bytes at a time (addresses and lengths are page-aligned).
	words := bytes / 8
	p := (*[1 << 28]uint64)(unsafe.Pointer(addr))
	for i := uintptr(0); i < words; i++ {
		p[i] = 0
	}
}

// AllocPage allocates a single zeroed 4 KiB physical page frame.
func AllocPage() (uintptr, bool) {
	return allocContiguousPages(1, 0)
}

// AllocPages allocates n contiguous zeroed 4 KiB physical page frames.
func AllocPages(n int) (uintptr, bool) {
	return allocContiguousPages(n, 0)
}

// AllocContiguousPages allocates n contiguous zeroed 4 KiB physical page frames
// using SMP-safe, IRQ-safe word-accelerated bitmap scanning.
func AllocContiguousPages(n int) (uintptr, bool) {
	return allocContiguousPages(n, 0)
}

// AllocContiguousPagesReserve atomically checks that at least minFreePages
// remain free after satisfying the request, then allocates n contiguous zeroed
// 4 KiB physical page frames. Used by the expandable Go runtime heap so PMM
// always retains guaranteed headroom for EL0 processes, stacks, and caches.
func AllocContiguousPagesReserve(n, minFreePages int) (uintptr, bool) {
	if minFreePages < 0 {
		minFreePages = 0
	}
	return allocContiguousPages(n, minFreePages)
}

func allocContiguousPages(n, minFreePages int) (uintptr, bool) {
	if !pmmReady || n <= 0 || minFreePages < 0 {
		return 0, false
	}
	need := uint64(n)
	reserve := uint64(minFreePages)

	state := psci.SaveAndDisableIRQs()
	RawSpinLock(&pmmLock)

	free := pmmTotal - pmmUsed
	if need > free || free-need < reserve {
		RawSpinUnlock(&pmmLock)
		psci.RestoreIRQs(state)
		return 0, false
	}

	// Search starting from pmmNextFit, wrapping around once (including runs
	// that straddle pmmNextFit).
	passes := 1
	if pmmNextFit > 0 {
		passes = 2
	}
	for pass := 0; pass < passes; pass++ {
		var startIdx, limit uint64
		if pass == 0 {
			startIdx = pmmNextFit
			limit = pmmTotal
		} else {
			startIdx = 0
			limit = pmmNextFit + need - 1
			if limit > pmmTotal {
				limit = pmmTotal
			}
		}

		idx := startIdx
		runStart := startIdx
		runLen := uint64(0)
		for idx < limit {
			if idx&63 == 0 && idx+64 <= limit {
				word := pmmBitmap[idx>>6]
				if word == ^uint64(0) {
					runLen = 0
					idx += 64
					runStart = idx
					continue
				}
				if word == 0 {
					if runLen == 0 {
						runStart = idx
					}
					if runLen+64 >= need {
						runLen = need
						break
					}
					runLen += 64
					idx += 64
					continue
				}
			}

			if bitmapTest(idx) {
				runLen = 0
				idx++
				runStart = idx
				continue
			}
			if runLen == 0 {
				runStart = idx
			}
			runLen++
			idx++
			if runLen == need {
				break
			}
		}

		if runLen == need {
			for j := uint64(0); j < need; j++ {
				bitmapSet(runStart + j)
			}
			pmmUsed += need
			pmmNextFit = runStart + need
			if pmmNextFit >= pmmTotal {
				pmmNextFit = 0
			}
			addr := pmmBase + uintptr(runStart)*PageSize
			RawSpinUnlock(&pmmLock)
			psci.RestoreIRQs(state)

			zeroMemory(addr, uintptr(need)*PageSize)
			return addr, true
		}
	}

	RawSpinUnlock(&pmmLock)
	psci.RestoreIRQs(state)
	return 0, false
}

// FreePage releases a single physical page frame returned by AllocPage.
func FreePage(addr uintptr) {
	FreePages(addr, 1)
}

// FreePages releases n contiguous physical page frames starting at addr.
func FreePages(addr uintptr, n int) {
	if !pmmReady || n <= 0 || addr < pmmBase {
		return
	}
	startIdx := uint64((addr - pmmBase) / PageSize)
	if startIdx >= pmmTotal {
		return
	}

	state := psci.SaveAndDisableIRQs()
	RawSpinLock(&pmmLock)

	for i := uint64(0); i < uint64(n) && startIdx+i < pmmTotal; i++ {
		if bitmapTest(startIdx + i) {
			bitmapClear(startIdx + i)
			pmmUsed--
		}
	}
	if startIdx < pmmNextFit {
		pmmNextFit = startIdx
	}

	RawSpinUnlock(&pmmLock)
	psci.RestoreIRQs(state)
}

// Stats returns a snapshot of physical page frame utilization.
func Stats() PMMStats {
	state := psci.SaveAndDisableIRQs()
	RawSpinLock(&pmmLock)
	st := PMMStats{
		StartAddr:  pmmBase,
		EndAddr:    pmmBase + uintptr(pmmTotal)*PageSize,
		TotalPages: pmmTotal,
		UsedPages:  pmmUsed,
		FreePages:  pmmTotal - pmmUsed,
	}
	RawSpinUnlock(&pmmLock)
	psci.RestoreIRQs(state)
	return st
}
