package net

import (
	"github.com/JackFurton/operating-system-in-go/pkg/sched"
	"github.com/JackFurton/operating-system-in-go/pkg/timer"
)

const (
	maxUDPSocks  = 8
	udpRxBufSize = 1472
)

type udpSocket struct {
	active    bool
	localPort uint16
	hasPacket bool
	srcIP     [4]byte
	srcPort   uint16
	rxLen     int
	rxBuf     [udpRxBufSize]byte
}

func (s *Stack) sendUDP(dstMAC [6]byte, dstIP [4]byte, srcPort, dstPort uint16, payload []byte) bool {
	udpLen := 8 + len(payload)
	if 34+udpLen > maxEthFrame {
		return false
	}

	s.acquireTX()
	udp := s.txFrame[34 : 34+udpLen]
	putBE16(udp[0:2], srcPort)
	putBE16(udp[2:4], dstPort)
	putBE16(udp[4:6], uint16(udpLen))
	udp[6] = 0
	udp[7] = 0
	copy(udp[8:], payload)

	csum := pseudoChecksum(srcIPFor(dstIP), dstIP, ipProtoUDP, udp)
	if csum == 0 {
		csum = 0xFFFF // RFC 768: 0 means no checksum; transmit all-ones instead
	}
	putBE16(udp[6:8], csum)

	ok := s.transmitIPv4LockedTX(dstMAC, dstIP, ipProtoUDP, udpLen)
	s.releaseTX()
	return ok
}

func (s *Stack) handleUDP(srcMAC [6]byte, srcIP, dstIP [4]byte, udp []byte) {
	_ = srcMAC
	if len(udp) < 8 {
		return
	}
	srcPort := getBE16(udp[0:2])
	dstPort := getBE16(udp[2:4])
	udpLen := int(getBE16(udp[4:6]))
	if udpLen < 8 || udpLen > len(udp) {
		return
	}
	rxCsum := getBE16(udp[6:8])
	if rxCsum != 0 {
		if pseudoChecksum(srcIP, dstIP, ipProtoUDP, udp[:udpLen]) != 0 {
			return
		}
	}

	payload := udp[8:udpLen]
	if len(payload) > udpRxBufSize {
		payload = payload[:udpRxBufSize]
	}

	s.lock.Lock()
	for i := range s.udpSocks {
		sock := &s.udpSocks[i]
		if sock.active && sock.localPort == dstPort && !sock.hasPacket {
			sock.srcIP = srcIP
			sock.srcPort = srcPort
			sock.rxLen = len(payload)
			copy(sock.rxBuf[:len(payload)], payload)
			sock.hasPacket = true
			break
		}
	}
	s.lock.Unlock()
}

// UDPExchange sends a single UDP datagram using the default network stack
// and waits up to timeoutMs for a reply on the bound ephemeral port.
func UDPExchange(dstIP [4]byte, dstPort uint16, payload []byte, timeoutMs uint64) ([]byte, error) {
	if activeStack == nil {
		return nil, ErrNoNetwork
	}
	return activeStack.UDPExchange(dstIP, dstPort, payload, timeoutMs)
}

// UDPExchange sends a UDP datagram to dstIP:dstPort from an ephemeral local port
// and returns the first reply payload received within timeoutMs milliseconds.
func (s *Stack) UDPExchange(dstIP [4]byte, dstPort uint16, payload []byte, timeoutMs uint64) ([]byte, error) {
	if timeoutMs == 0 {
		timeoutMs = 2000
	}
	dstMAC, ok := s.resolveNextHop(dstIP, timeoutMs)
	if !ok {
		return nil, ErrNoRoute
	}

	s.lock.Lock()
	sockIdx := -1
	for i := range s.udpSocks {
		if !s.udpSocks[i].active {
			sockIdx = i
			break
		}
	}
	if sockIdx < 0 {
		s.lock.Unlock()
		return nil, ErrConnFull
	}
	localPort := s.allocPortLocked()
	s.udpSocks[sockIdx] = udpSocket{
		active:    true,
		localPort: localPort,
	}
	s.lock.Unlock()

	if !s.sendUDP(dstMAC, dstIP, localPort, dstPort, payload) {
		s.lock.Lock()
		s.udpSocks[sockIdx].active = false
		s.lock.Unlock()
		return nil, ErrClosed
	}

	deadline := timer.UptimeMs() + timeoutMs
	for {
		s.lock.Lock()
		sock := &s.udpSocks[sockIdx]
		if sock.hasPacket {
			out := make([]byte, sock.rxLen)
			copy(out, sock.rxBuf[:sock.rxLen])
			sock.active = false
			sock.hasPacket = false
			s.lock.Unlock()
			return out, nil
		}
		if timer.UptimeMs() >= deadline {
			sock.active = false
			s.lock.Unlock()
			return nil, ErrTimeout
		}
		s.lock.Unlock()
		sched.SleepMs(5)
	}
}
