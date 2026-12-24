package virtio

import (
	"unsafe"

	"github.com/JackFurton/operating-system-in-go/pkg/ksync"
	"github.com/JackFurton/operating-system-in-go/pkg/mm"
	"github.com/JackFurton/operating-system-in-go/pkg/psci"
	"github.com/JackFurton/operating-system-in-go/pkg/sched"
	"github.com/JackFurton/operating-system-in-go/pkg/timer"
)

const (
	netFeatureMAC uint32 = 1 << 5
	netHdrSize           = 12 // VirtIO 1.0+ virtio_net_hdr size
	netBufStride         = 2048

	timerNone     uint8 = 0
	timerSpawning uint8 = 1
	timerRunning  uint8 = 2
)

// NetDevice represents an initialized VirtIO 1.2 MMIO network card.
type NetDevice struct {
	trans   *Transport
	rxq     *SplitQueue
	txq     *SplitQueue
	rxBase  uintptr // 8 contiguous pages (16 x 2048 B buffers)
	txPage  uintptr // 1 page (single 2048 B TX buffer)
	mac     [6]byte
	rxLock  ksync.SpinLock
	txLock  ksync.SpinLock
	txBusy  bool
	rxCount uint64
	txCount uint64

	// Protected by trans.irqLock:
	wakePending bool
	wakeSeq     uint64
	rxWaitEnd   uint64
	timerState  uint8
}

// InitNet discovers and initializes the first VirtIO MMIO network device.
func InitNet() (*NetDevice, bool) {
	trans, ok := FindDevice(DeviceNet)
	if !ok {
		return nil, false
	}
	if !trans.InitDevice(netFeatureMAC) {
		return nil, false
	}
	rxq, ok := trans.SetupQueue(0)
	if !ok {
		return nil, false
	}
	txq, ok := trans.SetupQueue(1)
	if !ok {
		return nil, false
	}

	// Allocate 16 * 2048 = 32 KiB (8 pages) for RX buffers and 1 page for TX.
	rxBase, ok := mm.AllocPages(8)
	if !ok {
		return nil, false
	}
	txPage, ok := mm.AllocPage()
	if !ok {
		mm.FreePages(rxBase, 8)
		return nil, false
	}

	dev := &NetDevice{
		trans:  trans,
		rxq:    rxq,
		txq:    txq,
		rxBase: rxBase,
		txPage: txPage,
	}

	for i := 0; i < 6; i++ {
		dev.mac[i] = trans.ReadConfig8(uintptr(i))
	}

	// Pre-populate all RX descriptors so QEMU can DMA incoming packets anytime.
	for i := uint16(0); i < rxq.Size; i++ {
		bufAddr := rxBase + uintptr(i)*netBufStride
		rxq.Desc[i] = VirtqDesc{
			Addr:  uint64(bufAddr),
			Len:   netBufStride,
			Flags: DescFlagWrite,
			Next:  0,
		}
		rxq.Avail.Ring[i] = i
	}
	psci.DSB()
	rxq.Avail.Idx = rxq.Size
	psci.DSB()

	trans.SetDriverOK()
	trans.WriteReg32(RegQueueNotify, 0)
	return dev, true
}

// MAC returns the 6-byte Ethernet hardware address.
func (n *NetDevice) MAC() [6]byte { return n.mac }

// Slot returns the VirtIO MMIO slot index.
func (n *NetDevice) Slot() int { return n.trans.Slot }

// Stats returns total RX and TX packet counts.
func (n *NetDevice) Stats() (rx, tx uint64) {
	n.rxLock.Lock()
	rx = n.rxCount
	n.rxLock.Unlock()
	n.txLock.Lock()
	tx = n.txCount
	n.txLock.Unlock()
	return rx, tx
}

// HasRX reports whether at least one received Ethernet frame is ready in the RX ring.
func (n *NetDevice) HasRX() bool {
	n.rxLock.Lock()
	has := n.rxq.LastUsedIdx != n.rxq.UsedIdxVolatile()
	n.rxLock.Unlock()
	return has
}

// WakeRX immediately wakes any task blocked in WaitRX (for example, when an
// in-kernel loopback packet is queued or a new TCP timer is armed).
func (n *NetDevice) WakeRX() {
	n.trans.irqLock.Lock()
	n.wakePending = true
	n.wakeSeq++
	n.trans.irqLock.Unlock()
	sched.WakeAll(n.trans.IRQWaitKey())
}

