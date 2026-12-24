package virtio

import (
	"unsafe"

	"github.com/JackFurton/operating-system-in-go/pkg/ksync"
	"github.com/JackFurton/operating-system-in-go/pkg/mm"
	"github.com/JackFurton/operating-system-in-go/pkg/psci"
	"github.com/JackFurton/operating-system-in-go/pkg/sched"
)

const (
	netFeatureMAC uint32 = 1 << 5
	netHdrSize           = 12 // VirtIO 1.0+ virtio_net_hdr size
	netBufStride         = 2048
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
			break
		}
		n.txLock.Unlock()
		sched.Yield()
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
	n.txq.PushAvail(0)
	n.txLock.Unlock()

	for n.txq.UsedIdxVolatile() != expected {
		sched.Yield()
	}

	n.txLock.Lock()
	n.txq.LastUsedIdx = expected
	n.trans.AckInterrupt()
	n.txCount++
	n.txBusy = false
	n.txLock.Unlock()
	return true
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
	n.trans.AckInterrupt()
	return copied, copied > 0
}
