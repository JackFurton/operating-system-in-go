// Package net implements GoOS's pure-Go bare-metal TCP/IP network stack over VirtIO-Net:
// Ethernet, ARP, IPv4, ICMP (ping + echo reply), UDP, RFC-1035 DNS resolver,
// segmented RFC-793 TCP with retransmission + outbound DialTCP, and an HTTP client & server.
package net

import (
	"errors"
	"unsafe"

	"github.com/JackFurton/operating-system-in-go/pkg/ksync"
	"github.com/JackFurton/operating-system-in-go/pkg/sched"
	"github.com/JackFurton/operating-system-in-go/pkg/timer"
	"github.com/JackFurton/operating-system-in-go/pkg/virtio"
)

const (
	etherARP  uint16 = 0x0806
	etherIPv4 uint16 = 0x0800

	ipProtoICMP byte = 1
	ipProtoTCP  byte = 6
	ipProtoUDP  byte = 17

	httpPort uint16 = 80

	maxARPEntries = 16
	maxEthFrame   = 1514
	loRingSize    = 32
)

var (
	// Standard QEMU user-mode networking (SLIRP) addresses and IPv4 loopback.
	LoopbackIP  = [4]byte{127, 0, 0, 1}
	LocalIP     = [4]byte{10, 0, 2, 15}
	GatewayIP   = [4]byte{10, 0, 2, 2}
	DNSServerIP = [4]byte{10, 0, 2, 3}
	bcastMAC    = [6]byte{0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF}

	// Standard network errors.
	ErrNoNetwork         = errors.New("network stack not initialized")
	ErrTimeout           = errors.New("network operation timed out")
	ErrClosed            = errors.New("connection closed")
	ErrReset             = errors.New("connection reset by peer")
	ErrNoRoute           = errors.New("failed to resolve next-hop MAC via ARP")
	ErrConnFull          = errors.New("no free socket slots available")
	ErrDNSFailed         = errors.New("DNS resolution failed")
	ErrBadURL            = errors.New("invalid HTTP URL")
	ErrUnsupportedScheme = errors.New("unsupported URL scheme (only http:// is supported)")
)

type arpEntry struct {
	ip       [4]byte
	mac      [6]byte
	lastUsed uint64
	valid    bool
}

type loFrame struct {
	length int
	data   [maxEthFrame]byte
}

// Stack owns the VirtIO NIC, ARP cache, ping state, UDP sockets, and TCP/HTTP engine.
type Stack struct {
	Dev     *virtio.NetDevice
	Version string

	lock   ksync.SpinLock
	txBusy bool

	// In-kernel loopback ring for 127.0.0.0/8 and LocalIP (10.0.2.15), stored in BSS.
	loLock    ksync.SpinLock
	loRing    [loRingSize]loFrame
	loHead    int
	loTail    int
	loCount   int
	loPackets uint64

	arpTable      [maxARPEntries]arpEntry
	conns         [maxTCPConns]TCPConn
	udpSocks      [maxUDPSocks]udpSocket
	ipID          uint16
	nextEphemeral uint16
	dnsTxID       uint16
	httpCount     uint64

	pingBusy    bool
	pingWaiting bool
	pingSeq     uint16
	pingGot     bool
	pingRTTMs   uint64
	pingSentMs  uint64

	// Reusable packet buffers (stored in BSS via defaultStack, avoiding leaking-heap churn).
	rxBuf      [1600]byte
	txFrame    [maxEthFrame]byte
	httpReqBuf [2048]byte
}

var (
	defaultStack Stack
	activeStack  *Stack
)

// Init creates and registers the global GoOS network stack.
func Init(dev *virtio.NetDevice, version string) *Stack {
	defaultStack = Stack{
		Dev:           dev,
		Version:       version,
		ipID:          1,
		nextEphemeral: 49152,
		dnsTxID:       0x474F,
	}
	for i := range defaultStack.conns {
		defaultStack.conns[i].stack = &defaultStack
	}
	activeStack = &defaultStack
	return activeStack
}

// Default returns the active network stack (or nil if no VirtIO NIC was detected).
func Default() *Stack { return activeStack }

// HTTPRequests returns the total number of HTTP requests served by GoOS.
func (s *Stack) HTTPRequests() uint64 {
	s.lock.Lock()
	n := s.httpCount
	s.lock.Unlock()
	return n
}

// LoopbackPackets returns the total number of frames routed through the in-kernel loopback ring.
func (s *Stack) LoopbackPackets() uint64 {
	s.loLock.Lock()
	n := s.loPackets
	s.loLock.Unlock()
	return n
}