func (n *NetDevice) ensureTimer() bool {
	n.trans.irqLock.Lock()
	switch n.timerState {
	case timerRunning:
		n.trans.irqLock.Unlock()
		return true
	case timerSpawning:
		n.trans.irqLock.Unlock()
		return false
	}
	n.timerState = timerSpawning
	n.trans.irqLock.Unlock()

	if sched.Spawn("net-timer", n.rxTimerLoop) == 0 {
		n.trans.irqLock.Lock()
		n.timerState = timerNone
		n.trans.irqLock.Unlock()
		return false
	}
	n.trans.irqLock.Lock()
	n.timerState = timerRunning
	n.trans.irqLock.Unlock()
	return true
}

func (n *NetDevice) rxTimerLoop() {
	for {
		n.trans.irqLock.Lock()
		end := n.rxWaitEnd
		if end == 0 {
			n.trans.irqLock.SleepOn(uintptr(unsafe.Pointer(&n.rxWaitEnd)))
			continue
		}
		now := timer.UptimeMs()
		if now >= end {
			n.rxWaitEnd = 0
			n.wakeSeq++
			n.trans.irqLock.Unlock()
			sched.WakeAll(n.trans.IRQWaitKey())
			continue
		}
		rem := end - now
		n.trans.irqLock.Unlock()
		if rem > 25 {
			rem = 25
		}
		sched.SleepMs(rem)
	}
}

func (n *NetDevice) waitIRQWithTimeout(sinceSeq uint64, timeoutMs uint64) uint64 {
	if !n.trans.irqEnabled {
		sched.Yield()
		return n.trans.IRQCount()
	}
	hasTimer := timeoutMs > 0 && n.ensureTimer()
	deadline := timer.UptimeMs() + timeoutMs

	for {
		n.trans.irqLock.Lock()
		if !n.trans.irqEnabled {
			seq := n.trans.irqSeq
			n.trans.irqLock.Unlock()
			sched.Yield()
			return seq
		}
		if n.trans.irqSeq != sinceSeq {
			seq := n.trans.irqSeq
			n.trans.irqLock.Unlock()
			return seq
		}
		if timeoutMs > 0 && timer.UptimeMs() >= deadline {
			seq := n.trans.irqSeq
			n.trans.irqLock.Unlock()
			return seq
		}
		if !hasTimer && timeoutMs > 0 {
			n.trans.irqLock.Unlock()
			sched.Yield()
			return n.trans.IRQCount()
		}
		if hasTimer {
			if n.rxWaitEnd == 0 || deadline < n.rxWaitEnd {
				n.rxWaitEnd = deadline
				sched.WakeOne(uintptr(unsafe.Pointer(&n.rxWaitEnd)))
			}
		}
		n.trans.irqLock.SleepOn(n.trans.IRQWaitKey())
	}
}

// WaitRX blocks the calling task on the VirtIO-net IRQ waitqueue until either:
//   - an RX packet arrives in the VirtIO RX ring (returns true),
//   - WakeRX() is called (e.g. loopback packet or new TCP timer; returns true), or
//   - timeoutMs elapses when timeoutMs > 0 (returns false).
//
// If IRQ mode is not enabled on the transport, falls back to a short timer sleep.
func (n *NetDevice) WaitRX(timeoutMs uint64) bool {
	if n.HasRX() {
		return true
	}

	n.trans.irqLock.Lock()
	irqOn := n.trans.irqEnabled
	if n.wakePending {
		n.wakePending = false
		n.trans.irqLock.Unlock()
		return true
	}
	n.trans.irqLock.Unlock()

	if !irqOn {
		if timeoutMs == 0 || timeoutMs > 5 {
			timeoutMs = 5
		}
		sched.SleepMs(timeoutMs)
		return n.HasRX()
	}

	hasTimer := false
	var deadline uint64
	if timeoutMs > 0 {
		hasTimer = n.ensureTimer()
		if !hasTimer {
			sleepFor := timeoutMs
			if sleepFor > 5 {
				sleepFor = 5
			}
			sched.SleepMs(sleepFor)
			return n.HasRX()
		}
		deadline = timer.UptimeMs() + timeoutMs
	}

	for {
		n.trans.irqLock.Lock()
		if n.HasRX() {
			n.wakePending = false
			n.trans.irqLock.Unlock()
			return true
		}
		if n.wakePending {
			n.wakePending = false
			n.trans.irqLock.Unlock()
			return true
		}
		if !n.trans.irqEnabled {
			n.trans.irqLock.Unlock()
			sched.SleepMs(5)
			return n.HasRX()
		}
		if timeoutMs > 0 {
			if timer.UptimeMs() >= deadline {
				n.trans.irqLock.Unlock()
				return false
			}
			if n.rxWaitEnd == 0 || deadline < n.rxWaitEnd {
				n.rxWaitEnd = deadline
				sched.WakeOne(uintptr(unsafe.Pointer(&n.rxWaitEnd)))
			}
		}
		n.trans.irqLock.SleepOn(n.trans.IRQWaitKey())
	}
}

