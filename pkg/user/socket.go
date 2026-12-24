package user

import (
	"errors"
	"io"

	"github.com/JackFurton/operating-system-in-go/pkg/ksync"
	"github.com/JackFurton/operating-system-in-go/pkg/net"
	"github.com/JackFurton/operating-system-in-go/pkg/vfs"
)

const (
	// POSIX address family, socket type, and IP protocol constants.
	AFInet     = 2
	SockStream = 1
	SockDgram  = 2
	IPProtoIP  = 0
	IPProtoTCP = 6
	IPProtoUDP = 17

	userSockaddrSize = 8
	maxUserAddrLen   = 128
	maxSockets       = 16
	udpSockRxBufSize = 1536
	udpMaxPayload    = 1472
	tcpDialTimeoutMs = 5000
	udpTimeoutMs     = 2000
)

var (
	errSockNotConn = errors.New("socket is not connected")
	errSockAgain   = errors.New("no buffered datagram available")
)

// socketFile implements vfs.File for EL0 TCP (SOCK_STREAM) and UDP (SOCK_DGRAM)
// sockets so standard SYS_READ, SYS_WRITE, SYS_CLOSE, dup2, and automatic FD
// cleanup on process exit/fault/kill work identically to regular files.
type socketFile struct {
	inUse    bool
	closed   bool
	sockType int
	tcp      *net.TCPConn
	hasPeer  bool
	peerIP   [4]byte
	peerPort uint16

	// Buffered reply datagram from the most recent UDPExchange on a SOCK_DGRAM socket.
	udpHasData  bool
	udpTimedOut bool
	udpSrcIP    [4]byte
	udpSrcPort  uint16
	udpRxLen    int
	udpRxBuf    [udpSockRxBufSize]byte
}

var (
	sockets    [maxSockets]socketFile
	socketLock ksync.SpinLock
)

func allocSocket(sockType int) *socketFile {
	socketLock.Lock()
	for i := 0; i < maxSockets; i++ {
		if !sockets[i].inUse {
			sockets[i] = socketFile{
				inUse:    true,
				sockType: sockType,
			}
			sf := &sockets[i]
			socketLock.Unlock()
			return sf
		}
	}
	socketLock.Unlock()
	return nil
}

func netErrToErrno(err error, isConnect bool) uint64 {
	switch err {
	case nil:
		return 0
	case net.ErrNoNetwork, net.ErrNoRoute, net.ErrDNSFailed:
		return errENETUNREACH
	case net.ErrTimeout:
		return errETIMEDOUT
	case net.ErrReset:
		if isConnect {
			return errECONNREFUSED
		}
		return errECONNRESET
	case net.ErrClosed:
		return errEPIPE
	case net.ErrConnFull:
		return errEAGAIN
	case vfs.ErrClosed:
		return errEBADF
	case errSockNotConn:
		return errENOTCONN
	case errSockAgain:
		return errEAGAIN
	default:
		return errEIO
	}
}

func (s *socketFile) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}

	socketLock.Lock()
	if s.closed {
		socketLock.Unlock()
		return 0, vfs.ErrClosed
	}
	stype := s.sockType
	tcp := s.tcp
	if stype == SockDgram {
		if !s.udpHasData {
			timedOut := s.udpTimedOut
			s.udpTimedOut = false
			socketLock.Unlock()
			if timedOut {
				return 0, net.ErrTimeout
			}
			return 0, errSockAgain
		}
		n := copy(p, s.udpRxBuf[:s.udpRxLen])
		s.udpHasData = false
		s.udpRxLen = 0
		socketLock.Unlock()
		return n, nil
	}
	socketLock.Unlock()

	if tcp == nil {
		return 0, errSockNotConn
	}
	return tcp.Read(p)
}

func (s *socketFile) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}

	socketLock.Lock()
	if s.closed {
		socketLock.Unlock()
		return 0, vfs.ErrClosed
	}
	stype := s.sockType
	tcp := s.tcp
	hasPeer := s.hasPeer
	peerIP := s.peerIP
	peerPort := s.peerPort
	socketLock.Unlock()

	if stype == SockDgram {
		if !hasPeer {
			return 0, errSockNotConn
		}
		return s.sendUDP(peerIP, peerPort, p)
	}
	if tcp == nil {
		return 0, errSockNotConn
	}
	return tcp.Write(p)
}