func isLoopbackIP(ip [4]byte) bool {
	return ip[0] == 127 || ip == LocalIP
}

func srcIPFor(dstIP [4]byte) [4]byte {
	if dstIP[0] == 127 {
		return dstIP
	}
	return LocalIP
}

func (s *Stack) enqueueLoopback(frame []byte) bool {
	if len(frame) == 0 || len(frame) > maxEthFrame {
		return false
	}
	s.loLock.Lock()
	if s.loCount >= loRingSize {
		s.loLock.Unlock()
		return false
	}
	slot := &s.loRing[s.loTail]
	slot.length = len(frame)
	copy(slot.data[:len(frame)], frame)
	s.loTail = (s.loTail + 1) % loRingSize
	s.loCount++
	s.loPackets++
	s.loLock.Unlock()

	if s.Dev != nil {
		s.Dev.WakeRX()
	}
	return true
}

func (s *Stack) drainOneLoopback(dst []byte) (int, bool) {
	s.loLock.Lock()
	if s.loCount == 0 {
		s.loLock.Unlock()
		return 0, false
	}
	slot := &s.loRing[s.loHead]
	n := slot.length
	if n > len(dst) {
		n = len(dst)
	}
	copy(dst[:n], slot.data[:n])
	s.loHead = (s.loHead + 1) % loRingSize
	s.loCount--
	s.loLock.Unlock()
	return n, true
}

// RunDaemon dispatches incoming VirtIO-Net and loopback frames and drives TCP
// retransmission & cleanup timers, sleeping on VirtIO-Net RX IRQs when idle.
func (s *Stack) RunDaemon() {
	// Proactively resolve the QEMU SLIRP gateway MAC on boot.
	s.sendARPRequest(GatewayIP)

	for {
		handled := 0
		for handled < 32 {
			if n, ok := s.drainOneLoopback(s.rxBuf[:]); ok {
				s.handleEthernet(s.rxBuf[:n])
				handled++
				continue
			}
			n, ok := s.Dev.TryRecvPacket(s.rxBuf[:])
			if !ok {
				break
			}
			s.handleEthernet(s.rxBuf[:n])
			handled++
		}
		s.tickTCP()
		if handled == 0 {
			timeout := uint64(0)
			if s.hasPendingTCPTimers() {
				timeout = 25
			}
			s.Dev.WaitRX(timeout)
		}
	}
}

func (s *Stack) acquireTX() {
	for {
		s.lock.Lock()
		if !s.txBusy {
			s.txBusy = true
			s.lock.Unlock()
			return
		}
		s.lock.SleepOn(uintptr(unsafe.Pointer(&s.txBusy)))
	}
}

func (s *Stack) releaseTX() {
	s.lock.Lock()
	s.txBusy = false
	s.lock.Unlock()
	sched.WakeOne(uintptr(unsafe.Pointer(&s.txBusy)))
}

func (s *Stack) allocPortLocked() uint16 {
	for tries := 0; tries < 16384; tries++ {
		p := s.nextEphemeral
		s.nextEphemeral++
		if s.nextEphemeral < 49152 {
			s.nextEphemeral = 49152
		}
		if !s.portInUseLocked(p) {
			return p
		}
	}
	return 50000
}

func (s *Stack) portInUseLocked(port uint16) bool {
	for i := range s.conns {
		if s.conns[i].inUse && s.conns[i].localPort == port {
			return true
		}
	}
	for i := range s.udpSocks {
		if s.udpSocks[i].active && s.udpSocks[i].localPort == port {
			return true
		}
	}
	return false
}

func (s *Stack) handleEthernet(frame []byte) {
	if len(frame) < 14 {
		return
	}
	ethType := getBE16(frame[12:14])
	var srcMAC [6]byte
	copy(srcMAC[:], frame[6:12])

	switch ethType {
	case etherARP:
		s.handleARP(frame[14:])
	case etherIPv4:
		s.handleIPv4(srcMAC, frame[14:])
	}
}

func (s *Stack) cacheARP(ip [4]byte, mac [6]byte) {
	now := timer.UptimeMs()
	s.lock.Lock()
	defer s.lock.Unlock()

	oldestIdx := 0
	oldestTime := ^uint64(0)
	for i := range s.arpTable {
		if s.arpTable[i].valid && s.arpTable[i].ip == ip {
			s.arpTable[i].mac = mac
			s.arpTable[i].lastUsed = now
			return
		}
		if !s.arpTable[i].valid {
			s.arpTable[i] = arpEntry{ip: ip, mac: mac, lastUsed: now, valid: true}
			return
		}
		if s.arpTable[i].lastUsed < oldestTime {
			oldestTime = s.arpTable[i].lastUsed
			oldestIdx = i
		}
	}
	s.arpTable[oldestIdx] = arpEntry{ip: ip, mac: mac, lastUsed: now, valid: true}
}

