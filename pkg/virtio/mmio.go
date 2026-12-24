// Package virtio implements VirtIO 1.0+ MMIO transport, split virtqueues,
// and device drivers (Block storage in M5, Input keyboard in M7) for QEMU `virt`.
package virtio

import (
	"runtime/volatile"
	"unsafe"

	"github.com/JackFurton/operating-system-in-go/pkg/gic"
	"github.com/JackFurton/operating-system-in-go/pkg/ksync"
	"github.com/JackFurton/operating-system-in-go/pkg/mm"
	"github.com/JackFurton/operating-system-in-go/pkg/psci"
	"github.com/JackFurton/operating-system-in-go/pkg/sched"
	"github.com/JackFurton/operating-system-in-go/pkg/trap"
)

const (
	// QEMU `virt` exposes 32 VirtIO MMIO slots starting at 0x0A00_0000.
	MMIOBase   uintptr = 0x0A000000
	MMIOStride uintptr = 0x200
	MMIOSlots  int     = 32

	MagicValue uint32 = 0x74726976 // "virt"

	// Standard VirtIO Device IDs.
	DeviceNet   uint32 = 1
	DeviceBlock uint32 = 2
	DeviceGPU   uint32 = 16
	DeviceInput uint32 = 18

	// VirtIO MMIO v2 register offsets (VIRTIO 1.2 §4.2.2).
	RegMagicValue        = 0x000
	RegVersion           = 0x004
	RegDeviceID          = 0x008
	RegVendorID          = 0x00C
	RegDeviceFeatures    = 0x010
	RegDeviceFeaturesSel = 0x014
	RegDriverFeatures    = 0x020
	RegDriverFeaturesSel = 0x024
	RegQueueSel          = 0x030
	RegQueueNumMax       = 0x034
	RegQueueNum          = 0x038
	RegQueueReady        = 0x044
	RegQueueNotify       = 0x050
	RegInterruptStatus   = 0x060
	RegInterruptACK      = 0x064
	RegStatus            = 0x070
	RegQueueDescLow      = 0x080
	RegQueueDescHigh     = 0x084
	RegQueueDriverLow    = 0x090
	RegQueueDriverHigh   = 0x094
	RegQueueDeviceLow    = 0x0A0
	RegQueueDeviceHigh   = 0x0A4
	RegConfig            = 0x100

	// VirtIO Status register bits.
	StatusAcknowledge uint32 = 1
	StatusDriver      uint32 = 2
	StatusDriverOK    uint32 = 4
	StatusFeaturesOK  uint32 = 8

	// VirtQueue descriptor flags.
	DescFlagNext  uint16 = 1
	DescFlagWrite uint16 = 2

	// QueueSize used by our split virtqueues (fits cleanly in one 4 KiB page each).
	QueueSize = 16
)

// Transport represents a discovered VirtIO MMIO device slot.
type Transport struct {
	Base     uintptr
	Slot     int
	IRQ      uint32
	DeviceID uint32
	Version  uint32

	ackLock    uint32
	irqLock    ksync.SpinLock
	irqEnabled bool
	irqSeq     uint64
	irqHandler func()
}

// Transport returns the underlying VirtIO MMIO transport for a BlockDevice.
func (b *BlockDevice) Transport() *Transport {
	if b == nil {
		return nil
	}
	return b.trans
}

// Transport returns the underlying VirtIO MMIO transport for a NetDevice.
func (n *NetDevice) Transport() *Transport {
	if n == nil {
		return nil
	}
	return n.trans
}

// Transport returns the underlying VirtIO MMIO transport for an InputDevice
// (keyboard transport if attached, otherwise pointer transport).
func (d *InputDevice) Transport() *Transport {
	if d == nil {
		return nil
	}
	if d.kbd != nil {
		return d.kbd.trans
	}
	if d.ptr != nil {
		return d.ptr.trans
	}
	return nil
}

// ReadReg32 performs a volatile 32-bit MMIO read from this VirtIO device.
func (t *Transport) ReadReg32(offset uintptr) uint32 {
	return (*volatile.Register32)(unsafe.Pointer(t.Base + offset)).Get()
}

