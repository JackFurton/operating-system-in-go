// Package net implements GoOS's pure-Go bare-metal network stack over VirtIO-Net:
// Ethernet, ARP, IPv4, ICMP (ping + echo reply), and a TCP HTTP/1.0 server on port 80.
package net

import (
	"github.com/JackFurton/operating-system-in-go/pkg/mm"
	"github.com/JackFurton/operating-system-in-go/pkg/sched"
	"github.com/JackFurton/operating-system-in-go/pkg/timer"
	"github.com/JackFurton/operating-system-in-go/pkg/vfs"
	"github.com/JackFurton/operating-system-in-go/pkg/virtio"
)

const (
	etherARP  uint16 = 0x0806
	etherIPv4 uint16 = 0x0800

	ipProtoICMP byte = 1
	ipProtoTCP  byte = 6

	tcpFlagFIN byte = 0x01
	tcpFlagSYN byte = 0x02
	tcpFlagRST byte = 0x04
	tcpFlagPSH byte = 0x08
	tcpFlagACK byte = 0x10

	httpPort uint16 = 80
)

var (
	// Standard QEMU user-mode networking (SLIRP) addresses.
	LocalIP   = [4]byte{10, 0, 2, 15}
	GatewayIP = [4]byte{10, 0, 2, 2}
	bcastMAC  = [6]byte{0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF}
)

type arpEntry struct {
	ip    [4]byte
	mac   [6]byte
	valid bool
}

type tcpConn struct {
	active     bool
	remoteIP   [4]byte
	remoteMAC  [6]byte
	remotePort uint16
	localPort  uint16
	seq        uint32
	ack        uint32
	responded  bool
}

// Stack owns the VirtIO NIC, ARP cache, ping state, and HTTP/1.0 TCP server.
type Stack struct {
	Dev       *virtio.NetDevice
	Version   string
	arpTable  [8]arpEntry
	conns     [8]tcpConn
	ipID      uint16
	httpCount uint64

	pingWaiting bool
	pingSeq     uint16
	pingGot     bool
	pingRTTMs   uint64
	pingSentMs  uint64
}

var activeStack *Stack

// Init creates and registers the global GoOS network stack.
func Init(dev *virtio.NetDevice, version string) *Stack {
	s := &Stack{
		Dev:     dev,
		Version: version,
		ipID:    1,
	}
	activeStack = s
	return s
}

// Default returns the active network stack (or nil if no VirtIO NIC was detected).
func Default() *Stack { return activeStack }

// HTTPRequests returns the total number of HTTP requests served by GoOS.
func (s *Stack) HTTPRequests() uint64 { return s.httpCount }

// RunDaemon continuously polls the VirtIO NIC and processes incoming Ethernet frames.
func (s *Stack) RunDaemon() {
	// Proactively resolve the QEMU SLIRP gateway MAC on boot.
	s.sendARPRequest(GatewayIP)

	var rxBuf [1600]byte
	for {
		handled := 0
		for handled < 8 {
			n, ok := s.Dev.TryRecvPacket(rxBuf[:])
			if !ok {
				break
			}
			s.handleEthernet(rxBuf[:n])
			handled++
		}
		if handled == 0 {
			sched.SleepMs(5)
		}
	}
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
	for i := range s.arpTable {
		if s.arpTable[i].valid && s.arpTable[i].ip == ip {
			s.arpTable[i].mac = mac
			return
		}
	}
	for i := range s.arpTable {
		if !s.arpTable[i].valid {
			s.arpTable[i] = arpEntry{ip: ip, mac: mac, valid: true}
			return
		}
	}
	s.arpTable[0] = arpEntry{ip: ip, mac: mac, valid: true}
}

func (s *Stack) lookupARP(ip [4]byte) ([6]byte, bool) {
	for i := range s.arpTable {
		if s.arpTable[i].valid && s.arpTable[i].ip == ip {
			return s.arpTable[i].mac, true
		}
	}
	return [6]byte{}, false
}

func (s *Stack) sendARPRequest(targetIP [4]byte) {
	var pkt [42]byte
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

	s.Dev.SendPacket(pkt[:])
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
		var reply [42]byte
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

		s.Dev.SendPacket(reply[:])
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

	if dstIP != LocalIP {
		return
	}
	s.cacheARP(srcIP, srcMAC)

	payload := pkt[ihl:totalLen]
	switch proto {
	case ipProtoICMP:
		s.handleICMP(srcMAC, srcIP, payload)
	case ipProtoTCP:
		s.handleTCP(srcMAC, srcIP, payload)
	}
}