func (s *Stack) lookupARP(ip [4]byte) ([6]byte, bool) {
	now := timer.UptimeMs()
	s.lock.Lock()
	defer s.lock.Unlock()

	for i := range s.arpTable {
		if s.arpTable[i].valid && s.arpTable[i].ip == ip {
			s.arpTable[i].lastUsed = now
			return s.arpTable[i].mac, true
		}
	}
	return [6]byte{}, false
}

func (s *Stack) nextHopIP(targetIP [4]byte) [4]byte {
	if targetIP[0] == LocalIP[0] && targetIP[1] == LocalIP[1] && targetIP[2] == LocalIP[2] {
		return targetIP
	}
	return GatewayIP
}

func (s *Stack) resolveNextHop(targetIP [4]byte, timeoutMs uint64) ([6]byte, bool) {
	if isLoopbackIP(targetIP) {
		return s.Dev.MAC(), true
	}
	nextHop := s.nextHopIP(targetIP)
	if mac, ok := s.lookupARP(nextHop); ok {
		return mac, true
	}
	if timeoutMs == 0 {
		timeoutMs = 1000
	}
	deadline := timer.UptimeMs() + timeoutMs
	var lastReq uint64
	for {
		now := timer.UptimeMs()
		if lastReq == 0 || now-lastReq >= 200 {
			s.sendARPRequest(nextHop)
			lastReq = now
		}
		sched.SleepMs(10)
		if mac, ok := s.lookupARP(nextHop); ok {
			return mac, true
		}
		if timer.UptimeMs() >= deadline {
			return [6]byte{}, false
		}
	}
}

func (s *Stack) sendARPRequest(targetIP [4]byte) {
	s.acquireTX()
	pkt := s.txFrame[:42]
	for i := range pkt {
		pkt[i] = 0
	}
	mac := s.Dev.MAC()
	copy(pkt[0:6], bcastMAC[:])
	copy(pkt[6:12], mac[:])
	putBE16(pkt[12:14], etherARP)

	// ARP payload (28 bytes)
	putBE16(pkt[14:16], 1)         // HTYPE Ethernet
	putBE16(pkt[16:18], etherIPv4) // PTYPE IPv4
	pkt[18] = 6                    // HLEN
	pkt[19] = 4                    // PLEN
	putBE16(pkt[20:22], 1)         // OPER Request
	copy(pkt[22:28], mac[:])
	copy(pkt[28:32], LocalIP[:])
	copy(pkt[38:42], targetIP[:])

	s.Dev.SendPacket(pkt)
	s.releaseTX()
}

func (s *Stack) handleARP(payload []byte) {
	if len(payload) < 28 {
		return
	}
	oper := getBE16(payload[6:8])
	var senderMAC [6]byte
	var senderIP, targetIP [4]byte
	copy(senderMAC[:], payload[8:14])
	copy(senderIP[:], payload[14:18])
	copy(targetIP[:], payload[24:28])

	s.cacheARP(senderIP, senderMAC)

	// Reply to ARP requests asking for our IP.
	if oper == 1 && targetIP == LocalIP {
		s.acquireTX()
		reply := s.txFrame[:42]
		mac := s.Dev.MAC()
		copy(reply[0:6], senderMAC[:])
		copy(reply[6:12], mac[:])
		putBE16(reply[12:14], etherARP)

		putBE16(reply[14:16], 1)
		putBE16(reply[16:18], etherIPv4)
		reply[18] = 6
		reply[19] = 4
		putBE16(reply[20:22], 2) // OPER Reply
		copy(reply[22:28], mac[:])
		copy(reply[28:32], LocalIP[:])
		copy(reply[32:38], senderMAC[:])
		copy(reply[38:42], senderIP[:])

		s.Dev.SendPacket(reply)
		s.releaseTX()
	}
}