func (s *socketFile) sendUDP(dstIP [4]byte, dstPort uint16, payload []byte) (int, error) {
	if len(payload) > udpMaxPayload {
		return 0, vfs.ErrInvalid
	}
	// Blocking network exchange MUST run with no SpinLock held.
	reply, err := net.UDPExchange(dstIP, dstPort, payload, udpTimeoutMs)
	if err != nil {
		if err == net.ErrTimeout {
			// Datagram was transmitted; no reply arrived within timeout.
			socketLock.Lock()
			if !s.closed {
				s.udpHasData = false
				s.udpRxLen = 0
				s.udpTimedOut = true
			}
			socketLock.Unlock()
			return len(payload), nil
		}
		return 0, err
	}

	socketLock.Lock()
	if !s.closed {
		n := copy(s.udpRxBuf[:], reply)
		s.udpRxLen = n
		s.udpSrcIP = dstIP
		s.udpSrcPort = dstPort
		s.udpHasData = true
		s.udpTimedOut = false
	}
	socketLock.Unlock()
	return len(payload), nil
}

func (s *socketFile) Seek(offset int64, whence int) (int64, error) {
	return 0, vfs.ErrUnsupported
}

func (s *socketFile) Stat() (vfs.FileInfo, error) {
	socketLock.Lock()
	closed := s.closed
	socketLock.Unlock()
	if closed {
		return vfs.FileInfo{}, vfs.ErrClosed
	}
	return vfs.FileInfo{Name: "socket", Type: vfs.TypeChar}, nil
}

func (s *socketFile) Close() error {
	socketLock.Lock()
	if s.closed {
		socketLock.Unlock()
		return nil
	}
	s.closed = true
	tcp := s.tcp
	s.tcp = nil
	s.hasPeer = false
	s.udpHasData = false
	s.udpTimedOut = false
	s.udpRxLen = 0
	s.inUse = false
	socketLock.Unlock()

	if tcp != nil {
		_ = tcp.Close()
	}
	return nil
}

func (s *socketFile) connect(ip [4]byte, port uint16) uint64 {
	socketLock.Lock()
	if s.closed {
		socketLock.Unlock()
		return errEBADF
	}
	if s.sockType == SockDgram {
		s.hasPeer = true
		s.peerIP = ip
		s.peerPort = port
		socketLock.Unlock()
		return 0
	}
	if s.tcp != nil {
		socketLock.Unlock()
		return errEISCONN
	}
	socketLock.Unlock()

	// Blocking TCP handshake MUST run with no SpinLock held.
	conn, err := net.DialTCP(ip, port, tcpDialTimeoutMs)
	if err != nil {
		return netErrToErrno(err, true)
	}

	socketLock.Lock()
	if s.closed {
		socketLock.Unlock()
		_ = conn.Close()
		return errEBADF
	}
	if s.tcp != nil {
		socketLock.Unlock()
		_ = conn.Close()
		return errEISCONN
	}
	s.tcp = conn
	s.hasPeer = true
	s.peerIP = ip
	s.peerPort = port
	socketLock.Unlock()
	return 0
}

// readUserSockaddr parses user_sockaddr_in {family uint16 (LE), port uint16 (BE/network order), ip [4]byte}.
func readUserSockaddr(rootL1, addrVA, addrLen uintptr) (ip [4]byte, port uint16, errno uint64) {
	if addrLen < userSockaddrSize || addrLen > maxUserAddrLen {
		return ip, 0, errEINVAL
	}
	if !validateUserReadable(rootL1, addrVA, addrLen) {
		return ip, 0, errEFAULT
	}
	var raw [userSockaddrSize]byte
	if !copyFromUser(rootL1, addrVA, raw[:]) {
		return ip, 0, errEFAULT
	}
	family := getU16(raw[0:2])
	if family != AFInet {
		return ip, 0, errEAFNOSUPPORT
	}
	port = uint16(raw[2])<<8 | uint16(raw[3])
	if port == 0 {
		return ip, 0, errEINVAL
	}
	ip = [4]byte{raw[4], raw[5], raw[6], raw[7]}
	return ip, port, 0
}