func (s *Stack) sendIPv4(dstMAC [6]byte, dstIP [4]byte, proto byte, payload []byte) {
	totalLen := 20 + len(payload)
	if 14+totalLen > 1514 {
		return
	}
	var frame [1514]byte
	mac := s.Dev.MAC()
	copy(frame[0:6], dstMAC[:])
	copy(frame[6:12], mac[:])
	putBE16(frame[12:14], etherIPv4)

	ip := frame[14 : 14+20]
	ip[0] = 0x45 // IPv4, 20-byte header
	ip[1] = 0
	putBE16(ip[2:4], uint16(totalLen))
	s.ipID++
	putBE16(ip[4:6], s.ipID)
	putBE16(ip[6:8], 0x4000) // Don't Fragment
	ip[8] = 64               // TTL
	ip[9] = proto
	ip[10] = 0
	ip[11] = 0
	copy(ip[12:16], LocalIP[:])
	copy(ip[16:20], dstIP[:])
	putBE16(ip[10:12], checksum(ip))

	copy(frame[34:34+len(payload)], payload)
	s.Dev.SendPacket(frame[:14+totalLen])
}

func (s *Stack) handleICMP(srcMAC [6]byte, srcIP [4]byte, icmp []byte) {
	if len(icmp) < 8 {
		return
	}
	typ := icmp[0]
	if typ == 8 { // Echo Request -> Echo Reply
		reply := make([]byte, len(icmp))
		copy(reply, icmp)
		reply[0] = 0 // Echo Reply
		reply[2] = 0
		reply[3] = 0
		putBE16(reply[2:4], checksum(reply))
		s.sendIPv4(srcMAC, srcIP, ipProtoICMP, reply)
	} else if typ == 0 && s.pingWaiting { // Echo Reply
		seq := getBE16(icmp[6:8])
		if seq == s.pingSeq {
			s.pingRTTMs = timer.UptimeMs() - s.pingSentMs
			s.pingGot = true
			s.pingWaiting = false
		}
	}
}

// Ping sends an ICMP Echo Request to targetIP and waits up to 1500 ms for a reply.
func (s *Stack) Ping(targetIP [4]byte, seq uint16) (uint64, bool) {
	nextHop := targetIP
	if targetIP[0] != LocalIP[0] || targetIP[1] != LocalIP[1] || targetIP[2] != LocalIP[2] {
		nextHop = GatewayIP
	}

	dstMAC, ok := s.lookupARP(nextHop)
	if !ok {
		s.sendARPRequest(nextHop)
		for i := 0; i < 40; i++ {
			sched.SleepMs(10)
			if dstMAC, ok = s.lookupARP(nextHop); ok {
				break
			}
		}
		if !ok {
			return 0, false
		}
	}

	var icmp [64]byte
	icmp[0] = 8 // Echo Request
	icmp[1] = 0
	putBE16(icmp[4:6], 0x474F) // ID = "GO"
	putBE16(icmp[6:8], seq)
	copy(icmp[8:], "GoOS-ICMP-Ping-Payload")
	putBE16(icmp[2:4], checksum(icmp[:]))

	s.pingSeq = seq
	s.pingGot = false
	s.pingWaiting = true
	s.pingSentMs = timer.UptimeMs()

	s.sendIPv4(dstMAC, targetIP, ipProtoICMP, icmp[:])

	deadline := timer.UptimeMs() + 1500
	for !s.pingGot && timer.UptimeMs() < deadline {
		sched.SleepMs(5)
	}
	s.pingWaiting = false
	return s.pingRTTMs, s.pingGot
}

// --- Bare-Metal TCP + HTTP/1.0 Server (Port 80) ---

func (s *Stack) findOrAllocConn(remoteIP [4]byte, remotePort, localPort uint16) *tcpConn {
	for i := range s.conns {
		c := &s.conns[i]
		if c.active && c.remoteIP == remoteIP && c.remotePort == remotePort && c.localPort == localPort {
			return c
		}
	}
	for i := range s.conns {
		if !s.conns[i].active {
			return &s.conns[i]
		}
	}
	s.conns[0] = tcpConn{}
	return &s.conns[0]
}

func (s *Stack) sendTCP(dstMAC [6]byte, dstIP [4]byte, srcPort, dstPort uint16, seq, ack uint32, flags byte, data []byte) {
	segLen := 20 + len(data)
	seg := make([]byte, segLen)
	putBE16(seg[0:2], srcPort)
	putBE16(seg[2:4], dstPort)
	putBE32(seg[4:8], seq)
	putBE32(seg[8:12], ack)
	seg[12] = 5 << 4 // 20-byte header
	seg[13] = flags
	putBE16(seg[14:16], 8192) // Window size
	copy(seg[20:], data)

	csum := tcpChecksum(LocalIP, dstIP, seg)
	putBE16(seg[16:18], csum)
	s.sendIPv4(dstMAC, dstIP, ipProtoTCP, seg)
}