func (s *Stack) handleIPv4(srcMAC [6]byte, pkt []byte) {
	if len(pkt) < 20 || (pkt[0]>>4) != 4 {
		return
	}
	ihl := int(pkt[0]&0x0F) * 4
	totalLen := int(getBE16(pkt[2:4]))
	if ihl < 20 || totalLen > len(pkt) || totalLen < ihl {
		return
	}
	proto := pkt[9]
	var srcIP, dstIP [4]byte
	copy(srcIP[:], pkt[12:16])
	copy(dstIP[:], pkt[16:20])

	if dstIP != LocalIP && dstIP[0] != 127 {
		return
	}
	// Cache the sender MAC only for non-loopback packets.
	if !isLoopbackIP(srcIP) && !isLoopbackIP(dstIP) {
		if srcIP[0] == LocalIP[0] && srcIP[1] == LocalIP[1] && srcIP[2] == LocalIP[2] {
			s.cacheARP(srcIP, srcMAC)
		} else {
			s.cacheARP(GatewayIP, srcMAC)
		}
	}

	payload := pkt[ihl:totalLen]
	switch proto {
	case ipProtoICMP:
		s.handleICMP(srcMAC, srcIP, payload)
	case ipProtoUDP:
		s.handleUDP(srcMAC, srcIP, dstIP, payload)
	case ipProtoTCP:
		s.handleTCP(srcMAC, srcIP, payload)
	}
}

// transmitIPv4LockedTX fills Ethernet + IPv4 headers in s.txFrame for an L4 payload
// already written into s.txFrame[34 : 34+payloadLen], then transmits the frame
// (routing 127.0.0.0/8 and LocalIP directly through the in-kernel loopback ring).
// Caller MUST hold txBusy via acquireTX() and NOT hold s.lock.
func (s *Stack) transmitIPv4LockedTX(dstMAC [6]byte, dstIP [4]byte, proto byte, payloadLen int) bool {
	totalLen := 20 + payloadLen
	if 14+totalLen > maxEthFrame {
		return false
	}

	s.lock.Lock()
	s.ipID++
	id := s.ipID
	s.lock.Unlock()

	srcIP := srcIPFor(dstIP)
	mac := s.Dev.MAC()
	copy(s.txFrame[0:6], dstMAC[:])
	copy(s.txFrame[6:12], mac[:])
	putBE16(s.txFrame[12:14], etherIPv4)

	ip := s.txFrame[14:34]
	ip[0] = 0x45 // IPv4, 20-byte header
	ip[1] = 0
	putBE16(ip[2:4], uint16(totalLen))
	putBE16(ip[4:6], id)
	putBE16(ip[6:8], 0x4000) // Don't Fragment
	ip[8] = 64               // TTL
	ip[9] = proto
	ip[10] = 0
	ip[11] = 0
	copy(ip[12:16], srcIP[:])
	copy(ip[16:20], dstIP[:])
	putBE16(ip[10:12], checksum(ip))

	if isLoopbackIP(dstIP) {
		return s.enqueueLoopback(s.txFrame[:14+totalLen])
	}
	return s.Dev.SendPacket(s.txFrame[:14+totalLen])
}

func (s *Stack) handleICMP(srcMAC [6]byte, srcIP [4]byte, icmp []byte) {
	if len(icmp) < 8 {
		return
	}
	typ := icmp[0]
	if typ == 8 { // Echo Request -> Echo Reply (zero-alloc via s.txFrame)
		if 34+len(icmp) > maxEthFrame {
			return
		}
		s.acquireTX()
		reply := s.txFrame[34 : 34+len(icmp)]
		copy(reply, icmp)
		reply[0] = 0 // Echo Reply
		reply[2] = 0
		reply[3] = 0
		putBE16(reply[2:4], checksum(reply))
		s.transmitIPv4LockedTX(srcMAC, srcIP, ipProtoICMP, len(icmp))
		s.releaseTX()
	} else if typ == 0 { // Echo Reply
		seq := getBE16(icmp[6:8])
		s.lock.Lock()
		if s.pingWaiting && seq == s.pingSeq {
			s.pingRTTMs = timer.UptimeMs() - s.pingSentMs
			s.pingGot = true
			s.pingWaiting = false
		}
		s.lock.Unlock()
	}
}

// Ping sends an ICMP Echo Request to targetIP using the default network stack.
func Ping(targetIP [4]byte, seq uint16) (uint64, bool) {
	if activeStack == nil {
		return 0, false
	}
	return activeStack.Ping(targetIP, seq)
}