// WriteReg32 performs a volatile 32-bit MMIO write to this VirtIO device.
func (t *Transport) WriteReg32(offset uintptr, val uint32) {
	(*volatile.Register32)(unsafe.Pointer(t.Base + offset)).Set(val)
}

// ReadConfig8 reads a byte from device-specific configuration space.
func (t *Transport) ReadConfig8(offset uintptr) byte {
	return (*volatile.Register8)(unsafe.Pointer(t.Base + RegConfig + offset)).Get()
}

// WriteConfig8 writes a byte to device-specific configuration space.
func (t *Transport) WriteConfig8(offset uintptr, val byte) {
	(*volatile.Register8)(unsafe.Pointer(t.Base + RegConfig + offset)).Set(val)
}

// ReadConfig32 reads a 32-bit little-endian value from configuration space.
func (t *Transport) ReadConfig32(offset uintptr) uint32 {
	return (*volatile.Register32)(unsafe.Pointer(t.Base + RegConfig + offset)).Get()
}

// ReadConfig64 reads a 64-bit little-endian value from configuration space.
func (t *Transport) ReadConfig64(offset uintptr) uint64 {
	lo := uint64(t.ReadConfig32(offset))
	hi := uint64(t.ReadConfig32(offset + 4))
	return lo | (hi << 32)
}

// FindDevice scans QEMU `virt`'s 32 VirtIO MMIO slots for the first device
// matching deviceID (supporting modern VirtIO v2).
func FindDevice(deviceID uint32) (*Transport, bool) {
	for slot := 0; slot < MMIOSlots; slot++ {
		base := MMIOBase + uintptr(slot)*MMIOStride
		t := Transport{
			Base: base,
			Slot: slot,
			IRQ:  gic.IRQVirtIOBase + uint32(slot),
		}
		if t.ReadReg32(RegMagicValue) != MagicValue {
			continue
		}
		devID := t.ReadReg32(RegDeviceID)
		if devID != deviceID {
			continue
		}
		ver := t.ReadReg32(RegVersion)
		if ver < 2 {
			continue
		}
		t.DeviceID = devID
		t.Version = ver
		return &t, true
	}
	return nil, false
}

// FindAllDevices returns all modern VirtIO v2 devices matching deviceID.
func FindAllDevices(deviceID uint32) []*Transport {
	var out []*Transport
	for slot := 0; slot < MMIOSlots; slot++ {
		base := MMIOBase + uintptr(slot)*MMIOStride
		t := Transport{
			Base: base,
			Slot: slot,
			IRQ:  gic.IRQVirtIOBase + uint32(slot),
		}
		if t.ReadReg32(RegMagicValue) != MagicValue {
			continue
		}
		if t.ReadReg32(RegDeviceID) != deviceID {
			continue
		}
		ver := t.ReadReg32(RegVersion)
		if ver < 2 {
			continue
		}
		t.DeviceID = deviceID
		t.Version = ver
		cp := t
		out = append(out, &cp)
	}
	return out
}

// InitDevice runs the standard VirtIO 1.2 feature negotiation handshake.
func (t *Transport) InitDevice(requiredFeaturesLo uint32) bool {
	// 1. Reset device.
	t.WriteReg32(RegStatus, 0)
	psci.DSB()

	// 2. Set ACKNOWLEDGE and DRIVER status bits.
	status := StatusAcknowledge
	t.WriteReg32(RegStatus, status)
	status |= StatusDriver
	t.WriteReg32(RegStatus, status)

	// 3. Negotiate features: accept version 1 (bit 32 -> high word bit 0).
	t.WriteReg32(RegDeviceFeaturesSel, 0)
	devFeatLo := t.ReadReg32(RegDeviceFeatures)
	t.WriteReg32(RegDriverFeaturesSel, 0)
	t.WriteReg32(RegDriverFeatures, devFeatLo&requiredFeaturesLo)

	t.WriteReg32(RegDeviceFeaturesSel, 1)
	devFeatHi := t.ReadReg32(RegDeviceFeatures)
	t.WriteReg32(RegDriverFeaturesSel, 1)
	// Bit 0 of high word = VIRTIO_F_VERSION_1 (feature bit 32).
	t.WriteReg32(RegDriverFeatures, devFeatHi&1)

	// 4. Set FEATURES_OK and verify the device accepted it.
	status |= StatusFeaturesOK
	t.WriteReg32(RegStatus, status)
	if t.ReadReg32(RegStatus)&StatusFeaturesOK == 0 {
		return false
	}
	return true
}