func (s *Stack) handleTCP(srcMAC [6]byte, srcIP [4]byte, tcp []byte) {
	if len(tcp) < 20 {
		return
	}
	srcPort := getBE16(tcp[0:2])
	dstPort := getBE16(tcp[2:4])
	seq := getBE32(tcp[4:8])
	dataOff := int(tcp[12]>>4) * 4
	flags := tcp[13]
	if dataOff < 20 || dataOff > len(tcp) {
		return
	}
	if dstPort != httpPort {
		return
	}
	payload := tcp[dataOff:]

	conn := s.findOrAllocConn(srcIP, srcPort, dstPort)

	if flags&tcpFlagRST != 0 {
		conn.active = false
		return
	}

	if flags&tcpFlagSYN != 0 {
		*conn = tcpConn{
			active:     true,
			remoteIP:   srcIP,
			remoteMAC:  srcMAC,
			remotePort: srcPort,
			localPort:  dstPort,
			seq:        uint32(0x10000000 + timer.Ticks()*131),
			ack:        seq + 1,
		}
		s.sendTCP(srcMAC, srcIP, dstPort, srcPort, conn.seq, conn.ack, tcpFlagSYN|tcpFlagACK, nil)
		conn.seq++
		return
	}

	if !conn.active {
		return
	}

	if len(payload) > 0 && !conn.responded {
		conn.ack = seq + uint32(len(payload))
		resp := s.buildHTTPResponse(payload)
		s.httpCount++
		conn.responded = true
		s.sendTCP(srcMAC, srcIP, dstPort, srcPort, conn.seq, conn.ack, tcpFlagPSH|tcpFlagACK|tcpFlagFIN, resp)
		conn.seq += uint32(len(resp)) + 1
		return
	}

	if flags&tcpFlagFIN != 0 {
		conn.ack = seq + 1
		s.sendTCP(srcMAC, srcIP, dstPort, srcPort, conn.seq, conn.ack, tcpFlagACK, nil)
		conn.active = false
	}
}

func (s *Stack) buildHTTPResponse(req []byte) []byte {
	// Parse "GET <path> HTTP/..."
	path := "/"
	if len(req) > 5 && string(req[0:4]) == "GET " {
		end := 4
		for end < len(req) && req[end] != ' ' && req[end] != '\r' && req[end] != '\n' {
			end++
		}
		path = string(req[4:end])
	}

	contentType := "text/plain"
	var body string

	switch path {
	case "/api/status":
		contentType = "application/json"
		pm := mm.Stats()
		body = `{"os":"GoOS","version":"` + s.Version + `","arch":"aarch64","mmu":true,` +
			`"uptime_ms":` + u64Str(timer.UptimeMs()) + `,` +
			`"pmm_used_kib":` + u64Str(pm.UsedPages*4) + `,` +
			`"pmm_total_kib":` + u64Str(pm.TotalPages*4) + `,` +
			`"tasks":` + u64Str(uint64(len(sched.Tasks()))) + `}` + "\n"
	case "/", "/index.html":
		contentType = "text/html"
		pm := mm.Stats()
		body = "<!doctype html><html><body style=\"font-family:monospace;background:#111528;color:#cdd6f4;padding:24px\">" +
			"<h1 style=\"color:#74c7ec\">GoOS " + s.Version + " (AArch64 Bare-Metal)</h1>" +
			"<p>Served directly from GoOS's pure-Go TCP/IP stack over VirtIO-Net.</p>" +
			"<p>Uptime: " + u64Str(timer.UptimeMs()) + " ms | RAM: " + u64Str(pm.UsedPages*4/1024) + "/" + u64Str(pm.TotalPages*4/1024) + " MiB | Tasks: " + u64Str(uint64(len(sched.Tasks()))) + "</p>" +
			"<p>Endpoints: <a style=\"color:#94e2d5\" href=\"/api/status\">/api/status</a> | " +
			"<a style=\"color:#94e2d5\" href=\"/proc/version\">/proc/version</a> | " +
			"<a style=\"color:#94e2d5\" href=\"/proc/meminfo\">/proc/meminfo</a> | " +
			"<a style=\"color:#94e2d5\" href=\"/proc/tasks\">/proc/tasks</a></p></body></html>\n"
	default:
		if data, err := vfs.ReadFile(path); err == nil {
			body = string(data)
		} else {
			hdr := "HTTP/1.0 404 Not Found\r\nContent-Type: text/plain\r\nConnection: close\r\n\r\n404 Not Found: " + path + "\n"
			return []byte(hdr)
		}
	}

	hdr := "HTTP/1.0 200 OK\r\nContent-Type: " + contentType + "\r\nContent-Length: " + u64Str(uint64(len(body))) + "\r\nConnection: close\r\n\r\n"
	return []byte(hdr + body)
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

func tcpChecksum(srcIP, dstIP [4]byte, seg []byte) uint16 {
	var sum uint32
	sum += uint32(srcIP[0])<<8 | uint32(srcIP[1])
	sum += uint32(srcIP[2])<<8 | uint32(srcIP[3])
	sum += uint32(dstIP[0])<<8 | uint32(dstIP[1])
	sum += uint32(dstIP[2])<<8 | uint32(dstIP[3])
	sum += uint32(ipProtoTCP)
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