// SendPacket transmits a raw Ethernet frame (up to 1514 bytes).
// Serializes full DMA submission and completion via txBusy so concurrent
// callers (e.g. netd + shell/TCP clients) can never clobber descriptor 0 / txPage.
func (n *NetDevice) SendPacket(frame []byte) bool {
	if len(frame) == 0 || len(frame)+netHdrSize > netBufStride {
		return false
	}

	for {
		n.txLock.Lock()
		if !n.txBusy {
			n.txBusy = true
			n.txLock.Unlock()
			break
		}
		n.txLock.SleepOn(uintptr(unsafe.Pointer(&n.txBusy)))
	}

	txSlice := unsafe.Slice((*byte)(unsafe.Pointer(n.txPage)), netHdrSize+len(frame))
	for i := 0; i < netHdrSize; i++ {
		txSlice[i] = 0
	}
	copy(txSlice[netHdrSize:], frame)

	n.txq.Desc[0] = VirtqDesc{
		Addr:  uint64(n.txPage),
		Len:   uint32(netHdrSize + len(frame)),
		Flags: 0,
		Next:  0,
	}
	expected := n.txq.LastUsedIdx + 1
	seq := n.trans.IRQCount()
	n.txq.PushAvail(0)

	// Pre-check UsedIdxVolatile() before waiting so synchronous completions or
	// immediate IRQs never sleep or miss wakeups.
	if n.txq.UsedIdxVolatile() != expected {
		if n.trans.irqEnabled {
			deadline := timer.UptimeMs() + 250
			for n.txq.UsedIdxVolatile() != expected {
				seq = n.waitIRQWithTimeout(seq, 25)
				if timer.UptimeMs() >= deadline {
					break
				}
			}
		} else {
			for n.txq.UsedIdxVolatile() != expected {
				sched.Yield()
			}
		}
	}

	completed := n.txq.UsedIdxVolatile() == expected

	n.txLock.Lock()
	if completed {
		n.txq.LastUsedIdx = expected
		n.txCount++
	} else {
		n.txq.LastUsedIdx = n.txq.UsedIdxVolatile()
	}
	if !n.trans.irqEnabled {
		n.trans.AckInterrupt()
	}
	n.txBusy = false
	n.txLock.Unlock()
	sched.WakeOne(uintptr(unsafe.Pointer(&n.txBusy)))
	return completed
}

// TryRecvPacket checks for a received Ethernet frame, copies it into dst
// (stripping the 12-byte VirtIO net header), and recycles the RX buffer.
func (n *NetDevice) TryRecvPacket(dst []byte) (int, bool) {
	n.rxLock.Lock()
	defer n.rxLock.Unlock()

	q := n.rxq
	if q.LastUsedIdx == q.UsedIdxVolatile() {
		return 0, false
	}

	elem := q.Used.Ring[q.LastUsedIdx%q.Size]
	descIdx := uint16(elem.ID)
	totalLen := int(elem.Len)
	q.LastUsedIdx++

	copied := 0
	if totalLen > netHdrSize {
		payloadLen := totalLen - netHdrSize
		if payloadLen > len(dst) {
			payloadLen = len(dst)
		}
		bufAddr := n.rxBase + uintptr(descIdx)*netBufStride + netHdrSize
		src := unsafe.Slice((*byte)(unsafe.Pointer(bufAddr)), payloadLen)
		copy(dst[:payloadLen], src)
		copied = payloadLen
		n.rxCount++
	}

	// Re-post descriptor back to RX available ring.
	q.PushAvail(descIdx)
	if !n.trans.irqEnabled {
		n.trans.AckInterrupt()
	}
	return copied, copied > 0
}
