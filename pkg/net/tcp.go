package net

import (
	"io"

	"github.com/JackFurton/operating-system-in-go/pkg/sched"
	"github.com/JackFurton/operating-system-in-go/pkg/timer"
)

const (
	tcpFlagFIN byte = 0x01
	tcpFlagSYN byte = 0x02
	tcpFlagRST byte = 0x04
	tcpFlagPSH byte = 0x08
	tcpFlagACK byte = 0x10

	tcpMSS            = 1460
	tcpMinMSS         = 536
	maxTCPConns       = 24
	tcpRxBufSize      = 16384
	tcpTxBufSize      = 16384
	tcpInitRTOMs      = 250
	tcpMaxRTOMs       = 4000
	tcpMaxRetries     = 6
	tcpTimeWaitMs     = 2000
	tcpFinWait2Ms     = 5000
	tcpDefaultTimeout = 10000
)

// TCPState represents an RFC-793 TCP connection state.
type TCPState uint8

const (
	TCPClosed TCPState = iota
	TCPSynSent
	TCPSynRcvd
	TCPEstablished
	TCPFinWait1
	TCPFinWait2
	TCPCloseWait
	TCPLastAck
	TCPTimeWait
)

func (st TCPState) String() string {
	switch st {
	case TCPClosed:
		return "CLOSED"
	case TCPSynSent:
		return "SYN_SENT"
	case TCPSynRcvd:
		return "SYN_RCVD"
	case TCPEstablished:
		return "ESTABLISHED"
	case TCPFinWait1:
		return "FIN_WAIT_1"
	case TCPFinWait2:
		return "FIN_WAIT_2"
	case TCPCloseWait:
		return "CLOSE_WAIT"
	case TCPLastAck:
		return "LAST_ACK"
	case TCPTimeWait:
		return "TIME_WAIT"
	default:
		return "UNKNOWN"
	}
}

// TCPConn represents an active RFC-793 TCP socket (client or server).
type TCPConn struct {
	stack        *Stack
	inUse        bool
	userOwned    bool
	isHTTPServer bool
	state        TCPState

	remoteIP   [4]byte
	remoteMAC  [6]byte
	remotePort uint16
	localPort  uint16

	// Send state
	sndUna    uint32
	sndNxt    uint32
	sndWnd    uint32
	peerMSS   int
	finQueued bool
	finSent   bool

	// Receive state
	rcvNxt  uint32
	peerFIN bool

	// Retransmission & lifecycle timers
	rtxDeadline      uint64
	rtoMs            uint64
	rtxRetries       int
	timeWaitDeadline uint64
	readTimeoutMs    uint64
	writeTimeoutMs   uint64
	resetErr         bool

	// HTTP server streaming state
	httpHandled bool
	httpResp    []byte
	httpOff     int

	// Ring buffers (live in Stack BSS — zero leaking-heap cost per connection)
	rxBuf  [tcpRxBufSize]byte
	rxHead int
	rxLen  int

	txBuf  [tcpTxBufSize]byte
	txHead int
	txLen  int
	txSent int
}

// RemoteIP returns the remote IPv4 address of the connection.
func (c *TCPConn) RemoteIP() [4]byte { return c.remoteIP }

// RemotePort returns the remote TCP port.
func (c *TCPConn) RemotePort() uint16 { return c.remotePort }

// LocalPort returns the local TCP port.
func (c *TCPConn) LocalPort() uint16 { return c.localPort }

// State returns the current TCP state.
func (c *TCPConn) State() TCPState {
	c.stack.lock.Lock()
	st := c.state
	c.stack.lock.Unlock()
	return st
}

// SetReadTimeout sets the Read timeout in milliseconds (0 uses default 10s).
func (c *TCPConn) SetReadTimeout(ms uint64) {
	c.stack.lock.Lock()
	c.readTimeoutMs = ms
	c.stack.lock.Unlock()
}

// SetWriteTimeout sets the Write timeout in milliseconds (0 uses default 10s).
func (c *TCPConn) SetWriteTimeout(ms uint64) {
	c.stack.lock.Lock()
	c.writeTimeoutMs = ms
	c.stack.lock.Unlock()
}

func seqLT(a, b uint32) bool { return int32(a-b) < 0 }
func seqLE(a, b uint32) bool { return int32(a-b) <= 0 }
func seqGT(a, b uint32) bool { return int32(a-b) > 0 }
func seqGE(a, b uint32) bool { return int32(a-b) >= 0 }

func (c *TCPConn) rcvWndLocked() uint16 {
	avail := tcpRxBufSize - c.rxLen
	if avail < 0 {
		avail = 0
	}
	if avail > 65535 {
		avail = 65535
	}
	return uint16(avail)
}