func encodeUserSockaddr(dst *[userSockaddrSize]byte, ip [4]byte, port uint16) {
	dst[0] = byte(AFInet)
	dst[1] = byte(AFInet >> 8)
	dst[2] = byte(port >> 8)
	dst[3] = byte(port)
	dst[4] = ip[0]
	dst[5] = ip[1]
	dst[6] = ip[2]
	dst[7] = ip[3]
}

func sysSocket(p *userProc, domain, sockType, protocol uint64) uint64 {
	if domain != AFInet {
		return errEAFNOSUPPORT
	}
	switch sockType {
	case SockStream:
		if protocol != IPProtoIP && protocol != IPProtoTCP {
			return errEPROTONOSUPPORT
		}
	case SockDgram:
		if protocol != IPProtoIP && protocol != IPProtoUDP {
			return errEPROTONOSUPPORT
		}
	default:
		return errEPROTONOSUPPORT
	}

	slot := -1
	for i := 0; i < MaxFDs; i++ {
		if p.fds[i] == nil {
			slot = i
			break
		}
	}
	if slot < 0 {
		return errEMFILE
	}

	sf := allocSocket(int(sockType))
	if sf == nil {
		return errEMFILE
	}
	of := allocOpenFile(sf)
	if of == nil {
		_ = sf.Close()
		return errEMFILE
	}
	p.fds[slot] = of
	return uint64(slot)
}

func sysConnect(p *userProc, fd uint64, addrVA, addrLen uintptr) uint64 {
	of := getFD(p, fd)
	if of == nil || of.file == nil {
		return errEBADF
	}
	sf, ok := of.file.(*socketFile)
	if !ok {
		return errENOTSOCK
	}
	ip, port, errno := readUserSockaddr(p.rootL1, addrVA, addrLen)
	if errno != 0 {
		return errno
	}
	return sf.connect(ip, port)
}

func sysSendto(p *userProc, fd uint64, bufVA, length uintptr, flags uint64, addrVA, addrLen uintptr) uint64 {
	_ = flags
	of := getFD(p, fd)
	if of == nil || of.file == nil {
		return errEBADF
	}
	sf, ok := of.file.(*socketFile)
	if !ok {
		return errENOTSOCK
	}

	if length > maxSysIOLen {
		length = maxSysIOLen
	}
	if length > 0 && !validateUserReadable(p.rootL1, bufVA, length) {
		return errEFAULT
	}

	var dstIP [4]byte
	var dstPort uint16
	hasExplicitAddr := false
	if addrVA != 0 {
		var errno uint64
		dstIP, dstPort, errno = readUserSockaddr(p.rootL1, addrVA, addrLen)
		if errno != 0 {
			return errno
		}
		hasExplicitAddr = true
	}

	socketLock.Lock()
	if sf.closed {
		socketLock.Unlock()
		return errEBADF
	}
	stype := sf.sockType
	tcp := sf.tcp
	if !hasExplicitAddr && sf.hasPeer {
		dstIP = sf.peerIP
		dstPort = sf.peerPort
		hasExplicitAddr = true
	}
	socketLock.Unlock()

	if stype == SockDgram {
		if !hasExplicitAddr {
			return errEDESTADDRREQ
		}
		if length > udpMaxPayload {
			return errEMSGSIZE
		}
		var payload [udpMaxPayload]byte
		if length > 0 && !copyFromUser(p.rootL1, bufVA, payload[:length]) {
			return errEFAULT
		}
		n, err := sf.sendUDP(dstIP, dstPort, payload[:length])
		if err != nil {
			return netErrToErrno(err, false)
		}
		return uint64(n)
	}

	// TCP fallback on SOCK_STREAM.
	if tcp == nil {
		return errENOTCONN
	}
	if length == 0 {
		return 0
	}
	var kbuf [512]byte
	written := uintptr(0)
	for written < length {
		chunk := length - written
		if chunk > uintptr(len(kbuf)) {
			chunk = uintptr(len(kbuf))
		}
		if !copyFromUser(p.rootL1, bufVA+written, kbuf[:chunk]) {
			if written > 0 {
				return uint64(written)
			}
			return errEFAULT
		}
		n, err := tcp.Write(kbuf[:chunk])
		written += uintptr(n)
		if err != nil {
			if written > 0 {
				return uint64(written)
			}
			return netErrToErrno(err, false)
		}
		if n == 0 {
			break
		}
	}
	return uint64(written)
}

