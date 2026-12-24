package net

import (
	"io"

	"github.com/JackFurton/operating-system-in-go/pkg/mm"
	"github.com/JackFurton/operating-system-in-go/pkg/sched"
	"github.com/JackFurton/operating-system-in-go/pkg/smp"
	"github.com/JackFurton/operating-system-in-go/pkg/timer"
	"github.com/JackFurton/operating-system-in-go/pkg/vfs"
)

const httpMaxRespBytes = 256 * 1024

// HTTPGet fetches rawURL ("http://host[:port]/path") using the default network stack.
func HTTPGet(rawURL string) (statusCode int, body []byte, err error) {
	if activeStack == nil {
		return 0, nil, ErrNoNetwork
	}
	return activeStack.HTTPGet(rawURL)
}

// HTTPGet resolves host via DNS, opens a TCP connection, sends an HTTP/1.1 GET request
// with Connection: close, and reads the full multi-segment response.
func (s *Stack) HTTPGet(rawURL string) (statusCode int, body []byte, err error) {
	host, port, path, err := parseHTTPURL(rawURL)
	if err != nil {
		return 0, nil, err
	}

	ip, err := s.ResolveDNS(host)
	if err != nil {
		return 0, nil, err
	}

	conn, err := s.DialTCP(ip, port, 5000)
	if err != nil {
		return 0, nil, err
	}
	defer conn.Close()
	conn.SetReadTimeout(8000)

	var reqStack [512]byte
	reqBytes := reqStack[:0]
	reqBytes = append(reqBytes, "GET "...)
	reqBytes = append(reqBytes, path...)
	reqBytes = append(reqBytes, " HTTP/1.1\r\nHost: "...)
	reqBytes = append(reqBytes, host...)
	if port != 80 {
		reqBytes = append(reqBytes, ':')
		reqBytes = appendU64(reqBytes, uint64(port))
	}
	reqBytes = append(reqBytes, "\r\nUser-Agent: GoOS/"...)
	reqBytes = append(reqBytes, s.Version...)
	reqBytes = append(reqBytes, "\r\nAccept: */*\r\nConnection: close\r\n\r\n"...)

	if _, err := conn.Write(reqBytes); err != nil {
		return 0, nil, err
	}

	raw := make([]byte, 0, 4096)
	var buf [1024]byte
	hdrEnd := -1
	contentLength := -1
	isChunked := false

	for len(raw) < httpMaxRespBytes {
		n, rerr := conn.Read(buf[:])
		if n > 0 {
			rem := httpMaxRespBytes - len(raw)
			if n > rem {
				n = rem
			}
			raw = append(raw, buf[:n]...)
			if hdrEnd < 0 {
				if idx := findHeaderEnd(raw); idx >= 0 {
					hdrEnd = idx
					statusCode, contentLength, isChunked = parseHTTPHeaders(raw[:hdrEnd])
				}
			}
			if hdrEnd >= 0 {
				if isChunked {
					if chunkedComplete(raw[hdrEnd+4:]) {
						decoded, complete := decodeChunked(raw[hdrEnd+4:])
						if complete {
							return statusCode, decoded, nil
						}
					}
				} else if contentLength >= 0 {
					bodyLen := len(raw) - (hdrEnd + 4)
					if bodyLen >= contentLength {
						return statusCode, raw[hdrEnd+4 : hdrEnd+4+contentLength], nil
					}
				}
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return 0, nil, rerr
		}
	}

	if hdrEnd < 0 {
		return 0, nil, ErrClosed
	}
	respBody := raw[hdrEnd+4:]
	if isChunked {
		decoded, complete := decodeChunked(respBody)
		if !complete {
			return statusCode, decoded, ErrClosed
		}
		return statusCode, decoded, nil
	}
	if contentLength >= 0 {
		if len(respBody) < contentLength && len(raw) < httpMaxRespBytes {
			return statusCode, respBody, ErrClosed
		}
		if len(respBody) > contentLength {
			respBody = respBody[:contentLength]
		}
	}
	return statusCode, respBody, nil
}

func parseHTTPURL(raw string) (host string, port uint16, path string, err error) {
	if len(raw) >= 8 && raw[:8] == "https://" {
		return "", 0, "", ErrUnsupportedScheme
	}
	rest := raw
	if len(rest) >= 7 && rest[:7] == "http://" {
		rest = rest[7:]
	} else if containsSeq(rest, "://") {
		return "", 0, "", ErrUnsupportedScheme
	}
	if len(rest) == 0 {
		return "", 0, "", ErrBadURL
	}

	slash := -1
	for i := 0; i < len(rest); i++ {
		if rest[i] == '/' {
			slash = i
			break
		}
	}
	authority := rest
	path = "/"
	if slash >= 0 {
		authority = rest[:slash]
		path = rest[slash:]
	}

	colon := -1
	for i := 0; i < len(authority); i++ {
		if authority[i] == ':' {
			colon = i
			break
		}
	}
	port = 80
	if colon >= 0 {
		host = authority[:colon]
		pStr := authority[colon+1:]
		if len(pStr) == 0 {
			return "", 0, "", ErrBadURL
		}
		pv := 0
		for i := 0; i < len(pStr); i++ {
			if pStr[i] < '0' || pStr[i] > '9' {
				return "", 0, "", ErrBadURL
			}
			pv = pv*10 + int(pStr[i]-'0')
			if pv > 65535 {
				return "", 0, "", ErrBadURL
			}
		}
		if pv == 0 {
			return "", 0, "", ErrBadURL
		}
		port = uint16(pv)
	} else {
		host = authority
	}
	if len(host) == 0 {
		return "", 0, "", ErrBadURL
	}
	return host, port, path, nil
}

func containsSeq(s, sub string) bool {
	if len(sub) > len(s) {
		return false
	}
	for i := 0; i <= len(s)-len(sub); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

func findHeaderEnd(b []byte) int {
	for i := 0; i+3 < len(b); i++ {
		if b[i] == '\r' && b[i+1] == '\n' && b[i+2] == '\r' && b[i+3] == '\n' {
			return i
		}
	}
	return -1
}

func parseHTTPHeaders(hdr []byte) (statusCode int, contentLength int, chunked bool) {
	contentLength = -1
	// Parse status line: "HTTP/1.x 200 OK"
	lineEnd := 0
	for lineEnd < len(hdr) && hdr[lineEnd] != '\r' && hdr[lineEnd] != '\n' {
		lineEnd++
	}
	statusLine := hdr[:lineEnd]
	sp := -1
	for i := 0; i < len(statusLine); i++ {
		if statusLine[i] == ' ' {
			sp = i
			break
		}
	}
	if sp >= 0 {
		for i := sp + 1; i < len(statusLine) && statusLine[i] >= '0' && statusLine[i] <= '9'; i++ {
			statusCode = statusCode*10 + int(statusLine[i]-'0')
		}
	}

	// Scan header lines for Content-Length and Transfer-Encoding.
	i := lineEnd
	for i < len(hdr) {
		for i < len(hdr) && (hdr[i] == '\r' || hdr[i] == '\n') {
			i++
		}
		start := i
		for i < len(hdr) && hdr[i] != '\r' && hdr[i] != '\n' {
			i++
		}
		line := hdr[start:i]
		colon := -1
		for j := 0; j < len(line); j++ {
			if line[j] == ':' {
				colon = j
				break
			}
		}
		if colon < 0 {
			continue
		}
		key := line[:colon]
		val := trimSpaces(line[colon+1:])
		if eqFoldASCII(key, "content-length") {
			const maxHeaderCL = 1 << 30
			cl := 0
			ok := len(val) > 0
			for j := 0; j < len(val); j++ {
				if val[j] < '0' || val[j] > '9' {
					ok = false
					break
				}
				d := int(val[j] - '0')
				if cl > (maxHeaderCL-d)/10 {
					ok = false
					break
				}
				cl = cl*10 + d
			}
			if ok {
				contentLength = cl
			}
		} else if eqFoldASCII(key, "transfer-encoding") {
			if eqFoldASCII(val, "chunked") {
				chunked = true
			}
		}
	}
	// RFC 7230 §3.3.3: Transfer-Encoding overrides Content-Length.
	if chunked {
		contentLength = -1
	}
	return statusCode, contentLength, chunked
}

func trimSpaces(b []byte) []byte {
	s, e := 0, len(b)
	for s < e && (b[s] == ' ' || b[s] == '\t') {
		s++
	}
	for e > s && (b[e-1] == ' ' || b[e-1] == '\t') {
		e--
	}
	return b[s:e]
}

func eqFoldASCII(b []byte, target string) bool {
	if len(b) != len(target) {
		return false
	}
	for i := 0; i < len(b); i++ {
		c := b[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != target[i] {
			return false
		}
	}
	return true
}

func chunkedComplete(data []byte) bool {
	i := 0
	for i < len(data) {
		lineStart := i
		for i < len(data) && data[i] != '\n' {
			i++
		}
		if i >= len(data) {
			return false
		}
		line := data[lineStart:i]
		i++
		size := 0
		gotDigit := false
		for j := 0; j < len(line); j++ {
			c := line[j]
			if c == ';' || c == '\r' || c == ' ' {
				break
			}
			var d int
			switch {
			case c >= '0' && c <= '9':
				d = int(c - '0')
			case c >= 'a' && c <= 'f':
				d = int(c-'a') + 10
			case c >= 'A' && c <= 'F':
				d = int(c-'A') + 10
			default:
				return false
			}
			if size > (httpMaxRespBytes-d)/16 {
				return false
			}
			size = size*16 + d
			gotDigit = true
		}
		if !gotDigit {
			return false
		}
		if size == 0 {
			return true
		}
		if size > len(data)-i {
			return false
		}
		i += size
		if i < len(data) && data[i] == '\r' {
			i++
		}
		if i < len(data) && data[i] == '\n' {
			i++
		}
	}
	return false
}

func decodeChunked(data []byte) ([]byte, bool) {
	var out []byte
	i := 0
	for i < len(data) {
		lineStart := i
		for i < len(data) && data[i] != '\n' {
			i++
		}
		if i >= len(data) {
			return out, false // incomplete chunk-size line
		}
		line := data[lineStart:i]
		i++ // consume '\n'
		size := 0
		gotDigit := false
		for j := 0; j < len(line); j++ {
			c := line[j]
			if c == ';' || c == '\r' || c == ' ' {
				break
			}
			var d int
			switch {
			case c >= '0' && c <= '9':
				d = int(c - '0')
			case c >= 'a' && c <= 'f':
				d = int(c-'a') + 10
			case c >= 'A' && c <= 'F':
				d = int(c-'A') + 10
			default:
				return out, false
			}
			if size > (httpMaxRespBytes-d)/16 {
				return out, false
			}
			size = size*16 + d
			gotDigit = true
		}
		if !gotDigit {
			return out, false
		}
		if size == 0 {
			return out, true
		}
		if size > len(data)-i {
			return out, false
		}
		out = append(out, data[i:i+size]...)
		i += size
		if i < len(data) && data[i] == '\r' {
			i++
		}
		if i < len(data) && data[i] == '\n' {
			i++
		}
	}
	return out, false
}

func eqFoldStr(s, target string) bool {
	if len(s) != len(target) {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != target[i] {
			return false
		}
	}
	return true
}

func appendU64(dst []byte, v uint64) []byte {
	if v == 0 {
		return append(dst, '0')
	}
	var buf [24]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	return append(dst, buf[i:]...)
}

func appendIPv4(dst []byte, ip [4]byte) []byte {
	var buf [16]byte
	n := formatIPv4Into(buf[:], ip)
	return append(dst, buf[:n]...)
}

// --- Built-in Segmented HTTP/1.0 Server (Port 80) ---

func (s *Stack) buildHTTPResponse(req []byte) []byte {
	// Parse "GET <path> HTTP/..."
	path := "/"
	if len(req) > 5 && req[0] == 'G' && req[1] == 'E' && req[2] == 'T' && req[3] == ' ' {
		end := 4
		for end < len(req) && req[end] != ' ' && req[end] != '\r' && req[end] != '\n' {
			end++
		}
		path = string(req[4:end])
	}

	contentType := "text/plain"
	var body []byte

	switch path {
	case "/api/status":
		contentType = "application/json"
		pm := mm.Stats()
		goUsed, goCap, goChunks := mm.GoHeapStats()
		rxPkts, txPkts := s.Dev.Stats()
		body = make([]byte, 0, 512)
		body = append(body, `{"os":"GoOS","version":"`...)
		body = append(body, s.Version...)
		body = append(body, `","arch":"aarch64","mmu":true,"uptime_ms":`...)
		body = appendU64(body, timer.UptimeMs())
		body = append(body, `,"pmm_used_kib":`...)
		body = appendU64(body, pm.UsedPages*4)
		body = append(body, `,"pmm_total_kib":`...)
		body = appendU64(body, pm.TotalPages*4)
		body = append(body, `,"go_heap_used_kib":`...)
		body = appendU64(body, goUsed/1024)
		body = append(body, `,"go_heap_cap_kib":`...)
		body = appendU64(body, goCap/1024)
		body = append(body, `,"go_heap_chunks":`...)
		body = appendU64(body, goChunks)
		body = append(body, `,"tasks":`...)
		body = appendU64(body, uint64(len(sched.Tasks())))
		body = append(body, `,"http_requests":`...)
		body = appendU64(body, s.HTTPRequests())
		body = append(body, `,"tcp_active":`...)
		body = appendU64(body, uint64(s.ActiveTCPConns()))
		body = append(body, `,"rx_pkts":`...)
		body = appendU64(body, rxPkts)
		body = append(body, `,"tx_pkts":`...)
		body = appendU64(body, txPkts)
		body = append(body, `,"lo_pkts":`...)
		body = appendU64(body, s.LoopbackPackets())
		body = append(body, "}\n"...)

	case "/api/diagnostics":
		contentType = "text/plain"
		body = s.buildDiagnosticsReport()

	case "/", "/index.html":
		contentType = "text/html"
		pm := mm.Stats()
		hp := mm.GetHeapStats()
		rxPkts, txPkts := s.Dev.Stats()
		loPkts := s.LoopbackPackets()
		tasks := sched.Tasks()
		coresOnline := uint64(0)
		snap := smp.Snapshot()
		for i := 0; i < smp.MaxCores; i++ {
			if snap[i].Online != 0 {
				coresOnline++
			}
		}
		rootEntries := uint64(0)
		if entries, err := vfs.List("/"); err == nil {
			rootEntries = uint64(len(entries))
		}

		body = make([]byte, 0, 3072)
		body = append(body, "<!doctype html><html><head><title>GoOS "...)
		body = append(body, s.Version...)
		body = append(body, "</title><style>body{font-family:ui-monospace,monospace;background:#111528;color:#cdd6f4;padding:24px;max-width:900px;margin:0 auto;line-height:1.5}h1{color:#74c7ec;border-bottom:1px solid #313244;padding-bottom:8px}h2{color:#94e2d5;margin-top:20px}a{color:#89b4fa;text-decoration:none}a:hover{text-decoration:underline}ul{padding-left:20px}li{margin:4px 0}pre{background:#181825;padding:12px;border-radius:6px;overflow-x:auto;border:1px solid #313244}</style></head><body><h1>GoOS "...)
		body = append(body, s.Version...)
		body = append(body, " (AArch64 Bare-Metal)</h1><p>Served directly from GoOS's 4-core SMP kernel over pure-Go segmented TCP/IP (VirtIO-Net IRQ + Loopback 127.0.0.1, MSS=1460, ARP/IPv4/ICMP/UDP/DNS/TCP/HTTP).</p><h2>System Telemetry</h2><ul><li>SMP: "...)
		body = appendU64(body, coresOnline)
		body = append(body, "/"...)
		body = appendU64(body, uint64(smp.MaxCores))
		body = append(body, " Cortex-A53 cores online | Uptime: "...)
		body = appendU64(body, timer.UptimeMs())
		body = append(body, " ms | Context Switches: "...)
		body = appendU64(body, sched.TotalSwitches())
		body = append(body, "</li><li>Memory: PMM "...)
		body = appendU64(body, pm.UsedPages*4/1024)
		body = append(body, "/"...)
		body = appendU64(body, pm.TotalPages*4/1024)
		body = append(body, " MiB | Go Heap "...)
		body = appendU64(body, hp.GoHeapUsedBytes/1024)
		body = append(body, "/"...)
		body = appendU64(body, hp.GoHeapCapBytes/1024)
		body = append(body, " KiB ("...)
		body = appendU64(body, hp.GoHeapChunks)
		body = append(body, " chunks) | Kernel Heap "...)
		body = appendU64(body, hp.UsedBytes/1024)
		body = append(body, "/"...)
		body = appendU64(body, hp.TotalBytes/1024)
		body = append(body, " KiB</li><li>Network: IP "...)
		body = appendIPv4(body, LocalIP)
		body = append(body, " (Loopback "...)
		body = appendIPv4(body, LoopbackIP)
		body = append(body, ") | GW "...)
		body = appendIPv4(body, GatewayIP)
		body = append(body, " | DNS "...)
		body = appendIPv4(body, DNSServerIP)
		body = append(body, " | RX="...)
		body = appendU64(body, rxPkts)
		body = append(body, " TX="...)
		body = appendU64(body, txPkts)
		body = append(body, " LO="...)
		body = appendU64(body, loPkts)
		body = append(body, " HTTP="...)
		body = appendU64(body, s.HTTPRequests())
		body = append(body, "</li><li>Storage &amp; Scheduler: GoFS v2 mounted at / ("...)
		body = appendU64(body, rootEntries)
		body = append(body, " root entries) | Active Tasks: "...)
		body = appendU64(body, uint64(len(tasks)))
		body = append(body, "</li></ul><h2>Explore GoOS</h2><ul><li><a href=\"/api/status\">/api/status</a> - Live JSON kernel, memory, and network telemetry</li><li><a href=\"/api/diagnostics\">/api/diagnostics</a> - Multi-segment TCP &amp; kernel diagnostics report</li><li><a href=\"/README.txt\">/README.txt</a> - Persistent GoFS v2 welcome documentation</li><li><a href=\"/proc/cpuinfo\">/proc/cpuinfo</a> - 4-core Cortex-A53 SMP per-CPU telemetry</li><li><a href=\"/proc/meminfo\">/proc/meminfo</a> - Physical page allocator &amp; heap stats</li><li><a href=\"/proc/tasks\">/proc/tasks</a> - Live preemptive task table</li><li><a href=\"/proc/version\">/proc/version</a> - Kernel version string</li></ul><h2>Active Kernel Tasks</h2><pre>"...)
		for _, t := range tasks {
			body = append(body, "TID="...)
			body = appendU64(body, uint64(t.ID))
			body = append(body, "  "...)
			body = append(body, t.Name...)
			body = append(body, "  ["...)
			body = append(body, t.State.String()...)
			body = append(body, "]  ticks="...)
			body = appendU64(body, t.TicksRun)
			body = append(body, "  switches="...)
			body = appendU64(body, t.Switches)
			body = append(body, '\n')
		}
		body = append(body, "</pre></body></html>\n"...)

	default:
		if data, err := vfs.ReadFile(path); err == nil {
			body = data
		} else {
			out := make([]byte, 0, 160+len(path))
			out = append(out, "HTTP/1.0 404 Not Found\r\nServer: GoOS/"...)
			out = append(out, s.Version...)
			out = append(out, "\r\nContent-Type: text/plain\r\nConnection: close\r\n\r\n404 Not Found: "...)
			out = append(out, path...)
			out = append(out, '\n')
			return out
		}
	}

	out := make([]byte, 0, 160+len(body))
	out = append(out, "HTTP/1.0 200 OK\r\nServer: GoOS/"...)
	out = append(out, s.Version...)
	out = append(out, "\r\nContent-Type: "...)
	out = append(out, contentType...)
	out = append(out, "\r\nContent-Length: "...)
	out = appendU64(out, uint64(len(body)))
	out = append(out, "\r\nConnection: close\r\n\r\n"...)
	out = append(out, body...)
	return out
}

func (s *Stack) buildDiagnosticsReport() []byte {
	pm := mm.Stats()
	goUsed, goCap, goChunks := mm.GoHeapStats()
	rxPkts, txPkts := s.Dev.Stats()
	tasks := sched.Tasks()

	out := make([]byte, 0, 5120)
	out = append(out, "=== GoOS "...)
	out = append(out, s.Version...)
	out = append(out, " Network & Kernel Diagnostics ===\nIPv4: "...)
	out = appendIPv4(out, LocalIP)
	out = append(out, "  Loopback: "...)
	out = appendIPv4(out, LoopbackIP)
	out = append(out, "  Gateway: "...)
	out = appendIPv4(out, GatewayIP)
	out = append(out, "  DNS: "...)
	out = appendIPv4(out, DNSServerIP)
	out = append(out, "\nUptime: "...)
	out = appendU64(out, timer.UptimeMs())
	out = append(out, " ms  RX="...)
	out = appendU64(out, rxPkts)
	out = append(out, "  TX="...)
	out = appendU64(out, txPkts)
	out = append(out, "  LO="...)
	out = appendU64(out, s.LoopbackPackets())
	out = append(out, "  HTTP="...)
	out = appendU64(out, s.HTTPRequests())
	out = append(out, "\nPMM: "...)
	out = appendU64(out, pm.UsedPages*4)
	out = append(out, " / "...)
	out = appendU64(out, pm.TotalPages*4)
	out = append(out, " KiB  GoHeap: "...)
	out = appendU64(out, goUsed/1024)
	out = append(out, " / "...)
	out = appendU64(out, goCap/1024)
	out = append(out, " KiB ("...)
	out = appendU64(out, goChunks)
	out = append(out, " chunks)\n\n--- Scheduled Tasks ---\n"...)

	for _, t := range tasks {
		out = append(out, "  TID "...)
		out = appendU64(out, uint64(t.ID))
		out = append(out, "  "...)
		out = append(out, t.Name...)
		out = append(out, "  state="...)
		out = append(out, t.State.String()...)
		out = append(out, "  ticks="...)
		out = appendU64(out, t.TicksRun)
		out = append(out, "  switches="...)
		out = appendU64(out, t.Switches)
		out = append(out, '\n')
	}

	out = append(out, "\n--- TCP Connection Table ---\n"...)
	s.lock.Lock()
	for i := range s.conns {
		c := &s.conns[i]
		if !c.inUse {
			continue
		}
		out = append(out, "  slot="...)
		out = appendU64(out, uint64(i))
		out = append(out, "  "...)
		out = appendIPv4(out, srcIPFor(c.remoteIP))
		out = append(out, ':')
		out = appendU64(out, uint64(c.localPort))
		out = append(out, " <-> "...)
		out = appendIPv4(out, c.remoteIP)
		out = append(out, ':')
		out = appendU64(out, uint64(c.remotePort))
		out = append(out, "  state="...)
		out = append(out, c.state.String()...)
		out = append(out, '\n')
	}
	out = append(out, "\n--- ARP Cache ---\n"...)
	for i := range s.arpTable {
		a := &s.arpTable[i]
		if !a.valid {
			continue
		}
		out = append(out, "  "...)
		out = appendIPv4(out, a.ip)
		out = append(out, "  last_used_ms="...)
		out = appendU64(out, a.lastUsed)
		out = append(out, '\n')
	}
	s.lock.Unlock()

	// Include live /proc/meminfo & /proc/tasks and pad summary so diagnostics
	// spans multiple TCP MSS (>1460 B) segments cleanly.
	if mi, err := vfs.ReadFile("/proc/meminfo"); err == nil {
		out = append(out, "\n--- /proc/meminfo ---\n"...)
		out = append(out, mi...)
	}
	if pt, err := vfs.ReadFile("/proc/tasks"); err == nil {
		out = append(out, "\n--- /proc/tasks ---\n"...)
		out = append(out, pt...)
	}
	out = append(out, "\n--- Segmented TCP Transfer Check ---\n"...)
	for i := 0; i < 32; i++ {
		out = append(out, "segment-line-"...)
		out = appendU64(out, uint64(i))
		out = append(out, ": GoOS bare-metal RFC-793 TCP MSS=1460 streaming verification payload.\n"...)
	}
	return out
}
