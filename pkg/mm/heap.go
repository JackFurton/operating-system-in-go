package mm

import (
	"unsafe"

	"github.com/JackFurton/operating-system-in-go/pkg/psci"
)

const (
	heapMagic uint64 = 0x474F4F53_48454150 // "GOOSHEAP"
	heapAlign uintptr = 16
)

// heapBlock is a 32-byte (16-byte aligned) intrusive header stored right
// before every allocated or free block in the kernel heap.
type heapBlock struct {
	magic uint64
	size  uintptr // payload bytes (excludes this header)
	free  uint64  // 1 = free, 0 = allocated
	next  *heapBlock
}

const blockHeaderSize = unsafe.Sizeof(heapBlock{})

// HeapStats reports kernel heap and Go runtime heap utilization.
type HeapStats struct {
	TotalBytes      uint64
	UsedBytes       uint64
	FreeBytes       uint64
	AllocCount      uint64
	FreeCount       uint64
	BlockCount      uint64
	GoHeapUsedBytes uint64
	GoHeapCapBytes  uint64
	GoHeapChunks    uint64
}

var (
	heapHead       *heapBlock
	heapTotalBytes uint64
	heapAllocCount uint64
	heapFreeCount  uint64
	heapLock       uint32
)

// InitHeap reserves numPages contiguous pages from the PMM for the kernel heap.
func InitHeap(numPages int) bool {
	base, ok := AllocPages(numPages)
	if !ok {
		return false
	}
	total := uintptr(numPages) * PageSize
	head := (*heapBlock)(unsafe.Pointer(base))
	head.magic = heapMagic
	head.size = total - blockHeaderSize
	head.free = 1
	head.next = nil

	heapHead = head
	heapTotalBytes = uint64(total)
	heapAllocCount = 0
	heapFreeCount = 0
	return true
}

func alignUp(v, align uintptr) uintptr {
	return (v + align - 1) &^ (align - 1)
}

// Kmalloc allocates size bytes (16-byte aligned, zeroed) from the kernel heap.
func Kmalloc(size uintptr) unsafe.Pointer {
	if heapHead == nil || size == 0 {
		return nil
	}
	size = alignUp(size, heapAlign)

	state := psci.SaveAndDisableIRQs()
	RawSpinLock(&heapLock)

	for cur := heapHead; cur != nil; cur = cur.next {
		if cur.free == 0 || cur.size < size {
			continue
		}

		// Split block if enough space remains for a new header + minimum payload.
		if cur.size >= size+blockHeaderSize+heapAlign {
			splitAddr := uintptr(unsafe.Pointer(cur)) + blockHeaderSize + size
			nextBlock := (*heapBlock)(unsafe.Pointer(splitAddr))
			nextBlock.magic = heapMagic
			nextBlock.size = cur.size - size - blockHeaderSize
			nextBlock.free = 1
			nextBlock.next = cur.next

			cur.size = size
			cur.next = nextBlock
		}

		cur.free = 0
		heapAllocCount++

		payload := uintptr(unsafe.Pointer(cur)) + blockHeaderSize
		RawSpinUnlock(&heapLock)
		psci.RestoreIRQs(state)

		// Zero payload bytes outside lock.
		b := (*[1 << 28]byte)(unsafe.Pointer(payload))
		for i := uintptr(0); i < size; i++ {
			b[i] = 0
		}
		return unsafe.Pointer(payload)
	}

	RawSpinUnlock(&heapLock)
	psci.RestoreIRQs(state)
	return nil
}

// Kfree releases a block previously returned by Kmalloc and coalesces adjacent free blocks.
func Kfree(ptr unsafe.Pointer) {
	if ptr == nil || heapHead == nil {
		return
	}

	state := psci.SaveAndDisableIRQs()
	RawSpinLock(&heapLock)

	hdrAddr := uintptr(ptr) - blockHeaderSize
	blk := (*heapBlock)(unsafe.Pointer(hdrAddr))
	if blk.magic != heapMagic || blk.free == 1 {
		RawSpinUnlock(&heapLock)
		psci.RestoreIRQs(state)
		return
	}

	blk.free = 1
	heapFreeCount++

	// Coalesce adjacent free blocks in a single forward sweep.
	for cur := heapHead; cur != nil && cur.next != nil; {
		if cur.free == 1 && cur.next.free == 1 {
			cur.size += blockHeaderSize + cur.next.size
			cur.next = cur.next.next
			continue
		}
		cur = cur.next
	}

	RawSpinUnlock(&heapLock)
	psci.RestoreIRQs(state)
}

// GetHeapStats inspects the free list to compute live heap statistics.
func GetHeapStats() HeapStats {
	state := psci.SaveAndDisableIRQs()
	RawSpinLock(&heapLock)

	st := HeapStats{
		TotalBytes: heapTotalBytes,
		AllocCount: heapAllocCount,
		FreeCount:  heapFreeCount,
	}
	for cur := heapHead; cur != nil; cur = cur.next {
		st.BlockCount++
		if cur.free == 1 {
			st.FreeBytes += uint64(cur.size)
		} else {
			st.UsedBytes += uint64(cur.size)
		}
	}

	RawSpinUnlock(&heapLock)
	psci.RestoreIRQs(state)

	st.GoHeapUsedBytes, st.GoHeapCapBytes, st.GoHeapChunks = GoHeapStats()
	return st
}