func sysRecvfrom(p *userProc, fd uint64, bufVA, length uintptr, flags uint64, srcAddrVA, addrLenVA uintptr) uint64 {
	_ = flags
	of := getFD(p, fd)
	if of == nil || of.file == nil {
		return errEBADF
	}
	sf, ok := of.file.(*socketFile)
	if !ok {
		return errENOTSOCK
	}

	if length > maxSysIOLen {
		length = maxSysIOLen
	}
	if length > 0 && !validateUserWritable(p.rootL1, bufVA, length) {
		return errEFAULT
	}

	var callerAddrLen uint32
	if srcAddrVA != 0 {
		if addrLenVA == 0 || !validateUserWritable(p.rootL1, addrLenVA, 4) {
			return errEFAULT
		}
		v, rok := readUserI32(p.rootL1, addrLenVA)
		if !rok {
			return errEFAULT
		}
		if v < 0 {
			return errEINVAL
		}
		callerAddrLen = uint32(v)
		writeLen := uintptr(callerAddrLen)
		if writeLen > userSockaddrSize {
			writeLen = userSockaddrSize
		}
		if writeLen > 0 && !validateUserWritable(p.rootL1, srcAddrVA, writeLen) {
			return errEFAULT
		}
	}

	socketLock.Lock()
	if sf.closed {
		socketLock.Unlock()
		return errEBADF
	}
	stype := sf.sockType
	tcp := sf.tcp
	peerIP := sf.peerIP
	peerPort := sf.peerPort
	if stype == SockDgram {
		if !sf.udpHasData {
			timedOut := sf.udpTimedOut
			sf.udpTimedOut = false
			socketLock.Unlock()
			if timedOut {
				return errETIMEDOUT
			}
			return errEAGAIN
		}
		var dgram [udpSockRxBufSize]byte
		avail := sf.udpRxLen
		if uintptr(avail) > length {
			avail = int(length)
		}
		copy(dgram[:avail], sf.udpRxBuf[:avail])
		srcIP := sf.udpSrcIP
		srcPort := sf.udpSrcPort
		sf.udpHasData = false
		sf.udpRxLen = 0
		socketLock.Unlock()

		if avail > 0 && !copyToUser(p.rootL1, bufVA, dgram[:avail]) {
			return errEFAULT
		}
		if srcAddrVA != 0 {
			var encoded [userSockaddrSize]byte
			encodeUserSockaddr(&encoded, srcIP, srcPort)
			wlen := uintptr(callerAddrLen)
			if wlen > userSockaddrSize {
				wlen = userSockaddrSize
			}
			if wlen > 0 && !copyToUser(p.rootL1, srcAddrVA, encoded[:wlen]) {
				return errEFAULT
			}
			if !writeUserI32(p.rootL1, addrLenVA, userSockaddrSize) {
				return errEFAULT
			}
		}
		return uint64(avail)
	}
	socketLock.Unlock()

	// TCP fallback on SOCK_STREAM.
	if tcp == nil {
		return errENOTCONN
	}
	if length == 0 {
		return 0
	}
	var kbuf [1024]byte
	chunk := length
	if chunk > uintptr(len(kbuf)) {
		chunk = uintptr(len(kbuf))
	}
	n, err := tcp.Read(kbuf[:chunk])
	if n > 0 {
		if !copyToUser(p.rootL1, bufVA, kbuf[:n]) {
			return errEFAULT
		}
		if srcAddrVA != 0 {
			var encoded [userSockaddrSize]byte
			encodeUserSockaddr(&encoded, peerIP, peerPort)
			wlen := uintptr(callerAddrLen)
			if wlen > userSockaddrSize {
				wlen = userSockaddrSize
			}
			if wlen > 0 && !copyToUser(p.rootL1, srcAddrVA, encoded[:wlen]) {
				return errEFAULT
			}
			if !writeUserI32(p.rootL1, addrLenVA, userSockaddrSize) {
				return errEFAULT
			}
		}
		return uint64(n)
	}
	if err == io.EOF {
		return 0
	}
	if err != nil {
		return netErrToErrno(err, false)
	}
	return 0
}