// SetDriverOK marks the device ready to process virtqueue requests.
func (t *Transport) SetDriverOK() {
	st := t.ReadReg32(RegStatus) | StatusDriverOK
	t.WriteReg32(RegStatus, st)
	psci.DSB()
}

// AckInterrupt acknowledges pending VirtIO device interrupts atomically across SMP/IRQs.
func (t *Transport) AckInterrupt() uint32 {
	state := psci.SaveAndDisableIRQs()
	mm.RawSpinLock(&t.ackLock)
	st := t.ReadReg32(RegInterruptStatus)
	if st != 0 {
		t.WriteReg32(RegInterruptACK, st)
		psci.DSB()
	}
	mm.RawSpinUnlock(&t.ackLock)
	psci.RestoreIRQs(state)
	return st
}

// IRQWaitKey returns the scheduler wait-queue key signalled on VirtIO interrupts.
func (t *Transport) IRQWaitKey() uintptr {
	return uintptr(unsafe.Pointer(&t.irqSeq))
}

// EnableIRQ registers an interrupt handler for this VirtIO MMIO slot's GIC SPI
// (48 + Slot), routes the SPI to Core 0, and unmasks it in the GICv2 Distributor.
// The transport automatically acknowledges the level-triggered VirtIO interrupt
// status register before GICC_EOIR and wakes any tasks waiting in WaitIRQ().
// Safe alongside existing polling drivers (blk.go, net.go, input.go).
func (t *Transport) EnableIRQ(handler func()) {
	t.irqLock.Lock()
	t.irqHandler = handler
	t.irqEnabled = true
	t.AckInterrupt()
	t.irqLock.Unlock()

	trap.RegisterIRQ(t.IRQ, t.handleIRQ)
	gic.SetTargetCPU(t.IRQ, 1<<0)
	gic.EnableIRQ(t.IRQ)
}

// DisableIRQ masks this VirtIO slot's GIC SPI and removes its trap handler.
func (t *Transport) DisableIRQ() {
	gic.DisableIRQ(t.IRQ)
	trap.UnregisterIRQ(t.IRQ)

	t.irqLock.Lock()
	t.irqEnabled = false
	t.irqHandler = nil
	t.irqLock.Unlock()

	sched.WakeAll(t.IRQWaitKey())
}

// IRQCount returns the monotonic count of GIC interrupts delivered for this transport.
func (t *Transport) IRQCount() uint64 {
	t.irqLock.Lock()
	n := t.irqSeq
	t.irqLock.Unlock()
	return n
}

// WaitIRQ blocks the calling task on the scheduler wait-queue until the transport's
// interrupt sequence number advances past sinceSeq, returning the new sequence count.
// If EnableIRQ has not been called, yields once and returns the current sequence.
func (t *Transport) WaitIRQ(sinceSeq uint64) uint64 {
	for {
		t.irqLock.Lock()
		if !t.irqEnabled {
			seq := t.irqSeq
			t.irqLock.Unlock()
			sched.Yield()
			return seq
		}
		if t.irqSeq != sinceSeq {
			seq := t.irqSeq
			t.irqLock.Unlock()
			return seq
		}
		t.irqLock.SleepOn(t.IRQWaitKey())
	}
}

func (t *Transport) handleIRQ() {
	// Acknowledge the level-triggered VirtIO interrupt line BEFORE GICC_EOIR.
	st := t.AckInterrupt()

	t.irqLock.Lock()
	t.irqSeq++
	h := t.irqHandler
	t.irqLock.Unlock()

	sched.WakeAll(t.IRQWaitKey())
	if st != 0 && h != nil {
		h()
	}
}

