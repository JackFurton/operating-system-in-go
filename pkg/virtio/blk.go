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
	SectorSize = 512

	blkReqIn  uint32 = 0 // Read from disk
	blkReqOut uint32 = 1 // Write to disk
)

type blkReqHeader struct {
	ReqType  uint32
	Reserved uint32
	Sector   uint64
}

// BlockDevice represents an initialized VirtIO MMIO block device.
type BlockDevice struct {
	trans   *Transport
	queue   *SplitQueue
	sectors uint64
	dmaPage uintptr // Single 4 KiB PMM page holding req header + 512B sector buf + status byte
	lock    ksync.SpinLock
}

// InitBlock discovers and initializes the first VirtIO MMIO block device.
func InitBlock() (*BlockDevice, bool) {
	trans, ok := FindDevice(DeviceBlock)
	if !ok {
		return nil, false
	}
	if !trans.InitDevice(0) {
		return nil, false
	}
	q, ok := trans.SetupQueue(0)
	if !ok {
		return nil, false
	}
	dmaPage, ok := mm.AllocPage()
	if !ok {
		return nil, false
	}

	trans.SetDriverOK()
	sectors := trans.ReadConfig64(0)

	return &BlockDevice{
		trans:   trans,
		queue:   q,
		sectors: sectors,
		dmaPage: dmaPage,
	}, true
}

// Sectors returns the total number of 512-byte sectors on this block device.
func (b *BlockDevice) Sectors() uint64 { return b.sectors }

// CapacityBytes returns the total byte size of the disk.
func (b *BlockDevice) CapacityBytes() uint64 { return b.sectors * SectorSize }

// Slot returns the VirtIO MMIO slot index.
func (b *BlockDevice) Slot() int { return b.trans.Slot }

// ReadSector reads a single 512-byte sector at LBA into buf (len(buf) >= 512).
func (b *BlockDevice) ReadSector(lba uint64, buf []byte) bool {
	if len(buf) < SectorSize || lba >= b.sectors {
		return false
	}
	return b.doIO(blkReqIn, lba, buf)
}

// WriteSector writes 512 bytes from buf to the sector at LBA.
func (b *BlockDevice) WriteSector(lba uint64, buf []byte) bool {
	if len(buf) < SectorSize || lba >= b.sectors {
		return false
	}
	return b.doIO(blkReqOut, lba, buf)
}

func (b *BlockDevice) doIO(reqType uint32, lba uint64, buf []byte) bool {
	b.lock.Lock()

	// Layout inside dmaPage (all physically contiguous & identity-mapped):
	//   +0x000 : blkReqHeader (16 bytes)
	//   +0x100 : data buffer  (512 bytes)
	//   +0x400 : status byte  (1 byte)
	hdrAddr := b.dmaPage
	dataAddr := b.dmaPage + 0x100
	statusAddr := b.dmaPage + 0x400

	hdr := (*blkReqHeader)(unsafe.Pointer(hdrAddr))
	hdr.ReqType = reqType
	hdr.Reserved = 0
	hdr.Sector = lba

	dmaBuf := (*[SectorSize]byte)(unsafe.Pointer(dataAddr))
	if reqType == blkReqOut {
		for i := 0; i < SectorSize; i++ {
			dmaBuf[i] = buf[i]
		}
	}

	statusReg := (*volatile.Register8)(unsafe.Pointer(statusAddr))
	statusReg.Set(0xFF)

	// Build a 3-descriptor chain (descriptors 0 -> 1 -> 2).
	q := b.queue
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
		Len:   SectorSize,
		Flags: dataFlags,
		Next:  2,
	}
	q.Desc[2] = VirtqDesc{
		Addr:  uint64(statusAddr),
		Len:   1,
		Flags: DescFlagWrite,
		Next:  0,
	}

	expectedUsed := q.LastUsedIdx + 1
	q.PushAvail(0)

	// Release IRQ lock while waiting so timer/other tasks keep running.
	b.lock.Unlock()

	for q.UsedIdxVolatile() != expectedUsed {
		sched.Yield()
	}

	b.lock.Lock()
	q.LastUsedIdx = expectedUsed
	b.trans.AckInterrupt()
	psci.DSB()

	ok := statusReg.Get() == 0
	if ok && reqType == blkReqIn {
		for i := 0; i < SectorSize; i++ {
			buf[i] = dmaBuf[i]
		}
	}
	b.lock.Unlock()
	return ok
}