func (c *TCPConn) rxWriteLocked(data []byte) int {
	avail := tcpRxBufSize - c.rxLen
	n := len(data)
	if n > avail {
		n = avail
	}
	for i := 0; i < n; i++ {
		c.rxBuf[(c.rxHead+c.rxLen+i)%tcpRxBufSize] = data[i]
	}
	c.rxLen += n
	return n
}

func (c *TCPConn) rxReadLocked(dst []byte) int {
	n := len(dst)
	if n > c.rxLen {
		n = c.rxLen
	}
	for i := 0; i < n; i++ {
		dst[i] = c.rxBuf[(c.rxHead+i)%tcpRxBufSize]
	}
	c.rxHead = (c.rxHead + n) % tcpRxBufSize
	c.rxLen -= n
	return n
}

func (c *TCPConn) txWriteLocked(data []byte) int {
	avail := tcpTxBufSize - c.txLen
	n := len(data)
	if n > avail {
		n = avail
	}
	for i := 0; i < n; i++ {
		c.txBuf[(c.txHead+c.txLen+i)%tcpTxBufSize] = data[i]
	}
	c.txLen += n
	return n
}

func (c *TCPConn) txPeekLocked(offset int, dst []byte) int {
	if offset >= c.txLen {
		return 0
	}
	n := len(dst)
	if rem := c.txLen - offset; n > rem {
		n = rem
	}
	for i := 0; i < n; i++ {
		dst[i] = c.txBuf[(c.txHead+offset+i)%tcpTxBufSize]
	}
	return n
}

func (c *TCPConn) resetSlotLocked() {
	s := c.stack
	*c = TCPConn{stack: s}
}

func (c *TCPConn) closeOrReleaseLocked() {
	c.state = TCPClosed
	c.rtxDeadline = 0
	c.timeWaitDeadline = 0
	c.httpResp = nil
	c.httpOff = 0
	if !c.userOwned {
		c.resetSlotLocked()
	}
}

// ActiveTCPConns returns the count of non-CLOSED TCP connection slots.
func (s *Stack) ActiveTCPConns() int {
	s.lock.Lock()
	n := 0
	for i := range s.conns {
		if s.conns[i].inUse && s.conns[i].state != TCPClosed {
			n++
		}
	}
	s.lock.Unlock()
	return n
}

func (s *Stack) hasPendingTCPTimers() bool {
	s.lock.Lock()
	for i := range s.conns {
		c := &s.conns[i]
		if c.inUse && (c.rtxDeadline != 0 || c.timeWaitDeadline != 0) {
			s.lock.Unlock()
			return true
		}
	}
	s.lock.Unlock()
	return false
}

func (s *Stack) findConnLocked(remoteIP [4]byte, remotePort, localPort uint16) *TCPConn {
	for i := range s.conns {
		c := &s.conns[i]
		if c.inUse && c.remoteIP == remoteIP && c.remotePort == remotePort && c.localPort == localPort {
			return c
		}
	}
	return nil
}

func (s *Stack) allocConnLocked() *TCPConn {
	for i := range s.conns {
		if !s.conns[i].inUse {
			s.conns[i].resetSlotLocked()
			s.conns[i].inUse = true
			return &s.conns[i]
		}
	}
	// Never clobber an active connection; only reclaim the oldest non-user TIME_WAIT slot.
	oldestIdx := -1
	oldestTime := ^uint64(0)
	for i := range s.conns {
		c := &s.conns[i]
		if c.inUse && !c.userOwned && c.state == TCPTimeWait && c.timeWaitDeadline < oldestTime {
			oldestTime = c.timeWaitDeadline
			oldestIdx = i
		}
	}
	if oldestIdx >= 0 {
		s.conns[oldestIdx].resetSlotLocked()
		s.conns[oldestIdx].inUse = true
		return &s.conns[oldestIdx]
	}
	return nil
}

