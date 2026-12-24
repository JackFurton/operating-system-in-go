package virtio

import (
	"runtime/volatile"
	"unsafe"

	"github.com/JackFurton/operating-system-in-go/pkg/ksync"
	"github.com/JackFurton/operating-system-in-go/pkg/mm"
	"github.com/JackFurton/operating-system-in-go/pkg/psci"
	"github.com/JackFurton/operating-system-in-go/pkg/sched"
)

const (
	SectorSize        = 512
	BlockSize4K       = 4096
	SectorsPerBlock4K = BlockSize4K / SectorSize

	blkReqIn    uint32 = 0 // Read from disk
	blkReqOut   uint32 = 1 // Write to disk
	blkReqFlush uint32 = 4 // Flush disk cache (VIRTIO_BLK_T_FLUSH)

	blkFeatFlush uint32 = 1 << 9 // VIRTIO_BLK_F_FLUSH
)

type blkReqHeader struct {
	ReqType  uint32
	Reserved uint32
	Sector   uint64
}

// BlockDevice represents an initialized VirtIO MMIO block device.
type BlockDevice struct {
	trans    *Transport
	queue    *SplitQueue
	sectors  uint64
	dmaPage  uintptr // 2 contiguous 4 KiB PMM pages: page 0 = hdr+status, page 1 = 4 KiB data buf
	hasFlush bool
	lock     ksync.SpinLock
	inFlight bool
}

// InitBlock discovers and initializes the first VirtIO MMIO block device.
func InitBlock() (*BlockDevice, bool) {
	trans, ok := FindDevice(DeviceBlock)
	if !ok {
		return nil, false
	}
	if !trans.InitDevice(blkFeatFlush) {
		return nil, false
	}
	trans.WriteReg32(RegDeviceFeaturesSel, 0)
	hasFlush := (trans.ReadReg32(RegDeviceFeatures) & blkFeatFlush) != 0

	q, ok := trans.SetupQueue(0)
	if !ok {
		return nil, false
	}
	dmaPage, ok := mm.AllocPages(2)
	if !ok {
		return nil, false
	}

	trans.SetDriverOK()
	sectors := trans.ReadConfig64(0)

	return &BlockDevice{
		trans:    trans,
		queue:    q,
		sectors:  sectors,
		dmaPage:  dmaPage,
		hasFlush: hasFlush,
	}, true
}

// Sectors returns the total number of 512-byte sectors on this block device.
func (b *BlockDevice) Sectors() uint64 { return b.sectors }

// CapacityBytes returns the total byte size of the disk.
func (b *BlockDevice) CapacityBytes() uint64 { return b.sectors * SectorSize }

// Slot returns the VirtIO MMIO slot index.
func (b *BlockDevice) Slot() int { return b.trans.Slot }

func (b *BlockDevice) acquire() {
	for {
		b.lock.Lock()
		if !b.inFlight {
			b.inFlight = true
			b.lock.Unlock()
			return
		}
		b.lock.SleepOn(uintptr(unsafe.Pointer(&b.inFlight)))
	}
}

func (b *BlockDevice) release() {
	b.lock.Lock()
	b.inFlight = false
	b.lock.Unlock()
	sched.WakeOne(uintptr(unsafe.Pointer(&b.inFlight)))
}

// ReadSector reads a single 512-byte sector at LBA into buf (len(buf) >= 512).
func (b *BlockDevice) ReadSector(lba uint64, buf []byte) bool {
	if len(buf) < SectorSize || lba >= b.sectors {
		return false
	}
	return b.doIO(blkReqIn, lba, buf, SectorSize)
}

// WriteSector writes 512 bytes from buf to the sector at LBA.
func (b *BlockDevice) WriteSector(lba uint64, buf []byte) bool {
	if len(buf) < SectorSize || lba >= b.sectors {
		return false
	}
	return b.doIO(blkReqOut, lba, buf, SectorSize)
}

// ReadBlock4K reads a 4 KiB block (8 contiguous 512-byte sectors) in a single VirtIO request.
func (b *BlockDevice) ReadBlock4K(blockNum uint64, buf []byte) bool {
	lba := blockNum * SectorsPerBlock4K
	if len(buf) < BlockSize4K || lba+SectorsPerBlock4K > b.sectors {
		return false
	}
	return b.doIO(blkReqIn, lba, buf, BlockSize4K)
}