// Ping sends an ICMP Echo Request to targetIP and waits up to 1500 ms for a reply.
func (s *Stack) Ping(targetIP [4]byte, seq uint16) (uint64, bool) {
	dstMAC, ok := s.resolveNextHop(targetIP, 1000)
	if !ok {
		return 0, false
	}

	// Serialize concurrent Ping() callers.
	for {
		s.lock.Lock()
		if !s.pingBusy {
			s.pingBusy = true
			s.pingSeq = seq
			s.pingGot = false
			s.pingWaiting = true
			s.pingSentMs = timer.UptimeMs()
			s.lock.Unlock()
			break
		}
		s.lock.Unlock()
		sched.SleepMs(5)
	}

	s.acquireTX()
	icmp := s.txFrame[34 : 34+64]
	for i := range icmp {
		icmp[i] = 0
	}
	icmp[0] = 8 // Echo Request
	icmp[1] = 0
	putBE16(icmp[4:6], 0x474F) // ID = "GO"
	putBE16(icmp[6:8], seq)
	copy(icmp[8:], "GoOS-ICMP-Ping-Payload")
	putBE16(icmp[2:4], checksum(icmp))
	s.transmitIPv4LockedTX(dstMAC, targetIP, ipProtoICMP, 64)
	s.releaseTX()

	deadline := timer.UptimeMs() + 1500
	yields := 0
	for {
		s.lock.Lock()
		got := s.pingGot
		rtt := s.pingRTTMs
		if got || timer.UptimeMs() >= deadline {
			s.pingWaiting = false
			s.pingBusy = false
			s.lock.Unlock()
			return rtt, got
		}
		s.lock.Unlock()
		if yields < 2 {
			yields++
			sched.Yield()
		} else {
			sched.SleepMs(5)
		}
	}
}

// ParseIPv4 parses a dotted-quad IPv4 literal ("a.b.c.d").
func ParseIPv4(str string) ([4]byte, bool) {
	var out [4]byte
	part := 0
	val := 0
	digits := 0
	for i := 0; i <= len(str); i++ {
		if i == len(str) || str[i] == '.' {
			if digits == 0 || val > 255 || part >= 4 {
				return out, false
			}
			out[part] = byte(val)
			part++
			val = 0
			digits = 0
			continue
		}
		if str[i] < '0' || str[i] > '9' {
			return out, false
		}
		val = val*10 + int(str[i]-'0')
		digits++
		if digits > 3 {
			return out, false
		}
	}
	return out, part == 4
}

// FormatIPv4 formats an IPv4 address as a dotted-quad string with a single allocation.
func FormatIPv4(ip [4]byte) string {
	var buf [16]byte
	n := formatIPv4Into(buf[:], ip)
	return string(buf[:n])
}

func formatIPv4Into(dst []byte, ip [4]byte) int {
	n := 0
	for i := 0; i < 4; i++ {
		if i > 0 {
			dst[n] = '.'
			n++
		}
		v := ip[i]
		if v >= 100 {
			dst[n] = '0' + v/100
			n++
			v %= 100
			dst[n] = '0' + v/10
			n++
			dst[n] = '0' + v%10
			n++
		} else if v >= 10 {
			dst[n] = '0' + v/10
			n++
			dst[n] = '0' + v%10
			n++
		} else {
			dst[n] = '0' + v
			n++
		}
	}
	return n
}

func checksum(data []byte) uint16 {
	var sum uint32
	for i := 0; i+1 < len(data); i += 2 {
		sum += uint32(data[i])<<8 | uint32(data[i+1])
	}
	if len(data)%2 == 1 {
		sum += uint32(data[len(data)-1]) << 8
	}
	for sum>>16 != 0 {
		sum = (sum & 0xFFFF) + (sum >> 16)
	}
	return ^uint16(sum)
}

func pseudoChecksum(srcIP, dstIP [4]byte, proto byte, seg []byte) uint16 {
	var sum uint32
	sum += uint32(srcIP[0])<<8 | uint32(srcIP[1])
	sum += uint32(srcIP[2])<<8 | uint32(srcIP[3])
	sum += uint32(dstIP[0])<<8 | uint32(dstIP[1])
	sum += uint32(dstIP[2])<<8 | uint32(dstIP[3])
	sum += uint32(proto)
	sum += uint32(len(seg))
	for i := 0; i+1 < len(seg); i += 2 {
		sum += uint32(seg[i])<<8 | uint32(seg[i+1])
	}
	if len(seg)%2 == 1 {
		sum += uint32(seg[len(seg)-1]) << 8
	}
	for sum>>16 != 0 {
		sum = (sum & 0xFFFF) + (sum >> 16)
	}
	return ^uint16(sum)
}

func getBE16(b []byte) uint16 { return uint16(b[0])<<8 | uint16(b[1]) }
func putBE16(b []byte, v uint16) {
	b[0] = byte(v >> 8)
	b[1] = byte(v)
}
func getBE32(b []byte) uint32 {
	return uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])
}
func putBE32(b []byte, v uint32) {
	b[0] = byte(v >> 24)
	b[1] = byte(v >> 16)
	b[2] = byte(v >> 8)
	b[3] = byte(v)
}

func u64Str(v uint64) string {
	if v == 0 {
		return "0"
	}
	var buf [24]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	return string(buf[i:])
}