// VirtqDesc is a 16-byte split virtqueue descriptor.
type VirtqDesc struct {
	Addr  uint64
	Len   uint32
	Flags uint16
	Next  uint16
}

// VirtqAvail is the driver-to-device available ring.
type VirtqAvail struct {
	Flags     uint16
	Idx       uint16
	Ring      [QueueSize]uint16
	UsedEvent uint16
}

// VirtqUsedElem records a completed descriptor chain.
type VirtqUsedElem struct {
	ID  uint32
	Len uint32
}

// VirtqUsed is the device-to-driver used ring.
type VirtqUsed struct {
	Flags      uint16
	Idx        uint16
	Ring       [QueueSize]VirtqUsedElem
	AvailEvent uint16
}

// SplitQueue manages a VirtIO 1.2 split virtqueue backed by PMM pages.
type SplitQueue struct {
	Trans       *Transport
	QueueIndex  uint32
	Size        uint16
	Desc        *[QueueSize]VirtqDesc
	Avail       *VirtqAvail
	Used        *VirtqUsed
	DescPhys    uintptr
	AvailPhys   uintptr
	UsedPhys    uintptr
	LastUsedIdx uint16
}

// SetupQueue allocates and registers a split virtqueue on the transport.
func (t *Transport) SetupQueue(queueIdx uint32) (*SplitQueue, bool) {
	t.WriteReg32(RegQueueSel, queueIdx)
	if t.ReadReg32(RegQueueReady) != 0 {
		return nil, false
	}
	maxNum := t.ReadReg32(RegQueueNumMax)
	if maxNum == 0 {
		return nil, false
	}
	qSize := uint16(QueueSize)
	if uint32(qSize) > maxNum {
		qSize = uint16(maxNum)
	}

	descPA, ok1 := mm.AllocPage()
	availPA, ok2 := mm.AllocPage()
	usedPA, ok3 := mm.AllocPage()
	if !ok1 || !ok2 || !ok3 {
		return nil, false
	}

	t.WriteReg32(RegQueueNum, uint32(qSize))
	t.WriteReg32(RegQueueDescLow, uint32(descPA))
	t.WriteReg32(RegQueueDescHigh, uint32(uint64(descPA)>>32))
	t.WriteReg32(RegQueueDriverLow, uint32(availPA))
	t.WriteReg32(RegQueueDriverHigh, uint32(uint64(availPA)>>32))
	t.WriteReg32(RegQueueDeviceLow, uint32(usedPA))
	t.WriteReg32(RegQueueDeviceHigh, uint32(uint64(usedPA)>>32))

	psci.DSB()
	t.WriteReg32(RegQueueReady, 1)
	psci.DSB()

	return &SplitQueue{
		Trans:      t,
		QueueIndex: queueIdx,
		Size:       qSize,
		Desc:       (*[QueueSize]VirtqDesc)(unsafe.Pointer(descPA)),
		Avail:      (*VirtqAvail)(unsafe.Pointer(availPA)),
		Used:       (*VirtqUsed)(unsafe.Pointer(usedPA)),
		DescPhys:   descPA,
		AvailPhys:  availPA,
		UsedPhys:   usedPA,
	}, true
}

// UsedIdxVolatile reads the device-updated Used.Idx with volatile semantics.
func (q *SplitQueue) UsedIdxVolatile() uint16 {
	psci.DSB()
	return (*volatile.Register16)(unsafe.Pointer(&q.Used.Idx)).Get()
}

// PushAvail posts a descriptor chain head to the available ring and notifies the device.
func (q *SplitQueue) PushAvail(head uint16) {
	idx := q.Avail.Idx
	q.Avail.Ring[idx%q.Size] = head
	psci.DSB()
	(*volatile.Register16)(unsafe.Pointer(&q.Avail.Idx)).Set(idx + 1)
	psci.DSB()
	q.Trans.WriteReg32(RegQueueNotify, q.QueueIndex)
}