// WriteBlock4K writes a 4 KiB block (8 contiguous 512-byte sectors) in a single VirtIO request.
func (b *BlockDevice) WriteBlock4K(blockNum uint64, buf []byte) bool {
	lba := blockNum * SectorsPerBlock4K
	if len(buf) < BlockSize4K || lba+SectorsPerBlock4K > b.sectors {
		return false
	}
	return b.doIO(blkReqOut, lba, buf, BlockSize4K)
}

// Flush issues a VIRTIO_BLK_T_FLUSH barrier if supported by the device.
func (b *BlockDevice) Flush() bool {
	if !b.hasFlush {
		return true
	}
	return b.doIO(blkReqFlush, 0, nil, 0)
}

func (b *BlockDevice) doIO(reqType uint32, lba uint64, buf []byte, byteLen uint32) bool {
	// Serialize exclusive access to DMA pages and virtqueue descriptors across
	// concurrent kernel tasks while keeping IRQs enabled during device DMA wait.
	b.acquire()

	// Layout across 2 contiguous PMM pages (identity-mapped):
	//   page 0 +0x000 : blkReqHeader (16 bytes)
	//   page 0 +0x040 : status byte  (1 byte)
	//   page 1 +0x000 : data buffer  (up to 4096 bytes)
	hdrAddr := b.dmaPage
	statusAddr := b.dmaPage + 0x040
	dataAddr := b.dmaPage + mm.PageSize

	hdr := (*blkReqHeader)(unsafe.Pointer(hdrAddr))
	hdr.ReqType = reqType
	hdr.Reserved = 0
	hdr.Sector = lba

	dmaBuf := (*[BlockSize4K]byte)(unsafe.Pointer(dataAddr))
	if reqType == blkReqOut && byteLen > 0 {
		copy(dmaBuf[:byteLen], buf[:byteLen])
	}

	statusReg := (*volatile.Register8)(unsafe.Pointer(statusAddr))
	statusReg.Set(0xFF)

	q := b.queue
	if reqType == blkReqFlush {
		// 2-descriptor chain: header -> status
		q.Desc[0] = VirtqDesc{
			Addr:  uint64(hdrAddr),
			Len:   16,
			Flags: DescFlagNext,
			Next:  1,
		}
		q.Desc[1] = VirtqDesc{
			Addr:  uint64(statusAddr),
			Len:   1,
			Flags: DescFlagWrite,
			Next:  0,
		}
	} else {
		// 3-descriptor chain: header -> data -> status
		q.Desc[0] = VirtqDesc{
			Addr:  uint64(hdrAddr),
			Len:   16,
			Flags: DescFlagNext,
			Next:  1,
		}
		dataFlags := DescFlagNext
		if reqType == blkReqIn {
			dataFlags |= DescFlagWrite
		}
		q.Desc[1] = VirtqDesc{
			Addr:  uint64(dataAddr),
			Len:   byteLen,
			Flags: dataFlags,
			Next:  2,
		}
		q.Desc[2] = VirtqDesc{
			Addr:  uint64(statusAddr),
			Len:   1,
			Flags: DescFlagWrite,
			Next:  0,
		}
	}

	expectedUsed := q.LastUsedIdx + 1
	seq := b.trans.IRQCount()
	q.PushAvail(0)

	// Check UsedIdxVolatile() BEFORE sleeping so an IRQ arriving immediately
	// after PushAvail (or synchronous QEMU completion) can never cause a missed wakeup.
	for q.UsedIdxVolatile() != expectedUsed {
		seq = b.trans.WaitIRQ(seq)
	}

	q.LastUsedIdx = expectedUsed
	if !b.trans.irqEnabled {
		b.trans.AckInterrupt()
	}
	psci.DSB()

	ok := statusReg.Get() == 0
	if ok && reqType == blkReqIn && byteLen > 0 {
		copy(buf[:byteLen], dmaBuf[:byteLen])
	}

	b.release()
	return ok
}
