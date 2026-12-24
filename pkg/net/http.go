package net

import (
	"io"

	"github.com/JackFurton/operating-system-in-go/pkg/mm"
	"github.com/JackFurton/operating-system-in-go/pkg/sched"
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

	hostHdr := host
	if port != 80 {
		hostHdr = host + ":" + u64Str(uint64(port))
	}
	req := "GET " + path + " HTTP/1.1\r\n" +
		"Host: " + hostHdr + "\r\n" +
		"User-Agent: GoOS/" + s.Version + "\r\n" +
		"Accept: */*\r\n" +
		"Connection: close\r\n\r\n"

	if _, err := conn.Write([]byte(req)); err != nil {
		return 0, nil, err
	}

	var raw []byte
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

// --- Built-in Segmented HTTP/1.0 Server (Port 80) ---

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
		rxPkts, txPkts := s.Dev.Stats()
		body = `{"os":"GoOS","version":"` + s.Version + `","arch":"aarch64","mmu":true,` +
			`"uptime_ms":` + u64Str(timer.UptimeMs()) + `,` +
			`"pmm_used_kib":` + u64Str(pm.UsedPages*4) + `,` +
			`"pmm_total_kib":` + u64Str(pm.TotalPages*4) + `,` +
			`"tasks":` + u64Str(uint64(len(sched.Tasks()))) + `,` +
			`"http_requests":` + u64Str(s.HTTPRequests()) + `,` +
			`"tcp_active":` + u64Str(uint64(s.ActiveTCPConns())) + `,` +
			`"rx_pkts":` + u64Str(rxPkts) + `,` +
			`"tx_pkts":` + u64Str(txPkts) + `}` + "\n"

	case "/api/diagnostics":
		contentType = "text/plain"
		body = s.buildDiagnosticsReport()

	case "/", "/index.html":
		contentType = "text/html"
		pm := mm.Stats()
		rxPkts, txPkts := s.Dev.Stats()
		tasks := sched.Tasks()
		body = "<!doctype html><html><head><title>GoOS " + s.Version + "</title></head>" +
			"<body style=\"font-family:monospace;background:#111528;color:#cdd6f4;padding:24px;max-width:860px\">" +
			"<h1 style=\"color:#74c7ec\">GoOS " + s.Version + " (AArch64 Bare-Metal)</h1>" +
			"<p>Served directly from GoOS's pure-Go segmented TCP/IP stack over VirtIO-Net (MSS=1460, ARP/IPv4/ICMP/UDP/DNS/TCP).</p>" +
			"<p>IP: " + FormatIPv4(LocalIP) + " | GW: " + FormatIPv4(GatewayIP) + " | DNS: " + FormatIPv4(DNSServerIP) +
			" | RX: " + u64Str(rxPkts) + " | TX: " + u64Str(txPkts) + " | HTTP: " + u64Str(s.HTTPRequests()) + "</p>" +
			"<p>Uptime: " + u64Str(timer.UptimeMs()) + " ms | RAM: " + u64Str(pm.UsedPages*4/1024) + "/" + u64Str(pm.TotalPages*4/1024) +
			" MiB | Tasks: " + u64Str(uint64(len(tasks))) + "</p>" +
			"<h2 style=\"color:#94e2d5\">Endpoints</h2><p>" +
			"<a style=\"color:#94e2d5\" href=\"/api/status\">/api/status</a> | " +
			"<a style=\"color:#94e2d5\" href=\"/api/diagnostics\">/api/diagnostics</a> | " +
			"<a style=\"color:#94e2d5\" href=\"/proc/version\">/proc/version</a> | " +
			"<a style=\"color:#94e2d5\" href=\"/proc/meminfo\">/proc/meminfo</a> | " +
			"<a style=\"color:#94e2d5\" href=\"/proc/tasks\">/proc/tasks</a></p>" +
			"<h2 style=\"color:#f9e2af\">Active Kernel Tasks</h2><pre style=\"background:#181825;padding:12px;border-radius:6px\">"
		for _, t := range tasks {
			body += "TID=" + u64Str(uint64(t.ID)) + "  " + t.Name + "  [" + t.State.String() + "]  ticks=" +
				u64Str(t.TicksRun) + "  switches=" + u64Str(t.Switches) + "\n"
		}
		body += "</pre></body></html>\n"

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

func (s *Stack) buildDiagnosticsReport() string {
	pm := mm.Stats()
	rxPkts, txPkts := s.Dev.Stats()
	tasks := sched.Tasks()

	out := "=== GoOS " + s.Version + " Network & Kernel Diagnostics ===\n"
	out += "IPv4: " + FormatIPv4(LocalIP) + "  Gateway: " + FormatIPv4(GatewayIP) + "  DNS: " + FormatIPv4(DNSServerIP) + "\n"
	out += "Uptime: " + u64Str(timer.UptimeMs()) + " ms  RX=" + u64Str(rxPkts) + "  TX=" + u64Str(txPkts) +
		"  HTTP=" + u64Str(s.HTTPRequests()) + "\n"
	out += "PMM: " + u64Str(pm.UsedPages*4) + " / " + u64Str(pm.TotalPages*4) + " KiB\n\n"

	out += "--- Scheduled Tasks ---\n"
	for _, t := range tasks {
		out += "  TID " + u64Str(uint64(t.ID)) + "  " + t.Name + "  state=" + t.State.String() +
			"  ticks=" + u64Str(t.TicksRun) + "  switches=" + u64Str(t.Switches) + "\n"
	}

	out += "\n--- TCP Connection Table ---\n"
	s.lock.Lock()
	for i := range s.conns {
		c := &s.conns[i]
		if !c.inUse {
			continue
		}
		out += "  slot=" + u64Str(uint64(i)) + "  " + FormatIPv4(LocalIP) + ":" + u64Str(uint64(c.localPort)) +
			" <-> " + FormatIPv4(c.remoteIP) + ":" + u64Str(uint64(c.remotePort)) +
			"  state=" + c.state.String() + "\n"
	}
	out += "\n--- ARP Cache ---\n"
	for i := range s.arpTable {
		a := &s.arpTable[i]
		if !a.valid {
			continue
		}
		out += "  " + FormatIPv4(a.ip) + "  last_used_ms=" + u64Str(a.lastUsed) + "\n"
	}
	s.lock.Unlock()

	// Include live /proc/meminfo & /proc/tasks and pad summary so diagnostics
	// spans multiple TCP MSS (>1460 B) segments cleanly.
	if mi, err := vfs.ReadFile("/proc/meminfo"); err == nil {
		out += "\n--- /proc/meminfo ---\n" + string(mi)
	}
	if pt, err := vfs.ReadFile("/proc/tasks"); err == nil {
		out += "\n--- /proc/tasks ---\n" + string(pt)
	}
	out += "\n--- Segmented TCP Transfer Check ---\n"
	for i := 0; i < 32; i++ {
		out += "segment-line-" + u64Str(uint64(i)) + ": GoOS bare-metal RFC-793 TCP MSS=1460 streaming verification payload.\n"
	}
	return out
}