// sendTCPSegment builds and transmits a single TCP segment using s.txFrame (zero heap allocs).
// Caller MUST NOT hold s.lock or txBusy.
func (s *Stack) sendTCPSegment(dstMAC [6]byte, dstIP [4]byte, srcPort, dstPort uint16, seq, ack uint32, flags byte, window uint16, data []byte, mssOpt uint16) bool {
	hdrLen := 20
	if mssOpt > 0 {
		hdrLen = 24
	}
	segLen := hdrLen + len(data)
	if 34+segLen > maxEthFrame {
		return false
	}

	s.acquireTX()
	seg := s.txFrame[34 : 34+segLen]
	putBE16(seg[0:2], srcPort)
	putBE16(seg[2:4], dstPort)
	putBE32(seg[4:8], seq)
	putBE32(seg[8:12], ack)
	seg[12] = byte(hdrLen/4) << 4
	seg[13] = flags
	putBE16(seg[14:16], window)
	seg[16] = 0
	seg[17] = 0
	seg[18] = 0
	seg[19] = 0
	if mssOpt > 0 {
		seg[20] = 2 // Kind = MSS
		seg[21] = 4 // Length = 4
		putBE16(seg[22:24], mssOpt)
	}
	if len(data) > 0 {
		copy(seg[hdrLen:], data)
	}
	csum := pseudoChecksum(srcIPFor(dstIP), dstIP, ipProtoTCP, seg)
	putBE16(seg[16:18], csum)

	ok := s.transmitIPv4LockedTX(dstMAC, dstIP, ipProtoTCP, segLen)
	s.releaseTX()
	return ok
}

// parseTCPMSS extracts the MSS option from a SYN/SYN+ACK header if present.
func parseTCPMSS(tcp []byte, dataOff int) int {
	mss := tcpMSS
	for i := 20; i < dataOff; {
		kind := tcp[i]
		if kind == 0 { // End of option list
			break
		}
		if kind == 1 { // NOP
			i++
			continue
		}
		if i+1 >= dataOff {
			break
		}
		optLen := int(tcp[i+1])
		if optLen < 2 || i+optLen > dataOff {
			break
		}
		if kind == 2 && optLen == 4 {
			v := int(getBE16(tcp[i+2 : i+4]))
			if v < tcpMinMSS {
				v = tcpMinMSS
			}
			if v > tcpMSS {
				v = tcpMSS
			}
			mss = v
		}
		i += optLen
	}
	return mss
}

// DialTCP opens an outbound TCP connection using the default network stack.
func DialTCP(ip [4]byte, port uint16, timeoutMs uint64) (*TCPConn, error) {
	if activeStack == nil {
		return nil, ErrNoNetwork
	}
	return activeStack.DialTCP(ip, port, timeoutMs)
}

