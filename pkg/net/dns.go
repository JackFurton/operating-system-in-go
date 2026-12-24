package net

const (
	dnsPort    uint16 = 53
	dnsTypeA   uint16 = 1
	dnsClassIN uint16 = 1
)

// ResolveDNS resolves hostname to an IPv4 A record via the default network stack
// (QEMU SLIRP DNS 10.0.2.3:53), passing IPv4 literals straight through.
func ResolveDNS(hostname string) ([4]byte, error) {
	if activeStack == nil {
		return [4]byte{}, ErrNoNetwork
	}
	return activeStack.ResolveDNS(hostname)
}

// ResolveDNS performs an RFC-1035 DNS A-record lookup against DNSServerIP (10.0.2.3:53).
// IPv4 address literals are returned immediately without network I/O.
func (s *Stack) ResolveDNS(hostname string) ([4]byte, error) {
	// Trim surrounding whitespace and optional trailing root dot.
	start, end := 0, len(hostname)
	for start < end && (hostname[start] == ' ' || hostname[start] == '\t') {
		start++
	}
	for end > start && (hostname[end-1] == ' ' || hostname[end-1] == '\t' || hostname[end-1] == '.') {
		end--
	}
	hostname = hostname[start:end]
	if len(hostname) == 0 || len(hostname) > 253 {
		return [4]byte{}, ErrDNSFailed
	}

	if ip, ok := ParseIPv4(hostname); ok {
		return ip, nil
	}
	if eqFoldStr(hostname, "localhost") {
		return LoopbackIP, nil
	}

	var query [512]byte
	s.lock.Lock()
	s.dnsTxID++
	txID := s.dnsTxID
	s.lock.Unlock()

	putBE16(query[0:2], txID)
	putBE16(query[2:4], 0x0100) // Standard query, Recursion Desired (RD=1)
	putBE16(query[4:6], 1)      // QDCOUNT = 1
	putBE16(query[6:8], 0)      // ANCOUNT
	putBE16(query[8:10], 0)     // NSCOUNT
	putBE16(query[10:12], 0)    // ARCOUNT

	off := 12
	labelStart := 0
	for i := 0; i <= len(hostname); i++ {
		if i == len(hostname) || hostname[i] == '.' {
			labelLen := i - labelStart
			if labelLen == 0 || labelLen > 63 || off+1+labelLen >= len(query)-5 {
				return [4]byte{}, ErrDNSFailed
			}
			query[off] = byte(labelLen)
			off++
			copy(query[off:off+labelLen], hostname[labelStart:i])
			off += labelLen
			labelStart = i + 1
		}
	}
	query[off] = 0 // Root label terminator
	off++
	putBE16(query[off:off+2], dnsTypeA)
	off += 2
	putBE16(query[off:off+2], dnsClassIN)
	off += 2

	// Retry once on UDP timeout.
	var resp []byte
	var err error
	for attempt := 0; attempt < 2; attempt++ {
		resp, err = s.UDPExchange(DNSServerIP, dnsPort, query[:off], 2500)
		if err == nil {
			break
		}
		if err != ErrTimeout {
			return [4]byte{}, err
		}
	}
	if err != nil {
		return [4]byte{}, err
	}

	return parseDNSResponse(resp, txID)
}

func parseDNSResponse(resp []byte, expectedTxID uint16) ([4]byte, error) {
	if len(resp) < 12 {
		return [4]byte{}, ErrDNSFailed
	}
	if getBE16(resp[0:2]) != expectedTxID {
		return [4]byte{}, ErrDNSFailed
	}
	flags := getBE16(resp[2:4])
	if flags&0x8000 == 0 { // Must be a response (QR=1)
		return [4]byte{}, ErrDNSFailed
	}
	if flags&0x000F != 0 { // Non-zero RCODE (e.g. NXDOMAIN, SERVFAIL)
		return [4]byte{}, ErrDNSFailed
	}

	qdCount := int(getBE16(resp[4:6]))
	anCount := int(getBE16(resp[6:8]))
	off := 12

	// Skip Question entries.
	for i := 0; i < qdCount; i++ {
		var ok bool
		off, ok = skipDNSName(resp, off)
		if !ok || off+4 > len(resp) {
			return [4]byte{}, ErrDNSFailed
		}
		off += 4 // QTYPE + QCLASS
	}

	// Scan Answer RRs for the first IN A record (following past any CNAMEs).
	for i := 0; i < anCount; i++ {
		var ok bool
		off, ok = skipDNSName(resp, off)
		if !ok || off+10 > len(resp) {
			return [4]byte{}, ErrDNSFailed
		}
		rType := getBE16(resp[off : off+2])
		rClass := getBE16(resp[off+2 : off+4])
		rdLen := int(getBE16(resp[off+8 : off+10]))
		off += 10
		if off+rdLen > len(resp) {
			return [4]byte{}, ErrDNSFailed
		}
		if rType == dnsTypeA && rClass == dnsClassIN && rdLen == 4 {
			return [4]byte{resp[off], resp[off+1], resp[off+2], resp[off+3]}, nil
		}
		off += rdLen
	}

	return [4]byte{}, ErrDNSFailed
}

// skipDNSName advances past an RFC-1035 domain name, supporting label chains
// and 0xC0 compression pointers (with bounds validation against malformed packets).
func skipDNSName(msg []byte, off int) (int, bool) {
	jumps := 0
	for off < len(msg) {
		b := msg[off]
		if b == 0 {
			return off + 1, true
		}
		if b&0xC0 == 0xC0 {
			// Compression pointer occupies 2 bytes and terminates the wire name here.
			if off+1 >= len(msg) {
				return 0, false
			}
			ptr := int(b&0x3F)<<8 | int(msg[off+1])
			if ptr >= len(msg) {
				return 0, false
			}
			return off + 2, true
		}
		if b&0xC0 != 0 {
			return 0, false
		}
		off += 1 + int(b)
		jumps++
		if jumps > 128 || off > len(msg) {
			return 0, false
		}
	}
	return 0, false
}