// DialTCP initiates an outbound RFC-793 3-way TCP handshake to ip:port.
func (s *Stack) DialTCP(ip [4]byte, port uint16, timeoutMs uint64) (*TCPConn, error) {
	if timeoutMs == 0 {
		timeoutMs = 5000
	}
	dstMAC, ok := s.resolveNextHop(ip, timeoutMs)
	if !ok {
		return nil, ErrNoRoute
	}

	now := timer.UptimeMs()
	s.lock.Lock()
	c := s.allocConnLocked()
	if c == nil {
		s.lock.Unlock()
		return nil, ErrConnFull
	}
	localPort := s.allocPortLocked()
	isn := uint32(0x20000000 + (timer.UptimeUs()^uint64(localPort)*1315423911))

	c.userOwned = true
	c.state = TCPSynSent
	c.remoteIP = ip
	c.remoteMAC = dstMAC
	c.remotePort = port
	c.localPort = localPort
	c.sndUna = isn
	c.sndNxt = isn + 1
	c.sndWnd = 8192
	c.peerMSS = tcpMSS
	c.rtoMs = tcpInitRTOMs
	c.rtxDeadline = now + tcpInitRTOMs
	c.readTimeoutMs = tcpDefaultTimeout
	c.writeTimeoutMs = tcpDefaultTimeout
	wnd := c.rcvWndLocked()
	s.lock.Unlock()

	s.sendTCPSegment(dstMAC, ip, localPort, port, isn, 0, tcpFlagSYN, wnd, nil, tcpMSS)
	if s.Dev != nil {
		s.Dev.WakeRX()
	}

	deadline := now + timeoutMs
	yields := 0
	for {
		s.lock.Lock()
		st := c.state
		rst := c.resetErr
		if st == TCPEstablished {
			s.lock.Unlock()
			return c, nil
		}
		if st == TCPClosed {
			c.resetSlotLocked()
			s.lock.Unlock()
			if rst {
				return nil, ErrReset
			}
			return nil, ErrTimeout
		}
		if timer.UptimeMs() >= deadline {
			c.resetSlotLocked()
			s.lock.Unlock()
			return nil, ErrTimeout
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

// Read reads up to len(p) bytes from the TCP connection, returning io.EOF on clean peer close.
func (c *TCPConn) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	s := c.stack
	s.lock.Lock()
	timeout := c.readTimeoutMs
	if timeout == 0 {
		timeout = tcpDefaultTimeout
	}
	s.lock.Unlock()

	deadline := timer.UptimeMs() + timeout
	yields := 0
	for {
		s.lock.Lock()
		if !c.inUse {
			s.lock.Unlock()
			return 0, ErrClosed
		}
		if c.rxLen > 0 {
			oldAvail := tcpRxBufSize - c.rxLen
			n := c.rxReadLocked(p)
			newAvail := tcpRxBufSize - c.rxLen
			needWinUpdate := oldAvail < tcpMSS && newAvail >= tcpMSS &&
				(c.state == TCPEstablished || c.state == TCPFinWait1 || c.state == TCPFinWait2)
			var dstMAC [6]byte
			var dstIP [4]byte
			var srcPort, dstPort, wnd uint16
			var seq, ack uint32
			if needWinUpdate {
				dstMAC = c.remoteMAC
				dstIP = c.remoteIP
				srcPort = c.localPort
				dstPort = c.remotePort
				seq = c.sndNxt
				ack = c.rcvNxt
				wnd = c.rcvWndLocked()
			}
			s.lock.Unlock()
			if needWinUpdate {
				s.sendTCPSegment(dstMAC, dstIP, srcPort, dstPort, seq, ack, tcpFlagACK, wnd, nil, 0)
			}
			return n, nil
		}
		if c.resetErr {
			s.lock.Unlock()
			return 0, ErrReset
		}
		if c.peerFIN || c.state == TCPClosed || c.state == TCPTimeWait || c.state == TCPLastAck {
			s.lock.Unlock()
			return 0, io.EOF
		}
		if timer.UptimeMs() >= deadline {
			s.lock.Unlock()
			return 0, ErrTimeout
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

// Write transmits p over the TCP connection, automatically segmenting into MSS-sized frames.
func (c *TCPConn) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	s := c.stack
	s.lock.Lock()
	timeout := c.writeTimeoutMs
	if timeout == 0 {
		timeout = tcpDefaultTimeout
	}
	s.lock.Unlock()

	written := 0
	deadline := timer.UptimeMs() + timeout
	for written < len(p) {
		s.lock.Lock()
		if !c.inUse {
			s.lock.Unlock()
			return written, ErrClosed
		}
		if c.resetErr {
			s.lock.Unlock()
			return written, ErrReset
		}
		if c.state != TCPEstablished && c.state != TCPCloseWait {
			s.lock.Unlock()
			return written, ErrClosed
		}
		n := c.txWriteLocked(p[written:])
		written += n
		s.lock.Unlock()

		if n > 0 {
			s.flushTCP(c)
			deadline = timer.UptimeMs() + timeout
			continue
		}
		if timer.UptimeMs() >= deadline {
			return written, ErrTimeout
		}
		sched.SleepMs(5)
	}
	return written, nil
}

// Close initiates a graceful TCP FIN close and releases user ownership of the connection slot.
func (c *TCPConn) Close() error {
	s := c.stack
	s.lock.Lock()
	if !c.inUse || !c.userOwned {
		s.lock.Unlock()
		return nil
	}
	c.userOwned = false
	switch c.state {
	case TCPEstablished, TCPCloseWait:
		c.finQueued = true
		s.lock.Unlock()
		s.flushTCP(c)
		return nil
	case TCPClosed, TCPSynSent:
		c.resetSlotLocked()
		s.lock.Unlock()
		return nil
	default:
		// Already closing (FIN_WAIT_1, FIN_WAIT_2, LAST_ACK, TIME_WAIT):
		// netd will drive the remaining handshake and reclaim the slot.
		s.lock.Unlock()
		return nil
	}
}

// flushTCP sends any queued unsent data segments (bounded by MSS and peer window)
// and transmits a queued FIN once all data bytes have been sent.
// Returns true if at least one TCP segment was transmitted.
func (s *Stack) flushTCP(c *TCPConn) bool {
	var segBuf [tcpMSS]byte
	sentAny := false

	for sentRounds := 0; sentRounds < 8; sentRounds++ {
		s.lock.Lock()
		if !c.inUse || (c.state != TCPEstablished && c.state != TCPCloseWait && c.state != TCPFinWait1) {
			s.lock.Unlock()
			return sentAny
		}

		// Top up txBuf from HTTP server streaming buffer if present.
		if c.isHTTPServer && c.httpOff < len(c.httpResp) {
			n := c.txWriteLocked(c.httpResp[c.httpOff:])
			c.httpOff += n
			if c.httpOff >= len(c.httpResp) {
				c.httpResp = nil
				c.finQueued = true
			}
		}

		unsent := c.txLen - c.txSent
		winSpace := int(c.sndWnd) - c.txSent
		if unsent > 0 && winSpace > 0 {
			mss := c.peerMSS
			if mss < tcpMinMSS || mss > tcpMSS {
				mss = tcpMSS
			}
			chunk := unsent
			if chunk > winSpace {
				chunk = winSpace
			}
			if chunk > mss {
				chunk = mss
			}
			n := c.txPeekLocked(c.txSent, segBuf[:chunk])
			seq := c.sndUna + uint32(c.txSent)
			ack := c.rcvNxt
			flags := tcpFlagACK
			if c.txSent+n == c.txLen {
				flags |= tcpFlagPSH
			}
			c.txSent += n
			c.sndNxt = c.sndUna + uint32(c.txSent)
			armedTimer := false
			if c.rtxDeadline == 0 {
				c.rtoMs = tcpInitRTOMs
				c.rtxDeadline = timer.UptimeMs() + c.rtoMs
				armedTimer = true
			}
			dstMAC := c.remoteMAC
			dstIP := c.remoteIP
			srcPort := c.localPort
			dstPort := c.remotePort
			wnd := c.rcvWndLocked()
			s.lock.Unlock()

			s.sendTCPSegment(dstMAC, dstIP, srcPort, dstPort, seq, ack, flags, wnd, segBuf[:n], 0)
			if armedTimer && s.Dev != nil {
				s.Dev.WakeRX()
			}
			sentAny = true
			continue
		}

		// Send FIN once all queued bytes have been transmitted.
		if c.txSent == c.txLen && c.finQueued && !c.finSent && (c.state == TCPEstablished || c.state == TCPCloseWait) {
			seq := c.sndNxt
			ack := c.rcvNxt
			c.finSent = true
			c.sndNxt++
			if c.state == TCPEstablished {
				c.state = TCPFinWait1
			} else {
				c.state = TCPLastAck
			}
			armedTimer := false
			if c.rtxDeadline == 0 {
				c.rtoMs = tcpInitRTOMs
				c.rtxDeadline = timer.UptimeMs() + c.rtoMs
				armedTimer = true
			}
			dstMAC := c.remoteMAC
			dstIP := c.remoteIP
			srcPort := c.localPort
			dstPort := c.remotePort
			wnd := c.rcvWndLocked()
			s.lock.Unlock()

			s.sendTCPSegment(dstMAC, dstIP, srcPort, dstPort, seq, ack, tcpFlagFIN|tcpFlagACK, wnd, nil, 0)
			if armedTimer && s.Dev != nil {
				s.Dev.WakeRX()
			}
			return true
		}

		s.lock.Unlock()
		return sentAny
	}
	return sentAny
}

// tickTCP runs periodically from netd to drive retransmissions and TIME_WAIT expiration.
func (s *Stack) tickTCP() {
	now := timer.UptimeMs()
	var segBuf [tcpMSS]byte

	for i := 0; i < maxTCPConns; i++ {
		var (
			doSend  bool
			dstMAC  [6]byte
			dstIP   [4]byte
			srcPort uint16
			dstPort uint16
			seq     uint32
			ack     uint32
			flags   byte
			wnd     uint16
			segLen  int
			mssOpt  uint16
		)

		s.lock.Lock()
		c := &s.conns[i]
		if !c.inUse {
			s.lock.Unlock()
			continue
		}

		if (c.state == TCPTimeWait || c.state == TCPFinWait2) && c.timeWaitDeadline != 0 && now >= c.timeWaitDeadline {
			c.closeOrReleaseLocked()
			s.lock.Unlock()
			continue
		}

		if c.rtxDeadline != 0 && now >= c.rtxDeadline {
			if c.rtxRetries >= tcpMaxRetries {
				c.resetErr = true
				c.closeOrReleaseLocked()
				s.lock.Unlock()
				continue
			}
			c.rtxRetries++
			c.rtoMs *= 2
			if c.rtoMs > tcpMaxRTOMs {
				c.rtoMs = tcpMaxRTOMs
			}
			c.rtxDeadline = now + c.rtoMs

			dstMAC = c.remoteMAC
			dstIP = c.remoteIP
			srcPort = c.localPort
			dstPort = c.remotePort
			wnd = c.rcvWndLocked()

			switch c.state {
			case TCPSynSent:
				seq = c.sndUna
				ack = 0
				flags = tcpFlagSYN
				mssOpt = tcpMSS
				doSend = true
			case TCPSynRcvd:
				seq = c.sndUna
				ack = c.rcvNxt
				flags = tcpFlagSYN | tcpFlagACK
				mssOpt = tcpMSS
				doSend = true
			case TCPEstablished, TCPFinWait1, TCPCloseWait, TCPLastAck:
				if c.txSent > 0 {
					mss := c.peerMSS
					if mss < tcpMinMSS || mss > tcpMSS {
						mss = tcpMSS
					}
					chunk := c.txSent
					if chunk > mss {
						chunk = mss
					}
					segLen = c.txPeekLocked(0, segBuf[:chunk])
					seq = c.sndUna
					ack = c.rcvNxt
					flags = tcpFlagPSH | tcpFlagACK
					doSend = true
				} else if c.finSent {
					seq = c.sndUna
					ack = c.rcvNxt
					flags = tcpFlagFIN | tcpFlagACK
					doSend = true
				}
			}
		}
		s.lock.Unlock()

		if doSend {
			s.sendTCPSegment(dstMAC, dstIP, srcPort, dstPort, seq, ack, flags, wnd, segBuf[:segLen], mssOpt)
		}
	}
}

func (s *Stack) sendRST(srcMAC [6]byte, srcIP [4]byte, localPort, remotePort uint16, segSeq, segAck uint32, flags byte, payloadLen int) {
	if flags&tcpFlagRST != 0 {
		return
	}
	if flags&tcpFlagACK != 0 {
		s.sendTCPSegment(srcMAC, srcIP, localPort, remotePort, segAck, 0, tcpFlagRST, 0, nil, 0)
		return
	}
	ack := segSeq + uint32(payloadLen)
	if flags&tcpFlagSYN != 0 {
		ack++
	}
	if flags&tcpFlagFIN != 0 {
		ack++
	}
	s.sendTCPSegment(srcMAC, srcIP, localPort, remotePort, 0, ack, tcpFlagRST|tcpFlagACK, 0, nil, 0)
}

func (s *Stack) handleTCP(srcMAC [6]byte, srcIP [4]byte, tcp []byte) {
	if len(tcp) < 20 {
		return
	}
	srcPort := getBE16(tcp[0:2])
	dstPort := getBE16(tcp[2:4])
	segSeq := getBE32(tcp[4:8])
	segAck := getBE32(tcp[8:12])
	dataOff := int(tcp[12]>>4) * 4
	flags := tcp[13]
	segWnd := getBE16(tcp[14:16])
	if dataOff < 20 || dataOff > len(tcp) {
		return
	}
	payload := tcp[dataOff:]
	now := timer.UptimeMs()

	s.lock.Lock()
	c := s.findConnLocked(srcIP, srcPort, dstPort)

	// No existing connection: accept SYN only on listening port (httpPort=80); otherwise RST.
	if c == nil {
		if flags&tcpFlagSYN != 0 && flags&tcpFlagACK == 0 && dstPort == httpPort {
			c = s.allocConnLocked()
			if c == nil {
				s.lock.Unlock()
				s.sendRST(srcMAC, srcIP, dstPort, srcPort, segSeq, segAck, flags, len(payload))
				return
			}
			isn := uint32(0x10000000 + timer.UptimeUs()*131 + uint64(srcPort)*7919)
			c.isHTTPServer = true
			c.state = TCPSynRcvd
			c.remoteIP = srcIP
			c.remoteMAC = srcMAC
			c.remotePort = srcPort
			c.localPort = dstPort
			c.sndUna = isn
			c.sndNxt = isn + 1
			c.sndWnd = uint32(segWnd)
			if c.sndWnd == 0 {
				c.sndWnd = 8192
			}
			c.peerMSS = parseTCPMSS(tcp, dataOff)
			c.rcvNxt = segSeq + 1
			c.rtoMs = tcpInitRTOMs
			c.rtxDeadline = now + tcpInitRTOMs
			wnd := c.rcvWndLocked()
			s.lock.Unlock()

			s.sendTCPSegment(srcMAC, srcIP, dstPort, srcPort, isn, segSeq+1, tcpFlagSYN|tcpFlagACK, wnd, nil, tcpMSS)
			return
		}
		s.lock.Unlock()
		s.sendRST(srcMAC, srcIP, dstPort, srcPort, segSeq, segAck, flags, len(payload))
		return
	}

	c.remoteMAC = srcMAC

	// RST immediately aborts the connection.
	if flags&tcpFlagRST != 0 {
		c.resetErr = true
		c.closeOrReleaseLocked()
		s.lock.Unlock()
		return
	}

	// Duplicate SYN for a TIME_WAIT / FIN_WAIT_2 port-80 connection: recycle slot and re-accept.
	if (c.state == TCPTimeWait || c.state == TCPFinWait2) && flags&tcpFlagSYN != 0 && flags&tcpFlagACK == 0 && dstPort == httpPort && !c.userOwned {
		c.resetSlotLocked()
		c.inUse = true
		isn := uint32(0x10000000 + timer.UptimeUs()*131 + uint64(srcPort)*7919)
		c.isHTTPServer = true
		c.state = TCPSynRcvd
		c.remoteIP = srcIP
		c.remoteMAC = srcMAC
		c.remotePort = srcPort
		c.localPort = dstPort
		c.sndUna = isn
		c.sndNxt = isn + 1
		c.sndWnd = uint32(segWnd)
		if c.sndWnd == 0 {
			c.sndWnd = 8192
		}
		c.peerMSS = parseTCPMSS(tcp, dataOff)
		c.rcvNxt = segSeq + 1
		c.rtoMs = tcpInitRTOMs
		c.rtxDeadline = now + tcpInitRTOMs
		wnd := c.rcvWndLocked()
		s.lock.Unlock()

		s.sendTCPSegment(srcMAC, srcIP, dstPort, srcPort, isn, segSeq+1, tcpFlagSYN|tcpFlagACK, wnd, nil, tcpMSS)
		return
	}

	// State: SYN_SENT (outbound DialTCP awaiting SYN+ACK).
	if c.state == TCPSynSent {
		if flags&(tcpFlagSYN|tcpFlagACK) == (tcpFlagSYN|tcpFlagACK) && segAck == c.sndNxt {
			c.sndUna = segAck
			c.rcvNxt = segSeq + 1
			c.sndWnd = uint32(segWnd)
			if c.sndWnd == 0 {
				c.sndWnd = 8192
			}
			c.peerMSS = parseTCPMSS(tcp, dataOff)
			c.state = TCPEstablished
			c.rtxDeadline = 0
			c.rtxRetries = 0
			seq := c.sndNxt
			ack := c.rcvNxt
			wnd := c.rcvWndLocked()
			s.lock.Unlock()

			s.sendTCPSegment(srcMAC, srcIP, dstPort, srcPort, seq, ack, tcpFlagACK, wnd, nil, 0)
			return
		}
		s.lock.Unlock()
		return
	}

	// State: SYN_RCVD (server awaiting final ACK of 3-way handshake).
	if c.state == TCPSynRcvd {
		if flags&tcpFlagSYN != 0 && flags&tcpFlagACK == 0 {
			// Retransmitted SYN from peer: resend SYN+ACK.
			seq := c.sndUna
			ack := c.rcvNxt
			wnd := c.rcvWndLocked()
			s.lock.Unlock()
			s.sendTCPSegment(srcMAC, srcIP, dstPort, srcPort, seq, ack, tcpFlagSYN|tcpFlagACK, wnd, nil, tcpMSS)
			return
		}
		if flags&tcpFlagACK != 0 && segAck == c.sndNxt {
			c.sndUna = segAck
			c.sndWnd = uint32(segWnd)
			c.state = TCPEstablished
			c.rtxDeadline = 0
			c.rtxRetries = 0
			// Fall through to process any piggybacked HTTP request payload!
		} else {
			s.lock.Unlock()
			return
		}
	}

	// Update peer window and process ACKs in ESTABLISHED / FIN_WAIT_1 / FIN_WAIT_2 / CLOSE_WAIT / LAST_ACK.
	needFlush := false
	if flags&tcpFlagACK != 0 {
		if seqGE(segAck, c.sndUna) && seqLE(segAck, c.sndNxt) {
			oldWnd := c.sndWnd
			c.sndWnd = uint32(segWnd)
			if c.sndWnd > oldWnd && (c.txLen > c.txSent || c.finQueued || (c.isHTTPServer && c.httpOff < len(c.httpResp))) {
				needFlush = true
			}
		}
		if seqGT(segAck, c.sndUna) && seqLE(segAck, c.sndNxt) {
			acked := int(segAck - c.sndUna)
			dataAcked := acked
			if dataAcked > c.txLen {
				dataAcked = c.txLen
			}
			if dataAcked > 0 {
				c.txHead = (c.txHead + dataAcked) % tcpTxBufSize
				c.txLen -= dataAcked
				c.txSent -= dataAcked
				if c.txSent < 0 {
					c.txSent = 0
				}
				acked -= dataAcked
			}
			if acked > 0 && c.finSent {
				c.finSent = false
				c.finQueued = false
				if c.state == TCPFinWait1 {
					c.state = TCPFinWait2
					c.timeWaitDeadline = now + tcpFinWait2Ms
				} else if c.state == TCPLastAck {
					c.closeOrReleaseLocked()
					s.lock.Unlock()
					return
				}
			}
			c.sndUna = segAck
			c.rtxRetries = 0
			c.rtoMs = tcpInitRTOMs
			if c.sndUna == c.sndNxt {
				c.rtxDeadline = 0
			} else {
				c.rtxDeadline = now + c.rtoMs
			}
			needFlush = true
		}
	}

	// Process incoming payload & FIN.
	needAck := false
	inPayload := payload
	inSeq := segSeq
	finSeq := segSeq + uint32(len(payload))

	if c.state == TCPEstablished || c.state == TCPFinWait1 || c.state == TCPFinWait2 {
		if len(inPayload) > 0 {
			if seqLT(inSeq, c.rcvNxt) {
				overlap := int(c.rcvNxt - inSeq)
				if overlap >= len(inPayload) {
					inPayload = nil
					needAck = true // duplicate packet: re-ACK
				} else {
					inPayload = inPayload[overlap:]
					inSeq = c.rcvNxt
				}
			}
			if len(inPayload) > 0 {
				if inSeq == c.rcvNxt {
					accepted := c.rxWriteLocked(inPayload)
					c.rcvNxt += uint32(accepted)
					needAck = true
					if accepted < len(inPayload) {
						// Buffer full; ignore FIN on this segment until rest arrives.
						flags &^= tcpFlagFIN
					}
				} else {
					// Out-of-order segment: send duplicate ACK for rcvNxt.
					needAck = true
					flags &^= tcpFlagFIN
				}
			}
		}

		if flags&tcpFlagFIN != 0 && finSeq == c.rcvNxt {
			c.rcvNxt++
			c.peerFIN = true
			needAck = true
			switch c.state {
			case TCPEstablished:
				c.state = TCPCloseWait
			case TCPFinWait1, TCPFinWait2:
				c.state = TCPTimeWait
				c.timeWaitDeadline = now + tcpTimeWaitMs
			}
		}
	} else if (c.state == TCPTimeWait || c.state == TCPCloseWait || c.state == TCPLastAck) && (flags&tcpFlagFIN != 0) {
		needAck = true
		if c.state == TCPTimeWait {
			c.timeWaitDeadline = now + tcpTimeWaitMs
		}
	}

	// Check if an HTTP server connection has a complete request ready to answer.
	var httpReq []byte
	if c.isHTTPServer && !c.httpHandled && c.rxLen > 0 && (c.state == TCPEstablished || c.state == TCPCloseWait) {
		if c.hasCompleteHTTPRequestLocked() {
			c.httpHandled = true
			n := c.rxLen
			if n > len(s.httpReqBuf) {
				n = len(s.httpReqBuf)
			}
			c.rxReadLocked(s.httpReqBuf[:n])
			httpReq = s.httpReqBuf[:n]
			s.httpCount++
		}
	}

	ackSeq := c.sndNxt
	ackNum := c.rcvNxt
	wnd := c.rcvWndLocked()
	s.lock.Unlock()

	if httpReq != nil {
		resp := s.buildHTTPResponse(httpReq)
		s.lock.Lock()
		if c.inUse && (c.state == TCPEstablished || c.state == TCPCloseWait) {
			c.httpResp = resp
			c.httpOff = 0
			needFlush = true
		}
		s.lock.Unlock()
	}

	sentData := false
	if needFlush {
		sentData = s.flushTCP(c)
	}
	if needAck && !sentData {
		s.sendTCPSegment(srcMAC, srcIP, dstPort, srcPort, ackSeq, ackNum, tcpFlagACK, wnd, nil, 0)
	}
}

func (c *TCPConn) hasCompleteHTTPRequestLocked() bool {
	if c.peerFIN || c.rxLen >= 2048 {
		return true
	}
	// Look for "\r\n\r\n" or "\n\n" in rxBuf.
	for i := 0; i < c.rxLen; i++ {
		b0 := c.rxBuf[(c.rxHead+i)%tcpRxBufSize]
		if b0 == '\n' && i+1 < c.rxLen {
			b1 := c.rxBuf[(c.rxHead+i+1)%tcpRxBufSize]
			if b1 == '\n' {
				return true
			}
		}
		if b0 == '\r' && i+3 < c.rxLen {
			b1 := c.rxBuf[(c.rxHead+i+1)%tcpRxBufSize]
			b2 := c.rxBuf[(c.rxHead+i+2)%tcpRxBufSize]
			b3 := c.rxBuf[(c.rxHead+i+3)%tcpRxBufSize]
			if b1 == '\n' && b2 == '\r' && b3 == '\n' {
				return true
			}
		}
	}
	return false
}
